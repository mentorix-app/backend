package notification

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/telegramnotify"
)

const testAppBase = "https://app.example.com"

var (
	testBoard  = uuid.MustParse("33333333-3333-3333-3333-333333333333")
	testRival  = uuid.MustParse("44444444-4444-4444-4444-444444444444")
	testResult = uuid.MustParse("55555555-5555-5555-5555-555555555555")

	boardEventTypes = []string{eventLeaderboardNew, eventLeaderboardOvertaken, eventLeaderboardReactions}
)

// boardStore is a leaderboard "Fran" where Дмитрий Петров is above the recipient, who is
// fourth and has new fires from Анна and two others.
func boardStore(recipient uuid.UUID) *fakeStore {
	store := okStore()
	store.board = sqlc.GetLeaderboardNoticeRow{Title: "Fran", TakesPart: true}
	store.standings = []sqlc.ListLeaderboardNoticeStandingsRow{
		{ClientUserID: pgconv.ToPGUUID(testRival), DisplayName: "Дмитрий Петров", HasResult: true, Place: 1},
		{ClientUserID: pgconv.ToPGUUID(recipient), DisplayName: "Я", HasResult: true, Place: 4},
	}
	store.fires = newFires{names: []string{"Анна", "Борис", "Вера"}}
	return store
}

func boardRow(t *testing.T, eventType string) sqlc.ClaimNotificationRow {
	t.Helper()
	var payload any
	switch eventType {
	case eventLeaderboardNew:
		payload = LeaderboardNew{LeaderboardID: testBoard}
	case eventLeaderboardOvertaken:
		payload = LeaderboardOvertaken{LeaderboardID: testBoard, ByUserID: testRival}
	default:
		payload = LeaderboardReactions{LeaderboardID: testBoard, ResultID: testResult,
			Since: testNow.Add(-2 * time.Hour), Until: testNow.Add(-time.Minute)}
	}
	row := claimed(t, eventType, 1)
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	row.EventType, row.Payload = eventType, body
	return row
}

func boardSetup(t *testing.T, eventType string, opts ...Option) (*harness, sqlc.ClaimNotificationRow) {
	t.Helper()
	row := boardRow(t, eventType)
	store := boardStore(pgconv.FromPGUUID(row.UserID))
	store.queue = []sqlc.ClaimNotificationRow{row}
	h := newHarness(store)
	for _, opt := range opts {
		opt(h.worker)
	}
	return h, row
}

func TestWorker_leaderboardTelegramTexts(t *testing.T) {
	want := map[string]string{
		eventLeaderboardNew:       "🏆 Новый комплекс: Fran",
		eventLeaderboardOvertaken: "Дмитрий Петров теперь выше тебя в Fran. Твоё место: 4",
		eventLeaderboardReactions: "🔥 Твой результат в Fran оценили: Анна и ещё 2",
	}
	for _, eventType := range boardEventTypes {
		t.Run(eventType, func(t *testing.T) {
			h, _ := boardSetup(t, eventType)
			h.runOnce(t)
			if len(h.sender.messages) != 1 || h.sender.messages[0].text != want[eventType] {
				t.Fatalf("messages = %+v, deferred %+v, finished %+v", h.sender.messages, h.store.deferred, h.store.finished)
			}
			if h.sender.messages[0].buttons != nil {
				t.Errorf("a button without the setting: %+v", h.sender.messages[0].buttons)
			}
		})
		t.Run(eventType+" with the link", func(t *testing.T) {
			h, _ := boardSetup(t, eventType, WithAppLinkBase(testAppBase))
			h.runOnce(t)
			button := telegramnotify.LinkButton{Text: "Открыть в приложении", URL: testAppBase + "/open/arena/" + testBoard.String()}
			if len(h.sender.messages) != 1 || !slices.Equal(h.sender.messages[0].buttons, []telegramnotify.LinkButton{button}) {
				t.Fatalf("messages = %+v", h.sender.messages)
			}
		})
	}
}

func TestWorker_theOtherEventsGetNoButton(t *testing.T) {
	for _, eventType := range []string{eventProgramAssigned, eventProgramSynced, eventTrainerReply} {
		h := newHarness(okStore())
		WithAppLinkBase(testAppBase)(h.worker)
		h.store.queue = []sqlc.ClaimNotificationRow{claimed(t, eventType, 1)}
		h.runOnce(t)
		if len(h.sender.messages) != 1 || h.sender.messages[0].buttons != nil {
			t.Errorf("%s: %+v", eventType, h.sender.messages)
		}
	}
}

func TestPush_leaderboardTextsAndData(t *testing.T) {
	want := map[string][2]string{
		eventLeaderboardNew: {"🏆 Новый комплекс: Fran", "🏆 New workout: Fran"},
		eventLeaderboardOvertaken: {"Дмитрий Петров теперь выше тебя в Fran. Твоё место: 4",
			"Дмитрий Петров is now above you in Fran. Your place: 4"},
		eventLeaderboardReactions: {"🔥 Твой результат в Fran оценили: Анна и ещё 2",
			"🔥 Fire for your result in Fran: Анна and 2 more"},
	}
	for _, eventType := range boardEventTypes {
		t.Run(eventType, func(t *testing.T) {
			row := boardRow(t, eventType)
			store := boardStore(pgconv.FromPGUUID(row.UserID))
			store.devices = []sqlc.ListActivePushDevicesRow{device("ru-token", "ru"), device("en-token", "en-GB")}
			h := newPushHarness(store)
			h.one(t, row)
			h.assertSent(t, channelPush)

			sent := h.push.notifications()
			if len(sent) != 2 {
				t.Fatalf("pushes = %d", len(sent))
			}
			for _, n := range sent {
				data := payloadOf(t, n)
				body := data["aps"].(map[string]any)["alert"].(map[string]any)["body"]
				expected := want[eventType][0]
				if n.DeviceToken == "en-token" {
					expected = want[eventType][1]
				}
				if body != expected {
					t.Errorf("%s body = %q, want %q", n.DeviceToken, body, expected)
				}
				if data["type"] != eventType || data["route"] != "/arena/"+testBoard.String() ||
					data["leaderboard_id"] != testBoard.String() || len(data) != 4 {
					t.Errorf("data = %v", data)
				}
				// A delayed row lives 48 hours from when it is due, not from when it was written.
				ttl := 48 * time.Hour
				if eventType != eventLeaderboardOvertaken {
					ttl += time.Hour
				}
				if !n.Expiration.Equal(row.CreatedAt.Add(ttl)) {
					t.Errorf("expiration = %v, want %v after the row", n.Expiration.Sub(row.CreatedAt), ttl)
				}
			}
		})
	}
}

func TestWorker_fireCounts(t *testing.T) {
	long := strings.Repeat("я", 150)
	for name, tc := range map[string]struct {
		names  []string
		ru, en string
	}{
		"one":                {[]string{"Анна"}, "Анна", "Анна"},
		"two":                {[]string{"Анна", "Борис"}, "Анна и ещё 1", "Анна and 1 more"},
		"many":               {append([]string{"Анна"}, make([]string, 20)...), "Анна и ещё 20", "Анна and 20 more"},
		"a name is missing":  {[]string{" ", ""}, "Атлет и ещё 1", "An athlete and 1 more"},
		"a long name is cut": {[]string{long}, long[:200] + "…", long[:200] + "…"},
	} {
		t.Run(name, func(t *testing.T) {
			row := boardRow(t, eventLeaderboardReactions)
			store := boardStore(pgconv.FromPGUUID(row.UserID))
			store.fires = newFires{names: tc.names}
			store.devices = []sqlc.ListActivePushDevicesRow{device("t", "en")}
			h := newPushHarness(store)
			h.one(t, row)
			body := payloadOf(t, h.push.notifications()[0])["aps"].(map[string]any)["alert"].(map[string]any)["body"]
			if want := "🔥 Fire for your result in Fran: " + tc.en; body != want {
				t.Errorf("en = %q, want %q", body, want)
			}

			th := newHarness(store)
			store.devices, store.queue = nil, []sqlc.ClaimNotificationRow{row}
			th.runOnce(t)
			if want := "🔥 Твой результат в Fran оценили: " + tc.ru; th.sender.messages[0].text != want {
				t.Errorf("ru = %q, want %q", th.sender.messages[0].text, want)
			}
		})
	}
}

func TestWorker_fireMessageReadsItsOwnWindow(t *testing.T) {
	h, row := boardSetup(t, eventLeaderboardReactions)
	h.runOnce(t)
	want := fireWindow{resultID: testResult, ownerID: pgconv.FromPGUUID(row.UserID),
		since: testNow.Add(-2 * time.Hour), until: testNow.Add(-time.Minute)}
	if len(h.store.fireQueries) != 1 || h.store.fireQueries[0] != want {
		t.Errorf("queries = %+v, want %+v", h.store.fireQueries, want)
	}
}

// The claim compares with the worker's clock and the fires are dated by the database's. A
// message claimed before the database reached its end waits, or a fire could still be
// dated inside it after it was counted.
func TestWorker_fireMessageWaitsForTheDatabaseClock(t *testing.T) {
	for name, tc := range map[string]struct{ early, wait time.Duration }{
		"well before":   {time.Minute, time.Minute},
		"a hair before": {time.Microsecond, time.Second},
	} {
		h, _ := boardSetup(t, eventLeaderboardReactions)
		h.store.fires = newFires{early: tc.early}
		h.runOnce(t)
		if len(h.sender.messages) != 0 || len(h.store.finished) != 0 {
			t.Fatalf("%s: ended: %+v %+v", name, h.sender.messages, h.store.finished)
		}
		if len(h.store.deferred) != 1 || !h.store.deferred[0].NextAttemptAt.Equal(testNow.Add(tc.wait)) {
			t.Errorf("%s: deferred = %+v", name, h.store.deferred)
		}
	}
}

func TestWorker_leaderboardRowsThatNoLongerHold(t *testing.T) {
	off := func(s *fakeStore) { s.boardErr = pgx.ErrNoRows }
	left := func(s *fakeStore) { s.board.TakesPart = false }
	all := boardEventTypes
	overtakenOnly := []string{eventLeaderboardOvertaken}
	for name, tc := range map[string]struct {
		events []string
		change func(*fakeStore)
		reason string
	}{
		"leaderboard off":      {all, off, "leaderboard off"},
		"recipient left":       {all, left, "not taking part"},
		"own result deleted":   {overtakenOnly, func(s *fakeStore) { s.standings[1].HasResult = false }, "no result"},
		"recipient not listed": {overtakenOnly, func(s *fakeStore) { s.standings = s.standings[:1] }, "no result"},
		"other athlete left":   {overtakenOnly, func(s *fakeStore) { s.standings = s.standings[1:] }, "other athlete gone"},
		"other result deleted": {overtakenOnly, func(s *fakeStore) { s.standings[0].HasResult = false }, "other athlete gone"},
		"equal is not below":   {overtakenOnly, func(s *fakeStore) { s.standings[0].Place = 4 }, "not overtaken"},
		"back above":           {overtakenOnly, func(s *fakeStore) { s.standings[0].Place = 5 }, "not overtaken"},
		"no new fire is left":  {[]string{eventLeaderboardReactions}, func(s *fakeStore) { s.fires = newFires{} }, "no reactions"},
	} {
		for _, eventType := range tc.events {
			t.Run(name+" "+eventType, func(t *testing.T) {
				h, _ := boardSetup(t, eventType)
				tc.change(h.store)
				h.runOnce(t)
				if len(h.sender.messages) != 0 {
					t.Fatalf("sent %+v", h.sender.messages)
				}
				if len(h.store.finished) != 1 || h.store.finished[0].Status != statusSkipped || h.store.finished[0].LastError != tc.reason {
					t.Errorf("finished = %+v, want skipped: %s", h.store.finished, tc.reason)
				}
			})
		}
	}
}

func TestWorker_leaderboardCategorySwitchedOff(t *testing.T) {
	on := sqlc.GetNotificationSettingsRow{TrainerReplies: true, ProgramUpdates: true,
		LeaderboardNew: true, LeaderboardOvertaken: true, LeaderboardReactions: true}
	for _, eventType := range boardEventTypes {
		settings := on
		switch eventType {
		case eventLeaderboardNew:
			settings.LeaderboardNew = false
		case eventLeaderboardOvertaken:
			settings.LeaderboardOvertaken = false
		default:
			settings.LeaderboardReactions = false
		}
		for _, channel := range []string{channelTelegram, channelPush} {
			row := boardRow(t, eventType)
			store := boardStore(pgconv.FromPGUUID(row.UserID))
			store.settings, store.queue = &settings, []sqlc.ClaimNotificationRow{row}
			if channel == channelPush {
				store.devices = []sqlc.ListActivePushDevicesRow{device("t", "ru")}
			}
			h := newPushHarness(store)
			h.one(t, row)
			if len(h.push.notifications()) != 0 || len(h.sender.messages) != 0 ||
				len(store.finished) != 1 || store.finished[0].LastError != "category off" {
				t.Errorf("%s %s: finished %+v", eventType, channel, store.finished)
			}
		}
	}
}

func TestWorker_leaderboardLookupErrorsAreRetried(t *testing.T) {
	down := errors.New("database down")
	for name, tc := range map[string]struct {
		eventType string
		change    func(*fakeStore)
	}{
		"leaderboard": {eventLeaderboardNew, func(s *fakeStore) { s.boardErr = down }},
		"standings":   {eventLeaderboardOvertaken, func(s *fakeStore) { s.standingsErr = down }},
		"fires":       {eventLeaderboardReactions, func(s *fakeStore) { s.firesErr = down }},
	} {
		h, _ := boardSetup(t, tc.eventType)
		tc.change(h.store)
		if _, err := h.worker.RunOnce(context.Background()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(h.store.retried) != 1 || len(h.sender.messages) != 0 {
			t.Errorf("%s: retried = %+v", name, h.store.retried)
		}
	}
}
