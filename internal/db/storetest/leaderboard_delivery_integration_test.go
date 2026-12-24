//go:build integration

package storetest

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/notification"
)

// makeDue moves the waiting fire messages to now: their end, and the fires before it.
func (a arena) makeDue(t *testing.T) {
	t.Helper()
	execSQL(t, a.pool, "age the fires", `UPDATE mentorix.program_block_leaderboard_result_reactions
		SET created_at = created_at - interval '10 minutes'`)
	execSQL(t, a.pool, "end now", `UPDATE mentorix.notification_outbox
		SET next_attempt_at = now(), payload = jsonb_set(payload, '{until}', to_jsonb(now() - interval '1 minute'))
		WHERE event_type = 'leaderboard_reactions' AND status = 'pending'`)
}

func TestLeaderboardDelivery(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()

	// field is a leaderboard with athletes who have Telegram, and a queue without the
	// messages about the new leaderboard.
	type field struct {
		arena
		board uuid.UUID
		ids   []uuid.UUID
		chats []int64
	}
	next := int64(770000)
	newField := func(t *testing.T, prefix string, names ...string) field {
		t.Helper()
		f := field{arena: newArena(t, pool, prefix, 1)}
		for _, name := range names {
			id := f.athlete(t, name)
			next++
			addIdentity(t, pool, id, auth.ProviderTelegram, strconv.FormatInt(next, 10))
			f.ids, f.chats = append(f.ids, id), append(f.chats, next)
		}
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		f.board = f.arena.board(t, f.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
		return f
	}
	drain := func(t *testing.T) []telegramMessage {
		t.Helper()
		w, sender, _ := newWorkerUnderTest(pool)
		drainOutbox(t, w)
		return sender.messages
	}
	to := func(messages []telegramMessage, chat int64) []string {
		var out []string
		for _, m := range messages {
			if m.chatID == chat {
				out = append(out, m.text)
			}
		}
		return out
	}

	t.Run("a new leaderboard, once it is due", func(t *testing.T) {
		f := newField(t, "lbd-new", "x", "blocked")
		if got := drain(t); len(got) != 0 {
			t.Fatalf("sent before its time: %+v", got)
		}
		execSQL(t, pool, "block", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, f.ids[1])
		execSQL(t, pool, "due", `UPDATE mentorix.notification_outbox SET next_attempt_at = now()`)
		got := drain(t)
		if len(got) != 1 || !slices.Equal(to(got, f.chats[0]), []string{"🏆 Новый комплекс: Board"}) {
			t.Errorf("messages = %+v", got)
		}
		for _, r := range f.boardEvents(t, "leaderboard_new", f.board) {
			if r.userID == f.ids[1] && (r.status != "skipped" || r.lastError != "not taking part") {
				t.Errorf("blocked athlete: %+v", r)
			}
		}
	})

	t.Run("a delayed row does not expire early", func(t *testing.T) {
		f := newField(t, "lbd-ttl", "x")
		execSQL(t, pool, "over", `INSERT INTO mentorix.notification_outbox (user_id, event_type, payload)
			SELECT user_id, 'leaderboard_overtaken', payload FROM mentorix.notification_outbox`)
		// Written 48 and a half hours ago: the delayed row has not been due for 48 yet.
		execSQL(t, pool, "age", `UPDATE mentorix.notification_outbox
			SET created_at = now() - interval '48 hours 30 minutes', next_attempt_at = now()`)
		if got := drain(t); len(got) != 1 {
			t.Errorf("messages = %+v", got)
		}
		rows := f.boardEvents(t, "leaderboard_overtaken", f.board)
		if len(rows) != 1 || rows[0].lastError != "expired" {
			t.Errorf("rows = %+v", rows)
		}
	})

	t.Run("overtaken, with the place of today", func(t *testing.T) {
		f := newField(t, "lbd-over", "top", "victim", "Дмитрий")
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		f.mustPut(t, f.ids[0], f.board, reps(50))
		f.mustPut(t, f.ids[1], f.board, reps(10))
		f.mustPut(t, f.ids[2], f.board, reps(20))
		got := drain(t)
		if want := []string{"Дмитрий теперь выше тебя в Board. Твоё место: 3"}; !slices.Equal(to(got, f.chats[1]), want) {
			t.Errorf("messages = %+v", got)
		}
	})

	t.Run("equal again is not below", func(t *testing.T) {
		f := newField(t, "lbd-equal", "victim", "w")
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		f.mustPut(t, f.ids[0], f.board, reps(10))
		f.mustPut(t, f.ids[1], f.board, reps(20))
		f.mustPut(t, f.ids[0], f.board, reps(20))
		drain(t)
		rows := f.boardEvents(t, "leaderboard_overtaken", f.board)
		if len(rows) != 1 || rows[0].status != "skipped" || rows[0].lastError != "not overtaken" {
			t.Errorf("rows = %+v", rows)
		}
	})

	t.Run("fires of the window, without the accounts that are gone", func(t *testing.T) {
		f := newField(t, "lbd-fire", "owner", "Анна", "Борис", "Вера", "gone", "Глеб")
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		for i, id := range f.ids {
			f.mustPut(t, id, f.board, reps(100-i))
		}
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		result := f.resultID(t, f.ids[0], f.board)
		for _, id := range f.ids[1:5] {
			f.fire(t, id, result)
		}
		if _, err := auth.NewStore(pool).DeleteClientAccount(ctx, f.ids[4], ""); err != nil {
			t.Fatalf("delete account: %v", err)
		}
		// A former participant still counts.
		execSQL(t, pool, "block", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, f.ids[3])

		// Claimed by a worker whose clock is ahead: the database has not reached the end.
		w, sender, clock := newWorkerUnderTest(pool)
		clock.now = clock.now.Add(10 * time.Minute)
		drainOutbox(t, w)
		rows := f.boardEvents(t, "leaderboard_reactions", f.board)
		if len(sender.messages) != 0 || len(rows) != 1 || rows[0].status != "pending" || rows[0].attempts != 0 {
			t.Fatalf("before the end: %+v, rows %+v", sender.messages, rows)
		}
		f.makeDue(t)
		got := drain(t)
		if want := []string{"🔥 Твой результат в Board оценили: Анна и ещё 2"}; !slices.Equal(to(got, f.chats[0]), want) {
			t.Errorf("messages = %+v", got)
		}

		// The next message starts where this one ended: an old fire is not told again.
		execSQL(t, pool, "a new window", `UPDATE mentorix.program_block_leaderboard_results
			SET reactions_notify_at = now() - interval '2 hours' WHERE id = $1`, result)
		f.fire(t, f.ids[5], result)
		execSQL(t, pool, "since", `UPDATE mentorix.notification_outbox
			SET next_attempt_at = now(), payload = jsonb_set(jsonb_set(payload,
				'{since}', to_jsonb(now() - interval '1 minute')), '{until}', to_jsonb(now()))
			WHERE status = 'pending'`)
		got = drain(t)
		if want := []string{"🔥 Твой результат в Board оценили: Глеб"}; !slices.Equal(to(got, f.chats[0]), want) {
			t.Errorf("second message = %+v", got)
		}
	})

	t.Run("a removed fire is neither counted nor named", func(t *testing.T) {
		f := newField(t, "lbd-removed", "owner", "Анна", "Борис")
		for i, id := range f.ids {
			f.mustPut(t, id, f.board, reps(100-i))
		}
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		result := f.resultID(t, f.ids[0], f.board)
		f.fire(t, f.ids[1], result)
		f.fire(t, f.ids[2], result)
		// Due, not sent yet.
		f.makeDue(t)
		execSQL(t, pool, "due", `UPDATE mentorix.program_block_leaderboard_results
			SET reactions_notify_at = now() - interval '1 minute' WHERE id = $1`, result)
		f.unfire(t, f.ids[1], result)
		got := drain(t)
		if want := []string{"🔥 Твой результат в Board оценили: Борис"}; !slices.Equal(to(got, f.chats[0]), want) {
			t.Errorf("messages = %+v", got)
		}
	})

	t.Run("an athlete who left is counted, not named", func(t *testing.T) {
		for _, tc := range []struct {
			prefix string
			left   []int
			want   string
		}{
			{"lbd-left-first", []int{1}, "Борис и ещё 1"},
			{"lbd-left-all", []int{1, 2}, "Атлет и ещё 1"},
		} {
			f := newField(t, tc.prefix, "owner", "Анна", "Борис")
			for i, id := range f.ids {
				f.mustPut(t, id, f.board, reps(100-i))
			}
			execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
			result := f.resultID(t, f.ids[0], f.board)
			f.fire(t, f.ids[1], result)
			f.fire(t, f.ids[2], result)
			for _, i := range tc.left {
				execSQL(t, pool, "block", `UPDATE mentorix.trainer_clients SET status = 'blocked' WHERE client_user_id = $1`, f.ids[i])
			}
			f.makeDue(t)
			got := drain(t)
			if want := []string{"🔥 Твой результат в Board оценили: " + tc.want}; !slices.Equal(to(got, f.chats[0]), want) {
				t.Errorf("%s: messages = %+v", tc.prefix, got)
			}
		}
	})

	// The worker must not count while a fire is being written.
	t.Run("a fire not committed yet is waited for and counted", func(t *testing.T) {
		f := newField(t, "lbd-uncommitted", "owner", "Анна", "Борис")
		for i, id := range f.ids {
			f.mustPut(t, id, f.board, reps(100-i))
		}
		execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
		result := f.resultID(t, f.ids[0], f.board)
		f.fire(t, f.ids[1], result)
		f.makeDue(t)
		w, sender, _ := newWorkerUnderTest(pool)
		err := afterBlocked(t, pool, func(tx pgx.Tx) {
			mustExec(t, tx, `SELECT 1 FROM mentorix.program_block_leaderboard_results WHERE id = $1 FOR NO KEY UPDATE`, result)
			// Dated inside the window of the waiting message, as a fire written just before its end.
			mustExec(t, tx, `INSERT INTO mentorix.program_block_leaderboard_result_reactions
				(program_block_leaderboard_result_id, user_id, created_at) VALUES ($1, $2, now() - interval '2 minutes')`,
				result, f.ids[2])
		}, func() error {
			_, err := w.RunOnce(ctx)
			return err
		})
		if err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		if want := []string{"🔥 Твой результат в Board оценили: Анна и ещё 1"}; !slices.Equal(to(sender.messages, f.chats[0]), want) {
			t.Errorf("messages = %+v", sender.messages)
		}
	})

	// A newer event can replace the payload of a claimed row; what was decided about the
	// old one must not end it.
	t.Run("a row replaced while it is checked is not skipped", func(t *testing.T) {
		f := newField(t, "lbd-replaced", "victim", "Анна", "Борис")
		victim, first, second := f.ids[0], f.ids[1], f.ids[2]
		f.mustPut(t, victim, f.board, reps(10))
		f.mustPut(t, first, f.board, reps(20))
		f.mustPut(t, second, f.board, reps(5))
		if err := f.boards.DeleteResult(ctx, first, f.board); err != nil {
			t.Fatalf("delete: %v", err)
		}
		f.mustPut(t, second, f.board, reps(30))
		execSQL(t, pool, "one row by the first", `DELETE FROM mentorix.notification_outbox
			WHERE event_type <> 'leaderboard_overtaken' OR ctid <> (SELECT min(ctid) FROM mentorix.notification_outbox
				WHERE event_type = 'leaderboard_overtaken' AND user_id = $1)`, victim)
		execSQL(t, pool, "old payload", `UPDATE mentorix.notification_outbox
			SET payload = jsonb_set(payload, '{by_user_id}', to_jsonb($1::text))`, first.String())

		// The worker stops at the read of the chat, after the claim has read the payload.
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		mustExec(t, tx, `LOCK TABLE mentorix.auth_identities IN ACCESS EXCLUSIVE MODE`)
		w, sender, clock := newWorkerUnderTest(pool)
		done := make(chan error, 1)
		go func() {
			_, err := w.RunOnce(ctx)
			done <- err
		}()
		waitForLockWait(t, pool)
		execSQL(t, pool, "newer event", `UPDATE mentorix.notification_outbox
			SET payload = jsonb_set(payload, '{by_user_id}', to_jsonb($1::text))`, second.String())
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		if err := <-done; err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		rows := f.boardEvents(t, "leaderboard_overtaken", f.board)
		if len(rows) != 1 || rows[0].status != "pending" {
			t.Fatalf("rows = %+v, want the newer event kept", rows)
		}
		clock.now = clock.now.Add(2 * time.Minute) // the lease is over
		drainOutbox(t, w)
		if len(sender.messages) != 1 || !strings.HasPrefix(sender.messages[0].text, "Борис теперь выше тебя") {
			t.Errorf("messages = %+v", sender.messages)
		}
	})

	t.Run("a row replaced by the same athlete while it is checked is not skipped", func(t *testing.T) {
		f := newField(t, "lbd-again", "victim", "Анна")
		victim, rival := f.ids[0], f.ids[1]
		f.mustPut(t, victim, f.board, reps(10))
		f.mustPut(t, rival, f.board, reps(20))
		f.mustPut(t, rival, f.board, reps(5)) // the waiting row is out of date

		// The worker stops at the read of the chat, after the claim has read the payload.
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		mustExec(t, tx, `LOCK TABLE mentorix.auth_identities IN ACCESS EXCLUSIVE MODE`)
		w, sender, clock := newWorkerUnderTest(pool)
		done := make(chan error, 1)
		go func() {
			_, err := w.RunOnce(ctx)
			done <- err
		}()
		waitForLockWait(t, pool)
		// The event alone: the standings still say "not overtaken", as they did when the
		// worker read them before the rival passed again.
		if err := notification.EnqueueLeaderboardOvertaken(ctx, sqlc.New(pool), []uuid.UUID{victim},
			notification.LeaderboardOvertaken{LeaderboardID: f.board, ByUserID: rival}); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		if err := <-done; err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		rows := f.boardEvents(t, "leaderboard_overtaken", f.board)
		if len(rows) != 1 || rows[0].status != "pending" {
			t.Fatalf("rows = %+v, want the newer event kept", rows)
		}
		f.mustPut(t, rival, f.board, reps(30))
		clock.now = clock.now.Add(2 * time.Minute) // the lease is over
		drainOutbox(t, w)
		if got := to(sender.messages, f.chats[0]); len(got) != 1 || !strings.HasPrefix(got[0], "Анна теперь выше тебя") {
			t.Errorf("messages = %+v", sender.messages)
		}
	})

	t.Run("no fire left, or no result", func(t *testing.T) {
		for _, gone := range []string{"fire", "result", "board"} {
			f := newField(t, "lbd-left-"+gone, "owner", "w")
			f.mustPut(t, f.ids[0], f.board, reps(20))
			f.mustPut(t, f.ids[1], f.board, reps(10))
			execSQL(t, pool, "empty queue", `DELETE FROM mentorix.notification_outbox`)
			result := f.resultID(t, f.ids[0], f.board)
			f.fire(t, f.ids[1], result)
			reason := "no reactions"
			switch gone {
			case "fire":
				f.unfire(t, f.ids[1], result)
			case "result":
				if err := f.boards.DeleteResult(ctx, f.ids[0], f.board); err != nil {
					t.Fatalf("delete: %v", err)
				}
			case "board":
				f.disable(t, f.blocks(t)[0].ID)
				reason = "leaderboard off"
			}
			f.makeDue(t)
			if got := drain(t); len(got) != 0 {
				t.Errorf("%s: sent %+v", gone, got)
			}
			rows := f.boardEvents(t, "leaderboard_reactions", f.board)
			if len(rows) != 1 || rows[0].status != "skipped" || rows[0].lastError != reason {
				t.Errorf("%s: rows = %+v", gone, rows)
			}
		}
	})
}
