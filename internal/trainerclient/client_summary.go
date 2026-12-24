package trainerclient

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/workoutcompletion"
)

// ClientTrainerNextDay is the first training day the client has not marked yet.
type ClientTrainerNextDay struct {
	WeekNumber int       `json:"week_number"`
	DayNumber  int       `json:"day_number"`
	DayKey     uuid.UUID `json:"day_key"`
}

// ClientTrainerProgramSummary is where the client stands in the program one trainer
// assigned. It counts the days the client sees: blocks limited to other clients are
// gone, and a day without exercises is a rest day (program.IsTrainingDay), as in
// GET /client/trainers/{trainer_id}/program. Only the current completion cycle counts.
type ClientTrainerProgramSummary struct {
	ProgramID         uuid.UUID `json:"program_id"`
	Name              string    `json:"name"`
	NameRu            string    `json:"name_ru"`
	TotalTrainingDays int       `json:"total_training_days"`
	CompletedDays     int       `json:"completed_days"`
	// NextDay is null when every training day is done or the program has none.
	NextDay *ClientTrainerNextDay `json:"next_day"`
	// LastCompletedAt is the latest mark of the current cycle, null when there is none.
	LastCompletedAt *time.Time `json:"last_completed_at"`
	// HasLeaderboardNext is true when a block of the next day has a leaderboard that is on.
	HasLeaderboardNext bool `json:"has_leaderboard_next"`
}

// leaderboardReader is what the client views read of the Arena.
type leaderboardReader interface {
	ClientBlocks(ctx context.Context, clientUserID, trainerID uuid.UUID) (map[uuid.UUID]leaderboard.BlockRef, error)
	LeaderboardDays(ctx context.Context, clientUserID uuid.UUID) (map[leaderboard.TrainerDay]bool, error)
}

// markLeaderboardNext sets HasLeaderboardNext with one read for all trainers, and none
// when no trainer has a next day.
func (s *Service) markLeaderboardNext(ctx context.Context, clientUserID uuid.UUID, trainers []ClientTrainer) error {
	hasNext := func(t ClientTrainer) bool { return t.ProgramSummary != nil && t.ProgramSummary.NextDay != nil }
	if s.boards == nil || !slices.ContainsFunc(trainers, hasNext) {
		return nil
	}
	days, err := s.boards.LeaderboardDays(ctx, clientUserID)
	if err != nil {
		return err
	}
	for _, t := range trainers {
		if hasNext(t) {
			t.ProgramSummary.HasLeaderboardNext = days[leaderboard.TrainerDay{TrainerID: t.TrainerID, DayKey: t.ProgramSummary.NextDay.DayKey}]
		}
	}
	return nil
}

// newClientTrainerProgramSummary summarizes the version the client sees. d must be
// filtered for the client already; cycle is the marks of the current cycle.
func newClientTrainerProgramSummary(programID uuid.UUID, d program.Detail, cycle []workoutcompletion.CycleCompletion) ClientTrainerProgramSummary {
	marked := make(map[uuid.UUID]struct{}, len(cycle))
	var last *time.Time
	for _, c := range cycle {
		marked[c.DayKey] = struct{}{}
		if last == nil || c.CompletedAt.After(*last) {
			at := c.CompletedAt.UTC()
			last = &at
		}
	}

	summary := ClientTrainerProgramSummary{ProgramID: programID, Name: d.Name, NameRu: d.NameRu, LastCompletedAt: last}
	for _, week := range d.Weeks {
		for _, day := range week.Days {
			if !program.IsTrainingDay(day) {
				continue
			}
			summary.TotalTrainingDays++
			if _, ok := marked[day.DayKey]; ok {
				summary.CompletedDays++
			} else if summary.NextDay == nil {
				summary.NextDay = &ClientTrainerNextDay{WeekNumber: week.WeekNumber, DayNumber: day.DayNumber, DayKey: day.DayKey}
			}
		}
	}
	return summary
}

// clientProgramSummary reads the program view the app endpoint uses (link check,
// current assignment, blocks filtered for the client) and the marks of the current
// cycle. It is nil while the trainer has assigned nothing.
func (s *Service) clientProgramSummary(ctx context.Context, clientUserID, trainerID uuid.UUID) (*ClientTrainerProgramSummary, error) {
	_, assignment, detail, err := s.appProgramView(ctx, clientUserID, trainerID)
	if err != nil {
		return nil, err
	}
	if assignment == nil {
		return nil, nil
	}
	cycle, err := s.completions.CycleCompletions(ctx, assignment.CompletionCycleID)
	if err != nil {
		return nil, err
	}
	summary := newClientTrainerProgramSummary(assignment.ProgramID, detail, cycle)
	return &summary, nil
}
