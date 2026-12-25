//go:build integration

package storetest

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/google/uuid"

	"mentorix-backend/internal/auth"
)

func TestMigration44_hiddenClientsAndReports(t *testing.T) {
	pool, connStr := NewPoolWithURL(t)
	ctx := context.Background()
	p := newBoardProgram(t, pool, "migration-44", 1)
	board := boardBlock(t, p.mustSet(t, p.blocks(t)[0].ID, "A", "reps"), p.blocks(t)[0].ID).Leaderboard.LeaderboardID
	owner := insertResult(t, pool, board, "migration-44-owner")
	var result uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM mentorix.program_block_leaderboard_results
		WHERE client_user_id = $1`, owner).Scan(&result); err != nil {
		t.Fatalf("result: %v", err)
	}
	moderator := newTrainer(t, pool, "migration-44-moderator@test.com", "")
	reporter := newTrainer(t, pool, "migration-44-reporter@test.com", "")

	hide := func() error {
		_, err := pool.Exec(ctx, `INSERT INTO mentorix.program_block_leaderboard_hidden_clients
			(program_block_leaderboard_id, client_user_id, hidden_at, hidden_by, reason)
			VALUES ($1, $2, now(), $3, 'r')`, board, owner, moderator)
		return err
	}
	report := func(reason string) error {
		_, err := pool.Exec(ctx, `INSERT INTO mentorix.program_block_leaderboard_result_reports
			(program_block_leaderboard_result_id, reporter_user_id, reason) VALUES ($1, $2, $3)`, result, reporter, reason)
		return err
	}
	if err := hide(); err != nil {
		t.Fatalf("hide: %v", err)
	}
	if err := report("fake_result"); err != nil {
		t.Fatalf("report: %v", err)
	}
	for constraint, err := range map[string]error{
		"program_block_leaderboard_hidden_clients_board_client_uniq":  hide(),
		"program_block_leaderboard_result_reports_open_reporter_uniq": report("other"),
		"program_block_leaderboard_result_reports_reason_check":       report("spam"),
	} {
		if err == nil || !strings.Contains(err.Error(), constraint) {
			t.Errorf("error = %v, want a violation of %s", err, constraint)
		}
	}
	// A closed report does not stop the next one.
	execSQL(t, pool, "close", `UPDATE mentorix.program_block_leaderboard_result_reports
		SET resolved_at = now(), resolved_by = $1`, moderator)
	if err := report("inappropriate_name"); err != nil {
		t.Errorf("report after a closed one: %v", err)
	}
	execSQL(t, pool, "other reasons", `UPDATE mentorix.program_block_leaderboard_result_reports
		SET reason = 'inappropriate_avatar' WHERE resolved_at IS NULL`)

	for _, name := range []string{
		"program_block_leaderboard_hidden_clients_board_id_fkey",
		"program_block_leaderboard_hidden_clients_client_user_id_fkey",
		"program_block_leaderboard_hidden_clients_hidden_by_fkey",
		"program_block_leaderboard_result_reports_result_id_fkey",
		"program_block_leaderboard_result_reports_reporter_user_id_fkey",
		"program_block_leaderboard_result_reports_resolved_by_fkey",
	} {
		if constraintDef(t, pool, name) == "" {
			t.Errorf("constraint %s is missing", name)
		}
	}
	for _, name := range []string{
		"program_block_leaderboard_hidden_clients_client_user_id_idx",
		"program_block_leaderboard_hidden_clients_hidden_by_idx",
		"program_block_leaderboard_result_reports_result_id_idx",
		"program_block_leaderboard_result_reports_reporter_user_id_idx",
		"program_block_leaderboard_result_reports_resolved_by_idx",
		"program_block_leaderboard_result_reports_open_created_at_idx",
	} {
		if n := countRows(t, pool, `SELECT count(*) FROM pg_indexes WHERE schemaname = 'mentorix' AND indexname = $1`, name); n != 1 {
			t.Errorf("index %s is missing", name)
		}
	}

	// The moderator's account leaves both rows without a name.
	execSQL(t, pool, "delete moderator", `DELETE FROM mentorix.users WHERE id = $1`, moderator)
	if n := countRows(t, pool, `SELECT
		(SELECT count(*) FROM mentorix.program_block_leaderboard_hidden_clients WHERE hidden_by IS NULL) +
		(SELECT count(*) FROM mentorix.program_block_leaderboard_result_reports
			WHERE resolved_by IS NULL AND resolved_at IS NOT NULL)`); n != 2 {
		t.Errorf("rows kept without the moderator = %d, want 2", n)
	}
	count := func(table string) int {
		return countRows(t, pool, `SELECT count(*) FROM mentorix.`+table)
	}
	execSQL(t, pool, "delete reporter", `DELETE FROM mentorix.users WHERE id = $1`, reporter)
	if n := count("program_block_leaderboard_result_reports"); n != 0 {
		t.Errorf("reports after the reporter = %d", n)
	}
	reporter = newTrainer(t, pool, "migration-44-reporter2@test.com", "")
	if err := report("other"); err != nil {
		t.Fatalf("report: %v", err)
	}
	execSQL(t, pool, "delete result", `DELETE FROM mentorix.program_block_leaderboard_results WHERE id = $1`, result)
	if n := count("program_block_leaderboard_result_reports"); n != 0 {
		t.Errorf("reports after the result = %d", n)
	}
	// The hide is the athlete's on the leaderboard, so it outlives the result.
	if n := count("program_block_leaderboard_hidden_clients"); n != 1 {
		t.Errorf("hides after the result = %d, want 1", n)
	}
	execSQL(t, pool, "delete athlete", `DELETE FROM mentorix.users WHERE id = $1`, owner)
	if n := count("program_block_leaderboard_hidden_clients"); n != 0 {
		t.Errorf("hides after the athlete = %d", n)
	}

	for _, eventType := range []string{"leaderboard_reported", "leaderboard_new", "trainer_reply"} {
		execSQL(t, pool, eventType, `INSERT INTO mentorix.notification_outbox (user_id, event_type, payload)
			VALUES ($1, $2, '{}'::jsonb)`, reporter, eventType)
	}
	tables := func() int {
		return countRows(t, pool, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'mentorix'
			AND table_name IN ('program_block_leaderboard_hidden_clients', 'program_block_leaderboard_result_reports')`)
	}
	stepMigration(t, connStr, -2)
	if n := tables(); n != 0 {
		t.Fatalf("tables after down = %d, want 0", n)
	}
	if def := constraintDef(t, pool, "notification_outbox_event_type_check"); strings.Contains(def, "leaderboard_reported") ||
		!strings.Contains(def, "leaderboard_reactions") {
		t.Errorf("event type check after down = %s", def)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM mentorix.notification_outbox
		WHERE user_id = $1 AND event_type <> 'leaderboard_reported'`, reporter); n != 2 {
		t.Errorf("other notifications after down = %d, want 2", n)
	}
	stepMigration(t, connStr, 2)
	if n := tables(); n != 2 {
		t.Fatalf("tables after up = %d, want 2", n)
	}
}

// An account deletion holds the user and then reaches the outbox, so the down migration
// must not hold the outbox while it waits for users.
func TestMigration44_downLeavesTheOutboxUntilItHasTheUsers(t *testing.T) {
	pool, connStr := NewPoolWithURL(t)
	// Back to version 44, so that the step below is migration 44's own down.
	stepMigration(t, connStr, -1)
	user := newClientWithIdentity(t, auth.NewStore(pool), auth.ProviderGoogle, "g-migration-44-order", "")
	execSQL(t, pool, "queued", `INSERT INTO mentorix.notification_outbox (user_id, event_type, payload)
		VALUES ($1, 'leaderboard_reported', '{}'::jsonb)`, user)
	tx := holdTx(t, pool)
	mustExec(t, tx, `SELECT 1 FROM mentorix.users WHERE id = $1 FOR UPDATE`, user)
	m, err := migrate.New("file://"+filepath.Join(repoRoot(t), "db", "migrations"), connStr)
	if err != nil {
		t.Fatalf("migrate new: %v", err)
	}
	t.Cleanup(func() {
		if srcErr, dbErr := m.Close(); srcErr != nil || dbErr != nil {
			t.Logf("migrate close: source %v, db %v", srcErr, dbErr)
		}
	})
	done := make(chan error, 1)
	go func() { done <- m.Steps(-1) }()
	waitForLockWait(t, pool)
	mustExec(t, tx, `DELETE FROM mentorix.notification_outbox WHERE user_id = $1`, user)
	if err := finish(t, tx, done); err != nil {
		t.Fatalf("down: %v", err)
	}
}
