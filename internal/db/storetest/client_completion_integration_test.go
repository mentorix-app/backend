//go:build integration

package storetest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/clientcompletion"
	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/program"
)

func completionsEcho(f appFixture) *echo.Echo {
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	clientcompletion.NewHandlers(clientcompletion.NewService(f.env.pool), clientAppSecret).Mount(e)
	return e
}

// insertCompletion writes a completion row directly, so a test controls the time, source,
// cycle and day of the mark.
func (f appFixture) insertCompletion(t *testing.T, client, trainerID uuid.UUID, at time.Time, source string, cycle, dayKey uuid.UUID, programID *uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := f.env.pool.QueryRow(context.Background(), `
INSERT INTO mentorix.client_workout_completions (
  client_user_id, trainer_id, completed_at, program_id, completion_cycle_id, day_key,
  week_number, day_number, program_name, program_name_ru, day_snapshot, result_text, source
) VALUES ($1, $2, $3, $4, $5, $6, 3, 4, 'Snap', 'Снимок', '{"blocks":[]}', 'text of the mark', $7)
RETURNING id`, client, trainerID, at, programID, cycle, dayKey, source).Scan(&id)
	if err != nil {
		t.Fatalf("insert completion: %v", err)
	}
	return id
}

func (f appFixture) comment(t *testing.T, completionID, trainerID uuid.UUID, text string, at time.Time) {
	t.Helper()
	if _, err := f.env.pool.Exec(context.Background(), `
INSERT INTO mentorix.client_workout_completion_comments (client_workout_completion_id, trainer_id, comment_text, created_at)
VALUES ($1, $2, $3, $4)`, completionID, trainerID, text, at); err != nil {
		t.Fatalf("insert comment: %v", err)
	}
}

// secondTrainer links clientX to a second trainer named name and returns the trainer id.
func (f appFixture) secondTrainer(t *testing.T, email, name string) uuid.UUID {
	t.Helper()
	_, trainerID := newTrainerWithID(t, f.env.pool, email, name)
	if _, err := f.env.pool.Exec(context.Background(), `
INSERT INTO mentorix.trainer_clients (trainer_id, client_user_id, status) VALUES ($1, $2, 'active')`, trainerID, f.clientX); err != nil {
		t.Fatalf("link second trainer: %v", err)
	}
	return trainerID
}

func listCompletions(t *testing.T, e *echo.Echo, user uuid.UUID, from, to time.Time) []clientcompletion.Item {
	t.Helper()
	q := url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}
	code, body := callAs(t, e, user, http.MethodGet, "/client/completions?"+q.Encode(), "")
	if code != http.StatusOK {
		t.Fatalf("list: %d %s", code, body)
	}
	var resp clientcompletion.ListResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if resp.Items == nil {
		t.Fatalf("items is null: %s", body)
	}
	return resp.Items
}

func getCompletion(t *testing.T, e *echo.Echo, user, id uuid.UUID) (int, string) {
	t.Helper()
	return callAs(t, e, user, http.MethodGet, "/client/completions/"+id.String(), "")
}

var (
	day0 = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	day9 = day0.AddDate(0, 0, 30)
)

func TestClientCompletions_manyTrainersBothSourcesNewestFirst(t *testing.T) {
	f := newAppFixture(t, "cc-many")
	e := completionsEcho(f)
	trainer2 := f.secondTrainer(t, "cc-many-2@test.com", "Coach Two")
	program := f.programID
	older := f.insertCompletion(t, f.clientX, f.trainerID, day0.Add(48*time.Hour), "telegram", uuid.New(), uuid.New(), &program)
	newer := f.insertCompletion(t, f.clientX, trainer2, day0.Add(72*time.Hour), "app", uuid.New(), uuid.New(), nil)
	// Same instant: the larger id comes first.
	tieA := f.insertCompletion(t, f.clientX, f.trainerID, day0.Add(96*time.Hour), "app", uuid.New(), uuid.New(), &program)
	tieB := f.insertCompletion(t, f.clientX, f.trainerID, day0.Add(96*time.Hour), "telegram", uuid.New(), uuid.New(), &program)
	f.insertCompletion(t, f.clientY, f.trainerID, day0.Add(60*time.Hour), "app", uuid.New(), uuid.New(), &program)

	items := listCompletions(t, e, f.clientX, day0, day9)

	first, second := tieA, tieB
	if tieB.String() > tieA.String() {
		first, second = tieB, tieA
	}
	want := []uuid.UUID{first, second, newer, older}
	if len(items) != len(want) {
		t.Fatalf("got %d items, want %d: %+v", len(items), len(want), items)
	}
	for i, id := range want {
		if items[i].CompletionID != id {
			t.Fatalf("item %d = %s, want %s", i, items[i].CompletionID, id)
		}
	}
	got := items[2]
	if got.TrainerID != trainer2 || got.TrainerDisplayName != "Coach Two" || got.ProgramID != nil {
		t.Fatalf("second trainer item = %+v", got)
	}
	if got.ProgramName != "Snap" || got.ProgramNameRu != "Снимок" || got.WeekNumber != 3 || got.DayNumber != 4 || got.ResultText != "text of the mark" {
		t.Fatalf("snapshot fields = %+v", got)
	}
	if !got.CompletedAt.Equal(day0.Add(72*time.Hour)) || got.CompletedAt.Location() != time.UTC {
		t.Fatalf("completed_at = %v", got.CompletedAt)
	}
	if items[3].TrainerDisplayName != "Coach Max" || items[3].TrainerComment != nil || len(items[3].LeaderboardResults) != 0 {
		t.Fatalf("first trainer item = %+v", items[3])
	}
}

func TestClientCompletions_emptyWindowIsAnEmptyArray(t *testing.T) {
	f := newAppFixture(t, "cc-empty")
	code, body := callAs(t, completionsEcho(f), f.clientX, http.MethodGet,
		"/client/completions?from=2026-11-01T00:00:00Z&to=2026-11-02T00:00:00Z", "")
	if code != http.StatusOK || body != `{"items":[]}` {
		t.Fatalf("%d %s", code, body)
	}
}

func TestClientCompletions_windowIsFromInclusiveToExclusive(t *testing.T) {
	f := newAppFixture(t, "cc-window")
	e := completionsEcho(f)
	from, to := day0, day0.Add(24*time.Hour)
	before := f.insertCompletion(t, f.clientX, f.trainerID, from.Add(-time.Second), "app", uuid.New(), uuid.New(), nil)
	atFrom := f.insertCompletion(t, f.clientX, f.trainerID, from, "app", uuid.New(), uuid.New(), nil)
	inside := f.insertCompletion(t, f.clientX, f.trainerID, to.Add(-time.Second), "app", uuid.New(), uuid.New(), nil)
	atTo := f.insertCompletion(t, f.clientX, f.trainerID, to, "app", uuid.New(), uuid.New(), nil)

	items := listCompletions(t, e, f.clientX, from, to)

	if len(items) != 2 || items[0].CompletionID != inside || items[1].CompletionID != atFrom {
		t.Fatalf("items = %+v, want [inside, atFrom] (not %s or %s)", items, before, atTo)
	}
}

func TestClientCompletions_onlyActiveLinks(t *testing.T) {
	f := newAppFixture(t, "cc-links")
	e := completionsEcho(f)
	blocked := f.secondTrainer(t, "cc-links-blocked@test.com", "Blocked")
	removed := f.secondTrainer(t, "cc-links-removed@test.com", "Removed")
	kept := f.insertCompletion(t, f.clientX, f.trainerID, day0.Add(time.Hour), "app", uuid.New(), uuid.New(), nil)
	gone1 := f.insertCompletion(t, f.clientX, blocked, day0.Add(2*time.Hour), "app", uuid.New(), uuid.New(), nil)
	gone2 := f.insertCompletion(t, f.clientX, removed, day0.Add(3*time.Hour), "telegram", uuid.New(), uuid.New(), nil)
	ctx := context.Background()
	if _, err := f.env.pool.Exec(ctx, `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE trainer_id = $1 AND client_user_id = $2`, blocked, f.clientX); err != nil {
		t.Fatal(err)
	}
	if _, err := f.env.pool.Exec(ctx, `DELETE FROM mentorix.trainer_clients WHERE trainer_id = $1 AND client_user_id = $2`, removed, f.clientX); err != nil {
		t.Fatal(err)
	}

	items := listCompletions(t, e, f.clientX, day0, day9)
	if len(items) != 1 || items[0].CompletionID != kept {
		t.Fatalf("items = %+v, want only %s", items, kept)
	}
	for _, id := range []uuid.UUID{gone1, gone2} {
		code, body := getCompletion(t, e, f.clientX, id)
		if code != http.StatusNotFound || !strings.Contains(body, `"code":"not_found"`) {
			t.Fatalf("single %s: %d %s", id, code, body)
		}
	}
	if code, _ := getCompletion(t, e, f.clientX, kept); code != http.StatusOK {
		t.Fatalf("single kept: %d", code)
	}
}

func TestClientCompletions_someoneElsesAndUnknownAre404(t *testing.T) {
	f := newAppFixture(t, "cc-owner")
	e := completionsEcho(f)
	mine := f.insertCompletion(t, f.clientX, f.trainerID, day0.Add(time.Hour), "app", uuid.New(), uuid.New(), nil)

	if code, body := getCompletion(t, e, f.clientY, mine); code != http.StatusNotFound || !strings.Contains(body, `"code":"not_found"`) {
		t.Fatalf("clientY reading clientX's mark: %d %s", code, body)
	}
	if code, _ := getCompletion(t, e, f.clientX, uuid.New()); code != http.StatusNotFound {
		t.Fatalf("unknown id: %d", code)
	}
	if got := listCompletions(t, e, f.clientY, day0, day9); len(got) != 0 {
		t.Fatalf("clientY sees %+v", got)
	}
}

func TestClientCompletions_isCurrentCycle(t *testing.T) {
	f := newAppFixture(t, "cc-cycle")
	e := completionsEcho(f)
	ctx := context.Background()
	v := f.view(t, f.clientX)
	cycle := v.Assignment.CompletionCycleID
	day1, day2 := v.Program.Weeks[0].Days[0].DayKey, v.Program.Weeks[0].Days[1].DayKey
	now := time.Now().UTC()

	// Marked through the service in the current cycle: the day is in the version.
	current, err := f.env.svc.CompleteClientDay(ctx, f.clientX, f.trainerID, requestFor(v, day1, "now"))
	if err != nil {
		t.Fatalf("mark: %v", err)
	}
	// An older cycle holding a day that is still in the version.
	older := f.insertCompletion(t, f.clientX, f.trainerID, now.Add(-time.Hour), "app", uuid.New(), day2, nil)
	// The current cycle, but the day is not in the assigned version.
	missingDay := f.insertCompletion(t, f.clientX, f.trainerID, now.Add(-2*time.Hour), "telegram", cycle, uuid.New(), nil)
	// A trainer with no assignment at all.
	trainer2 := f.secondTrainer(t, "cc-cycle-2@test.com", "Coach Two")
	noAssignment := f.insertCompletion(t, f.clientX, trainer2, now.Add(-3*time.Hour), "app", uuid.New(), day1, nil)

	items := listCompletions(t, e, f.clientX, now.Add(-24*time.Hour), now.Add(time.Hour))

	flags := map[uuid.UUID]bool{}
	for _, it := range items {
		flags[it.CompletionID] = it.IsCurrentCycle
	}
	if len(flags) != 4 {
		t.Fatalf("items = %+v", items)
	}
	if !flags[current.ID] || flags[older] || flags[missingDay] || flags[noAssignment] {
		t.Fatalf("is_current_cycle = %v; want only %s true", flags, current.ID)
	}
	code, body := getCompletion(t, e, f.clientX, missingDay)
	if code != http.StatusOK || !strings.Contains(body, `"is_current_cycle":false`) {
		t.Fatalf("single: %d %s", code, body)
	}
}

// After a reassignment the new cycle starts: marks of the first assignment are not current,
// and the list holds each mark once.
func TestClientCompletions_afterReassignmentOldMarksAreNotCurrentAndNotDuplicated(t *testing.T) {
	f := newAppFixture(t, "cc-reassign")
	ctx := context.Background()
	v := f.view(t, f.clientX)
	mark, err := f.env.svc.CompleteClientDay(ctx, f.clientX, f.trainerID, requestFor(v, firstDayKey(t, v), "first program"))
	if err != nil {
		t.Fatalf("mark: %v", err)
	}
	second := f.publishSecondProgram(t, "cc-reassign")
	if _, err := program.NewStore(f.env.pool).SetClientProgramAssignment(ctx, f.trainerUserID, f.trainerID, f.clientX, &second); err != nil {
		t.Fatalf("reassign: %v", err)
	}

	items := listCompletions(t, completionsEcho(f), f.clientX, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))

	if len(items) != 1 || items[0].CompletionID != mark.ID || items[0].IsCurrentCycle {
		t.Fatalf("items = %+v, want the one old mark, not current", items)
	}
}

func TestClientCompletions_deletedProgramKeepsTheMark(t *testing.T) {
	f := newAppFixture(t, "cc-nullprog")
	e := completionsEcho(f)
	id := f.insertCompletion(t, f.clientX, f.trainerID, day0.Add(time.Hour), "app", uuid.New(), uuid.New(), nil)

	code, body := getCompletion(t, e, f.clientX, id)

	// program_id is NULL on the row, as ON DELETE SET NULL leaves it after the program is deleted.
	if code != http.StatusOK || !strings.Contains(body, `"program_id":null`) || !strings.Contains(body, `"program_name":"Snap"`) {
		t.Fatalf("%d %s", code, body)
	}
}

func TestClientCompletions_trainerComment(t *testing.T) {
	f := newAppFixture(t, "cc-comment")
	e := completionsEcho(f)
	withComment := f.insertCompletion(t, f.clientX, f.trainerID, day0.Add(2*time.Hour), "app", uuid.New(), uuid.New(), nil)
	without := f.insertCompletion(t, f.clientX, f.trainerID, day0.Add(time.Hour), "app", uuid.New(), uuid.New(), nil)
	at := day0.Add(5 * time.Hour)
	f.comment(t, withComment, f.trainerID, "Well done", at)

	items := listCompletions(t, e, f.clientX, day0, day9)

	if len(items) != 2 || items[0].CompletionID != withComment || items[1].CompletionID != without {
		t.Fatalf("items = %+v", items)
	}
	c := items[0].TrainerComment
	if c == nil || c.Text != "Well done" || !c.CreatedAt.Equal(at) {
		t.Fatalf("comment = %+v", c)
	}
	if items[1].TrainerComment != nil {
		t.Fatalf("comment of the unanswered mark = %+v", items[1].TrainerComment)
	}
	code, body := getCompletion(t, e, f.clientX, without)
	if code != http.StatusOK || !strings.Contains(body, `"trainer_comment":null`) || !strings.Contains(body, `"leaderboard_results":[]`) {
		t.Fatalf("single without comment: %d %s", code, body)
	}
}
