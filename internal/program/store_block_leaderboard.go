package program

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/notification"
)

// leaderboardNewDelay lets the trainer fix the title or undo a mistaken switch-on before
// the athletes hear about it.
const leaderboardNewDelay = 5 * time.Minute

// SetBlockLeaderboard creates, updates or switches on the leaderboard of one block. The
// score type cannot change once there is a result.
func (s *Store) SetBlockLeaderboard(ctx context.Context, userID, programID, weekID, blockID uuid.UUID, in LeaderboardInput) (Detail, error) {
	err := s.withLockedBlock(ctx, programID, weekID, blockID, func(qtx *sqlc.Queries, block sqlc.GetDayBlockByIDRow) error {
		if BlockType(block.BlockType) == BlockTypeNote {
			return fmt.Errorf("%w: a note block cannot have a leaderboard", ErrValidation)
		}
		current, err := qtx.LockProgramBlockLeaderboard(ctx, sqlc.LockProgramBlockLeaderboardParams{
			ProgramID: pgconv.ToPGUUID(programID),
			BlockKey:  block.BlockKey,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			id, err := qtx.InsertProgramBlockLeaderboard(ctx, sqlc.InsertProgramBlockLeaderboardParams{
				ProgramID: pgconv.ToPGUUID(programID),
				BlockKey:  block.BlockKey,
				Title:     in.Title,
				ScoreType: string(in.ScoreType),
				UserID:    pgconv.ToPGUUID(userID),
			})
			if err != nil {
				return fmt.Errorf("insert leaderboard: %w", err)
			}
			// Only a new leaderboard is announced, not a change or a switch-on.
			return notification.EnqueueLeaderboardNew(ctx, qtx,
				notification.LeaderboardNew{LeaderboardID: pgconv.FromPGUUID(id)},
				time.Now().Add(leaderboardNewDelay))
		}
		if err != nil {
			return fmt.Errorf("lock leaderboard: %w", err)
		}
		if leaderboard.ScoreType(current.ScoreType) != in.ScoreType {
			// Counted after the row lock, so a result written meanwhile is seen.
			results, err := qtx.CountProgramBlockLeaderboardResults(ctx, current.ID)
			if err != nil {
				return fmt.Errorf("count leaderboard results: %w", err)
			}
			if results > 0 {
				return ErrLeaderboardHasResults
			}
		}
		if err := qtx.UpdateProgramBlockLeaderboard(ctx, sqlc.UpdateProgramBlockLeaderboardParams{
			ID:        current.ID,
			Title:     in.Title,
			ScoreType: string(in.ScoreType),
			UserID:    pgconv.ToPGUUID(userID),
		}); err != nil {
			return fmt.Errorf("update leaderboard: %w", err)
		}
		return nil
	})
	if err != nil {
		return Detail{}, err
	}
	return s.GetDetail(ctx, programID)
}

// DisableBlockLeaderboard switches the leaderboard of one block off. A block without
// one is left as it is.
func (s *Store) DisableBlockLeaderboard(ctx context.Context, userID, programID, weekID, blockID uuid.UUID) error {
	return s.withLockedBlock(ctx, programID, weekID, blockID, func(qtx *sqlc.Queries, block sqlc.GetDayBlockByIDRow) error {
		if err := qtx.DisableProgramBlockLeaderboard(ctx, sqlc.DisableProgramBlockLeaderboardParams{
			ProgramID: pgconv.ToPGUUID(programID),
			BlockKey:  block.BlockKey,
			UserID:    pgconv.ToPGUUID(userID),
		}); err != nil {
			return fmt.Errorf("disable leaderboard: %w", err)
		}
		return nil
	})
}

// withLockedBlock runs fn in a transaction that holds the program lock. The program and
// the block are read after the lock, so a delete, merge or ungroup that ran first is
// seen as pgx.ErrNoRows.
func (s *Store) withLockedBlock(ctx context.Context, programID, weekID, blockID uuid.UUID, fn func(*sqlc.Queries, sqlc.GetDayBlockByIDRow) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	qtx := s.q.WithTx(tx)
	if err := qtx.LockProgramForUpdate(ctx, pgconv.ToPGUUID(programID)); err != nil {
		return fmt.Errorf("lock program: %w", err)
	}
	current, err := s.getProgramRow(ctx, qtx, programID)
	if err != nil {
		return err
	}
	if current.DeletedAt != nil {
		return pgx.ErrNoRows
	}
	ok, err := blockBelongsToWeekQ(ctx, qtx, programID, weekID, blockID)
	if err != nil {
		return err
	}
	if !ok {
		return pgx.ErrNoRows
	}
	block, err := qtx.GetDayBlockByID(ctx, pgconv.ToPGUUID(blockID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return pgx.ErrNoRows
		}
		return fmt.Errorf("get day block: %w", err)
	}
	if err := fn(qtx, block); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// ensureNoLeaderboard refuses to merge or ungroup blocks whose leaderboard is on. Call
// it under the program lock.
func ensureNoLeaderboard(ctx context.Context, qtx *sqlc.Queries, programID uuid.UUID, blockIDs ...uuid.UUID) error {
	ids := make([]pgtype.UUID, 0, len(blockIDs))
	for _, id := range blockIDs {
		ids = append(ids, pgconv.ToPGUUID(id))
	}
	found, err := qtx.BlocksHaveEnabledLeaderboard(ctx, sqlc.BlocksHaveEnabledLeaderboardParams{
		ProgramID: pgconv.ToPGUUID(programID),
		BlockIds:  ids,
	})
	if err != nil {
		return fmt.Errorf("check block leaderboards: %w", err)
	}
	if found {
		return ErrBlockHasLeaderboard
	}
	return nil
}

// applyBlockLeaderboards fills DayBlock.Leaderboard of the working tree with the
// leaderboards that are on.
func applyBlockLeaderboards(ctx context.Context, q *sqlc.Queries, d *Detail) error {
	rows, err := q.ListEnabledProgramBlockLeaderboards(ctx, pgconv.ToPGUUID(d.ID))
	if err != nil {
		return fmt.Errorf("list block leaderboards: %w", err)
	}
	byKey := make(map[uuid.UUID]BlockLeaderboard, len(rows))
	for _, row := range rows {
		byKey[pgconv.FromPGUUID(row.BlockKey)] = BlockLeaderboard{
			LeaderboardID: pgconv.FromPGUUID(row.ID),
			Title:         row.Title,
			ScoreType:     leaderboard.ScoreType(row.ScoreType),
			ResultsCount:  int(row.ResultsCount),
		}
	}
	for wi := range d.Weeks {
		for di := range d.Weeks[wi].Days {
			blocks := d.Weeks[wi].Days[di].Blocks
			for bi := range blocks {
				if board, ok := byKey[blocks[bi].BlockKey]; ok {
					blocks[bi].Leaderboard = &board
				}
			}
		}
	}
	return nil
}

// purgeOrphanLeaderboards cleans up after a version cleanup, when a block_key may have
// left its last saved version. Best effort: the janitor takes what a failure leaves.
func (s *Store) purgeOrphanLeaderboards(ctx context.Context, programID uuid.UUID) {
	programPG := pgconv.ToPGUUID(programID)
	if _, err := s.q.DeleteOrphanProgramBlockLeaderboardsForProgram(ctx, programPG); err != nil {
		slog.WarnContext(ctx, "delete orphan leaderboards", "program_id", programID, "error", err)
	}
	if _, err := s.q.DisableOrphanProgramBlockLeaderboardsForProgram(ctx, programPG); err != nil {
		slog.WarnContext(ctx, "disable orphan leaderboards", "program_id", programID, "error", err)
	}
}
