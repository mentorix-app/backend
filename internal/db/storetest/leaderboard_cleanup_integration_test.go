//go:build integration

package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"mentorix-backend/internal/cleanup"
	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/program"
)

// Both cleanup paths, the janitor's and the one after version cleanup of a program.
func TestBlockLeaderboard_cleanupOfOrphans(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()

	run := map[string]func(t *testing.T, p boardProgram){
		"janitor": func(t *testing.T, _ boardProgram) {
			if _, err := cleanup.Run(ctx, pool); err != nil {
				t.Fatalf("cleanup.Run: %v", err)
			}
		},
		"version cleanup": func(t *testing.T, p boardProgram) {
			if _, err := p.store.CleanupProgramVersions(ctx, p.programID); err != nil {
				t.Fatalf("CleanupProgramVersions: %v", err)
			}
		},
	}
	for name, clean := range run {
		t.Run(name, func(t *testing.T) {
			p := newBoardProgram(t, pool, "lb-clean-"+name[:3], 2)
			published := p.blocks(t)

			// A block that exists only in the working tree.
			d, err := createSingleBlockStore(ctx, p.store, p.trainer, p.programID, p.weekID, p.dayID,
				program.DayExerciseInput{ExerciseID: p.exerciseID})
			if err != nil {
				t.Fatalf("add block: %v", err)
			}
			draftOnly := d.Weeks[0].Days[0].Blocks[2]
			for _, b := range []uuid.UUID{published[0].ID, published[1].ID, draftOnly.ID} {
				p.mustSet(t, b, "live", leaderboard.ScoreTypeReps)
			}
			// published[1] now lives only in the saved version.
			if _, err := p.svc.DeleteBlockExercise(ctx, p.trainer, p.programID, p.weekID, published[1].ID, published[1].Exercises[0].ID); err != nil {
				t.Fatalf("delete block: %v", err)
			}

			// Leaderboards whose block is nowhere.
			orphan := func(title string, off bool) uuid.UUID {
				t.Helper()
				var id uuid.UUID
				if err := pool.QueryRow(ctx, `
INSERT INTO mentorix.program_block_leaderboards (program_id, block_key, title, score_type, created_by, modified_by, disabled_at)
VALUES ($1, $2, $3, 'reps', $4, $4, CASE WHEN $5 THEN '2026-01-02T00:00:00Z'::timestamptz END) RETURNING id`,
					p.programID, uuid.New(), title, p.trainer, off).Scan(&id); err != nil {
					t.Fatalf("insert orphan: %v", err)
				}
				return id
			}
			empty, emptyOff := orphan("empty", false), orphan("empty off", true)
			used, usedOff := orphan("used", false), orphan("used off", true)
			insertResult(t, pool, used, "lb-clean-used-"+name[:3])
			insertResult(t, pool, usedOff, "lb-clean-off-"+name[:3])

			clean(t, p)

			if n := countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboards WHERE id = ANY($1)`,
				[]uuid.UUID{empty, emptyOff}); n != 0 {
				t.Errorf("orphans without results left = %d, want 0", n)
			}
			disabledAt := func(id uuid.UUID) *time.Time {
				t.Helper()
				var at *time.Time
				if err := pool.QueryRow(ctx, `SELECT disabled_at FROM mentorix.program_block_leaderboards WHERE id = $1`, id).Scan(&at); err != nil {
					t.Fatalf("orphan with a result is gone: %v", err)
				}
				return at
			}
			if disabledAt(used) == nil {
				t.Error("an orphan with a result is still on")
			}
			if at := disabledAt(usedOff); at == nil || !at.Equal(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)) {
				t.Errorf("disabled_at of an orphan that was off = %v, want it unchanged", at)
			}
			if n := countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboards
				WHERE program_id = $1 AND title = 'live' AND disabled_at IS NULL`, p.programID); n != 3 {
				t.Errorf("leaderboards of blocks in the tree or a version left on = %d, want 3", n)
			}
			if n := countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboard_results r
				JOIN mentorix.program_block_leaderboards l ON l.id = r.program_block_leaderboard_id
				WHERE l.program_id = $1`, p.programID); n != 2 {
				t.Errorf("results left = %d, want 2", n)
			}
		})
	}
}
