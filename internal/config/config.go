package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type RefreshCookieSettings struct {
	Name     string
	Path     string
	Domain   string
	Secure   bool
	SameSite http.SameSite
}

type Config struct {
	AppEnv               string
	Port                 string
	DatabaseURL          string
	RedisURL             string
	JWTSecret            string
	CORSAllowedOrigins   []string
	TrustedProxyCIDRs    []string
	AccessTTLMinutes     int
	RefreshTTLDays       int
	RefreshCookie        RefreshCookieSettings
	AuthLoginRateMax     int
	AuthLoginRateWindow  time.Duration
	TelegramBotUsername  string
	TrainerInviteTTLDays int
	BotToken             string
	BotWebhookURL        string
	BotWebhookSecret     string
	// GoogleClientIDs are the OAuth client ids whose ID tokens POST /auth/google
	// accepts. Empty disables Google sign-in.
	GoogleClientIDs []string
	// AppleClientIDs are the audiences POST /auth/apple accepts: the iOS bundle
	// id and, for Android, the Services ID. Empty disables Apple sign-in.
	AppleClientIDs []string
	// AppleAndroidPackage is the Android application id that POST
	// /auth/apple/callback sends the browser back to. Empty disables the
	// callback.
	AppleAndroidPackage string
	// AppleTeamID, AppleKeyID and ApplePrivateKey sign the client secret that
	// DELETE /auth/me uses to revoke a Sign in with Apple authorization. All three
	// are set or none is; none disables the revocation.
	AppleTeamID     string
	AppleKeyID      string
	ApplePrivateKey *ecdsa.PrivateKey
	// APNSTeamID, APNSKeyID and APNSPrivateKey sign the provider token of the iOS
	// push notifications. All three are set or none is; none leaves push off and
	// every notification goes to Telegram.
	APNSTeamID     string
	APNSKeyID      string
	APNSPrivateKey *ecdsa.PrivateKey
	// ClientAnalyticsPageURL is the frontend page the Telegram bot links to for
	// client self-analytics. Empty disables the "Статистика" button.
	ClientAnalyticsPageURL string
	// AppLinkBaseURL is the https address whose /open/... pages open the app, without a
	// trailing slash. Empty leaves the "open in the app" buttons out of Telegram.
	AppLinkBaseURL string
	// GitCommit is the commit the binary was deployed from (RENDER_GIT_COMMIT on
	// Render). Empty locally; reported by GET /health when set.
	GitCommit string
	// BFFSharedSecret is shared with the dashboard's server. Empty disables
	// forwarding of the browser address.
	BFFSharedSecret string
	// MinSupportedVersionIOS and MinSupportedVersionAndroid are MAJOR.MINOR.PATCH
	// strings served by GET /app/config; older app builds must update.
	MinSupportedVersionIOS     string
	MinSupportedVersionAndroid string
	// Flag*Enabled are the feature flags served by GET /app/config.
	FlagArenaEnabled    bool
	FlagHealthEnabled   bool
	FlagTimersEnabled   bool
	FlagStickersEnabled bool
}

// DefaultMinSupportedVersion is served when no minimum version is configured.
const DefaultMinSupportedVersion = "0.0.0"

func (c Config) AccessTokenTTL() time.Duration {
	return time.Duration(c.AccessTTLMinutes) * time.Minute
}

func (c Config) TrainerInviteTTL() time.Duration {
	return time.Duration(c.TrainerInviteTTLDays) * 24 * time.Hour
}

func (c Config) RefreshTokenTTL() time.Duration {
	return time.Duration(c.RefreshTTLDays) * 24 * time.Hour
}

func Load() (Config, error) {
	appEnv := strings.TrimSpace(os.Getenv("APP_ENV"))
	if appEnv == "" {
		appEnv = AppEnvDevelopment
	}

	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}

	accessMin := intFromEnv("ACCESS_TTL_MINUTES", 15)
	if accessMin < 1 {
		accessMin = 15
	}
	refreshDays := intFromEnv("REFRESH_TTL_DAYS", 30)
	if refreshDays < 1 {
		refreshDays = 30
	}

	cookieName := strings.TrimSpace(os.Getenv("REFRESH_COOKIE_NAME"))
	if cookieName == "" {
		cookieName = "mentorix_refresh"
	}
	cookiePath := strings.TrimSpace(os.Getenv("REFRESH_COOKIE_PATH"))
	if cookiePath == "" {
		cookiePath = "/auth"
	}
	cookieDomain := strings.TrimSpace(os.Getenv("REFRESH_COOKIE_DOMAIN"))

	secure := strings.TrimSpace(os.Getenv("REFRESH_COOKIE_SECURE")) == "true"

	sameSite, err := sameSiteFromEnv(strings.TrimSpace(os.Getenv("REFRESH_COOKIE_SAMESITE")))
	if err != nil {
		return Config{}, err
	}

	loginMax := intFromEnv("AUTH_LOGIN_RATE_MAX", 20)
	loginWin := secondsFromEnv("AUTH_LOGIN_RATE_WINDOW_SEC", 900)
	inviteDays := intFromEnv("TRAINER_INVITE_TTL_DAYS", 7)
	if inviteDays < 1 {
		inviteDays = 7
	}

	minIOS, err := minVersionFromEnv("MIN_SUPPORTED_VERSION_IOS")
	if err != nil {
		return Config{}, err
	}
	minAndroid, err := minVersionFromEnv("MIN_SUPPORTED_VERSION_ANDROID")
	if err != nil {
		return Config{}, err
	}
	flagArena, err := flagFromEnv("FLAG_ARENA_ENABLED")
	if err != nil {
		return Config{}, err
	}
	flagHealth, err := flagFromEnv("FLAG_HEALTH_ENABLED")
	if err != nil {
		return Config{}, err
	}
	flagTimers, err := flagFromEnv("FLAG_TIMERS_ENABLED")
	if err != nil {
		return Config{}, err
	}
	flagStickers, err := flagFromEnv("FLAG_STICKERS_ENABLED")
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		AppEnv:             appEnv,
		Port:               port,
		DatabaseURL:        strings.TrimSpace(os.Getenv("DATABASE_URL")),
		RedisURL:           strings.TrimSpace(os.Getenv("REDIS_URL")),
		JWTSecret:          strings.TrimSpace(os.Getenv("JWT_SECRET")),
		CORSAllowedOrigins: parseCommaSeparated(os.Getenv("CORS_ALLOW_ORIGINS")),
		TrustedProxyCIDRs:  parseCommaSeparated(os.Getenv("TRUSTED_PROXY_CIDRS")),
		AccessTTLMinutes:   accessMin,
		RefreshTTLDays:     refreshDays,
		RefreshCookie: RefreshCookieSettings{
			Name:     cookieName,
			Path:     cookiePath,
			Domain:   cookieDomain,
			Secure:   secure,
			SameSite: sameSite,
		},
		AuthLoginRateMax:       loginMax,
		AuthLoginRateWindow:    loginWin,
		TelegramBotUsername:    strings.TrimSpace(os.Getenv("TELEGRAM_BOT_USERNAME")),
		TrainerInviteTTLDays:   inviteDays,
		BotToken:               strings.TrimSpace(os.Getenv("BOT_TOKEN")),
		BotWebhookURL:          strings.TrimRight(strings.TrimSpace(os.Getenv("BOT_WEBHOOK_URL")), "/"),
		BotWebhookSecret:       strings.TrimSpace(os.Getenv("BOT_WEBHOOK_SECRET")),
		GoogleClientIDs:        parseCommaSeparated(os.Getenv("GOOGLE_CLIENT_IDS")),
		AppleClientIDs:         parseCommaSeparated(os.Getenv("APPLE_CLIENT_IDS")),
		AppleAndroidPackage:    strings.TrimSpace(os.Getenv("APPLE_ANDROID_PACKAGE")),
		ClientAnalyticsPageURL: strings.TrimSpace(os.Getenv("CLIENT_ANALYTICS_PAGE_URL")),
		AppLinkBaseURL:         strings.TrimSpace(os.Getenv("APP_LINK_BASE_URL")),
		GitCommit:              strings.TrimSpace(os.Getenv("RENDER_GIT_COMMIT")),
		AppleTeamID:            strings.TrimSpace(os.Getenv("APPLE_TEAM_ID")),
		AppleKeyID:             strings.TrimSpace(os.Getenv("APPLE_KEY_ID")),
		BFFSharedSecret:        strings.TrimSpace(os.Getenv("BFF_SHARED_SECRET")),

		MinSupportedVersionIOS:     minIOS,
		MinSupportedVersionAndroid: minAndroid,
		FlagArenaEnabled:           flagArena,
		FlagHealthEnabled:          flagHealth,
		FlagTimersEnabled:          flagTimers,
		FlagStickersEnabled:        flagStickers,
	}

	if cfg.AppEnv != AppEnvDevelopment {
		return Config{}, fmt.Errorf("config: APP_ENV must be development, got %q", cfg.AppEnv)
	}

	if cfg.JWTSecret == "" {
		return Config{}, fmt.Errorf("config: JWT_SECRET is required")
	}
	if len(cfg.JWTSecret) < 32 {
		return Config{}, fmt.Errorf("config: JWT_SECRET must be at least 32 bytes for HS256")
	}

	if cfg.BFFSharedSecret != "" && len(cfg.BFFSharedSecret) < 32 {
		return Config{}, fmt.Errorf("config: BFF_SHARED_SECRET must be at least 32 bytes")
	}

	if cfg.BotWebhookURL != "" && cfg.BotToken == "" {
		return Config{}, fmt.Errorf("config: BOT_TOKEN is required when BOT_WEBHOOK_URL is set")
	}
	if cfg.BotWebhookURL != "" && cfg.BotWebhookSecret == "" {
		return Config{}, fmt.Errorf("config: BOT_WEBHOOK_SECRET is required when BOT_WEBHOOK_URL is set")
	}

	if cfg.ClientAnalyticsPageURL != "" {
		if err := validatePageURL(cfg.ClientAnalyticsPageURL); err != nil {
			return Config{}, fmt.Errorf("config: CLIENT_ANALYTICS_PAGE_URL %w", err)
		}
	}

	if cfg.AppLinkBaseURL != "" {
		if err := validateLinkBaseURL(cfg.AppLinkBaseURL); err != nil {
			return Config{}, fmt.Errorf("config: APP_LINK_BASE_URL %w", err)
		}
		cfg.AppLinkBaseURL = strings.TrimRight(cfg.AppLinkBaseURL, "/")
	}

	if cfg.AppleAndroidPackage != "" {
		if err := validateAndroidPackage(cfg.AppleAndroidPackage); err != nil {
			return Config{}, fmt.Errorf("config: APPLE_ANDROID_PACKAGE %w", err)
		}
	}

	rawAppleKey := strings.TrimSpace(os.Getenv("APPLE_PRIVATE_KEY"))
	if cfg.AppleTeamID != "" || cfg.AppleKeyID != "" || rawAppleKey != "" {
		key, err := validateAppleKey("APPLE", cfg.AppleTeamID, cfg.AppleKeyID, rawAppleKey)
		if err != nil {
			return Config{}, fmt.Errorf("config: %w", err)
		}
		cfg.ApplePrivateKey = key
	}

	cfg.APNSTeamID = strings.TrimSpace(os.Getenv("APNS_TEAM_ID"))
	cfg.APNSKeyID = strings.TrimSpace(os.Getenv("APNS_KEY_ID"))
	rawAPNSKey := strings.TrimSpace(os.Getenv("APNS_PRIVATE_KEY"))
	if cfg.APNSTeamID != "" || cfg.APNSKeyID != "" || rawAPNSKey != "" {
		key, err := validateAppleKey("APNS", cfg.APNSTeamID, cfg.APNSKeyID, rawAPNSKey)
		if err != nil {
			return Config{}, fmt.Errorf("config: %w", err)
		}
		cfg.APNSPrivateKey = key
	}

	return cfg, nil
}

func sameSiteFromEnv(raw string) (http.SameSite, error) {
	if raw == "" {
		return http.SameSiteLaxMode, nil
	}
	switch strings.ToLower(raw) {
	case SameSiteLax:
		return http.SameSiteLaxMode, nil
	case SameSiteStrict:
		return http.SameSiteStrictMode, nil
	case SameSiteNone:
		return http.SameSiteNoneMode, nil
	default:
		return http.SameSiteDefaultMode, fmt.Errorf("config: REFRESH_COOKIE_SAMESITE must be lax, strict, or none, got %q", raw)
	}
}

var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// minVersionFromEnv reads a MAJOR.MINOR.PATCH version; unset means no minimum.
func minVersionFromEnv(key string) (string, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return DefaultMinSupportedVersion, nil
	}
	if !versionPattern.MatchString(raw) {
		return "", fmt.Errorf("config: %s must be MAJOR.MINOR.PATCH, got %q", key, raw)
	}
	return raw, nil
}

// flagFromEnv reads a boolean feature flag; unset means enabled.
func flagFromEnv(key string) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return true, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("config: %s must be a boolean, got %q", key, raw)
	}
	return v, nil
}

func intFromEnv(key string, defaultVal int) int {
	s := strings.TrimSpace(os.Getenv(key))
	if s == "" {
		return defaultVal
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 {
		return defaultVal
	}
	return v
}

func secondsFromEnv(key string, defaultSec int) time.Duration {
	s := strings.TrimSpace(os.Getenv(key))
	if s == "" {
		return time.Duration(defaultSec) * time.Second
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < 1 {
		return time.Duration(defaultSec) * time.Second
	}
	return time.Duration(v) * time.Second
}

func parseCommaSeparated(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// validatePageURL accepts only an absolute http(s) URL without query and
// fragment: the bot appends its own query string to it.
func validatePageURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("is not a valid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("must use http or https, got %q", u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("must be absolute")
	}
	if strings.ContainsAny(raw, "?#") {
		return fmt.Errorf("must not contain query or fragment")
	}
	return nil
}

// validateLinkBaseURL is validatePageURL for an address that goes into Telegram buttons
// and has to open the app: https only, and nothing secret in it.
func validateLinkBaseURL(raw string) error {
	if err := validatePageURL(raw); err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("is not a valid URL: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("must use https")
	}
	if u.Hostname() == "" {
		return fmt.Errorf("must be absolute")
	}
	if u.User != nil {
		return fmt.Errorf("must not contain a user name")
	}
	return nil
}

var androidPackagePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)

// validateAndroidPackage accepts only a dotted Android application id. The value
// goes into a redirect link, so characters such as ';' and '#' must not pass.
func validateAndroidPackage(raw string) error {
	if !androidPackagePattern.MatchString(raw) {
		return fmt.Errorf("must be an Android package name such as com.example.app, got %q", raw)
	}
	return nil
}

var appleIDPattern = regexp.MustCompile(`^[A-Z0-9]{10}$`)

// validateAppleKey checks the three settings of an Apple .p8 key, named
// <prefix>_TEAM_ID, <prefix>_KEY_ID and <prefix>_PRIVATE_KEY, and returns the parsed
// key. It never puts a value, or a fragment of one, into an error: the messages are
// fixed texts.
func validateAppleKey(prefix, teamID, keyID, rawKey string) (*ecdsa.PrivateKey, error) {
	if teamID == "" || keyID == "" || rawKey == "" {
		return nil, fmt.Errorf("%[1]s_TEAM_ID, %[1]s_KEY_ID and %[1]s_PRIVATE_KEY must be set together or all left empty", prefix)
	}
	if !appleIDPattern.MatchString(teamID) {
		return nil, fmt.Errorf("%s_TEAM_ID must be 10 characters, A-Z and 0-9", prefix)
	}
	if !appleIDPattern.MatchString(keyID) {
		return nil, fmt.Errorf("%s_KEY_ID must be 10 characters, A-Z and 0-9", prefix)
	}
	// A one-line value (a Dashboard field) carries the line breaks as a backslash and an n.
	block, _ := pem.Decode([]byte(strings.ReplaceAll(rawKey, `\n`, "\n")))
	if block == nil {
		return nil, fmt.Errorf("%s_PRIVATE_KEY must be the PEM text of the .p8 file", prefix)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s_PRIVATE_KEY must be a PKCS#8 private key", prefix)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%s_PRIVATE_KEY must be an ECDSA key on curve P-256", prefix)
	}
	return key, nil
}
