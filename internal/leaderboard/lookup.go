package leaderboard

import (
	"context"

	"github.com/google/uuid"
)

// The reads other features show: the client program, the trainer list and the completion
// calendar. All take participants from the same place as the Arena itself.

// ClientBlocks returns the leaderboards of the client's program from one trainer, keyed
// by block_key.
func (s *Store) ClientBlocks(ctx context.Context, clientUserID, trainerID uuid.UUID) (map[uuid.UUID]BlockRef, error) {
	found, err := participations(ctx, s.q, clientUserID, participationFilter{trainerID: &trainerID})
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]BlockRef, len(found))
	for _, p := range found {
		out[p.BlockKey] = BlockRef{LeaderboardID: p.LeaderboardID, Title: p.Title, ScoreType: p.ScoreType}
	}
	return out, nil
}

// LeaderboardDays returns the days, across all trainers, that have a leaderboard the
// client takes part in.
func (s *Store) LeaderboardDays(ctx context.Context, clientUserID uuid.UUID) (map[TrainerDay]bool, error) {
	found, err := participations(ctx, s.q, clientUserID, participationFilter{})
	if err != nil {
		return nil, err
	}
	out := make(map[TrainerDay]bool, len(found))
	for _, p := range found {
		out[TrainerDay{TrainerID: p.TrainerID, DayKey: p.DayKey}] = true
	}
	return out, nil
}

// DayResults returns the client's own results in the leaderboards of the days, in block
// order. It takes two queries whatever the number of days.
func (s *Store) DayResults(ctx context.Context, clientUserID uuid.UUID, days []TrainerDay) (map[TrainerDay][]DayResult, error) {
	out := map[TrainerDay][]DayResult{}
	if len(days) == 0 {
		return out, nil
	}
	wanted := make(map[TrainerDay]bool, len(days))
	for _, d := range days {
		wanted[d] = true
	}
	found, err := participations(ctx, s.q, clientUserID, participationFilter{})
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, p := range found {
		if wanted[TrainerDay{TrainerID: p.TrainerID, DayKey: p.DayKey}] {
			ids = append(ids, p.LeaderboardID)
		}
	}
	rows, err := standings(ctx, s.q, clientUserID, ids)
	if err != nil {
		return nil, err
	}
	for _, p := range found {
		me, ok := find(rows[p.LeaderboardID], clientUserID)
		if !ok || me.Result == nil {
			continue
		}
		key := TrainerDay{TrainerID: p.TrainerID, DayKey: p.DayKey}
		rank := me.Rank
		out[key] = append(out[key], DayResult{
			LeaderboardID: p.LeaderboardID, Title: p.Title, ScoreType: p.ScoreType, Score: me.Result.Score,
			Rank: &rank, ParticipantsCount: len(rows[p.LeaderboardID]), SubmittedAt: me.Result.SubmittedAt,
		})
	}
	return out, nil
}
