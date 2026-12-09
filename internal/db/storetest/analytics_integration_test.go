//go:build integration

package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/analytics"
	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/program"
)

type analyticsFixture struct {
	trainerUserID uuid.UUID
	trainerID     uuid.UUID
	clientUserID  uuid.UUID
	programID     uuid.UUID
	versionID     uuid.UUID
	cycleID       uuid.UUID
	dayKeys       []uuid.UUID // training days of the version, week order
	restDayKeys   []uuid.UUID // days of the version that are not training days and hold a block
}

// versionDayKind says what a seeded version day holds.
type versionDayKind int

const (
	dayKindEmpty      versionDayKind = iota // no block
	dayKindTraining                         // a single block with one exercise
	dayKindNotesOnly                        // a note block only
	dayKindEmptyBlock                       // a skill_work block without exercises
)

// seedAnalyticsFixture creates a trainer with a linked client, a program with
// one frozen version (week 1: two training days and a notes-only day; week 2:
// one training day, an empty day and a day with an exercise-less block) and
// three completions:
//   - day 1 of week 1, current cycle, 1 day ago
//   - day 2 of week 1, current cycle, 10 days ago
//   - old-cycle completion, 40 days ago
func seedAnalyticsFixture(t *testing.T, pool *pgxpool.Pool, emailPrefix string) analyticsFixture {
	t.Helper()
	ctx := context.Background()
	q := sqlc.New(pool)

	trainerUserID := newTrainer(t, pool, emailPrefix+"-trainer@test.com", "")
	clientUserID := newTrainer(t, pool, emailPrefix+"-client@test.com", "")
	trainerIDPG, err := q.GetTrainerIDByUserID(ctx, pgconv.ToPGUUID(trainerUserID))
	if err != nil {
		t.Fatalf("trainer id: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO mentorix.trainer_clients (trainer_id, client_user_id, status)
		VALUES ($1, $2, 'active')
	`, trainerIDPG, clientUserID); err != nil {
		t.Fatalf("link: %v", err)
	}

	draft, err := program.NewStore(pool).CreateDraft(ctx, trainerUserID)
	if err != nil {
		t.Fatalf("draft: %v", err)
	}
	now := time.Now().UTC()
	version, err := q.InsertProgramVersion(ctx, sqlc.InsertProgramVersionParams{
		ProgramID:          pgconv.ToPGUUID(draft.ID),
		VersionNumber:      1,
		PublishedAt:        now,
		PublishedBy:        pgconv.ToPGUUID(trainerUserID),
		Name:               "Analytics Program",
		NameRu:             "Аналитика",
		ContentFingerprint: emailPrefix + "-fp",
	})
	if err != nil {
		t.Fatalf("version: %v", err)
	}

	exerciseID := insertExercise(t, pool, trainerUserID, nil, false)

	var dayKeys, restDayKeys []uuid.UUID
	addDay := func(weekID pgtype.UUID, dayNumber int32, kind versionDayKind) uuid.UUID {
		key := uuid.New()
		day, err := q.InsertProgramVersionDay(ctx, sqlc.InsertProgramVersionDayParams{
			ProgramVersionID:     version.ID,
			ProgramVersionWeekID: weekID,
			DayNumber:            dayNumber,
			SortOrder:            dayNumber,
			DayKey:               pgconv.ToPGUUID(key),
		})
		if err != nil {
			t.Fatalf("version day: %v", err)
		}
		if kind != dayKindEmpty {
			blockType, instruction := "single", ""
			switch kind {
			case dayKindNotesOnly:
				blockType, instruction = "note", "Rest day, stretch"
			case dayKindEmptyBlock:
				blockType = "skill_work"
			}
			block, err := q.InsertProgramVersionDayBlock(ctx, sqlc.InsertProgramVersionDayBlockParams{
				ProgramVersionWeekDayID: day.ID,
				BlockKey:                pgconv.ToPGUUID(uuid.New()),
				BlockType:               blockType,
				Instruction:             instruction,
				SortOrder:               1,
			})
			if err != nil {
				t.Fatalf("version block: %v", err)
			}
			if kind == dayKindTraining {
				if _, err := q.InsertProgramVersionDayExercise(ctx, sqlc.InsertProgramVersionDayExerciseParams{
					ProgramVersionWeekDayBlockID: block.ID,
					ExerciseID:                   pgconv.ToPGUUID(exerciseID),
					SortOrder:                    1,
				}); err != nil {
					t.Fatalf("version exercise: %v", err)
				}
			}
		}
		return key
	}

	week1, err := q.InsertProgramVersionWeek(ctx, sqlc.InsertProgramVersionWeekParams{
		ProgramVersionID: version.ID, WeekNumber: 1, SortOrder: 1,
	})
	if err != nil {
		t.Fatalf("week1: %v", err)
	}
	week2, err := q.InsertProgramVersionWeek(ctx, sqlc.InsertProgramVersionWeekParams{
		ProgramVersionID: version.ID, WeekNumber: 2, SortOrder: 2,
	})
	if err != nil {
		t.Fatalf("week2: %v", err)
	}
	dayKeys = append(dayKeys, addDay(week1.ID, 1, dayKindTraining))
	dayKeys = append(dayKeys, addDay(week1.ID, 2, dayKindTraining))
	restDayKeys = append(restDayKeys, addDay(week1.ID, 3, dayKindNotesOnly))
	dayKeys = append(dayKeys, addDay(week2.ID, 1, dayKindTraining))
	addDay(week2.ID, 2, dayKindEmpty)
	restDayKeys = append(restDayKeys, addDay(week2.ID, 3, dayKindEmptyBlock))

	cycleID := uuid.New()
	assignment, err := q.InsertProgramAssignment(ctx, sqlc.InsertProgramAssignmentParams{
		ProgramID:         pgconv.ToPGUUID(draft.ID),
		ProgramVersionID:  version.ID,
		TrainerID:         trainerIDPG,
		ClientUserID:      pgconv.ToPGUUID(clientUserID),
		Status:            "active",
		AssignedAt:        now,
		CreatedBy:         pgconv.ToPGUUID(trainerUserID),
		ModifiedAt:        now,
		ModifiedBy:        pgconv.ToPGUUID(trainerUserID),
		CompletionCycleID: pgconv.ToPGUUID(cycleID),
	})
	if err != nil {
		t.Fatalf("assignment: %v", err)
	}

	insertCompletion := func(cycle uuid.UUID, dayKey uuid.UUID, weekNumber, dayNumber int32, completedAt time.Time, result string) {
		if _, err := q.InsertClientWorkoutCompletion(ctx, sqlc.InsertClientWorkoutCompletionParams{
			ClientUserID:        pgconv.ToPGUUID(clientUserID),
			TrainerID:           trainerIDPG,
			CompletedAt:         completedAt,
			ProgramID:           pgconv.ToPGUUID(draft.ID),
			ProgramVersionID:    version.ID,
			ProgramAssignmentID: assignment.ID,
			CompletionCycleID:   pgconv.ToPGUUID(cycle),
			DayKey:              pgconv.ToPGUUID(dayKey),
			WeekNumber:          weekNumber,
			DayNumber:           dayNumber,
			ProgramName:         "Analytics Program",
			ProgramNameRu:       "Аналитика",
			DaySnapshot:         []byte(`{}`),
			ResultText:          result,
			Source:              "telegram",
		}); err != nil {
			t.Fatalf("completion: %v", err)
		}
	}

	insertCompletion(cycleID, dayKeys[0], 1, 1, now.Add(-24*time.Hour), "day one")
	insertCompletion(cycleID, dayKeys[1], 1, 2, now.Add(-10*24*time.Hour), "day two")
	oldCycle := uuid.New()
	insertCompletion(oldCycle, uuid.New(), 1, 1, now.Add(-40*24*time.Hour), "old cycle")

	return analyticsFixture{
		trainerUserID: trainerUserID,
		trainerID:     pgconv.FromPGUUID(trainerIDPG),
		clientUserID:  clientUserID,
		programID:     draft.ID,
		versionID:     pgconv.FromPGUUID(version.ID),
		cycleID:       cycleID,
		dayKeys:       dayKeys,
		restDayKeys:   restDayKeys,
	}
}

func TestAnalyticsService_ClientAnalytics(t *testing.T) {
	pool := NewPool(t)
	fx := seedAnalyticsFixture(t, pool, "an-client")
	svc := analytics.NewService(pool, "test-jwt-secret-at-least-32-chars-long")
	ctx := context.Background()

	got, err := svc.ClientAnalytics(ctx, fx.trainerUserID, fx.clientUserID)
	if err != nil {
		t.Fatalf("ClientAnalytics: %v", err)
	}
	if got.Client.ClientUserID != fx.clientUserID || got.Client.Status != "active" {
		t.Fatalf("client = %+v", got.Client)
	}
	if got.Client.LastActiveAt == nil {
		t.Fatal("last_active_at should be set")
	}

	ca := got.CurrentAssignment
	if ca == nil {
		t.Fatal("current_assignment should be set")
	}
	if ca.ProgramID != fx.programID || ca.IsBehindLatest {
		t.Fatalf("assignment = %+v", ca)
	}
	if ca.Progress.CompletedDays != 2 || ca.Progress.TotalTrainingDays != 3 {
		t.Fatalf("progress = %+v", ca.Progress)
	}
	if ca.Progress.CompletionPercent != 66.7 {
		t.Fatalf("percent = %v", ca.Progress.CompletionPercent)
	}
	if len(ca.Progress.Weeks) != 2 {
		t.Fatalf("weeks = %+v", ca.Progress.Weeks)
	}
	w1, w2 := ca.Progress.Weeks[0], ca.Progress.Weeks[1]
	if w1.WeekNumber != 1 || w1.TotalDays != 2 || w1.CompletedDays != 2 {
		t.Fatalf("week1 = %+v", w1)
	}
	if w2.WeekNumber != 2 || w2.TotalDays != 1 || w2.CompletedDays != 0 {
		t.Fatalf("week2 = %+v", w2)
	}

	act := got.Activity
	if act.TotalCompletions != 3 || act.CompletionsLast7Days != 1 || act.CompletionsLast30Days != 2 {
		t.Fatalf("activity = %+v", act)
	}
	if act.FirstCompletedAt == nil || act.LastCompletedAt == nil {
		t.Fatal("first/last completed should be set")
	}
	if act.WeekStreak < 1 {
		t.Fatalf("week_streak = %d", act.WeekStreak)
	}
	if len(act.ByProgram) != 1 || act.ByProgram[0].TotalCompletions != 3 {
		t.Fatalf("by_program = %+v", act.ByProgram)
	}
	if act.ByProgram[0].ProgramID == nil || *act.ByProgram[0].ProgramID != fx.programID {
		t.Fatalf("by_program id = %+v", act.ByProgram[0].ProgramID)
	}

	// Foreign client → 404-style error.
	if _, err := svc.ClientAnalytics(ctx, fx.trainerUserID, uuid.New()); !errors.Is(err, analytics.ErrClientNotFound) {
		t.Fatalf("foreign client err = %v", err)
	}
	// Caller without a trainer profile → forbidden.
	if _, err := svc.ClientAnalytics(ctx, uuid.New(), fx.clientUserID); !errors.Is(err, analytics.ErrForbidden) {
		t.Fatalf("non-trainer err = %v", err)
	}
}

func TestAnalyticsService_ClientCompletions(t *testing.T) {
	pool := NewPool(t)
	fx := seedAnalyticsFixture(t, pool, "an-feed")
	svc := analytics.NewService(pool, "test-jwt-secret-at-least-32-chars-long")
	ctx := context.Background()

	params, err := analytics.ParseCompletionsParams("1", "10", "", "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.ClientCompletions(ctx, fx.trainerUserID, fx.clientUserID, params)
	if err != nil {
		t.Fatalf("ClientCompletions: %v", err)
	}
	if got.Pagination.Total != 3 || len(got.Items) != 3 {
		t.Fatalf("result = %+v", got.Pagination)
	}
	if !got.Items[0].CompletedAt.After(got.Items[2].CompletedAt) {
		t.Fatal("items should be sorted by completed_at desc")
	}
	if !got.Items[0].IsCurrentCycle || got.Items[2].IsCurrentCycle {
		t.Fatalf("cycle flags: %+v", got.Items)
	}
	if got.Items[0].ResultText != "day one" {
		t.Fatalf("newest = %+v", got.Items[0])
	}

	// from/to window keeps only the 10-days-ago completion.
	now := time.Now().UTC()
	from := now.Add(-20 * 24 * time.Hour).Format(time.RFC3339)
	to := now.Add(-5 * 24 * time.Hour).Format(time.RFC3339)
	params, err = analytics.ParseCompletionsParams("1", "10", from, to)
	if err != nil {
		t.Fatal(err)
	}
	got, err = svc.ClientCompletions(ctx, fx.trainerUserID, fx.clientUserID, params)
	if err != nil {
		t.Fatal(err)
	}
	if got.Pagination.Total != 1 || got.Items[0].ResultText != "day two" {
		t.Fatalf("windowed = %+v", got.Items)
	}

	if _, err := svc.ClientCompletions(ctx, fx.trainerUserID, uuid.New(), params); !errors.Is(err, analytics.ErrClientNotFound) {
		t.Fatalf("foreign client err = %v", err)
	}
}

func TestAnalyticsService_ProgramsAnalytics(t *testing.T) {
	pool := NewPool(t)
	fx := seedAnalyticsFixture(t, pool, "an-programs")
	svc := analytics.NewService(pool, "test-jwt-secret-at-least-32-chars-long")
	ctx := context.Background()

	params, err := analytics.ParseProgramsParams("1", "10", "", "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.ProgramsAnalytics(ctx, fx.trainerUserID, params)
	if err != nil {
		t.Fatalf("ProgramsAnalytics: %v", err)
	}
	if got.Pagination.Total != 1 || len(got.Items) != 1 {
		t.Fatalf("result = %+v", got.Pagination)
	}
	item := got.Items[0]
	if item.ProgramID != fx.programID || item.ActiveClientsCount != 1 {
		t.Fatalf("item = %+v", item)
	}
	if item.TotalCompletions != 3 || item.CompletionsLast30Days != 2 {
		t.Fatalf("completions = %+v", item)
	}
	if item.AvgCompletionPercent == nil || *item.AvgCompletionPercent != 66.7 {
		t.Fatalf("avg percent = %v", item.AvgCompletionPercent)
	}
	if item.LastActivityAt == nil {
		t.Fatal("last_activity_at should be set")
	}

	if _, err := svc.ProgramsAnalytics(ctx, uuid.New(), params); !errors.Is(err, analytics.ErrForbidden) {
		t.Fatalf("non-trainer err = %v", err)
	}
}

func TestAnalyticsService_ProgramAnalytics(t *testing.T) {
	pool := NewPool(t)
	fx := seedAnalyticsFixture(t, pool, "an-detail")
	svc := analytics.NewService(pool, "test-jwt-secret-at-least-32-chars-long")
	ctx := context.Background()

	got, err := svc.ProgramAnalytics(ctx, fx.trainerUserID, fx.programID)
	if err != nil {
		t.Fatalf("ProgramAnalytics: %v", err)
	}
	if got.Program.ProgramID != fx.programID || got.Program.LatestVersionNumber != 1 {
		t.Fatalf("program = %+v", got.Program)
	}
	if got.Summary.ActiveClientsCount != 1 || got.Summary.TotalCompletions != 3 {
		t.Fatalf("summary = %+v", got.Summary)
	}
	if got.Summary.AvgCompletionPercent == nil || *got.Summary.AvgCompletionPercent != 66.7 {
		t.Fatalf("avg = %v", got.Summary.AvgCompletionPercent)
	}
	if len(got.Clients) != 1 {
		t.Fatalf("clients = %+v", got.Clients)
	}
	cl := got.Clients[0]
	if cl.ClientUserID != fx.clientUserID || cl.CompletedDays != 2 || cl.TotalTrainingDays != 3 {
		t.Fatalf("client row = %+v", cl)
	}
	if cl.CompletionPercent != 66.7 || cl.LastCompletedAt == nil || cl.IsBehindLatest {
		t.Fatalf("client row = %+v", cl)
	}
	// Only current-cycle completions count: both are in week 1.
	if len(got.Weeks) != 1 {
		t.Fatalf("weeks = %+v", got.Weeks)
	}
	if got.Weeks[0].WeekNumber != 1 || got.Weeks[0].CompletionsCount != 2 || got.Weeks[0].DistinctClientsCount != 1 {
		t.Fatalf("week stats = %+v", got.Weeks[0])
	}

	// Program owned by someone else → not found.
	other := seedAnalyticsFixture(t, pool, "an-detail-other")
	if _, err := svc.ProgramAnalytics(ctx, fx.trainerUserID, other.programID); !errors.Is(err, analytics.ErrProgramNotFound) {
		t.Fatalf("foreign program err = %v", err)
	}
	if _, err := svc.ProgramAnalytics(ctx, fx.trainerUserID, uuid.New()); !errors.Is(err, analytics.ErrProgramNotFound) {
		t.Fatalf("missing program err = %v", err)
	}
}

func TestAnalyticsService_ProgramWeekResults(t *testing.T) {
	pool := NewPool(t)
	fx := seedAnalyticsFixture(t, pool, "an-matrix")
	svc := analytics.NewService(pool, "test-jwt-secret-at-least-32-chars-long")
	ctx := context.Background()

	// Week 1: two training days, both submitted by the one client.
	week1, err := svc.ProgramWeekResults(ctx, fx.trainerUserID, fx.programID, 1)
	if err != nil {
		t.Fatalf("week1: %v", err)
	}
	if week1.ProgramID != fx.programID || week1.WeekNumber != 1 {
		t.Fatalf("header = %+v", week1)
	}
	if len(week1.Days) != 2 || week1.Days[0].DayNumber != 1 || week1.Days[1].DayNumber != 2 {
		t.Fatalf("days = %+v", week1.Days)
	}
	if len(week1.Clients) != 1 {
		t.Fatalf("clients = %d", len(week1.Clients))
	}
	cl := week1.Clients[0]
	if cl.ClientUserID != fx.clientUserID || cl.CompletedDays != 2 || cl.TotalDays != 2 {
		t.Fatalf("client = %+v", cl)
	}
	if len(cl.Days) != 2 {
		t.Fatalf("cells = %+v", cl.Days)
	}
	if cl.Days[0].Status != analytics.MatrixCellSubmitted || cl.Days[0].ResultText != "day one" {
		t.Fatalf("cell0 = %+v", cl.Days[0])
	}
	if cl.Days[0].CompletionID == nil || cl.Days[0].CompletedAt == nil {
		t.Fatalf("cell0 missing ids: %+v", cl.Days[0])
	}
	if cl.Days[0].Comments == nil {
		t.Fatal("comments must be non-nil slice")
	}
	if cl.Days[1].Status != analytics.MatrixCellSubmitted || cl.Days[1].ResultText != "day two" {
		t.Fatalf("cell1 = %+v", cl.Days[1])
	}
	if week1.Summary.TotalTrainingSlots != 2 || week1.Summary.SubmittedCount != 2 || week1.Summary.MissingCount != 0 {
		t.Fatalf("summary = %+v", week1.Summary)
	}
	if week1.Summary.CompletionPercent != 100 || week1.Summary.BehindClientsCount != 0 {
		t.Fatalf("summary = %+v", week1.Summary)
	}

	// Week 2: one training day, no submission → no_result.
	week2, err := svc.ProgramWeekResults(ctx, fx.trainerUserID, fx.programID, 2)
	if err != nil {
		t.Fatalf("week2: %v", err)
	}
	if len(week2.Days) != 1 || week2.Days[0].DayNumber != 1 {
		t.Fatalf("week2 days = %+v", week2.Days)
	}
	cell := week2.Clients[0].Days[0]
	if cell.Status != analytics.MatrixCellNoResult || cell.CompletionID != nil || cell.ResultText != "" {
		t.Fatalf("week2 cell = %+v", cell)
	}
	if week2.Summary.SubmittedCount != 0 || week2.Summary.MissingCount != 1 || week2.Summary.CompletionPercent != 0 {
		t.Fatalf("week2 summary = %+v", week2.Summary)
	}

	if _, err := svc.ProgramWeekResults(ctx, fx.trainerUserID, fx.programID, 99); !errors.Is(err, analytics.ErrWeekNotFound) {
		t.Fatalf("missing week err = %v", err)
	}
	if _, err := svc.ProgramWeekResults(ctx, fx.trainerUserID, fx.programID, 0); !errors.Is(err, analytics.ErrValidation) {
		t.Fatalf("week 0 err = %v", err)
	}
	if _, err := svc.ProgramWeekResults(ctx, fx.trainerUserID, uuid.New(), 1); !errors.Is(err, analytics.ErrProgramNotFound) {
		t.Fatalf("missing program err = %v", err)
	}
}

func TestAnalyticsService_ClientSelfAnalytics(t *testing.T) {
	pool := NewPool(t)
	fx := seedAnalyticsFixture(t, pool, "an-self")
	svc := analytics.NewService(pool, "test-jwt-secret-at-least-32-chars-long")
	ctx := context.Background()

	got, err := svc.ClientSelfAnalytics(ctx, fx.clientUserID, fx.trainerID)
	if err != nil {
		t.Fatalf("ClientSelfAnalytics: %v", err)
	}
	if got.Client.ClientUserID != fx.clientUserID {
		t.Fatalf("client = %+v", got.Client)
	}
	if got.Trainer.TrainerID != fx.trainerID {
		t.Fatalf("trainer = %+v", got.Trainer)
	}
	if got.CurrentAssignment == nil || got.CurrentAssignment.ProgramID != fx.programID {
		t.Fatalf("current_assignment = %+v", got.CurrentAssignment)
	}
	if got.CurrentAssignment.Progress.CompletedDays != 2 || got.CurrentAssignment.Progress.TotalTrainingDays != 3 {
		t.Fatalf("progress = %+v", got.CurrentAssignment.Progress)
	}
	if got.Activity.TotalCompletions != 3 {
		t.Fatalf("activity = %+v", got.Activity)
	}
	if len(got.RecentCompletions) != 3 {
		t.Fatalf("recent = %d items", len(got.RecentCompletions))
	}
	for i := 1; i < len(got.RecentCompletions); i++ {
		if got.RecentCompletions[i].CompletedAt.After(got.RecentCompletions[i-1].CompletedAt) {
			t.Fatalf("recent completions must be sorted desc: %+v", got.RecentCompletions)
		}
	}
	for _, item := range got.RecentCompletions {
		if item.Comments == nil {
			t.Fatalf("comments must be [] not null: %+v", item)
		}
	}
	if got.ExpiresAt != nil {
		t.Fatalf("expires_at is set by the handler, got %v", got.ExpiresAt)
	}

	// Trainer the client is not linked to → not found.
	if _, err := svc.ClientSelfAnalytics(ctx, fx.clientUserID, uuid.New()); !errors.Is(err, analytics.ErrClientNotFound) {
		t.Fatalf("foreign trainer err = %v", err)
	}
	// Unknown client → not found.
	if _, err := svc.ClientSelfAnalytics(ctx, uuid.New(), fx.trainerID); !errors.Is(err, analytics.ErrClientNotFound) {
		t.Fatalf("unknown client err = %v", err)
	}

	// Blocked link → not found: the trainer revoked access.
	if _, err := pool.Exec(ctx, `
		UPDATE mentorix.trainer_clients SET status = 'blocked'
		WHERE trainer_id = $1 AND client_user_id = $2
	`, fx.trainerID, fx.clientUserID); err != nil {
		t.Fatalf("block: %v", err)
	}
	if _, err := svc.ClientSelfAnalytics(ctx, fx.clientUserID, fx.trainerID); !errors.Is(err, analytics.ErrClientNotFound) {
		t.Fatalf("blocked err = %v", err)
	}
}

func TestAnalyticsHandlers_GetClientSelfAnalytics(t *testing.T) {
	pool := NewPool(t)
	fx := seedAnalyticsFixture(t, pool, "an-self-http")
	const secret = "test-jwt-secret-at-least-32-chars-long"
	svc := analytics.NewService(pool, secret)
	e := echo.New()
	analytics.NewHandlers(svc, pool, secret).Mount(e)

	now := time.Now().UTC()
	link := analytics.BuildClientAnalyticsLink("https://app.example.com/stats", secret, fx.clientUserID, fx.trainerID, now)
	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse link: %v", err)
	}
	target := "/client/analytics?" + u.RawQuery

	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body analytics.ClientSelfAnalytics
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Client.ClientUserID != fx.clientUserID || body.Trainer.TrainerID != fx.trainerID {
		t.Fatalf("ids = %+v / %+v", body.Client, body.Trainer)
	}
	wantExp := now.Add(30 * time.Minute).Unix()
	if body.ExpiresAt == nil || body.ExpiresAt.Unix() != wantExp {
		t.Fatalf("expires_at = %v, want unix %d", body.ExpiresAt, wantExp)
	}
	if len(body.RecentCompletions) == 0 || len(body.RecentCompletions) > 30 {
		t.Fatalf("recent_completions len = %d", len(body.RecentCompletions))
	}

	// Blocked link → 404 on the wire.
	if _, err := pool.Exec(context.Background(), `
		UPDATE mentorix.trainer_clients SET status = 'blocked'
		WHERE trainer_id = $1 AND client_user_id = $2
	`, fx.trainerID, fx.clientUserID); err != nil {
		t.Fatalf("block: %v", err)
	}
	rec = httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("blocked status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

// completeRestDays records current-cycle completions of every rest day of the version, as
// the data looks after a trainer turned a completed training day into a notes-only day.
// Each copy of the "day one" completion keeps the history intact and gets a new day_key.
func (fx analyticsFixture) completeRestDays(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for i, key := range fx.restDayKeys {
		if _, err := pool.Exec(context.Background(), `
			INSERT INTO mentorix.client_workout_completions (
				client_user_id, trainer_id, completed_at, program_id, program_version_id,
				program_assignment_id, completion_cycle_id, day_key, week_number, day_number,
				program_name, program_name_ru, day_snapshot, result_text, source
			)
			SELECT client_user_id, trainer_id, completed_at - interval '1 hour', program_id,
				program_version_id, program_assignment_id, completion_cycle_id, $2, week_number,
				day_number, program_name, program_name_ru, day_snapshot, $3, source
			FROM mentorix.client_workout_completions
			WHERE completion_cycle_id = $1 AND result_text = 'day one'`,
			fx.cycleID, key, fmt.Sprintf("rest day %d", i+1)); err != nil {
			t.Fatalf("rest day completion: %v", err)
		}
	}
}

// A completion of a day that is not a training day (a notes-only day, or a day whose block
// has no exercise) stays in the history and in the activity counters, but it must not
// count towards N of "N of M" anywhere, so N never exceeds M.
func TestAnalytics_completionOfRestDayIsOutsideProgress(t *testing.T) {
	pool := NewPool(t)
	fx := seedAnalyticsFixture(t, pool, "an-rest")
	fx.completeRestDays(t, pool)
	svc := analytics.NewService(pool, "test-jwt-secret-at-least-32-chars-long")
	ctx := context.Background()

	client, err := svc.ClientAnalytics(ctx, fx.trainerUserID, fx.clientUserID)
	if err != nil {
		t.Fatalf("ClientAnalytics: %v", err)
	}
	ca := client.CurrentAssignment
	if ca == nil {
		t.Fatal("current_assignment should be set")
	}
	if ca.Progress.CompletedDays != 2 || ca.Progress.TotalTrainingDays != 3 {
		t.Fatalf("progress = %+v, want 2 of 3 with rest days ignored", ca.Progress)
	}
	if len(ca.Progress.Weeks) != 2 {
		t.Fatalf("weeks = %+v", ca.Progress.Weeks)
	}
	if w := ca.Progress.Weeks[0]; w.TotalDays != 2 || w.CompletedDays != 2 {
		t.Fatalf("week1 = %+v, want 2 of 2", w)
	}
	if w := ca.Progress.Weeks[1]; w.TotalDays != 1 || w.CompletedDays != 0 {
		t.Fatalf("week2 = %+v, want 0 of 1", w)
	}
	// Activity is not touched: five completions, the two new ones are recent.
	if client.Activity.TotalCompletions != 5 {
		t.Fatalf("total completions = %d, want 5", client.Activity.TotalCompletions)
	}

	params, err := analytics.ParseCompletionsParams("1", "10", "", "")
	if err != nil {
		t.Fatal(err)
	}
	history, err := svc.ClientCompletions(ctx, fx.trainerUserID, fx.clientUserID, params)
	if err != nil {
		t.Fatalf("ClientCompletions: %v", err)
	}
	if history.Pagination.Total != 5 {
		t.Fatalf("history total = %d, want 5: completions must stay listed", history.Pagination.Total)
	}
	listed := 0
	for _, item := range history.Items {
		if strings.HasPrefix(item.ResultText, "rest day") {
			listed++
		}
	}
	if listed != 2 {
		t.Fatalf("rest day completions listed = %d, want 2", listed)
	}

	programs, err := svc.ProgramsAnalytics(ctx, fx.trainerUserID, mustProgramsParams(t))
	if err != nil {
		t.Fatalf("ProgramsAnalytics: %v", err)
	}
	if len(programs.Items) != 1 {
		t.Fatalf("programs = %+v", programs.Items)
	}
	if avg := programs.Items[0].AvgCompletionPercent; avg == nil || *avg != 66.7 {
		t.Fatalf("avg percent = %v, want 66.7", avg)
	}

	detail, err := svc.ProgramAnalytics(ctx, fx.trainerUserID, fx.programID)
	if err != nil {
		t.Fatalf("ProgramAnalytics: %v", err)
	}
	if len(detail.Clients) != 1 {
		t.Fatalf("clients = %+v", detail.Clients)
	}
	if cl := detail.Clients[0]; cl.CompletedDays != 2 || cl.TotalTrainingDays != 3 || cl.CompletionPercent != 66.7 {
		t.Fatalf("client row = %+v, want 2 of 3", cl)
	}

	// The matrix lists training days only, so rest day columns never appear.
	week1, err := svc.ProgramWeekResults(ctx, fx.trainerUserID, fx.programID, 1)
	if err != nil {
		t.Fatalf("week1: %v", err)
	}
	if len(week1.Days) != 2 || week1.Summary.TotalTrainingSlots != 2 {
		t.Fatalf("week1 days = %+v summary = %+v, want the two training days", week1.Days, week1.Summary)
	}
	if cl := week1.Clients[0]; cl.TotalDays != 2 || cl.CompletedDays != 2 {
		t.Fatalf("week1 client = %+v, want 2 of 2", cl)
	}
	week2, err := svc.ProgramWeekResults(ctx, fx.trainerUserID, fx.programID, 2)
	if err != nil {
		t.Fatalf("week2: %v", err)
	}
	if len(week2.Days) != 1 {
		t.Fatalf("week2 days = %+v, want the one training day", week2.Days)
	}
}

func mustProgramsParams(t *testing.T) analytics.ProgramsParams {
	t.Helper()
	params, err := analytics.ParseProgramsParams("1", "10", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return params
}

// The working-copy training day count of the programs list and of the program header ignores
// a notes-only day and a day whose only block is an empty group.
func TestAnalytics_workingCopyTrainingDaysIgnoreRestDays(t *testing.T) {
	pool := NewPool(t)
	fx := seedAnalyticsFixture(t, pool, "an-wc")
	svc := analytics.NewService(pool, "test-jwt-secret-at-least-32-chars-long")
	store := program.NewStore(pool)
	ctx := context.Background()

	detail, err := store.GetDetail(ctx, fx.programID)
	if err != nil {
		t.Fatalf("GetDetail: %v", err)
	}
	week := detail.Weeks[0]
	if len(week.Days) < 4 {
		t.Fatalf("working copy has %d days, want at least 4", len(week.Days))
	}
	exerciseID := insertExercise(t, pool, fx.trainerUserID, nil, false)
	if _, err := createSingleBlockStore(ctx, store, fx.trainerUserID, detail.ID, week.ID, week.Days[0].ID,
		program.DayExerciseInput{ExerciseID: exerciseID}); err != nil {
		t.Fatalf("exercise block: %v", err)
	}
	if _, err := createNoteBlockStore(ctx, store, fx.trainerUserID, detail.ID, week.ID, week.Days[1].ID, "Rest day", 0); err != nil {
		t.Fatalf("note block: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO mentorix.program_week_day_blocks (program_week_day_id, block_type, sort_order)
		VALUES ($1, 'superset', 1)`, week.Days[2].ID); err != nil {
		t.Fatalf("empty group: %v", err)
	}

	got, err := svc.ProgramAnalytics(ctx, fx.trainerUserID, fx.programID)
	if err != nil {
		t.Fatalf("ProgramAnalytics: %v", err)
	}
	if got.Program.TrainingDaysCount != 1 {
		t.Fatalf("header training_days_count = %d, want 1", got.Program.TrainingDaysCount)
	}
	list, err := svc.ProgramsAnalytics(ctx, fx.trainerUserID, mustProgramsParams(t))
	if err != nil {
		t.Fatalf("ProgramsAnalytics: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].TrainingDaysCount != 1 {
		t.Fatalf("programs list = %+v, want training_days_count 1", list.Items)
	}
}
