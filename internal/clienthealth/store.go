package clienthealth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

type Store struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
}

func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, q: sqlc.New(pool)}
}

// upsertDay is one element of the JSON array the upsert reads; its keys are column names.
type upsertDay struct {
	MetricDate       string   `json:"metric_date"`
	Steps            *int     `json:"steps"`
	ActiveEnergyKcal *int     `json:"active_energy_kcal"`
	RestingHeartRate *int     `json:"resting_heart_rate"`
	AvgHeartRate     *int     `json:"avg_heart_rate"`
	SleepMinutes     *int     `json:"sleep_minutes"`
	BodyWeightKg     *float64 `json:"body_weight_kg"`
}

func (s *Store) List(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]Day, error) {
	rows, err := s.q.ListClientHealthDays(ctx, sqlc.ListClientHealthDaysParams{
		ClientUserID: pgconv.ToPGUUID(userID),
		FromDate:     toPGDate(from),
		ToDate:       toPGDate(to),
	})
	if err != nil {
		return nil, fmt.Errorf("list health days: %w", err)
	}
	days := make([]Day, 0, len(rows))
	for _, r := range rows {
		day, err := fromRow(r)
		if err != nil {
			return nil, fmt.Errorf("list health days: %w", err)
		}
		days = append(days, day)
	}
	return days, nil
}

// ListForTrainer returns the days of a client for the trainer with that user id, all stored
// ones in the range, also those from before the consent. One statement reads the link, the
// consent and the days. ErrClientNotFound means there is no link, ErrSharingDisabled that the
// link is not active or the client does not share health data.
func (s *Store) ListForTrainer(ctx context.Context, trainerUserID, clientUserID uuid.UUID, from, to time.Time) ([]Day, error) {
	rows, err := s.q.ListTrainerClientHealthDays(ctx, sqlc.ListTrainerClientHealthDaysParams{
		TrainerUserID: pgconv.ToPGUUID(trainerUserID),
		ClientUserID:  pgconv.ToPGUUID(clientUserID),
		FromDate:      toPGDate(from),
		ToDate:        toPGDate(to),
	})
	if err != nil {
		return nil, fmt.Errorf("list client health days: %w", err)
	}
	if len(rows) == 0 {
		return nil, ErrClientNotFound
	}
	if !rows[0].Shared {
		return nil, ErrSharingDisabled
	}
	days := make([]Day, 0, len(rows))
	for _, r := range rows {
		// A shared link with nothing in the range is one row without a day.
		if !r.MetricDate.Valid {
			continue
		}
		// source and synced_at are NOT NULL in the table, so a row with a date has both.
		day, err := fromRow(sqlc.MentorixClientHealthDailyMetric{
			MetricDate:       r.MetricDate,
			Steps:            r.Steps,
			ActiveEnergyKcal: r.ActiveEnergyKcal,
			RestingHeartRate: r.RestingHeartRate,
			AvgHeartRate:     r.AvgHeartRate,
			SleepMinutes:     r.SleepMinutes,
			BodyWeightKg:     r.BodyWeightKg,
			Source:           *r.Source,
			SyncedAt:         r.SyncedAt.Time,
		})
		if err != nil {
			return nil, fmt.Errorf("list client health days: %w", err)
		}
		days = append(days, day)
	}
	return days, nil
}

// Sync writes the days of one packet in one transaction: a day without a metric is removed,
// every other day is replaced as a whole. The dates must not repeat.
func (s *Store) Sync(ctx context.Context, userID uuid.UUID, source string, days []DayValues) error {
	var empty []pgtype.Date
	var filled []upsertDay
	for _, d := range days {
		if d.Metrics == (Metrics{}) {
			empty = append(empty, toPGDate(d.Date))
			continue
		}
		filled = append(filled, upsertDay{
			MetricDate:       d.Date.Format(time.DateOnly),
			Steps:            d.Steps,
			ActiveEnergyKcal: d.ActiveEnergyKcal,
			RestingHeartRate: d.RestingHeartRate,
			AvgHeartRate:     d.AvgHeartRate,
			SleepMinutes:     d.SleepMinutes,
			BodyWeightKg:     d.BodyWeightKg,
		})
	}
	var payload []byte
	if len(filled) > 0 {
		var err error
		if payload, err = json.Marshal(filled); err != nil {
			return fmt.Errorf("sync health days: encode: %w", err)
		}
	}
	id := pgconv.ToPGUUID(userID)
	err := s.withUserLock(ctx, id, func(q *sqlc.Queries) error {
		if len(empty) > 0 {
			if err := q.DeleteClientHealthDays(ctx, sqlc.DeleteClientHealthDaysParams{ClientUserID: id, Dates: empty}); err != nil {
				return fmt.Errorf("delete empty days: %w", err)
			}
		}
		if len(filled) == 0 {
			return nil
		}
		if err := q.UpsertClientHealthDays(ctx, sqlc.UpsertClientHealthDaysParams{ClientUserID: id, Source: source, Days: payload}); err != nil {
			return fmt.Errorf("upsert days: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sync health days: %w", err)
	}
	return nil
}

// DeleteAll removes every day of the user. No rows is not an error. A missing account is
// ErrUserNotFound: after a Telegram link merge its days live on under the surviving one.
func (s *Store) DeleteAll(ctx context.Context, userID uuid.UUID) error {
	id := pgconv.ToPGUUID(userID)
	err := s.withUserLock(ctx, id, func(q *sqlc.Queries) error {
		return q.DeleteAllClientHealthDays(ctx, id)
	})
	if err != nil {
		return fmt.Errorf("delete health days: %w", err)
	}
	return nil
}

// withUserLock runs write in a transaction that holds the user's row, so the writes of one
// user and the account's deletion run one after another. A missing row is ErrUserNotFound.
func (s *Store) withUserLock(ctx context.Context, userID pgtype.UUID, write func(*sqlc.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	// Rollback after a commit is a no-op that reports the transaction as closed.
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	if _, err := q.LockClientHealthUser(ctx, userID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		}
		return fmt.Errorf("lock user: %w", err)
	}
	if err := write(q); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func toPGDate(d time.Time) pgtype.Date {
	return pgtype.Date{Time: d, Valid: true}
}

func intValue(v *int32) *int {
	if v == nil {
		return nil
	}
	n := int(*v)
	return &n
}

func fromRow(r sqlc.MentorixClientHealthDailyMetric) (Day, error) {
	day := Day{
		Date:             r.MetricDate.Time.Format(time.DateOnly),
		Steps:            intValue(r.Steps),
		ActiveEnergyKcal: intValue(r.ActiveEnergyKcal),
		RestingHeartRate: intValue(r.RestingHeartRate),
		AvgHeartRate:     intValue(r.AvgHeartRate),
		SleepMinutes:     intValue(r.SleepMinutes),
		Source:           r.Source,
		SyncedAt:         r.SyncedAt.UTC(),
	}
	if r.BodyWeightKg.Valid {
		weight, err := r.BodyWeightKg.Float64Value()
		if err != nil {
			return Day{}, fmt.Errorf("body weight: %w", err)
		}
		day.BodyWeightKg = &weight.Float64
	}
	return day, nil
}
