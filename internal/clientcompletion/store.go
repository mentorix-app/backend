package clientcompletion

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/leaderboard"
)

type Store struct {
	q      *sqlc.Queries
	boards *leaderboard.Store
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{q: sqlc.New(pool), boards: leaderboard.NewStore(pool)}
}

// row is the shared shape of the list and the single-row query.
type row struct {
	id                 pgtype.UUID
	completedAt        time.Time
	trainerID          pgtype.UUID
	trainerDisplayName string
	programID          pgtype.UUID
	programName        string
	programNameRu      string
	weekNumber         int32
	dayNumber          int32
	dayKey             pgtype.UUID
	resultText         string
	commentText        *string
	commentCreatedAt   pgtype.Timestamptz
	isCurrentCycle     bool
}

func (r row) item() Item {
	it := Item{
		CompletionID:       pgconv.FromPGUUID(r.id),
		CompletedAt:        r.completedAt.UTC(),
		TrainerID:          pgconv.FromPGUUID(r.trainerID),
		TrainerDisplayName: r.trainerDisplayName,
		ProgramName:        r.programName,
		ProgramNameRu:      r.programNameRu,
		WeekNumber:         int(r.weekNumber),
		DayNumber:          int(r.dayNumber),
		DayKey:             pgconv.FromPGUUID(r.dayKey),
		ResultText:         r.resultText,
		IsCurrentCycle:     r.isCurrentCycle,
		LeaderboardResults: []LeaderboardResult{},
	}
	if r.programID.Valid {
		id := pgconv.FromPGUUID(r.programID)
		it.ProgramID = &id
	}
	if r.commentText != nil && r.commentCreatedAt.Valid {
		it.TrainerComment = &TrainerComment{Text: *r.commentText, CreatedAt: r.commentCreatedAt.Time.UTC()}
	}
	return it
}

func (s *Store) List(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]Item, error) {
	rows, err := s.q.ListClientOwnCompletions(ctx, sqlc.ListClientOwnCompletionsParams{
		ClientUserID: pgconv.ToPGUUID(userID),
		FromAt:       from,
		ToAt:         to,
	})
	if err != nil {
		return nil, fmt.Errorf("list client completions: %w", err)
	}
	items := make([]Item, 0, len(rows))
	for _, r := range rows {
		items = append(items, row{
			id: r.ID, completedAt: r.CompletedAt, trainerID: r.TrainerID, trainerDisplayName: r.TrainerDisplayName,
			programID: r.ProgramID, programName: r.ProgramName, programNameRu: r.ProgramNameRu,
			weekNumber: r.WeekNumber, dayNumber: r.DayNumber, dayKey: r.DayKey, resultText: r.ResultText,
			commentText: r.TrainerCommentText, commentCreatedAt: r.TrainerCommentCreatedAt, isCurrentCycle: r.IsCurrentCycle,
		}.item())
	}
	if err := s.addLeaderboardResults(ctx, userID, items); err != nil {
		return nil, err
	}
	return items, nil
}

// addLeaderboardResults fills the Arena results of the items, with the same number of
// queries whatever their number.
func (s *Store) addLeaderboardResults(ctx context.Context, userID uuid.UUID, items []Item) error {
	days := make([]leaderboard.TrainerDay, 0, len(items))
	for _, it := range items {
		days = append(days, leaderboard.TrainerDay{TrainerID: it.TrainerID, DayKey: it.DayKey})
	}
	results, err := s.boards.DayResults(ctx, userID, days)
	if err != nil {
		return fmt.Errorf("leaderboard results: %w", err)
	}
	for i, day := range days {
		if found := results[day]; found != nil {
			items[i].LeaderboardResults = found
		}
	}
	return nil
}

func (s *Store) Get(ctx context.Context, userID, completionID uuid.UUID) (Item, error) {
	r, err := s.q.GetClientOwnCompletion(ctx, sqlc.GetClientOwnCompletionParams{
		ClientUserID: pgconv.ToPGUUID(userID),
		CompletionID: pgconv.ToPGUUID(completionID),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	if err != nil {
		return Item{}, fmt.Errorf("get client completion: %w", err)
	}
	items := []Item{row{
		id: r.ID, completedAt: r.CompletedAt, trainerID: r.TrainerID, trainerDisplayName: r.TrainerDisplayName,
		programID: r.ProgramID, programName: r.ProgramName, programNameRu: r.ProgramNameRu,
		weekNumber: r.WeekNumber, dayNumber: r.DayNumber, dayKey: r.DayKey, resultText: r.ResultText,
		commentText: r.TrainerCommentText, commentCreatedAt: r.TrainerCommentCreatedAt, isCurrentCycle: r.IsCurrentCycle,
	}.item()}
	if err := s.addLeaderboardResults(ctx, userID, items); err != nil {
		return Item{}, err
	}
	return items[0], nil
}
