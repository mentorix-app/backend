//go:build integration

package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/clienthealth"
)

const healthSource = "ios_healthkit"

// healthDay is the UTC date the given number of days before today.
func healthDay(daysAgo int) time.Time {
	return time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -daysAgo)
}

func stepsDay(daysAgo, steps int) clienthealth.DayValues {
	return clienthealth.DayValues{Date: healthDay(daysAgo), Metrics: clienthealth.Metrics{Steps: &steps}}
}

func listHealth(t *testing.T, store *clienthealth.Store, user uuid.UUID) []clienthealth.Day {
	t.Helper()
	days, err := store.List(context.Background(), user, healthDay(365), healthDay(0))
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	return days
}

func syncHealth(t *testing.T, store *clienthealth.Store, user uuid.UUID, days ...clienthealth.DayValues) {
	t.Helper()
	if err := store.Sync(context.Background(), user, healthSource, days); err != nil {
		t.Fatalf("Sync: %v", err)
	}
}

func healthRows(t *testing.T, pool *pgxpool.Pool, user uuid.UUID) int {
	t.Helper()
	return countRows(t, pool, `SELECT count(*) FROM mentorix.client_health_daily_metrics WHERE client_user_id = $1`, user)
}

// healthFingerprint is every column of every row of one user; rowsFingerprint needs an id column.
func healthFingerprint(t *testing.T, pool *pgxpool.Pool, user uuid.UUID) string {
	t.Helper()
	var sum string
	if err := pool.QueryRow(context.Background(), `SELECT coalesce(string_agg(to_jsonb(x)::text, ',' ORDER BY x.metric_date), '')
		FROM mentorix.client_health_daily_metrics x WHERE client_user_id = $1`, user).Scan(&sum); err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	if sum == "" {
		t.Fatal("no rows, the fingerprint would prove nothing")
	}
	return sum
}

func newHealthUser(t *testing.T, pool *pgxpool.Pool, subject string) uuid.UUID {
	t.Helper()
	return newClientWithIdentity(t, auth.NewStore(pool), auth.ProviderGoogle, subject, "")
}

func TestClientHealthStore_repeatOfADayIsOneRowAndReplacesTheWholeDay(t *testing.T) {
	pool := NewPool(t)
	store := clienthealth.NewStore(pool)
	user := newHealthUser(t, pool, "health-replace")
	steps, energy, resting, avg, sleep, weight := 0, 300, 55, 70, 420, 78.4

	syncHealth(t, store, user, clienthealth.DayValues{Date: healthDay(1), Metrics: clienthealth.Metrics{
		Steps: &steps, ActiveEnergyKcal: &energy, RestingHeartRate: &resting,
		AvgHeartRate: &avg, SleepMinutes: &sleep, BodyWeightKg: &weight,
	}})
	first := listHealth(t, store, user)
	if len(first) != 1 {
		t.Fatalf("days = %+v", first)
	}
	got, err := json.Marshal(first[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, want := range []string{
		`"date":"` + healthDay(1).Format(time.DateOnly) + `"`, `"steps":0`, `"active_energy_kcal":300`,
		`"resting_heart_rate":55`, `"avg_heart_rate":70`, `"sleep_minutes":420`, `"body_weight_kg":78.4,`,
		`"source":"ios_healthkit"`,
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("day = %s, want %s", got, want)
		}
	}
	if first[0].SyncedAt.IsZero() || first[0].SyncedAt.Location() != time.UTC {
		t.Errorf("synced_at = %v", first[0].SyncedAt)
	}

	newSteps := 9000
	if err := store.Sync(context.Background(), user, "android_health_connect", []clienthealth.DayValues{
		{Date: healthDay(1), Metrics: clienthealth.Metrics{Steps: &newSteps}},
	}); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	second := listHealth(t, store, user)
	if len(second) != 1 || healthRows(t, pool, user) != 1 {
		t.Fatalf("days = %+v, want one row", second)
	}
	d := second[0]
	if d.Steps == nil || *d.Steps != 9000 || d.Source != "android_health_connect" {
		t.Errorf("day = %+v", d)
	}
	if d.ActiveEnergyKcal != nil || d.RestingHeartRate != nil || d.AvgHeartRate != nil || d.SleepMinutes != nil || d.BodyWeightKg != nil {
		t.Errorf("absent metrics kept their old values: %+v", d)
	}
	if !d.SyncedAt.After(first[0].SyncedAt) {
		t.Errorf("synced_at did not advance: %v -> %v", first[0].SyncedAt, d.SyncedAt)
	}
}

func TestClientHealthStore_emptyDayRemovesTheRowAndUsersStayApart(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := clienthealth.NewStore(pool)
	user := newHealthUser(t, pool, "health-empty")
	other := newHealthUser(t, pool, "health-empty-other")

	syncHealth(t, store, other, stepsDay(1, 111), stepsDay(2, 222))
	before := healthFingerprint(t, pool, other)
	unchanged := func(after string) {
		t.Helper()
		if got := healthFingerprint(t, pool, other); got != before {
			t.Errorf("another user's rows changed by %s", after)
		}
	}

	syncHealth(t, store, user, stepsDay(3, 3), stepsDay(1, 1), stepsDay(2, 2))
	unchanged("a sync")

	// One empty day, one written day and one empty day that had no row.
	syncHealth(t, store, user, clienthealth.DayValues{Date: healthDay(1)}, stepsDay(2, 20), clienthealth.DayValues{Date: healthDay(9)})
	days := listHealth(t, store, user)
	if len(days) != 2 || days[0].Date != healthDay(3).Format(time.DateOnly) ||
		days[1].Date != healthDay(2).Format(time.DateOnly) || *days[1].Steps != 20 {
		t.Fatalf("days = %+v, want the two days left, oldest first", days)
	}
	unchanged("an empty item")

	// A packet of empty days alone.
	syncHealth(t, store, user, clienthealth.DayValues{Date: healthDay(2)}, clienthealth.DayValues{Date: healthDay(3)})
	if n := healthRows(t, pool, user); n != 0 {
		t.Errorf("rows = %d, want 0", n)
	}
	unchanged("empty days")

	inRange, err := store.List(ctx, other, healthDay(1), healthDay(1))
	if err != nil || len(inRange) != 1 || *inRange[0].Steps != 111 {
		t.Errorf("one-day range = %+v, err = %v", inRange, err)
	}
	empty, err := store.List(ctx, user, healthDay(5), healthDay(0))
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("empty range = %#v, err = %v, want a non-nil empty slice", empty, err)
	}

	syncHealth(t, store, user, stepsDay(1, 1))
	if err := store.DeleteAll(ctx, user); err != nil {
		t.Fatalf("DeleteAll: %v", err)
	}
	if n := healthRows(t, pool, user); n != 0 {
		t.Errorf("rows after delete = %d", n)
	}
	unchanged("a delete")
	if err := store.DeleteAll(ctx, user); err != nil {
		t.Errorf("repeated delete: %v", err)
	}
}

func TestClientHealthStore_missingAccount(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := clienthealth.NewStore(pool)
	gone := uuid.New()

	for name, days := range map[string][]clienthealth.DayValues{
		"with a metric": {stepsDay(1, 1)},
		"only empty":    {{Date: healthDay(1)}},
	} {
		if err := store.Sync(ctx, gone, healthSource, days); !errors.Is(err, clienthealth.ErrUserNotFound) {
			t.Errorf("%s: err = %v, want ErrUserNotFound", name, err)
		}
	}
	if err := store.DeleteAll(ctx, gone); !errors.Is(err, clienthealth.ErrUserNotFound) {
		t.Errorf("delete without an account: err = %v, want ErrUserNotFound", err)
	}
}

func TestClientHealthStore_aFailedWriteKeepsTheDaysItWouldHaveRemoved(t *testing.T) {
	pool := NewPool(t)
	store := clienthealth.NewStore(pool)
	user := newHealthUser(t, pool, "health-rollback")
	syncHealth(t, store, user, stepsDay(1, 1))

	err := store.Sync(context.Background(), user, "fitbit", []clienthealth.DayValues{{Date: healthDay(1)}, stepsDay(2, 2)})
	if err == nil {
		t.Fatal("the source CHECK accepted fitbit")
	}
	if n := healthRows(t, pool, user); n != 1 {
		t.Errorf("rows = %d, want the one day still there", n)
	}
}

// The service and the table refuse the same values at both ends of every range.
func TestClientHealthTable_checksAgreeWithTheService(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	svc := clienthealth.NewServiceWithStore(clienthealth.NewStore(pool))
	user := newHealthUser(t, pool, "health-checks")
	today := healthDay(0).Format(time.DateOnly)

	fields := []struct {
		column string
		set    func(d *clienthealth.PutDay, v float64)
		values []float64
	}{
		{"steps", func(d *clienthealth.PutDay, v float64) { d.Steps = &v },
			[]float64{clienthealth.MinSteps - 1, clienthealth.MinSteps, clienthealth.MaxSteps, clienthealth.MaxSteps + 1}},
		{"active_energy_kcal", func(d *clienthealth.PutDay, v float64) { d.ActiveEnergyKcal = &v },
			[]float64{clienthealth.MinActiveEnergyKcal - 1, clienthealth.MinActiveEnergyKcal, clienthealth.MaxActiveEnergyKcal, clienthealth.MaxActiveEnergyKcal + 1}},
		{"resting_heart_rate", func(d *clienthealth.PutDay, v float64) { d.RestingHeartRate = &v },
			[]float64{clienthealth.MinHeartRate - 1, clienthealth.MinHeartRate, clienthealth.MaxHeartRate, clienthealth.MaxHeartRate + 1}},
		{"avg_heart_rate", func(d *clienthealth.PutDay, v float64) { d.AvgHeartRate = &v },
			[]float64{clienthealth.MinHeartRate - 1, clienthealth.MinHeartRate, clienthealth.MaxHeartRate, clienthealth.MaxHeartRate + 1}},
		{"sleep_minutes", func(d *clienthealth.PutDay, v float64) { d.SleepMinutes = &v },
			[]float64{clienthealth.MinSleepMinutes - 1, clienthealth.MinSleepMinutes, clienthealth.MaxSleepMinutes, clienthealth.MaxSleepMinutes + 1}},
		{"body_weight_kg", func(d *clienthealth.PutDay, v float64) { d.BodyWeightKg = &v },
			[]float64{19.99, 19.994, 19.996, 20, 400, 400.004, 400.006, 400.01}},
	}
	for _, f := range fields {
		if constraintDef(t, pool, "client_health_daily_metrics_"+f.column+"_check") == "" {
			t.Fatalf("no CHECK on %s", f.column)
		}
		for _, v := range f.values {
			execSQL(t, pool, "clear", `DELETE FROM mentorix.client_health_daily_metrics`)
			_, dbErr := pool.Exec(ctx, `INSERT INTO mentorix.client_health_daily_metrics
				(client_user_id, metric_date, source, `+f.column+`) VALUES ($1, $2::date, 'ios_healthkit', $3::numeric)`,
				user, today, v)
			execSQL(t, pool, "clear", `DELETE FROM mentorix.client_health_daily_metrics`)
			day := clienthealth.PutDay{Date: today}
			f.set(&day, v)
			svcErr := svc.Sync(ctx, user, clienthealth.PutRequest{Source: healthSource, Items: []clienthealth.PutDay{day}})
			if svcErr != nil && !errors.Is(svcErr, clienthealth.ErrValidation) {
				t.Errorf("%s = %v: the service passed it and the store failed: %v", f.column, v, svcErr)
				continue
			}
			if (svcErr == nil) != (dbErr == nil) {
				t.Errorf("%s = %v: service err = %v, database err = %v", f.column, v, svcErr, dbErr)
			}
		}
	}

	for _, source := range clienthealth.Sources {
		execSQL(t, pool, source, `INSERT INTO mentorix.client_health_daily_metrics
			(client_user_id, metric_date, source, steps) VALUES ($1, '2020-01-01'::date + $2::int, $3, 1)`,
			user, len(source), source)
	}
	for constraint, query := range map[string]string{
		"client_health_daily_metrics_source_check": `INSERT INTO mentorix.client_health_daily_metrics
			(client_user_id, metric_date, source, steps) VALUES ($1, '2021-01-01', 'fitbit', 1)`,
		"client_health_daily_metrics_has_metric_check": `INSERT INTO mentorix.client_health_daily_metrics
			(client_user_id, metric_date, source) VALUES ($1, '2021-01-02', 'ios_healthkit')`,
	} {
		if _, err := pool.Exec(ctx, query, user); err == nil || !strings.Contains(err.Error(), constraint) {
			t.Errorf("error = %v, want a violation of %s", err, constraint)
		}
	}
}

// The sync and the delete take the caller's user row first, so they wait for whoever holds it
// and another user does not.
func TestClientHealthStore_writesWaitForTheCallersUserRow(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := clienthealth.NewStore(pool)
	user := newHealthUser(t, pool, "health-lock")
	other := newHealthUser(t, pool, "health-lock-other")
	syncHealth(t, store, user, stepsDay(1, 1))

	for name, op := range map[string]func() error{
		"sync": func() error {
			return store.Sync(ctx, user, healthSource, []clienthealth.DayValues{stepsDay(1, 2)})
		},
		"delete": func() error { return store.DeleteAll(ctx, user) },
	} {
		tx := holdTx(t, pool)
		mustExec(t, tx, `SELECT 1 FROM mentorix.users WHERE id = $1 FOR NO KEY UPDATE`, user)
		done := startWaiting(t, pool, op)
		syncHealth(t, store, other, stepsDay(1, 7))
		if err := finish(t, tx, done); err != nil {
			t.Errorf("%s after the row was released: %v", name, err)
		}
	}
}

// A sync that meets the account's deletion answers user_not_found, not a foreign key error.
func TestClientHealthStore_syncDuringAccountDeletion(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := clienthealth.NewStore(pool)
	user := newHealthUser(t, pool, "health-gone")
	syncHealth(t, store, user, stepsDay(1, 1))

	for _, name := range []string{"sync", "delete"} {
		tx := holdTx(t, pool)
		mustExec(t, tx, `SELECT 1 FROM mentorix.users WHERE id = $1 FOR UPDATE`, user)
		done := startWaiting(t, pool, func() error {
			if name == "sync" {
				return store.Sync(ctx, user, healthSource, []clienthealth.DayValues{stepsDay(2, 2)})
			}
			return store.DeleteAll(ctx, user)
		})
		if name == "sync" {
			mustExec(t, tx, `DELETE FROM mentorix.users WHERE id = $1`, user)
			if err := finish(t, tx, done); !errors.Is(err, clienthealth.ErrUserNotFound) {
				t.Errorf("sync: err = %v, want ErrUserNotFound", err)
			}
			user = newHealthUser(t, pool, "health-gone-2")
			continue
		}
		mustExec(t, tx, `DELETE FROM mentorix.users WHERE id = $1`, user)
		if err := finish(t, tx, done); !errors.Is(err, clienthealth.ErrUserNotFound) {
			t.Errorf("delete: err = %v, want ErrUserNotFound", err)
		}
		if n := healthRows(t, pool, user); n != 0 {
			t.Errorf("rows of the deleted account = %d", n)
		}
	}
}

// Syncs with opposite item order, a delete and the account's deletion run at once, many
// times over: no deadlock and no error other than the missing account.
func TestClientHealthStore_concurrentWritesDoNotDeadlock(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := clienthealth.NewStore(pool)
	users := auth.NewStore(pool)

	var forward []clienthealth.DayValues
	for i := range clienthealth.MaxItems {
		forward = append(forward, stepsDay(i, i))
	}
	backward := slices.Clone(forward)
	slices.Reverse(backward)
	// Empty days go through the delete statement, so both statements meet in each sync.
	mixed := slices.Clone(backward)
	for i := 0; i < len(mixed); i += 2 {
		mixed[i] = clienthealth.DayValues{Date: mixed[i].Date}
	}

	run := func(ops ...func() error) []error {
		start := make(chan struct{})
		results := make(chan error, len(ops))
		for _, op := range ops {
			go func() {
				<-start
				results <- op()
			}()
		}
		close(start)
		errs := make([]error, 0, len(ops))
		for range ops {
			errs = append(errs, <-results)
		}
		return errs
	}

	for i := range 20 {
		user := newHealthUser(t, pool, "health-race-"+uuid.NewString())
		syncOp := func(days []clienthealth.DayValues) func() error {
			return func() error { return store.Sync(ctx, user, healthSource, days) }
		}
		wipe := func() error { return store.DeleteAll(ctx, user) }

		for _, err := range run(syncOp(forward), syncOp(backward), syncOp(mixed), wipe) {
			if err != nil {
				t.Fatalf("round %d: %v", i, err)
			}
		}
		deletion := func() error {
			_, err := users.DeleteClientAccount(ctx, user, "")
			return err
		}
		for _, err := range run(syncOp(forward), syncOp(backward), wipe, deletion) {
			if err != nil && !errors.Is(err, clienthealth.ErrUserNotFound) {
				t.Fatalf("round %d with the account deletion: %v", i, err)
			}
		}
		if n := healthRows(t, pool, user); n != 0 {
			t.Fatalf("round %d: rows of the deleted account = %d", i, n)
		}
	}
}
