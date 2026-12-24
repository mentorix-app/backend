package notification

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/apns"
	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

const (
	platformIOS   = "ios"
	defaultLocale = "ru"

	maxAppVersionRunes = 64
	maxLocaleRunes     = 35
)

// DeviceRequest is the body of PUT /client/push-devices/{installation_id}.
type DeviceRequest struct {
	Platform        string `json:"platform"`
	ApnsEnvironment string `json:"apns_environment"`
	PushToken       string `json:"push_token"`
	AppVersion      string `json:"app_version"`
	Locale          string `json:"locale"`
}

// The token goes into the address of the APNs request, so only hex passes. Apple does not
// fix its length.
var pushTokenPattern = regexp.MustCompile(`^(?:[0-9a-f]{2}){16,256}$`)

// normalize checks the body and returns it as it is stored. No error repeats a value.
func (r DeviceRequest) normalize() (DeviceRequest, error) {
	if r.Platform != platformIOS {
		return r, errors.New("platform must be ios")
	}
	if r.ApnsEnvironment != apns.EnvironmentSandbox && r.ApnsEnvironment != apns.EnvironmentProduction {
		return r, errors.New("apns_environment must be sandbox or production")
	}
	// One spelling, so that a phone is recognised when it changes accounts.
	r.PushToken = strings.ToLower(r.PushToken)
	if !pushTokenPattern.MatchString(r.PushToken) {
		return r, errors.New("push_token must be the hex device token")
	}
	if !shortText(r.AppVersion, maxAppVersionRunes) {
		return r, errors.New("app_version must be at most 64 printable characters")
	}
	if r.Locale == "" {
		r.Locale = defaultLocale
	}
	if !shortText(r.Locale, maxLocaleRunes) {
		return r, errors.New("locale must be at most 35 printable characters")
	}
	return r, nil
}

func shortText(s string, maxRunes int) bool {
	return utf8.RuneCountInString(s) <= maxRunes && strings.IndexFunc(s, unicode.IsControl) < 0
}

type deviceService interface {
	Register(ctx context.Context, userID, installationID uuid.UUID, device DeviceRequest) error
	Unregister(ctx context.Context, userID, installationID uuid.UUID) error
}

// DeviceService keeps the push device registrations.
type DeviceService struct {
	pool *pgxpool.Pool
}

// NewDeviceService builds the service.
func NewDeviceService(pool *pgxpool.Pool) *DeviceService {
	return &DeviceService{pool: pool}
}

// Register stores the installation for userID, taking it over from whoever had it, drops
// other rows with the same token and keeps the user's ten most recently seen devices.
// device must be normalized. ErrUserNotFound when the account is gone.
//
// The user row is locked before any device row: account deletion and the Telegram link
// merge lock it first too, so neither can deadlock with a registration.
func (s *DeviceService) Register(ctx context.Context, userID, installationID uuid.UUID, device DeviceRequest) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin register push device: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlc.New(tx)

	if _, err := q.LockUserForKeyShare(ctx, pgconv.ToPGUUID(userID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		}
		return fmt.Errorf("lock user: %w", err)
	}
	for _, key := range []string{userID.String(), device.PushToken} {
		if err := q.LockPushRegistration(ctx, key); err != nil {
			return fmt.Errorf("lock push registration: %w", err)
		}
	}
	if err := q.DeleteOtherPushDevicesWithToken(ctx, sqlc.DeleteOtherPushDevicesWithTokenParams{
		PushToken:       device.PushToken,
		ApnsEnvironment: device.ApnsEnvironment,
		InstallationID:  pgconv.ToPGUUID(installationID),
	}); err != nil {
		return fmt.Errorf("delete old push devices: %w", err)
	}
	if err := q.UpsertPushDevice(ctx, sqlc.UpsertPushDeviceParams{
		UserID:          pgconv.ToPGUUID(userID),
		InstallationID:  pgconv.ToPGUUID(installationID),
		Platform:        device.Platform,
		ApnsEnvironment: device.ApnsEnvironment,
		PushToken:       device.PushToken,
		AppVersion:      device.AppVersion,
		Locale:          device.Locale,
	}); err != nil {
		return fmt.Errorf("upsert push device: %w", err)
	}
	if err := q.TrimPushDevices(ctx, sqlc.TrimPushDevicesParams{
		UserID:         pgconv.ToPGUUID(userID),
		InstallationID: pgconv.ToPGUUID(installationID),
	}); err != nil {
		return fmt.Errorf("trim push devices: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit register push device: %w", err)
	}
	return nil
}

// Unregister removes the installation when it belongs to userID. Anything else is a no-op.
func (s *DeviceService) Unregister(ctx context.Context, userID, installationID uuid.UUID) error {
	if err := sqlc.New(s.pool).DeletePushDevice(ctx, sqlc.DeletePushDeviceParams{
		InstallationID: pgconv.ToPGUUID(installationID),
		UserID:         pgconv.ToPGUUID(userID),
	}); err != nil {
		return fmt.Errorf("delete push device: %w", err)
	}
	return nil
}
