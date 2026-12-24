//go:build integration

package storetest

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/auth"
	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/leaderboard"
)

// boardEvents returns the outbox rows of one type for one leaderboard, oldest first.
func (a arena) boardEvents(t *testing.T, eventType string, board uuid.UUID) []outboxRow {
	t.Helper()
	var out []outboxRow
	for _, r := range outboxRows(t, a.pool) {
		if r.eventType == eventType && r.payload["leaderboard_id"] == board.String() {
			out = append(out, r)
		}
	}
	return out
}

func (a arena) resultID(t *testing.T, client, board uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := a.pool.QueryRow(context.Background(), `SELECT id FROM mentorix.program_block_leaderboard_results
		WHERE client_user_id = $1 AND program_block_leaderboard_id = $2`, client, board).Scan(&id); err != nil {
		t.Fatalf("result id: %v", err)
	}
	return id
}

func (a arena) fire(t *testing.T, client, result uuid.UUID) leaderboard.ReactionState {
	t.Helper()
	got, err := a.boards.PutReaction(context.Background(), client, result)
	if err != nil {
		t.Fatalf("PutReaction: %v", err)
	}
	return got
}

func (a arena) unfire(t *testing.T, client, result uuid.UUID) leaderboard.ReactionState {
	t.Helper()
	got, err := a.boards.DeleteReaction(context.Background(), client, result)
	if err != nil {
		t.Fatalf("DeleteReaction: %v", err)
	}
	return got
}

func TestLeaderboardReactions(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()

	// pair is a leaderboard with two athletes who have a result.
	pair := func(t *testing.T, prefix string) (a arena, board, x, y, resultOfY uuid.UUID) {
		t.Helper()
		a = newArena(t, pool, prefix, 1)
		x, y = a.athlete(t, "x"), a.athlete(t, "y")
		board = a.board(t, a.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
		a.mustPut(t, x, board, reps(10))
		a.mustPut(t, y, board, reps(20))
		return a, board, x, y, a.resultID(t, y, board)
	}
	both := func(t *testing.T, a arena, client, result uuid.UUID, want error) {
		t.Helper()
		if _, err := a.boards.PutReaction(ctx, client, result); !errors.Is(err, want) {
			t.Errorf("PutReaction = %v, want %v", err, want)
		}
		if _, err := a.boards.DeleteReaction(ctx, client, result); !errors.Is(err, want) {
			t.Errorf("DeleteReaction = %v, want %v", err, want)
		}
	}
	reactions := func(t *testing.T, result uuid.UUID) int {
		t.Helper()
		return countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboard_result_reactions
			WHERE program_block_leaderboard_result_id = $1`, result)
	}

	t.Run("both methods twice, and the counts of every read", func(t *testing.T) {
		a, board, x, y, resultOfY := pair(t, "lbx-counts")
		z := a.athlete(t, "z")
		a.mustPut(t, z, board, reps(5))

		for range 2 {
			if got := a.fire(t, x, resultOfY); got != (leaderboard.ReactionState{ReactionsCount: 1, ReactedByMe: true}) {
				t.Fatalf("put = %+v", got)
			}
		}
		if got := a.fire(t, z, resultOfY); got.ReactionsCount != 2 {
			t.Fatalf("second athlete = %+v", got)
		}
		for _, e := range a.get(t, x, board).Entries {
			want, mine := 0, false
			if e.UserID == y {
				want, mine = 2, true
			}
			if e.ReactionsCount != want || e.ReactedByMe != mine {
				t.Errorf("x sees %+v", e)
			}
		}
		for _, e := range a.get(t, y, board).Entries {
			if e.ReactedByMe {
				t.Errorf("y reacted to nothing: %+v", e)
			}
		}
		for client, want := range map[uuid.UUID]int{y: 2, x: 0} {
			list, err := a.boards.List(ctx, client, &a.programID)
			if err != nil || len(list.Items) != 1 || list.Items[0].MyReactionsCount != want {
				t.Errorf("list = %+v, %v, want my_reactions_count %d", list.Items, err, want)
			}
		}
		trainerCounts := func() map[uuid.UUID]int {
			t.Helper()
			got, err := a.boards.TrainerRanking(ctx, a.trainer, a.programID, board)
			if err != nil {
				t.Fatalf("TrainerRanking: %v", err)
			}
			out := map[uuid.UUID]int{}
			for _, e := range got.Entries {
				out[e.UserID] = e.ReactionsCount
			}
			return out
		}
		if got := trainerCounts(); got[y] != 2 || got[x] != 0 || len(got) != 3 {
			t.Errorf("trainer sees %v", got)
		}

		// y leaves: the trainer still sees the fires on the former participant's result.
		execSQL(t, pool, "block y", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, y)
		if got := trainerCounts(); got[y] != 2 {
			t.Errorf("former participant: %v", got)
		}
		execSQL(t, pool, "unblock y", `UPDATE mentorix.trainer_clients SET status = 'active' WHERE client_user_id = $1`, y)
		// A fire of an athlete who left stays in the count.
		execSQL(t, pool, "block z", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, z)
		if got := trainerCounts(); got[y] != 2 {
			t.Errorf("fire of a former participant: %v", got)
		}

		for range 2 {
			if got := a.unfire(t, x, resultOfY); got != (leaderboard.ReactionState{ReactionsCount: 1}) {
				t.Fatalf("delete = %+v", got)
			}
		}
	})

	t.Run("checks and their order", func(t *testing.T) {
		a, board, x, y, resultOfY := pair(t, "lbx-checks")
		lockedAthlete := a.athlete(t, "locked")
		stranger := newTrainer(t, pool, "lbx-checks-stranger@test.com", "")
		resultOfX := a.resultID(t, x, board)

		both(t, a, x, uuid.New(), leaderboard.ErrNotFound)
		both(t, a, stranger, resultOfY, leaderboard.ErrNotFound)
		both(t, a, lockedAthlete, resultOfY, leaderboard.ErrLocked)
		both(t, a, x, resultOfX, leaderboard.ErrOwnResult)

		block := a.blocks(t)[0]
		a.disable(t, block.ID)
		both(t, a, x, resultOfY, leaderboard.ErrNotFound)
		both(t, a, x, resultOfX, leaderboard.ErrNotFound)
		a.mustSet(t, block.ID, "Board", leaderboard.ScoreTypeReps)

		execSQL(t, pool, "block y", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, y)
		both(t, a, x, resultOfY, leaderboard.ErrNotFound) // the owner left
		both(t, a, y, resultOfX, leaderboard.ErrNotFound) // the caller left
		both(t, a, y, resultOfY, leaderboard.ErrNotFound) // not "own result" for somebody who left
		if n := reactions(t, resultOfY) + reactions(t, resultOfX); n != 0 {
			t.Errorf("reactions = %d, want none", n)
		}
	})

	t.Run("editing keeps the fires, deleting removes them", func(t *testing.T) {
		a, board, x, y, resultOfY := pair(t, "lbx-edit")
		a.fire(t, x, resultOfY)
		a.mustPut(t, y, board, reps(25))
		if reactions(t, resultOfY) != 1 {
			t.Fatal("an edit lost the fire")
		}
		if err := a.boards.DeleteResult(ctx, y, board); err != nil {
			t.Fatalf("DeleteResult: %v", err)
		}
		if reactions(t, resultOfY) != 0 {
			t.Fatal("the fire outlived its result")
		}
		a.mustPut(t, y, board, reps(25))
		if got := a.fire(t, x, a.resultID(t, y, board)); got.ReactionsCount != 1 {
			t.Errorf("entered again = %+v", got)
		}
	})

	t.Run("a fire goes with the account", func(t *testing.T) {
		a, _, x, _, resultOfY := pair(t, "lbx-account")
		a.fire(t, x, resultOfY)
		if _, err := auth.NewStore(pool).DeleteClientAccount(ctx, x, ""); err != nil {
			t.Fatalf("delete account: %v", err)
		}
		if n := reactions(t, resultOfY); n != 0 {
			t.Errorf("reactions = %d", n)
		}
	})

	t.Run("an account deleted while the fire waits", func(t *testing.T) {
		for _, who := range []string{"owner", "caller"} {
			a, _, x, y, resultOfY := pair(t, "lbx-gone-"+who)
			victim := y
			if who == "caller" {
				victim = x
			}
			err := afterBlocked(t, pool, func(tx pgx.Tx) {
				mustExec(t, tx, `SELECT 1 FROM mentorix.users WHERE id = $1 FOR UPDATE`, victim)
				mustExec(t, tx, `DELETE FROM mentorix.program_assignments WHERE client_user_id = $1`, victim)
				mustExec(t, tx, `DELETE FROM mentorix.users WHERE id = $1`, victim)
			}, func() error {
				_, err := a.boards.PutReaction(ctx, x, resultOfY)
				return err
			})
			if !errors.Is(err, leaderboard.ErrNotFound) {
				t.Errorf("%s gone: %v, want ErrNotFound", who, err)
			}
		}
	})

	t.Run("a result deleted while the fire waits", func(t *testing.T) {
		a, board, x, _, resultOfY := pair(t, "lbx-result-gone")
		for name, method := range map[string]func() error{
			"put": func() error { _, err := a.boards.PutReaction(ctx, x, resultOfY); return err },
		} {
			err := afterBlocked(t, pool, func(tx pgx.Tx) {
				mustExec(t, tx, `DELETE FROM mentorix.program_block_leaderboard_results WHERE id = $1`, resultOfY)
			}, method)
			if !errors.Is(err, leaderboard.ErrNotFound) {
				t.Errorf("%s: %v, want ErrNotFound", name, err)
			}
		}
		if n := len(a.boardEvents(t, "leaderboard_reactions", board)); n != 0 {
			t.Errorf("messages = %d", n)
		}
	})

}

// The reaction holds its locks at the outbox insert; a deletion that starts then waits for
// it instead of deadlocking.
func TestLeaderboardReactions_accountDeletionDuringAFire(t *testing.T) {
	ctx := context.Background()
	for _, who := range []string{"owner", "caller"} {
		t.Run(who, func(t *testing.T) {
			f := newArena(t, NewPool(t), "lbx-during", 1)
			x, y := f.athlete(t, "x"), f.athlete(t, "y")
			board := f.board(t, f.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
			f.mustPut(t, x, board, reps(10))
			f.mustPut(t, y, board, reps(20))
			resultOfY := f.resultID(t, y, board)
			victim := y
			if who == "caller" {
				victim = x
			}
			resume := pauseNotificationInserts(t, f.pool)
			fired := make(chan error, 1)
			go func() {
				_, err := f.boards.PutReaction(ctx, x, resultOfY)
				fired <- err
			}()
			waitForLockWaiters(t, f.pool, 1)
			deleted := make(chan error, 1)
			go func() {
				_, err := auth.NewStore(f.pool).DeleteClientAccount(ctx, victim, "")
				deleted <- err
			}()
			waitForLockWaiters(t, f.pool, 2)
			resume()
			if err := <-fired; err != nil {
				t.Errorf("fire: %v", err)
			}
			if err := <-deleted; err != nil {
				t.Errorf("deletion: %v", err)
			}
		})
	}
}

func TestLeaderboardReactions_messages(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()

	crowd := func(t *testing.T, prefix string, fans int) (a arena, board, owner, result uuid.UUID, others []uuid.UUID) {
		t.Helper()
		a = newArena(t, pool, prefix, 1)
		owner = a.athlete(t, "owner")
		for i := range fans {
			others = append(others, a.athlete(t, "fan"+string(rune('a'+i))))
		}
		board = a.board(t, a.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
		a.mustPut(t, owner, board, reps(100))
		for _, id := range others {
			a.mustPut(t, id, board, reps(1))
		}
		return a, board, owner, a.resultID(t, owner, board), others
	}
	stamp := func(t *testing.T, raw string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			t.Fatalf("time %q: %v", raw, err)
		}
		return v
	}
	// lastDue moves the time of the last message, as if that much time had passed.
	lastDue := func(t *testing.T, result uuid.UUID, ago time.Duration) time.Time {
		t.Helper()
		at := time.Now().Add(-ago).UTC().Truncate(time.Microsecond)
		execSQL(t, pool, "notify at", `UPDATE mentorix.program_block_leaderboard_results
			SET reactions_notify_at = $2 WHERE id = $1`, result, at)
		execSQL(t, pool, "earlier fires", `UPDATE mentorix.program_block_leaderboard_result_reactions
			SET created_at = $2::timestamptz - interval '1 minute' WHERE program_block_leaderboard_result_id = $1`, result, at)
		return at
	}
	// inWindow counts the fires that the message of a payload is about.
	inWindow := func(t *testing.T, row outboxRow) int {
		t.Helper()
		return countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboard_result_reactions
			WHERE program_block_leaderboard_result_id = $1 AND created_at >= $2 AND created_at < $3`,
			row.payload["result_id"], stamp(t, row.payload["since"]), stamp(t, row.payload["until"]))
	}

	t.Run("one message in five minutes, then at most one an hour", func(t *testing.T) {
		a, board, owner, result, fans := crowd(t, "lbm-hour", 4)
		start := time.Now()
		a.fire(t, fans[0], result)
		rows := a.boardEvents(t, "leaderboard_reactions", board)
		if len(rows) != 1 {
			t.Fatalf("messages = %+v", rows)
		}
		first := rows[0]
		if first.userID != owner || first.payload["result_id"] != result.String() {
			t.Errorf("row = %+v", first)
		}
		if wait := first.nextAttemptAt.Sub(start); wait < 4*time.Minute || wait > 6*time.Minute {
			t.Errorf("due in %v, want 5 minutes", wait)
		}
		if !stamp(t, first.payload["since"]).IsZero() || !stamp(t, first.payload["until"]).Equal(first.nextAttemptAt) {
			t.Errorf("window = %s to %s", first.payload["since"], first.payload["until"])
		}
		a.fire(t, fans[1], result)
		a.unfire(t, fans[1], result)
		a.fire(t, fans[1], result)
		a.fire(t, fans[0], result)
		if rows := a.boardEvents(t, "leaderboard_reactions", board); len(rows) != 1 {
			t.Fatalf("messages before the first was due = %d", len(rows))
		}
		if got := inWindow(t, first); got != 2 {
			t.Errorf("first message counts %d fires, want 2", got)
		}

		// The first message was due a minute ago: the next one waits for the hour.
		due := lastDue(t, result, time.Minute)
		a.unfire(t, fans[0], result)
		if rows := a.boardEvents(t, "leaderboard_reactions", board); len(rows) != 1 {
			t.Fatalf("taking a fire back wrote a message")
		}
		a.fire(t, fans[2], result)
		a.unfire(t, fans[2], result)
		a.fire(t, fans[2], result)
		rows = a.boardEvents(t, "leaderboard_reactions", board)
		if len(rows) != 2 {
			t.Fatalf("messages = %d, want 2", len(rows))
		}
		second := rows[1]
		if !stamp(t, second.payload["since"]).Equal(due) || !second.nextAttemptAt.Equal(due.Add(time.Hour)) {
			t.Errorf("second: since %s, due %v, last %v", second.payload["since"], second.nextAttemptAt, due)
		}
		if got := inWindow(t, second); got != 1 {
			t.Errorf("second message counts %d fires, want 1", got)
		}

		due = lastDue(t, result, 3*time.Hour)
		start = time.Now()
		a.fire(t, fans[3], result)
		rows = a.boardEvents(t, "leaderboard_reactions", board)
		if len(rows) != 3 {
			t.Fatalf("messages = %d, want 3", len(rows))
		}
		third := rows[2]
		if wait := third.nextAttemptAt.Sub(start); wait < 4*time.Minute || wait > 6*time.Minute ||
			!stamp(t, third.payload["since"]).Equal(due) {
			t.Errorf("third: since %s, due in %v", third.payload["since"], third.nextAttemptAt.Sub(start))
		}
	})

	t.Run("fires at once make one message", func(t *testing.T) {
		a, board, _, result, fans := crowd(t, "lbm-once", 6)
		errs := make(chan error, len(fans))
		for _, fan := range fans {
			go func() {
				_, err := a.boards.PutReaction(ctx, fan, result)
				errs <- err
			}()
		}
		for range fans {
			if err := <-errs; err != nil {
				t.Errorf("fire: %v", err)
			}
		}
		rows := a.boardEvents(t, "leaderboard_reactions", board)
		if len(rows) != 1 {
			t.Fatalf("messages = %d, want 1", len(rows))
		}
		if got := inWindow(t, rows[0]); got != len(fans) {
			t.Errorf("the message counts %d fires, want %d", got, len(fans))
		}
	})

	t.Run("a fire that waited counts from when it was written", func(t *testing.T) {
		a, _, _, result, fans := crowd(t, "lbm-waited", 1)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		mustExec(t, tx, `SELECT 1 FROM mentorix.program_block_leaderboard_results WHERE id = $1 FOR UPDATE`, result)
		done := make(chan error, 1)
		go func() {
			_, err := a.boards.PutReaction(ctx, fans[0], result)
			done <- err
		}()
		waitForLockWait(t, pool)
		// Both times are the database's: it does not share a clock with the host of the test.
		var released time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&released); err != nil {
			t.Fatalf("read clock: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		if err := <-done; err != nil {
			t.Fatalf("fire: %v", err)
		}
		var at time.Time
		if err := pool.QueryRow(ctx, `SELECT created_at FROM mentorix.program_block_leaderboard_result_reactions
			WHERE program_block_leaderboard_result_id = $1`, result).Scan(&at); err != nil || at.Before(released) {
			t.Errorf("created_at %v is before the lock was taken %v (%v)", at, released, err)
		}
	})

	t.Run("over HTTP", func(t *testing.T) {
		a, _, owner, result, fans := crowd(t, "lbm-http", 1)
		locked := a.athlete(t, "locked")
		const secret = "leaderboard-http-jwt-secret-min-32-ch"
		e := echo.New()
		e.HTTPErrorHandler = httpx.ErrorHandler
		leaderboard.NewHandlers(a.boards, pool, secret).Mount(e)
		env := mountedEnv{e: e}
		do := func(method string, who uuid.UUID, id string) (int, string, func(int, string)) {
			t.Helper()
			token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
				Issuer: auth.Issuer, Subject: who.String(), ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
			}).SignedString([]byte(secret))
			if err != nil {
				t.Fatal(err)
			}
			rec := env.do(method, "/client/leaderboard-results/"+id+"/reaction", token, "")
			return rec.Code, rec.Body.String(), func(status int, code string) {
				t.Helper()
				assertErrorBody(t, rec, status, code)
			}
		}
		if status, body, _ := do(http.MethodPut, fans[0], result.String()); status != 200 ||
			body != `{"reactions_count":1,"reacted_by_me":true}`+"\n" {
			t.Errorf("PUT = %d %s", status, body)
		}
		if status, body, _ := do(http.MethodDelete, fans[0], result.String()); status != 200 ||
			body != `{"reactions_count":0,"reacted_by_me":false}`+"\n" {
			t.Errorf("DELETE = %d %s", status, body)
		}
		_, _, expect := do(http.MethodPut, owner, result.String())
		expect(422, httpx.CodeCannotReactOwnResult)
		_, _, expect = do(http.MethodPut, locked, result.String())
		expect(403, httpx.CodeLeaderboardLocked)
		_, _, expect = do(http.MethodPut, fans[0], uuid.NewString())
		expect(404, httpx.CodeLeaderboardNotFound)
		if status, _, _ := do(http.MethodPut, fans[0], "x"); status != 400 {
			t.Errorf("bad id = %d", status)
		}
	})
}
