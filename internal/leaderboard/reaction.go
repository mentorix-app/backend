package leaderboard

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/notification"
)

const (
	// reactionsDelay lets reactions that arrive together make one message, and a mistaken
	// one be taken back.
	reactionsDelay = 5 * time.Minute
	// reactionsInterval is the least time between two messages about one result.
	reactionsInterval = time.Hour
)

// nextReactionsMessage says whether a new reaction at now needs a message of its own, given
// when the last one was or is due. since is where its reactions start and due when it goes.
// A reaction before the due time of the last message is covered by that message.
func nextReactionsMessage(last *time.Time, now time.Time) (since, due time.Time, schedule bool) {
	due = now.Add(reactionsDelay)
	if last == nil {
		return time.Time{}, due, true
	}
	if now.Before(*last) {
		return time.Time{}, time.Time{}, false
	}
	if next := last.Add(reactionsInterval); next.After(due) {
		due = next
	}
	return *last, due, true
}

// reactionTarget is the result a reaction is on.
type reactionTarget struct {
	resultID, leaderboardID, ownerID uuid.UUID
	// notifyAt is read under the result lock: when the last message about its reactions was
	// or is due.
	notifyAt *time.Time
}

// checkReaction finds the result and says whether the user may react to it: both take part
// now in a leaderboard that is on, the result is not their own nor hidden, and they have one
// there, hidden or not.
func checkReaction(ctx context.Context, q *sqlc.Queries, userID, resultID uuid.UUID) (reactionTarget, error) {
	row, err := q.GetLeaderboardResultOwner(ctx, pgconv.ToPGUUID(resultID))
	if errors.Is(err, pgx.ErrNoRows) {
		return reactionTarget{}, ErrNotFound
	}
	if err != nil {
		return reactionTarget{}, fmt.Errorf("load result: %w", err)
	}
	t := reactionTarget{
		resultID:      resultID,
		leaderboardID: pgconv.FromPGUUID(row.ProgramBlockLeaderboardID),
		ownerID:       pgconv.FromPGUUID(row.ClientUserID),
	}
	taking, err := q.ListLeaderboardParticipantsAmong(ctx, sqlc.ListLeaderboardParticipantsAmongParams{
		LeaderboardID: row.ProgramBlockLeaderboardID,
		UserIds:       []pgtype.UUID{pgconv.ToPGUUID(userID), row.ClientUserID},
	})
	if err != nil {
		return reactionTarget{}, fmt.Errorf("list participants: %w", err)
	}
	if !slices.Contains(taking, pgconv.ToPGUUID(userID)) || !slices.Contains(taking, row.ClientUserID) {
		return reactionTarget{}, ErrNotFound
	}
	if t.ownerID == userID {
		return reactionTarget{}, ErrOwnResult
	}
	if row.Hidden {
		return reactionTarget{}, ErrNotFound
	}
	has, err := q.HasLeaderboardResult(ctx, sqlc.HasLeaderboardResultParams{
		ProgramBlockLeaderboardID: row.ProgramBlockLeaderboardID,
		ClientUserID:              pgconv.ToPGUUID(userID),
	})
	if err != nil {
		return reactionTarget{}, fmt.Errorf("check own result: %w", err)
	}
	if !has {
		return reactionTarget{}, ErrLocked
	}
	return t, nil
}

// withReactionLock runs fn in a transaction that holds the two user rows (key share, in id
// order) and then the result row, and returns the reactions on the result after it. The
// checks run before the transaction, so that a stranger locks nothing, and again under the
// locks. An account or a result deleted meanwhile gives ErrNotFound.
func (s *Store) withReactionLock(
	ctx context.Context, userID, resultID uuid.UUID, fn func(*sqlc.Queries, reactionTarget) error,
) (ReactionState, error) {
	target, err := checkReaction(ctx, s.q, userID, resultID)
	if err != nil {
		return ReactionState{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ReactionState{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)
	users := []pgtype.UUID{pgconv.ToPGUUID(userID), pgconv.ToPGUUID(target.ownerID)}
	locked, err := q.LockUsersForKeyShare(ctx, users)
	if err != nil {
		return ReactionState{}, fmt.Errorf("lock users: %w", err)
	}
	if len(locked) != len(users) {
		return ReactionState{}, ErrNotFound
	}
	notifyAt, err := q.LockLeaderboardResultForReaction(ctx, pgconv.ToPGUUID(resultID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ReactionState{}, ErrNotFound
	}
	if err != nil {
		return ReactionState{}, fmt.Errorf("lock result: %w", err)
	}
	if target, err = checkReaction(ctx, q, userID, resultID); err != nil {
		return ReactionState{}, err
	}
	if notifyAt.Valid {
		target.notifyAt = &notifyAt.Time
	}
	if err := fn(q, target); err != nil {
		return ReactionState{}, err
	}
	state, err := q.GetLeaderboardReactionState(ctx, sqlc.GetLeaderboardReactionStateParams{
		UserID: pgconv.ToPGUUID(userID), ResultID: pgconv.ToPGUUID(resultID),
	})
	if err != nil {
		return ReactionState{}, fmt.Errorf("count reactions: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return ReactionState{}, fmt.Errorf("commit: %w", err)
	}
	return ReactionState{ReactionsCount: int(state.ReactionsCount), ReactedByMe: state.ReactedByMe}, nil
}

// PutReaction puts the caller's fire on another athlete's result. A repeat changes nothing.
func (s *Service) PutReaction(ctx context.Context, userID, resultID uuid.UUID) (ReactionState, error) {
	return s.store.withReactionLock(ctx, userID, resultID, func(q *sqlc.Queries, t reactionTarget) error {
		// The database clock, read after the lock: the worker counts the fires of a message
		// by the same clock under the same row. A reaction that waited, or a host whose
		// clock is off, cannot be dated inside a message that was already counted.
		clock, err := q.GetClockTimestamp(ctx)
		if err != nil {
			return fmt.Errorf("read clock: %w", err)
		}
		now := clock.UTC()
		added, err := q.InsertLeaderboardReaction(ctx, sqlc.InsertLeaderboardReactionParams{
			ResultID: pgconv.ToPGUUID(resultID), UserID: pgconv.ToPGUUID(userID), CreatedAt: now,
		})
		if err != nil {
			return fmt.Errorf("write reaction: %w", err)
		}
		if added == 0 {
			// Already there, or removed after it was announced: nothing to schedule.
			if err := q.RestoreLeaderboardReaction(ctx, sqlc.RestoreLeaderboardReactionParams{
				ResultID: pgconv.ToPGUUID(resultID), UserID: pgconv.ToPGUUID(userID),
			}); err != nil {
				return fmt.Errorf("restore reaction: %w", err)
			}
			return nil
		}
		since, due, schedule := nextReactionsMessage(t.notifyAt, now)
		if !schedule {
			return nil
		}
		if err := q.SetLeaderboardResultReactionsNotifyAt(ctx, sqlc.SetLeaderboardResultReactionsNotifyAtParams{
			ID: pgconv.ToPGUUID(resultID), NotifyAt: due,
		}); err != nil {
			return fmt.Errorf("schedule reactions message: %w", err)
		}
		return notification.EnqueueLeaderboardReactions(ctx, q, t.ownerID, notification.LeaderboardReactions{
			LeaderboardID: t.leaderboardID, ResultID: resultID, Since: since, Until: due,
		})
	})
}

// DeleteReaction takes the caller's fire back. One whose message is not due yet is
// deleted; one that was announced is only marked removed, so that putting it again is not
// announced again. A repeat changes nothing.
func (s *Service) DeleteReaction(ctx context.Context, userID, resultID uuid.UUID) (ReactionState, error) {
	return s.store.withReactionLock(ctx, userID, resultID, func(q *sqlc.Queries, t reactionTarget) error {
		// The clock the worker counts by, read under the lock it takes.
		clock, err := q.GetClockTimestamp(ctx)
		if err != nil {
			return fmt.Errorf("read clock: %w", err)
		}
		if t.notifyAt != nil && clock.Before(*t.notifyAt) {
			if err := deleteUnannounced(ctx, q, userID, resultID, *t.notifyAt); err != nil {
				return err
			}
		}
		if err := q.RemoveLeaderboardReaction(ctx, sqlc.RemoveLeaderboardReactionParams{
			ResultID: pgconv.ToPGUUID(resultID), UserID: pgconv.ToPGUUID(userID), RemovedAt: clock.UTC(),
		}); err != nil {
			return fmt.Errorf("remove reaction: %w", err)
		}
		return nil
	})
}

// deleteUnannounced deletes the reaction if the message due at due is the one that covers
// it. An older one was in an earlier message and is left.
func deleteUnannounced(ctx context.Context, q *sqlc.Queries, userID, resultID uuid.UUID, due time.Time) error {
	since, ok, err := notification.LeaderboardReactionsSince(ctx, q, resultID, due)
	if err != nil || !ok {
		return err
	}
	if err := q.DeleteUnannouncedLeaderboardReaction(ctx, sqlc.DeleteUnannouncedLeaderboardReactionParams{
		ResultID: pgconv.ToPGUUID(resultID), UserID: pgconv.ToPGUUID(userID), Since: since,
	}); err != nil {
		return fmt.Errorf("delete reaction: %w", err)
	}
	return nil
}
