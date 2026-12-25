package clienthealth

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type healthStore interface {
	List(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]Day, error)
	ListForTrainer(ctx context.Context, trainerUserID, clientUserID uuid.UUID, from, to time.Time) ([]Day, error)
	Sync(ctx context.Context, userID uuid.UUID, source string, days []DayValues) error
	DeleteAll(ctx context.Context, userID uuid.UUID) error
}

// Service validates health requests and stores the days per user. It is safe for concurrent use.
type Service struct {
	store healthStore
	now   func() time.Time
}

type ServiceOption func(*Service)

// WithClock replaces the clock the write window is measured from.
func WithClock(now func() time.Time) ServiceOption {
	return func(s *Service) { s.now = now }
}

func NewService(pool *pgxpool.Pool, opts ...ServiceOption) *Service {
	return NewServiceWithStore(NewStore(pool), opts...)
}

func NewServiceWithStore(store healthStore, opts ...ServiceOption) *Service {
	s := &Service{store: store, now: time.Now}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// List returns the user's days from..to, both ends included, oldest first. The slice is
// never nil.
func (s *Service) List(ctx context.Context, userID uuid.UUID, fromRaw, toRaw string) ([]Day, error) {
	from, to, err := parseRange(fromRaw, toRaw)
	if err != nil {
		return nil, err
	}
	items, err := s.store.List(ctx, userID, from, to)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []Day{}
	}
	return items, nil
}

// ListForTrainer is List for a trainer reading a client. The range is checked before anything
// is looked up, so a bad one says nothing about the link. ErrClientNotFound and
// ErrSharingDisabled come from the store.
func (s *Service) ListForTrainer(ctx context.Context, trainerUserID, clientUserID uuid.UUID, fromRaw, toRaw string) ([]Day, error) {
	from, to, err := parseRange(fromRaw, toRaw)
	if err != nil {
		return nil, err
	}
	items, err := s.store.ListForTrainer(ctx, trainerUserID, clientUserID, from, to)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []Day{}
	}
	return items, nil
}

// Sync replaces each day of the packet as a whole; a day with no metric is removed. One bad
// value refuses the whole packet and nothing is written.
func (s *Service) Sync(ctx context.Context, userID uuid.UUID, req PutRequest) error {
	days, err := s.checkPacket(req)
	if err != nil {
		return err
	}
	return s.store.Sync(ctx, userID, req.Source, days)
}

// DeleteAll removes every day of the user. Having none is not an error.
func (s *Service) DeleteAll(ctx context.Context, userID uuid.UUID) error {
	return s.store.DeleteAll(ctx, userID)
}

func (s *Service) checkPacket(req PutRequest) ([]DayValues, error) {
	if !slices.Contains(Sources, req.Source) {
		return nil, fmt.Errorf("%w: unknown source", ErrValidation)
	}
	if len(req.Items) == 0 || len(req.Items) > MaxItems {
		return nil, fmt.Errorf("%w: items must hold 1 to %d days", ErrValidation, MaxItems)
	}
	today := s.now().UTC().Truncate(24 * time.Hour)
	earliest, latest := today.AddDate(0, 0, -maxDaysBack), today.AddDate(0, 0, maxDaysAhead)
	days := make([]DayValues, 0, len(req.Items))
	seen := make(map[time.Time]bool, len(req.Items))
	for i, item := range req.Items {
		date, err := parseDate(item.Date)
		if err != nil {
			// The date is itself the bad value, so the item is named by its position.
			return nil, fmt.Errorf("%w: items[%d].date must be a date as YYYY-MM-DD", ErrValidation, i)
		}
		if date.Before(earliest) || date.After(latest) {
			return nil, fmt.Errorf("%w: %s: date is outside the accepted window", ErrValidation, item.Date)
		}
		if seen[date] {
			return nil, fmt.Errorf("%w: %s: date is given twice", ErrValidation, item.Date)
		}
		seen[date] = true
		metrics, err := checkMetrics(item)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrValidation, item.Date, err)
		}
		days = append(days, DayValues{Date: date, Metrics: metrics})
	}
	return days, nil
}

// checkMetrics returns the values of one day. Its errors name the field, never the value.
func checkMetrics(item PutDay) (Metrics, error) {
	var m Metrics
	for _, f := range []struct {
		name     string
		in       *float64
		min, max int
		out      **int
	}{
		{"steps", item.Steps, MinSteps, MaxSteps, &m.Steps},
		{"active_energy_kcal", item.ActiveEnergyKcal, MinActiveEnergyKcal, MaxActiveEnergyKcal, &m.ActiveEnergyKcal},
		{"resting_heart_rate", item.RestingHeartRate, MinHeartRate, MaxHeartRate, &m.RestingHeartRate},
		{"avg_heart_rate", item.AvgHeartRate, MinHeartRate, MaxHeartRate, &m.AvgHeartRate},
		{"sleep_minutes", item.SleepMinutes, MinSleepMinutes, MaxSleepMinutes, &m.SleepMinutes},
	} {
		if f.in == nil {
			continue
		}
		v := *f.in
		// Written as a negation so that NaN is refused too.
		if !(v >= float64(f.min) && v <= float64(f.max)) {
			return Metrics{}, fmt.Errorf("%s is out of range", f.name)
		}
		if v != math.Trunc(v) {
			return Metrics{}, fmt.Errorf("%s must be a whole number", f.name)
		}
		whole := int(v)
		*f.out = &whole
	}
	if item.BodyWeightKg != nil {
		// Rounded first, to the two decimals the column keeps, so that what passes here
		// also passes the column's CHECK.
		weight := math.Round(*item.BodyWeightKg*100) / 100
		if !(weight >= MinBodyWeightKg && weight <= MaxBodyWeightKg) {
			return Metrics{}, fmt.Errorf("body_weight_kg is out of range")
		}
		m.BodyWeightKg = &weight
	}
	return m, nil
}

// parseRange reads the inclusive from..to of a read.
func parseRange(fromRaw, toRaw string) (from, to time.Time, err error) {
	if from, err = parseDate(fromRaw); err != nil {
		return from, to, fmt.Errorf("%w: from must be a date as YYYY-MM-DD", ErrValidation)
	}
	if to, err = parseDate(toRaw); err != nil {
		return from, to, fmt.Errorf("%w: to must be a date as YYYY-MM-DD", ErrValidation)
	}
	if from.After(to) {
		return from, to, fmt.Errorf("%w: from is after to", ErrValidation)
	}
	// Both dates are UTC midnights, so the division is exact.
	if days := int(to.Sub(from).Hours()/24) + 1; days > MaxRangeDays {
		return from, to, fmt.Errorf("%w: range is longer than %d days", ErrValidation, MaxRangeDays)
	}
	return from, to, nil
}

// parseDate accepts only a real calendar date written exactly as YYYY-MM-DD.
func parseDate(raw string) (time.Time, error) {
	date, err := time.Parse(time.DateOnly, raw)
	if err != nil || date.Format(time.DateOnly) != raw {
		return time.Time{}, ErrValidation
	}
	return date, nil
}
