package leaderboard

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/avatar"
	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/notification"
)

// Service is the Arena of the athlete and the trainer. It is safe for concurrent use.
type Service struct {
	store     *Store
	avatarURL avatarFunc
	logger    *slog.Logger
}

// WithLogger sets where the trainer's moderation actions are logged. Without it nothing is
// logged. Call it before the service is used.
func (s *Service) WithLogger(l *slog.Logger) *Service {
	s.logger = l
	return s
}

// NewService signs the photo links with jwtSecret.
func NewService(pool *pgxpool.Pool, jwtSecret string) *Service {
	return &Service{
		store: NewStore(pool),
		avatarURL: func(userID uuid.UUID, filePath, etag string) *string {
			u := avatar.BuildURL(userID, filePath, etag, jwtSecret)
			if u == "" {
				return nil
			}
			return &u
		},
	}
}

// List returns every leaderboard the caller takes part in, of all trainers or of one
// program.
func (s *Service) List(ctx context.Context, userID uuid.UUID, programID *uuid.UUID) (ListResponse, error) {
	found, err := participations(ctx, s.store.q, userID, participationFilter{programID: programID})
	if err != nil {
		return ListResponse{}, err
	}
	ids := make([]uuid.UUID, 0, len(found))
	for _, p := range found {
		ids = append(ids, p.LeaderboardID)
	}
	rows, err := standings(ctx, s.store.q, userID, ids)
	if err != nil {
		return ListResponse{}, err
	}
	items := make([]ListItem, 0, len(found))
	for _, p := range found {
		// The two reads are apart: the caller may have stopped taking part in between.
		if _, ok := find(rows[p.LeaderboardID], userID); !ok {
			continue
		}
		items = append(items, buildListItem(p, rows[p.LeaderboardID], userID, s.avatarURL))
	}
	sortListItems(items)
	return ListResponse{Items: items}, nil
}

// Get returns the ranking of one leaderboard, locked while the caller has no result.
func (s *Service) Get(ctx context.Context, userID, leaderboardID uuid.UUID) (Ranking, error) {
	p, err := participant(ctx, s.store.q, userID, leaderboardID)
	if err != nil {
		return Ranking{}, err
	}
	rows, err := standings(ctx, s.store.q, userID, []uuid.UUID{leaderboardID})
	if err != nil {
		return Ranking{}, err
	}
	if _, ok := find(rows[leaderboardID], userID); !ok {
		return Ranking{}, ErrNotFound
	}
	out := buildRanking(p, rows[leaderboardID], userID, s.avatarURL)
	if out.Block.Exercises, err = blockExercises(ctx, s.store.q, p.BlockID); err != nil {
		return Ranking{}, err
	}
	return out, nil
}

// PutResult enters or changes the caller's result and returns the ranking with the place
// they had before.
func (s *Service) PutResult(ctx context.Context, userID, leaderboardID uuid.UUID, req ResultRequest) (ResultResponse, error) {
	note, err := NormalizeNote(req.Note)
	if err != nil {
		return ResultResponse{}, err
	}
	req.Note = note

	var previousRank *int
	err = s.store.withResultLock(ctx, userID, leaderboardID, func(q *sqlc.Queries, p participation) error {
		rows, err := standings(ctx, q, userID, []uuid.UUID{leaderboardID})
		if err != nil {
			return err
		}
		me, ok := find(rows[leaderboardID], userID)
		if !ok {
			return ErrNotFound
		}
		previousRank = me.place()
		write, err := planWrite(p, me.Result, req)
		if err != nil || !write {
			return err
		}
		if err := upsertResult(ctx, q, userID, p, req); err != nil {
			return err
		}
		if err := q.MarkHiddenResultEdited(ctx, sqlc.MarkHiddenResultEditedParams{
			LeaderboardID: pgconv.ToPGUUID(leaderboardID), ClientUserID: pgconv.ToPGUUID(userID),
		}); err != nil {
			return fmt.Errorf("mark hidden result edited: %w", err)
		}
		return notifyOvertaken(ctx, q, userID, leaderboardID, rows[leaderboardID])
	})
	if err != nil {
		return ResultResponse{}, err
	}
	// Built after the commit, so that waiting athletes do not queue behind these reads.
	// A caller who has stopped taking part meanwhile gets ErrNotFound like anyone else
	// who takes no part; the result stays stored.
	ranking, err := s.Get(ctx, userID, leaderboardID)
	if err != nil {
		return ResultResponse{}, err
	}
	return ResultResponse{Ranking: ranking, PreviousRank: previousRank}, nil
}

// DeleteResult removes the caller's own result. An athlete may always do that, also after
// a switch-off or after leaving the program, so nothing is checked and the answer is the
// same for any leaderboard. It takes no leaderboard lock: a type change that runs at the
// same time still counts the row until this commits and is refused, never let through.
func (s *Service) DeleteResult(ctx context.Context, userID, leaderboardID uuid.UUID) error {
	if err := s.store.q.DeleteLeaderboardResult(ctx, sqlc.DeleteLeaderboardResultParams{
		ProgramBlockLeaderboardID: pgconv.ToPGUUID(leaderboardID),
		ClientUserID:              pgconv.ToPGUUID(userID),
	}); err != nil {
		return fmt.Errorf("delete result: %w", err)
	}
	return nil
}

// notifyOvertaken writes, in the transaction of a result write, the notifications for those
// it moved down. before is the standings read ahead of the write, under the same lock.
func notifyOvertaken(ctx context.Context, q *sqlc.Queries, writer, leaderboardID uuid.UUID, before []standing) error {
	after, err := standings(ctx, q, writer, []uuid.UUID{leaderboardID})
	if err != nil {
		return err
	}
	passed := overtaken(before, after[leaderboardID], writer)
	if len(passed) == 0 {
		return nil
	}
	return notification.EnqueueLeaderboardOvertaken(ctx, q, passed,
		notification.LeaderboardOvertaken{LeaderboardID: leaderboardID, ByUserID: writer})
}
