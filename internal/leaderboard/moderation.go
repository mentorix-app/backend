package leaderboard

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

// MaxHideReasonLen is the longest reason for hiding a result, in characters.
const MaxHideReasonLen = 200

// NormalizeHideReason returns the trimmed reason, held to the rules of a title.
func NormalizeHideReason(raw string) (string, error) {
	return normalizeLine(raw, "reason", MaxHideReasonLen)
}

// HideResult takes a result in the trainer's program off the ranking and closes the open
// reports on it. The hide is the athlete's on that leaderboard; hiding again replaces the
// reason.
func (s *Service) HideResult(ctx context.Context, trainerUserID, resultID uuid.UUID, reason string) error {
	reason, err := NormalizeHideReason(reason)
	if err != nil {
		return err
	}
	var target moderationTarget
	err = s.store.withModerationLock(ctx, trainerUserID, true, trainerResult(trainerUserID, resultID),
		func(q *sqlc.Queries, t moderationTarget) error {
			target = t
			return hideResult(ctx, q, t, trainerUserID, reason)
		})
	if err != nil {
		return err
	}
	s.logModeration(ctx, "trainer hid a leaderboard result", trainerUserID, target)
	return nil
}

// UnhideResult puts a hidden result back into the ranking. A visible one stays as it is.
func (s *Service) UnhideResult(ctx context.Context, trainerUserID, resultID uuid.UUID) error {
	var target moderationTarget
	var lifted int64
	err := s.store.withModerationLock(ctx, trainerUserID, true, trainerResult(trainerUserID, resultID),
		func(q *sqlc.Queries, t moderationTarget) error {
			target = t
			var err error
			lifted, err = q.UnhideLeaderboardClient(ctx, sqlc.UnhideLeaderboardClientParams{
				LeaderboardID: pgconv.ToPGUUID(t.leaderboardID), ClientUserID: pgconv.ToPGUUID(t.athleteID),
			})
			if err != nil {
				return fmt.Errorf("unhide result: %w", err)
			}
			return nil
		})
	if err != nil {
		return err
	}
	// The trace of a trainer lifting a hide, an admin's included.
	if lifted > 0 {
		s.logModeration(ctx, "trainer unhid a leaderboard result", trainerUserID, target)
	}
	return nil
}

// logModeration records who acted on whose result, with ids only. Call it after the commit.
func (s *Service) logModeration(
	ctx context.Context, message string, trainerUserID uuid.UUID, t moderationTarget, extra ...any,
) {
	if s.logger == nil {
		return
	}
	s.logger.InfoContext(ctx, message, append(extra, "trainer_user_id", trainerUserID, "result_id", t.resultID,
		"target_user_id", t.athleteID, "leaderboard_id", t.leaderboardID)...)
}

// hideResult hides the athlete's result and closes every open report on it. Without a
// reason, which only an admin may leave out, a hide that is already there stays as it is.
// Run under the leaderboard and result locks.
func hideResult(ctx context.Context, q *sqlc.Queries, t moderationTarget, actorUserID uuid.UUID, reason string) error {
	var err error
	if reason == "" {
		err = q.HideLeaderboardClientIfVisible(ctx, sqlc.HideLeaderboardClientIfVisibleParams{
			LeaderboardID: pgconv.ToPGUUID(t.leaderboardID), ClientUserID: pgconv.ToPGUUID(t.athleteID),
			HiddenBy: pgconv.ToPGUUID(actorUserID),
		})
	} else {
		err = q.HideLeaderboardClient(ctx, sqlc.HideLeaderboardClientParams{
			LeaderboardID: pgconv.ToPGUUID(t.leaderboardID), ClientUserID: pgconv.ToPGUUID(t.athleteID),
			HiddenBy: pgconv.ToPGUUID(actorUserID), Reason: reason,
		})
	}
	if err != nil {
		return fmt.Errorf("hide result: %w", err)
	}
	if err := q.CloseLeaderboardResultReports(ctx, sqlc.CloseLeaderboardResultReportsParams{
		ResultID: pgconv.ToPGUUID(t.resultID), ResolvedBy: pgconv.ToPGUUID(actorUserID),
	}); err != nil {
		return fmt.Errorf("close reports: %w", err)
	}
	return nil
}

// moderationTarget is a result a trainer or an admin acts on.
type moderationTarget struct {
	resultID, leaderboardID, athleteID uuid.UUID
}

// loadTarget finds the result of an action, ErrNotFound when the actor may not act on it.
type loadTarget func(context.Context, *sqlc.Queries) (moderationTarget, error)

// trainerResult finds a result in a program of the trainer's own. A stranger's and an
// absent one give the same ErrNotFound.
func trainerResult(trainerUserID, resultID uuid.UUID) loadTarget {
	return func(ctx context.Context, q *sqlc.Queries) (moderationTarget, error) {
		row, err := q.GetTrainerLeaderboardResult(ctx, sqlc.GetTrainerLeaderboardResultParams{
			ResultID: pgconv.ToPGUUID(resultID), TrainerUserID: pgconv.ToPGUUID(trainerUserID),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return moderationTarget{}, ErrNotFound
		}
		if err != nil {
			return moderationTarget{}, fmt.Errorf("load result: %w", err)
		}
		return moderationTarget{
			resultID:      resultID,
			leaderboardID: pgconv.FromPGUUID(row.ProgramBlockLeaderboardID),
			athleteID:     pgconv.FromPGUUID(row.ClientUserID),
		}, nil
	}
}

// lockUsers takes the user rows key share, in id order. A deleted account is ErrNotFound.
func lockUsers(ctx context.Context, q *sqlc.Queries, first, second uuid.UUID) error {
	users := []pgtype.UUID{pgconv.ToPGUUID(first)}
	if second != first {
		users = append(users, pgconv.ToPGUUID(second))
	}
	locked, err := q.LockUsersForKeyShare(ctx, users)
	if err != nil {
		return fmt.Errorf("lock users: %w", err)
	}
	if len(locked) != len(users) {
		return ErrNotFound
	}
	return nil
}

// lockResult takes the result row, which may have been deleted meanwhile.
func lockResult(ctx context.Context, q *sqlc.Queries, resultID uuid.UUID) error {
	_, err := q.LockLeaderboardResultForModeration(ctx, pgconv.ToPGUUID(resultID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock result: %w", err)
	}
	return nil
}

// withModerationLock runs fn in a transaction that holds the actor's and the athlete's
// user rows (key share, in id order), then with lockBoard the leaderboard row, then the
// result row. A hide takes the leaderboard lock, which keeps result writes out. The target
// is loaded before the transaction, so that a stranger locks nothing, and again under the
// locks.
func (s *Store) withModerationLock(
	ctx context.Context, actorUserID uuid.UUID, lockBoard bool, load loadTarget,
	fn func(*sqlc.Queries, moderationTarget) error,
) error {
	target, err := load(ctx, s.q)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)
	if err := lockUsers(ctx, q, actorUserID, target.athleteID); err != nil {
		return err
	}
	if lockBoard {
		if _, err := q.LockLeaderboardForResult(ctx, pgconv.ToPGUUID(target.leaderboardID)); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock leaderboard: %w", err)
		}
	}
	if err := lockResult(ctx, q, target.resultID); err != nil {
		return err
	}
	if target, err = load(ctx, q); err != nil {
		return err
	}
	if err := fn(q, target); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}
