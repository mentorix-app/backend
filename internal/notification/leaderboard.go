package notification

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/telegramnotify"
)

// minReactionsWait keeps a message claimed just before its end from being claimed again
// at once, over and over.
const minReactionsWait = time.Second

// fireWindow is the reactions one message is about: those on the result of the owner
// created from since up to, not including, until.
type fireWindow struct {
	resultID, ownerID uuid.UUID
	since, until      time.Time
}

// newFires is what a fireWindow holds. early is how long the database clock still has
// until the end of the window; the names are read only once it is zero.
type newFires struct {
	early time.Duration
	names []string // one per reaction, the athlete to name first
}

// dbStore is the worker's store: the queries, and the reads that need a transaction.
type dbStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

// NewFires counts under a share lock on the result, which waits for a reaction that is
// being written. The database clock dates the reactions, so it also says whether the
// window is over: after that no reaction can be dated inside it. The lock ends before
// anything is sent.
func (s dbStore) NewFires(ctx context.Context, window fireWindow) (newFires, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return newFires{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := s.WithTx(tx)
	_, err = q.LockLeaderboardResultForNotice(ctx, sqlc.LockLeaderboardResultForNoticeParams{
		ResultID: pgconv.ToPGUUID(window.resultID), OwnerUserID: pgconv.ToPGUUID(window.ownerID),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return newFires{}, nil
	}
	if err != nil {
		return newFires{}, fmt.Errorf("lock result: %w", err)
	}
	now, err := q.GetClockTimestamp(ctx)
	if err != nil {
		return newFires{}, fmt.Errorf("read clock: %w", err)
	}
	if now.Before(window.until) {
		return newFires{early: window.until.Sub(now)}, nil
	}
	names, err := q.ListLeaderboardNoticeReactors(ctx, sqlc.ListLeaderboardNoticeReactorsParams{
		ResultID: pgconv.ToPGUUID(window.resultID), Since: window.since, Until: window.until,
	})
	if err != nil {
		return newFires{}, fmt.Errorf("list reactors: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return newFires{}, fmt.Errorf("commit: %w", err)
	}
	return newFires{names: names}, nil
}

func (w *Worker) newLeaderboardNotice(row sqlc.ClaimNotificationRow) (notice, error) {
	var ev LeaderboardNew
	if err := decode(row.Payload, &ev); err != nil {
		return notice{}, err
	}
	return notice{
		wanted: func(s sqlc.GetNotificationSettingsRow) bool { return s.LeaderboardNew },
		content: func(ctx context.Context) (content, error) {
			title, err := w.leaderboardTitle(ctx, row.UserID, ev.LeaderboardID)
			if err != nil {
				return content{}, err
			}
			return w.leaderboardContent(ev.LeaderboardID, func(english bool) string {
				if english {
					return "🏆 New workout: " + title
				}
				return "🏆 Новый комплекс: " + title
			}), nil
		},
	}, nil
}

func (w *Worker) overtakenNotice(row sqlc.ClaimNotificationRow) (notice, error) {
	var ev LeaderboardOvertaken
	if err := decode(row.Payload, &ev); err != nil {
		return notice{}, err
	}
	return notice{
		wanted: func(s sqlc.GetNotificationSettingsRow) bool { return s.LeaderboardOvertaken },
		content: func(ctx context.Context) (content, error) {
			title, err := w.leaderboardTitle(ctx, row.UserID, ev.LeaderboardID)
			if err != nil {
				return content{}, err
			}
			rows, err := w.store.ListLeaderboardNoticeStandings(ctx, sqlc.ListLeaderboardNoticeStandingsParams{
				LeaderboardID: pgconv.ToPGUUID(ev.LeaderboardID),
				UserIds:       []pgtype.UUID{row.UserID, pgconv.ToPGUUID(ev.ByUserID)},
			})
			if err != nil {
				return content{}, fmt.Errorf("leaderboard standings: %w", err)
			}
			withResult := func(userID pgtype.UUID) (sqlc.ListLeaderboardNoticeStandingsRow, bool) {
				i := slices.IndexFunc(rows, func(s sqlc.ListLeaderboardNoticeStandingsRow) bool {
					return s.ClientUserID == userID && s.HasResult
				})
				if i < 0 {
					return sqlc.ListLeaderboardNoticeStandingsRow{}, false
				}
				return rows[i], true
			}
			me, ok := withResult(row.UserID)
			if !ok {
				return content{}, errNotSendable{skipped("no result")}
			}
			other, ok := withResult(pgconv.ToPGUUID(ev.ByUserID))
			if !ok {
				return content{}, errNotSendable{skipped("other athlete gone")}
			}
			// Equal results share a place, so equal is not below.
			if me.Place <= other.Place {
				return content{}, errNotSendable{skipped("not overtaken")}
			}
			place := strconv.Itoa(int(me.Place))
			return w.leaderboardContent(ev.LeaderboardID, func(english bool) string {
				if english {
					return shortName(other.DisplayName, "Another athlete") + " is now above you in " + title +
						". Your place: " + place
				}
				return shortName(other.DisplayName, "Другой атлет") + " теперь выше тебя в " + title +
					". Твоё место: " + place
			}), nil
		},
	}, nil
}

func (w *Worker) reactionsNotice(row sqlc.ClaimNotificationRow) (notice, error) {
	var ev LeaderboardReactions
	if err := decode(row.Payload, &ev); err != nil {
		return notice{}, err
	}
	return notice{
		wanted: func(s sqlc.GetNotificationSettingsRow) bool { return s.LeaderboardReactions },
		content: func(ctx context.Context) (content, error) {
			title, err := w.leaderboardTitle(ctx, row.UserID, ev.LeaderboardID)
			if err != nil {
				return content{}, err
			}
			fires, err := w.store.NewFires(ctx, fireWindow{
				resultID: ev.ResultID, ownerID: pgconv.FromPGUUID(row.UserID), since: ev.Since, until: ev.Until,
			})
			if err != nil {
				return content{}, fmt.Errorf("leaderboard reactions: %w", err)
			}
			if fires.early > 0 {
				return content{}, errNotSendable{paused("reactions not due", max(fires.early, minReactionsWait))}
			}
			if len(fires.names) == 0 {
				return content{}, errNotSendable{skipped("no reactions")}
			}
			first, others := strings.TrimSpace(fires.names[0]), len(fires.names)-1
			return w.leaderboardContent(ev.LeaderboardID, func(english bool) string {
				if english {
					who := shortName(first, "An athlete")
					if others > 0 {
						who += " and " + strconv.Itoa(others) + " more"
					}
					return "🔥 Fire for your result in " + title + ": " + who
				}
				who := shortName(first, "Атлет")
				if others > 0 {
					who += " и ещё " + strconv.Itoa(others)
				}
				return "🔥 Твой результат в " + title + " оценили: " + who
			}), nil
		},
	}, nil
}

// reportedNotice tells the trainer of a report on a result. It names the athlete of the
// result and never who reported. It has no settings switch and goes to Telegram only.
func (w *Worker) reportedNotice(row sqlc.ClaimNotificationRow) (notice, error) {
	var ev LeaderboardReported
	if err := decode(row.Payload, &ev); err != nil {
		return notice{}, err
	}
	return notice{
		telegramOnly: true,
		wanted:       func(sqlc.GetNotificationSettingsRow) bool { return true },
		content: func(ctx context.Context) (content, error) {
			reported, err := w.store.GetLeaderboardReportedNotice(ctx, sqlc.GetLeaderboardReportedNoticeParams{
				LeaderboardID:   pgconv.ToPGUUID(ev.LeaderboardID),
				AthleteUserID:   pgconv.ToPGUUID(ev.AthleteUserID),
				RecipientUserID: row.UserID,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return content{}, errNotSendable{skipped("no open report")}
			}
			if err != nil {
				return content{}, fmt.Errorf("leaderboard report: %w", err)
			}
			return content{text: "⚑ Жалоба на результат в " + shortName(reported.Title, "Арена") + ": " +
				shortName(reported.DisplayName, "Атлет")}, nil
		},
	}, nil
}

// leaderboardTitle is the title of a leaderboard that is on and that the recipient takes
// part in; otherwise the row is not sent.
func (w *Worker) leaderboardTitle(ctx context.Context, recipient pgtype.UUID, leaderboardID uuid.UUID) (string, error) {
	board, err := w.store.GetLeaderboardNotice(ctx, sqlc.GetLeaderboardNoticeParams{
		RecipientUserID: recipient,
		LeaderboardID:   pgconv.ToPGUUID(leaderboardID),
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", errNotSendable{skipped("leaderboard off")}
	case err != nil:
		return "", fmt.Errorf("leaderboard: %w", err)
	case !board.TakesPart:
		return "", errNotSendable{skipped("not taking part")}
	}
	return shortName(board.Title, "Арена"), nil
}

// leaderboardContent is a leaderboard event on both channels. Telegram gets the Russian
// text, as plain text.
func (w *Worker) leaderboardContent(leaderboardID uuid.UUID, text func(english bool) string) content {
	out := content{
		text: text(false),
		push: pushMessage{
			body:  text,
			route: "/arena/" + leaderboardID.String(),
			ids:   map[string]string{"leaderboard_id": leaderboardID.String()},
		},
	}
	if w.linkBase != "" {
		out.buttons = []telegramnotify.LinkButton{{
			Text: telegramnotify.OpenInAppLabel, URL: telegramnotify.ArenaURL(w.linkBase, leaderboardID),
		}}
	}
	return out
}
