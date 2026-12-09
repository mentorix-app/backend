package clientsticker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

type Store struct {
	q *sqlc.Queries
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{q: sqlc.New(pool)}
}

func toPGDate(d time.Time) pgtype.Date {
	return pgtype.Date{Time: d, Valid: true}
}

func fromRow(r sqlc.MentorixClientDaySticker) Sticker {
	return Sticker{
		Date:       r.StickerDate.Time.Format(time.DateOnly),
		Icon:       r.Icon,
		Color:      r.Color,
		Text:       r.Text,
		CreatedAt:  r.CreatedAt.UTC(),
		ModifiedAt: r.ModifiedAt.UTC(),
	}
}

func (s *Store) List(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]Sticker, error) {
	rows, err := s.q.ListClientDayStickers(ctx, sqlc.ListClientDayStickersParams{
		UserID:   pgconv.ToPGUUID(userID),
		FromDate: toPGDate(from),
		ToDate:   toPGDate(to),
	})
	if err != nil {
		return nil, fmt.Errorf("list stickers: %w", err)
	}
	items := make([]Sticker, 0, len(rows))
	for _, r := range rows {
		items = append(items, fromRow(r))
	}
	return items, nil
}

func (s *Store) Upsert(ctx context.Context, userID uuid.UUID, date time.Time, icon, color, text string) (Sticker, error) {
	row, err := s.q.UpsertClientDaySticker(ctx, sqlc.UpsertClientDayStickerParams{
		UserID:      pgconv.ToPGUUID(userID),
		StickerDate: toPGDate(date),
		Icon:        icon,
		Color:       color,
		Text:        text,
	})
	if err != nil {
		// 23503: the token is valid but the account is gone.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return Sticker{}, ErrUserNotFound
		}
		return Sticker{}, fmt.Errorf("upsert sticker: %w", err)
	}
	return fromRow(row), nil
}

func (s *Store) Delete(ctx context.Context, userID uuid.UUID, date time.Time) error {
	if err := s.q.DeleteClientDaySticker(ctx, sqlc.DeleteClientDayStickerParams{
		UserID:      pgconv.ToPGUUID(userID),
		StickerDate: toPGDate(date),
	}); err != nil {
		return fmt.Errorf("delete sticker: %w", err)
	}
	return nil
}
