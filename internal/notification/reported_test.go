package notification

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

var testAthlete = uuid.New()

func reportedRow(t *testing.T) (sqlc.ClaimNotificationRow, *fakeStore) {
	t.Helper()
	body, err := json.Marshal(LeaderboardReported{
		LeaderboardID: testBoard, AthleteUserID: testAthlete, ResultID: testResult, ReportID: uuid.New(),
	})
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	row := claimed(t, eventTrainerReply, 1)
	row.EventType, row.Payload = eventLeaderboardReported, body
	store := okStore()
	store.reported = sqlc.GetLeaderboardReportedNoticeRow{Title: "Fran", DisplayName: "Игорь С."}
	// Every category is off: a report has no switch.
	store.settings = &sqlc.GetNotificationSettingsRow{}
	store.queue = []sqlc.ClaimNotificationRow{row}
	return row, store
}

func TestWorker_leaderboardReportedGoesToTelegramEvenWithAPhone(t *testing.T) {
	row, store := reportedRow(t)
	store.devices = []sqlc.ListActivePushDevicesRow{device("t", "ru")}
	h := newPushHarness(store)
	h.one(t, row)

	if len(h.push.notifications()) != 0 || len(store.deviceQuery) != 0 {
		t.Errorf("pushes = %+v", h.push.notifications())
	}
	if len(h.sender.messages) != 1 || h.sender.messages[0].text != "⚑ Жалоба на результат в Fran: Игорь С." ||
		len(h.sender.messages[0].buttons) != 0 {
		t.Fatalf("messages = %+v", h.sender.messages)
	}
	want := sqlc.GetLeaderboardReportedNoticeParams{
		LeaderboardID: pgconv.ToPGUUID(testBoard), AthleteUserID: pgconv.ToPGUUID(testAthlete), RecipientUserID: row.UserID,
	}
	if store.reportedQuery != want {
		t.Errorf("query = %+v", store.reportedQuery)
	}
}

func TestWorker_leaderboardReportedThatIsNotSent(t *testing.T) {
	for name, tc := range map[string]struct {
		change         func(*fakeStore)
		status, reason string
	}{
		"nothing open": {func(s *fakeStore) { s.reportedErr = pgx.ErrNoRows }, statusSkipped, "no open report"},
		"no telegram": {func(s *fakeStore) {
			s.subjectErr = pgx.ErrNoRows
			s.devices = []sqlc.ListActivePushDevicesRow{device("t", "ru")}
		}, statusSkipped, "no telegram identity"},
	} {
		t.Run(name, func(t *testing.T) {
			row, store := reportedRow(t)
			tc.change(store)
			h := newPushHarness(store)
			h.one(t, row)
			if len(h.sender.messages) != 0 || len(h.push.notifications()) != 0 || len(store.finished) != 1 ||
				store.finished[0].Status != tc.status || store.finished[0].LastError != tc.reason {
				t.Errorf("finished = %+v", store.finished)
			}
		})
	}
}

func TestWorker_leaderboardReportedLookupErrorIsRetried(t *testing.T) {
	row, store := reportedRow(t)
	store.reportedErr = errors.New("database down")
	h := newPushHarness(store)
	h.one(t, row)
	if len(h.sender.messages) != 0 || len(store.finished) != 0 || len(store.retried) != 1 {
		t.Errorf("finished %+v, retried %+v", store.finished, store.retried)
	}
}
