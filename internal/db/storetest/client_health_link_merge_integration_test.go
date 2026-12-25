//go:build integration

package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/clienthealth"
)

// seedHealthDay stores a day with every column set and a synced_at in the past, so a move
// that rewrote any of them would show.
func seedHealthDay(t *testing.T, pool *pgxpool.Pool, user uuid.UUID, date, source string, steps int) {
	t.Helper()
	execSQL(t, pool, "health day", `INSERT INTO mentorix.client_health_daily_metrics
		(client_user_id, metric_date, steps, active_energy_kcal, resting_heart_rate, avg_heart_rate,
		 sleep_minutes, body_weight_kg, source, synced_at)
		VALUES ($1, $2::text::date, $3, 300, 55, 70, 420, 78.45, $4, '2026-01-02 03:04:05.123456+00')`,
		user, date, steps, source)
}

// healthColumns is every column but the owner of one user's days, oldest first.
func healthColumns(t *testing.T, pool *pgxpool.Pool, user uuid.UUID) string {
	t.Helper()
	var out string
	if err := pool.QueryRow(context.Background(), `SELECT coalesce(
			string_agg((to_jsonb(x) - 'client_user_id')::text, ',' ORDER BY x.metric_date), '')
		FROM mentorix.client_health_daily_metrics x WHERE client_user_id = $1`, user).Scan(&out); err != nil {
		t.Fatalf("health columns: %v", err)
	}
	return out
}

func allHealthRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return countRows(t, pool, `SELECT count(*) FROM mentorix.client_health_daily_metrics`)
}

// Linking a Telegram that already has an account deletes the app account. Its health days
// move to the account that stays.
func TestClientHealth_telegramLinkMergeMovesDays(t *testing.T) {
	pool := NewPool(t)
	store := auth.NewStore(pool)
	bot := newClientWithIdentity(t, store, auth.ProviderTelegram, "tg-health", "")
	app := newClientWithIdentity(t, store, auth.ProviderGoogle, "g-health", "")
	seedHealthDay(t, pool, app, "2026-12-01", "ios_healthkit", 1000)
	seedHealthDay(t, pool, app, "2026-12-02", "android_health_connect", 2000)
	moved := healthColumns(t, pool, app)

	kept, err := store.LinkTelegram(context.Background(), app, "tg-health")

	if err != nil || kept != bot {
		t.Fatalf("LinkTelegram = %v, %v, want the bot account", kept, err)
	}
	if got := healthColumns(t, pool, bot); got != moved {
		t.Errorf("days of the bot account = %s\nwant %s", got, moved)
	}
	if n := allHealthRows(t, pool); n != 2 {
		t.Errorf("health rows = %d, want 2, none under the deleted user", n)
	}
}

// A device that still holds the merged account's token must not be told its delete worked,
// as the days live on under the surviving account.
func TestClientHealth_deleteByTheMergedAccountKeepsTheMovedDays(t *testing.T) {
	pool := NewPool(t)
	store := auth.NewStore(pool)
	bot := newClientWithIdentity(t, store, auth.ProviderTelegram, "tg-health", "")
	app := newClientWithIdentity(t, store, auth.ProviderGoogle, "g-health", "")
	seedHealthDay(t, pool, app, "2026-12-01", "ios_healthkit", 1000)
	moved := healthColumns(t, pool, app)
	if kept, err := store.LinkTelegram(context.Background(), app, "tg-health"); err != nil || kept != bot {
		t.Fatalf("LinkTelegram = %v, %v, want the bot account", kept, err)
	}

	err := clienthealth.NewStore(pool).DeleteAll(context.Background(), app)

	if !errors.Is(err, clienthealth.ErrUserNotFound) {
		t.Errorf("DeleteAll of the merged account = %v, want ErrUserNotFound", err)
	}
	if got := healthColumns(t, pool, bot); got != moved {
		t.Errorf("days of the bot account = %s\nwant %s", got, moved)
	}
}

func TestClientHealth_telegramLinkMergeKeepsTheSurvivorsDay(t *testing.T) {
	pool := NewPool(t)
	store := auth.NewStore(pool)
	bot := newClientWithIdentity(t, store, auth.ProviderTelegram, "tg-health", "")
	app := newClientWithIdentity(t, store, auth.ProviderGoogle, "g-health", "")
	seedHealthDay(t, pool, bot, "2026-12-02", "android_health_connect", 7)
	survivors := healthColumns(t, pool, bot)
	seedHealthDay(t, pool, app, "2026-12-01", "ios_healthkit", 1000)
	onlyApps := healthColumns(t, pool, app)
	seedHealthDay(t, pool, app, "2026-12-02", "ios_healthkit", 2000)

	if kept, err := store.LinkTelegram(context.Background(), app, "tg-health"); err != nil || kept != bot {
		t.Fatalf("LinkTelegram = %v, %v, want the bot account", kept, err)
	}

	if got, want := healthColumns(t, pool, bot), onlyApps+","+survivors; got != want {
		t.Errorf("days of the bot account = %s\nwant %s", got, want)
	}
	if n := allHealthRows(t, pool); n != 2 {
		t.Errorf("health rows = %d, want 2, none under the deleted user", n)
	}
}

func TestClientHealth_refusedTelegramLinkMovesNoDays(t *testing.T) {
	tests := []struct {
		name   string
		refuse func(t *testing.T, pool *pgxpool.Pool, store *auth.Store, app uuid.UUID)
	}{
		{"app account is not empty", func(t *testing.T, pool *pgxpool.Pool, store *auth.Store, app uuid.UUID) {
			linkToNewTrainer(t, pool, store, app, "coach@test.com")
		}},
		// Refused by the delete of the app user, after everything has moved.
		{"app user is still referenced", func(t *testing.T, pool *pgxpool.Pool, _ *auth.Store, app uuid.UUID) {
			execSQL(t, pool, "blocker table",
				`CREATE TABLE mentorix.merge_blocker (user_id uuid NOT NULL REFERENCES mentorix.users (id))`)
			execSQL(t, pool, "blocker row", `INSERT INTO mentorix.merge_blocker (user_id) VALUES ($1)`, app)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool := NewPool(t)
			store := auth.NewStore(pool)
			bot := newClientWithIdentity(t, store, auth.ProviderTelegram, "tg-health", "")
			app := newClientWithIdentity(t, store, auth.ProviderGoogle, "g-health", "")
			seedHealthDay(t, pool, app, "2026-12-01", "ios_healthkit", 1000)
			before := healthColumns(t, pool, app)
			tt.refuse(t, pool, store, app)

			_, err := store.LinkTelegram(context.Background(), app, "tg-health")

			if !errors.Is(err, auth.ErrTelegramLinkConflict) {
				t.Fatalf("error = %v, want ErrTelegramLinkConflict", err)
			}
			if got := healthColumns(t, pool, app); got != before {
				t.Errorf("days of the app account = %s\nwant %s", got, before)
			}
			if n := healthRows(t, pool, bot); n != 0 {
				t.Errorf("days of the bot account = %d, want 0", n)
			}
		})
	}
}
