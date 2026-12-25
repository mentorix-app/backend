package notification

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/telegramnotify"
)

// fakeStore is an in-memory outbox: it hands out queued rows in order and records how
// each one ended.
type fakeStore struct {
	mu sync.Mutex

	queue    []sqlc.ClaimNotificationRow
	claims   []sqlc.ClaimNotificationParams
	sent     []sqlc.MarkNotificationSentParams
	finished []sqlc.FinishNotificationParams
	retried  []sqlc.RetryNotificationParams
	deferred []sqlc.DeferNotificationParams
	expired  []sqlc.ExpireNotificationsParams
	pruned   []time.Time

	markErrs  []error
	fenced    bool
	onExpire  func()
	deadlines map[string]time.Duration

	settings      *sqlc.GetNotificationSettingsRow
	settingsErr   error
	subject       string
	subjectErr    error
	trainerName   string
	trainerErr    error
	assignment    sqlc.GetProgramAssignmentNoticeRow
	assignmentErr error
	reply         sqlc.GetTrainerReplyNoticeRow
	replyErr      error

	devices      []sqlc.ListActivePushDevicesRow
	devicesErr   error
	deviceQuery  []sqlc.ListActivePushDevicesParams
	deletedDead  []sqlc.DeleteDeadPushDeviceParams
	deleteDevErr error

	board        sqlc.GetLeaderboardNoticeRow
	boardErr     error
	standings    []sqlc.ListLeaderboardNoticeStandingsRow
	standingsErr error
	fires        newFires
	firesErr     error
	fireQueries  []fireWindow

	reported      sqlc.GetLeaderboardReportedNoticeRow
	reportedErr   error
	reportedQuery sqlc.GetLeaderboardReportedNoticeParams
}

func (f *fakeStore) GetLeaderboardReportedNotice(_ context.Context, arg sqlc.GetLeaderboardReportedNoticeParams) (sqlc.GetLeaderboardReportedNoticeRow, error) {
	f.reportedQuery = arg
	return f.reported, f.reportedErr
}

func (f *fakeStore) GetLeaderboardNotice(context.Context, sqlc.GetLeaderboardNoticeParams) (sqlc.GetLeaderboardNoticeRow, error) {
	return f.board, f.boardErr
}

func (f *fakeStore) ListLeaderboardNoticeStandings(context.Context, sqlc.ListLeaderboardNoticeStandingsParams) ([]sqlc.ListLeaderboardNoticeStandingsRow, error) {
	return f.standings, f.standingsErr
}

func (f *fakeStore) NewFires(_ context.Context, w fireWindow) (newFires, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fireQueries = append(f.fireQueries, w)
	return f.fires, f.firesErr
}

func (f *fakeStore) ListActivePushDevices(_ context.Context, arg sqlc.ListActivePushDevicesParams) ([]sqlc.ListActivePushDevicesRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deviceQuery = append(f.deviceQuery, arg)
	return slices.Clone(f.devices), f.devicesErr
}

func (f *fakeStore) DeleteDeadPushDevice(_ context.Context, arg sqlc.DeleteDeadPushDeviceParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteDevErr != nil {
		return 0, f.deleteDevErr
	}
	f.deletedDead = append(f.deletedDead, arg)
	before := len(f.devices)
	f.devices = slices.DeleteFunc(f.devices, func(d sqlc.ListActivePushDevicesRow) bool {
		return d.ID == arg.ID && d.PushToken == arg.PushToken && !d.LastSeenAt.After(arg.SeenBefore)
	})
	return int64(before - len(f.devices)), nil
}

func (f *fakeStore) ClaimNotification(ctx context.Context, arg sqlc.ClaimNotificationParams) (sqlc.ClaimNotificationRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims = append(f.claims, arg)
	f.recordDeadline("claim", ctx)
	if len(f.queue) == 0 {
		return sqlc.ClaimNotificationRow{}, pgx.ErrNoRows
	}
	row := f.queue[0]
	f.queue = f.queue[1:]
	return row, nil
}

func (f *fakeStore) recordDeadline(call string, ctx context.Context) {
	if f.deadlines == nil {
		f.deadlines = map[string]time.Duration{}
	}
	if deadline, ok := ctx.Deadline(); ok {
		f.deadlines[call] = time.Until(deadline)
	}
}

// mark answers a write of a row's outcome: the queued error first, then the number of
// rows the fence let through.
func (f *fakeStore) mark(ctx context.Context) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(f.markErrs) > 0 {
		err := f.markErrs[0]
		f.markErrs = f.markErrs[1:]
		if err != nil {
			return 0, err
		}
	}
	if f.fenced {
		return 0, nil
	}
	return 1, nil
}

func (f *fakeStore) MarkNotificationSent(ctx context.Context, arg sqlc.MarkNotificationSentParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.mark(ctx)
	if n == 1 {
		f.sent = append(f.sent, arg)
	}
	return n, err
}

func (f *fakeStore) FinishNotification(ctx context.Context, arg sqlc.FinishNotificationParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.mark(ctx)
	if n == 1 {
		f.finished = append(f.finished, arg)
	}
	return n, err
}

func (f *fakeStore) RetryNotification(ctx context.Context, arg sqlc.RetryNotificationParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.mark(ctx)
	if n == 1 {
		f.retried = append(f.retried, arg)
	}
	return n, err
}

func (f *fakeStore) DeferNotification(ctx context.Context, arg sqlc.DeferNotificationParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.mark(ctx)
	if n == 1 {
		f.deferred = append(f.deferred, arg)
	}
	return n, err
}

func (f *fakeStore) ExpireNotifications(ctx context.Context, arg sqlc.ExpireNotificationsParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordDeadline("expire", ctx)
	f.expired = append(f.expired, arg)
	if f.onExpire != nil {
		f.onExpire()
	}
	return 0, nil
}

func (f *fakeStore) PruneNotifications(ctx context.Context, cutoff time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordDeadline("prune", ctx)
	f.pruned = append(f.pruned, cutoff)
	return 0, nil
}

func (f *fakeStore) GetNotificationSettings(context.Context, pgtype.UUID) (sqlc.GetNotificationSettingsRow, error) {
	if f.settingsErr != nil {
		return sqlc.GetNotificationSettingsRow{}, f.settingsErr
	}
	if f.settings == nil {
		return sqlc.GetNotificationSettingsRow{}, pgx.ErrNoRows
	}
	return *f.settings, nil
}

func (f *fakeStore) GetTelegramSubjectByUserID(context.Context, sqlc.GetTelegramSubjectByUserIDParams) (string, error) {
	return f.subject, f.subjectErr
}

func (f *fakeStore) GetTrainerDisplayNameByTrainerID(context.Context, pgtype.UUID) (string, error) {
	return f.trainerName, f.trainerErr
}

func (f *fakeStore) GetProgramAssignmentNotice(context.Context, sqlc.GetProgramAssignmentNoticeParams) (sqlc.GetProgramAssignmentNoticeRow, error) {
	return f.assignment, f.assignmentErr
}

func (f *fakeStore) GetTrainerReplyNotice(context.Context, sqlc.GetTrainerReplyNoticeParams) (sqlc.GetTrainerReplyNoticeRow, error) {
	return f.reply, f.replyErr
}

type sentMessage struct {
	chatID  int64
	text    string
	buttons []telegramnotify.LinkButton
}

type fakeSender struct {
	mu       sync.Mutex
	messages []sentMessage
	// send, when set, decides the outcome of each call, counted from 1.
	send  func(ctx context.Context, call int) error
	calls int
}

func (s *fakeSender) SendMessage(ctx context.Context, chatID int64, text string, buttons ...telegramnotify.LinkButton) error {
	s.mu.Lock()
	s.calls++
	call, send := s.calls, s.send
	s.mu.Unlock()
	if send != nil {
		if err := send(ctx, call); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, sentMessage{chatID, text, buttons})
	return nil
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

var testNow = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

var (
	testVersion = uuid.MustParse("11111111-1111-1111-1111-111111111111")
	testCycle   = uuid.MustParse("22222222-2222-2222-2222-222222222222")
)

func okStore() *fakeStore {
	return &fakeStore{
		subject:     "987654321",
		trainerName: "Иван",
		assignment: sqlc.GetProgramAssignmentNoticeRow{
			CompletionCycleID: pgconv.ToPGUUID(testCycle),
			ProgramVersionID:  pgconv.ToPGUUID(testVersion),
			Name:              "Strength",
			NameRu:            "Сила",
		},
		reply: sqlc.GetTrainerReplyNoticeRow{
			CommentText:   "Отличная работа!",
			ProgramName:   "Strength",
			ProgramNameRu: "Сила",
			WeekNumber:    2,
			DayNumber:     3,
			ResultText:    "присед 5х5 90 кг",
		},
	}
}

func claimed(t *testing.T, eventType string, attempts int) sqlc.ClaimNotificationRow {
	t.Helper()
	var payload any
	switch eventType {
	case eventProgramAssigned:
		payload = ProgramAssigned{TrainerID: uuid.New(), AssignmentID: uuid.New(), ProgramVersionID: testVersion, CompletionCycleID: testCycle}
	case eventProgramSynced:
		payload = ProgramSynced{TrainerID: uuid.New(), AssignmentID: uuid.New(), ProgramVersionID: testVersion}
	default:
		payload = TrainerReply{TrainerID: uuid.New(), CommentID: uuid.New(), CompletionID: uuid.New()}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	return sqlc.ClaimNotificationRow{
		ID:        pgconv.ToPGUUID(uuid.New()),
		UserID:    pgconv.ToPGUUID(uuid.New()),
		EventType: eventType,
		Payload:   body,
		Attempts:  int32(attempts),
		CreatedAt: testNow.Add(-time.Hour),
	}
}

type harness struct {
	store  *fakeStore
	sender *fakeSender
	logs   *syncBuffer
	now    time.Time
	worker *Worker
}

func newHarness(store *fakeStore) *harness {
	h := &harness{store: store, sender: &fakeSender{}, logs: &syncBuffer{}, now: testNow}
	h.worker = newWorker(store, h.sender, slog.New(slog.NewTextHandler(h.logs, nil)),
		WithClock(func() time.Time { return h.now }))
	return h
}

func (h *harness) runOnce(t *testing.T) bool {
	t.Helper()
	claimed, err := h.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	return claimed
}

func TestWorker_sendsEachEventWithTodaysText(t *testing.T) {
	tests := []struct {
		eventType string
		want      string
	}{
		{eventProgramAssigned, "Тренер Иван назначил вам программу «Сила».\n\nОткройте «Программа» в меню."},
		{eventProgramSynced, "Тренер Иван обновил вашу программу «Сила».\n\nОткройте «Программа» в меню, чтобы посмотреть изменения."},
		{eventTrainerReply, "Тренер Иван ответил на ваш результат тренировки «Сила», неделя 2, день 3.\n\n" +
			"Ваш результат:\nприсед 5х5 90 кг\n\nОтвет тренера:\nОтличная работа!"},
	}
	for _, tt := range tests {
		t.Run(tt.eventType, func(t *testing.T) {
			h := newHarness(okStore())
			row := claimed(t, tt.eventType, 1)
			h.store.queue = []sqlc.ClaimNotificationRow{row}

			if !h.runOnce(t) {
				t.Fatal("no row was claimed")
			}

			if want := []sentMessage{{chatID: 987654321, text: tt.want}}; !reflect.DeepEqual(h.sender.messages, want) {
				t.Fatalf("messages = %+v", h.sender.messages)
			}
			if len(h.store.sent) != 1 || h.store.sent[0].ID != row.ID || *h.store.sent[0].Channel != "telegram" ||
				!h.store.sent[0].SentAt.Time.Equal(testNow) {
				t.Fatalf("sent marks = %+v", h.store.sent)
			}
			claim := h.store.claims[0]
			// The whole delivery: claim, lookups, send and mark.
			if !claim.Now.Equal(testNow) || claim.LeaseUntil.Sub(claim.Now) <= DeliveryBudget {
				t.Fatalf("claim = %+v, want a lease longer than a whole delivery", claim)
			}
		})
	}
}

func TestWorker_missingNamesFallBack(t *testing.T) {
	store := okStore()
	store.trainerErr = pgx.ErrNoRows
	store.assignment.Name, store.assignment.NameRu = "", ""
	h := newHarness(store)
	h.store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventProgramAssigned, 1)}

	h.runOnce(t)

	want := "Тренер ваш тренер назначил вам программу «программа».\n\nОткройте «Программа» в меню."
	if len(h.sender.messages) != 1 || h.sender.messages[0].text != want {
		t.Fatalf("messages = %+v", h.sender.messages)
	}
}

func TestWorker_rowsThatNoLongerHoldAreNotSent(t *testing.T) {
	off := func(mutate func(*sqlc.GetNotificationSettingsRow)) func(*fakeStore) {
		return func(f *fakeStore) {
			row := sqlc.GetNotificationSettingsRow{TrainerReplies: true, ProgramUpdates: true,
				LeaderboardNew: true, LeaderboardOvertaken: true, LeaderboardReactions: true}
			mutate(&row)
			f.settings = &row
		}
	}
	programOff := off(func(s *sqlc.GetNotificationSettingsRow) { s.ProgramUpdates = false })
	repliesOff := off(func(s *sqlc.GetNotificationSettingsRow) { s.TrainerReplies = false })
	gone := func(f *fakeStore) { f.assignmentErr = pgx.ErrNoRows }
	tests := []struct {
		name, eventType string
		setup           func(*fakeStore)
		status, reason  string
	}{
		{"assigned, category off", eventProgramAssigned, programOff, "skipped", "category off"},
		{"synced, category off", eventProgramSynced, programOff, "skipped", "category off"},
		{"reply, category off", eventTrainerReply, repliesOff, "skipped", "category off"},
		{"no telegram", eventTrainerReply, func(f *fakeStore) { f.subjectErr = pgx.ErrNoRows }, "skipped", "no telegram identity"},
		{"telegram id is not a number", eventTrainerReply, func(f *fakeStore) { f.subject = "nope" }, "failed", "bad telegram identity"},
		{"assignment cancelled", eventProgramAssigned, gone, "skipped", "assignment changed"},
		{"assigned again", eventProgramAssigned, func(f *fakeStore) { f.assignment.CompletionCycleID = pgconv.ToPGUUID(uuid.New()) }, "skipped", "assignment changed"},
		{"newer version synced", eventProgramSynced, func(f *fakeStore) { f.assignment.ProgramVersionID = pgconv.ToPGUUID(uuid.New()) }, "skipped", "assignment changed"},
		{"synced assignment gone", eventProgramSynced, gone, "skipped", "assignment changed"},
		{"comment deleted", eventTrainerReply, func(f *fakeStore) { f.replyErr = pgx.ErrNoRows }, "skipped", "comment deleted"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := okStore()
			tt.setup(store)
			h := newHarness(store)
			h.store.queue = []sqlc.ClaimNotificationRow{claimed(t, tt.eventType, 1)}

			h.runOnce(t)

			if h.sender.calls != 0 {
				t.Fatalf("sender calls = %d, want 0", h.sender.calls)
			}
			if len(h.store.finished) != 1 || h.store.finished[0].Status != tt.status || h.store.finished[0].LastError != tt.reason {
				t.Fatalf("finished = %+v, want %s %q", h.store.finished, tt.status, tt.reason)
			}
		})
	}
}

// secretError stands for a transport error whose text must reach neither the row nor the log.
var secretError = &net.OpError{Op: "dial", Err: errors.New("bot123:SECRET chat 987654321 Отличная")}

func TestWorker_sendFailures(t *testing.T) {
	apiErr := func(code, retryAfter int) error {
		return fmt.Errorf("telegram sendMessage: %w", &tgbotapi.Error{Code: code, Message: "SECRET 987654321",
			ResponseParameters: tgbotapi.ResponseParameters{RetryAfter: retryAfter}})
	}
	tests := []struct {
		name     string
		err      error
		attempts int
		final    bool
		delay    time.Duration
		reason   string
	}{
		{"403", apiErr(403, 0), 1, true, 0, "telegram 403"},
		{"400", apiErr(400, 0), 1, true, 0, "telegram 400"},
		{"429", apiErr(429, 90), 1, false, 90 * time.Second, "telegram 429"},
		{"429 without retry_after", apiErr(429, 0), 1, false, time.Second, "telegram 429"},
		{"500 first", apiErr(500, 0), 1, false, 30 * time.Second, "telegram 500"},
		{"502 third", apiErr(502, 0), 3, false, 2 * time.Minute, "telegram 502"},
		{"500 capped", apiErr(500, 0), 20, false, time.Hour, "telegram 500"},
		{"attempts beyond any shift", apiErr(500, 0), 5000, false, time.Hour, "telegram 500"},
		{"a bad token is not the row's fault", apiErr(401, 0), 9, false, time.Hour, "telegram 401"},
		{"network", secretError, 2, false, time.Minute, "network error"},
		{"timeout", context.DeadlineExceeded, 1, false, 30 * time.Second, "timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(okStore())
			h.sender.send = func(context.Context, int) error { return tt.err }
			h.store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, tt.attempts)}

			h.runOnce(t)

			if tt.final {
				if len(h.store.retried) != 0 || len(h.store.finished) != 1 ||
					h.store.finished[0].Status != "failed" || h.store.finished[0].LastError != tt.reason {
					t.Fatalf("finished = %+v, retried = %+v", h.store.finished, h.store.retried)
				}
			} else if len(h.store.finished) != 0 || len(h.store.retried) != 1 ||
				h.store.retried[0].NextAttemptAt.Sub(testNow) != tt.delay || h.store.retried[0].LastError != tt.reason {
				t.Fatalf("finished = %+v, retried = %+v, want a retry in %v", h.store.finished, h.store.retried, tt.delay)
			}
			for _, secret := range []string{"SECRET", "987654321", "Отличная", "присед", "Иван"} {
				if strings.Contains(h.logs.String(), secret) {
					t.Errorf("log holds %q: %s", secret, h.logs.String())
				}
			}
		})
	}
}

func TestWorker_429PausesTheWholeSender(t *testing.T) {
	h := newHarness(okStore())
	h.sender.send = func(_ context.Context, call int) error {
		if call == 1 {
			return &tgbotapi.Error{Code: 429, ResponseParameters: tgbotapi.ResponseParameters{RetryAfter: 60}}
		}
		return nil
	}
	h.store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, 1), claimed(t, eventTrainerReply, 1)}
	h.runOnce(t)

	h.now = testNow.Add(59 * time.Second)
	if h.runOnce(t) || len(h.store.claims) != 1 {
		t.Fatalf("claimed during the pause: %d claims", len(h.store.claims))
	}
	if len(h.store.expired) != 2 {
		t.Fatalf("expiry runs = %d, want it to go on during the pause", len(h.store.expired))
	}

	h.now = testNow.Add(60 * time.Second)
	if !h.runOnce(t) || len(h.sender.messages) != 1 {
		t.Fatalf("messages after the pause = %d, want 1", len(h.sender.messages))
	}
}

func TestWorker_panicCountsAttemptsAndDoesNotStopTheWorker(t *testing.T) {
	tests := []struct {
		attempts int
		final    bool
	}{{1, false}, {4, false}, {5, true}}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.attempts), func(t *testing.T) {
			h := newHarness(okStore())
			h.sender.send = func(_ context.Context, call int) error {
				if call == 1 {
					panic("SECRET 987654321")
				}
				return nil
			}
			h.store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, tt.attempts), claimed(t, eventTrainerReply, 1)}

			h.runOnce(t)
			h.runOnce(t)

			if tt.final {
				if len(h.store.finished) != 1 || h.store.finished[0].Status != "failed" || h.store.finished[0].LastError != "panic" {
					t.Fatalf("finished = %+v", h.store.finished)
				}
			} else if len(h.store.retried) != 1 || h.store.retried[0].LastError != "panic" {
				t.Fatalf("retried = %+v", h.store.retried)
			}
			if len(h.sender.messages) != 1 {
				t.Fatalf("messages after the panic = %d, want 1", len(h.sender.messages))
			}
			if !strings.Contains(h.logs.String(), "level=ERROR") || strings.Contains(h.logs.String(), "SECRET") {
				t.Fatalf("log = %s", h.logs.String())
			}
		})
	}
}

func TestWorker_rowThatCannotBeRenderedEndsAfterFiveAttempts(t *testing.T) {
	broken := map[string]func(*sqlc.ClaimNotificationRow){
		"payload": func(r *sqlc.ClaimNotificationRow) { r.Payload = []byte(`{"trainer_id":1}`) },
		"event":   func(r *sqlc.ClaimNotificationRow) { r.EventType = "from_a_newer_version" },
	}
	for name, breakRow := range broken {
		t.Run(name, func(t *testing.T) {
			h := newHarness(okStore())
			first, last := claimed(t, eventTrainerReply, 1), claimed(t, eventTrainerReply, 5)
			breakRow(&first)
			breakRow(&last)
			h.store.queue = []sqlc.ClaimNotificationRow{first, last}

			h.runOnce(t)
			h.runOnce(t)

			if len(h.store.retried) != 1 || h.store.retried[0].ID != first.ID || h.store.retried[0].LastError != "render error" {
				t.Fatalf("retried = %+v", h.store.retried)
			}
			if len(h.store.finished) != 1 || h.store.finished[0].ID != last.ID || h.store.finished[0].Status != "failed" {
				t.Fatalf("finished = %+v", h.store.finished)
			}
		})
	}
}

// A database that does not answer is not the row's fault: the row waits for it.
func TestWorker_lookupErrorsAreRetriedUntilExpiry(t *testing.T) {
	down := errors.New("db down")
	tests := map[string]struct {
		eventType string
		setup     func(*fakeStore)
	}{
		"settings":   {eventTrainerReply, func(f *fakeStore) { f.settingsErr = down }},
		"identity":   {eventTrainerReply, func(f *fakeStore) { f.subjectErr = down }},
		"trainer":    {eventTrainerReply, func(f *fakeStore) { f.trainerErr = down }},
		"assignment": {eventProgramAssigned, func(f *fakeStore) { f.assignmentErr = down }},
		"comment":    {eventTrainerReply, func(f *fakeStore) { f.replyErr = down }},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			store := okStore()
			tt.setup(store)
			h := newHarness(store)
			h.store.queue = []sqlc.ClaimNotificationRow{claimed(t, tt.eventType, 8)}

			h.runOnce(t)

			if h.sender.calls != 0 || len(h.store.finished) != 0 || len(h.store.retried) != 1 ||
				h.store.retried[0].LastError != "lookup error" {
				t.Fatalf("calls = %d, finished = %+v, retried = %+v", h.sender.calls, h.store.finished, h.store.retried)
			}
		})
	}
}

func TestWorker_expiresAndPrunes(t *testing.T) {
	h := newHarness(okStore())

	h.runOnce(t)
	h.now = testNow.Add(59 * time.Minute)
	h.runOnce(t)
	h.now = testNow.Add(time.Hour)
	h.runOnce(t)

	want := sqlc.ExpireNotificationsParams{Now: testNow, ProgramCutoff: testNow.Add(-48 * time.Hour), DelayedCutoff: testNow.Add(-49 * time.Hour), ReplyCutoff: testNow.Add(-7 * 24 * time.Hour)}
	if len(h.store.expired) != 3 || h.store.expired[0] != want {
		t.Fatalf("expired = %+v", h.store.expired)
	}
	wantPrunes := []time.Time{testNow.Add(-30 * 24 * time.Hour), testNow.Add(time.Hour - 30*24*time.Hour)}
	if !slices.Equal(h.store.pruned, wantPrunes) {
		t.Fatalf("pruned = %v, want %v", h.store.pruned, wantPrunes)
	}
}

func TestWorker_withoutSenderClaimsNothing(t *testing.T) {
	store := okStore()
	store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, 1)}
	w := newWorker(store, nil, nil)

	ok, err := w.RunOnce(context.Background())

	if err != nil || ok || len(store.claims) != 0 {
		t.Fatalf("RunOnce = %v, %v with %d claims", ok, err, len(store.claims))
	}
	if w.Sends() {
		t.Fatal("Sends() = true without a sender")
	}
	if len(store.expired) != 1 || len(store.pruned) != 1 {
		t.Fatal("rows must still expire and be pruned without a sender")
	}
}

const testWait = 5 * time.Second

func receive(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(testWait):
		t.Fatal(what)
	}
}

// The loop takes the next row at once while rows remain: with an hour between polls all
// of them are sent anyway.
func TestWorker_startDrainsTheQueue(t *testing.T) {
	store := okStore()
	for range 3 {
		store.queue = append(store.queue, claimed(t, eventTrainerReply, 1))
	}
	delivered := make(chan struct{}, 3)
	sender := &fakeSender{send: func(context.Context, int) error { delivered <- struct{}{}; return nil }}
	w := newWorker(store, sender, nil)
	w.interval = time.Hour

	w.Start(context.Background())
	for range 3 {
		receive(t, delivered, "the queue was not drained")
	}
	ctx, cancel := context.WithTimeout(context.Background(), testWait)
	defer cancel()
	if err := w.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if len(store.sent) != 3 {
		t.Fatalf("marked sent = %d, want 3", len(store.sent))
	}
}

func TestWorker_stopLetsTheSendInFlightFinishAndClaimsNoMore(t *testing.T) {
	store := okStore()
	store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, 1), claimed(t, eventTrainerReply, 1)}
	entered, release := make(chan struct{}, 2), make(chan struct{})
	var sendCtxErr error
	sender := &fakeSender{send: func(ctx context.Context, _ int) error {
		entered <- struct{}{}
		<-release
		sendCtxErr = ctx.Err()
		return nil
	}}
	w := newWorker(store, sender, nil)
	lifetime, stop := context.WithCancel(context.Background())
	w.Start(lifetime)
	receive(t, entered, "the send did not start")

	stop()
	closed := make(chan error, 1)
	go func() { closed <- w.Close(context.Background()) }()
	select {
	case err := <-closed:
		t.Fatalf("Close returned during the send: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)

	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(testWait):
		t.Fatal("Close did not return")
	}
	if sendCtxErr != nil {
		t.Fatalf("the send in flight was cancelled: %v", sendCtxErr)
	}
	if len(store.sent) != 1 || len(store.claims) != 1 {
		t.Fatalf("sent = %d, claims = %d, want the first marked and no further claim", len(store.sent), len(store.claims))
	}
}

func TestWorker_closeDeadlineCancelsTheSend(t *testing.T) {
	store := okStore()
	store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, 1)}
	entered, returned := make(chan struct{}, 1), make(chan struct{})
	sender := &fakeSender{send: func(ctx context.Context, _ int) error {
		entered <- struct{}{}
		<-ctx.Done()
		defer close(returned)
		return ctx.Err()
	}}
	w := newWorker(store, sender, nil)
	w.Start(context.Background())
	receive(t, entered, "the send did not start")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := w.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close = %v, want context.Canceled", err)
	}
	select {
	case <-returned:
	default:
		t.Fatal("the send kept running after Close gave up")
	}
	if err := w.Close(context.Background()); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestWorker_closeWithoutStart(t *testing.T) {
	var missing *Worker
	for _, w := range []*Worker{missing, newWorker(okStore(), nil, nil)} {
		if err := w.Close(context.Background()); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
}

// The mark fails after Telegram accepted the message. The worker keeps trying to write it
// and never sends it again, also when the lease ends and the row is claimed once more.
func TestWorker_failedMarkIsRetriedWithoutSendingAgain(t *testing.T) {
	down := errors.New("db down")
	row := claimed(t, eventTrainerReply, 1)
	again := row
	again.Attempts = 2
	h := newHarness(okStore())
	h.store.queue = []sqlc.ClaimNotificationRow{row}
	h.store.markErrs = []error{down, down}

	h.runOnce(t)                   // sends; the mark fails
	h.runOnce(t)                   // the retried mark fails too
	h.now = testNow.Add(time.Hour) // the lease has ended
	h.store.markErrs = []error{down}
	h.store.queue = []sqlc.ClaimNotificationRow{again}
	h.runOnce(t) // retried mark fails, the row is claimed again
	h.runOnce(t)

	if h.sender.calls != 1 {
		t.Fatalf("sends = %d, want 1", h.sender.calls)
	}
	if len(h.store.sent) == 0 || h.store.sent[len(h.store.sent)-1].Attempts != 2 {
		t.Fatalf("sent marks = %+v, want the row marked for its latest claim", h.store.sent)
	}
	if !h.store.sent[0].SentAt.Time.Equal(testNow) {
		t.Errorf("sent_at = %v, want the time of the send", h.store.sent[0].SentAt.Time)
	}
}

// A mark the fence refused (the row moved while in flight) is remembered too.
func TestWorker_refusedMarkDoesNotSendAgain(t *testing.T) {
	row := claimed(t, eventTrainerReply, 1)
	again := row
	again.Attempts = 2
	h := newHarness(okStore())
	h.store.queue = []sqlc.ClaimNotificationRow{row}
	h.store.fenced = true
	h.runOnce(t)
	h.store.fenced = false
	h.store.queue = []sqlc.ClaimNotificationRow{again}

	h.runOnce(t)

	if h.sender.calls != 1 || len(h.store.sent) != 1 || h.store.sent[0].Attempts != 2 {
		t.Fatalf("sends = %d, sent marks = %+v", h.sender.calls, h.store.sent)
	}
}

// The lease runs from the claim, not from before the housekeeping, and neither step can
// hang the worker.
func TestWorker_leaseStartsAtTheClaimAndTheStepsHaveDeadlines(t *testing.T) {
	h := newHarness(okStore())
	h.store.onExpire = func() { h.now = testNow.Add(30 * time.Second) }
	h.store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, 1)}

	h.runOnce(t)

	claim := h.store.claims[0]
	if !claim.Now.Equal(testNow.Add(30*time.Second)) || !claim.LeaseUntil.Equal(claim.Now.Add(claimLease)) {
		t.Errorf("claim = %+v", claim)
	}
	for _, call := range []string{"expire", "prune", "claim"} {
		if d, ok := h.store.deadlines[call]; !ok || d <= 0 || d > 5*time.Second {
			t.Errorf("%s deadline = %v (%v), want a short one", call, d, ok)
		}
	}
}

// Close that runs out of time returns only when the worker has stopped, with the outcome
// written, so the caller may close the pool.
func TestWorker_closeDeadlineStillMarksAndWaits(t *testing.T) {
	tests := map[string]struct {
		accepted      bool
		sent, retried int
	}{"accepted": {true, 1, 0}, "cancelled": {false, 0, 1}}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			store := okStore()
			store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, 1)}
			entered, cancelled, release := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
			sender := &fakeSender{send: func(ctx context.Context, _ int) error {
				entered <- struct{}{}
				<-ctx.Done()
				close(cancelled)
				<-release
				if tt.accepted {
					return nil
				}
				return ctx.Err()
			}}
			w := newWorker(store, sender, nil)
			w.Start(context.Background())
			receive(t, entered, "the send did not start")
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			closed := make(chan error, 1)
			go func() { closed <- w.Close(ctx) }()
			receive(t, cancelled, "the send was not cancelled")
			select {
			case <-closed:
				t.Fatal("Close returned while the worker was still running")
			case <-time.After(100 * time.Millisecond):
			}
			close(release)

			select {
			case err := <-closed:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("Close = %v, want context.Canceled", err)
				}
			case <-time.After(testWait):
				t.Fatal("Close did not return")
			}
			store.mu.Lock()
			defer store.mu.Unlock()
			if len(store.sent) != tt.sent || len(store.retried) != tt.retried {
				t.Fatalf("sent = %d, retried = %d", len(store.sent), len(store.retried))
			}
		})
	}
}

// The mark of the message in flight fails and the process is stopping: the worker writes
// it once more on the way out, or the next instance would send the message again.
func TestWorker_stopWritesTheMarkThatFailed(t *testing.T) {
	store := okStore()
	store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, 1)}
	store.markErrs = []error{errors.New("db blip")}
	entered, release := make(chan struct{}, 1), make(chan struct{})
	sender := &fakeSender{send: func(context.Context, int) error {
		entered <- struct{}{}
		<-release
		return nil
	}}
	w := newWorker(store, sender, nil)
	lifetime, stop := context.WithCancel(context.Background())
	w.Start(lifetime)
	receive(t, entered, "the send did not start")
	stop()
	close(release)
	ctx, cancel := context.WithTimeout(context.Background(), testWait)
	defer cancel()

	if err := w.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.sent) != 1 || len(store.claims) != 1 {
		t.Fatalf("sent marks = %d, claims = %d, want the row marked before the worker stopped", len(store.sent), len(store.claims))
	}
}
