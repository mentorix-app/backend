package leaderboard

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

// trainerBoards returns the leaderboards of a program of the trainer's own, with the
// standings of each. leaderboardID narrows it to one, which is returned even when the
// list would leave it out.
func (s *Service) trainerBoards(
	ctx context.Context, trainerUserID, programID uuid.UUID, leaderboardID *uuid.UUID,
) ([]TrainerListItem, map[uuid.UUID][]standing, openReports, error) {
	var none openReports
	owns, err := s.store.q.TrainerOwnsProgram(ctx, sqlc.TrainerOwnsProgramParams{
		ID:        pgconv.ToPGUUID(programID),
		CreatedBy: pgconv.ToPGUUID(trainerUserID),
	})
	if err != nil {
		return nil, nil, none, fmt.Errorf("check program owner: %w", err)
	}
	if !owns {
		return nil, nil, none, ErrProgramNotFound
	}
	boards, err := s.store.q.ListTrainerLeaderboards(ctx, sqlc.ListTrainerLeaderboardsParams{
		ProgramID:     pgconv.ToPGUUID(programID),
		LeaderboardID: optionalUUID(leaderboardID),
	})
	if err != nil {
		return nil, nil, none, fmt.Errorf("list leaderboards: %w", err)
	}
	ids := make([]uuid.UUID, 0, len(boards))
	for _, b := range boards {
		ids = append(ids, pgconv.FromPGUUID(b.ID))
	}
	rows, err := standings(ctx, s.store.q, uuid.Nil, ids)
	if err != nil {
		return nil, nil, none, err
	}
	reports, err := loadOpenReports(ctx, s.store.q, ids)
	if err != nil {
		return nil, nil, none, err
	}
	items := make([]TrainerListItem, 0, len(boards))
	for _, b := range boards {
		id := pgconv.FromPGUUID(b.ID)
		item := TrainerListItem{
			LeaderboardID: id, Title: b.Title, ScoreType: ScoreType(b.ScoreType), Enabled: b.Enabled,
			ParticipantsCount: len(rows[id]), SubmittedCount: len(ranked(rows[id])),
			LastResultAt: lastResultAt(rows[id]), HiddenCount: hiddenCount(rows[id]),
			OpenReportsCount: reports.perBoard[id],
		}
		if b.BlockType != "" {
			blockType, week, day := b.BlockType, int(b.WeekNumber), int(b.DayNumber)
			item.BlockType, item.WeekNumber, item.DayNumber = &blockType, &week, &day
		}
		items = append(items, item)
	}
	return items, rows, reports, nil
}

// hiddenCount counts the participants whose result is hidden.
func hiddenCount(rows []standing) int {
	n := 0
	for _, s := range rows {
		if s.Result != nil && s.Result.Hidden != nil {
			n++
		}
	}
	return n
}

// TrainerList returns the leaderboards of a program. A switched off one is listed only
// when it has a result.
func (s *Service) TrainerList(ctx context.Context, trainerUserID, programID uuid.UUID) (TrainerListResponse, error) {
	items, _, _, err := s.trainerBoards(ctx, trainerUserID, programID, nil)
	if err != nil {
		return TrainerListResponse{}, err
	}
	return TrainerListResponse{Items: items}, nil
}

// TrainerRanking returns every result of one leaderboard, those of former participants
// included, and who has not entered one.
func (s *Service) TrainerRanking(ctx context.Context, trainerUserID, programID, leaderboardID uuid.UUID) (TrainerRanking, error) {
	items, rows, reports, err := s.trainerBoards(ctx, trainerUserID, programID, &leaderboardID)
	if err != nil {
		return TrainerRanking{}, err
	}
	if len(items) == 0 {
		return TrainerRanking{}, ErrNotFound
	}
	out := TrainerRanking{TrainerListItem: items[0], Entries: []TrainerEntry{}, NotSubmitted: []Athlete{}}

	participantIDs := []pgtype.UUID{}
	for _, p := range rows[leaderboardID] {
		participantIDs = append(participantIDs, pgconv.ToPGUUID(p.UserID))
		if p.Result == nil {
			out.NotSubmitted = append(out.NotSubmitted, Athlete{
				UserID: p.UserID, DisplayName: p.DisplayName, AvatarURL: s.avatarURL.of(p),
			})
			continue
		}
		out.Entries = append(out.Entries, s.trainerEntry(p, true, reports))
	}

	former, err := s.store.q.ListFormerLeaderboardResults(ctx, sqlc.ListFormerLeaderboardResultsParams{
		LeaderboardID:  pgconv.ToPGUUID(leaderboardID),
		ParticipantIds: participantIDs,
	})
	if err != nil {
		return TrainerRanking{}, fmt.Errorf("list former results: %w", err)
	}
	for _, r := range former {
		kg, err := loadKg(r.LoadKg)
		if err != nil {
			return TrainerRanking{}, err
		}
		out.Entries = append(out.Entries, s.trainerEntry(standing{
			UserID: pgconv.FromPGUUID(r.ClientUserID), DisplayName: r.DisplayName,
			AvatarFilePath: r.AvatarFilePath, AvatarEtag: r.AvatarEtag,
			Result: &storedResult{
				ID: pgconv.FromPGUUID(r.ResultID),
				Score: Score{
					TimeSec: intPtr(r.TimeSec), IsCapped: r.IsCapped, Rounds: intPtr(r.Rounds),
					Reps: intPtr(r.Reps), LoadKg: kg, DistanceM: intPtr(r.DistanceM), Calories: intPtr(r.Calories),
				},
				Note: r.Note, VersionNumber: intPtr(r.VersionNumber),
				SubmittedAt: r.SubmittedAt.UTC(), ModifiedAt: r.ModifiedAt.UTC(),
				ReactionsCount: int(r.ReactionsCount),
				Hidden:         hidden(r.HiddenAt, r.HiddenReason),

				EditedAfterHidden: r.EditedAfterHidden != nil && *r.EditedAfterHidden,
			},
		}, false, reports))
	}

	outdated, err := s.store.q.CountLeaderboardOutdatedAssignments(ctx, pgconv.ToPGUUID(leaderboardID))
	if err != nil {
		return TrainerRanking{}, fmt.Errorf("count outdated assignments: %w", err)
	}
	out.OutdatedCount = int(outdated)
	return out, nil
}

// trainerEntry is one result row. A former participant and a hidden result have no place.
func (s *Service) trainerEntry(p standing, participant bool, reports openReports) TrainerEntry {
	r := p.Result
	var rank *int
	if participant {
		rank = p.place()
	}
	open := reports.byResult[r.ID]
	if open == nil {
		open = []TrainerReport{}
	}
	return TrainerEntry{
		Rank: rank, ResultID: r.ID, UserID: p.UserID, DisplayName: p.DisplayName, AvatarURL: s.avatarURL.of(p),
		Score: r.Score, Note: r.Note, SubmittedAt: r.SubmittedAt, ModifiedAt: r.ModifiedAt,
		VersionNumber: r.VersionNumber, IsParticipant: participant, ReactionsCount: r.ReactionsCount,
		Hidden: r.Hidden, EditedAfterHidden: r.EditedAfterHidden,
		OpenReportsCount: len(open), Reports: open,
	}
}
