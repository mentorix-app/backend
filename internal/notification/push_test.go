package notification

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"mentorix-backend/internal/apns"
	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

// fakePush answers by device token; a token without an answer is accepted.
type fakePush struct {
	mu      sync.Mutex
	sent    []apns.Notification
	answers map[string]pushAnswer
	// during, when set, runs inside each call.
	during func(ctx context.Context, n apns.Notification) error
}

type pushAnswer struct {
	res apns.Response
	err error
}

func (f *fakePush) Push(ctx context.Context, n apns.Notification) (apns.Response, error) {
	f.mu.Lock()
	f.sent = append(f.sent, n)
	answer, ok := f.answers[n.DeviceToken]
	during := f.during
	f.mu.Unlock()
	if during != nil {
		if err := during(ctx, n); err != nil {
			return apns.Response{}, err
		}
	}
	if !ok {
		return apns.Response{Status: 200}, nil
	}
	return answer.res, answer.err
}

func (f *fakePush) notifications() []apns.Notification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

var seenAt = testNow.Add(-24 * time.Hour)

func device(token, locale string) sqlc.ListActivePushDevicesRow {
	return sqlc.ListActivePushDevicesRow{ID: pgconv.ToPGUUID(uuid.New()), ApnsEnvironment: "production",
		PushToken: token, Locale: locale, LastSeenAt: seenAt}
}

func answered(status int, reason string) pushAnswer {
	return pushAnswer{res: apns.Response{Status: status, Reason: reason}}
}

func unregistered(at time.Time) pushAnswer {
	return pushAnswer{res: apns.Response{Status: 410, Reason: "Unregistered", UnregisteredAt: at}}
}

var (
	noAnswer     = pushAnswer{err: &apns.TransportError{Timeout: true}}
	accepted     = answered(200, "")
	deadToken    = answered(400, "BadDeviceToken")
	badTopic     = answered(403, "TopicDisallowed")
	serverDown   = answered(503, "Shutdown")
	throttled    = answered(429, "TooManyRequests")
	deadSinceNow = unregistered(testNow)
)

type pushHarness struct {
	*harness
	push *fakePush
}

// newPushHarness has one device per answer, with the tokens "d0", "d1" and so on.
func newPushHarness(store *fakeStore, answers ...pushAnswer) pushHarness {
	push := &fakePush{answers: map[string]pushAnswer{}}
	for i, answer := range answers {
		token := "d" + string(rune('0'+i))
		store.devices = append(store.devices, device(token, "ru"))
		push.answers[token] = answer
	}
	h := &harness{store: store, sender: &fakeSender{}, logs: &syncBuffer{}, now: testNow}
	h.worker = newWorker(store, h.sender, slog.New(slog.NewTextHandler(h.logs, nil)),
		WithClock(func() time.Time { return h.now }), WithPush(push))
	return pushHarness{harness: h, push: push}
}

func (h pushHarness) deletedTokens() []string {
	var out []string
	for _, d := range h.store.deletedDead {
		out = append(out, d.PushToken)
	}
	slices.Sort(out)
	return out
}

func (h pushHarness) one(t *testing.T, row sqlc.ClaimNotificationRow) {
	t.Helper()
	h.store.queue = []sqlc.ClaimNotificationRow{row}
	if !h.runOnce(t) {
		t.Fatal("no row was claimed")
	}
}

func (h pushHarness) assertSent(t *testing.T, channel string) {
	t.Helper()
	if len(h.store.sent) != 1 || *h.store.sent[0].Channel != channel || len(h.store.retried)+len(h.store.finished) != 0 {
		t.Fatalf("sent = %+v, retried = %+v, finished = %+v, want sent by %s", h.store.sent, h.store.retried, h.store.finished, channel)
	}
}

func (h pushHarness) assertRetry(t *testing.T, delay time.Duration, reason string) {
	t.Helper()
	if len(h.store.sent)+len(h.store.finished) != 0 || len(h.store.retried) != 1 ||
		h.store.retried[0].NextAttemptAt.Sub(h.now) != delay || h.store.retried[0].LastError != reason {
		t.Fatalf("sent = %+v, retried = %+v, finished = %+v, want a retry in %v (%s)", h.store.sent, h.store.retried, h.store.finished, delay, reason)
	}
}

func TestPush_devicesWinOverTelegram(t *testing.T) {
	h := newPushHarness(okStore(), accepted)
	row := claimed(t, eventTrainerReply, 1)

	h.one(t, row)

	h.assertSent(t, "push")
	if h.sender.calls != 0 {
		t.Fatalf("telegram calls = %d, want 0", h.sender.calls)
	}
	query := h.store.deviceQuery[0]
	if query.UserID != row.UserID || !query.SeenSince.Equal(testNow.Add(-30*24*time.Hour)) {
		t.Fatalf("device query = %+v, want the recipient and the last 30 days", query)
	}
	n := h.push.notifications()[0]
	id := pgconv.FromPGUUID(row.ID).String()
	if n.ID != id || n.Environment != "production" || n.DeviceToken != "d0" || !n.Expiration.Equal(row.CreatedAt.Add(7*24*time.Hour)) {
		t.Fatalf("notification = %+v", n)
	}
}

func TestPush_withoutDevicesGoesToTelegramOrNowhere(t *testing.T) {
	h := newPushHarness(okStore())
	h.one(t, claimed(t, eventTrainerReply, 1))
	h.assertSent(t, "telegram")

	store := okStore()
	store.subjectErr = pgx.ErrNoRows
	h = newPushHarness(store)
	h.one(t, claimed(t, eventTrainerReply, 1))
	if len(h.store.finished) != 1 || h.store.finished[0].Status != "skipped" || h.store.finished[0].LastError != "no telegram identity" {
		t.Fatalf("finished = %+v", h.store.finished)
	}
}

func TestPush_aBadTelegramIdentityDoesNotStopPush(t *testing.T) {
	store := okStore()
	store.subject = "nope"
	h := newPushHarness(store, accepted)

	h.one(t, claimed(t, eventTrainerReply, 1))

	h.assertSent(t, "push")
}

// Without APNs the devices are not even read: everything goes to Telegram as before.
func TestPush_notConfiguredIgnoresDevices(t *testing.T) {
	store := okStore()
	store.devices = []sqlc.ListActivePushDevicesRow{device("d0", "ru")}
	h := newHarness(store)
	h.store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, 1)}

	h.runOnce(t)

	if len(h.store.deviceQuery) != 0 || len(h.sender.messages) != 1 {
		t.Fatalf("device queries = %d, telegram messages = %d", len(h.store.deviceQuery), len(h.sender.messages))
	}
}

func TestPush_categoryOffSendsNothing(t *testing.T) {
	store := okStore()
	store.settings = &sqlc.GetNotificationSettingsRow{ProgramUpdates: true}
	h := newPushHarness(store, accepted)

	h.one(t, claimed(t, eventTrainerReply, 1))

	if len(h.push.notifications()) != 0 || h.sender.calls != 0 || len(h.store.finished) != 1 {
		t.Fatalf("push = %d, telegram = %d, finished = %+v", len(h.push.notifications()), h.sender.calls, h.store.finished)
	}
}

func payloadOf(t *testing.T, n apns.Notification) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(n.Payload, &out); err != nil {
		t.Fatalf("payload %s: %v", n.Payload, err)
	}
	return out
}

func TestPush_textsDataAndLanguage(t *testing.T) {
	tests := []struct {
		eventType, locale, body string
	}{
		{eventTrainerReply, "ru", "Иван ответил на твою тренировку"},
		{eventTrainerReply, "en-US", "Иван replied to your workout"},
		{eventTrainerReply, "EN", "Иван replied to your workout"},
		{eventTrainerReply, "de", "Иван ответил на твою тренировку"},
		{eventProgramAssigned, "ru_RU", "Новая программа: Сила"},
		{eventProgramAssigned, "en_GB", "New program: Strength"},
		{eventProgramSynced, "ru", "Программа обновлена: Сила"},
		{eventProgramSynced, "en", "Program updated: Strength"},
	}
	for _, tt := range tests {
		t.Run(tt.eventType+" "+tt.locale, func(t *testing.T) {
			h := newPushHarness(okStore())
			h.store.devices = []sqlc.ListActivePushDevicesRow{device("d0", tt.locale)}
			row := claimed(t, tt.eventType, 1)
			var ids map[string]string
			if err := json.Unmarshal(row.Payload, &ids); err != nil {
				t.Fatal(err)
			}

			h.one(t, row)

			want := map[string]any{
				"aps":        map[string]any{"alert": map[string]any{"body": tt.body}, "sound": "default"},
				"type":       tt.eventType,
				"trainer_id": ids["trainer_id"],
			}
			if tt.eventType == eventTrainerReply {
				want["route"] = "/completions/" + ids["completion_id"]
				want["completion_id"] = ids["completion_id"]
			} else {
				want["route"] = "/trainers/" + ids["trainer_id"]
				want["assignment_id"] = ids["assignment_id"]
			}
			// The whole payload: no result and no reply of the trainer.
			if got := payloadOf(t, h.push.notifications()[0]); !reflect.DeepEqual(got, want) {
				t.Fatalf("payload = %v, want %v", got, want)
			}
		})
	}
}

func TestPush_missingAndLongNames(t *testing.T) {
	store := okStore()
	store.trainerErr = pgx.ErrNoRows
	store.assignment.Name, store.assignment.NameRu = "", ""
	h := newPushHarness(store)
	h.store.devices = []sqlc.ListActivePushDevicesRow{device("d0", "ru"), device("d1", "en")}

	h.one(t, claimed(t, eventProgramAssigned, 1))
	h.one(t, claimed(t, eventTrainerReply, 1))

	got := map[string]bool{}
	for _, n := range h.push.notifications() {
		got[payloadOf(t, n)["aps"].(map[string]any)["alert"].(map[string]any)["body"].(string)] = true
	}
	for _, body := range []string{"Новая программа: программа", "New program: program",
		"Тренер ответил на твою тренировку", "Your trainer replied to your workout"} {
		if !got[body] {
			t.Errorf("no body %q in %v", body, got)
		}
	}

	long := okStore()
	long.trainerName = strings.Repeat("Ы", 5000)
	h = newPushHarness(long, accepted)
	h.one(t, claimed(t, eventTrainerReply, 1))
	if size := len(h.push.notifications()[0].Payload); size > 4096 {
		t.Fatalf("payload = %d bytes, want at most 4096", size)
	}
}

func TestPush_answers(t *testing.T) {
	type want struct {
		channel string // "" means a retry
		delay   time.Duration
		reason  string
		deleted []string
	}
	sent := func(channel string, deleted ...string) want { return want{channel: channel, deleted: deleted} }
	again := func(delay time.Duration, reason string, deleted ...string) want {
		return want{delay: delay, reason: reason, deleted: deleted}
	}
	tests := map[string]struct {
		answers []pushAnswer
		want    want
	}{
		"one of three accepted":  {[]pushAnswer{deadToken, accepted, noAnswer}, sent("push", "d0")},
		"accepted beside a 403":  {[]pushAnswer{accepted, badTopic}, sent("push")},
		"all accepted":           {[]pushAnswer{accepted, accepted}, sent("push")},
		"bad token":              {[]pushAnswer{deadToken}, again(0, "apns dead token", "d0")},
		"token not for topic":    {[]pushAnswer{answered(400, "DeviceTokenNotForTopic")}, sent("telegram")},
		"not for topic and dead": {[]pushAnswer{answered(400, "DeviceTokenNotForTopic"), deadToken}, sent("telegram")},
		"one not for the topic":  {[]pushAnswer{answered(400, "DeviceTokenNotForTopic"), accepted}, sent("push")},
		"unregistered":           {[]pushAnswer{deadSinceNow}, again(0, "apns dead token", "d0")},
		"expired token":          {[]pushAnswer{{res: apns.Response{Status: 410, Reason: "ExpiredToken", UnregisteredAt: testNow}}}, again(0, "apns dead token", "d0")},
		"every token dead":       {[]pushAnswer{deadToken, deadSinceNow}, again(0, "apns dead token", "d0", "d1")},
		"registered after 410":   {[]pushAnswer{unregistered(seenAt.Add(-time.Millisecond))}, again(30*time.Second, "apns 410 Unregistered")},
		"410 without timestamp":  {[]pushAnswer{answered(410, "Unregistered")}, again(30*time.Second, "apns 410 Unregistered")},
		"410 of another kind":    {[]pushAnswer{answered(410, "")}, again(30*time.Second, "apns 410")},
		"500":                    {[]pushAnswer{answered(500, "InternalServerError")}, again(15*time.Minute, "apns 500 InternalServerError")},
		"503 and a dead token":   {[]pushAnswer{deadToken, serverDown}, again(15*time.Minute, "apns 503 Shutdown", "d0")},
		"429":                    {[]pushAnswer{throttled}, again(30*time.Second, "apns 429 TooManyRequests")},
		"no answer":              {[]pushAnswer{noAnswer}, again(30*time.Second, "apns timeout")},
		"idle timeout":           {[]pushAnswer{answered(400, "IdleTimeout")}, again(30*time.Second, "apns 400 IdleTimeout")},
		"403":                    {[]pushAnswer{badTopic}, sent("telegram")},
		"expired provider token": {[]pushAnswer{answered(403, "ExpiredProviderToken")}, sent("telegram")},
		"token updates":          {[]pushAnswer{answered(429, "TooManyProviderTokenUpdates")}, sent("telegram")},
		"bad topic":              {[]pushAnswer{answered(400, "BadTopic")}, sent("telegram")},
		"payload too large":      {[]pushAnswer{answered(413, "PayloadTooLarge")}, sent("telegram")},
		"bad path":               {[]pushAnswer{answered(404, "BadPath")}, sent("telegram")},
		// With our settings in doubt nothing is deleted.
		"403 and a dead token": {[]pushAnswer{deadToken, badTopic}, sent("telegram")},
		// The push may have arrived: Telegram would show the event twice.
		"403 and no answer": {[]pushAnswer{badTopic, noAnswer}, again(30*time.Second, "apns 403 TopicDisallowed")},
		"403 and a 503":     {[]pushAnswer{badTopic, serverDown}, again(30*time.Second, "apns 403 TopicDisallowed")},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newPushHarness(okStore(), tt.answers...)

			h.one(t, claimed(t, eventTrainerReply, 1))

			if tt.want.channel != "" {
				h.assertSent(t, tt.want.channel)
			} else {
				h.assertRetry(t, tt.want.delay, tt.want.reason)
			}
			if wantCalls := map[string]int{"telegram": 1}[tt.want.channel]; h.sender.calls != wantCalls {
				t.Errorf("telegram calls = %d, want %d", h.sender.calls, wantCalls)
			}
			if got := h.deletedTokens(); !slices.Equal(got, tt.want.deleted) {
				t.Errorf("deleted = %v, want %v", got, tt.want.deleted)
			}
			for _, d := range h.store.deletedDead {
				if !d.SeenBefore.Equal(seenAt) || d.ApnsEnvironment != "production" {
					t.Errorf("delete = %+v, want it bound to the registration that was read", d)
				}
			}
		})
	}
}

func TestPush_configurationErrorsAreLoggedAsErrors(t *testing.T) {
	notForTopic := answered(400, "DeviceTokenNotForTopic")
	for _, answers := range [][]pushAnswer{{badTopic}, {accepted, badTopic}, {accepted, notForTopic}} {
		h := newPushHarness(okStore(), answers...)

		h.one(t, claimed(t, eventTrainerReply, 1))

		if !strings.Contains(h.logs.String(), "level=ERROR") || !strings.Contains(h.logs.String(), "Topic") {
			t.Fatalf("log = %s", h.logs.String())
		}
	}
}

func TestPush_configurationErrorWithoutAUsableTelegramWaits(t *testing.T) {
	refused := func(context.Context, int) error { return &tgbotapi.Error{Code: 403} }
	tests := map[string]struct {
		setup  func(pushHarness)
		reason string
	}{
		"no telegram identity": {func(h pushHarness) { h.store.subjectErr = pgx.ErrNoRows }, "apns 403 TopicDisallowed"},
		"bot blocked":          {func(h pushHarness) { h.sender.send = refused }, "telegram 403"},
		"no bot token":         {func(h pushHarness) { h.worker.sender = nil }, "apns 403 TopicDisallowed"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newPushHarness(okStore(), badTopic)
			tt.setup(h)

			h.one(t, claimed(t, eventTrainerReply, 1))

			h.assertRetry(t, 30*time.Second, tt.reason)
			if len(h.store.deletedDead) != 0 {
				t.Errorf("deleted = %v", h.deletedTokens())
			}
		})
	}
}

func TestPush_afterEveryTokenDiedTheNextAttemptUsesTelegram(t *testing.T) {
	h := newPushHarness(okStore(), deadToken, deadSinceNow)
	row := claimed(t, eventTrainerReply, 1)
	h.one(t, row)

	row.Attempts = 2
	h.store.retried = nil
	h.one(t, row)

	h.assertSent(t, "telegram")
	if len(h.push.notifications()) != 2 {
		t.Fatalf("push calls = %d, want only the first attempt's", len(h.push.notifications()))
	}
}

// An immediate retry would send to the same dead token again, over and over.
func TestPush_aDeadDeviceThatCannotBeDeletedWaits(t *testing.T) {
	store := okStore()
	store.deleteDevErr = errors.New("db down")
	h := newPushHarness(store, deadToken)

	h.one(t, claimed(t, eventTrainerReply, 1))

	h.assertRetry(t, 30*time.Second, "apns dead token")
}

func TestPush_deviceLookupErrorIsRetried(t *testing.T) {
	store := okStore()
	store.devicesErr = errors.New("db down")
	h := newPushHarness(store)

	h.one(t, claimed(t, eventTrainerReply, 1))

	h.assertRetry(t, 30*time.Second, "lookup error")
	if h.sender.calls != 0 {
		t.Fatal("sent to Telegram without knowing the devices")
	}
}

func TestPush_devicesAreSentToInParallel(t *testing.T) {
	h := newPushHarness(okStore(), accepted, accepted, accepted, accepted, accepted)
	var inside sync.WaitGroup
	inside.Add(5)
	all := make(chan struct{})
	go func() { inside.Wait(); close(all) }()
	h.push.during = func(context.Context, apns.Notification) error {
		inside.Done()
		select {
		case <-all:
			return nil
		case <-time.After(testWait):
			return errors.New("the sends are not parallel")
		}
	}

	h.one(t, claimed(t, eventTrainerReply, 1))

	h.assertSent(t, "push")
}

func TestPush_aPanicInOneSendDoesNotStopTheWorker(t *testing.T) {
	h := newPushHarness(okStore(), accepted)
	h.push.during = func(context.Context, apns.Notification) error { panic("SECRET d0") }

	h.one(t, claimed(t, eventTrainerReply, 1))

	h.assertRetry(t, 30*time.Second, "panic")
	if strings.Contains(h.logs.String(), "SECRET") {
		t.Fatalf("log = %s", h.logs.String())
	}
}

func TestPush_tokensStayOutOfTheLog(t *testing.T) {
	for _, answer := range []pushAnswer{deadToken, badTopic, noAnswer, serverDown} {
		h := newPushHarness(okStore())
		h.store.devices = []sqlc.ListActivePushDevicesRow{device("cafebabe0123456789", "ru")}
		h.push.answers["cafebabe0123456789"] = answer

		h.one(t, claimed(t, eventTrainerReply, 1))

		if strings.Contains(h.logs.String(), "cafebabe") {
			t.Fatalf("log = %s", h.logs.String())
		}
		for _, r := range h.store.retried {
			if strings.Contains(r.LastError, "cafebabe") {
				t.Fatalf("last_error = %q", r.LastError)
			}
		}
	}
}

// userStore gives devices to one user only, so one queue can hold both channels.
type userStore struct {
	*fakeStore
	pushUser sqlc.ClaimNotificationRow
}

func (s userStore) ListActivePushDevices(_ context.Context, arg sqlc.ListActivePushDevicesParams) ([]sqlc.ListActivePushDevicesRow, error) {
	if arg.UserID != s.pushUser.UserID {
		return nil, nil
	}
	return s.devices, nil
}

type mixed struct {
	logs   *syncBuffer
	worker *Worker
	sender *fakeSender
	push   *fakePush
	store  *fakeStore
	now    time.Time
}

// newMixed queues pushRow twice and telegramRow once: push, Telegram, push.
func newMixed(t *testing.T) (*mixed, sqlc.ClaimNotificationRow, sqlc.ClaimNotificationRow) {
	t.Helper()
	pushRow, telegramRow := claimed(t, eventTrainerReply, 1), claimed(t, eventTrainerReply, 1)
	store := okStore()
	store.devices = []sqlc.ListActivePushDevicesRow{device("d0", "ru")}
	m := &mixed{sender: &fakeSender{}, push: &fakePush{answers: map[string]pushAnswer{}}, store: store, now: testNow, logs: &syncBuffer{}}
	m.worker = newWorker(userStore{store, pushRow}, m.sender, slog.New(slog.NewTextHandler(m.logs, nil)),
		WithClock(func() time.Time { return m.now }), WithPush(m.push))
	return m, pushRow, telegramRow
}

func (m *mixed) run(t *testing.T, row sqlc.ClaimNotificationRow) bool {
	t.Helper()
	m.store.queue = []sqlc.ClaimNotificationRow{row}
	ok, err := m.worker.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	return ok
}

// assertDeferred checks the rows put back untried: each write is fenced by the number of
// its claim, which the query takes back.
func (m *mixed) assertDeferred(t *testing.T, reason string, until time.Time, passes int) {
	t.Helper()
	if len(m.store.deferred) != passes {
		t.Fatalf("deferred = %+v, want %d", m.store.deferred, passes)
	}
	for _, d := range m.store.deferred {
		if d.Attempts != 1 || d.LastError != reason || !d.NextAttemptAt.Equal(until) {
			t.Fatalf("deferred = %+v, want the first claim put back until %v (%s)", d, until, reason)
		}
	}
}

func TestPush_telegramPauseDoesNotHoldUpPush(t *testing.T) {
	m, pushRow, telegramRow := newMixed(t)
	m.sender.send = func(context.Context, int) error {
		return &tgbotapi.Error{Code: 429, ResponseParameters: tgbotapi.ResponseParameters{RetryAfter: 60}}
	}
	m.run(t, telegramRow)
	m.logs.buf.Reset()
	m.now = testNow.Add(10 * time.Second)

	if !m.run(t, pushRow) || len(m.push.notifications()) != 1 {
		t.Fatal("the push waited for Telegram")
	}
	for range 6 {
		m.run(t, telegramRow)
	}

	if m.sender.calls != 1 || len(m.store.retried) != 1 {
		t.Fatalf("telegram calls = %d, retried = %+v", m.sender.calls, m.store.retried)
	}
	m.assertDeferred(t, "telegram paused", testNow.Add(time.Minute), 6)
	if strings.Contains(m.logs.String(), "level=WARN") {
		t.Fatalf("a waiting row was logged: %s", m.logs.String())
	}
}

// A push service that does not answer would take 8 seconds of the one worker for every
// push row in the queue.
func TestPush_anUnreachableAPNsDoesNotHoldUpTelegram(t *testing.T) {
	m, pushRow, telegramRow := newMixed(t)
	m.push.answers["d0"] = noAnswer
	m.run(t, pushRow)
	if n := strings.Count(m.logs.String(), "apns paused"); n != 1 {
		t.Fatalf("pause lines = %d: %s", n, m.logs.String())
	}
	m.logs.buf.Reset()

	for range 6 {
		m.run(t, pushRow)
	}
	m.run(t, telegramRow)

	if len(m.push.notifications()) != 1 || len(m.sender.messages) != 1 || len(m.store.retried) != 1 {
		t.Fatalf("push calls = %d, telegram = %d, retried = %+v", len(m.push.notifications()), len(m.sender.messages), m.store.retried)
	}
	m.assertDeferred(t, "apns paused", testNow.Add(30*time.Second), 6)
	if strings.Contains(m.logs.String(), "level=WARN") {
		t.Fatalf("a waiting row was logged: %s", m.logs.String())
	}
	m.now = testNow.Add(30 * time.Second)
	m.run(t, pushRow)
	if len(m.push.notifications()) != 2 {
		t.Fatal("push did not resume")
	}
}

// Putting a row back is not a way to render it: it is rendered on every claim, and a claim
// during a pause leaves the counter that ends a broken row alone.
func TestPush_refusalWhileTelegramIsPausedDoesNotCount(t *testing.T) {
	m, pushRow, telegramRow := newMixed(t)
	m.sender.send = func(context.Context, int) error {
		return &tgbotapi.Error{Code: 429, ResponseParameters: tgbotapi.ResponseParameters{RetryAfter: 60}}
	}
	m.run(t, telegramRow)
	m.push.answers["d0"] = badTopic

	m.run(t, pushRow)

	m.assertDeferred(t, "telegram paused", testNow.Add(time.Minute), 1)
}

// A row already delivered is marked, also when its channel is paused by now.
func TestPush_aDeliveredRowIsNotPutBackByAPause(t *testing.T) {
	m, pushRow, _ := newMixed(t)
	down := errors.New("db down")
	// The mark fails at first and at both later flushes; only the write of the other row works.
	m.store.markErrs = []error{down, down, nil, down}
	m.run(t, pushRow)
	m.push.answers["d0"] = noAnswer
	other := claimed(t, eventTrainerReply, 1)
	other.UserID = pushRow.UserID
	m.run(t, other)
	pushRow.Attempts = 2

	m.run(t, pushRow)

	last := m.store.sent[len(m.store.sent)-1]
	if len(m.store.deferred) != 0 || last.ID != pushRow.ID || last.Attempts != 2 || len(m.push.notifications()) != 2 {
		t.Fatalf("sent = %+v, deferred = %+v", m.store.sent, m.store.deferred)
	}
}

func TestPush_aTimedOutTelegramDoesNotHoldUpPush(t *testing.T) {
	m, pushRow, telegramRow := newMixed(t)
	m.sender.send = func(context.Context, int) error { return context.DeadlineExceeded }
	m.run(t, telegramRow)

	m.run(t, telegramRow)
	m.run(t, pushRow)

	if m.sender.calls != 1 || len(m.push.notifications()) != 1 {
		t.Fatalf("telegram calls = %d, push calls = %d", m.sender.calls, len(m.push.notifications()))
	}
}

// The push and the Telegram message that replaces it share the one send step of 8 seconds.
func TestPush_oneDeadlineForThePushAndTheFallback(t *testing.T) {
	h := newPushHarness(okStore(), badTopic)
	var pushDeadline, telegramDeadline time.Time
	var pushLeft time.Duration
	h.push.during = func(ctx context.Context, _ apns.Notification) error {
		if d, ok := ctx.Deadline(); ok {
			pushDeadline, pushLeft = d, time.Until(d)
		}
		return nil
	}
	h.sender.send = func(ctx context.Context, _ int) error {
		telegramDeadline, _ = ctx.Deadline()
		return nil
	}

	h.one(t, claimed(t, eventTrainerReply, 1))

	h.assertSent(t, "telegram")
	if pushDeadline.IsZero() || pushLeft > sendTimeout || !telegramDeadline.Equal(pushDeadline) {
		t.Fatalf("push deadline in %v, telegram %v, push %v", pushLeft, telegramDeadline, pushDeadline)
	}
}

// Nothing was sent when the request could not be made, so it is not a missing answer:
// Telegram takes over and APNs is not paused.
func TestPush_aRequestThatWasNeverSent(t *testing.T) {
	h := newPushHarness(okStore(), pushAnswer{err: errors.New("apns: cannot sign the provider token")})

	h.one(t, claimed(t, eventTrainerReply, 1))

	h.assertSent(t, "telegram")
	if !h.worker.pushPausedUntil.IsZero() || len(h.store.deletedDead) != 0 || !strings.Contains(h.logs.String(), "level=ERROR") {
		t.Fatalf("paused until %v, deleted %v, log %s", h.worker.pushPausedUntil, h.deletedTokens(), h.logs.String())
	}
}

func TestPush_workerRunsWithoutATelegramBot(t *testing.T) {
	store := okStore()
	store.devices = []sqlc.ListActivePushDevicesRow{device("d0", "ru")}
	push := &fakePush{}
	w := newWorker(store, nil, nil, WithPush(push), WithClock(func() time.Time { return testNow }))
	store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, 1)}

	ok, err := w.RunOnce(context.Background())

	if err != nil || !ok || !w.Sends() || len(store.sent) != 1 || *store.sent[0].Channel != "push" {
		t.Fatalf("RunOnce = %v, %v, sent = %+v", ok, err, store.sent)
	}
	// A linked client without a device waits for a bot token.
	store.devices = nil
	store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, 1)}
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.retried) != 1 || store.retried[0].LastError != "telegram not configured" {
		t.Fatalf("retried = %+v", store.retried)
	}
}

// The mark fails after APNs accepted: the same channel is written later, without a send.
func TestPush_failedMarkKeepsTheChannel(t *testing.T) {
	h := newPushHarness(okStore(), accepted)
	row := claimed(t, eventTrainerReply, 1)
	h.store.markErrs = []error{errors.New("db down"), errors.New("db down")}
	h.one(t, row)
	row.Attempts = 2
	h.one(t, row)

	if len(h.push.notifications()) != 1 || len(h.store.sent) == 0 || *h.store.sent[0].Channel != "push" || h.sender.calls != 0 {
		t.Fatalf("push calls = %d, sent = %+v", len(h.push.notifications()), h.store.sent)
	}
}

// A process that died before the mark sends again: the same collapse id merges the two on
// the screen.
func TestPush_aRepeatAfterACrashHasTheSameCollapseID(t *testing.T) {
	row := claimed(t, eventTrainerReply, 1)
	first := newPushHarness(okStore(), accepted)
	first.store.markErrs = []error{errors.New("killed")}
	first.one(t, row)
	restarted := newPushHarness(okStore(), accepted)
	row.Attempts = 2
	restarted.one(t, row)

	a, b := first.push.notifications()[0], restarted.push.notifications()[0]
	if a.ID != b.ID || a.ID == "" || !a.Expiration.Equal(b.Expiration) {
		t.Fatalf("first = %+v, repeat = %+v", a, b)
	}
}

// The process stops while APNs is slow: the send is cancelled and the row is kept.
func TestPush_shutdownCancelsASlowPush(t *testing.T) {
	store := okStore()
	store.devices = []sqlc.ListActivePushDevicesRow{device("d0", "ru"), device("d1", "ru")}
	store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventTrainerReply, 1)}
	entered := make(chan struct{}, 2)
	push := &fakePush{during: func(ctx context.Context, _ apns.Notification) error {
		entered <- struct{}{}
		<-ctx.Done()
		return &apns.TransportError{Timeout: true}
	}}
	sender := &fakeSender{}
	w := newWorker(store, sender, nil, WithPush(push))
	w.Start(context.Background())
	receive(t, entered, "the push did not start")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := w.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close = %v", err)
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.retried) != 1 || len(store.sent) != 0 || sender.calls != 0 || len(store.deletedDead) != 0 {
		t.Fatalf("retried = %+v, sent = %+v", store.retried, store.sent)
	}
}
