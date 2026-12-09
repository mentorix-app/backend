//go:build integration

package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/analytics"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/trainerclient"
)

// insertBareCompletion writes a completion of the client with the trainer. It holds
// no program references: last_active_at only looks at the client, the trainer and
// the time.
func insertBareCompletion(t *testing.T, pool *pgxpool.Pool, clientUserID, trainerID uuid.UUID, completedAt time.Time) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO mentorix.client_workout_completions
			(client_user_id, trainer_id, completed_at, completion_cycle_id, day_key,
			 week_number, day_number, program_name, program_name_ru, day_snapshot, result_text, source)
		VALUES ($1, $2, $3, gen_random_uuid(), gen_random_uuid(), 1, 1, 'P', 'P', '{}', 'done', 'telegram')
	`, clientUserID, trainerID, completedAt)
	if err != nil {
		t.Fatalf("insert completion: %v", err)
	}
}

func linkClient(t *testing.T, pool *pgxpool.Pool, trainerID, clientUserID uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO mentorix.trainer_clients (trainer_id, client_user_id, status)
		VALUES ($1, $2, 'active')
	`, trainerID, clientUserID); err != nil {
		t.Fatalf("link client: %v", err)
	}
}

func sameInstant(a, b time.Time) bool {
	return a.Sub(b).Abs() < time.Millisecond
}

func TestLastActiveAt_analyticsCountsOnlyThisTrainersCompletions(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	fx := seedAnalyticsFixture(t, pool, "la-an")
	svc := analytics.NewService(pool, "test-jwt-secret-at-least-32-chars-long")

	before, err := svc.ClientAnalytics(ctx, fx.trainerUserID, fx.clientUserID)
	if err != nil {
		t.Fatalf("ClientAnalytics: %v", err)
	}
	if before.Client.LastActiveAt == nil {
		t.Fatal("last_active_at should be set from this trainer's own completions")
	}
	if age := time.Since(*before.Client.LastActiveAt); age < 23*time.Hour || age > 25*time.Hour {
		t.Fatalf("last_active_at is %v old, want about 24h (the trainer's latest own completion)", age)
	}

	_, otherTrainerID := newTrainerWithID(t, pool, "la-an-other@test.com", "Other")
	insertBareCompletion(t, pool, fx.clientUserID, otherTrainerID, time.Now().UTC())

	after, err := svc.ClientAnalytics(ctx, fx.trainerUserID, fx.clientUserID)
	if err != nil {
		t.Fatalf("ClientAnalytics after: %v", err)
	}
	if after.Client.LastActiveAt == nil || !sameInstant(*after.Client.LastActiveAt, *before.Client.LastActiveAt) {
		t.Fatalf("last_active_at = %v after another trainer's completion, want unchanged %v",
			after.Client.LastActiveAt, before.Client.LastActiveAt)
	}

	// A newer completion with this trainer does move it.
	newest := time.Now().UTC().Add(-time.Minute)
	insertBareCompletion(t, pool, fx.clientUserID, fx.trainerID, newest)
	moved, err := svc.ClientAnalytics(ctx, fx.trainerUserID, fx.clientUserID)
	if err != nil {
		t.Fatalf("ClientAnalytics moved: %v", err)
	}
	if moved.Client.LastActiveAt == nil || !sameInstant(*moved.Client.LastActiveAt, newest) {
		t.Fatalf("last_active_at = %v, want %v", moved.Client.LastActiveAt, newest)
	}
}

func TestLastActiveAt_clientListCountsOnlyThisTrainersCompletions(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	svc := trainerclient.NewService(pool, program.NewService(pool), trainerclient.InviteSettings{
		TelegramBotUsername: "mentorix_bot",
		InviteTTL:           time.Hour,
	}, trainerclient.NewMemoryActiveTrainerStore(), nil)

	trainerAUser, trainerA := newTrainerWithID(t, pool, "la-list-a@test.com", "Trainer A")
	trainerBUser, trainerB := newTrainerWithID(t, pool, "la-list-b@test.com", "Trainer B")
	client := newTrainer(t, pool, "la-list-client@test.com", "Client")
	linkClient(t, pool, trainerA, client)
	linkClient(t, pool, trainerB, client)

	own := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Microsecond)
	other := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	insertBareCompletion(t, pool, client, trainerA, own)
	insertBareCompletion(t, pool, client, trainerB, other)

	listA, err := svc.ListClients(ctx, trainerAUser, trainerclient.DefaultListParams())
	if err != nil {
		t.Fatalf("ListClients A: %v", err)
	}
	if len(listA.Items) != 1 || listA.Items[0].LastActiveAt == nil || !sameInstant(*listA.Items[0].LastActiveAt, own) {
		t.Fatalf("trainer A list = %+v, want last_active_at %v (only A's completion)", listA.Items, own)
	}

	listB, err := svc.ListClients(ctx, trainerBUser, trainerclient.DefaultListParams())
	if err != nil {
		t.Fatalf("ListClients B: %v", err)
	}
	if len(listB.Items) != 1 || listB.Items[0].LastActiveAt == nil || !sameInstant(*listB.Items[0].LastActiveAt, other) {
		t.Fatalf("trainer B list = %+v, want last_active_at %v", listB.Items, other)
	}

	// A client who only worked out with another trainer is idle for this one.
	idle := newTrainer(t, pool, "la-list-idle@test.com", "Idle")
	linkClient(t, pool, trainerA, idle)
	insertBareCompletion(t, pool, idle, trainerB, time.Now().UTC())
	listA, err = svc.ListClients(ctx, trainerAUser, trainerclient.DefaultListParams())
	if err != nil {
		t.Fatalf("ListClients A idle: %v", err)
	}
	for _, item := range listA.Items {
		if item.ClientUserID == idle && item.LastActiveAt != nil {
			t.Fatalf("idle client last_active_at = %v, want nil", item.LastActiveAt)
		}
	}
}

func TestLastActiveAt_adminListCountsOnlyTheSelectedLinksTrainer(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	svc := trainerclient.NewService(pool, program.NewService(pool), trainerclient.InviteSettings{
		TelegramBotUsername: "mentorix_bot",
		InviteTTL:           time.Hour,
	}, trainerclient.NewMemoryActiveTrainerStore(), nil)

	_, trainerA := newTrainerWithID(t, pool, "la-admin-a@test.com", "Trainer A")
	_, trainerB := newTrainerWithID(t, pool, "la-admin-b@test.com", "Trainer B")
	adminID := newTrainer(t, pool, "la-admin-admin@test.com", "Admin")
	promoteToAdminOnly(t, pool, adminID)
	client := newTrainer(t, pool, "la-admin-client@test.com", "Client")
	linkClient(t, pool, trainerA, client)
	time.Sleep(10 * time.Millisecond)
	linkClient(t, pool, trainerB, client) // newest link, so the admin list shows this one

	insertBareCompletion(t, pool, client, trainerA, time.Now().UTC().Add(-time.Hour))

	list, err := svc.ListClients(ctx, adminID, trainerclient.DefaultListParams())
	if err != nil {
		t.Fatalf("ListClients admin: %v", err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("admin items = %d, want 1", len(list.Items))
	}
	if list.Items[0].LastActiveAt != nil {
		t.Fatalf("last_active_at = %v, want nil: the shown link is trainer B's and B has no completion", list.Items[0].LastActiveAt)
	}
}
