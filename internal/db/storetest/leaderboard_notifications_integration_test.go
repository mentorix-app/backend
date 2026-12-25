//go:build integration

package storetest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/leaderboard"
)

// recipients returns who the rows are for, sorted.
func recipients(rows []outboxRow) []uuid.UUID {
	out := []uuid.UUID{}
	for _, r := range rows {
		out = append(out, r.userID)
	}
	return sortedIDs(out...)
}

func sortedIDs(ids ...uuid.UUID) []uuid.UUID {
	out := append([]uuid.UUID{}, ids...)
	slices.SortFunc(out, func(x, y uuid.UUID) int { return strings.Compare(x.String(), y.String()) })
	return out
}

// whileDeleting runs op while another transaction holds the user row the way an account
// deletion does. op must finish without waiting for it.
func whileDeleting(t *testing.T, pool *pgxpool.Pool, victim uuid.UUID, op func() error) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	mustExec(t, tx, `SELECT 1 FROM mentorix.users WHERE id = $1 FOR UPDATE`, victim)

	done := make(chan error, 1)
	go func() { done <- op() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("while another account is being deleted: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("waited for another athlete's account")
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("rollback: %v", err)
		}
		<-done
	}
}

func TestLeaderboardNotifications_new(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()

	t.Run("every participant, in five minutes, once", func(t *testing.T) {
		a := newArena(t, pool, "lbn-new", 1)
		x, y := a.athlete(t, "x"), a.athlete(t, "y")
		gone := a.athlete(t, "gone")
		execSQL(t, pool, "block", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, gone)
		block := a.blocks(t)[0]
		start := time.Now()
		board := a.board(t, block.ID, leaderboard.ScoreTypeReps)

		rows := a.boardEvents(t, "leaderboard_new", board)
		if got := recipients(rows); !slices.Equal(got, sortedIDs(x, y)) {
			t.Fatalf("recipients = %v, want %v and %v", got, x, y)
		}
		for _, r := range rows {
			if wait := r.nextAttemptAt.Sub(start); wait < 4*time.Minute || wait > 6*time.Minute {
				t.Errorf("due in %v, want 5 minutes", wait)
			}
			if len(r.payload) != 1 || r.status != "pending" {
				t.Errorf("row = %+v", r)
			}
		}

		total := func() int {
			return countRows(t, pool, `SELECT count(*) FROM mentorix.notification_outbox WHERE event_type = 'leaderboard_new'`)
		}
		before := total()
		a.mustSet(t, block.ID, "Renamed", leaderboard.ScoreTypeReps)
		a.disable(t, block.ID)
		a.mustSet(t, block.ID, "Back", leaderboard.ScoreTypeReps)
		if _, err := a.svc.CopyDayBlock(ctx, a.trainer, a.programID, a.weekID, block.ID, a.dayID); err != nil {
			t.Fatalf("copy: %v", err)
		}
		if _, err := a.svc.DuplicateBlockExercise(ctx, a.trainer, a.programID, a.weekID, block.ID, block.Exercises[0].ID); err != nil {
			t.Fatalf("duplicate: %v", err)
		}
		if after := total(); after != before {
			t.Errorf("rename, switch-on, copy and duplicate added %d messages", after-before)
		}
	})

	t.Run("switching on does not wait for an account being deleted", func(t *testing.T) {
		a := newArena(t, pool, "lbn-new-lock", 1)
		x, victim := a.athlete(t, "x"), a.athlete(t, "victim")
		block := a.blocks(t)[0].ID
		whileDeleting(t, pool, victim, func() error {
			_, err := a.set(block, "A", leaderboard.ScoreTypeReps)
			return err
		})
		board := boardBlock(t, a.detail(t), block).Leaderboard.LeaderboardID
		if got := recipients(a.boardEvents(t, "leaderboard_new", board)); !slices.Equal(got, []uuid.UUID{x}) {
			t.Errorf("recipients = %v, want only %v", got, x)
		}
	})
}

func TestLeaderboardNotifications_overtaken(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()

	field := func(t *testing.T, prefix string, names ...string) (a arena, board uuid.UUID, ids []uuid.UUID) {
		t.Helper()
		a = newArena(t, pool, prefix, 1)
		for _, n := range names {
			ids = append(ids, a.athlete(t, n))
		}
		return a, a.board(t, a.blocks(t)[0].ID, leaderboard.ScoreTypeReps), ids
	}
	overtakenRows := func(t *testing.T, a arena, board uuid.UUID) []outboxRow {
		t.Helper()
		return a.boardEvents(t, "leaderboard_overtaken", board)
	}
	age := func(t *testing.T, user uuid.UUID, by string) {
		t.Helper()
		execSQL(t, pool, "age", `UPDATE mentorix.notification_outbox SET created_at = created_at - $2::text::interval
			WHERE user_id = $1 AND event_type = 'leaderboard_overtaken'`, user, by)
	}
	forget := func(t *testing.T) {
		t.Helper()
		execSQL(t, pool, "forget", `DELETE FROM mentorix.notification_outbox WHERE event_type = 'leaderboard_overtaken'`)
	}

	// only returns the one row of the athlete.
	only := func(t *testing.T, a arena, board, user uuid.UUID) outboxRow {
		t.Helper()
		var out []outboxRow
		for _, r := range overtakenRows(t, a, board) {
			if r.userID == user {
				out = append(out, r)
			}
		}
		if len(out) != 1 {
			t.Fatalf("rows = %+v, want one", out)
		}
		return out[0]
	}

	t.Run("those whose place got worse, former equals included", func(t *testing.T) {
		a, board, id := field(t, "lbo-who", "top", "equal", "writer", "below", "none")
		top, equal, writer, below := id[0], id[1], id[2], id[3]
		a.mustPut(t, top, board, reps(50))
		a.mustPut(t, equal, board, reps(20))
		a.mustPut(t, writer, board, reps(20))
		a.mustPut(t, below, board, reps(10))
		// A first result takes the places of those below it.
		if got := recipients(overtakenRows(t, a, board)); len(got) != 0 {
			t.Fatalf("after the entries: %v", got)
		}

		got := a.mustPut(t, writer, board, reps(30))
		if got.PreviousRank == nil || *got.PreviousRank != 2 || got.MyResult.Rank == nil || *got.MyResult.Rank != 2 {
			t.Errorf("answer = %v then %d", got.PreviousRank, got.MyResult.Rank)
		}
		rows := overtakenRows(t, a, board)
		if got := recipients(rows); !slices.Equal(got, []uuid.UUID{equal}) {
			t.Fatalf("recipients = %v, want the former equal %v", got, equal)
		}
		if r := rows[0]; r.payload["by_user_id"] != writer.String() || r.dedupeKey != nil ||
			r.nextAttemptAt.After(time.Now().Add(time.Minute)) {
			t.Errorf("row = %+v", r)
		}
		forget(t)

		a.mustPut(t, writer, board, reps(30)) // identical
		a.mustPut(t, writer, board, reps(5))  // worse
		a.mustPut(t, below, board, reps(20))  // equal to somebody: that one does not move
		if got := recipients(overtakenRows(t, a, board)); len(got) != 0 {
			t.Errorf("recipients = %v, want none: nobody was passed", got)
		}
	})

	t.Run("a first result tells everyone it passed", func(t *testing.T) {
		a, board, id := field(t, "lbo-first", "x", "y", "late")
		a.mustPut(t, id[0], board, reps(10))
		a.mustPut(t, id[1], board, reps(20))
		forget(t)
		a.mustPut(t, id[2], board, reps(30))
		if got := recipients(overtakenRows(t, a, board)); !slices.Equal(got, sortedIDs(id[0], id[1])) {
			t.Errorf("recipients = %v", got)
		}
	})

	t.Run("once a day for an athlete and a leaderboard", func(t *testing.T) {
		a, board, id := field(t, "lbo-day", "victim", "w")
		victim, w := id[0], id[1]
		a.mustPut(t, victim, board, reps(10))
		a.mustPut(t, w, board, reps(20))
		again := func() int {
			t.Helper()
			a.mustPut(t, w, board, reps(1))
			a.mustPut(t, w, board, reps(30))
			return len(overtakenRows(t, a, board))
		}
		if n := again(); n != 1 {
			t.Fatalf("second time within the day: %d rows", n)
		}
		age(t, victim, "23 hours 59 minutes")
		if n := again(); n != 1 {
			t.Fatalf("just inside the day: %d rows", n)
		}
		for _, status := range []string{"sent", "failed"} {
			execSQL(t, pool, "status", `UPDATE mentorix.notification_outbox SET status = $2 WHERE user_id = $1`, victim, status)
			if n := again(); n != 1 {
				t.Fatalf("after a %s row: %d rows", status, n)
			}
		}
		age(t, victim, "1 minute") // a day and a little
		if n := again(); n != 2 {
			t.Fatalf("a day later: %d rows", n)
		}

		// Another leaderboard has its own day.
		d, err := a.svc.CopyDayBlock(ctx, a.trainer, a.programID, a.weekID, a.blocks(t)[0].ID, a.dayID)
		if err != nil {
			t.Fatalf("copy: %v", err)
		}
		other := d.Weeks[0].Days[0].Blocks[1].Leaderboard.LeaderboardID
		a.publishUpdate(t)
		for _, c := range []uuid.UUID{victim, w} {
			execSQL(t, pool, "latest version", `UPDATE mentorix.program_assignments SET program_version_id =
				(SELECT id FROM mentorix.program_versions WHERE program_id = $2 ORDER BY version_number DESC LIMIT 1)
				WHERE client_user_id = $1`, c, a.programID)
		}
		a.mustPut(t, victim, other, reps(10))
		a.mustPut(t, w, other, reps(20))
		if n := len(overtakenRows(t, a, other)); n != 1 {
			t.Errorf("other leaderboard: %d rows", n)
		}
	})

	t.Run("a waiting row counts however old it is", func(t *testing.T) {
		a, board, id := field(t, "lbo-old-pending", "victim", "w")
		victim, w := id[0], id[1]
		a.mustPut(t, victim, board, reps(10))
		a.mustPut(t, w, board, reps(20))
		age(t, victim, "25 hours")
		before := only(t, a, board, victim)
		a.mustPut(t, w, board, reps(1))
		a.mustPut(t, w, board, reps(30))
		if r := only(t, a, board, victim); r.id != before.id || r.status != "pending" {
			t.Errorf("row = %+v, was %+v", r, before)
		}
	})

	t.Run("the day of a sent row counts from when it was sent", func(t *testing.T) {
		a, board, id := field(t, "lbo-sent-late", "victim", "w")
		victim, w := id[0], id[1]
		a.mustPut(t, victim, board, reps(10))
		a.mustPut(t, w, board, reps(20))
		age(t, victim, "25 hours")
		sent := func(ago string) int {
			t.Helper()
			execSQL(t, pool, "sent", `UPDATE mentorix.notification_outbox SET status = 'sent',
				sent_at = now() - $2::text::interval WHERE user_id = $1`, victim, ago)
			a.mustPut(t, w, board, reps(1))
			a.mustPut(t, w, board, reps(30))
			return len(overtakenRows(t, a, board))
		}
		if n := sent("23 hours 59 minutes"); n != 1 {
			t.Fatalf("within the day of the send: %d rows", n)
		}
		if n := sent("24 hours 1 minute"); n != 2 {
			t.Fatalf("a day after the send: %d rows", n)
		}
	})

	// A link merge moves the waiting rows next to the skipped ones of the surviving account.
	t.Run("a waiting row comes before a newer skipped one", func(t *testing.T) {
		a, board, id := field(t, "lbo-two", "victim", "w")
		victim, w := id[0], id[1]
		a.mustPut(t, victim, board, reps(10))
		a.mustPut(t, w, board, reps(20))
		age(t, victim, "25 hours")
		execSQL(t, pool, "skipped", `INSERT INTO mentorix.notification_outbox (user_id, event_type, payload, status)
			SELECT user_id, event_type, payload, 'skipped' FROM mentorix.notification_outbox
			WHERE user_id = $1 AND event_type = 'leaderboard_overtaken'`, victim)
		a.mustPut(t, w, board, reps(1))
		a.mustPut(t, w, board, reps(30))
		var statuses []string
		for _, r := range overtakenRows(t, a, board) {
			statuses = append(statuses, r.status)
		}
		slices.Sort(statuses)
		if !slices.Equal(statuses, []string{"pending", "skipped"}) {
			t.Errorf("statuses = %v, want one waiting message", statuses)
		}
	})

	t.Run("a result deleted and entered again", func(t *testing.T) {
		a, board, id := field(t, "lbo-reenter", "victim", "w")
		victim, w := id[0], id[1]
		a.mustPut(t, victim, board, reps(10))
		for range 3 {
			a.mustPut(t, w, board, reps(20))
			only(t, a, board, victim)
			if err := a.boards.DeleteResult(ctx, w, board); err != nil {
				t.Fatalf("delete: %v", err)
			}
			execSQL(t, pool, "skipped", `UPDATE mentorix.notification_outbox SET status = 'skipped',
				attempts = 2, last_error = 'other athlete gone' WHERE user_id = $1`, victim)
		}
		age(t, victim, "3 hours")
		a.mustPut(t, w, board, reps(20))
		r := only(t, a, board, victim)
		if r.status != "pending" || r.attempts != 0 || r.lastError != "" ||
			r.nextAttemptAt.After(time.Now().Add(time.Minute)) || time.Since(r.createdAt) > time.Hour {
			t.Errorf("revived row = %+v", r)
		}
	})

	t.Run("a waiting row takes the newer event and keeps its turn", func(t *testing.T) {
		a, board, id := field(t, "lbo-waiting", "victim", "p", "q")
		victim, p, q := id[0], id[1], id[2]
		a.mustPut(t, victim, board, reps(10))
		a.mustPut(t, p, board, reps(20))
		// Claimed by a worker, or waiting out a Telegram pause.
		execSQL(t, pool, "claimed", `UPDATE mentorix.notification_outbox SET attempts = 2,
			next_attempt_at = now() + interval '40 seconds', last_error = 'telegram 429' WHERE user_id = $1`, victim)
		before := only(t, a, board, victim)
		a.mustPut(t, q, board, reps(30))
		r := only(t, a, board, victim)
		if r.id != before.id || r.payload["by_user_id"] != q.String() {
			t.Errorf("row = %+v, want the event of %v", r, q)
		}
		if r.status != "pending" || r.attempts != 2 || !r.nextAttemptAt.Equal(before.nextAttemptAt) {
			t.Errorf("row = %+v, was %+v", r, before)
		}
	})

	t.Run("a skipped row of a locked account is left alone", func(t *testing.T) {
		a, board, id := field(t, "lbo-skiplock", "victim", "w")
		victim, w := id[0], id[1]
		a.mustPut(t, victim, board, reps(10))
		a.mustPut(t, w, board, reps(20))
		execSQL(t, pool, "skipped", `UPDATE mentorix.notification_outbox SET status = 'skipped' WHERE user_id = $1`, victim)
		a.mustPut(t, w, board, reps(1))
		version := a.version(t, w)
		whileDeleting(t, pool, victim, func() error {
			_, err := a.put(w, board, version, reps(30))
			return err
		})
		if r := only(t, a, board, victim); r.status != "skipped" {
			t.Errorf("row = %+v", r)
		}
	})

	t.Run("capped results", func(t *testing.T) {
		a := newArena(t, pool, "lbo-capped", 1)
		x, y := a.athlete(t, "x"), a.athlete(t, "y")
		execSQL(t, pool, "cap", `UPDATE mentorix.program_version_week_day_blocks SET time_cap_sec = 600
			WHERE block_key = $1`, a.blocks(t)[0].BlockKey)
		board := a.board(t, a.blocks(t)[0].ID, leaderboard.ScoreTypeTime)
		capped := func(n int) leaderboard.Score { return leaderboard.Score{IsCapped: true, Reps: &n} }
		sec := 590
		a.mustPut(t, x, board, capped(100))
		a.mustPut(t, y, board, capped(90))
		if n := len(overtakenRows(t, a, board)); n != 0 {
			t.Fatalf("fewer capped reps: %d rows", n)
		}
		a.mustPut(t, y, board, leaderboard.Score{TimeSec: &sec})
		if got := recipients(overtakenRows(t, a, board)); !slices.Equal(got, []uuid.UUID{x}) {
			t.Errorf("a finish passes a cap: %v", got)
		}
	})

	t.Run("a result write does not wait for an account being deleted", func(t *testing.T) {
		a, board, id := field(t, "lbo-lock", "victim", "other", "w")
		victim, other, w := id[0], id[1], id[2]
		a.mustPut(t, victim, board, reps(10))
		a.mustPut(t, other, board, reps(11))
		forget(t)
		version := a.version(t, w)
		whileDeleting(t, pool, victim, func() error {
			_, err := a.put(w, board, version, reps(20))
			return err
		})
		if got := recipients(overtakenRows(t, a, board)); !slices.Equal(got, []uuid.UUID{other}) {
			t.Errorf("recipients = %v, want only %v", got, other)
		}
	})

	t.Run("two writes at once", func(t *testing.T) {
		a, board, id := field(t, "lbo-race", "victim", "p", "q")
		victim := id[0]
		a.mustPut(t, victim, board, reps(5))
		versions := []uuid.UUID{a.version(t, id[1]), a.version(t, id[2])}
		errs := make(chan error, 2)
		for i, w := range id[1:] {
			go func() {
				_, err := a.put(w, board, versions[i], reps(10+i))
				errs <- err
			}()
		}
		for range 2 {
			if err := <-errs; err != nil {
				t.Errorf("put: %v", err)
			}
		}
		n := 0
		for _, r := range overtakenRows(t, a, board) {
			if r.userID == victim {
				n++
			}
		}
		if n != 1 {
			t.Errorf("rows for the athlete passed twice = %d, want 1", n)
		}
	})
}

func TestLeaderboardNotifications_aRefusedRowTakesTheLeaderboardWithIt(t *testing.T) {
	f := newArena(t, NewPool(t), "lbn-new-atomic", 1)
	x := f.athlete(t, "x")
	refuseNotificationsFor(t, f.pool, x)
	if _, err := f.set(f.blocks(t)[0].ID, "A", leaderboard.ScoreTypeReps); err == nil {
		t.Fatal("switched on without its messages")
	}
	if n := f.boardCount(t); n != 0 {
		t.Errorf("leaderboards = %d", n)
	}
}

func TestLeaderboardNotifications_aRefusedRowTakesTheResultWithIt(t *testing.T) {
	f := newArena(t, NewPool(t), "lbo-atomic", 1)
	x, w := f.athlete(t, "x"), f.athlete(t, "w")
	board := f.board(t, f.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
	f.mustPut(t, x, board, reps(10))
	refuseNotificationsFor(t, f.pool, x)
	if _, err := f.put(w, board, f.version(t, w), reps(20)); err == nil || errors.Is(err, leaderboard.ErrNotFound) {
		t.Fatalf("put = %v, want the insert to fail it", err)
	}
	if view := f.get(t, x, board); view.SubmittedCount != 1 {
		t.Errorf("results = %d, want 1", view.SubmittedCount)
	}
}
