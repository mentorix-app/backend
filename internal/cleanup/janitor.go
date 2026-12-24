package cleanup

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/db/sqlc"
)

type Result struct {
	TrainerInvites      int64
	RefreshSessions     int64
	ProgramBlockClients int64
	// Orphaned leaderboards: without results they are deleted, with results switched off.
	LeaderboardsDeleted  int64
	LeaderboardsDisabled int64
}

func Run(ctx context.Context, pool *pgxpool.Pool) (Result, error) {
	q := sqlc.New(pool)

	invites, err := q.PurgeStaleTrainerInvites(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("purge trainer invites: %w", err)
	}

	sessions, err := q.PurgeStaleRefreshSessions(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("purge refresh sessions: %w", err)
	}

	blockClients, err := q.PurgeOrphanProgramBlockClients(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("purge orphan program block clients: %w", err)
	}

	boardsDeleted, err := q.DeleteOrphanProgramBlockLeaderboards(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("delete orphan leaderboards: %w", err)
	}

	boardsDisabled, err := q.DisableOrphanProgramBlockLeaderboards(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("disable orphan leaderboards: %w", err)
	}

	return Result{
		TrainerInvites:       invites,
		RefreshSessions:      sessions,
		ProgramBlockClients:  blockClients,
		LeaderboardsDeleted:  boardsDeleted,
		LeaderboardsDisabled: boardsDisabled,
	}, nil
}
