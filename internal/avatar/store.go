package avatar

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
)

// Photo is an uploaded photo as stored: JPEG bytes and the hex SHA-256 of them.
type Photo struct {
	Data []byte
	ETag string
}

type Store struct {
	q *sqlc.Queries
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{q: sqlc.New(pool)}
}

// Etag returns the etag of the user's uploaded photo without reading the image.
// It returns ErrNotFound when there is none.
func (s *Store) Etag(ctx context.Context, userID uuid.UUID) (string, error) {
	etag, err := s.q.GetUserAvatarEtag(ctx, pgconv.ToPGUUID(userID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("get avatar etag: %w", err)
	}
	return etag, nil
}

// Image returns the user's uploaded photo, or ErrNotFound.
func (s *Store) Image(ctx context.Context, userID uuid.UUID) (Photo, error) {
	row, err := s.q.GetUserAvatar(ctx, pgconv.ToPGUUID(userID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Photo{}, ErrNotFound
		}
		return Photo{}, fmt.Errorf("get avatar: %w", err)
	}
	return Photo{Data: row.Image, ETag: row.Etag}, nil
}

// Upsert stores the photo, replacing the previous one. created_at stays, modified_at moves.
// It returns ErrUserNotFound when the account is gone.
func (s *Store) Upsert(ctx context.Context, userID uuid.UUID, image []byte, width, height int, etag string) error {
	err := s.q.UpsertUserAvatar(ctx, sqlc.UpsertUserAvatarParams{
		UserID: pgconv.ToPGUUID(userID),
		Image:  image,
		Width:  int32(width),
		Height: int32(height),
		Etag:   etag,
	})
	if err != nil {
		// 23503: the token is valid but the account is gone.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return ErrUserNotFound
		}
		return fmt.Errorf("upsert avatar: %w", err)
	}
	return nil
}

// Delete removes the user's uploaded photo; it does nothing when there is none.
func (s *Store) Delete(ctx context.Context, userID uuid.UUID) error {
	if err := s.q.DeleteUserAvatar(ctx, pgconv.ToPGUUID(userID)); err != nil {
		return fmt.Errorf("delete avatar: %w", err)
	}
	return nil
}

// TelegramFilePath returns the Telegram file path of the user's photo, "" when there is none.
func (s *Store) TelegramFilePath(ctx context.Context, userID uuid.UUID) (string, error) {
	path, err := s.q.GetUserAvatarFilePath(ctx, pgconv.ToPGUUID(userID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("get telegram avatar path: %w", err)
	}
	return path, nil
}
