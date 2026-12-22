//go:build integration

package storetest

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/notification"
)

// Linking a Telegram that already has an account deletes the app account. Its settings and
// its unsent notifications move to the account that stays.
func TestNotifications_telegramLinkMergeKeepsSettingsAndUnsentRows(t *testing.T) {
	appChoice := notification.Settings{ProgramUpdates: true}
	botChoice := notification.Settings{TrainerReplies: true}
	allOn := notification.Settings{TrainerReplies: true, ProgramUpdates: true, LeaderboardNew: true,
		LeaderboardOvertaken: true, LeaderboardReactions: true}
	tests := []struct {
		name     string
		app, bot *notification.Settings
		want     notification.Settings
	}{
		{"app settings win", &appChoice, &botChoice, appChoice},
		{"app settings move", &appChoice, nil, appChoice},
		{"bot settings stay", nil, &botChoice, botChoice},
		{"no settings", nil, nil, allOn},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool := NewPool(t)
			ctx := context.Background()
			store := auth.NewStore(pool)
			settings := notification.NewSettingsService(pool)
			botUser := newClientWithIdentity(t, store, auth.ProviderTelegram, "tg-merge", "")
			appUser := newClientWithIdentity(t, store, auth.ProviderGoogle, "g-merge", "")
			for user, choice := range map[uuid.UUID]*notification.Settings{appUser: tt.app, botUser: tt.bot} {
				if choice != nil {
					if err := settings.Put(ctx, user, *choice); err != nil {
						t.Fatalf("Put: %v", err)
					}
				}
			}
			for _, status := range []string{"pending", "sent"} {
				execSQL(t, pool, "outbox", `INSERT INTO mentorix.notification_outbox (user_id, event_type, payload, status)
					VALUES ($1, 'trainer_reply', '{}'::jsonb, $2)`, appUser, status)
			}

			kept, err := store.LinkTelegram(ctx, appUser, "tg-merge")

			if err != nil || kept != botUser {
				t.Fatalf("LinkTelegram = %v, %v, want the bot account", kept, err)
			}
			if got, err := settings.Get(ctx, botUser); err != nil || got != tt.want {
				t.Fatalf("settings = %+v, %v, want %+v", got, err, tt.want)
			}
			row := oneOutboxRow(t, pool)
			if row.userID != botUser || row.status != "pending" {
				t.Fatalf("row = %+v, want the pending one on the bot account", row)
			}
		})
	}
}
