package workoutcomment

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type commentStore interface {
	TrainerIDForUser(ctx context.Context, trainerUserID uuid.UUID) (uuid.UUID, error)
	CompletionForComment(ctx context.Context, completionID, trainerID, clientUserID uuid.UUID) (CompletionInfo, error)
	CreateComment(ctx context.Context, completionID, trainerID, clientUserID uuid.UUID, text string) (Comment, error)
}

type Service struct {
	store commentStore
}

func NewService(pool *pgxpool.Pool) *Service {
	return NewServiceWithStore(NewStore(pool))
}

func NewServiceWithStore(store commentStore) *Service {
	return &Service{store: store}
}

func (s *Service) CreateComment(ctx context.Context, trainerUserID, clientUserID, completionID uuid.UUID, text string) (Comment, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Comment{}, fmt.Errorf("%w: text required", ErrValidation)
	}
	if utf8.RuneCountInString(text) > MaxCommentTextLen {
		return Comment{}, fmt.Errorf("%w: text too long", ErrValidation)
	}

	trainerID, err := s.store.TrainerIDForUser(ctx, trainerUserID)
	if err != nil {
		return Comment{}, err
	}
	info, err := s.store.CompletionForComment(ctx, completionID, trainerID, clientUserID)
	if err != nil {
		return Comment{}, err
	}
	return s.store.CreateComment(ctx, completionID, trainerID, info.ClientUserID, text)
}
