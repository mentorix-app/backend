//go:build integration

package storetest

import (
	"context"
	"strings"
	"testing"
)

func TestMigration41_pushDevices(t *testing.T) {
	pool, connStr := NewPoolWithURL(t)
	ctx := context.Background()
	user := newTrainer(t, pool, "migration-41@test.com", "A")

	insert := func(installation, platform, environment, token string) error {
		_, err := pool.Exec(ctx, `
			INSERT INTO mentorix.user_push_devices (user_id, installation_id, platform, apns_environment, push_token)
			VALUES ($1, $2, $3, $4, $5)`, user, installation, platform, environment, token)
		return err
	}
	const first, second = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"
	if err := insert(first, "ios", "production", "aa"); err != nil {
		t.Fatalf("device: %v", err)
	}
	for name, tc := range map[string]struct{ installation, platform, environment, token, constraint string }{
		"android":           {second, "android", "production", "bb", "user_push_devices_platform_check"},
		"environment":       {second, "ios", "staging", "bb", "user_push_devices_apns_environment_check"},
		"same installation": {first, "ios", "production", "bb", "user_push_devices_installation_id_uniq"},
		"same phone":        {second, "ios", "production", "aa", "user_push_devices_push_token_apns_environment_uniq"},
	} {
		if err := insert(tc.installation, tc.platform, tc.environment, tc.token); err == nil || !strings.Contains(err.Error(), tc.constraint) {
			t.Errorf("%s: error = %v, want a violation of %s", name, err, tc.constraint)
		}
	}
	execSQL(t, pool, "push row", `INSERT INTO mentorix.notification_outbox (user_id, event_type, payload, status, channel)
		VALUES ($1, 'trainer_reply', '{}'::jsonb, 'sent', 'push')`, user)

	// The down works with rows sent by push.
	stepMigration(t, connStr, -3)
	if n := countRows(t, pool, `SELECT count(*) FROM information_schema.tables
		WHERE table_schema = 'mentorix' AND table_name = 'user_push_devices'`); n != 0 {
		t.Fatalf("table after down = %d, want 0", n)
	}
	if _, err := pool.Exec(ctx, `UPDATE mentorix.notification_outbox SET channel = 'push'`); err == nil {
		t.Fatal("the down left 'push' allowed")
	}
	stepMigration(t, connStr, 3)
	if _, err := pool.Exec(ctx, `UPDATE mentorix.notification_outbox SET channel = 'push'`); err != nil {
		t.Fatalf("push after up: %v", err)
	}
}
