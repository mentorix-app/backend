//go:build integration

package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"mentorix-backend/internal/leaderboard"
)

// announce stands for the message about the fires so far having gone out: its time is
// past, the fires are older than it and the rows are sent.
func (a arena) announce(t *testing.T, result uuid.UUID) {
	t.Helper()
	execSQL(t, a.pool, "age the fires", `UPDATE mentorix.program_block_leaderboard_result_reactions
		SET created_at = created_at - interval '10 minutes' WHERE program_block_leaderboard_result_id = $1`, result)
	execSQL(t, a.pool, "due time past", `UPDATE mentorix.program_block_leaderboard_results
		SET reactions_notify_at = clock_timestamp() - interval '5 minutes' WHERE id = $1`, result)
	execSQL(t, a.pool, "sent", `UPDATE mentorix.notification_outbox SET status = 'sent'
		WHERE event_type = 'leaderboard_reactions' AND payload->>'result_id' = $1::text`, result.String())
}

func TestLeaderboardReactions_takenBackAndPutAgain(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()

	field := func(t *testing.T, prefix string) (a arena, board, owner, result uuid.UUID, fans []uuid.UUID) {
		t.Helper()
		a = newArena(t, pool, prefix, 1)
		owner = a.athlete(t, "owner")
		fans = []uuid.UUID{a.athlete(t, "fana"), a.athlete(t, "fanb")}
		board = a.board(t, a.blocks(t)[0].ID, leaderboard.ScoreTypeReps)
		a.mustPut(t, owner, board, reps(100))
		for _, fan := range fans {
			a.mustPut(t, fan, board, reps(1))
		}
		return a, board, owner, a.resultID(t, owner, board), fans
	}
	// counts is what every read says about the fires on the result.
	counts := func(t *testing.T, a arena, board, owner, fan, result uuid.UUID, want int, mine bool) {
		t.Helper()
		for _, e := range a.get(t, fan, board).Entries {
			if e.UserID == owner && (e.ReactionsCount != want || e.ReactedByMe != mine) {
				t.Errorf("ranking = %d %v, want %d %v", e.ReactionsCount, e.ReactedByMe, want, mine)
			}
		}
		list, err := a.boards.List(ctx, owner, &a.programID)
		if err != nil || len(list.Items) != 1 || list.Items[0].MyReactionsCount != want {
			t.Errorf("list = %+v, %v, want %d", list.Items, err, want)
		}
		trainer, err := a.boards.TrainerRanking(ctx, a.trainer, a.programID, board)
		if err != nil {
			t.Fatalf("TrainerRanking: %v", err)
		}
		for _, e := range trainer.Entries {
			if e.UserID == owner && e.ReactionsCount != want {
				t.Errorf("trainer = %d, want %d", e.ReactionsCount, want)
			}
		}
	}
	createdAt := func(t *testing.T, fan, result uuid.UUID) time.Time {
		t.Helper()
		var at time.Time
		if err := pool.QueryRow(ctx, `SELECT created_at FROM mentorix.program_block_leaderboard_result_reactions
			WHERE user_id = $1 AND program_block_leaderboard_result_id = $2`, fan, result).Scan(&at); err != nil {
			t.Fatalf("reaction row: %v", err)
		}
		return at
	}
	messages := func(t *testing.T, a arena, board uuid.UUID) int {
		t.Helper()
		return len(a.boardEvents(t, "leaderboard_reactions", board))
	}

	t.Run("an announced fire is not told again", func(t *testing.T) {
		a, board, owner, result, fans := field(t, "lbr-announced")
		a.fire(t, fans[0], result)
		a.announce(t, result)
		first := createdAt(t, fans[0], result)

		for round := range 3 {
			for range 2 {
				if got := a.unfire(t, fans[0], result); got != (leaderboard.ReactionState{}) {
					t.Fatalf("round %d, taken back = %+v", round, got)
				}
			}
			counts(t, a, board, owner, fans[0], result, 0, false)
			for range 2 {
				if got := a.fire(t, fans[0], result); got != (leaderboard.ReactionState{ReactionsCount: 1, ReactedByMe: true}) {
					t.Fatalf("round %d, put again = %+v", round, got)
				}
			}
			counts(t, a, board, owner, fans[0], result, 1, true)
			if n := messages(t, a, board); n != 1 {
				t.Fatalf("round %d: messages = %d, want 1", round, n)
			}
			a.announce(t, result) // as if the hour had passed
		}
		if at := createdAt(t, fans[0], result); !at.Before(first) {
			t.Errorf("created_at = %v, the row of %v was not kept", at, first)
		}
	})

	t.Run("taken back before its message, put again after it", func(t *testing.T) {
		a, board, _, result, fans := field(t, "lbr-unannounced")
		a.fire(t, fans[0], result)
		a.unfire(t, fans[0], result)
		if n := countRows(t, pool, `SELECT count(*) FROM mentorix.program_block_leaderboard_result_reactions
			WHERE program_block_leaderboard_result_id = $1`, result); n != 0 {
			t.Fatalf("rows = %d, want the unannounced fire deleted", n)
		}
		a.announce(t, result)
		a.fire(t, fans[0], result)
		if n := messages(t, a, board); n != 2 {
			t.Errorf("messages = %d, want 2", n)
		}
	})

	t.Run("an announced fire taken back while a later message waits", func(t *testing.T) {
		a, board, _, result, fans := field(t, "lbr-older")
		a.fire(t, fans[0], result)
		a.announce(t, result)
		a.fire(t, fans[1], result)
		rows := a.boardEvents(t, "leaderboard_reactions", board)
		if len(rows) != 2 {
			t.Fatalf("messages = %d, want 2", len(rows))
		}
		a.unfire(t, fans[0], result)
		a.fire(t, fans[0], result)
		var inWindow int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM mentorix.program_block_leaderboard_result_reactions
			WHERE program_block_leaderboard_result_id = $1 AND created_at >= $2::text::timestamptz`,
			result, rows[1].payload["since"]).Scan(&inWindow); err != nil || inWindow != 1 {
			t.Errorf("the waiting message counts %d fires (%v), want 1", inWindow, err)
		}
		if n := messages(t, a, board); n != 2 {
			t.Errorf("messages = %d, want 2", n)
		}
	})
}
