//go:build integration

package storetest

import (
	"context"
	"strings"
	"testing"
)

func TestMigration40_notificationConstraints(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	user := newTrainer(t, pool, "migration-40@test.com", "A")

	insert := func(eventType, status string, dedupe any) error {
		_, err := pool.Exec(ctx, `
			INSERT INTO mentorix.notification_outbox (user_id, event_type, payload, status, dedupe_key)
			VALUES ($1, $2, '{}'::jsonb, $3, $4)`, user, eventType, status, dedupe)
		return err
	}
	for _, eventType := range []string{"program_assigned", "program_synced", "trainer_reply"} {
		if err := insert(eventType, "pending", nil); err != nil {
			t.Fatalf("%s: %v", eventType, err)
		}
	}
	if err := insert("program_assigned", "sent", "k"); err != nil {
		t.Fatalf("first dedupe key: %v", err)
	}
	for name, tc := range map[string]struct {
		eventType, status string
		dedupe            any
		constraint        string
	}{
		"unknown event":  {"other", "pending", nil, "notification_outbox_event_type_check"},
		"unknown status": {"trainer_reply", "queued", nil, "notification_outbox_status_check"},
		"same dedupe":    {"trainer_reply", "pending", "k", "notification_outbox_dedupe_key_uniq"},
	} {
		if err := insert(tc.eventType, tc.status, tc.dedupe); err == nil || !strings.Contains(err.Error(), tc.constraint) {
			t.Errorf("%s: error = %v, want a violation of %s", name, err, tc.constraint)
		}
	}

	if _, err := pool.Exec(ctx, `UPDATE mentorix.notification_outbox SET channel = 'telegram'`); err != nil {
		t.Fatalf("telegram channel: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mentorix.notification_outbox SET channel = 'fax'`); err == nil ||
		!strings.Contains(err.Error(), "notification_outbox_channel_check") {
		t.Errorf("unknown channel: error = %v", err)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM pg_indexes WHERE schemaname = 'mentorix'
		AND indexname = 'notification_outbox_next_attempt_at_created_at_idx'`); n != 1 {
		t.Error("the pending index is not named after both of its columns")
	}

	if _, err := pool.Exec(ctx, `INSERT INTO mentorix.user_notification_settings (user_id) VALUES ($1)`, user); err != nil {
		t.Fatalf("settings: %v", err)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM mentorix.user_notification_settings
		WHERE trainer_replies AND program_updates AND leaderboard_new AND leaderboard_overtaken AND leaderboard_reactions`); n != 1 {
		t.Errorf("settings defaults: %d rows with everything on, want 1", n)
	}
}

func TestMigration40_notificationRowsGoWithTheUser(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	user := newTrainer(t, pool, "migration-40-cascade@test.com", "A")
	execSQL(t, pool, "outbox", `INSERT INTO mentorix.notification_outbox (user_id, event_type, payload)
		VALUES ($1, 'trainer_reply', '{}'::jsonb)`, user)
	execSQL(t, pool, "settings", `INSERT INTO mentorix.user_notification_settings (user_id) VALUES ($1)`, user)

	if _, err := pool.Exec(ctx, `DELETE FROM mentorix.users WHERE id = $1`, user); err != nil {
		t.Fatalf("delete user: %v", err)
	}

	for _, table := range []string{"notification_outbox", "user_notification_settings"} {
		if n := countRows(t, pool, `SELECT count(*) FROM mentorix.`+table); n != 0 {
			t.Errorf("%s holds %d rows after the user delete, want 0", table, n)
		}
	}
}

func TestMigration40_downDropsAndUpRestores(t *testing.T) {
	pool, connStr := NewPoolWithURL(t)
	tables := func() int {
		return countRows(t, pool, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'mentorix'
			AND table_name IN ('notification_outbox', 'user_notification_settings')`)
	}

	stepMigration(t, connStr, -4)
	if n := tables(); n != 0 {
		t.Fatalf("tables after down = %d, want 0", n)
	}
	stepMigration(t, connStr, 4)
	if n := tables(); n != 2 {
		t.Fatalf("tables after up = %d, want 2", n)
	}
}
