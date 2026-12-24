package program

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// SetBlockLeaderboard switches the leaderboard of a block on, or updates it. It works
// at once, without publishing.
func (s *Service) SetBlockLeaderboard(ctx context.Context, userID, programID, weekID, blockID uuid.UUID, in LeaderboardInput) (Detail, error) {
	if err := s.ensureMutable(ctx, userID, programID); err != nil {
		return Detail{}, err
	}
	in, err := in.normalize()
	if err != nil {
		return Detail{}, err
	}
	d, err := s.store.SetBlockLeaderboard(ctx, userID, programID, weekID, blockID, in)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Detail{}, ErrNotFound
		}
		return Detail{}, err
	}
	return d, nil
}

// DisableBlockLeaderboard switches the leaderboard of a block off and keeps its results.
// Unlike every other edit it works on an archived program and over the plan limit, because
// athletes keep seeing each other's results there.
func (s *Service) DisableBlockLeaderboard(ctx context.Context, userID, programID, weekID, blockID uuid.UUID) error {
	if err := s.ensureOwner(ctx, userID, programID); err != nil {
		return err
	}
	if err := s.store.DisableBlockLeaderboard(ctx, userID, programID, weekID, blockID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	return nil
}
