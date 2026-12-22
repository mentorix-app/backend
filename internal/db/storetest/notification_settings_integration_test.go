//go:build integration

package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/notification"
)

func TestNotificationSettings_defaultsReplaceAndDeletedAccount(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()
	user := newClientWithIdentity(t, auth.NewStore(pool), auth.ProviderGoogle, "g-settings", "")
	svc := notification.NewSettingsService(pool)
	allOn := notification.Settings{TrainerReplies: true, ProgramUpdates: true, LeaderboardNew: true,
		LeaderboardOvertaken: true, LeaderboardReactions: true}

	got, err := svc.Get(ctx, user)
	if err != nil || got != allOn {
		t.Fatalf("without a row: %+v, %v, want everything on", got, err)
	}
	for _, want := range []notification.Settings{{ProgramUpdates: true}, {ProgramUpdates: true}, allOn} {
		if err := svc.Put(ctx, user, want); err != nil {
			t.Fatalf("Put: %v", err)
		}
		if got, err := svc.Get(ctx, user); err != nil || got != want {
			t.Fatalf("Get = %+v, %v, want %+v", got, err, want)
		}
	}
	if n := countRows(t, pool, `SELECT count(*) FROM mentorix.user_notification_settings`); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
	if err := svc.Put(ctx, uuid.New(), allOn); !errors.Is(err, notification.ErrUserNotFound) {
		t.Fatalf("Put for a missing account = %v, want ErrUserNotFound", err)
	}
}
