package config

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func setMinimalEnv(t *testing.T) {
	t.Helper()
	t.Setenv("JWT_SECRET", "test-jwt-secret-at-least-32-chars-long")
	t.Setenv("APP_ENV", "development")
}

func TestLoad_requiresJWTSecret(t *testing.T) {
	t.Setenv("JWT_SECRET", "")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error for empty JWT_SECRET")
	}
}

func TestLoad_jwtSecretMinLength(t *testing.T) {
	t.Setenv("JWT_SECRET", "too-short")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error for short JWT_SECRET")
	}
}

func TestLoad_defaults(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("PORT", "")
	t.Setenv("ACCESS_TTL_MINUTES", "")
	t.Setenv("REFRESH_TTL_DAYS", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != "8080" {
		t.Errorf("Port = %q, want 8080", cfg.Port)
	}
	if cfg.AccessTTLMinutes != 15 {
		t.Errorf("AccessTTLMinutes = %d, want 15", cfg.AccessTTLMinutes)
	}
	if cfg.RefreshTTLDays != 30 {
		t.Errorf("RefreshTTLDays = %d, want 30", cfg.RefreshTTLDays)
	}
	if cfg.AccessTokenTTL() != 15*time.Minute {
		t.Errorf("AccessTokenTTL = %v", cfg.AccessTokenTTL())
	}
	if cfg.RefreshTokenTTL() != 30*24*time.Hour {
		t.Errorf("RefreshTokenTTL = %v", cfg.RefreshTokenTTL())
	}
}

func TestLoad_refreshCookie(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("REFRESH_COOKIE_NAME", "custom_refresh")
	t.Setenv("REFRESH_COOKIE_PATH", "/api/auth")
	t.Setenv("REFRESH_COOKIE_SAMESITE", "strict")
	t.Setenv("REFRESH_COOKIE_SECURE", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.RefreshCookie.Name != "custom_refresh" {
		t.Errorf("cookie name = %q", cfg.RefreshCookie.Name)
	}
	if cfg.RefreshCookie.Path != "/api/auth" {
		t.Errorf("cookie path = %q", cfg.RefreshCookie.Path)
	}
	if cfg.RefreshCookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("SameSite = %v, want Strict", cfg.RefreshCookie.SameSite)
	}
	if !cfg.RefreshCookie.Secure {
		t.Error("expected Secure=true")
	}
}

func TestLoad_invalidSameSite(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("REFRESH_COOKIE_SAMESITE", "invalid")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error for invalid REFRESH_COOKIE_SAMESITE")
	}
}

func TestLoad_rateLimits(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("AUTH_LOGIN_RATE_MAX", "5")
	t.Setenv("AUTH_LOGIN_RATE_WINDOW_SEC", "60")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AuthLoginRateMax != 5 || cfg.AuthLoginRateWindow != 60*time.Second {
		t.Errorf("login rate: max=%d window=%v", cfg.AuthLoginRateMax, cfg.AuthLoginRateWindow)
	}
}

func TestLoad_corsOrigins(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("CORS_ALLOW_ORIGINS", " http://localhost:3000 , https://app.example.com ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.CORSAllowedOrigins) != 2 {
		t.Fatalf("origins = %v", cfg.CORSAllowedOrigins)
	}
	if cfg.CORSAllowedOrigins[0] != "http://localhost:3000" {
		t.Errorf("first origin = %q", cfg.CORSAllowedOrigins[0])
	}
}

func TestLoad_googleClientIDs(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("GOOGLE_CLIENT_IDS", " web.id , ios.id ,, ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.GoogleClientIDs) != 2 || cfg.GoogleClientIDs[0] != "web.id" || cfg.GoogleClientIDs[1] != "ios.id" {
		t.Fatalf("GoogleClientIDs = %v", cfg.GoogleClientIDs)
	}
}

func TestLoad_googleClientIDsDefaultEmpty(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("GOOGLE_CLIENT_IDS", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.GoogleClientIDs) != 0 {
		t.Fatalf("GoogleClientIDs = %v, want empty", cfg.GoogleClientIDs)
	}
}

func TestLoad_appleClientIDs(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("APPLE_CLIENT_IDS", " com.example.app , com.example.service ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.AppleClientIDs) != 2 || cfg.AppleClientIDs[0] != "com.example.app" || cfg.AppleClientIDs[1] != "com.example.service" {
		t.Fatalf("AppleClientIDs = %v", cfg.AppleClientIDs)
	}
}

func TestLoad_appleClientIDsDefaultEmpty(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("APPLE_CLIENT_IDS", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.AppleClientIDs) != 0 {
		t.Fatalf("AppleClientIDs = %v, want empty", cfg.AppleClientIDs)
	}
}

func TestLoad_appleAndroidPackage(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"two segments", "com.mentorix", "com.mentorix"},
		{"three segments", "com.mentorix.mobile", "com.mentorix.mobile"},
		{"underscore and digits", "com.mentorix_app.v2", "com.mentorix_app.v2"},
		{"surrounding spaces are trimmed", " com.mentorix.mobile ", "com.mentorix.mobile"},
		{"whitespace only means off", " \t ", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setMinimalEnv(t)
			t.Setenv("APPLE_ANDROID_PACKAGE", tc.raw)

			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.AppleAndroidPackage != tc.want {
				t.Errorf("AppleAndroidPackage = %q, want %q", cfg.AppleAndroidPackage, tc.want)
			}
		})
	}
}

func TestLoad_appleAndroidPackageDefaultEmpty(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("APPLE_ANDROID_PACKAGE", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AppleAndroidPackage != "" {
		t.Fatalf("AppleAndroidPackage = %q, want empty", cfg.AppleAndroidPackage)
	}
}

func TestLoad_appleAndroidPackage_invalid(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"semicolon injects intent extras", "com.x;S.evil=1"},
		{"space inside", "com.mentorix mobile"},
		{"line break inside", "com.mentorix\nmobile"},
		{"single segment", "mentorix"},
		{"trailing dot", "com.mentorix.mobile."},
		{"leading dot", ".com.mentorix"},
		{"empty segment", "com..mentorix"},
		{"first segment starts with a digit", "1com.mentorix"},
		{"later segment starts with a digit", "com.1mentorix"},
		{"hyphen", "com.mentorix-mobile"},
		{"fragment marker", "com.mentorix#Intent"},
		{"non-ASCII letters", "com.мир"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setMinimalEnv(t)
			t.Setenv("APPLE_ANDROID_PACKAGE", tc.raw)
			_, err := Load()
			if err == nil {
				t.Fatalf("expected error for %q", tc.raw)
			}
			if !strings.Contains(err.Error(), "APPLE_ANDROID_PACKAGE") {
				t.Errorf("error %q does not name APPLE_ANDROID_PACKAGE", err)
			}
		})
	}
}

func TestLoad_invalidAppEnv(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("APP_ENV", "staging")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error for invalid APP_ENV")
	}
}

func TestLoad_sameSiteDefaults(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("REFRESH_COOKIE_SAMESITE", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.RefreshCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("default SameSite = %v, want Lax", cfg.RefreshCookie.SameSite)
	}
	if cfg.RefreshCookie.Secure {
		t.Error("expected Secure=false by default")
	}
}

func TestLoad_rejectsProductionAppEnv(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("APP_ENV", "production")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error for APP_ENV=production")
	}
}

func TestLoad_sameSiteLaxAndNone(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("REFRESH_COOKIE_SAMESITE", "lax")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load lax: %v", err)
	}
	if cfg.RefreshCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite = %v", cfg.RefreshCookie.SameSite)
	}

	t.Setenv("REFRESH_COOKIE_SAMESITE", "none")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load none: %v", err)
	}
	if cfg.RefreshCookie.SameSite != http.SameSiteNoneMode {
		t.Errorf("SameSite = %v", cfg.RefreshCookie.SameSite)
	}
}

func TestLoad_trainerInviteSettings(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("TRAINER_INVITE_TTL_DAYS", "14")
	t.Setenv("TELEGRAM_BOT_USERNAME", "mentorix_bot")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TrainerInviteTTLDays != 14 {
		t.Errorf("TrainerInviteTTLDays = %d, want 14", cfg.TrainerInviteTTLDays)
	}
	if cfg.TrainerInviteTTL() != 14*24*time.Hour {
		t.Errorf("TrainerInviteTTL = %v", cfg.TrainerInviteTTL())
	}
	if cfg.TelegramBotUsername != "mentorix_bot" {
		t.Errorf("TelegramBotUsername = %q", cfg.TelegramBotUsername)
	}
}

func TestLoad_trainerInviteTTLDefaultWhenInvalid(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("TRAINER_INVITE_TTL_DAYS", "0")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TrainerInviteTTLDays != 7 {
		t.Errorf("TrainerInviteTTLDays = %d, want 7", cfg.TrainerInviteTTLDays)
	}
}

func TestLoad_botTokenOptional(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("BOT_TOKEN", " 123:abc ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.BotToken != "123:abc" {
		t.Errorf("BotToken = %q, want 123:abc", cfg.BotToken)
	}
}

func TestLoad_webhookRequiresTokenAndSecret(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("BOT_WEBHOOK_URL", "https://api.example.com/telegram/webhook")

	_, err := Load()
	if err == nil {
		t.Fatal("expected error without BOT_TOKEN")
	}

	t.Setenv("BOT_TOKEN", "123:abc")
	_, err = Load()
	if err == nil {
		t.Fatal("expected error without BOT_WEBHOOK_SECRET")
	}
}

func TestLoad_clientAnalyticsPageURL(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("CLIENT_ANALYTICS_PAGE_URL", " https://app.example.com/stats ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ClientAnalyticsPageURL != "https://app.example.com/stats" {
		t.Errorf("url = %q", cfg.ClientAnalyticsPageURL)
	}
}

func TestLoad_clientAnalyticsPageURL_optional(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("CLIENT_ANALYTICS_PAGE_URL", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ClientAnalyticsPageURL != "" {
		t.Errorf("url = %q, want empty", cfg.ClientAnalyticsPageURL)
	}
}

func TestLoad_gitCommit(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("RENDER_GIT_COMMIT", " 0123abcd ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GitCommit != "0123abcd" {
		t.Errorf("GitCommit = %q, want 0123abcd", cfg.GitCommit)
	}
}

func TestLoad_gitCommit_optional(t *testing.T) {
	setMinimalEnv(t)
	t.Setenv("RENDER_GIT_COMMIT", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.GitCommit != "" {
		t.Errorf("GitCommit = %q, want empty", cfg.GitCommit)
	}
}

func TestLoad_clientAnalyticsPageURL_invalid(t *testing.T) {
	for _, raw := range []string{
		"app.example.com/stats",             // no scheme
		"ftp://app.example.com/stats",       // wrong scheme
		"https://app.example.com/stats?x=1", // query is reserved for the link
		"https://app.example.com/stats#top", // fragment
		"https://app.example.com/stats?",    // bare query marker
		"https://app.example.com/stats#",    // bare fragment marker
	} {
		t.Run(raw, func(t *testing.T) {
			setMinimalEnv(t)
			t.Setenv("CLIENT_ANALYTICS_PAGE_URL", raw)
			if _, err := Load(); err == nil {
				t.Fatalf("expected error for %q", raw)
			}
		})
	}
}

func TestLoad_bffSharedSecret(t *testing.T) {
	const short = "bff-secret-of-exactly-31-bytes!"
	const valid = "bff-secret-of-exactly-32-bytes!!"

	tests := []struct {
		name    string
		value   string
		wantErr bool
		want    string
	}{
		{name: "empty disables the feature", value: "", want: ""},
		{name: "31 bytes is rejected", value: short, wantErr: true},
		{name: "32 bytes loads", value: valid, want: valid},
		{name: "surrounding spaces are trimmed", value: "  " + valid + "\n", want: valid},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setMinimalEnv(t)
			t.Setenv("BFF_SHARED_SECRET", tt.value)
			cfg, err := Load()
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				if !strings.Contains(err.Error(), "BFF_SHARED_SECRET") {
					t.Errorf("error %q does not name BFF_SHARED_SECRET", err)
				}
				if strings.Contains(err.Error(), tt.value) {
					t.Errorf("error leaks the secret: %q", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.BFFSharedSecret != tt.want {
				t.Errorf("BFFSharedSecret does not match the expected value (len %d, want len %d)", len(cfg.BFFSharedSecret), len(tt.want))
			}
		})
	}
}

func TestLoad_appConfigDefaults(t *testing.T) {
	setMinimalEnv(t)
	for _, k := range []string{
		"MIN_SUPPORTED_VERSION_IOS", "MIN_SUPPORTED_VERSION_ANDROID",
		"FLAG_ARENA_ENABLED", "FLAG_HEALTH_ENABLED", "FLAG_TIMERS_ENABLED", "FLAG_STICKERS_ENABLED",
	} {
		t.Setenv(k, "")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MinSupportedVersionIOS != "0.0.0" || cfg.MinSupportedVersionAndroid != "0.0.0" {
		t.Errorf("versions = %q, %q, want 0.0.0", cfg.MinSupportedVersionIOS, cfg.MinSupportedVersionAndroid)
	}
	if !cfg.FlagArenaEnabled || !cfg.FlagHealthEnabled || !cfg.FlagTimersEnabled || !cfg.FlagStickersEnabled {
		t.Errorf("flags = %v %v %v %v, want all true",
			cfg.FlagArenaEnabled, cfg.FlagHealthEnabled, cfg.FlagTimersEnabled, cfg.FlagStickersEnabled)
	}
}

func TestLoad_minSupportedVersion(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{"valid", "1.2.3", "1.2.3", false},
		{"valid with spaces", " 10.20.30 ", "10.20.30", false},
		{"blank is default", " ", "0.0.0", false},
		{"v prefix", "v1.0.0", "", true},
		{"two parts", "1.0", "", true},
		{"prerelease", "1.0.0-beta", "", true},
		{"four parts", "1.0.0.0", "", true},
		{"letters", "a.b.c", "", true},
		{"signed part", "1.+2.3", "", true},
	}
	for _, key := range []string{"MIN_SUPPORTED_VERSION_IOS", "MIN_SUPPORTED_VERSION_ANDROID"} {
		for _, tt := range tests {
			t.Run(key+"/"+tt.name, func(t *testing.T) {
				setMinimalEnv(t)
				t.Setenv("MIN_SUPPORTED_VERSION_IOS", "")
				t.Setenv("MIN_SUPPORTED_VERSION_ANDROID", "")
				t.Setenv(key, tt.raw)
				cfg, err := Load()
				if tt.wantErr {
					if err == nil {
						t.Fatal("expected error")
					}
					want := "config: " + key + " must be MAJOR.MINOR.PATCH, got"
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("error = %q, want it to contain %q", err, want)
					}
					return
				}
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				got := cfg.MinSupportedVersionIOS
				if key == "MIN_SUPPORTED_VERSION_ANDROID" {
					got = cfg.MinSupportedVersionAndroid
				}
				if got != tt.want {
					t.Fatalf("version = %q, want %q", got, tt.want)
				}
			})
		}
	}
}

func TestLoad_featureFlags(t *testing.T) {
	keys := []string{"FLAG_ARENA_ENABLED", "FLAG_HEALTH_ENABLED", "FLAG_TIMERS_ENABLED", "FLAG_STICKERS_ENABLED"}
	pick := func(cfg Config, key string) bool {
		switch key {
		case "FLAG_ARENA_ENABLED":
			return cfg.FlagArenaEnabled
		case "FLAG_HEALTH_ENABLED":
			return cfg.FlagHealthEnabled
		case "FLAG_TIMERS_ENABLED":
			return cfg.FlagTimersEnabled
		default:
			return cfg.FlagStickersEnabled
		}
	}
	tests := []struct {
		name    string
		raw     string
		want    bool
		wantErr bool
	}{
		{"unset is true", "", true, false},
		{"blank is true", " ", true, false},
		{"true", "true", true, false},
		{"TRUE", "TRUE", true, false},
		{"1", "1", true, false},
		{"false", "false", false, false},
		{"0", "0", false, false},
		{"padded false", " false ", false, false},
		{"yes", "yes", false, true},
		{"junk", "maybe", false, true},
	}
	for _, key := range keys {
		for _, tt := range tests {
			t.Run(key+"/"+tt.name, func(t *testing.T) {
				setMinimalEnv(t)
				for _, k := range keys {
					t.Setenv(k, "")
				}
				t.Setenv(key, tt.raw)
				cfg, err := Load()
				if tt.wantErr {
					if err == nil || !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "must be a boolean") {
						t.Fatalf("error = %v, want it to name %s and say it must be a boolean", err, key)
					}
					return
				}
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				if got := pick(cfg, key); got != tt.want {
					t.Fatalf("%s = %v, want %v", key, got, tt.want)
				}
				for _, other := range keys {
					if other != key && !pick(cfg, other) {
						t.Fatalf("%s changed with %s", other, key)
					}
				}
			})
		}
	}
}

func TestLoad_appLinkBaseURL(t *testing.T) {
	for raw, want := range map[string]string{
		"":                                "",
		" https://app.example.com ":       "https://app.example.com",
		"https://app.example.com/":        "https://app.example.com",
		"https://app.example.com/links//": "https://app.example.com/links",
		"https://app.example.com:8443":    "https://app.example.com:8443",
	} {
		t.Run(raw, func(t *testing.T) {
			setMinimalEnv(t)
			t.Setenv("APP_LINK_BASE_URL", raw)
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.AppLinkBaseURL != want {
				t.Errorf("AppLinkBaseURL = %q, want %q", cfg.AppLinkBaseURL, want)
			}
		})
	}
}

func TestLoad_appLinkBaseURL_invalid(t *testing.T) {
	for _, raw := range []string{
		"app.example.com", "http://app.example.com", "mentorix://open", "https://",
		"https://app.example.com?x=1", "https://app.example.com?", "https://app.example.com#top",
		"https://user@app.example.com", "https://:443",
	} {
		t.Run(raw, func(t *testing.T) {
			setMinimalEnv(t)
			t.Setenv("APP_LINK_BASE_URL", raw)
			if _, err := Load(); err == nil {
				t.Fatalf("expected error for %q", raw)
			}
		})
	}
}
