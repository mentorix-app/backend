//go:build integration

package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/google/uuid"

	"mentorix-backend/internal/notification"
	"mentorix-backend/internal/telegramnotify"
	"mentorix-backend/internal/workoutcomment"
)

// funcSender is a Telegram stand-in that does what the test says.
type funcSender func(ctx context.Context) error

func (s funcSender) SendMessage(ctx context.Context, _ int64, _ string, _ ...telegramnotify.LinkButton) error {
	return s(ctx)
}

// refuseMarkingSent makes every "sent" mark fail until the returned function is called.
func refuseMarkingSent(t *testing.T, f notifyFixture) (allow func()) {
	t.Helper()
	execSQL(t, f.pool, "refusing function", `
CREATE FUNCTION mentorix.test_refuse_mark() RETURNS trigger LANGUAGE plpgsql
AS $$ BEGIN RAISE EXCEPTION 'mark refused'; END $$`)
	execSQL(t, f.pool, "refusing trigger", `
CREATE TRIGGER test_refuse_mark BEFORE UPDATE ON mentorix.notification_outbox
FOR EACH ROW WHEN (NEW.status = 'sent') EXECUTE FUNCTION mentorix.test_refuse_mark()`)
	return func() {
		execSQL(t, f.pool, "allow mark", `DROP TRIGGER test_refuse_mark ON mentorix.notification_outbox`)
	}
}

func TestNotificationWorker_failedMarkDoesNotSendAgain(t *testing.T) {
	f := newNotifyFixture(t)
	f.assign(t, f.client)
	w, telegram, clock := newWorkerUnderTest(f.pool)
	allow := refuseMarkingSent(t, f)

	drainOutbox(t, w)
	// The lease ends while the mark still fails: the row is claimed again.
	clock.now = clock.now.Add(2 * time.Minute)
	drainOutbox(t, w)
	allow()
	clock.now = clock.now.Add(2 * time.Minute)
	drainOutbox(t, w)

	if len(telegram.messages) != 1 {
		t.Fatalf("messages = %d, want 1", len(telegram.messages))
	}
	assertRow(t, oneOutboxRow(t, f.pool), "sent", "")
}

// While a message is in flight the row can change hands: the lease ran out and another
// process took it, or the account merge moved it. The first holder leaves it alone.
func TestNotificationWorker_leavesARowItNoLongerHolds(t *testing.T) {
	changes := map[string]string{
		"taken again": `UPDATE mentorix.notification_outbox SET attempts = attempts + 1`,
		"moved":       `UPDATE mentorix.notification_outbox SET user_id = (SELECT user_id FROM mentorix.trainers LIMIT 1)`,
	}
	outcomes := map[string]error{
		"sent": nil, "failed": &tgbotapi.Error{Code: 403}, "retried": errors.New("network"),
	}
	for change, query := range changes {
		for outcome, sendErr := range outcomes {
			t.Run(change+" "+outcome, func(t *testing.T) {
				f := newNotifyFixture(t)
				f.assign(t, f.client)
				sender := funcSender(func(context.Context) error {
					execSQL(t, f.pool, change, query)
					return sendErr
				})
				clock := &testClock{now: time.Now().Add(time.Second)}
				w := notification.NewWorker(f.pool, sender, nil, notification.WithClock(clock.Now))

				if _, err := w.RunOnce(context.Background()); err != nil {
					t.Fatalf("RunOnce: %v", err)
				}

				row := oneOutboxRow(t, f.pool)
				assertRow(t, row, "pending", "")
				if !row.nextAttemptAt.Equal(clock.now.Add(time.Minute).Truncate(time.Microsecond)) {
					t.Errorf("next attempt = %v, want the lease untouched", row.nextAttemptAt)
				}
			})
		}
	}
}

func TestNotificationWorker_rowOfAnotherRecipientIsSkipped(t *testing.T) {
	f := newNotifyFixture(t)
	other := f.addClient(t, "ntf-other", "555002")
	f.assign(t, f.client)
	if _, err := workoutcomment.NewService(f.pool).CreateComment(context.Background(),
		f.trainerUser, f.client, f.completion(t, f.client), "private"); err != nil {
		t.Fatalf("comment: %v", err)
	}
	execSQL(t, f.pool, "mismatch", `UPDATE mentorix.notification_outbox SET user_id = $1`, other)
	w, telegram, _ := newWorkerUnderTest(f.pool)

	drainOutbox(t, w)

	if len(telegram.messages) != 0 {
		t.Fatalf("messages = %+v, want none", telegram.messages)
	}
	for _, row := range outboxRows(t, f.pool) {
		want := "assignment changed"
		if row.eventType == "trainer_reply" {
			want = "comment deleted"
		}
		assertRow(t, row, "skipped", want)
	}
}

func TestNotificationWorker_failedSendIsRetriedLater(t *testing.T) {
	f := newNotifyFixture(t)
	f.assign(t, f.client)
	calls := 0
	sender := funcSender(func(context.Context) error {
		calls++
		if calls == 1 {
			return &tgbotapi.Error{Code: 502}
		}
		return nil
	})
	clock := &testClock{now: time.Now().Add(time.Second)}
	w := notification.NewWorker(f.pool, sender, nil, notification.WithClock(clock.Now))

	drainOutbox(t, w)

	row := oneOutboxRow(t, f.pool)
	assertRow(t, row, "pending", "telegram 502")
	if !row.nextAttemptAt.Equal(clock.now.Add(30*time.Second).Truncate(time.Microsecond)) || row.attempts != 1 {
		t.Fatalf("row = %+v, want a retry in 30 s", row)
	}
	clock.now = clock.now.Add(31 * time.Second)
	drainOutbox(t, w)
	assertRow(t, oneOutboxRow(t, f.pool), "sent", "")
}

// A leased row is being sent: it is left alone however old it is.
func TestNotificationWorker_expiryLeavesALeasedRow(t *testing.T) {
	f := newNotifyFixture(t)
	execSQL(t, f.pool, "outbox", `INSERT INTO mentorix.notification_outbox
		(user_id, event_type, payload, created_at, next_attempt_at)
		VALUES ($1, 'program_assigned', '{}'::jsonb, now() - interval '49 hours', now() + interval '1 minute')`, f.client)

	if _, err := notification.NewWorker(f.pool, nil, nil).RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	assertRow(t, oneOutboxRow(t, f.pool), "pending", "")
}

// Another sender's claim holds the row lock of the oldest row: this one takes the next
// row instead of waiting for it.
func TestNotificationWorker_claimSkipsALockedRow(t *testing.T) {
	f := newNotifyFixture(t)
	ctx := context.Background()
	second := f.addClient(t, "ntf-second", "555002")
	f.assign(t, f.client)
	f.assign(t, second)
	locked := outboxRows(t, f.pool)[0]
	holder, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `SELECT 1 FROM mentorix.notification_outbox WHERE id = $1 FOR UPDATE`, locked.id); err != nil {
		t.Fatalf("lock row: %v", err)
	}
	w, telegram, _ := newWorkerUnderTest(f.pool)

	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	claimed, err := w.RunOnce(runCtx)

	if err != nil || !claimed || len(telegram.messages) != 1 || telegram.messages[0].chatID != 555002 {
		t.Fatalf("RunOnce = %v, %v, messages = %+v, want the second client's row", claimed, err, telegram.messages)
	}
}

// Close runs out of time during a send. The row must record what happened to the message.
func TestNotificationWorker_rowAfterACancelledClose(t *testing.T) {
	tests := []struct {
		name              string
		accepted          bool
		status, lastError string
	}{
		{"telegram had accepted", true, "sent", ""},
		{"send cancelled", false, "pending", "network error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newNotifyFixture(t)
			f.assign(t, f.client)
			entered := make(chan uuid.UUID, 1)
			sender := funcSender(func(ctx context.Context) error {
				entered <- uuid.Nil
				<-ctx.Done()
				if tt.accepted {
					return nil
				}
				return ctx.Err()
			})
			w := notification.NewWorker(f.pool, sender, nil)
			w.Start(context.Background())
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("the send did not start")
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			if err := w.Close(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("Close = %v", err)
			}

			// Close has returned, so the pool may be closed now: the row is already written.
			row := oneOutboxRow(t, f.pool)
			assertRow(t, row, tt.status, tt.lastError)
			if row.attempts != 1 {
				t.Errorf("attempts = %d, want 1", row.attempts)
			}
		})
	}
}
