//go:build integration

package storetest

import (
	"context"
	"strings"
	"testing"
	"time"

	"mentorix-backend/internal/program"
	"mentorix-backend/internal/trainerclient"
)

// A name from Telegram is cleaned before the invite flow stores it.
func TestTelegramClient_acceptInviteCleansDisplayName(t *testing.T) {
	pool := NewPool(t)
	ctx := context.Background()

	trainerUserID := newTrainer(t, pool, "name-trainer@test.com", "Coach Max")
	svc := trainerclient.NewService(pool, program.NewService(pool), trainerclient.InviteSettings{
		TelegramBotUsername: "mentorix_bot",
		InviteTTL:           time.Hour,
	}, trainerclient.NewMemoryActiveTrainerStore())

	tests := []struct {
		name       string
		telegramID string
		in         string
		want       string
	}{
		{"line break, override and zero width space", "880001", "\u202eIvan\n\u200bPetrov\x00", "Ivan Petrov"},
		{"nothing visible", "880002", "\u200b\u2066\ufeff", "Client"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			invite, err := svc.CreateInvite(ctx, trainerUserID)
			if err != nil {
				t.Fatalf("CreateInvite: %v", err)
			}
			_, token, _ := strings.Cut(invite.InviteURL, "start=inv_")
			accept, err := svc.AcceptInvite(ctx, trainerclient.AcceptInviteRequest{
				Token:          token,
				TelegramUserID: tt.telegramID,
				DisplayName:    tt.in,
			})
			if err != nil {
				t.Fatalf("AcceptInvite: %v", err)
			}

			var got string
			if err := pool.QueryRow(ctx,
				`SELECT display_name FROM mentorix.users WHERE id = $1`, accept.UserID).Scan(&got); err != nil {
				t.Fatalf("read display name: %v", err)
			}
			if got != tt.want {
				t.Errorf("stored name = %q, want %q", got, tt.want)
			}
		})
	}
}
