//go:build integration

package storetest

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/program"
)

// boardProgram is one trainer's published program with single blocks in week 1 day 1.
// Each subtest builds its own on the shared database.
type boardProgram struct {
	pool       *pgxpool.Pool
	store      *program.Store
	svc        *program.Service
	trainer    uuid.UUID
	exerciseID uuid.UUID
	programID  uuid.UUID
	weekID     uuid.UUID
	dayID      uuid.UUID
}

func newBoardProgram(t *testing.T, pool *pgxpool.Pool, prefix string, blocks int) boardProgram {
	t.Helper()
	ctx := context.Background()
	p := boardProgram{pool: pool, store: program.NewStore(pool), svc: program.NewService(pool)}
	p.trainer, p.exerciseID = seedTrainerAndExercise(t, pool, prefix)
	detail, err := p.store.CreateDraft(ctx, p.trainer)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	p.programID, p.weekID, p.dayID = detail.ID, detail.Weeks[0].ID, detail.Weeks[0].Days[0].ID
	for range blocks {
		detail, err = createSingleBlockStore(ctx, p.store, p.trainer, p.programID, p.weekID, p.dayID,
			program.DayExerciseInput{ExerciseID: p.exerciseID})
		if err != nil {
			t.Fatalf("createSingleBlockStore: %v", err)
		}
	}
	if _, err := p.store.PublishFromDraft(ctx, p.programID, p.trainer, detail); err != nil {
		t.Fatalf("PublishFromDraft: %v", err)
	}
	return p
}

func (p boardProgram) detail(t *testing.T) program.Detail {
	t.Helper()
	d, err := p.store.GetDetail(context.Background(), p.programID)
	if err != nil {
		t.Fatalf("GetDetail: %v", err)
	}
	return d
}

// blocks returns the blocks of week 1 day 1 in order.
func (p boardProgram) blocks(t *testing.T) []program.DayBlock {
	t.Helper()
	return p.detail(t).Weeks[0].Days[0].Blocks
}

func (p boardProgram) set(blockID uuid.UUID, title string, typ leaderboard.ScoreType) (program.Detail, error) {
	return p.svc.SetBlockLeaderboard(context.Background(), p.trainer, p.programID, p.weekID, blockID,
		program.LeaderboardInput{Title: title, ScoreType: typ})
}

func (p boardProgram) mustSet(t *testing.T, blockID uuid.UUID, title string, typ leaderboard.ScoreType) program.Detail {
	t.Helper()
	d, err := p.set(blockID, title, typ)
	if err != nil {
		t.Fatalf("SetBlockLeaderboard: %v", err)
	}
	return d
}

func (p boardProgram) disable(t *testing.T, blockID uuid.UUID) {
	t.Helper()
	if err := p.svc.DisableBlockLeaderboard(context.Background(), p.trainer, p.programID, p.weekID, blockID); err != nil {
		t.Fatalf("DisableBlockLeaderboard: %v", err)
	}
}

func (p boardProgram) merge(blockIDs ...uuid.UUID) error {
	_, err := p.svc.MergeDayBlocks(context.Background(), p.trainer, p.programID, p.weekID, p.dayID, blockIDs)
	return err
}

func (p boardProgram) ungroup(blockID uuid.UUID) error {
	_, err := p.svc.UngroupDayBlock(context.Background(), p.trainer, p.programID, p.weekID, blockID)
	return err
}

// boardCount counts the leaderboards of the program, the switched-off ones included.
func (p boardProgram) boardCount(t *testing.T) int {
	t.Helper()
	return countRows(t, p.pool, `SELECT count(*) FROM mentorix.program_block_leaderboards WHERE program_id = $1`, p.programID)
}

func boardBlock(t *testing.T, d program.Detail, blockID uuid.UUID) program.DayBlock {
	t.Helper()
	for _, w := range d.Weeks {
		for _, day := range w.Days {
			for _, b := range day.Blocks {
				if b.ID == blockID {
					return b
				}
			}
		}
	}
	t.Fatalf("block %v is not in the detail", blockID)
	return program.DayBlock{}
}

func insertResult(t *testing.T, pool *pgxpool.Pool, leaderboardID uuid.UUID, tag string) uuid.UUID {
	t.Helper()
	client := newTrainer(t, pool, tag+"@test.com", "")
	execSQL(t, pool, "leaderboard result", `
INSERT INTO mentorix.program_block_leaderboard_results (program_block_leaderboard_id, client_user_id, reps, rank_value)
VALUES ($1, $2, 10, -10)`, leaderboardID, client)
	return client
}

// afterBlocked runs op while another transaction holds what hold did, waits until op
// waits for a lock, commits and returns the result of op.
func afterBlocked(t *testing.T, pool *pgxpool.Pool, hold func(tx pgx.Tx), op func() error) error {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	hold(tx)

	done := make(chan error, 1)
	go func() { done <- op() }()
	waitForLockWait(t, pool)
	select {
	case err := <-done:
		t.Fatalf("finished while the other transaction was open: %v", err)
	default:
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("did not finish after the other transaction committed")
		return nil
	}
}

func mustExec(t *testing.T, tx pgx.Tx, query string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), query, args...); err != nil {
		t.Fatalf("exec in the held transaction: %v", err)
	}
}

func TestBlockLeaderboard_trainerSettings(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()

	t.Run("switching on shows it in the working tree only", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-on", 2)
		blocks := p.blocks(t)
		d := p.mustSet(t, blocks[0].ID, "  Fran ", leaderboard.ScoreTypeTime)

		got := boardBlock(t, d, blocks[0].ID).Leaderboard
		if got == nil || got.Title != "Fran" || got.ScoreType != leaderboard.ScoreTypeTime || got.ResultsCount != 0 || got.LeaderboardID == uuid.Nil {
			t.Fatalf("leaderboard = %+v", got)
		}
		if other := boardBlock(t, d, blocks[1].ID).Leaderboard; other != nil {
			t.Errorf("the other block got a leaderboard: %+v", other)
		}
		if d.HasUnpublishedChanges {
			t.Error("a leaderboard reads as an unpublished change")
		}
		if n := countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboards
			WHERE id = $1 AND created_by = $2 AND modified_by = $2 AND disabled_at IS NULL`, got.LeaderboardID, p.trainer); n != 1 {
			t.Errorf("row with the trainer as author = %d, want 1", n)
		}
		version, err := p.store.GetVersionDetail(ctx, *d.LatestProgramVersionID)
		if err != nil {
			t.Fatalf("GetVersionDetail: %v", err)
		}
		for _, b := range version.Weeks[0].Days[0].Blocks {
			if b.Leaderboard != nil {
				t.Errorf("the version view carries a leaderboard: %+v", b.Leaderboard)
			}
		}
	})

	t.Run("type is locked by a result, title is not", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-type", 1)
		block := p.blocks(t)[0].ID
		first := boardBlock(t, p.mustSet(t, block, "A", leaderboard.ScoreTypeTime), block).Leaderboard
		second := boardBlock(t, p.mustSet(t, block, "B", leaderboard.ScoreTypeReps), block).Leaderboard
		if second.LeaderboardID != first.LeaderboardID || second.Title != "B" || second.ScoreType != leaderboard.ScoreTypeReps {
			t.Fatalf("update without results = %+v, was %+v", second, first)
		}
		insertResult(t, pool, first.LeaderboardID, "lb-type-athlete")

		if _, err := p.set(block, "C", leaderboard.ScoreTypeTime); !errors.Is(err, program.ErrLeaderboardHasResults) {
			t.Fatalf("type change with a result = %v, want ErrLeaderboardHasResults", err)
		}
		got := boardBlock(t, p.detail(t), block).Leaderboard
		if got.Title != "B" || got.ScoreType != leaderboard.ScoreTypeReps || got.ResultsCount != 1 {
			t.Fatalf("after the refusal = %+v", got)
		}
		if got := boardBlock(t, p.mustSet(t, block, "C", leaderboard.ScoreTypeReps), block).Leaderboard; got.Title != "C" {
			t.Errorf("title = %q, want C", got.Title)
		}

		p.disable(t, block)
		if _, err := p.set(block, "C", leaderboard.ScoreTypeTime); !errors.Is(err, program.ErrLeaderboardHasResults) {
			t.Errorf("type change while off = %v, want ErrLeaderboardHasResults", err)
		}
		if got := boardBlock(t, p.detail(t), block).Leaderboard; got != nil {
			t.Errorf("a refused change switched it on: %+v", got)
		}
		back := boardBlock(t, p.mustSet(t, block, "C", leaderboard.ScoreTypeReps), block).Leaderboard
		if back == nil || back.LeaderboardID != first.LeaderboardID || back.ResultsCount != 1 {
			t.Errorf("switched on again = %+v, want the same leaderboard with its result", back)
		}
	})

	t.Run("switching off keeps the row", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-off", 2)
		blocks := p.blocks(t)
		p.disable(t, blocks[0].ID) // never had one
		p.mustSet(t, blocks[0].ID, "A", leaderboard.ScoreTypeReps)
		p.disable(t, blocks[0].ID)
		if got := boardBlock(t, p.detail(t), blocks[0].ID).Leaderboard; got != nil {
			t.Fatalf("still shown: %+v", got)
		}
		var at, again time.Time
		const q = `SELECT disabled_at FROM mentorix.program_block_leaderboards WHERE program_id = $1`
		if err := pool.QueryRow(ctx, q, p.programID).Scan(&at); err != nil {
			t.Fatalf("disabled_at: %v", err)
		}
		p.disable(t, blocks[0].ID)
		if err := pool.QueryRow(ctx, q, p.programID).Scan(&again); err != nil || !again.Equal(at) {
			t.Errorf("repeated switch-off moved disabled_at from %v to %v (%v)", at, again, err)
		}
	})

	t.Run("blocks that cannot take one", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-refuse", 1)
		other := newBoardProgram(t, pool, "lb-refuse-other", 1)
		block := p.blocks(t)[0].ID
		d, err := createNoteBlockStore(ctx, p.store, p.trainer, p.programID, p.weekID, p.dayID, "rest well", 0)
		if err != nil {
			t.Fatalf("note: %v", err)
		}
		note := d.Weeks[0].Days[0].Blocks[1]
		if _, err := p.set(note.ID, "A", leaderboard.ScoreTypeReps); !errors.Is(err, program.ErrValidation) {
			t.Errorf("note block = %v, want ErrValidation", err)
		}
		d, err = p.store.AddWeek(ctx, p.trainer, p.programID)
		if err != nil {
			t.Fatalf("AddWeek: %v", err)
		}
		foreign := other.blocks(t)[0].ID
		for name, tc := range map[string]struct{ week, block uuid.UUID }{
			"another week":    {d.Weeks[1].ID, block},
			"another program": {p.weekID, foreign},
			"unknown block":   {p.weekID, uuid.New()},
		} {
			in := program.LeaderboardInput{Title: "A", ScoreType: leaderboard.ScoreTypeReps}
			if _, err := p.svc.SetBlockLeaderboard(ctx, p.trainer, p.programID, tc.week, tc.block, in); !errors.Is(err, program.ErrNotFound) {
				t.Errorf("%s: set = %v, want ErrNotFound", name, err)
			}
			if err := p.svc.DisableBlockLeaderboard(ctx, p.trainer, p.programID, tc.week, tc.block); !errors.Is(err, program.ErrNotFound) {
				t.Errorf("%s: disable = %v, want ErrNotFound", name, err)
			}
		}
		if n := p.boardCount(t) + other.boardCount(t); n != 0 {
			t.Errorf("leaderboards = %d, want 0", n)
		}
	})

	t.Run("merge and ungroup are refused while it is on", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-merge", 3)
		blocks := p.blocks(t)
		p.mustSet(t, blocks[1].ID, "A", leaderboard.ScoreTypeReps)
		for name, ids := range map[string][]uuid.UUID{
			"first":  {blocks[1].ID, blocks[2].ID},
			"second": {blocks[0].ID, blocks[1].ID},
		} {
			if err := p.merge(ids...); !errors.Is(err, program.ErrBlockHasLeaderboard) {
				t.Errorf("merge with the block %s = %v, want ErrBlockHasLeaderboard", name, err)
			}
		}
		if got := p.blocks(t); len(got) != 3 {
			t.Fatalf("blocks after the refusals = %d, want 3", len(got))
		}
		p.disable(t, blocks[1].ID)
		if err := p.merge(blocks[0].ID, blocks[1].ID); err != nil {
			t.Fatalf("merge while off: %v", err)
		}

		group := blocks[0].ID
		p.mustSet(t, group, "G", leaderboard.ScoreTypeReps)
		if err := p.ungroup(group); !errors.Is(err, program.ErrBlockHasLeaderboard) {
			t.Fatalf("ungroup = %v, want ErrBlockHasLeaderboard", err)
		}
		if got := p.blocks(t); len(got) != 2 || len(got[0].Exercises) != 2 {
			t.Fatalf("the refused ungroup changed the day: %+v", got)
		}
		p.disable(t, group)
		if err := p.ungroup(group); err != nil {
			t.Fatalf("ungroup while off: %v", err)
		}
		for _, b := range p.blocks(t) {
			if b.Leaderboard != nil {
				t.Errorf("a new single has a leaderboard: %+v", b.Leaderboard)
			}
		}
	})

	t.Run("copy and duplicate take the settings, not the results", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-copy", 1)
		source := p.blocks(t)[0]
		board := boardBlock(t, p.mustSet(t, source.ID, "Fran", leaderboard.ScoreTypeTime), source.ID).Leaderboard
		insertResult(t, pool, board.LeaderboardID, "lb-copy-athlete")
		assertCopy := func(what string, b program.DayBlock) {
			t.Helper()
			got := b.Leaderboard
			if got == nil || got.LeaderboardID == board.LeaderboardID || got.Title != "Fran" ||
				got.ScoreType != leaderboard.ScoreTypeTime || got.ResultsCount != 0 {
				t.Errorf("%s: leaderboard = %+v", what, got)
			}
		}

		d, err := p.svc.CopyDayBlock(ctx, p.trainer, p.programID, p.weekID, source.ID, p.dayID)
		if err != nil {
			t.Fatalf("CopyDayBlock: %v", err)
		}
		assertCopy("copy", d.Weeks[0].Days[0].Blocks[1])
		d, err = p.svc.DuplicateBlockExercise(ctx, p.trainer, p.programID, p.weekID, source.ID, source.Exercises[0].ID)
		if err != nil {
			t.Fatalf("DuplicateBlockExercise: %v", err)
		}
		assertCopy("duplicate", d.Weeks[0].Days[0].Blocks[1])

		p.disable(t, source.ID)
		before := p.boardCount(t)
		if _, err := p.svc.CopyDayBlock(ctx, p.trainer, p.programID, p.weekID, source.ID, p.dayID); err != nil {
			t.Fatalf("CopyDayBlock while off: %v", err)
		}
		if _, err := p.svc.DuplicateBlockExercise(ctx, p.trainer, p.programID, p.weekID, source.ID, source.Exercises[0].ID); err != nil {
			t.Fatalf("DuplicateBlockExercise while off: %v", err)
		}
		if after := p.boardCount(t); after != before {
			t.Errorf("copies of a switched-off block added %d leaderboards", after-before)
		}
	})

	t.Run("a group keeps its one leaderboard on duplicate and extract", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-group", 2)
		blocks := p.blocks(t)
		if err := p.merge(blocks[0].ID, blocks[1].ID); err != nil {
			t.Fatalf("merge: %v", err)
		}
		group := p.blocks(t)[0]
		p.mustSet(t, group.ID, "G", leaderboard.ScoreTypeReps)
		if _, err := p.svc.DuplicateBlockExercise(ctx, p.trainer, p.programID, p.weekID, group.ID, group.Exercises[0].ID); err != nil {
			t.Fatalf("duplicate: %v", err)
		}
		d, err := p.svc.ExtractBlockExercise(ctx, p.trainer, p.programID, p.weekID, group.ID, group.Exercises[0].ID, 0)
		if err != nil {
			t.Fatalf("extract: %v", err)
		}
		for _, b := range d.Weeks[0].Days[0].Blocks {
			if (b.Leaderboard != nil) != (b.ID == group.ID) {
				t.Errorf("block %v leaderboard = %+v", b.ID, b.Leaderboard)
			}
		}
		// Deleting the block leaves the row: athletes on the published version still see it.
		if _, err := p.svc.DeleteDayBlock(ctx, p.trainer, p.programID, p.weekID, group.ID); err != nil {
			t.Fatalf("delete block: %v", err)
		}
		if n := p.boardCount(t); n != 1 {
			t.Errorf("leaderboards after the block was deleted = %d, want 1", n)
		}
	})

	t.Run("two saves at once", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-tabs", 1)
		block := p.blocks(t)[0].ID
		errs := make(chan error, 8)
		for i := range 8 {
			go func() {
				_, err := p.set(block, strings.Repeat("a", i+1), leaderboard.ScoreTypeReps)
				errs <- err
			}()
		}
		for range 8 {
			if err := <-errs; err != nil {
				t.Errorf("concurrent save: %v", err)
			}
		}
		if n := p.boardCount(t); n != 1 {
			t.Errorf("leaderboards = %d, want 1", n)
		}
	})

	t.Run("a type change waits for a result being written", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-race-type", 1)
		block := p.blocks(t)[0].ID
		board := boardBlock(t, p.mustSet(t, block, "A", leaderboard.ScoreTypeReps), block).Leaderboard
		athlete := newTrainer(t, pool, "lb-race-type-athlete@test.com", "")

		err := afterBlocked(t, pool, func(tx pgx.Tx) {
			// What a result write does: the leaderboard row, then the result.
			mustExec(t, tx, `SELECT id FROM mentorix.program_block_leaderboards WHERE id = $1 FOR NO KEY UPDATE`, board.LeaderboardID)
			mustExec(t, tx, `INSERT INTO mentorix.program_block_leaderboard_results
				(program_block_leaderboard_id, client_user_id, reps, rank_value) VALUES ($1, $2, 10, -10)`, board.LeaderboardID, athlete)
		}, func() error {
			_, err := p.set(block, "A", leaderboard.ScoreTypeTime)
			return err
		})

		if !errors.Is(err, program.ErrLeaderboardHasResults) {
			t.Fatalf("type change = %v, want ErrLeaderboardHasResults", err)
		}
	})

	lockProgram := func(t *testing.T, tx pgx.Tx, programID uuid.UUID) {
		t.Helper()
		mustExec(t, tx, `SELECT id FROM mentorix.programs WHERE id = $1 FOR UPDATE`, programID)
	}
	switchOn := func(t *testing.T, tx pgx.Tx, p boardProgram, blockKey uuid.UUID) {
		t.Helper()
		mustExec(t, tx, `INSERT INTO mentorix.program_block_leaderboards (program_id, block_key, title, score_type, created_by, modified_by)
			VALUES ($1, $2, 'A', 'reps', $3, $3)`, p.programID, blockKey, p.trainer)
	}

	t.Run("merge sees a leaderboard switched on while it waited", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-race-merge", 2)
		blocks := p.blocks(t)
		err := afterBlocked(t, pool, func(tx pgx.Tx) {
			lockProgram(t, tx, p.programID)
			switchOn(t, tx, p, blocks[1].BlockKey)
		}, func() error { return p.merge(blocks[0].ID, blocks[1].ID) })
		if !errors.Is(err, program.ErrBlockHasLeaderboard) {
			t.Fatalf("merge = %v, want ErrBlockHasLeaderboard", err)
		}
	})

	t.Run("ungroup sees a leaderboard switched on while it waited", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-race-ungroup", 2)
		blocks := p.blocks(t)
		if err := p.merge(blocks[0].ID, blocks[1].ID); err != nil {
			t.Fatalf("merge: %v", err)
		}
		group := p.blocks(t)[0]
		err := afterBlocked(t, pool, func(tx pgx.Tx) {
			lockProgram(t, tx, p.programID)
			switchOn(t, tx, p, group.BlockKey)
		}, func() error { return p.ungroup(group.ID) })
		if !errors.Is(err, program.ErrBlockHasLeaderboard) {
			t.Fatalf("ungroup = %v, want ErrBlockHasLeaderboard", err)
		}
	})

	t.Run("switching on a block merged away while it waited", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-race-gone", 2)
		blocks := p.blocks(t)
		err := afterBlocked(t, pool, func(tx pgx.Tx) {
			lockProgram(t, tx, p.programID)
			mustExec(t, tx, `DELETE FROM mentorix.program_week_day_blocks WHERE id = $1`, blocks[1].ID)
		}, func() error {
			_, err := p.set(blocks[1].ID, "A", leaderboard.ScoreTypeReps)
			return err
		})
		if !errors.Is(err, program.ErrNotFound) || p.boardCount(t) != 0 {
			t.Fatalf("set = %v with %d leaderboards, want ErrNotFound and none", err, p.boardCount(t))
		}
	})

	t.Run("switching on a program deleted while it waited", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-race-deleted", 1)
		block := p.blocks(t)[0].ID
		err := afterBlocked(t, pool, func(tx pgx.Tx) {
			mustExec(t, tx, `UPDATE mentorix.programs SET deleted_at = now() WHERE id = $1`, p.programID)
		}, func() error {
			_, err := p.set(block, "A", leaderboard.ScoreTypeReps)
			return err
		})
		if !errors.Is(err, program.ErrNotFound) || p.boardCount(t) != 0 {
			t.Fatalf("set = %v with %d leaderboards, want ErrNotFound and none", err, p.boardCount(t))
		}
	})

	t.Run("over HTTP", func(t *testing.T) {
		p := newBoardProgram(t, pool, "lb-http", 2)
		blocks := p.blocks(t)
		const secret = "leaderboard-http-jwt-secret-min-32-ch"
		e := echo.New()
		e.HTTPErrorHandler = httpx.ErrorHandler
		program.NewHandlers(p.svc, pool, secret).Mount(e)
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
			Issuer: auth.Issuer, Subject: p.trainer.String(), ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		}).SignedString([]byte(secret))
		if err != nil {
			t.Fatal(err)
		}
		env := mountedEnv{e: e}
		week := "/programs/" + p.programID.String() + "/weeks/" + p.weekID.String()
		path := week + "/blocks/" + blocks[0].ID.String() + "/leaderboard"

		rec := env.do(http.MethodPut, path, token, `{"title":"Fran","score_type":"time"}`)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"results_count":0`) ||
			!strings.Contains(rec.Body.String(), `"leaderboard":null`) {
			t.Fatalf("PUT = %d %s", rec.Code, rec.Body.String())
		}
		merge := `{"block_ids":["` + blocks[0].ID.String() + `","` + blocks[1].ID.String() + `"]}`
		assertErrorBody(t, env.do(http.MethodPost, week+"/days/"+p.dayID.String()+"/blocks/merge", token, merge),
			http.StatusConflict, httpx.CodeBlockHasLeaderboard)
		insertResult(t, pool, boardBlock(t, p.detail(t), blocks[0].ID).Leaderboard.LeaderboardID, "lb-http-athlete")
		assertErrorBody(t, env.do(http.MethodPut, path, token, `{"title":"Fran","score_type":"reps"}`),
			http.StatusConflict, httpx.CodeLeaderboardHasResults)
		if rec := env.do(http.MethodDelete, path, token, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE = %d %s", rec.Code, rec.Body.String())
		}
	})
}
