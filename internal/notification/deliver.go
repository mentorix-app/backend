package notification

import (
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
	pause  time.Duration // for the whole sender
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

// errNotSendable ends a row for a reason that is not a failure.
type errNotSendable struct{ outcome outcome }

func (e errNotSendable) Error() string { return e.outcome.reason }

var errRender = errors.New("cannot render notification")

// attempt checks that the notification still holds, renders it and sends it.
func (w *Worker) attempt(ctx context.Context, row sqlc.ClaimNotificationRow) (out outcome) {
	log := w.log.With("notification_id", pgconv.FromPGUUID(row.ID), "event_type", row.EventType)
	// A panic must not take the process down. Its value can quote anything, so only a
	// runtime error is written out.
	defer func() {
		if r := recover(); r != nil {
			detail := fmt.Sprintf("%T", r)
			if err, ok := r.(runtime.Error); ok {
				detail = err.Error()
			}
			log.Error("notification panicked", "panic", detail)
			out = broken(row, "panic")
		}
	}()

	chatID, text, err := w.prepare(ctx, row)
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

	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if err := w.sender.SendMessage(sendCtx, chatID, text); err != nil {
		return sendFailure(row, err)
	}
	return outcome{status: statusSent}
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

// notice is one event read back: the category that can switch it off and the text,
// built from current data.
type notice struct {
	wanted func(sqlc.GetNotificationSettingsRow) bool
	text   func(ctx context.Context) (string, error)
}

// prepare returns where to send the row and what, or why it must not be sent.
func (w *Worker) prepare(ctx context.Context, row sqlc.ClaimNotificationRow) (int64, string, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()

	n, err := w.notice(row)
	if err != nil {
		return 0, "", err
	}

	// No settings row means every category is on.
	settings, err := w.store.GetNotificationSettings(ctx, row.UserID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return 0, "", fmt.Errorf("notification settings: %w", err)
	case !n.wanted(settings):
		return 0, "", errNotSendable{skipped("category off")}
	}

	subject, err := w.store.GetTelegramSubjectByUserID(ctx, sqlc.GetTelegramSubjectByUserIDParams{
		UserID:   row.UserID,
		Provider: auth.ProviderTelegram,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", errNotSendable{skipped("no telegram identity")}
	}
	if err != nil {
		return 0, "", fmt.Errorf("telegram identity: %w", err)
	}
	chatID, err := strconv.ParseInt(subject, 10, 64)
	if err != nil {
		return 0, "", errNotSendable{outcome{status: statusFailed, reason: "bad telegram identity"}}
	}

	text, err := n.text(ctx)
	if err != nil {
		return 0, "", err
	}
	return chatID, text, nil
}

func (w *Worker) notice(row sqlc.ClaimNotificationRow) (notice, error) {
	programUpdates := func(s sqlc.GetNotificationSettingsRow) bool { return s.ProgramUpdates }
	switch row.EventType {
	case eventProgramAssigned:
		var ev ProgramAssigned
		if err := decode(row.Payload, &ev); err != nil {
			return notice{}, err
		}
		return notice{wanted: programUpdates, text: func(ctx context.Context) (string, error) {
			return w.programText(ctx, row.UserID, ev.TrainerID, ev.AssignmentID, telegramnotify.AssignedMessage,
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
		return notice{wanted: programUpdates, text: func(ctx context.Context) (string, error) {
			return w.programText(ctx, row.UserID, ev.TrainerID, ev.AssignmentID, telegramnotify.SyncedMessage,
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
			wanted: func(s sqlc.GetNotificationSettingsRow) bool { return s.TrainerReplies },
			text:   func(ctx context.Context) (string, error) { return w.replyText(ctx, row.UserID, ev) },
		}, nil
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

func (w *Worker) programText(
	ctx context.Context,
	recipient pgtype.UUID,
	trainerID, assignmentID uuid.UUID,
	format func(trainerName, programName string) string,
	stillHolds func(sqlc.GetProgramAssignmentNoticeRow) bool,
) (string, error) {
	assignment, err := w.store.GetProgramAssignmentNotice(ctx, sqlc.GetProgramAssignmentNoticeParams{
		AssignmentID:    pgconv.ToPGUUID(assignmentID),
		RecipientUserID: recipient,
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !stillHolds(assignment)) {
		return "", errNotSendable{skipped("assignment changed")}
	}
	if err != nil {
		return "", fmt.Errorf("program assignment: %w", err)
	}
	trainerName, err := w.trainerName(ctx, trainerID)
	if err != nil {
		return "", err
	}
	programName := telegramnotify.ProgramDisplayName(assignment.Name, assignment.NameRu)
	if programName == "" {
		programName = "программа"
	}
	return format(trainerName, programName), nil
}

func (w *Worker) replyText(ctx context.Context, recipient pgtype.UUID, ev TrainerReply) (string, error) {
	reply, err := w.store.GetTrainerReplyNotice(ctx, sqlc.GetTrainerReplyNoticeParams{
		CommentID:       pgconv.ToPGUUID(ev.CommentID),
		RecipientUserID: recipient,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errNotSendable{skipped("comment deleted")}
	}
	if err != nil {
		return "", fmt.Errorf("trainer reply: %w", err)
	}
	trainerName, err := w.trainerName(ctx, ev.TrainerID)
	if err != nil {
		return "", err
	}
	return telegramnotify.WorkoutCommentMessage(trainerName, telegramnotify.WorkoutComment{
		ProgramName:   reply.ProgramName,
		ProgramNameRu: reply.ProgramNameRu,
		WeekNumber:    int(reply.WeekNumber),
		DayNumber:     int(reply.DayNumber),
		ResultText:    reply.ResultText,
		CommentText:   reply.CommentText,
	}), nil
}

func (w *Worker) trainerName(ctx context.Context, trainerID uuid.UUID) (string, error) {
	name, err := w.store.GetTrainerDisplayNameByTrainerID(ctx, pgconv.ToPGUUID(trainerID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		name = ""
	case err != nil:
		return "", fmt.Errorf("trainer display name: %w", err)
	}
	if name = strings.TrimSpace(name); name == "" {
		return "ваш тренер", nil
	}
	return name, nil
}
