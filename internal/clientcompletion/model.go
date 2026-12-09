// Package clientcompletion serves a signed-in client the workout completions of all their
// trainers, for the calendar of the app. Every query is scoped by the user id from the
// token, and only trainers whose link to the client is active are visible.
package clientcompletion

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

var (
	// ErrValidation marks a request the caller must correct; the handler answers it with 400.
	ErrValidation = errors.New("validation failed")
	// ErrNotFound means the completion is not the caller's, does not exist, or its trainer
	// link is not active.
	ErrNotFound = errors.New("completion not found")
)

// MaxRangeDays is the longest from..to window one list call may ask for.
const MaxRangeDays = 93

// TrainerComment is the trainer's reply to a completion.
type TrainerComment struct {
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

// LeaderboardResult is the client's result in an Arena leaderboard of the completed day.
// The Arena does not exist yet, so the list is always empty; the type fixes the contract.
type LeaderboardResult struct {
	LeaderboardID     uuid.UUID       `json:"leaderboard_id"`
	Title             string          `json:"title"`
	ScoreType         string          `json:"score_type"`
	Score             json.RawMessage `json:"score"`
	Rank              *int            `json:"rank"`
	ParticipantsCount int             `json:"participants_count"`
	SubmittedAt       time.Time       `json:"submitted_at"`
}

// Item is one marked day. The program fields come from the snapshot stored with the mark,
// not from the current program. ProgramID is null once the program is deleted.
type Item struct {
	CompletionID       uuid.UUID           `json:"completion_id"`
	CompletedAt        time.Time           `json:"completed_at"`
	TrainerID          uuid.UUID           `json:"trainer_id"`
	TrainerDisplayName string              `json:"trainer_display_name"`
	ProgramID          *uuid.UUID          `json:"program_id"`
	ProgramName        string              `json:"program_name"`
	ProgramNameRu      string              `json:"program_name_ru"`
	WeekNumber         int                 `json:"week_number"`
	DayNumber          int                 `json:"day_number"`
	DayKey             uuid.UUID           `json:"day_key"`
	ResultText         string              `json:"result_text"`
	TrainerComment     *TrainerComment     `json:"trainer_comment"`
	IsCurrentCycle     bool                `json:"is_current_cycle"`
	LeaderboardResults []LeaderboardResult `json:"leaderboard_results"`
}

// ListResponse is the body of GET /client/completions, newest first.
type ListResponse struct {
	Items []Item `json:"items"`
}
