package app

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/config"
)

// Without a bot token the worker has a channel only when APNs is configured.
func TestMount_apnsSettingsTurnOnPush(t *testing.T) {
	// The pool connects on first use; nothing here uses it.
	pool, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none")
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("key: %v", err)
	}

	for name, tt := range map[string]struct {
		cfg   config.Config
		sends bool
	}{
		"nothing": {config.Config{}, false},
		"apns":    {config.Config{APNSTeamID: "TEAM123456", APNSKeyID: "KEY9876543", APNSPrivateKey: key}, true},
	} {
		res := Mount(echo.New(), Deps{Config: tt.cfg, Pool: pool})
		if res.Worker == nil || res.Worker.Sends() != tt.sends {
			t.Errorf("%s: sends = %v, want %v", name, res.Worker != nil && res.Worker.Sends(), tt.sends)
		}
	}
}
