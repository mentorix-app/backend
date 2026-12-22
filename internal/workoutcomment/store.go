package workoutcomment

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/notification"
)

type Store struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, q: sqlc.New(pool)}
}

func (s *Store) TrainerIDForUser(ctx context.Context, trainerUserID uuid.UUID) (uuid.UUID, error) {
	id, err := s.q.GetTrainerIDByUserID(ctx, pgconv.ToPGUUID(trainerUserID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrForbidden
		}
		return uuid.Nil, fmt.Errorf("trainer id: %w", err)
	}
	return pgconv.FromPGUUID(id), nil
}

func (s *Store) CompletionForComment(ctx context.Context, completionID, trainerID, clientUserID uuid.UUID) (CompletionInfo, error) {
	row, err := s.q.GetCompletionForComment(ctx, sqlc.GetCompletionForCommentParams{
		ID:           pgconv.ToPGUUID(completionID),
		TrainerID:    pgconv.ToPGUUID(trainerID),
		ClientUserID: pgconv.ToPGUUID(clientUserID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return CompletionInfo{}, ErrCompletionNotFound
		}
		return CompletionInfo{}, fmt.Errorf("completion for comment: %w", err)
	}
	return CompletionInfo{
		ID:           pgconv.FromPGUUID(row.ID),
		ClientUserID: pgconv.FromPGUUID(row.ClientUserID),
	}, nil
}

// CreateComment stores the reply and, in the same transaction, the notification for the
// client.
func (s *Store) CreateComment(ctx context.Context, completionID, trainerID, clientUserID uuid.UUID, text string) (Comment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Comment{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	qtx := s.q.WithTx(tx)

	// The client's user row comes before the completion row, as in account deletion.
	if _, err := qtx.LockUserForKeyShare(ctx, pgconv.ToPGUUID(clientUserID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Comment{}, ErrCompletionNotFound
		}
		return Comment{}, fmt.Errorf("lock client user: %w", err)
	}
	row, err := qtx.CreateCompletionComment(ctx, sqlc.CreateCompletionCommentParams{
		ClientWorkoutCompletionID: pgconv.ToPGUUID(completionID),
		TrainerID:                 pgconv.ToPGUUID(trainerID),
		CommentText:               text,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Comment{}, ErrCommentExists
		}
		return Comment{}, fmt.Errorf("create comment: %w", err)
	}
	commentID := pgconv.FromPGUUID(row.ID)
	if err := notification.EnqueueTrainerReply(ctx, qtx, clientUserID, notification.TrainerReply{
		TrainerID:    trainerID,
		CommentID:    commentID,
		CompletionID: completionID,
	}); err != nil {
		return Comment{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Comment{}, fmt.Errorf("commit: %w", err)
	}
	return Comment{
		ID:        commentID,
		Text:      row.CommentText,
		CreatedAt: row.CreatedAt.UTC(),
	}, nil
}
