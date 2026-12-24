//go:build integration

package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/leaderboard"
)

// The API hosts and the database do not share a clock. A fire is dated, and its message is
// due, by the database clock alone: the worker counts the fires by it too. The test shifts
// that clock a day back for the reaction to show which one is read.
func TestLeaderboardReactions_areDatedByTheDatabaseClock(t *testing.T) {
	pool, connStr := NewPoolWithURL(t)
	ctx := context.Background()
	a := newArena(t, pool, "lbr-clock", 1)
	x, y := a.athlete(t, "x"), a.athlete(t, "y")
	board := a.board(t, a.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
	a.mustPut(t, x, board, reps(10))
	a.mustPut(t, y, board, reps(20))
	result := a.resultID(t, y, board)

	execSQL(t, pool, "skew schema", `CREATE SCHEMA test_skew`)
	t.Cleanup(func() { execSQL(t, pool, "drop skew", `DROP SCHEMA test_skew CASCADE`) })
	execSQL(t, pool, "skewed clock", `CREATE FUNCTION test_skew.clock_timestamp() RETURNS timestamptz
		LANGUAGE sql AS $$ SELECT pg_catalog.clock_timestamp() - interval '1 day' $$`)
	config, err := pgxpool.ParseConfig(connStr)
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = "test_skew, pg_catalog, public"
	skewed, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("skewed pool: %v", err)
	}
	t.Cleanup(skewed.Close)

	if _, err := leaderboard.NewService(skewed, "secret").PutReaction(ctx, x, result); err != nil {
		t.Fatalf("PutReaction: %v", err)
	}

	var createdAt, notifyAt time.Time
	if err := pool.QueryRow(ctx, `SELECT x.created_at, r.reactions_notify_at
		FROM mentorix.program_block_leaderboard_result_reactions x
		JOIN mentorix.program_block_leaderboard_results r ON r.id = x.program_block_leaderboard_result_id
		WHERE r.id = $1`, result).Scan(&createdAt, &notifyAt); err != nil {
		t.Fatalf("read reaction: %v", err)
	}
	if age := time.Since(createdAt); age < 23*time.Hour {
		t.Errorf("the fire is dated %v ago: not by the database clock", age)
	}
	if wait := notifyAt.Sub(createdAt); wait != 5*time.Minute {
		t.Errorf("due %v after the fire, want 5 minutes on the same clock", wait)
	}
	rows := a.boardEvents(t, "leaderboard_reactions", board)
	if len(rows) != 1 || !rows[0].nextAttemptAt.Equal(notifyAt) {
		t.Errorf("rows = %+v, due %v", rows, notifyAt)
	}
}
