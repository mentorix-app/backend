package clientcompletion

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type completionStore interface {
	List(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]Item, error)
	// Get returns ErrNotFound for a completion the user cannot see.
	Get(ctx context.Context, userID, completionID uuid.UUID) (Item, error)
}

// Service validates the requests and reads completions per user. It is safe for concurrent
// use.
type Service struct {
	store completionStore
}

func NewService(pool *pgxpool.Pool) *Service {
	return NewServiceWithStore(NewStore(pool))
}

func NewServiceWithStore(store completionStore) *Service {
	return &Service{store: store}
}

// List returns the user's completions with from <= completed_at < to, newest first. The
// slice is never nil.
func (s *Service) List(ctx context.Context, userID uuid.UUID, fromRaw, toRaw string) ([]Item, error) {
	from, err := parseTime("from", fromRaw)
	if err != nil {
		return nil, err
	}
	to, err := parseTime("to", toRaw)
	if err != nil {
		return nil, err
	}
	if !from.Before(to) {
		return nil, fmt.Errorf("%w: from must be before to", ErrValidation)
	}
	if to.Sub(from) > MaxRangeDays*24*time.Hour {
		return nil, fmt.Errorf("%w: range is longer than %d days", ErrValidation, MaxRangeDays)
	}
	items, err := s.store.List(ctx, userID, from, to)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []Item{}
	}
	for i := range items {
		normalize(&items[i])
	}
	return items, nil
}

// Get returns one completion of the user.
func (s *Service) Get(ctx context.Context, userID uuid.UUID, idRaw string) (Item, error) {
	id, err := uuid.Parse(idRaw)
	if err != nil {
		return Item{}, fmt.Errorf("%w: completion_id must be a UUID", ErrValidation)
	}
	item, err := s.store.Get(ctx, userID, id)
	if err != nil {
		return Item{}, err
	}
	normalize(&item)
	return item, nil
}

// normalize makes the Arena list an array in JSON, never null.
func normalize(it *Item) {
	if it.LeaderboardResults == nil {
		it.LeaderboardResults = []LeaderboardResult{}
	}
}

// parseTime accepts only RFC 3339 with a zone and returns the instant in UTC.
func parseTime(field, raw string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %s must be a time in RFC 3339", ErrValidation, field)
	}
	return t.UTC(), nil
}
