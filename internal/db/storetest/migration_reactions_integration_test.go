//go:build integration

package storetest

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestMigration43_reactionsAndLeaderboardEvents(t *testing.T) {
	pool, connStr := NewPoolWithURL(t)
	ctx := context.Background()
	p := newBoardProgram(t, pool, "migration-43", 1)
	board := boardBlock(t, p.mustSet(t, p.blocks(t)[0].ID, "A", "reps"), p.blocks(t)[0].ID).Leaderboard.LeaderboardID
	owner := insertResult(t, pool, board, "migration-43-owner")
	var result uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM mentorix.program_block_leaderboard_results
		WHERE client_user_id = $1 AND reactions_notify_at IS NULL`, owner).Scan(&result); err != nil {
		t.Fatalf("result: %v", err)
	}
	fan := newTrainer(t, pool, "migration-43-fan@test.com", "")

	react := func(reactionType string) error {
		_, err := pool.Exec(ctx, `INSERT INTO mentorix.program_block_leaderboard_result_reactions
			(program_block_leaderboard_result_id, user_id, reaction_type) VALUES ($1, $2, $3)`, result, fan, reactionType)
		return err
	}
	if err := react("fire"); err != nil {
		t.Fatalf("reaction: %v", err)
	}
	for constraint, err := range map[string]error{
		"program_block_leaderboard_result_reactions_result_user_uniq":    react("fire"),
		"program_block_leaderboard_result_reactions_reaction_type_check": react("like"),
	} {
		if err == nil || !strings.Contains(err.Error(), constraint) {
			t.Errorf("error = %v, want a violation of %s", err, constraint)
		}
	}
	if n := countRows(t, pool, `SELECT count(*) FROM pg_indexes WHERE schemaname = 'mentorix'
		AND indexname = 'program_block_leaderboard_result_reactions_user_id_idx'`); n != 1 {
		t.Error("no index for the cascade from users")
	}

	if n := countRows(t, pool, `SELECT count(*) FROM pg_constraint
		WHERE conname = 'program_block_leaderboard_result_reactions_result_id_fkey'`); n != 1 {
		t.Error("the foreign key to the result is not named in full")
	}

	count := func() int {
		return countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboard_result_reactions`)
	}
	execSQL(t, pool, "delete fan", `DELETE FROM mentorix.users WHERE id = $1`, fan)
	if n := count(); n != 0 {
		t.Errorf("reactions after the account = %d", n)
	}
	fan = newTrainer(t, pool, "migration-43-fan2@test.com", "")
	if err := react("fire"); err != nil {
		t.Fatalf("reaction: %v", err)
	}
	execSQL(t, pool, "delete result", `DELETE FROM mentorix.program_block_leaderboard_results WHERE id = $1`, result)
	if n := count(); n != 0 {
		t.Errorf("reactions after the result = %d", n)
	}

	for _, eventType := range []string{"leaderboard_new", "leaderboard_overtaken", "leaderboard_reactions", "trainer_reply"} {
		execSQL(t, pool, eventType, `INSERT INTO mentorix.notification_outbox (user_id, event_type, payload)
			VALUES ($1, $2, '{}'::jsonb)`, fan, eventType)
	}
	newShape := func() int {
		return countRows(t, pool, `SELECT
			(SELECT count(*) FROM information_schema.tables WHERE table_schema = 'mentorix'
				AND table_name = 'program_block_leaderboard_result_reactions') +
			(SELECT count(*) FROM information_schema.columns WHERE table_schema = 'mentorix'
				AND column_name = 'reactions_notify_at')`)
	}
	stepMigration(t, connStr, -3)
	if n := newShape(); n != 0 {
		t.Fatalf("after down: %d new objects left", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM mentorix.notification_outbox WHERE event_type LIKE 'leaderboard%'`); n != 0 {
		t.Errorf("leaderboard events after down = %d", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM mentorix.notification_outbox WHERE event_type = 'trainer_reply'`); n != 1 {
		t.Errorf("other events after down = %d, want 1", n)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO mentorix.notification_outbox (user_id, event_type, payload)
		VALUES ($1, 'leaderboard_new', '{}'::jsonb)`, fan); err == nil ||
		!strings.Contains(err.Error(), "notification_outbox_event_type_check") {
		t.Errorf("old check is not back: %v", err)
	}
	stepMigration(t, connStr, 1)
	if n := newShape(); n != 2 {
		t.Fatalf("after up: %d new objects, want 2", n)
	}
}
