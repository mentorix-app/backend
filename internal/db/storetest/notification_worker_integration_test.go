//go:build integration

package storetest

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/notification"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/telegramnotify"
	"mentorix-backend/internal/workoutcomment"
)

type telegramMessage struct {
	chatID int64
	text   string
}

// recordingTelegram stands for Telegram. during, when set, runs inside each send.
type recordingTelegram struct {
	mu       sync.Mutex
	messages []telegramMessage
	during   func()
}

func (r *recordingTelegram) SendMessage(_ context.Context, chatID int64, text string, _ ...telegramnotify.LinkButton) error {
	if r.during != nil {
		r.during()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages = append(r.messages, telegramMessage{chatID, text})
	return nil
}

// testClock is the worker's clock. It starts just ahead of the database clock, so rows
// written now are due.
type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time { return c.now }

func newWorkerUnderTest(pool *pgxpool.Pool) (*notification.Worker, *recordingTelegram, *testClock) {
	sender := &recordingTelegram{}
	clock := &testClock{now: time.Now().Add(time.Second)}
	return notification.NewWorker(pool, sender, nil, notification.WithClock(clock.Now)), sender, clock
}

// drainOutbox runs the worker until nothing is due.
func drainOutbox(t *testing.T, w *notification.Worker) {
	t.Helper()
	for range 20 {
		claimed, err := w.RunOnce(context.Background())
		if err != nil {
			t.Fatalf("RunOnce: %v", err)
		}
		if !claimed {
			return
		}
	}
	t.Fatal("the outbox did not drain")
}

func assertRow(t *testing.T, row outboxRow, status, lastError string) {
	t.Helper()
	if row.status != status || row.lastError != lastError {
		t.Fatalf("row %s = %s %q, want %s %q", row.eventType, row.status, row.lastError, status, lastError)
	}
}

func TestNotificationWorker_sendsTheThreeEventsWithoutHoldingAConnection(t *testing.T) {
	f := newNotifyFixture(t)
	ctx := context.Background()
	w, telegram, clock := newWorkerUnderTest(f.pool)
	var acquired []int32
	telegram.during = func() { acquired = append(acquired, f.pool.Stat().AcquiredConns()) }

	f.assign(t, f.client)
	drainOutbox(t, w)
	f.publishNewVersion(t, "Plan v2")
	execSQL(t, f.pool, "v2 name", `UPDATE mentorix.program_versions SET name_ru = 'Мощь' WHERE program_id = $1`, f.programID)
	f.sync(t)
	drainOutbox(t, w)
	if _, err := workoutcomment.NewService(f.pool).CreateComment(ctx, f.trainerUser, f.client,
		f.completion(t, f.client), "Отличная работа!"); err != nil {
		t.Fatalf("comment: %v", err)
	}
	drainOutbox(t, w)

	want := []telegramMessage{
		{f.telegramID, "Тренер Иван назначил вам программу «Сила».\n\nОткройте «Программа» в меню."},
		{f.telegramID, "Тренер Иван обновил вашу программу «Мощь».\n\nОткройте «Программа» в меню, чтобы посмотреть изменения."},
		{f.telegramID, "Тренер Иван ответил на ваш результат тренировки «Сила», неделя 2, день 3.\n\n" +
			"Ваш результат:\nприсед 5х5 90 кг\n\nОтвет тренера:\nОтличная работа!"},
	}
	if len(telegram.messages) != len(want) {
		t.Fatalf("messages = %+v", telegram.messages)
	}
	for i := range want {
		if telegram.messages[i] != want[i] {
			t.Errorf("message %d = %+v, want %+v", i, telegram.messages[i], want[i])
		}
	}
	for _, n := range acquired {
		if n != 0 {
			t.Fatalf("connections held during the sends = %v, want none", acquired)
		}
	}
	for _, row := range outboxRows(t, f.pool) {
		assertRow(t, row, "sent", "")
		if row.channel == nil || *row.channel != "telegram" || row.sentAt == nil || row.attempts != 1 {
			t.Errorf("row = %+v", row)
		}
		for key, value := range row.payload {
			if !strings.HasSuffix(key, "_id") || len(value) != 36 {
				t.Errorf("payload holds %s = %q, want ids only", key, value)
			}
		}
	}
	clock.now = clock.now.Add(time.Hour)
	drainOutbox(t, w)
	if len(telegram.messages) != len(want) {
		t.Fatal("a sent row was sent again")
	}
}

// Two processes run a worker each while a deploy overlaps. Both are inside a send at the
// same moment, on different rows.
func TestNotificationWorker_twoWorkersSendEachRowOnce(t *testing.T) {
	f := newNotifyFixture(t)
	second := f.addClient(t, "ntf-second", "555002")
	f.assign(t, f.client)
	f.assign(t, second)

	var inside sync.WaitGroup
	inside.Add(2)
	bothInside := make(chan struct{})
	go func() { inside.Wait(); close(bothInside) }()
	meet := func() {
		inside.Done()
		select {
		case <-bothInside:
		case <-time.After(10 * time.Second):
			t.Error("the workers did not send at the same time")
		}
	}

	var wg sync.WaitGroup
	senders := make([]*recordingTelegram, 2)
	for i := range 2 {
		w, telegram, _ := newWorkerUnderTest(f.pool)
		telegram.during = meet
		senders[i] = telegram
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := w.RunOnce(context.Background()); err != nil {
				t.Errorf("RunOnce: %v", err)
			}
		}()
	}
	wg.Wait()

	sent := append(senders[0].messages, senders[1].messages...)
	if len(sent) != 2 || sent[0].chatID == sent[1].chatID {
		t.Fatalf("messages = %+v, want one per client", sent)
	}
	for _, row := range outboxRows(t, f.pool) {
		assertRow(t, row, "sent", "")
		if row.attempts != 1 {
			t.Errorf("attempts = %d, want 1", row.attempts)
		}
	}
}

func TestNotificationWorker_rowClaimedByADeadProcessIsTakenAgain(t *testing.T) {
	f := newNotifyFixture(t)
	f.assign(t, f.client)
	w, telegram, clock := newWorkerUnderTest(f.pool)
	// A process claimed the row and died before marking it.
	lease := clock.now.Add(time.Minute)
	if _, err := sqlc.New(f.pool).ClaimNotification(context.Background(),
		sqlc.ClaimNotificationParams{Now: clock.now, LeaseUntil: lease}); err != nil {
		t.Fatalf("claim: %v", err)
	}

	clock.now = lease.Add(-time.Second)
	drainOutbox(t, w)
	if len(telegram.messages) != 0 {
		t.Fatal("sent during the lease of another process")
	}

	clock.now = lease.Add(time.Second)
	drainOutbox(t, w)
	if len(telegram.messages) != 1 {
		t.Fatalf("messages after the lease = %d, want 1", len(telegram.messages))
	}
	row := oneOutboxRow(t, f.pool)
	assertRow(t, row, "sent", "")
	if row.attempts != 2 {
		t.Errorf("attempts = %d, want 2", row.attempts)
	}
}

func TestNotificationWorker_onlyTheLatestSyncIsSent(t *testing.T) {
	f := newNotifyFixture(t)
	f.assign(t, f.client)
	execSQL(t, f.pool, "clear outbox", `DELETE FROM mentorix.notification_outbox`)
	f.publishNewVersion(t, "v2")
	f.sync(t)
	f.publishNewVersion(t, "v3")
	f.sync(t)
	w, telegram, _ := newWorkerUnderTest(f.pool)

	drainOutbox(t, w)

	rows := outboxRows(t, f.pool)
	if len(rows) != 2 || len(telegram.messages) != 1 {
		t.Fatalf("rows = %d, messages = %+v", len(rows), telegram.messages)
	}
	assertRow(t, rows[0], "skipped", "assignment changed")
	assertRow(t, rows[1], "sent", "")
}

func TestNotificationWorker_skipsACancelledAssignment(t *testing.T) {
	f := newNotifyFixture(t)
	f.assign(t, f.client)
	if _, err := program.NewStore(f.pool).SetClientProgramAssignment(context.Background(),
		f.trainerUser, f.trainerID, f.client, nil); err != nil {
		t.Fatalf("clear: %v", err)
	}
	w, telegram, _ := newWorkerUnderTest(f.pool)

	drainOutbox(t, w)

	assertRow(t, oneOutboxRow(t, f.pool), "skipped", "assignment changed")
	if len(telegram.messages) != 0 {
		t.Fatalf("messages = %+v", telegram.messages)
	}
}

func TestNotificationWorker_skipsADeletedComment(t *testing.T) {
	f := newNotifyFixture(t)
	comment, err := workoutcomment.NewService(f.pool).CreateComment(context.Background(),
		f.trainerUser, f.client, f.completion(t, f.client), "text")
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	execSQL(t, f.pool, "delete comment", `DELETE FROM mentorix.client_workout_completion_comments WHERE id = $1`, comment.ID)
	w, telegram, _ := newWorkerUnderTest(f.pool)

	drainOutbox(t, w)

	assertRow(t, oneOutboxRow(t, f.pool), "skipped", "comment deleted")
	if len(telegram.messages) != 0 {
		t.Fatalf("messages = %+v", telegram.messages)
	}
}

func TestNotificationWorker_switchedOffCategoryAndMissingTelegramAreSkipped(t *testing.T) {
	f := newNotifyFixture(t)
	noTelegram := f.addClient(t, "ntf-no-telegram", "")
	f.assign(t, f.client)
	f.assign(t, noTelegram)
	if err := notification.NewSettingsService(f.pool).Put(context.Background(), f.client,
		notification.Settings{TrainerReplies: true}); err != nil {
		t.Fatalf("settings: %v", err)
	}
	w, telegram, _ := newWorkerUnderTest(f.pool)

	drainOutbox(t, w)

	reasons := map[string]string{}
	for _, row := range outboxRows(t, f.pool) {
		reasons[row.userID.String()] = row.status + " " + row.lastError
	}
	if reasons[f.client.String()] != "skipped category off" || reasons[noTelegram.String()] != "skipped no telegram identity" {
		t.Fatalf("rows = %v", reasons)
	}
	if len(telegram.messages) != 0 {
		t.Fatalf("messages = %+v", telegram.messages)
	}
}

func TestNotificationWorker_expiresOldRows(t *testing.T) {
	f := newNotifyFixture(t)
	insert := func(eventType string, age time.Duration) {
		execSQL(t, f.pool, "outbox", `INSERT INTO mentorix.notification_outbox
			(user_id, event_type, payload, dedupe_key, created_at, next_attempt_at)
			VALUES ($1, $2, '{}'::jsonb, $3, $4, $4)`, f.client, eventType, eventType+age.String(), time.Now().Add(-age))
	}
	insert("program_assigned", 49*time.Hour)
	insert("program_synced", 47*time.Hour)
	insert("trainer_reply", 7*24*time.Hour+time.Hour)
	insert("trainer_reply", 6*24*time.Hour)
	// Without a sender rows are not claimed, and still expire.
	w := notification.NewWorker(f.pool, nil, nil)

	if claimed, err := w.RunOnce(context.Background()); err != nil || claimed {
		t.Fatalf("RunOnce = %v, %v", claimed, err)
	}

	got := map[string]int{}
	for _, row := range outboxRows(t, f.pool) {
		got[row.eventType+" "+row.status+" "+row.lastError]++
	}
	for key, n := range map[string]int{
		"program_assigned skipped expired": 1, "program_synced pending ": 1,
		"trainer_reply skipped expired": 1, "trainer_reply pending ": 1,
	} {
		if got[key] != n {
			t.Errorf("rows %q = %d, want %d (all: %v)", key, got[key], n, got)
		}
	}
}

func TestNotificationWorker_prunesFinishedRowsAfterThirtyDays(t *testing.T) {
	f := newNotifyFixture(t)
	insert := func(status string, days int) {
		execSQL(t, f.pool, "outbox", `INSERT INTO mentorix.notification_outbox
			(user_id, event_type, payload, status, created_at)
			VALUES ($1, 'trainer_reply', '{}'::jsonb, $2, now() - make_interval(days => $3))`, f.client, status, days)
	}
	for _, status := range []string{"sent", "skipped", "failed"} {
		insert(status, 31)
		insert(status, 29)
	}
	w := notification.NewWorker(f.pool, nil, nil)

	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	if n := countRows(t, f.pool, `SELECT count(*) FROM mentorix.notification_outbox`); n != 3 {
		t.Fatalf("rows left = %d, want the three 29-day ones", n)
	}
}

// With no bot token the worker leaves fresh rows as they are.
func TestNotificationWorker_withoutSenderLeavesRowsPending(t *testing.T) {
	f := newNotifyFixture(t)
	f.assign(t, f.client)
	w := notification.NewWorker(f.pool, nil, nil)

	if claimed, err := w.RunOnce(context.Background()); err != nil || claimed {
		t.Fatalf("RunOnce = %v, %v", claimed, err)
	}

	row := oneOutboxRow(t, f.pool)
	assertRow(t, row, "pending", "")
	if row.attempts != 0 {
		t.Errorf("attempts = %d, want 0", row.attempts)
	}
}
