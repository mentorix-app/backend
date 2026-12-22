package notification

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

// ErrUserNotFound means the token is valid but the account is gone.
var ErrUserNotFound = errors.New("user not found")

// Settings is which notification categories a user wants, on every channel.
type Settings struct {
	TrainerReplies       bool `json:"trainer_replies"`
	ProgramUpdates       bool `json:"program_updates"`
	LeaderboardNew       bool `json:"leaderboard_new"`
	LeaderboardOvertaken bool `json:"leaderboard_overtaken"`
	LeaderboardReactions bool `json:"leaderboard_reactions"`
}

// SettingsRequest is the body of PUT /client/notification-settings. The fields are
// pointers so that a missing value can be told from false.
type SettingsRequest struct {
	TrainerReplies       *bool `json:"trainer_replies"`
	ProgramUpdates       *bool `json:"program_updates"`
	LeaderboardNew       *bool `json:"leaderboard_new"`
	LeaderboardOvertaken *bool `json:"leaderboard_overtaken"`
	LeaderboardReactions *bool `json:"leaderboard_reactions"`
}

type settingsService interface {
	Get(ctx context.Context, userID uuid.UUID) (Settings, error)
	Put(ctx context.Context, userID uuid.UUID, settings Settings) error
}

// SettingsService reads and writes notification settings.
type SettingsService struct {
	q *sqlc.Queries
}

// NewSettingsService builds the service.
func NewSettingsService(pool *pgxpool.Pool) *SettingsService {
	return &SettingsService{q: sqlc.New(pool)}
}

// Get returns the user's settings: everything is on until the user saves a choice.
func (s *SettingsService) Get(ctx context.Context, userID uuid.UUID) (Settings, error) {
	row, err := s.q.GetNotificationSettings(ctx, pgconv.ToPGUUID(userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Settings{TrainerReplies: true, ProgramUpdates: true, LeaderboardNew: true,
			LeaderboardOvertaken: true, LeaderboardReactions: true}, nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("get notification settings: %w", err)
	}
	return Settings(row), nil
}

// Put replaces the user's settings. ErrUserNotFound when the account is gone.
func (s *SettingsService) Put(ctx context.Context, userID uuid.UUID, settings Settings) error {
	err := s.q.UpsertNotificationSettings(ctx, sqlc.UpsertNotificationSettingsParams{
		UserID:               pgconv.ToPGUUID(userID),
		TrainerReplies:       settings.TrainerReplies,
		ProgramUpdates:       settings.ProgramUpdates,
		LeaderboardNew:       settings.LeaderboardNew,
		LeaderboardOvertaken: settings.LeaderboardOvertaken,
		LeaderboardReactions: settings.LeaderboardReactions,
	})
	if err != nil {
		// 23503: the token is valid but the account is gone.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return ErrUserNotFound
		}
		return fmt.Errorf("put notification settings: %w", err)
	}
	return nil
}
