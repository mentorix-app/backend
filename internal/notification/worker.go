package notification

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/apns"
	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/telegramnotify"
)

const (
	pollInterval = 2 * time.Second

	// Each step of a pass has its own deadline. housekeepTimeout covers the expiry and the
	// pruning together.
	housekeepTimeout = 2 * time.Second
	claimTimeout     = time.Second
	lookupTimeout    = 2 * time.Second
	// sendTimeout is what Telegram gets to answer. It counts toward DeliveryBudget.
	sendTimeout = 8 * time.Second
	markTimeout = 2 * time.Second
	// claimLease is how long a claimed row is left alone. It is well over DeliveryBudget;
	// a row whose sender died is taken again when it ends.
	claimLease = time.Minute

	// DeliveryBudget is the longest a stopping worker can need: claim, lookups, send and
	// mark of the delivery in flight, then one more try at the marks that failed. A
	// shutdown gives Close at least this long.
	DeliveryBudget = claimTimeout + lookupTimeout + sendTimeout + 2*markTimeout
	// CloseGrace is how much longer Close may take after its context ended, to let the
	// cancelled delivery be marked.
	CloseGrace = markTimeout + time.Second

	programEventTTL = 48 * time.Hour
	trainerReplyTTL = 7 * 24 * time.Hour
	// maxEventDelay is the longest a new row waits to be due: an hour for the next message
	// about reactions, minutes for a new leaderboard.
	maxEventDelay = time.Hour
	retention     = 30 * 24 * time.Hour
	pruneInterval = time.Hour
)

type workerStore interface {
	ClaimNotification(ctx context.Context, arg sqlc.ClaimNotificationParams) (sqlc.ClaimNotificationRow, error)
	MarkNotificationSent(ctx context.Context, arg sqlc.MarkNotificationSentParams) (int64, error)
	FinishNotification(ctx context.Context, arg sqlc.FinishNotificationParams) (int64, error)
	RetryNotification(ctx context.Context, arg sqlc.RetryNotificationParams) (int64, error)
	DeferNotification(ctx context.Context, arg sqlc.DeferNotificationParams) (int64, error)
	ExpireNotifications(ctx context.Context, arg sqlc.ExpireNotificationsParams) (int64, error)
	PruneNotifications(ctx context.Context, createdAt time.Time) (int64, error)
	GetNotificationSettings(ctx context.Context, userID pgtype.UUID) (sqlc.GetNotificationSettingsRow, error)
	GetTelegramSubjectByUserID(ctx context.Context, arg sqlc.GetTelegramSubjectByUserIDParams) (string, error)
	GetTrainerDisplayNameByTrainerID(ctx context.Context, id pgtype.UUID) (string, error)
	GetProgramAssignmentNotice(ctx context.Context, arg sqlc.GetProgramAssignmentNoticeParams) (sqlc.GetProgramAssignmentNoticeRow, error)
	GetTrainerReplyNotice(ctx context.Context, arg sqlc.GetTrainerReplyNoticeParams) (sqlc.GetTrainerReplyNoticeRow, error)
	ListActivePushDevices(ctx context.Context, arg sqlc.ListActivePushDevicesParams) ([]sqlc.ListActivePushDevicesRow, error)
	DeleteDeadPushDevice(ctx context.Context, arg sqlc.DeleteDeadPushDeviceParams) (int64, error)
	GetLeaderboardNotice(ctx context.Context, arg sqlc.GetLeaderboardNoticeParams) (sqlc.GetLeaderboardNoticeRow, error)
	ListLeaderboardNoticeStandings(ctx context.Context, arg sqlc.ListLeaderboardNoticeStandingsParams) ([]sqlc.ListLeaderboardNoticeStandingsRow, error)
	NewFires(ctx context.Context, window fireWindow) (newFires, error)
	GetLeaderboardReportedNotice(ctx context.Context, arg sqlc.GetLeaderboardReportedNoticeParams) (sqlc.GetLeaderboardReportedNoticeRow, error)
}

// PushSender sends one iOS notification; *apns.Client is one.
type PushSender interface {
	Push(ctx context.Context, n apns.Notification) (apns.Response, error)
}

// WithPush turns on iOS push. Without it every notification goes to Telegram.
func WithPush(push PushSender) Option {
	return func(w *Worker) { w.push = push }
}

// Worker sends the queued notifications, one at a time. It holds no database connection
// while a message is being sent. Several processes may run one each: a claimed row is
// leased to its sender. Delivery is at least once: a process that dies after Telegram
// accepted a message and before the row is marked sends that message again. While it is
// alive, a process whose mark failed does not send that message again itself: it remembers
// it and only retries the mark. The memory is per process, so another instance, for example
// during a deploy overlap, can still send it again once the lease ends.
//
// Start and Close are safe for concurrent use. RunOnce is not: call it only on a Worker
// that was not started.
type Worker struct {
	store    workerStore
	sender   telegramnotify.Sender
	push     PushSender // nil when APNs is not configured
	linkBase string     // of the app links, empty for no button
	log      *slog.Logger
	now      func() time.Time
	interval time.Duration

	lastPrune       time.Time
	pausedUntil     time.Time // Telegram is left alone until then
	pushPausedUntil time.Time // APNs did not answer
	// unmarked holds the messages a channel accepted whose rows do not say so yet. Such a
	// row is never sent again by this process.
	unmarked map[pgtype.UUID]*unmarked

	mu     sync.Mutex // guards stop and done
	stop   chan struct{}
	done   chan struct{} // nil until Start
	cancel context.CancelFunc
}

type unmarked struct {
	row     sqlc.ClaimNotificationRow
	channel string
	sentAt  time.Time
	// refused means the fence matched nothing: the claim no longer holds the row, so
	// there is no point in writing again until the row is claimed once more.
	refused bool
}

// Option configures a Worker.
type Option func(*Worker)

// WithClock replaces time.Now, for tests.
func WithClock(now func() time.Time) Option {
	return func(w *Worker) { w.now = now }
}

// WithAppLinkBase puts a button that opens the app under the Telegram messages about a
// leaderboard. An empty base leaves it out.
func WithAppLinkBase(base string) Option {
	return func(w *Worker) { w.linkBase = base }
}

// NewWorker builds the worker. sender is Telegram, nil without a bot token. Without it and
// without WithPush nothing is claimed or sent: rows wait until they expire.
func NewWorker(pool *pgxpool.Pool, sender telegramnotify.Sender, log *slog.Logger, opts ...Option) *Worker {
	return newWorker(dbStore{Queries: sqlc.New(pool), pool: pool}, sender, log, opts...)
}

func newWorker(store workerStore, sender telegramnotify.Sender, log *slog.Logger, opts ...Option) *Worker {
	if log == nil {
		log = slog.Default()
	}
	w := &Worker{store: store, sender: sender, log: log, now: time.Now, interval: pollInterval,
		unmarked: map[pgtype.UUID]*unmarked{}}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

// Sends reports whether the worker has a channel to send through.
func (w *Worker) Sends() bool { return w.sender != nil || w.push != nil }

// Start runs the worker until ctx is done or Close is called. Ending ctx stops further
// claims; it does not cancel the message being sent.
func (w *Worker) Start(ctx context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done != nil {
		return
	}
	stop, done := make(chan struct{}), make(chan struct{})
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	w.stop, w.done, w.cancel = stop, done, cancel
	go w.loop(ctx, work, stop, done)
}

func (w *Worker) loop(lifetime, work context.Context, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	// On the way out, try once more to write the marks that failed: the next process does
	// not remember them and would send those messages again.
	defer w.flushUnmarked(work)
	stopping := func() bool {
		select {
		case <-lifetime.Done():
			return true
		case <-stop:
			return true
		default:
			return false
		}
	}
	for !stopping() {
		claimed, err := w.runOnce(work, stopping)
		if err != nil {
			w.log.Error("notification claim failed", "error", err)
		}
		if claimed {
			continue // more rows may be waiting
		}
		select {
		case <-lifetime.Done():
			return
		case <-stop:
			return
		case <-time.After(w.interval):
		}
	}
}

// Close stops further claims and waits for the message in flight to be sent and marked.
// When ctx expires first the send is cancelled and ctx.Err() returned; Close still waits
// up to CloseGrace for the worker to write the outcome and stop, so the database pool can
// be closed after it.
func (w *Worker) Close(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	done, cancel := w.done, w.cancel
	if w.stop != nil {
		close(w.stop)
		w.stop = nil
	}
	w.mu.Unlock()
	if done == nil {
		return nil
	}
	defer cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
	}
	cancel()
	select {
	case <-done:
	case <-time.After(CloseGrace):
		w.log.Warn("notification worker did not stop in time")
	}
	return ctx.Err()
}

// RunOnce marks what is left over from earlier passes, expires and prunes old rows, then
// sends at most one due notification. It reports whether a row was claimed.
func (w *Worker) RunOnce(ctx context.Context) (bool, error) {
	return w.runOnce(ctx, func() bool { return false })
}

func (w *Worker) runOnce(ctx context.Context, stopping func() bool) (bool, error) {
	w.flushUnmarked(ctx)
	w.housekeep(ctx, w.now())
	// The lease starts here, after the housekeeping.
	now := w.now()
	// A paused channel does not stop the claims the other one can serve.
	telegramReady := w.sender != nil && !now.Before(w.pausedUntil)
	pushReady := w.push != nil && !now.Before(w.pushPausedUntil)
	if stopping() || (!telegramReady && !pushReady) {
		return false, nil
	}
	claimCtx, cancel := context.WithTimeout(ctx, claimTimeout)
	defer cancel()
	row, err := w.store.ClaimNotification(claimCtx, sqlc.ClaimNotificationParams{Now: now, LeaseUntil: now.Add(claimLease)})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if sent, ok := w.unmarked[row.ID]; ok {
		// Already delivered: only the mark is missing.
		w.record(ctx, row, outcome{status: statusSent, channel: sent.channel, sentAt: sent.sentAt})
		return true, nil
	}
	w.record(ctx, row, w.attempt(ctx, row))
	return true, nil
}

// eventTTL is how long after it was written a row is still worth sending. An event that is
// due later gets the wait on top, so it does not expire early.
func eventTTL(eventType string) time.Duration {
	switch eventType {
	case eventTrainerReply:
		return trainerReplyTTL
	case eventLeaderboardNew, eventLeaderboardReactions:
		return programEventTTL + maxEventDelay
	default:
		return programEventTTL
	}
}

// housekeep skips expired rows, so they are never claimed, and deletes old finished ones.
// A failure is logged and does not stop the sending.
func (w *Worker) housekeep(ctx context.Context, now time.Time) {
	stepCtx, cancel := context.WithTimeout(ctx, housekeepTimeout)
	defer cancel()
	if _, err := w.store.ExpireNotifications(stepCtx, sqlc.ExpireNotificationsParams{
		Now:           now,
		ProgramCutoff: now.Add(-eventTTL(eventProgramAssigned)),
		DelayedCutoff: now.Add(-eventTTL(eventLeaderboardNew)),
		ReplyCutoff:   now.Add(-eventTTL(eventTrainerReply)),
	}); err != nil && ctx.Err() == nil {
		w.log.Error("notification expiry failed", "error", err)
	}
	if now.Sub(w.lastPrune) < pruneInterval {
		return
	}
	if _, err := w.store.PruneNotifications(stepCtx, now.Add(-retention)); err != nil {
		if ctx.Err() == nil {
			w.log.Error("notification pruning failed", "error", err)
		}
		return
	}
	w.lastPrune = now
}

// markContext is the context of a write that records an outcome. Cancelling the delivery
// does not cancel it: a message a channel accepted must still be marked.
func markContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), markTimeout)
}

func (w *Worker) markSent(ctx context.Context, row sqlc.ClaimNotificationRow, channel string, sentAt time.Time) (int64, error) {
	return w.store.MarkNotificationSent(ctx, sqlc.MarkNotificationSentParams{
		ID: row.ID, UserID: row.UserID, Attempts: row.Attempts,
		Channel: &channel, SentAt: pgtype.Timestamptz{Time: sentAt, Valid: true},
	})
}

// flushUnmarked writes the marks that failed earlier.
func (w *Worker) flushUnmarked(ctx context.Context) {
	if len(w.unmarked) == 0 {
		return
	}
	ctx, cancel := markContext(ctx)
	defer cancel()
	for id, sent := range w.unmarked {
		// Every row has expired by now, so none can be claimed again.
		if w.now().Sub(sent.sentAt) > trainerReplyTTL {
			delete(w.unmarked, id)
			continue
		}
		if sent.refused {
			continue
		}
		n, err := w.markSent(ctx, sent.row, sent.channel, sent.sentAt)
		switch {
		case err != nil:
			w.log.Error("notification mark failed", "notification_id", pgconv.FromPGUUID(id), "error", err)
			return // the database is not answering; try on the next pass
		case n == 0:
			sent.refused = true
		default:
			delete(w.unmarked, id)
		}
	}
}

// record writes how the attempt ended. When the write fails the row stays leased and is
// taken again later; a delivered message is remembered, so it is not sent again.
func (w *Worker) record(ctx context.Context, row sqlc.ClaimNotificationRow, out outcome) {
	ctx, cancel := markContext(ctx)
	defer cancel()
	now := w.now()
	attrs := []any{
		"notification_id", pgconv.FromPGUUID(row.ID), "user_id", pgconv.FromPGUUID(row.UserID),
		"event_type", row.EventType, "attempts", row.Attempts, "reason", out.reason,
	}

	// One line when a pause starts; the rows that wait for it are not logged.
	if out.pause > 0 {
		if !now.Before(w.pausedUntil) {
			w.log.Warn("telegram paused", "for", out.pause.String(), "reason", out.reason)
		}
		w.pausedUntil = now.Add(out.pause)
	}
	if out.pushPause > 0 {
		if !now.Before(w.pushPausedUntil) {
			w.log.Warn("apns paused", "for", out.pushPause.String(), "reason", out.reason)
		}
		w.pushPausedUntil = now.Add(out.pushPause)
	}
	// A retry that is due at once must not find a dead device again, so the devices go
	// first; a sent row is marked first.
	if out.status != statusSent && !w.deleteDead(ctx, row, out.dead) && out.delay == 0 {
		out.delay = backoff(row.Attempts)
	}

	var n int64
	var err error
	switch out.status {
	case statusSent:
		sentAt := out.sentAt
		if sentAt.IsZero() {
			sentAt = now
		}
		n, err = w.markSent(ctx, row, out.channel, sentAt)
		if err != nil || n == 0 {
			w.unmarked[row.ID] = &unmarked{row: row, channel: out.channel, sentAt: sentAt, refused: err == nil}
		} else {
			delete(w.unmarked, row.ID)
		}
		w.deleteDead(ctx, row, out.dead)
	case statusSkipped, statusFailed:
		if out.status == statusFailed {
			w.log.Warn("notification failed", attrs...)
		}
		n, err = w.store.FinishNotification(ctx, sqlc.FinishNotificationParams{
			ID: row.ID, UserID: row.UserID, Attempts: row.Attempts,
			Status: out.status, LastError: out.reason, Payload: row.Payload,
		})
	default:
		if out.deferred {
			n, err = w.store.DeferNotification(ctx, sqlc.DeferNotificationParams{
				ID: row.ID, UserID: row.UserID, Attempts: row.Attempts,
				NextAttemptAt: now.Add(out.delay), LastError: out.reason,
			})
			break
		}
		w.log.Warn("notification will be retried", attrs...)
		n, err = w.store.RetryNotification(ctx, sqlc.RetryNotificationParams{
			ID: row.ID, UserID: row.UserID, Attempts: row.Attempts,
			NextAttemptAt: now.Add(out.delay), LastError: out.reason,
		})
	}
	switch {
	case err != nil:
		w.log.Error("notification mark failed", append(attrs, "error", err)...)
	case n == 0:
		w.log.Warn("notification no longer held, left as it is", attrs...)
	}
}

// deleteDead removes the devices Apple refused, unless they registered again since they
// were read. It reports whether every delete ran.
func (w *Worker) deleteDead(ctx context.Context, row sqlc.ClaimNotificationRow, dead []deviceResult) bool {
	for _, r := range dead {
		attrs := []any{"user_id", pgconv.FromPGUUID(row.UserID), "device_id", pgconv.FromPGUUID(r.device.ID),
			"apns_environment", r.device.ApnsEnvironment, "reason", r.reason}
		n, err := w.store.DeleteDeadPushDevice(ctx, sqlc.DeleteDeadPushDeviceParams{
			ID:              r.device.ID,
			PushToken:       r.device.PushToken,
			ApnsEnvironment: r.device.ApnsEnvironment,
			SeenBefore:      r.device.LastSeenAt,
		})
		if err != nil {
			w.log.Error("push device delete failed", append(attrs, "error", err)...)
			return false
		}
		// Many of these at once mean the apps report the wrong APNs environment.
		if n > 0 {
			w.log.Warn("push device removed", attrs...)
		}
	}
	return true
}
