package appconfig_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/appconfig"
	"mentorix-backend/internal/config"
)

func serve(t *testing.T, cfg config.Config) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	appconfig.Register(e, cfg)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/config", nil))
	return rec
}

func TestRegister_servesConfigWithoutToken(t *testing.T) {
	rec := serve(t, config.Config{
		MinSupportedVersionIOS:     "1.4.0",
		MinSupportedVersionAndroid: "1.3.2",
		FlagArenaEnabled:           false,
		FlagHealthEnabled:          true,
		FlagTimersEnabled:          false,
		FlagStickersEnabled:        true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=300" {
		t.Errorf("Cache-Control = %q", got)
	}
	want := `{"min_supported_version":{"ios":"1.4.0","android":"1.3.2"},` +
		`"flags":{"arena_enabled":false,"health_enabled":true,"timers_enabled":false,"stickers_enabled":true}}`
	if got := rec.Body.String(); got != want+"\n" {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestRegister_emptyVersionsFallBackToDefault(t *testing.T) {
	rec := serve(t, config.Config{})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	want := `{"min_supported_version":{"ios":"0.0.0","android":"0.0.0"},` +
		`"flags":{"arena_enabled":false,"health_enabled":false,"timers_enabled":false,"stickers_enabled":false}}`
	if got := rec.Body.String(); got != want+"\n" {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestRegister_loadDefaultsEnableEverything(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-jwt-secret-at-least-32-chars-long")
	t.Setenv("APP_ENV", "development")
	for _, k := range []string{
		"MIN_SUPPORTED_VERSION_IOS", "MIN_SUPPORTED_VERSION_ANDROID",
		"FLAG_ARENA_ENABLED", "FLAG_HEALTH_ENABLED", "FLAG_TIMERS_ENABLED", "FLAG_STICKERS_ENABLED",
	} {
		t.Setenv(k, "")
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	rec := serve(t, cfg)
	want := `{"min_supported_version":{"ios":"0.0.0","android":"0.0.0"},` +
		`"flags":{"arena_enabled":true,"health_enabled":true,"timers_enabled":true,"stickers_enabled":true}}`
	if got := rec.Body.String(); got != want+"\n" {
		t.Errorf("body = %s, want %s", got, want)
	}
}
