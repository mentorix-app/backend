//go:build integration

package storetest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/apns"
	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
	"mentorix-backend/internal/notification"
)

var (
	phoneA = strings.Repeat("aa", 32)
	phoneB = strings.Repeat("bb", 32)
)

func registerPhone(t *testing.T, pool *pgxpool.Pool, user, installation uuid.UUID, token string) {
	t.Helper()
	if err := notification.NewDeviceService(pool).Register(context.Background(), user, installation, notification.DeviceRequest{
		Platform: "ios", ApnsEnvironment: "production", PushToken: token, Locale: "ru",
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
}

// devicesOf lists the installations of user.
func devicesOf(t *testing.T, pool *pgxpool.Pool, user uuid.UUID) []uuid.UUID {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT installation_id FROM mentorix.user_push_devices WHERE user_id = $1 ORDER BY installation_id`, user)
	if err != nil {
		t.Fatalf("devices: %v", err)
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, id)
	}
	return out
}

// One database for all the steps: the suite has little time.
func TestPushDevices_registrationLifecycle(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := auth.NewStore(pool)
	devices := notification.NewDeviceService(pool)
	a := newClientWithIdentity(t, store, auth.ProviderGoogle, "g-push-a", "")
	b := newClientWithIdentity(t, store, auth.ProviderGoogle, "g-push-b", "")
	phone, reinstalled := uuid.New(), uuid.New()

	registerPhone(t, pool, a, phone, phoneA)
	registerPhone(t, pool, a, phone, phoneA)
	if n := countRows(t, pool, `SELECT count(*) FROM mentorix.user_push_devices WHERE last_seen_at > created_at`); n != 1 {
		t.Errorf("a repeated registration did not refresh last_seen_at")
	}

	// The phone signs in to B.
	registerPhone(t, pool, b, phone, phoneA)
	if got := devicesOf(t, pool, a); len(got) != 0 {
		t.Fatalf("A still has %v", got)
	}
	// A cannot remove B's registration.
	if err := devices.Unregister(ctx, a, phone); err != nil {
		t.Fatalf("unregister: %v", err)
	}
	if got := devicesOf(t, pool, b); !slices.Equal(got, []uuid.UUID{phone}) {
		t.Fatalf("B has %v", got)
	}

	// A reinstalled app keeps the token under a new installation id.
	registerPhone(t, pool, a, reinstalled, phoneA)
	if len(devicesOf(t, pool, b)) != 0 || !slices.Equal(devicesOf(t, pool, a), []uuid.UUID{reinstalled}) {
		t.Fatalf("old row of the reinstalled app stayed: A %v, B %v", devicesOf(t, pool, a), devicesOf(t, pool, b))
	}

	if err := devices.Unregister(ctx, a, reinstalled); err != nil || len(devicesOf(t, pool, a)) != 0 {
		t.Fatalf("unregister: %v", err)
	}

	// Logout everywhere removes the user's devices and nobody else's.
	registerPhone(t, pool, a, phone, phoneA)
	registerPhone(t, pool, b, reinstalled, phoneB)
	if err := store.RevokeAllUserRefreshSessions(ctx, a); err != nil {
		t.Fatalf("logout all: %v", err)
	}
	if len(devicesOf(t, pool, a)) != 0 || len(devicesOf(t, pool, b)) != 1 {
		t.Fatalf("after logout-all: A %v, B %v", devicesOf(t, pool, a), devicesOf(t, pool, b))
	}

	// Linking a Telegram that has an account moves the app's devices to it.
	bot := newClientWithIdentity(t, store, auth.ProviderTelegram, "tg-push", "")
	if kept, err := store.LinkTelegram(ctx, b, "tg-push"); err != nil || kept != bot {
		t.Fatalf("link = %v, %v", kept, err)
	}
	if got := devicesOf(t, pool, bot); !slices.Equal(got, []uuid.UUID{reinstalled}) {
		t.Fatalf("devices after the merge = %v", got)
	}

	err := devices.Register(ctx, uuid.New(), uuid.New(), notification.DeviceRequest{
		Platform: "ios", ApnsEnvironment: "production", PushToken: phoneB, Locale: "ru",
	})
	if !errors.Is(err, notification.ErrUserNotFound) {
		t.Fatalf("register for a deleted account = %v", err)
	}
	if len(devicesOf(t, pool, bot)) != 1 {
		t.Fatal("the refused registration removed the row with the same token")
	}
}

func TestPushDevices_oneBusyPhoneEndsWithOneOwner(t *testing.T) {
	pool := NewPool(t)
	store := auth.NewStore(pool)
	users := []uuid.UUID{
		newClientWithIdentity(t, store, auth.ProviderGoogle, "g-race-a", ""),
		newClientWithIdentity(t, store, auth.ProviderGoogle, "g-race-b", ""),
	}
	devices := notification.NewDeviceService(pool)
	shared := uuid.New()

	for _, installations := range [][]uuid.UUID{{shared, shared}, {uuid.New(), uuid.New()}} {
		for range 5 {
			var wg sync.WaitGroup
			for i, user := range users {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := devices.Register(context.Background(), user, installations[i], notification.DeviceRequest{
						Platform: "ios", ApnsEnvironment: "production", PushToken: phoneA, Locale: "ru",
					}); err != nil {
						t.Errorf("register: %v", err)
					}
				}()
			}
			wg.Wait()
			if n := countRows(t, pool, `SELECT count(*) FROM mentorix.user_push_devices`); n != 1 {
				t.Fatalf("rows for one phone = %d, want 1", n)
			}
		}
	}
}

// recordingAPNs stands for APNs. answer, when set, decides by token.
type recordingAPNs struct {
	mu     sync.Mutex
	sent   []apns.Notification
	answer func(token string) apns.Response
	err    error
}

func (r *recordingAPNs) Push(_ context.Context, n apns.Notification) (apns.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, n)
	if r.err != nil {
		return apns.Response{}, r.err
	}
	if r.answer != nil {
		return r.answer(n.DeviceToken), nil
	}
	return apns.Response{Status: 200}, nil
}

func (r *recordingAPNs) tokens() []string {
	var out []string
	for _, n := range r.sent {
		out = append(out, n.DeviceToken)
	}
	return out
}

func TestPushDevices_workerChoosesTheChannelAtSendTime(t *testing.T) {
	f := newNotifyFixture(t)
	push := &recordingAPNs{}
	telegram := &recordingTelegram{}
	clock := &testClock{now: time.Now().Add(time.Second)}
	w := notification.NewWorker(f.pool, telegram, nil, notification.WithClock(clock.Now), notification.WithPush(push))
	other := f.addClient(t, "push-other", "")
	phone := uuid.New()

	// Queued for the client, then the phone moves to another user before the send.
	registerPhone(t, f.pool, f.client, phone, phoneA)
	f.assign(t, f.client)
	registerPhone(t, f.pool, other, phone, phoneA)
	drainOutbox(t, w)
	if len(push.sent) != 0 || len(telegram.messages) != 1 {
		t.Fatalf("pushes = %v, telegram = %d, want Telegram only", push.tokens(), len(telegram.messages))
	}

	// With a device of their own the client gets a push and no Telegram message.
	registerPhone(t, f.pool, f.client, uuid.New(), phoneB)
	f.publishNewVersion(t, "Plan v2")
	f.sync(t)
	drainOutbox(t, w)
	if !slices.Equal(push.tokens(), []string{phoneB}) || len(telegram.messages) != 1 {
		t.Fatalf("pushes = %v, telegram = %d", push.tokens(), len(telegram.messages))
	}
	row := outboxRows(t, f.pool)[1]
	assertRow(t, row, "sent", "")
	if row.channel == nil || *row.channel != "push" || push.sent[0].ID != row.id.String() ||
		push.sent[0].Expiration.Unix() != row.createdAt.Add(48*time.Hour).Unix() {
		t.Fatalf("row = %+v, notification = %+v", row, push.sent[0])
	}

	// A device not seen for over 30 days does not count.
	execSQL(t, f.pool, "old device", `UPDATE mentorix.user_push_devices SET last_seen_at = now() - interval '31 days'`)
	f.publishNewVersion(t, "Plan v3")
	f.sync(t)
	drainOutbox(t, w)
	if len(push.sent) != 1 || len(telegram.messages) != 2 {
		t.Fatalf("stale device: pushes = %d, telegram = %d", len(push.sent), len(telegram.messages))
	}

	// A dead token is removed and the same event goes to Telegram at once.
	registerPhone(t, f.pool, f.client, uuid.New(), phoneB)
	push.answer = func(string) apns.Response { return apns.Response{Status: 400, Reason: "BadDeviceToken"} }
	f.publishNewVersion(t, "Plan v4")
	f.sync(t)
	drainOutbox(t, w)
	if len(push.sent) != 2 || len(telegram.messages) != 3 || len(devicesOf(t, f.pool, f.client)) != 0 {
		t.Fatalf("dead token: pushes = %d, telegram = %d, devices = %v", len(push.sent), len(telegram.messages), devicesOf(t, f.pool, f.client))
	}
}

// Account deletion and the Telegram link merge lock the user first and reach the device
// rows later. Each case plays that side by hand, starts the other one in the middle and
// goes on: a writer that holds a device row by then would deadlock.
func TestPushDevices_noDeadlockWithWritersThatLockTheUserFirst(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	store := auth.NewStore(pool)
	devices := notification.NewDeviceService(pool)
	client := func(tag string) uuid.UUID {
		return newClientWithIdentity(t, store, auth.ProviderGoogle, "g-lock-"+tag, "")
	}
	register := func(user, installation uuid.UUID) error {
		return devices.Register(ctx, user, installation, notification.DeviceRequest{
			Platform: "ios", ApnsEnvironment: "production", PushToken: phoneA, Locale: "ru",
		})
	}
	// interleave holds the locks of the other side, starts op, runs rest once op waits,
	// commits, and returns what op returned.
	interleave := func(t *testing.T, lockUsers []uuid.UUID, before string, beforeArgs []any, op func() error, rest string, restArgs []any) error {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, id := range lockUsers {
			if _, err := tx.Exec(ctx, `SELECT 1 FROM mentorix.users WHERE id = $1 FOR UPDATE`, id); err != nil {
				t.Fatalf("lock user: %v", err)
			}
		}
		if before != "" {
			if _, err := tx.Exec(ctx, before, beforeArgs...); err != nil {
				t.Fatalf("first step: %v", err)
			}
		}
		done := make(chan error, 1)
		go func() { done <- op() }()
		waitForLockWait(t, pool)
		if _, err := tx.Exec(ctx, rest, restArgs...); err != nil {
			t.Errorf("the other side failed: %v", err)
			_ = tx.Rollback(ctx)
			return <-done
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		return <-done
	}
	const move = `UPDATE mentorix.user_push_devices SET user_id = $2 WHERE user_id = $1`
	const remove = `DELETE FROM mentorix.users WHERE id = $1`

	t.Run("register while the account is deleted", func(t *testing.T) {
		user := client("deleted")
		if err := register(user, uuid.New()); err != nil {
			t.Fatalf("register: %v", err)
		}
		// A reinstalled app: the new row has to replace the old one.
		err := interleave(t, []uuid.UUID{user}, "", nil,
			func() error { return register(user, uuid.New()) }, remove, []any{user})
		if !errors.Is(err, notification.ErrUserNotFound) {
			t.Fatalf("register = %v, want ErrUserNotFound", err)
		}
	})

	t.Run("register while accounts are merged", func(t *testing.T) {
		app, bot, installation := client("app"), client("bot"), uuid.New()
		if err := register(app, installation); err != nil {
			t.Fatalf("register: %v", err)
		}
		if err := interleave(t, []uuid.UUID{app, bot}, "", nil,
			func() error { return register(bot, installation) }, move, []any{app, bot}); err != nil {
			t.Fatalf("register = %v", err)
		}
	})

	t.Run("logout-all while accounts are merged", func(t *testing.T) {
		app, bot := client("logout-app"), client("logout-bot")
		if err := register(app, uuid.New()); err != nil {
			t.Fatalf("register: %v", err)
		}
		if err := store.InsertRefreshSession(ctx, app, []byte("lock-session"), time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("session: %v", err)
		}
		if err := interleave(t, []uuid.UUID{app, bot}, move, []any{app, bot},
			func() error { return store.RevokeAllUserRefreshSessions(ctx, app) }, remove, []any{app}); err != nil {
			t.Fatalf("logout-all = %v, want success for the account that is gone", err)
		}
	})

	t.Run("logout-all of a missing account", func(t *testing.T) {
		if err := store.RevokeAllUserRefreshSessions(ctx, uuid.New()); err != nil {
			t.Fatalf("logout-all = %v", err)
		}
	})
}

func TestPushDevices_keepsTheTenMostRecentOfAUser(t *testing.T) {
	pool := NewPool(t)
	store := auth.NewStore(pool)
	user := newClientWithIdentity(t, store, auth.ProviderGoogle, "g-cap", "")
	other := newClientWithIdentity(t, store, auth.ProviderGoogle, "g-cap-other", "")
	// Rows 1 to 12, the higher the number the more recent, all ahead of the clock: the new
	// one survives whatever the others say.
	for _, owner := range []uuid.UUID{user, other} {
		execSQL(t, pool, "devices", `
			INSERT INTO mentorix.user_push_devices (user_id, installation_id, platform, apns_environment, push_token, last_seen_at)
			SELECT $1::uuid, gen_random_uuid(), 'ios', 'production', $1::text || n, now() + n * interval '1 minute'
			FROM generate_series(1, 12) n`, owner)
	}
	installation := uuid.New()

	registerPhone(t, pool, user, installation, phoneA)

	if got := devicesOf(t, pool, user); len(got) != 10 || !slices.Contains(got, installation) {
		t.Fatalf("devices = %d, holds the new one: %v", len(got), slices.Contains(got, installation))
	}
	if n := countRows(t, pool, `SELECT count(*) FROM mentorix.user_push_devices
		WHERE user_id = $1 AND push_token IN ($1::text || '1', $1::text || '2', $1::text || '3')`, user); n != 0 {
		t.Errorf("%d of the three oldest rows stayed", n)
	}
	if got := devicesOf(t, pool, other); len(got) != 12 {
		t.Errorf("another user's devices = %d, want 12", len(got))
	}
}

// The two queries of a send: which devices it goes to, and which of them it may remove.
func TestPushDevices_sendQueries(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	user := newClientWithIdentity(t, auth.NewStore(pool), auth.ProviderGoogle, "g-queries", "")
	execSQL(t, pool, "devices", `
		INSERT INTO mentorix.user_push_devices (user_id, installation_id, platform, apns_environment, push_token, last_seen_at)
		SELECT $1::uuid, gen_random_uuid(), 'ios', 'production', 'token' || n, now() - n * interval '1 day'
		FROM unnest(ARRAY[3, 1, 40, 6, 2, 5, 4]) n`, user)
	list := func() []sqlc.ListActivePushDevicesRow {
		rows, err := q.ListActivePushDevices(ctx, sqlc.ListActivePushDevicesParams{
			UserID: pgconv.ToPGUUID(user), SeenSince: time.Now().Add(-30 * 24 * time.Hour),
		})
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		return rows
	}
	var tokens []string
	for _, d := range list() {
		tokens = append(tokens, d.PushToken)
	}
	if want := []string{"token1", "token2", "token3", "token4", "token5"}; !slices.Equal(tokens, want) {
		t.Fatalf("devices = %v, want %v", tokens, want)
	}
	execSQL(t, pool, "only old", `UPDATE mentorix.user_push_devices SET last_seen_at = now() - interval '31 days'
		WHERE push_token <> 'token1'`)
	if got := list(); len(got) != 1 {
		t.Fatalf("devices seen in 30 days = %d, want 1", len(got))
	}

	read := list()[0]
	remove := func() int64 {
		n, err := q.DeleteDeadPushDevice(ctx, sqlc.DeleteDeadPushDeviceParams{
			ID: read.ID, PushToken: read.PushToken, ApnsEnvironment: read.ApnsEnvironment, SeenBefore: read.LastSeenAt,
		})
		if err != nil {
			t.Fatalf("delete: %v", err)
		}
		return n
	}
	// What the app may change while the send is running.
	for name, change := range map[string]string{
		"registered again":    `last_seen_at = last_seen_at + interval '1 microsecond'`,
		"another token":       `push_token = 'rotated'`,
		"another environment": `apns_environment = 'sandbox'`,
	} {
		execSQL(t, pool, name, `UPDATE mentorix.user_push_devices SET `+change+` WHERE id = $1`, read.ID)
		if n := remove(); n != 0 {
			t.Fatalf("%s: deleted %d rows", name, n)
		}
		execSQL(t, pool, "restore", `UPDATE mentorix.user_push_devices
			SET push_token = $2, apns_environment = $3, last_seen_at = $4 WHERE id = $1`,
			read.ID, read.PushToken, read.ApnsEnvironment, read.LastSeenAt)
	}
	if n := remove(); n != 1 {
		t.Fatalf("unchanged: deleted %d rows, want 1", n)
	}
}

// Rows that wait for a paused channel keep their attempt count.
func TestPushDevices_aPauseDoesNotCountAsAnAttempt(t *testing.T) {
	f := newNotifyFixture(t)
	second := f.addClient(t, "pause-second", "")
	registerPhone(t, f.pool, f.client, uuid.New(), phoneA)
	registerPhone(t, f.pool, second, uuid.New(), phoneB)
	f.assign(t, f.client)
	f.assign(t, second)
	push := &recordingAPNs{err: &apns.TransportError{Timeout: true}}
	clock := &testClock{now: time.Now().Add(time.Second)}
	// With a bot token the worker goes on claiming while APNs is paused.
	w := notification.NewWorker(f.pool, &recordingTelegram{}, nil, notification.WithClock(clock.Now), notification.WithPush(push))

	drainOutbox(t, w)
	for range 3 {
		clock.now = clock.now.Add(30 * time.Second)
		drainOutbox(t, w)
	}

	attempts := 0
	for _, row := range outboxRows(t, f.pool) {
		attempts += row.attempts
	}
	// Each send counted once and nothing else did.
	if waited := countRows(t, f.pool, `SELECT count(*) FROM mentorix.notification_outbox WHERE last_error = 'apns paused'`); waited != 1 {
		t.Fatalf("rows waiting for the pause = %d, want 1", waited)
	}
	if len(push.sent) < 2 || attempts != len(push.sent) {
		t.Fatalf("attempts = %d after %d sends", attempts, len(push.sent))
	}
}
