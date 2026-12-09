package clientsticker

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type stickerStore interface {
	List(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]Sticker, error)
	Upsert(ctx context.Context, userID uuid.UUID, date time.Time, icon, color, text string) (Sticker, error)
	Delete(ctx context.Context, userID uuid.UUID, date time.Time) error
}

// Service validates sticker requests and stores them per user. It is safe for concurrent use.
type Service struct {
	store stickerStore
	now   func() time.Time
}

type ServiceOption func(*Service)

// WithClock replaces the clock the upper date bound is measured from.
func WithClock(now func() time.Time) ServiceOption {
	return func(s *Service) { s.now = now }
}

func NewService(pool *pgxpool.Pool, opts ...ServiceOption) *Service {
	return NewServiceWithStore(NewStore(pool), opts...)
}

func NewServiceWithStore(store stickerStore, opts ...ServiceOption) *Service {
	s := &Service{store: store, now: time.Now}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// List returns the user's stickers from..to, both ends included, oldest first. The slice is
// never nil.
func (s *Service) List(ctx context.Context, userID uuid.UUID, fromRaw, toRaw string) ([]Sticker, error) {
	from, err := parseDate("from", fromRaw)
	if err != nil {
		return nil, err
	}
	to, err := parseDate("to", toRaw)
	if err != nil {
		return nil, err
	}
	if from.After(to) {
		return nil, fmt.Errorf("%w: from is after to", ErrValidation)
	}
	// Both dates are UTC midnights, so the division is exact.
	if days := int(to.Sub(from).Hours()/24) + 1; days > MaxRangeDays {
		return nil, fmt.Errorf("%w: range is longer than %d days", ErrValidation, MaxRangeDays)
	}
	items, err := s.store.List(ctx, userID, from, to)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []Sticker{}
	}
	return items, nil
}

// Put creates the sticker of a day or replaces it.
func (s *Service) Put(ctx context.Context, userID uuid.UUID, dateRaw string, req PutRequest) (Sticker, error) {
	date, err := parseDate("date", dateRaw)
	if err != nil {
		return Sticker{}, err
	}
	latest := s.now().UTC().Truncate(24*time.Hour).AddDate(0, 0, maxDaysAhead)
	if date.After(latest) {
		return Sticker{}, fmt.Errorf("%w: date is too far ahead", ErrValidation)
	}
	if !slices.Contains(Icons, req.Icon) {
		return Sticker{}, fmt.Errorf("%w: unknown icon", ErrValidation)
	}
	if !slices.Contains(Colors, req.Color) {
		return Sticker{}, fmt.Errorf("%w: unknown color", ErrValidation)
	}
	text, err := normalizeText(req.Text)
	if err != nil {
		return Sticker{}, err
	}
	return s.store.Upsert(ctx, userID, date, req.Icon, req.Color, text)
}

// Delete removes the sticker of a day. A day with no sticker is not an error.
func (s *Service) Delete(ctx context.Context, userID uuid.UUID, dateRaw string) error {
	date, err := parseDate("date", dateRaw)
	if err != nil {
		return err
	}
	return s.store.Delete(ctx, userID, date)
}

// parseDate accepts only a real calendar date written exactly as YYYY-MM-DD, so "2026-1-5"
// and "2026-02-30" are refused.
func parseDate(field, raw string) (time.Time, error) {
	date, err := time.Parse(time.DateOnly, raw)
	if err != nil || date.Format(time.DateOnly) != raw {
		return time.Time{}, fmt.Errorf("%w: %s must be a date as YYYY-MM-DD", ErrValidation, field)
	}
	return date, nil
}

// normalizeText trims the text and checks it: 1 to MaxTextLen characters, no control or
// direction-changing characters, and something visible.
func normalizeText(raw string) (string, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", fmt.Errorf("%w: text must not be empty", ErrValidation)
	}
	if hasControlCharacter(text) {
		return "", fmt.Errorf("%w: text contains control characters", ErrValidation)
	}
	if !hasVisibleRune(text) {
		return "", fmt.Errorf("%w: text must contain visible characters", ErrValidation)
	}
	if utf8.RuneCountInString(text) > MaxTextLen {
		return "", fmt.Errorf("%w: text is longer than %d characters", ErrValidation, MaxTextLen)
	}
	return text, nil
}

// hasControlCharacter reports a control character other than a line break or a tab, or any
// Unicode format character (category Cf) except the zero-width space, non-joiner and joiner
// (U+200B to U+200D). Format characters such as U+202E right-to-left override can reorder the
// text a client shows; the three allowed ones are needed by scripts and emoji sequences.
// Postgres refuses a NUL in text.
func hasControlCharacter(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return true
		}
		if unicode.Is(unicode.Cf, r) && r != '\u200b' && r != '\u200c' && r != '\u200d' {
			return true
		}
	}
	return false
}

// hasVisibleRune reports a rune that shows something: a zero-width space is not graphic.
func hasVisibleRune(s string) bool {
	for _, r := range s {
		if unicode.IsGraphic(r) && !unicode.IsSpace(r) {
			return true
		}
	}
	return false
}
