package notification

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/telegramnotify"
)

const (
	statusSent    = "sent"
	statusSkipped = "skipped"
	statusFailed  = "failed"
	statusRetry   = "pending"

	channelTelegram = "telegram"

	// maxBrokenAttempts ends a row that panics or cannot be rendered. Failures of the
	// network, of Telegram or of the database are retried until the row expires.
	maxBrokenAttempts = 5

	backoffBase = 30 * time.Second
	backoffMax  = time.Hour
)

// outcome is how one attempt ended. reason is a short code: it is stored and logged, so it
// never carries message text, names, tokens or chat ids.
type outcome struct {
	status string
	reason string
	delay  time.Duration // until the next attempt, for statusRetry
	sentAt time.Time     // when an earlier pass delivered it; zero means now
	pause  time.Duration // for Telegram

	channel   string         // for statusSent
	pushPause time.Duration  // for APNs
	dead      []deviceResult // devices to delete
	deferred  bool           // nothing was tried: the claim does not count as an attempt
}

// paused puts a row back until its channel is used again.
func paused(reason string, delay time.Duration) outcome {
	return outcome{status: statusRetry, reason: reason, delay: delay, deferred: true}
}

func skipped(reason string) outcome { return outcome{status: statusSkipped, reason: reason} }

func retry(row sqlc.ClaimNotificationRow, reason string) outcome {
	return outcome{status: statusRetry, reason: reason, delay: backoff(row.Attempts)}
}

// broken is an attempt that failed because of the row itself.
func broken(row sqlc.ClaimNotificationRow, reason string) outcome {
	if row.Attempts >= maxBrokenAttempts {
		return outcome{status: statusFailed, reason: reason}
	}
	return retry(row, reason)
}

// backoff doubles from backoffBase with each attempt, up to backoffMax.
func backoff(attempts int32) time.Duration {
	d := backoffBase
	for i := int32(1); i < attempts && d < backoffMax; i++ {
		d *= 2
	}
	return min(d, backoffMax)
}

// errNotSendable settles a row without a send, for a reason that is not a failure.
type errNotSendable struct{ outcome outcome }

func (e errNotSendable) Error() string { return e.outcome.reason }

var errRender = errors.New("cannot render notification")

// attempt checks that the notification still holds, renders it and sends it.
func (w *Worker) attempt(ctx context.Context, row sqlc.ClaimNotificationRow) (out outcome) {
	log := w.log.With("notification_id", pgconv.FromPGUUID(row.ID), "event_type", row.EventType)
	// A panic must not take the process down.
	defer func() {
		if r := recover(); r != nil {
			log.Error("notification panicked", "panic", panicDetail(r))
			out = broken(row, "panic")
		}
	}()

	d, err := w.prepare(ctx, row)
	var notSendable errNotSendable
	switch {
	case errors.As(err, &notSendable):
		return notSendable.outcome
	case errors.Is(err, errRender):
		log.Error("notification render failed", "error", err)
		return broken(row, "render error")
	case err != nil:
		log.Error("notification lookup failed", "error", err)
		return retry(row, "lookup error")
	}

	// One budget for the whole send step, also when Telegram follows a refusal by APNs.
	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if len(d.devices) > 0 {
		return w.sendPush(sendCtx, row, d, log)
	}
	return w.sendTelegram(sendCtx, row, d)
}

func (w *Worker) sendTelegram(ctx context.Context, row sqlc.ClaimNotificationRow, d delivery) outcome {
	if w.sender == nil {
		return retry(row, "telegram not configured")
	}
	if now := w.now(); now.Before(w.pausedUntil) {
		return paused("telegram paused", w.pausedUntil.Sub(now))
	}
	err := w.sender.SendMessage(ctx, d.chatID, d.text, d.buttons...)
	// Telegram refused the message, so nothing arrived: a button it does not take must not
	// cost the notification.
	if len(d.buttons) > 0 && refused(err) {
		w.log.Warn("telegram button refused, sending without it", "notification_id", pgconv.FromPGUUID(row.ID),
			"event_type", row.EventType, "error", err)
		err = w.sender.SendMessage(ctx, d.chatID, d.text)
	}
	if err != nil {
		out := sendFailure(row, err)
		if w.push != nil && out.reason == "timeout" {
			out.pause = unreachablePause
		}
		return out
	}
	return outcome{status: statusSent, channel: channelTelegram}
}

// refused reports whether Telegram answered 400.
func refused(err error) bool {
	var apiErr *tgbotapi.Error
	return errors.As(err, &apiErr) && apiErr.Code == http.StatusBadRequest
}

// panicDetail describes a recovered panic for the log. Its value can quote anything, so
// only a runtime error is written out.
func panicDetail(r any) string {
	if err, ok := r.(runtime.Error); ok {
		return err.Error()
	}
	return fmt.Sprintf("%T", r)
}

// sendFailure sorts a send error. Only a refusal of this message or of this chat is final.
func sendFailure(row sqlc.ClaimNotificationRow, err error) outcome {
	var apiErr *tgbotapi.Error
	if errors.As(err, &apiErr) {
		reason := "telegram " + strconv.Itoa(apiErr.Code)
		switch apiErr.Code {
		case http.StatusBadRequest, http.StatusForbidden:
			return outcome{status: statusFailed, reason: reason}
		case http.StatusTooManyRequests:
			wait := time.Duration(max(apiErr.RetryAfter, 1)) * time.Second
			return outcome{status: statusRetry, reason: reason, delay: wait, pause: wait}
		}
		return retry(row, reason)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return retry(row, "timeout")
	}
	return retry(row, "network error")
}

// notice is one event read back: the category that can switch it off and the messages,
// built from current data.
type notice struct {
	wanted  func(sqlc.GetNotificationSettingsRow) bool
	content func(ctx context.Context) (content, error)
	// telegramOnly leaves the recipient's phones alone.
	telegramOnly bool
}

// content is one event as both channels say it.
type content struct {
	text    string                      // Telegram
	buttons []telegramnotify.LinkButton // Telegram
	push    pushMessage
}

// delivery is everything a send needs, read before it, so that no database connection is
// held while it runs.
type delivery struct {
	content
	devices     []sqlc.ListActivePushDevicesRow // empty: the channel is Telegram
	chatID      int64
	hasTelegram bool
}

// prepare picks the channel and builds the message, or says why the row must not be sent.
func (w *Worker) prepare(ctx context.Context, row sqlc.ClaimNotificationRow) (delivery, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()

	var d delivery
	n, err := w.notice(row)
	if err != nil {
		return d, err
	}

	// No settings row means every category is on.
	settings, err := w.store.GetNotificationSettings(ctx, row.UserID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return d, fmt.Errorf("notification settings: %w", err)
	case !n.wanted(settings):
		return d, errNotSendable{skipped("category off")}
	}

	if w.push != nil && !n.telegramOnly {
		d.devices, err = w.store.ListActivePushDevices(ctx, sqlc.ListActivePushDevicesParams{
			UserID:    row.UserID,
			SeenSince: w.now().Add(-activeDeviceWindow),
		})
		if err != nil {
			return d, fmt.Errorf("push devices: %w", err)
		}
	}

	// Telegram is read with devices too: it takes over when APNs refuses our settings.
	subject, err := w.store.GetTelegramSubjectByUserID(ctx, sqlc.GetTelegramSubjectByUserIDParams{
		UserID:   row.UserID,
		Provider: auth.ProviderTelegram,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if len(d.devices) == 0 {
			return d, errNotSendable{skipped("no telegram identity")}
		}
	case err != nil:
		return d, fmt.Errorf("telegram identity: %w", err)
	default:
		d.chatID, err = strconv.ParseInt(subject, 10, 64)
		d.hasTelegram = err == nil
		if err != nil && len(d.devices) == 0 {
			return d, errNotSendable{outcome{status: statusFailed, reason: "bad telegram identity"}}
		}
	}

	d.content, err = n.content(ctx)
	return d, err
}

func (w *Worker) notice(row sqlc.ClaimNotificationRow) (notice, error) {
	programUpdates := func(s sqlc.GetNotificationSettingsRow) bool { return s.ProgramUpdates }
	switch row.EventType {
	case eventProgramAssigned:
		var ev ProgramAssigned
		if err := decode(row.Payload, &ev); err != nil {
			return notice{}, err
		}
		return notice{wanted: programUpdates, content: func(ctx context.Context) (content, error) {
			return w.programContent(ctx, row.UserID, ev.TrainerID, ev.AssignmentID,
				telegramnotify.AssignedMessage, "Новая программа: ", "New program: ",
				// Cancelled or assigned again since: the cycle is another one.
				func(a sqlc.GetProgramAssignmentNoticeRow) bool {
					return pgconv.FromPGUUID(a.CompletionCycleID) == ev.CompletionCycleID
				})
		}}, nil
	case eventProgramSynced:
		var ev ProgramSynced
		if err := decode(row.Payload, &ev); err != nil {
			return notice{}, err
		}
		return notice{wanted: programUpdates, content: func(ctx context.Context) (content, error) {
			return w.programContent(ctx, row.UserID, ev.TrainerID, ev.AssignmentID,
				telegramnotify.SyncedMessage, "Программа обновлена: ", "Program updated: ",
				// A newer sync has its own row, so only the latest one is sent.
				func(a sqlc.GetProgramAssignmentNoticeRow) bool {
					return pgconv.FromPGUUID(a.ProgramVersionID) == ev.ProgramVersionID
				})
		}}, nil
	case eventTrainerReply:
		var ev TrainerReply
		if err := decode(row.Payload, &ev); err != nil {
			return notice{}, err
		}
		return notice{
			wanted:  func(s sqlc.GetNotificationSettingsRow) bool { return s.TrainerReplies },
			content: func(ctx context.Context) (content, error) { return w.replyContent(ctx, row.UserID, ev) },
		}, nil
	case eventLeaderboardNew:
		return w.newLeaderboardNotice(row)
	case eventLeaderboardOvertaken:
		return w.overtakenNotice(row)
	case eventLeaderboardReactions:
		return w.reactionsNotice(row)
	case eventLeaderboardReported:
		return w.reportedNotice(row)
	default:
		return notice{}, fmt.Errorf("%w: unknown event type %q", errRender, row.EventType)
	}
}

func decode(payload []byte, into any) error {
	if err := json.Unmarshal(payload, into); err != nil {
		return fmt.Errorf("%w: %w", errRender, err)
	}
	return nil
}

func (w *Worker) programContent(
	ctx context.Context,
	recipient pgtype.UUID,
	trainerID, assignmentID uuid.UUID,
	format func(trainerName, programName string) string,
	pushRu, pushEn string,
	stillHolds func(sqlc.GetProgramAssignmentNoticeRow) bool,
) (content, error) {
	assignment, err := w.store.GetProgramAssignmentNotice(ctx, sqlc.GetProgramAssignmentNoticeParams{
		AssignmentID:    pgconv.ToPGUUID(assignmentID),
		RecipientUserID: recipient,
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !stillHolds(assignment)) {
		return content{}, errNotSendable{skipped("assignment changed")}
	}
	if err != nil {
		return content{}, fmt.Errorf("program assignment: %w", err)
	}
	trainerName, err := w.trainerName(ctx, trainerID)
	if err != nil {
		return content{}, err
	}
	programName := telegramnotify.ProgramDisplayName(assignment.Name, assignment.NameRu)
	// The English text takes the English name first.
	nameEn := telegramnotify.ProgramDisplayName(assignment.NameRu, assignment.Name)
	return content{
		text: format(telegramTrainer(trainerName), cmp.Or(programName, "программа")),
		push: pushMessage{
			body: func(english bool) string {
				if english {
					return pushEn + shortName(nameEn, "program")
				}
				return pushRu + shortName(programName, "программа")
			},
			route: "/trainers/" + trainerID.String(),
			ids:   map[string]string{"trainer_id": trainerID.String(), "assignment_id": assignmentID.String()},
		},
	}, nil
}

func (w *Worker) replyContent(ctx context.Context, recipient pgtype.UUID, ev TrainerReply) (content, error) {
	reply, err := w.store.GetTrainerReplyNotice(ctx, sqlc.GetTrainerReplyNoticeParams{
		CommentID:       pgconv.ToPGUUID(ev.CommentID),
		RecipientUserID: recipient,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return content{}, errNotSendable{skipped("comment deleted")}
	}
	if err != nil {
		return content{}, fmt.Errorf("trainer reply: %w", err)
	}
	trainerName, err := w.trainerName(ctx, ev.TrainerID)
	if err != nil {
		return content{}, err
	}
	text := telegramnotify.WorkoutCommentMessage(telegramTrainer(trainerName), telegramnotify.WorkoutComment{
		ProgramName:   reply.ProgramName,
		ProgramNameRu: reply.ProgramNameRu,
		WeekNumber:    int(reply.WeekNumber),
		DayNumber:     int(reply.DayNumber),
		ResultText:    reply.ResultText,
		CommentText:   reply.CommentText,
	})
	return content{
		text: text,
		push: pushMessage{
			body: func(english bool) string {
				if english {
					return shortName(trainerName, "Your trainer") + " replied to your workout"
				}
				return shortName(trainerName, "Тренер") + " ответил на твою тренировку"
			},
			route: "/completions/" + ev.CompletionID.String(),
			ids:   map[string]string{"trainer_id": ev.TrainerID.String(), "completion_id": ev.CompletionID.String()},
		},
	}, nil
}

// telegramTrainer is the trainer's name in a Telegram message.
func telegramTrainer(name string) string { return cmp.Or(name, "ваш тренер") }

// trainerName is the trainer's display name, "" when there is none.
func (w *Worker) trainerName(ctx context.Context, trainerID uuid.UUID) (string, error) {
	name, err := w.store.GetTrainerDisplayNameByTrainerID(ctx, pgconv.ToPGUUID(trainerID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("trainer display name: %w", err)
	}
	return strings.TrimSpace(name), nil
}
