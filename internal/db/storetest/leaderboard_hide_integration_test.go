//go:build integration

package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/program"
)

// hiddenRow is the stored hide of one athlete on one leaderboard.
type hiddenRow struct {
	reason   string
	hiddenAt time.Time
	edited   bool
	hiddenBy *uuid.UUID
}

func (a arena) hiddenRows(t *testing.T, client, board uuid.UUID) []hiddenRow {
	t.Helper()
	rows, err := a.pool.Query(context.Background(), `SELECT reason, hidden_at, edited_after_hidden, hidden_by
		FROM mentorix.program_block_leaderboard_hidden_clients
		WHERE client_user_id = $1 AND program_block_leaderboard_id = $2`, client, board)
	if err != nil {
		t.Fatalf("hidden rows: %v", err)
	}
	var out []hiddenRow
	var r hiddenRow
	if _, err := pgx.ForEachRow(rows, []any{&r.reason, &r.hiddenAt, &r.edited, &r.hiddenBy}, func() error {
		out = append(out, r)
		return nil
	}); err != nil {
		t.Fatalf("hidden rows: %v", err)
	}
	return out
}

func (a arena) hide(t *testing.T, result uuid.UUID, reason string) {
	t.Helper()
	if err := a.boards.HideResult(context.Background(), a.trainer, result, reason); err != nil {
		t.Fatalf("HideResult: %v", err)
	}
}

func (a arena) unhide(t *testing.T, result uuid.UUID) {
	t.Helper()
	if err := a.boards.UnhideResult(context.Background(), a.trainer, result); err != nil {
		t.Fatalf("UnhideResult: %v", err)
	}
}

func (a arena) trainerRanking(t *testing.T, board uuid.UUID) leaderboard.TrainerRanking {
	t.Helper()
	got, err := a.boards.TrainerRanking(context.Background(), a.trainer, a.programID, board)
	if err != nil {
		t.Fatalf("TrainerRanking: %v", err)
	}
	return got
}

func (a arena) listItem(t *testing.T, client, board uuid.UUID) leaderboard.ListItem {
	t.Helper()
	list, err := a.boards.List(context.Background(), client, &a.programID)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	i := slices.IndexFunc(list.Items, func(item leaderboard.ListItem) bool { return item.LeaderboardID == board })
	if i < 0 {
		t.Fatalf("the list does not hold the leaderboard")
	}
	return list.Items[i]
}

func trainerEntryOf(t *testing.T, r leaderboard.TrainerRanking, client uuid.UUID) leaderboard.TrainerEntry {
	t.Helper()
	i := slices.IndexFunc(r.Entries, func(e leaderboard.TrainerEntry) bool { return e.UserID == client })
	if i < 0 {
		t.Fatalf("no trainer entry of %v", client)
	}
	return r.Entries[i]
}

// hideField is a leaderboard where x (30) is first, y and z (20) share the next place and
// w has no result. The athletes' ids are kept by name.
type hideField struct {
	arena
	board, x, y, z, w uuid.UUID
}

func newHideField(t *testing.T, pool *pgxpool.Pool, prefix string) hideField {
	t.Helper()
	f := hideField{arena: newArena(t, pool, prefix, 1)}
	f.x, f.y, f.z, f.w = f.athlete(t, "x"), f.athlete(t, "y"), f.athlete(t, "z"), f.athlete(t, "w")
	f.board = f.arena.board(t, f.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
	f.mustPut(t, f.y, f.board, reps(20))
	f.mustPut(t, f.z, f.board, reps(20))
	f.mustPut(t, f.x, f.board, reps(30))
	return f
}

func TestLeaderboardHide(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()

	t.Run("for other athletes the result does not exist", func(t *testing.T) {
		f := newHideField(t, pool, "lbh-others")
		result := f.resultID(t, f.x, f.board)
		before := f.listItem(t, f.y, f.board).LastResultAt
		f.hide(t, result, "  Wrong weight ")

		for name, viewer := range map[string]uuid.UUID{"open": f.y, "locked": f.w} {
			ranking := f.get(t, viewer, f.board)
			item := f.listItem(t, viewer, f.board)
			raw, err := json.Marshal(map[string]any{"ranking": ranking, "item": item})
			if err != nil {
				t.Fatal(err)
			}
			for _, forbidden := range []string{f.x.String(), result.String(), "Wrong weight"} {
				if strings.Contains(string(raw), forbidden) {
					t.Errorf("%s answer contains %s: %s", name, forbidden, raw)
				}
			}
			if ranking.ParticipantsCount != 4 || ranking.SubmittedCount != 2 || ranking.NotSubmittedCount != 1 {
				t.Errorf("%s counts = %d %d %d, want 4 2 1", name,
					ranking.ParticipantsCount, ranking.SubmittedCount, ranking.NotSubmittedCount)
			}
			if item.LastResultAt == nil || before == nil || !item.LastResultAt.Before(*before) {
				t.Errorf("%s last_result_at = %v, was %v with the hidden one", name, item.LastResultAt, before)
			}
		}
		open := f.get(t, f.y, f.board)
		if len(open.Entries) != 2 || open.Entries[0].Rank != 1 || open.Entries[1].Rank != 1 || open.MyResult.Rank == nil ||
			*open.MyResult.Rank != 1 {
			t.Errorf("entries = %+v", open.Entries)
		}
		if got := f.listItem(t, f.y, f.board); len(got.Top) != 2 || got.MyRank == nil || *got.MyRank != 1 {
			t.Errorf("list item = %+v", got)
		}
		if got := f.get(t, f.w, f.board); len(got.TeaserAvatars) != 2 {
			t.Errorf("teasers = %d, want 2", len(got.TeaserAvatars))
		}
		rows := f.hiddenRows(t, f.x, f.board)
		if len(rows) != 1 || rows[0].reason != "Wrong weight" || rows[0].edited || rows[0].hiddenBy == nil ||
			*rows[0].hiddenBy != f.trainer {
			t.Errorf("hidden rows = %+v", rows)
		}
	})

	t.Run("the author keeps the ranking without a row and a place", func(t *testing.T) {
		f := newHideField(t, pool, "lbh-author")
		f.hide(t, f.resultID(t, f.x, f.board), "Wrong weight")

		got := f.get(t, f.x, f.board)
		if got.Locked || len(got.TeaserAvatars) != 0 || len(got.Entries) != 2 || got.SubmittedCount != 2 ||
			got.NotSubmittedCount != 1 {
			t.Fatalf("ranking = %+v", got)
		}
		my := got.MyResult
		if my == nil || my.Rank != nil || my.Hidden == nil || my.Hidden.Reason != "Wrong weight" || *my.Score.Reps != 30 {
			t.Fatalf("my_result = %+v", my)
		}
		item := f.listItem(t, f.x, f.board)
		if item.MyStatus != leaderboard.MyStatusHidden || item.MyRank != nil || item.MyScore == nil || len(item.Top) != 2 {
			t.Errorf("list item = %+v", item)
		}
		same := f.mustPut(t, f.x, f.board, reps(30))
		if same.PreviousRank != nil || same.MyResult.Rank != nil || f.hiddenRows(t, f.x, f.board)[0].edited {
			t.Errorf("identical resend: previous %v, my %+v, rows %+v", same.PreviousRank, same.MyResult,
				f.hiddenRows(t, f.x, f.board))
		}
		changed := f.mustPut(t, f.x, f.board, reps(31))
		if changed.PreviousRank != nil || changed.MyResult.Rank != nil || changed.MyResult.Hidden == nil {
			t.Errorf("changed: previous %v, my %+v", changed.PreviousRank, changed.MyResult)
		}
		if !f.hiddenRows(t, f.x, f.board)[0].edited {
			t.Error("a changed result did not set edited_after_hidden")
		}
		// Reactions they give still work, on their own result they are refused as ever.
		f.fire(t, f.x, f.resultID(t, f.y, f.board))

		days, err := leaderboard.NewStore(pool).DayResults(ctx, f.x,
			[]leaderboard.TrainerDay{{TrainerID: f.trainerID, DayKey: got.DayKey}})
		if err != nil {
			t.Fatalf("DayResults: %v", err)
		}
		results := days[leaderboard.TrainerDay{TrainerID: f.trainerID, DayKey: got.DayKey}]
		if len(results) != 1 || results[0].Rank != nil || results[0].ParticipantsCount != 4 {
			t.Errorf("day results = %+v", results)
		}
	})

	t.Run("the trainer sees it without a place, and unhiding brings it back", func(t *testing.T) {
		f := newHideField(t, pool, "lbh-trainer")
		result := f.resultID(t, f.x, f.board)
		f.hide(t, result, "Wrong weight")

		list, err := f.boards.TrainerList(ctx, f.trainer, f.programID)
		if err != nil {
			t.Fatalf("TrainerList: %v", err)
		}
		if got := list.Items[0]; got.SubmittedCount != 2 || got.HiddenCount != 1 || got.ParticipantsCount != 4 {
			t.Errorf("trainer list = %+v", got)
		}
		ranking := f.trainerRanking(t, f.board)
		e := trainerEntryOf(t, ranking, f.x)
		if e.Rank != nil || e.Hidden == nil || e.Hidden.Reason != "Wrong weight" || !e.IsParticipant || e.EditedAfterHidden {
			t.Errorf("hidden entry = %+v", e)
		}
		if other := trainerEntryOf(t, ranking, f.y); other.Rank == nil || *other.Rank != 1 || other.Hidden != nil {
			t.Errorf("visible entry = %+v", other)
		}
		if len(ranking.Entries) != 3 || len(ranking.NotSubmitted) != 1 || ranking.HiddenCount != 1 {
			t.Errorf("ranking = %+v", ranking)
		}

		f.mustPut(t, f.x, f.board, reps(40))
		if e := trainerEntryOf(t, f.trainerRanking(t, f.board), f.x); !e.EditedAfterHidden {
			t.Errorf("edited entry = %+v", e)
		}
		f.unhide(t, result)
		f.unhide(t, result)
		if rows := f.hiddenRows(t, f.x, f.board); len(rows) != 0 {
			t.Errorf("rows after unhide = %+v", rows)
		}
		got := f.get(t, f.y, f.board)
		if len(got.Entries) != 3 || got.Entries[0].UserID != f.x || *got.MyResult.Rank != 2 {
			t.Errorf("after unhide: %+v", got)
		}
		if got := f.listItem(t, f.x, f.board); got.MyStatus != leaderboard.MyStatusSubmitted || *got.MyRank != 1 {
			t.Errorf("author after unhide: %+v", got)
		}
	})

	t.Run("delete and re-entry do not escape it", func(t *testing.T) {
		f := newHideField(t, pool, "lbh-reentry")
		f.hide(t, f.resultID(t, f.x, f.board), "Wrong weight")
		if err := f.boards.DeleteResult(ctx, f.x, f.board); err != nil {
			t.Fatalf("DeleteResult: %v", err)
		}
		gone := f.get(t, f.x, f.board)
		if !gone.Locked || gone.NotSubmittedCount != 2 || gone.SubmittedCount != 2 {
			t.Errorf("without a result: %+v", gone)
		}
		if got := f.listItem(t, f.x, f.board); got.MyStatus != leaderboard.MyStatusNotSubmitted {
			t.Errorf("list item = %+v", got)
		}
		if got := f.trainerRanking(t, f.board); got.HiddenCount != 0 || len(got.NotSubmitted) != 2 {
			t.Errorf("trainer ranking = %+v", got)
		}
		back := f.mustPut(t, f.x, f.board, reps(30))
		if back.PreviousRank != nil || back.MyResult.Rank != nil || back.MyResult.Hidden == nil || len(back.Entries) != 2 {
			t.Errorf("entered again: %+v", back)
		}
		if rows := f.hiddenRows(t, f.x, f.board); len(rows) != 1 || !rows[0].edited {
			t.Errorf("rows = %+v", rows)
		}
	})

	t.Run("hiding again updates the reason and time, by the database clock", func(t *testing.T) {
		f := newHideField(t, pool, "lbh-again")
		result := f.resultID(t, f.x, f.board)
		clock := func() (now time.Time) {
			if err := pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
				t.Fatal(err)
			}
			return now
		}
		start := clock()
		f.hide(t, result, "first")
		first := f.hiddenRows(t, f.x, f.board)[0]
		if first.hiddenAt.Before(start) || first.hiddenAt.After(clock()) {
			t.Errorf("hidden_at %v is not the database's", first.hiddenAt)
		}
		f.mustPut(t, f.x, f.board, reps(31))
		f.hide(t, result, "second")
		rows := f.hiddenRows(t, f.x, f.board)
		if len(rows) != 1 || rows[0].reason != "second" || rows[0].edited || !rows[0].hiddenAt.After(first.hiddenAt) {
			t.Errorf("rows = %+v, first %+v", rows, first)
		}
	})

	t.Run("a switched off leaderboard, an archived program and a former participant", func(t *testing.T) {
		f := newHideField(t, pool, "lbh-off")
		x, y := f.resultID(t, f.x, f.board), f.resultID(t, f.y, f.board)
		execSQL(t, pool, "block", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, f.x)
		f.hide(t, x, "former")
		ranking := f.trainerRanking(t, f.board)
		if e := trainerEntryOf(t, ranking, f.x); e.Rank != nil || e.IsParticipant || e.Hidden == nil {
			t.Errorf("former entry = %+v", e)
		}
		if ranking.HiddenCount != 0 {
			t.Errorf("hidden_count = %d, former participants are not counted", ranking.HiddenCount)
		}
		f.unhide(t, x)

		f.disable(t, f.blocks(t)[0].ID)
		f.hide(t, y, "off")
		f.unhide(t, y)
		if _, err := program.NewService(pool).Archive(ctx, f.trainer, f.programID); err != nil {
			t.Fatalf("Archive: %v", err)
		}
		f.hide(t, y, "archived")
		if rows := f.hiddenRows(t, f.y, f.board); len(rows) != 1 {
			t.Errorf("rows = %+v", rows)
		}
		f.unhide(t, y)
	})

	t.Run("only the program's creator, and one answer for everyone else", func(t *testing.T) {
		f := newHideField(t, pool, "lbh-owner")
		result := f.resultID(t, f.x, f.board)
		stranger := newArena(t, pool, "lbh-stranger", 1).trainer
		check := func(what string, trainer, id uuid.UUID) {
			t.Helper()
			if err := f.boards.HideResult(ctx, trainer, id, "r"); !errors.Is(err, leaderboard.ErrNotFound) {
				t.Errorf("hide %s: %v, want ErrNotFound", what, err)
			}
			if err := f.boards.UnhideResult(ctx, trainer, id); !errors.Is(err, leaderboard.ErrNotFound) {
				t.Errorf("unhide %s: %v, want ErrNotFound", what, err)
			}
		}
		check("of a stranger", stranger, result)
		check("of an absent result", f.trainer, uuid.New())
		for _, reason := range []string{"", "  ", "a\nb", strings.Repeat("a", 201)} {
			if err := f.boards.HideResult(ctx, f.trainer, result, reason); !errors.Is(err, leaderboard.ErrInvalidInput) {
				t.Errorf("reason %q: %v", reason, err)
			}
		}
		if rows := f.hiddenRows(t, f.x, f.board); len(rows) != 0 {
			t.Fatalf("rows after refusals = %+v", rows)
		}
		f.hide(t, result, strings.Repeat("я", 200))
		if err := f.boards.UnhideResult(ctx, stranger, result); !errors.Is(err, leaderboard.ErrNotFound) {
			t.Errorf("stranger unhides: %v", err)
		}
		if rows := f.hiddenRows(t, f.x, f.board); len(rows) != 1 {
			t.Errorf("a stranger removed the hide: %+v", rows)
		}
		execSQL(t, pool, "delete program", `UPDATE mentorix.programs SET deleted_at = now() WHERE id = $1`, f.programID)
		check("in a deleted program", f.trainer, result)
	})

	t.Run("fires and overtaking", func(t *testing.T) {
		f := newHideField(t, pool, "lbh-fires")
		for i, id := range []uuid.UUID{f.x, f.y, f.z} {
			addIdentity(t, pool, id, auth.ProviderTelegram, strconv.Itoa(880000+i))
		}
		x, y := f.resultID(t, f.x, f.board), f.resultID(t, f.y, f.board)
		f.fire(t, f.y, x)
		execSQL(t, pool, "drop other rows", `DELETE FROM mentorix.notification_outbox WHERE event_type <> 'leaderboard_reactions'`)
		f.hide(t, x, "r")

		for _, call := range []func(context.Context, uuid.UUID, uuid.UUID) (leaderboard.ReactionState, error){
			f.boards.PutReaction, f.boards.DeleteReaction,
		} {
			if _, err := call(ctx, f.y, x); !errors.Is(err, leaderboard.ErrNotFound) {
				t.Errorf("reaction on a hidden result: %v, want ErrNotFound", err)
			}
			if _, err := call(ctx, f.x, x); !errors.Is(err, leaderboard.ErrOwnResult) {
				t.Errorf("reaction on the own hidden result: %v, want ErrOwnResult", err)
			}
		}
		f.makeDue(t)
		w, sender, _ := newWorkerUnderTest(pool)
		drainOutbox(t, w)
		if len(sender.messages) != 0 {
			t.Errorf("messages about a hidden result = %+v", sender.messages)
		}

		// A hidden result overtakes nobody and is not overtaken; unhiding announces nothing.
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		f.mustPut(t, f.x, f.board, reps(100))
		f.mustPut(t, f.w, f.board, reps(5))
		f.mustPut(t, f.w, f.board, reps(21))
		if got := recipients(f.boardEvents(t, "leaderboard_overtaken", f.board)); !slices.Equal(got, sortedIDs(f.y, f.z)) {
			t.Errorf("overtaken = %v, want y and z %v", got, sortedIDs(f.y, f.z))
		}
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		f.unhide(t, x)
		f.hide(t, y, "r")
		f.mustPut(t, f.z, f.board, reps(200))
		if got := recipients(f.boardEvents(t, "leaderboard_overtaken", f.board)); !slices.Equal(got, sortedIDs(f.x, f.w)) {
			t.Errorf("overtaken with y hidden = %v, want x and w %v", got, sortedIDs(f.x, f.w))
		}
		if n := countRows(t, pool, `SELECT count(*) FROM mentorix.notification_outbox WHERE event_type <> 'leaderboard_overtaken'`); n != 0 {
			t.Errorf("unhiding or hiding wrote %d other rows", n)
		}
	})

	t.Run("both ranking queries give the same places", func(t *testing.T) {
		f := newHideField(t, pool, "lbh-places")
		v := f.athlete(t, "v")
		f.mustPut(t, v, f.board, reps(10))
		f.hide(t, f.resultID(t, f.y, f.board), "r")

		q := sqlc.New(pool)
		ranking, err := q.ListLeaderboardStandings(ctx, sqlc.ListLeaderboardStandingsParams{
			ViewerUserID: pgconv.ToPGUUID(uuid.Nil), LeaderboardIds: pgconv.UUIDSlice([]uuid.UUID{f.board}),
		})
		if err != nil {
			t.Fatalf("standings: %v", err)
		}
		notice, err := q.ListLeaderboardNoticeStandings(ctx, sqlc.ListLeaderboardNoticeStandingsParams{
			LeaderboardID: pgconv.ToPGUUID(f.board), UserIds: pgconv.UUIDSlice([]uuid.UUID{f.x, f.y, f.z, f.w, v}),
		})
		if err != nil {
			t.Fatalf("notice standings: %v", err)
		}
		places := map[uuid.UUID]int32{}
		for _, r := range ranking {
			if r.ResultID.Valid && !r.HiddenAt.Valid {
				places[pgconv.FromPGUUID(r.ClientUserID)] = r.Place
			}
		}
		noticePlaces := map[uuid.UUID]int32{}
		for _, r := range notice {
			if r.HasResult {
				noticePlaces[pgconv.FromPGUUID(r.ClientUserID)] = r.Place
			}
		}
		want := map[uuid.UUID]int32{f.x: 1, f.z: 2, v: 3}
		for name, got := range map[string]map[uuid.UUID]int32{"ranking": places, "notice": noticePlaces} {
			if len(got) != len(want) || got[f.x] != 1 || got[f.z] != 2 || got[v] != 3 {
				t.Errorf("%s places = %v, want %v", name, got, want)
			}
		}
		if len(notice) != 5 {
			t.Errorf("notice rows = %d, want every participant", len(notice))
		}
	})
}

func TestLeaderboardHide_withoutAResultSortsByName(t *testing.T) {
	pool := NewPool(t)
	f := newHideField(t, pool, "lbh-order")
	execSQL(t, pool, "name", `UPDATE mentorix.users SET display_name = 'a' WHERE id = $1`, f.x)
	f.hide(t, f.resultID(t, f.x, f.board), "r")
	if err := f.boards.DeleteResult(context.Background(), f.x, f.board); err != nil {
		t.Fatalf("DeleteResult: %v", err)
	}
	got := f.trainerRanking(t, f.board).NotSubmitted
	if len(got) != 2 || got[0].UserID != f.x || got[1].UserID != f.w {
		t.Errorf("not_submitted = %+v, want the hidden athlete where the name puts them", got)
	}
}

// holdTx opens a transaction that stays open until the test commits it.
func holdTx(t *testing.T, pool *pgxpool.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// startWaiting runs op and returns once it waits for a lock.
func startWaiting(t *testing.T, pool *pgxpool.Pool, op func() error) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- op() }()
	waitForLockWait(t, pool)
	return done
}

func finish(t *testing.T, tx pgx.Tx, done <-chan error) error {
	t.Helper()
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting after the commit")
		return nil
	}
}

func TestLeaderboardHide_concurrency(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	const lockBoard = `SELECT 1 FROM mentorix.program_block_leaderboards WHERE id = $1 FOR NO KEY UPDATE`
	const lockUser = `SELECT 1 FROM mentorix.users WHERE id = $1 FOR UPDATE`

	t.Run("a hide waits for a result write", func(t *testing.T) {
		f := newHideField(t, pool, "lbhc-write-first")
		result := f.resultID(t, f.x, f.board)
		tx := holdTx(t, pool)
		mustExec(t, tx, lockBoard, f.board)
		done := startWaiting(t, pool, func() error { return f.boards.HideResult(ctx, f.trainer, result, "r") })
		mustExec(t, tx, `UPDATE mentorix.program_block_leaderboard_results SET reps = 31 WHERE id = $1`, result)
		if err := finish(t, tx, done); err != nil {
			t.Fatalf("HideResult: %v", err)
		}
		if rows := f.hiddenRows(t, f.x, f.board); len(rows) != 1 || rows[0].edited {
			t.Errorf("rows = %+v", rows)
		}
	})

	t.Run("a result write that waited for a hide sees it", func(t *testing.T) {
		f := newHideField(t, pool, "lbhc-hide-first")
		version := f.version(t, f.x)
		tx := holdTx(t, pool)
		mustExec(t, tx, lockBoard, f.board)
		mustExec(t, tx, `INSERT INTO mentorix.program_block_leaderboard_hidden_clients
			(program_block_leaderboard_id, client_user_id, hidden_at, hidden_by, reason)
			VALUES ($1, $2, clock_timestamp(), $3, 'r')`, f.board, f.x, f.trainer)
		var got leaderboard.ResultResponse
		done := startWaiting(t, pool, func() (err error) {
			got, err = f.put(f.x, f.board, version, reps(50))
			return err
		})
		if err := finish(t, tx, done); err != nil {
			t.Fatalf("PutResult: %v", err)
		}
		if got.PreviousRank != nil || got.MyResult.Rank != nil || got.MyResult.Hidden == nil {
			t.Errorf("answer = %+v", got)
		}
		if rows := f.hiddenRows(t, f.x, f.board); len(rows) != 1 || !rows[0].edited {
			t.Errorf("rows = %+v", rows)
		}
		if n := len(f.boardEvents(t, "leaderboard_overtaken", f.board)); n != 2 {
			// The two rows are from x passing y and z before the hide.
			t.Errorf("overtaken rows = %d, want the 2 from before the hide", n)
		}
	})

	t.Run("hides at once leave one row", func(t *testing.T) {
		f := newHideField(t, pool, "lbhc-twice")
		result := f.resultID(t, f.x, f.board)
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = f.boards.HideResult(ctx, f.trainer, result, "r"+strconv.Itoa(i))
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("HideResult: %v", err)
		}
		if rows := f.hiddenRows(t, f.x, f.board); len(rows) != 1 {
			t.Errorf("rows = %+v", rows)
		}
	})

	// The deletion holds the author's account and then cascades to the result. A hide that
	// took the result before the account would deadlock here.
	t.Run("the author's account is deleted during a hide", func(t *testing.T) {
		f := newHideField(t, pool, "lbhc-author")
		result := f.resultID(t, f.x, f.board)
		tx := holdTx(t, pool)
		mustExec(t, tx, lockUser, f.x)
		done := startWaiting(t, pool, func() error { return f.boards.HideResult(ctx, f.trainer, result, "r") })
		mustExec(t, tx, `DELETE FROM mentorix.program_block_leaderboard_results WHERE client_user_id = $1`, f.x)
		if err := finish(t, tx, done); !errors.Is(err, leaderboard.ErrNotFound) {
			t.Errorf("HideResult = %v, want ErrNotFound", err)
		}
		if rows := f.hiddenRows(t, f.x, f.board); len(rows) != 0 {
			t.Errorf("rows = %+v", rows)
		}
	})

	t.Run("real deletions of the author while hiding", func(t *testing.T) {
		f := newHideField(t, pool, "lbhc-real")
		store := auth.NewStore(pool)
		for i, author := range []uuid.UUID{f.x, f.y, f.z} {
			result := f.resultID(t, author, f.board)
			var wg sync.WaitGroup
			var hideErr, deleteErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				hideErr = f.boards.HideResult(ctx, f.trainer, result, "r")
			}()
			go func() {
				defer wg.Done()
				_, deleteErr = store.DeleteClientAccount(ctx, author, "")
			}()
			wg.Wait()
			if deleteErr != nil || (hideErr != nil && !errors.Is(hideErr, leaderboard.ErrNotFound)) {
				t.Fatalf("round %d: hide %v, delete %v", i, hideErr, deleteErr)
			}
			if rows := f.hiddenRows(t, author, f.board); len(rows) != 0 {
				t.Errorf("rows = %+v", rows)
			}
		}
	})

	t.Run("the trainer's leaderboard is purged with their account during a hide", func(t *testing.T) {
		f := newHideField(t, pool, "lbhc-trainer")
		result := f.resultID(t, f.x, f.board)
		tx := holdTx(t, pool)
		mustExec(t, tx, lockUser, f.trainer)
		done := startWaiting(t, pool, func() error { return f.boards.HideResult(ctx, f.trainer, result, "r") })
		mustExec(t, tx, `DELETE FROM mentorix.program_block_leaderboards WHERE id = $1`, f.board)
		if err := finish(t, tx, done); !errors.Is(err, leaderboard.ErrNotFound) {
			t.Errorf("HideResult = %v, want ErrNotFound", err)
		}
	})

	t.Run("a hider's account does not stay blocked, and the hide stays", func(t *testing.T) {
		f := newHideField(t, pool, "lbhc-hider")
		f.hide(t, f.resultID(t, f.x, f.board), "r")
		store := auth.NewStore(pool)
		hider := newClientWithIdentity(t, store, auth.ProviderGoogle, "g-lbhc-hider", "")
		execSQL(t, pool, "hider", `UPDATE mentorix.program_block_leaderboard_hidden_clients
			SET hidden_by = $1 WHERE client_user_id = $2`, hider, f.x)
		if _, err := store.DeleteClientAccount(ctx, hider, ""); err != nil {
			t.Fatalf("DeleteClientAccount: %v", err)
		}
		if rows := f.hiddenRows(t, f.x, f.board); len(rows) != 1 || rows[0].hiddenBy != nil {
			t.Errorf("rows = %+v", rows)
		}
	})
}

func TestLeaderboardHide_routes(t *testing.T) {
	pool := NewPool(t)
	f := newHideField(t, pool, "lbh-http")
	result := f.resultID(t, f.x, f.board)

	e := echo.New()
	e.HTTPErrorHandler = httpx.ErrorHandler
	leaderboard.NewHandlers(f.boards, pool, arenaSecret).Mount(e)
	call := func(user uuid.UUID, action, body string) *httptest.ResponseRecorder {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
			Issuer: auth.Issuer, Subject: user.String(), ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		}).SignedString([]byte(arenaSecret))
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		req := httptest.NewRequest(http.MethodPost, "/trainer/leaderboard-results/"+result.String()+"/"+action,
			strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		req.Header.Set(echo.HeaderAuthorization, "Bearer "+token)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}
	// The fixture athletes hold the trainer role too, so this one is made apart.
	client := newClientWithIdentity(t, auth.NewStore(pool), auth.ProviderGoogle, "g-lbh-http", "")
	for _, tc := range []struct {
		name, action, body string
		user               uuid.UUID
		status             int
	}{
		{"not a trainer", "hide", `{"reason":"r"}`, client, 403},
		{"not a trainer", "unhide", "", client, 403},
		{"no reason", "hide", `{}`, f.trainer, 400},
		{"too large", "hide", `{"reason":"` + strings.Repeat("a", 20<<10) + `"}`, f.trainer, 413},
		{"hide", "hide", `{"reason":"r"}`, f.trainer, 204},
		{"unhide", "unhide", "", f.trainer, 204},
	} {
		if rec := call(tc.user, tc.action, tc.body); rec.Code != tc.status {
			t.Errorf("%s %s = %d, want %d: %s", tc.name, tc.action, rec.Code, tc.status, rec.Body)
		}
	}
}
