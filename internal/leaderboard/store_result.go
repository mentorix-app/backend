package leaderboard

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

const foreignKeyViolation = "23503"

// withResultLock runs fn in a transaction that holds the user row (key share) and then
// the leaderboard row, in the lock order user, trainer, program, assignment, leaderboard.
// Participation is checked first, so that someone who takes no part never holds the
// leaderboard, and read again after the locks, so a switch-off, a new score type or an
// account deletion that committed first is seen.
func (s *Store) withResultLock(ctx context.Context, userID, leaderboardID uuid.UUID, fn func(*sqlc.Queries, participation) error) error {
	if _, err := participant(ctx, s.q, userID, leaderboardID); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)
	if _, err := q.LockUserForKeyShare(ctx, pgconv.ToPGUUID(userID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("lock user: %w", err)
	}
	if _, err := q.LockLeaderboardForResult(ctx, pgconv.ToPGUUID(leaderboardID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("lock leaderboard: %w", err)
	}
	p, err := participant(ctx, q, userID, leaderboardID)
	if err != nil {
		return err
	}
	if err := fn(q, p); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// upsertResult writes the result while the athlete is still on the version of p.
func upsertResult(ctx context.Context, q *sqlc.Queries, userID uuid.UUID, p participation, req ResultRequest) error {
	rank, err := numeric(req.RankValue(p.ScoreType))
	if err != nil {
		return err
	}
	// Validate bounds every field far below MaxInt32.
	int32Ptr := func(v *int) *int32 {
		if v == nil {
			return nil
		}
		n := int32(*v)
		return &n
	}
	params := sqlc.UpsertLeaderboardResultParams{
		LeaderboardID: pgconv.ToPGUUID(p.LeaderboardID), ClientUserID: pgconv.ToPGUUID(userID),
		ProgramVersionID: pgconv.ToPGUUID(p.ProgramVersionID),
		TimeSec:          int32Ptr(req.TimeSec), IsCapped: req.IsCapped, Rounds: int32Ptr(req.Rounds),
		Reps: int32Ptr(req.Reps), DistanceM: int32Ptr(req.DistanceM), Calories: int32Ptr(req.Calories),
		RankValue: rank, Note: req.Note, WrittenAt: time.Now().UTC(),
	}
	if req.LoadKg != nil {
		if params.LoadKg, err = numeric(*req.LoadKg); err != nil {
			return err
		}
	}
	written, err := q.UpsertLeaderboardResult(ctx, params)
	if err != nil {
		// The version was replaced and purged while this statement ran.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation {
			return ErrProgramChanged
		}
		return fmt.Errorf("write result: %w", err)
	}
	if written == 0 {
		// The assignment or the link changed after the participation was read.
		if _, err := participant(ctx, q, userID, p.LeaderboardID); err != nil {
			return err
		}
		return ErrProgramChanged
	}
	return nil
}
