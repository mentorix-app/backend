//go:build integration

package storetest

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestMigration42_blockLeaderboards(t *testing.T) {
	pool, connStr := NewPoolWithURL(t)
	ctx := context.Background()
	p := newBoardProgram(t, pool, "migration-42", 1)
	versionID := *p.detail(t).LatestProgramVersionID

	insert := func(key uuid.UUID, scoreType string) (uuid.UUID, error) {
		var id uuid.UUID
		err := pool.QueryRow(ctx, `
			INSERT INTO mentorix.program_block_leaderboards (program_id, block_key, title, score_type, created_by, modified_by)
			VALUES ($1, $2, 'A', $3, $4, $4) RETURNING id`, p.programID, key, scoreType, p.trainer).Scan(&id)
		return id, err
	}
	key := uuid.New()
	board, err := insert(key, "reps")
	if err != nil {
		t.Fatalf("leaderboard: %v", err)
	}
	for _, typ := range []string{"time", "rounds_reps", "load_kg", "distance_m", "calories"} {
		if _, err := insert(uuid.New(), typ); err != nil {
			t.Errorf("score_type %s: %v", typ, err)
		}
	}
	athlete := newTrainer(t, pool, "migration-42-athlete@test.com", "")
	result := func() error {
		_, err := pool.Exec(ctx, `
			INSERT INTO mentorix.program_block_leaderboard_results
			  (program_block_leaderboard_id, client_user_id, program_version_id, load_kg, rank_value)
			VALUES ($1, $2, $3, 1000.00, -1000)`, board, athlete, versionID)
		return err
	}
	if err := result(); err != nil {
		t.Fatalf("result: %v", err)
	}
	for constraint, err := range map[string]error{
		"program_block_leaderboards_score_type_check":               func() error { _, err := insert(uuid.New(), "weight"); return err }(),
		"program_block_leaderboards_program_id_block_key_uniq":      func() error { _, err := insert(key, "reps"); return err }(),
		"program_block_leaderboard_results_leaderboard_client_uniq": result(),
	} {
		if err == nil || !strings.Contains(err.Error(), constraint) {
			t.Errorf("error = %v, want a violation of %s", err, constraint)
		}
	}

	// The unique constraint already leads with the leaderboard.
	if n := countRows(t, pool, `SELECT count(*) FROM pg_indexes
		WHERE schemaname = 'mentorix' AND indexname = 'program_block_leaderboard_results_leaderboard_rank_value_idx'`); n != 0 {
		t.Errorf("rank_value index = %d, want none", n)
	}

	// A purged version leaves the result without one.
	execSQL(t, pool, "purge version", `DELETE FROM mentorix.program_versions WHERE id = $1`, versionID)
	if n := countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboard_results
		WHERE program_version_id IS NULL`); n != 1 {
		t.Errorf("results without a version = %d, want 1", n)
	}
	execSQL(t, pool, "delete athlete", `DELETE FROM mentorix.users WHERE id = $1`, athlete)
	if n := countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboard_results`); n != 0 {
		t.Errorf("results after the athlete was deleted = %d, want 0", n)
	}

	const tables = `SELECT count(*) FROM information_schema.tables
		WHERE table_schema = 'mentorix' AND table_name LIKE 'program\_block\_leaderboard%' AND table_type = 'BASE TABLE'`
	const views = `SELECT count(*) FROM information_schema.views
		WHERE table_schema = 'mentorix' AND table_name = 'program_block_leaderboard_participants'`
	stepMigration(t, connStr, -3)
	if n := countRows(t, pool, tables); n != 0 {
		t.Fatalf("tables after down = %d, want 0", n)
	}
	if n := countRows(t, pool, views); n != 0 {
		t.Fatalf("views after down = %d, want 0", n)
	}
	stepMigration(t, connStr, 1)
	if n := countRows(t, pool, tables); n != 2 {
		t.Fatalf("tables after up = %d, want 2", n)
	}
	if n := countRows(t, pool, views); n != 1 {
		t.Fatalf("views after up = %d, want 1", n)
	}
}
