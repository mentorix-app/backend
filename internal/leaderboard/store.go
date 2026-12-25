package leaderboard

import (
	"context"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/exercise"
)

// Store reads and writes leaderboards. It is safe for concurrent use.
type Store struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, q: sqlc.New(pool)}
}

// participationFilter narrows the participations of a client; a nil field does not.
type participationFilter struct {
	leaderboardID, programID, trainerID *uuid.UUID
}

func optionalUUID(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}
	return pgconv.ToPGUUID(*id)
}

func intPtr(v *int32) *int {
	if v == nil {
		return nil
	}
	n := int(*v)
	return &n
}

func participations(ctx context.Context, q *sqlc.Queries, clientUserID uuid.UUID, f participationFilter) ([]participation, error) {
	rows, err := q.ListClientParticipations(ctx, sqlc.ListClientParticipationsParams{
		ClientUserID:  pgconv.ToPGUUID(clientUserID),
		LeaderboardID: optionalUUID(f.leaderboardID),
		ProgramID:     optionalUUID(f.programID),
		TrainerID:     optionalUUID(f.trainerID),
	})
	if err != nil {
		return nil, fmt.Errorf("list participations: %w", err)
	}
	out := make([]participation, 0, len(rows))
	for _, r := range rows {
		out = append(out, participation{
			LeaderboardID: pgconv.FromPGUUID(r.LeaderboardID), BlockKey: pgconv.FromPGUUID(r.BlockKey),
			Title: r.Title, ScoreType: ScoreType(r.ScoreType),
			TrainerID: pgconv.FromPGUUID(r.TrainerID), TrainerDisplayName: r.TrainerDisplayName,
			ProgramID: pgconv.FromPGUUID(r.ProgramID), ProgramVersionID: pgconv.FromPGUUID(r.ProgramVersionID),
			ProgramName: r.ProgramName, ProgramNameRu: r.ProgramNameRu,
			WeekNumber: int(r.WeekNumber), DayNumber: int(r.DayNumber), DayKey: pgconv.FromPGUUID(r.DayKey),
			BlockID: pgconv.FromPGUUID(r.BlockID), BlockType: r.BlockType, Instruction: r.Instruction,
			Rounds: intPtr(r.Rounds), DurationSec: intPtr(r.DurationSec), TimeCapSec: intPtr(r.TimeCapSec),
			WorkSec: intPtr(r.WorkSec), RestSec: intPtr(r.RestSec),
		})
	}
	return out, nil
}

// participant returns the one leaderboard of the caller, ErrNotFound otherwise.
func participant(ctx context.Context, q *sqlc.Queries, clientUserID, leaderboardID uuid.UUID) (participation, error) {
	found, err := participations(ctx, q, clientUserID, participationFilter{leaderboardID: &leaderboardID})
	if err != nil {
		return participation{}, err
	}
	if len(found) == 0 {
		return participation{}, ErrNotFound
	}
	return found[0], nil
}

func loadKg(n pgtype.Numeric) (*float64, error) {
	if !n.Valid {
		return nil, nil
	}
	v, err := n.Float64Value()
	if err != nil {
		return nil, fmt.Errorf("read load_kg: %w", err)
	}
	return &v.Float64, nil
}

func numeric(v float64) (pgtype.Numeric, error) {
	var n pgtype.Numeric
	if err := n.Scan(strconv.FormatFloat(v, 'f', 2, 64)); err != nil {
		return pgtype.Numeric{}, fmt.Errorf("to numeric: %w", err)
	}
	return n, nil
}

// hidden reads the columns of a hide joined to a result, nil when there is none.
func hidden(at pgtype.Timestamptz, reason *string) *Hidden {
	if !at.Valid || reason == nil {
		return nil
	}
	return &Hidden{HiddenAt: at.Time.UTC(), Reason: *reason}
}

// standings returns, per leaderboard, every participant with their result, in ranking
// order. One query whatever the number of leaderboards. viewer is who ReactedByMe is about,
// uuid.Nil for nobody.
func standings(ctx context.Context, q *sqlc.Queries, viewer uuid.UUID, leaderboardIDs []uuid.UUID) (map[uuid.UUID][]standing, error) {
	out := make(map[uuid.UUID][]standing, len(leaderboardIDs))
	if len(leaderboardIDs) == 0 {
		return out, nil
	}
	ids := make([]pgtype.UUID, 0, len(leaderboardIDs))
	for _, id := range leaderboardIDs {
		ids = append(ids, pgconv.ToPGUUID(id))
	}
	rows, err := q.ListLeaderboardStandings(ctx, sqlc.ListLeaderboardStandingsParams{
		ViewerUserID: pgconv.ToPGUUID(viewer), LeaderboardIds: ids,
	})
	if err != nil {
		return nil, fmt.Errorf("list standings: %w", err)
	}
	for _, r := range rows {
		s := standing{
			UserID: pgconv.FromPGUUID(r.ClientUserID), DisplayName: r.DisplayName,
			AvatarFilePath: r.AvatarFilePath, AvatarEtag: r.AvatarEtag,
		}
		if r.ResultID.Valid {
			kg, err := loadKg(r.LoadKg)
			if err != nil {
				return nil, err
			}
			s.Rank = int(r.Place)
			s.Result = &storedResult{
				ID: pgconv.FromPGUUID(r.ResultID),
				Score: Score{
					TimeSec: intPtr(r.TimeSec), IsCapped: r.IsCapped != nil && *r.IsCapped,
					Rounds: intPtr(r.Rounds), Reps: intPtr(r.Reps), LoadKg: kg,
					DistanceM: intPtr(r.DistanceM), Calories: intPtr(r.Calories),
				},
				VersionNumber: intPtr(r.VersionNumber),
				SubmittedAt:   r.SubmittedAt.Time.UTC(),
				ModifiedAt:    r.ModifiedAt.Time.UTC(),

				ReactionsCount: int(r.ReactionsCount),
				ReactedByMe:    r.ReactedByMe,
				Hidden:         hidden(r.HiddenAt, r.HiddenReason),

				EditedAfterHidden: r.EditedAfterHidden != nil && *r.EditedAfterHidden,
			}
			if r.Note != nil {
				s.Result.Note = *r.Note
			}
		}
		id := pgconv.FromPGUUID(r.LeaderboardID)
		out[id] = append(out[id], s)
	}
	return out, nil
}

func blockExercises(ctx context.Context, q *sqlc.Queries, blockID uuid.UUID) ([]BlockExercise, error) {
	rows, err := q.ListLeaderboardBlockExercises(ctx, pgconv.ToPGUUID(blockID))
	if err != nil {
		return nil, fmt.Errorf("list block exercises: %w", err)
	}
	out := make([]BlockExercise, 0, len(rows))
	for _, r := range rows {
		out = append(out, BlockExercise{
			ID: pgconv.FromPGUUID(r.ID), ExerciseID: pgconv.FromPGUUID(r.ExerciseID),
			ExerciseName: r.ExerciseName, ExerciseNameRu: r.ExerciseNameRu, SortOrder: int(r.SortOrder),
			Sets: r.Sets, Reps: r.Reps, Instruction: r.Instruction, CreatedAt: r.CreatedAt.UTC(),
			VideoURL: exercise.SafeMediaURL(r.VideoUrl), PreviewImageURL: exercise.SafeMediaURL(r.PreviewImageUrl),
			Description: r.Description, DescriptionRu: r.DescriptionRu,
		})
	}
	return out, nil
}
