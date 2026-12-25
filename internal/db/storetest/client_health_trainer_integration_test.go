//go:build integration

package storetest

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/clienthealth"
	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	httpx "mentorix-backend/internal/http"
)

// trainerHealthEnv is a trainer with one actively linked client who has two synced days
// and has not switched sharing on.
type trainerHealthEnv struct {
	appInviteEnv
	store                        *clienthealth.Store
	trainerUser, trainer, client uuid.UUID
}

func newTrainerHealthEnv(t *testing.T) trainerHealthEnv {
	t.Helper()
	env := trainerHealthEnv{appInviteEnv: newAppInviteEnv(t)}
	env.store = clienthealth.NewStore(env.pool)
	env.trainerUser = env.appInviteEnv.trainer(t, "health-trainer@test.com", "Trainer")
	env.trainer = trainerRowID(t, env.pool, env.trainerUser)
	env.client = newHealthUser(t, env.pool, "health-trainer-client")
	insertLinkAt(t, env.pool, env.trainerUser, env.client, "active", time.Now().UTC())
	syncHealth(t, env.store, env.client, stepsDay(2, 222), stepsDay(1, 111))
	return env
}

func (e trainerHealthEnv) share(t *testing.T, on bool) {
	t.Helper()
	if err := e.svc.SetSharesHealth(context.Background(), e.client, e.trainer, on); err != nil {
		t.Fatalf("set sharing %v: %v", on, err)
	}
}

func (e trainerHealthEnv) block(t *testing.T) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(), `UPDATE mentorix.trainer_clients
		SET status = 'blocked', blocked_at = now() WHERE client_user_id = $1`, e.client); err != nil {
		t.Fatalf("block: %v", err)
	}
}

func (e trainerHealthEnv) list(trainerUser, client uuid.UUID) ([]clienthealth.Day, error) {
	return e.store.ListForTrainer(context.Background(), trainerUser, client, healthDay(365), healthDay(0))
}

func (e trainerHealthEnv) wantRefused(t *testing.T, trainerUser, client uuid.UUID, want error) {
	t.Helper()
	days, err := e.list(trainerUser, client)
	if !errors.Is(err, want) || len(days) != 0 {
		t.Fatalf("days = %+v, err = %v, want %v and no days", days, err, want)
	}
}

func daySteps(days []clienthealth.Day) []int {
	out := make([]int, 0, len(days))
	for _, d := range days {
		if d.Steps != nil {
			out = append(out, *d.Steps)
		}
	}
	return out
}

func (e trainerHealthEnv) wantSteps(t *testing.T, want ...int) {
	t.Helper()
	days, err := e.list(e.trainerUser, e.client)
	if err != nil || !slices.Equal(daySteps(days), want) {
		t.Fatalf("days = %+v, err = %v, want steps %v", days, err, want)
	}
}

func TestTrainerHealth_neverShared(t *testing.T) {
	env := newTrainerHealthEnv(t)
	env.wantRefused(t, env.trainerUser, env.client, clienthealth.ErrSharingDisabled)
}

// The days were synced before the consent, and the trainer sees them all, oldest first.
func TestTrainerHealth_sharedShowsTheStoredHistoryInOrder(t *testing.T) {
	env := newTrainerHealthEnv(t)
	syncHealth(t, env.store, env.client, stepsDay(200, 200))
	env.share(t, true)
	env.wantSteps(t, 200, 222, 111)

	days, err := env.list(env.trainerUser, env.client)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	own := listHealth(t, env.store, env.client)
	if len(days) != 3 || days[0].Date != healthDay(200).Format(time.DateOnly) || days[0].Source != healthSource ||
		!days[0].SyncedAt.Equal(own[0].SyncedAt) || days[0].SyncedAt.Location() != time.UTC {
		t.Fatalf("days = %+v, want the owner's own items %+v", days, own)
	}
}

func TestTrainerHealth_everyMetricComesThrough(t *testing.T) {
	env := newTrainerHealthEnv(t)
	env.share(t, true)
	steps, energy, resting, avg, sleep, weight := 0, 300, 55, 70, 420, 78.45
	syncHealth(t, env.store, env.client, clienthealth.DayValues{Date: healthDay(0), Metrics: clienthealth.Metrics{
		Steps: &steps, ActiveEnergyKcal: &energy, RestingHeartRate: &resting,
		AvgHeartRate: &avg, SleepMinutes: &sleep, BodyWeightKg: &weight,
	}})
	days, err := env.store.ListForTrainer(context.Background(), env.trainerUser, env.client, healthDay(0), healthDay(0))
	if err != nil || len(days) != 1 {
		t.Fatalf("days = %+v, err = %v", days, err)
	}
	got, want := days[0], listHealth(t, env.store, env.client)
	if !reflect.DeepEqual(got, want[len(want)-1]) {
		t.Fatalf("day = %+v, want %+v", got, want[len(want)-1])
	}
}

func TestTrainerHealth_rangeEndsAreIncludedAndAnEmptyRangeIsNotARefusal(t *testing.T) {
	env := newTrainerHealthEnv(t)
	syncHealth(t, env.store, env.client, stepsDay(5, 5), stepsDay(4, 4), stepsDay(3, 3))
	env.share(t, true)
	ctx := context.Background()

	days, err := env.store.ListForTrainer(ctx, env.trainerUser, env.client, healthDay(4), healthDay(2))
	if err != nil || !slices.Equal(daySteps(days), []int{4, 3, 222}) {
		t.Fatalf("days = %+v, err = %v, want both ends included", days, err)
	}
	days, err = env.store.ListForTrainer(ctx, env.trainerUser, env.client, healthDay(30), healthDay(20))
	if err != nil || days == nil || len(days) != 0 {
		t.Fatalf("days = %#v, err = %v, want an empty list", days, err)
	}
}

func TestTrainerHealth_switchedOffAgain(t *testing.T) {
	env := newTrainerHealthEnv(t)
	env.share(t, true)
	env.wantSteps(t, 222, 111)
	env.share(t, false)
	env.wantRefused(t, env.trainerUser, env.client, clienthealth.ErrSharingDisabled)
}

func TestTrainerHealth_blockedWithTheFlagStillOn(t *testing.T) {
	env := newTrainerHealthEnv(t)
	env.share(t, true)
	env.block(t)
	if shares, _ := sharingState(t, env.pool, env.trainerUser, env.client); !shares {
		t.Fatal("the flag is off, the test proves nothing")
	}
	env.wantRefused(t, env.trainerUser, env.client, clienthealth.ErrSharingDisabled)
}

func TestTrainerHealth_noLinkIsNotFound(t *testing.T) {
	env := newTrainerHealthEnv(t)
	env.share(t, true)
	other := env.appInviteEnv.trainer(t, "health-other-trainer@test.com", "Other")
	env.wantRefused(t, other, env.client, clienthealth.ErrClientNotFound)
	env.wantRefused(t, env.trainerUser, uuid.New(), clienthealth.ErrClientNotFound)

	// The other trainer's own client shares with them; that opens nothing else.
	theirs := newHealthUser(t, env.pool, "health-other-client")
	insertLinkAt(t, env.pool, other, theirs, "active", time.Now().UTC())
	if err := env.svc.SetSharesHealth(context.Background(), theirs, trainerRowID(t, env.pool, other), true); err != nil {
		t.Fatalf("share: %v", err)
	}
	env.wantRefused(t, other, env.client, clienthealth.ErrClientNotFound)
	env.wantRefused(t, env.trainerUser, theirs, clienthealth.ErrClientNotFound)
}

// Consent belongs to one link: sharing with one trainer does not open the data to a second.
func TestTrainerHealth_consentIsPerLink(t *testing.T) {
	env := newTrainerHealthEnv(t)
	second := env.appInviteEnv.trainer(t, "health-second-trainer@test.com", "Second")
	insertLinkAt(t, env.pool, second, env.client, "active", time.Now().UTC())
	env.share(t, true)
	env.wantSteps(t, 222, 111)
	env.wantRefused(t, second, env.client, clienthealth.ErrSharingDisabled)
}

// The statement itself returns no health value without consent; nothing is left for Go to drop.
func TestTrainerHealthQuery_yieldsNoMetricWithoutConsent(t *testing.T) {
	env := newTrainerHealthEnv(t)
	q := sqlc.New(env.pool)
	query := func() []sqlc.ListTrainerClientHealthDaysRow {
		rows, err := q.ListTrainerClientHealthDays(context.Background(), sqlc.ListTrainerClientHealthDaysParams{
			TrainerUserID: pgconv.ToPGUUID(env.trainerUser),
			ClientUserID:  pgconv.ToPGUUID(env.client),
			FromDate:      pgtype.Date{Time: healthDay(365), Valid: true},
			ToDate:        pgtype.Date{Time: healthDay(0), Valid: true},
		})
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		return rows
	}
	wantBare := func(state string) {
		t.Helper()
		rows := query()
		want := []sqlc.ListTrainerClientHealthDaysRow{{}}
		if !reflect.DeepEqual(rows, want) {
			t.Fatalf("%s: rows = %+v, want one row holding nothing but shared = false", state, rows)
		}
	}
	wantBare("never shared")
	env.share(t, true)
	if rows := query(); len(rows) != 2 || !rows[0].Shared || rows[0].Steps == nil {
		t.Fatalf("shared: rows = %+v", rows)
	}
	env.block(t)
	wantBare("blocked")
}

func TestTrainerHealthHTTP_rolesAndAnswers(t *testing.T) {
	env := newTrainerHealthEnv(t)
	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	clienthealth.NewHandlers(clienthealth.NewService(env.pool), auth.TrainerMiddleware(env.pool), clientTrainersSecret).Mount(e)

	admin := newHealthUser(t, env.pool, "health-admin")
	// The admin role excludes every other one.
	for _, stmt := range []string{
		`DELETE FROM mentorix.user_roles WHERE user_id = $1`,
		`INSERT INTO mentorix.user_roles (user_id, role) VALUES ($1, 'admin')`,
	} {
		if _, err := env.pool.Exec(context.Background(), stmt, admin); err != nil {
			t.Fatalf("make admin: %v", err)
		}
	}
	get := func(caller uuid.UUID) *httptest.ResponseRecorder {
		target := "/trainer/clients/" + env.client.String() + "/health?from=" +
			healthDay(30).Format(time.DateOnly) + "&to=" + healthDay(0).Format(time.DateOnly)
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set(echo.HeaderAuthorization, avatarBearerWith(t, caller, clientTrainersSecret))
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}
	want := func(rec *httptest.ResponseRecorder, status int, part string) {
		t.Helper()
		if rec.Code != status || !strings.Contains(rec.Body.String(), part) {
			t.Fatalf("status = %d body = %s, want %d with %s", rec.Code, rec.Body, status, part)
		}
		if status != http.StatusOK && strings.Contains(rec.Body.String(), "222") {
			t.Fatalf("a refusal carries a value: %s", rec.Body)
		}
	}

	want(get(env.trainerUser), http.StatusForbidden, `"code":"sharing_disabled"`)
	env.share(t, true)
	want(get(env.trainerUser), http.StatusOK, `"steps":222`)
	// The owner is no trainer, and an admin has no way to the data.
	want(get(env.client), http.StatusForbidden, `"code":"forbidden"`)
	want(get(admin), http.StatusForbidden, `"code":"forbidden"`)
	other := env.appInviteEnv.trainer(t, "health-http-other@test.com", "Other")
	want(get(other), http.StatusNotFound, `"code":"client_not_found"`)
}
