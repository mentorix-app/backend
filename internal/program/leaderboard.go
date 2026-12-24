package program

import (
	"errors"
	"fmt"

	"github.com/google/uuid"

	"mentorix-backend/internal/leaderboard"
)

var (
	ErrLeaderboardHasResults = errors.New("leaderboard has results")
	ErrBlockHasLeaderboard   = errors.New("block has a leaderboard")
)

// BlockLeaderboard is the leaderboard that is switched on for a block of the working tree.
type BlockLeaderboard struct {
	LeaderboardID uuid.UUID             `json:"leaderboard_id"`
	Title         string                `json:"title"`
	ScoreType     leaderboard.ScoreType `json:"score_type"`
	ResultsCount  int                   `json:"results_count"`
}

// LeaderboardInput is what the trainer sets on a leaderboard.
type LeaderboardInput struct {
	Title     string
	ScoreType leaderboard.ScoreType
}

// normalize trims the title and checks both fields.
func (in LeaderboardInput) normalize() (LeaderboardInput, error) {
	title, err := leaderboard.NormalizeTitle(in.Title)
	if err != nil {
		return LeaderboardInput{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	if !in.ScoreType.Valid() {
		return LeaderboardInput{}, fmt.Errorf("%w: invalid score_type", ErrValidation)
	}
	return LeaderboardInput{Title: title, ScoreType: in.ScoreType}, nil
}

// BlockLeaderboardSetRequest is the HTTP body.
type BlockLeaderboardSetRequest struct {
	Title     string                `json:"title"`
	ScoreType leaderboard.ScoreType `json:"score_type"`
}
