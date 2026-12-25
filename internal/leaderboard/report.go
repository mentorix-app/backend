package leaderboard

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/exercise"
	"mentorix-backend/internal/notification"
)

// MaxReportCommentLen is the longest comment on a report, in characters.
const MaxReportCommentLen = 500

// Valid reports whether r is a known reason.
func (r ReportReason) Valid() bool {
	switch r {
	case ReportReasonInappropriateName, ReportReasonInappropriateAvatar, ReportReasonFakeResult, ReportReasonOther:
		return true
	}
	return false
}

// NormalizeReportComment returns the trimmed comment. It is held to the rules of a note,
// with a shorter limit and no format characters.
func NormalizeReportComment(raw string) (string, error) {
	comment := strings.TrimSpace(raw)
	if !utf8.ValidString(comment) {
		return "", fmt.Errorf("%w: comment is not valid UTF-8", ErrInvalidInput)
	}
	for _, r := range comment {
		if (unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t') || isFormatCharacter(r) {
			return "", fmt.Errorf("%w: comment contains control characters", ErrInvalidInput)
		}
	}
	if utf8.RuneCountInString(comment) > MaxReportCommentLen {
		return "", fmt.Errorf("%w: comment exceeds %d characters", ErrInvalidInput, MaxReportCommentLen)
	}
	return comment, nil
}

// ReportResult records the caller's report on another athlete's result and tells the
// trainer when nothing on the result was open. It returns the caller's open report when
// there is one already, and false.
func (s *Service) ReportResult(
	ctx context.Context, userID, resultID uuid.UUID, req ReportRequest,
) (OwnReport, bool, error) {
	if !req.Reason.Valid() {
		return OwnReport{}, false, fmt.Errorf("%w: unknown reason", ErrInvalidInput)
	}
	comment, err := NormalizeReportComment(req.Comment)
	if err != nil {
		return OwnReport{}, false, err
	}
	req.Comment = comment
	return s.store.report(ctx, userID, resultID, req)
}

// checkReport holds a report to the checks of a reaction.
func checkReport(ctx context.Context, q *sqlc.Queries, userID, resultID uuid.UUID) (reactionTarget, error) {
	target, err := checkReaction(ctx, q, userID, resultID)
	if errors.Is(err, ErrOwnResult) {
		return reactionTarget{}, ErrOwnReport
	}
	return target, err
}

// report runs in a transaction that holds the reporter's and the trainer's user rows (key
// share, in id order) and then the result row, which also makes two equal reports wait for
// each other. The checks run before it, so that a stranger locks nothing, and again under
// the locks.
func (s *Store) report(ctx context.Context, userID, resultID uuid.UUID, req ReportRequest) (OwnReport, bool, error) {
	if _, err := checkReport(ctx, s.q, userID, resultID); err != nil {
		return OwnReport{}, false, err
	}
	trainer, err := s.q.GetLeaderboardResultTrainer(ctx, pgconv.ToPGUUID(resultID))
	if errors.Is(err, pgx.ErrNoRows) {
		return OwnReport{}, false, ErrNotFound
	}
	if err != nil {
		return OwnReport{}, false, fmt.Errorf("load trainer: %w", err)
	}
	trainerID := pgconv.FromPGUUID(trainer)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OwnReport{}, false, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.q.WithTx(tx)
	if err := lockUsers(ctx, q, userID, trainerID); err != nil {
		return OwnReport{}, false, err
	}
	if err := lockResult(ctx, q, resultID); err != nil {
		return OwnReport{}, false, err
	}
	target, err := checkReport(ctx, q, userID, resultID)
	if err != nil {
		return OwnReport{}, false, err
	}
	open, err := q.GetOpenLeaderboardReport(ctx, sqlc.GetOpenLeaderboardReportParams{
		ResultID: pgconv.ToPGUUID(resultID), ReporterUserID: pgconv.ToPGUUID(userID),
	})
	if err == nil {
		return OwnReport{
			ReportID: pgconv.FromPGUUID(open.ID), ResultID: resultID, Reason: ReportReason(open.Reason),
			Comment: open.Comment, CreatedAt: open.CreatedAt.UTC(),
		}, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return OwnReport{}, false, fmt.Errorf("load report: %w", err)
	}
	reported, err := q.HasOpenLeaderboardResultReport(ctx, pgconv.ToPGUUID(resultID))
	if err != nil {
		return OwnReport{}, false, fmt.Errorf("check open reports: %w", err)
	}
	row, err := q.InsertLeaderboardReport(ctx, sqlc.InsertLeaderboardReportParams{
		ResultID: pgconv.ToPGUUID(resultID), ReporterUserID: pgconv.ToPGUUID(userID),
		Reason: string(req.Reason), Comment: req.Comment,
	})
	if err != nil {
		return OwnReport{}, false, fmt.Errorf("write report: %w", err)
	}
	out := OwnReport{
		ReportID: pgconv.FromPGUUID(row.ID), ResultID: resultID, Reason: ReportReason(row.Reason),
		Comment: row.Comment, CreatedAt: row.CreatedAt.UTC(),
	}
	if !reported {
		if err := notification.EnqueueLeaderboardReported(ctx, q, trainerID, notification.LeaderboardReported{
			LeaderboardID: target.leaderboardID, AthleteUserID: target.ownerID, ResultID: resultID, ReportID: out.ReportID,
		}); err != nil {
			return OwnReport{}, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return OwnReport{}, false, fmt.Errorf("commit: %w", err)
	}
	return out, true, nil
}

// ResolveReport closes a report on a result in the trainer's program. A closed one is left
// as it is.
func (s *Service) ResolveReport(ctx context.Context, trainerUserID, reportID uuid.UUID) error {
	load := reportTarget(reportID, &trainerUserID)
	var target moderationTarget
	var open bool
	err := s.store.withModerationLock(ctx, trainerUserID, false, load, func(q *sqlc.Queries, t moderationTarget) error {
		target = t
		var err error
		if open, err = lockReport(ctx, q, reportID); err != nil {
			return err
		}
		return closeReport(ctx, q, trainerUserID, reportID)
	})
	if err != nil {
		return err
	}
	if open {
		s.logModeration(ctx, "trainer resolved a leaderboard report", trainerUserID, target, "report_id", reportID)
	}
	return nil
}

// ParseAdminListParams reads the query of the admin queue. It holds open reports only.
func ParseAdminListParams(status, page, limit string) (AdminListParams, error) {
	if status != "" && status != "open" {
		return AdminListParams{}, fmt.Errorf("%w: invalid status", ErrInvalidInput)
	}
	out := AdminListParams{Page: exercise.DefaultPage, Limit: exercise.DefaultLimit}
	for _, p := range []struct {
		name, raw string
		max       int
		into      *int
	}{{"page", page, exercise.MaxPage, &out.Page}, {"limit", limit, exercise.MaxLimit, &out.Limit}} {
		if p.raw == "" {
			continue
		}
		v, err := strconv.Atoi(p.raw)
		if err != nil || v < 1 || v > p.max {
			return AdminListParams{}, fmt.Errorf("%w: invalid %s", ErrInvalidInput, p.name)
		}
		*p.into = v
	}
	return out, nil
}

// ListReports returns a page of the open reports of all programs that are not deleted,
// oldest first. The route is for admins.
func (s *Service) ListReports(ctx context.Context, p AdminListParams) (AdminReportList, error) {
	total, err := s.store.q.CountOpenLeaderboardReports(ctx)
	if err != nil {
		return AdminReportList{}, fmt.Errorf("count reports: %w", err)
	}
	rows, err := s.store.q.ListOpenLeaderboardReports(ctx, sqlc.ListOpenLeaderboardReportsParams{
		PageLimit: int32(p.Limit), PageOffset: int32((p.Page - 1) * p.Limit),
	})
	if err != nil {
		return AdminReportList{}, fmt.Errorf("list reports: %w", err)
	}
	out := AdminReportList{
		Items: make([]AdminReport, 0, len(rows)),
		Pagination: exercise.Pagination{
			Page: p.Page, Limit: p.Limit, Total: int(total), TotalPages: (int(total) + p.Limit - 1) / p.Limit,
		},
	}
	for _, r := range rows {
		kg, err := loadKg(r.LoadKg)
		if err != nil {
			return AdminReportList{}, err
		}
		athlete := standing{
			UserID: pgconv.FromPGUUID(r.ClientUserID), DisplayName: r.DisplayName,
			AvatarFilePath: r.AvatarFilePath, AvatarEtag: r.AvatarEtag,
		}
		out.Items = append(out.Items, AdminReport{
			ReportID: pgconv.FromPGUUID(r.ID), Reason: ReportReason(r.Reason), Comment: r.Comment,
			CreatedAt: r.CreatedAt.UTC(),
			Reporter:  Person{UserID: pgconv.FromPGUUID(r.ReporterUserID), DisplayName: r.ReporterDisplayName},
			Result: AdminReportResult{
				ResultID: pgconv.FromPGUUID(r.ResultID),
				Score: Score{
					TimeSec: intPtr(r.TimeSec), IsCapped: r.IsCapped, Rounds: intPtr(r.Rounds),
					Reps: intPtr(r.Reps), LoadKg: kg, DistanceM: intPtr(r.DistanceM), Calories: intPtr(r.Calories),
				},
				ScoreType: ScoreType(r.ScoreType), Note: r.Note, Hidden: hidden(r.HiddenAt, r.HiddenReason),
			},
			Athlete: Athlete{
				UserID: athlete.UserID, DisplayName: athlete.DisplayName, AvatarURL: s.avatarURL.of(athlete),
			},
			Leaderboard: AdminReportLeaderboard{LeaderboardID: pgconv.FromPGUUID(r.LeaderboardID), Title: r.Title},
			Program: AdminReportProgram{
				ProgramID: pgconv.FromPGUUID(r.ProgramID), Name: r.ProgramName, NameRu: r.ProgramNameRu,
			},
			Trainer: Person{UserID: pgconv.FromPGUUID(r.TrainerUserID), DisplayName: r.TrainerDisplayName},
		})
	}
	return out, nil
}

// AdminResolveReport acts on a report in one transaction. On a closed report dismiss
// changes nothing and the other actions are ErrReportResolved. The route is for admins.
func (s *Service) AdminResolveReport(
	ctx context.Context, adminUserID, reportID uuid.UUID, req AdminResolveRequest,
) (ResolvedReport, error) {
	var reason string
	switch req.Action {
	case ActionDismiss, ActionRemoveAvatar:
	case ActionHideResult:
		if req.Reason != "" {
			var err error
			if reason, err = NormalizeHideReason(req.Reason); err != nil {
				return ResolvedReport{}, err
			}
		}
	default:
		return ResolvedReport{}, fmt.Errorf("%w: unknown action", ErrInvalidInput)
	}

	var out ResolvedReport
	err := s.store.withModerationLock(ctx, adminUserID, req.Action == ActionHideResult, reportTarget(reportID, nil),
		func(q *sqlc.Queries, t moderationTarget) error {
			open, err := lockReport(ctx, q, reportID)
			if err != nil {
				return err
			}
			out = ResolvedReport{ResultID: t.resultID, AthleteUserID: t.athleteID}
			if !open && req.Action != ActionDismiss {
				return ErrReportResolved
			}
			switch req.Action {
			case ActionHideResult:
				return hideResult(ctx, q, t, adminUserID, reason)
			case ActionRemoveAvatar:
				// Only the uploaded photo: a Telegram photo shows again.
				if err := q.DeleteUserAvatar(ctx, pgconv.ToPGUUID(t.athleteID)); err != nil {
					return fmt.Errorf("remove avatar: %w", err)
				}
			}
			return closeReport(ctx, q, adminUserID, reportID)
		})
	if err != nil {
		return ResolvedReport{}, err
	}
	return out, nil
}

// reportTarget loads the result a report is on, in a program that is not deleted. With a
// trainer, only in that trainer's: a stranger's report and an absent one are both
// ErrNotFound.
func reportTarget(reportID uuid.UUID, trainerUserID *uuid.UUID) loadTarget {
	return func(ctx context.Context, q *sqlc.Queries) (moderationTarget, error) {
		row, err := q.GetLeaderboardReportTarget(ctx, sqlc.GetLeaderboardReportTargetParams{
			ReportID: pgconv.ToPGUUID(reportID), TrainerUserID: optionalUUID(trainerUserID),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return moderationTarget{}, ErrNotFound
		}
		if err != nil {
			return moderationTarget{}, fmt.Errorf("load report: %w", err)
		}
		return moderationTarget{
			resultID:      pgconv.FromPGUUID(row.ResultID),
			leaderboardID: pgconv.FromPGUUID(row.ProgramBlockLeaderboardID),
			athleteID:     pgconv.FromPGUUID(row.ClientUserID),
		}, nil
	}
}

// lockReport locks the report, which the reporter's account deletion may have taken, and
// says whether it is still open.
func lockReport(ctx context.Context, q *sqlc.Queries, reportID uuid.UUID) (bool, error) {
	resolvedAt, err := q.LockLeaderboardReport(ctx, pgconv.ToPGUUID(reportID))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("lock report: %w", err)
	}
	return !resolvedAt.Valid, nil
}

func closeReport(ctx context.Context, q *sqlc.Queries, actorUserID, reportID uuid.UUID) error {
	if err := q.CloseLeaderboardReport(ctx, sqlc.CloseLeaderboardReportParams{
		ID: pgconv.ToPGUUID(reportID), ResolvedBy: pgconv.ToPGUUID(actorUserID),
	}); err != nil {
		return fmt.Errorf("close report: %w", err)
	}
	return nil
}

// openReports are the open reports on the results of some leaderboards.
type openReports struct {
	byResult map[uuid.UUID][]TrainerReport
	perBoard map[uuid.UUID]int
}

// loadOpenReports reads them in one query whatever the number of leaderboards and results.
func loadOpenReports(ctx context.Context, q *sqlc.Queries, leaderboardIDs []uuid.UUID) (openReports, error) {
	out := openReports{byResult: map[uuid.UUID][]TrainerReport{}, perBoard: map[uuid.UUID]int{}}
	if len(leaderboardIDs) == 0 {
		return out, nil
	}
	rows, err := q.ListOpenLeaderboardReportsByBoard(ctx, pgconv.UUIDSlice(leaderboardIDs))
	if err != nil {
		return openReports{}, fmt.Errorf("list open reports: %w", err)
	}
	for _, r := range rows {
		resultID := pgconv.FromPGUUID(r.ResultID)
		out.byResult[resultID] = append(out.byResult[resultID], TrainerReport{
			ReportID: pgconv.FromPGUUID(r.ID), Reason: ReportReason(r.Reason), Comment: r.Comment,
			CreatedAt: r.CreatedAt.UTC(),
			Reporter:  Person{UserID: pgconv.FromPGUUID(r.ReporterUserID), DisplayName: r.ReporterDisplayName},
		})
		out.perBoard[pgconv.FromPGUUID(r.LeaderboardID)]++
	}
	return out, nil
}
