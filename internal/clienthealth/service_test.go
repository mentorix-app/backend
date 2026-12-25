package clienthealth

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fakeStore struct {
	listed  []Day
	listErr error
	syncErr error
	delErr  error

	listUser         uuid.UUID
	listFrom, listTo time.Time
	syncUser         uuid.UUID
	syncSource       string
	synced           []DayValues
	delUser          uuid.UUID
	calls            int

	trainerUser, clientUser uuid.UUID
	trainerErr              error
}

func (f *fakeStore) List(_ context.Context, userID uuid.UUID, from, to time.Time) ([]Day, error) {
	f.calls++
	f.listUser, f.listFrom, f.listTo = userID, from, to
	return f.listed, f.listErr
}

func (f *fakeStore) ListForTrainer(_ context.Context, trainerUserID, clientUserID uuid.UUID, from, to time.Time) ([]Day, error) {
	f.calls++
	f.trainerUser, f.clientUser, f.listFrom, f.listTo = trainerUserID, clientUserID, from, to
	return f.listed, f.trainerErr
}

func (f *fakeStore) Sync(_ context.Context, userID uuid.UUID, source string, days []DayValues) error {
	f.calls++
	f.syncUser, f.syncSource, f.synced = userID, source, days
	return f.syncErr
}

func (f *fakeStore) DeleteAll(_ context.Context, userID uuid.UUID) error {
	f.calls++
	f.delUser = userID
	return f.delErr
}

// fixedNow is 2026-12-09 23:30 UTC.
var fixedNow = time.Date(2026, 12, 9, 23, 30, 0, 0, time.UTC)

func newTestService(store *fakeStore) *Service {
	return NewServiceWithStore(store, WithClock(func() time.Time { return fixedNow }))
}

func num(v float64) *float64 { return &v }

func date(t *testing.T, raw string) time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return d
}

func syncOne(store *fakeStore, day PutDay) error {
	return newTestService(store).Sync(context.Background(), uuid.New(), PutRequest{Source: "ios_healthkit", Items: []PutDay{day}})
}

func TestService_Sync_metricBounds(t *testing.T) {
	const day = "2026-12-09"
	fields := []struct {
		field    string
		set      func(d *PutDay, v float64)
		min, max float64
	}{
		{"steps", func(d *PutDay, v float64) { d.Steps = &v }, 0, 200000},
		{"active_energy_kcal", func(d *PutDay, v float64) { d.ActiveEnergyKcal = &v }, 0, 20000},
		{"resting_heart_rate", func(d *PutDay, v float64) { d.RestingHeartRate = &v }, 20, 250},
		{"avg_heart_rate", func(d *PutDay, v float64) { d.AvgHeartRate = &v }, 20, 250},
		{"sleep_minutes", func(d *PutDay, v float64) { d.SleepMinutes = &v }, 0, 1440},
		{"body_weight_kg", func(d *PutDay, v float64) { d.BodyWeightKg = &v }, 20, 400},
	}
	for _, f := range fields {
		for _, tc := range []struct {
			value float64
			ok    bool
		}{
			{f.min, true}, {f.max, true}, {f.min - 1, false}, {f.max + 1, false},
			{math.NaN(), false}, {math.Inf(1), false}, {math.Inf(-1), false}, {1e300, false},
		} {
			store := &fakeStore{}
			d := PutDay{Date: day}
			f.set(&d, tc.value)
			err := syncOne(store, d)
			if tc.ok {
				if err != nil || store.calls != 1 {
					t.Errorf("%s = %v: err = %v, calls = %d, want accepted", f.field, tc.value, err, store.calls)
				}
				continue
			}
			if !errors.Is(err, ErrValidation) || store.calls != 0 {
				t.Errorf("%s = %v: err = %v, calls = %d, want refused before the store", f.field, tc.value, err, store.calls)
				continue
			}
			want := "validation failed: " + day + ": " + f.field + " is out of range"
			if err.Error() != want {
				t.Errorf("%s = %v: message = %q, want %q", f.field, tc.value, err.Error(), want)
			}
		}
	}
}

func TestService_Sync_integerMetricsMustBeWhole(t *testing.T) {
	for field, d := range map[string]PutDay{
		"steps":              {Steps: num(1234.5)},
		"active_energy_kcal": {ActiveEnergyKcal: num(10.1)},
		"resting_heart_rate": {RestingHeartRate: num(60.9)},
		"avg_heart_rate":     {AvgHeartRate: num(70.5)},
		"sleep_minutes":      {SleepMinutes: num(420.25)},
	} {
		d.Date = "2026-12-09"
		store := &fakeStore{}
		err := syncOne(store, d)
		if !errors.Is(err, ErrValidation) || store.calls != 0 {
			t.Errorf("%s: err = %v, calls = %d, want refused", field, err, store.calls)
			continue
		}
		if want := "validation failed: 2026-12-09: " + field + " must be a whole number"; err.Error() != want {
			t.Errorf("message = %q, want %q", err.Error(), want)
		}
	}
}

func TestService_Sync_weightIsRoundedBeforeTheRangeCheck(t *testing.T) {
	for _, tc := range []struct {
		in, want float64
		ok       bool
	}{
		{78.4, 78.4, true},
		{78.40000152587891, 78.4, true},
		{78.456, 78.46, true},
		{19.996, 20, true},
		{400.004, 400, true},
		{19.994, 0, false},
		{400.006, 0, false},
	} {
		store := &fakeStore{}
		err := syncOne(store, PutDay{Date: "2026-12-09", BodyWeightKg: num(tc.in)})
		if !tc.ok {
			if !errors.Is(err, ErrValidation) {
				t.Errorf("%v: err = %v, want refused", tc.in, err)
			}
			continue
		}
		if err != nil || len(store.synced) != 1 || store.synced[0].BodyWeightKg == nil || *store.synced[0].BodyWeightKg != tc.want {
			t.Errorf("%v: err = %v, synced = %+v, want weight %v", tc.in, err, store.synced, tc.want)
		}
	}
}

func TestService_Sync_dateWindow(t *testing.T) {
	// Today is 2026-12-09 UTC: 366 days back is 2025-12-08, one ahead is 2026-12-10.
	for _, tc := range []struct {
		date string
		ok   bool
	}{
		{"2026-12-09", true},
		{"2026-12-10", true},
		{"2025-12-08", true},
		{"2026-12-11", false},
		{"2025-12-07", false},
	} {
		store := &fakeStore{}
		err := syncOne(store, PutDay{Date: tc.date, Steps: num(1)})
		if tc.ok != (err == nil) || (!tc.ok && (!errors.Is(err, ErrValidation) || store.calls != 0)) {
			t.Errorf("%s: err = %v, want ok = %v", tc.date, err, tc.ok)
			continue
		}
		if !tc.ok && !strings.Contains(err.Error(), tc.date+": date") {
			t.Errorf("%s: message = %q, want the date and the field", tc.date, err.Error())
		}
	}
}

func TestService_Sync_refusesTheWholePacket(t *testing.T) {
	good := PutDay{Date: "2026-12-09", Steps: num(100)}
	days := func(n int) []PutDay {
		out := make([]PutDay, 0, n)
		for i := range n {
			out = append(out, PutDay{Date: fixedNow.AddDate(0, 0, -i).Format(time.DateOnly), Steps: num(1)})
		}
		return out
	}
	for name, tc := range map[string]struct {
		req  PutRequest
		want string
	}{
		"unknown source":    {PutRequest{Source: "fitbit", Items: []PutDay{good}}, "unknown source"},
		"empty source":      {PutRequest{Items: []PutDay{good}}, "unknown source"},
		"missing items":     {PutRequest{Source: "ios_healthkit"}, "items"},
		"empty items":       {PutRequest{Source: "ios_healthkit", Items: []PutDay{}}, "items"},
		"too many items":    {PutRequest{Source: "ios_healthkit", Items: days(32)}, "items"},
		"duplicate date":    {PutRequest{Source: "ios_healthkit", Items: []PutDay{good, {Date: "2026-12-09"}}}, "2026-12-09: date"},
		"malformed date":    {PutRequest{Source: "ios_healthkit", Items: []PutDay{good, {Date: "2026-1-5"}}}, "items[1].date"},
		"impossible date":   {PutRequest{Source: "ios_healthkit", Items: []PutDay{{Date: "2026-02-30"}}}, "items[0].date"},
		"missing date":      {PutRequest{Source: "ios_healthkit", Items: []PutDay{{Steps: num(1)}}}, "items[0].date"},
		"one bad of two":    {PutRequest{Source: "ios_healthkit", Items: []PutDay{good, {Date: "2026-12-08", Steps: num(-7777)}}}, "2026-12-08: steps"},
		"date with a value": {PutRequest{Source: "ios_healthkit", Items: []PutDay{{Date: "<script>"}}}, "items[0].date"},
	} {
		store := &fakeStore{}
		err := newTestService(store).Sync(context.Background(), uuid.New(), tc.req)
		if !errors.Is(err, ErrValidation) || store.calls != 0 {
			t.Errorf("%s: err = %v, calls = %d, want refused before the store", name, err, store.calls)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: message = %q, want it to name %q", name, err.Error(), tc.want)
		}
		for _, secret := range []string{"7777", "fitbit", "<script>", "2026-02-30"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: message %q echoes the value", name, err.Error())
			}
		}
	}
	store := &fakeStore{}
	if err := newTestService(store).Sync(context.Background(), uuid.New(), PutRequest{Source: "android_health_connect", Items: days(31)}); err != nil || len(store.synced) != 31 {
		t.Fatalf("31 items: err = %v, synced = %d", err, len(store.synced))
	}
}

func TestService_Sync_passesZeroAndAbsentApart(t *testing.T) {
	store := &fakeStore{}
	user := uuid.New()
	err := newTestService(store).Sync(context.Background(), user, PutRequest{Source: "ios_healthkit", Items: []PutDay{
		{Date: "2026-12-09", Steps: num(0), ActiveEnergyKcal: num(0), SleepMinutes: num(0)},
		{Date: "2026-12-08"},
	}})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	zero := 0
	want := []DayValues{
		{Date: date(t, "2026-12-09"), Metrics: Metrics{Steps: &zero, ActiveEnergyKcal: &zero, SleepMinutes: &zero}},
		{Date: date(t, "2026-12-08")},
	}
	if store.syncUser != user || store.syncSource != "ios_healthkit" || !reflect.DeepEqual(store.synced, want) {
		t.Fatalf("user = %s source = %q synced = %+v, want %+v", store.syncUser, store.syncSource, store.synced, want)
	}
}

func TestService_List_range(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		ok       bool
	}{
		{"2026-12-09", "2026-12-09", true},
		{"2028-01-01", "2028-12-31", true}, // 366 days, far outside the write window
		{"2019-01-01", "2019-01-31", true},
		{"2027-01-01", "2028-01-02", false}, // 367 days
		{"2026-12-10", "2026-12-09", false},
		{"", "2026-12-09", false},
		{"2026-12-09", "", false},
		{"2026-12-9", "2026-12-09", false},
	} {
		store := &fakeStore{}
		items, err := newTestService(store).List(context.Background(), uuid.New(), tc.from, tc.to)
		if !tc.ok {
			if !errors.Is(err, ErrValidation) || store.calls != 0 {
				t.Errorf("%s..%s: err = %v, want refused", tc.from, tc.to, err)
			}
			continue
		}
		if err != nil || items == nil || store.calls != 1 ||
			!store.listFrom.Equal(date(t, tc.from)) || !store.listTo.Equal(date(t, tc.to)) {
			t.Errorf("%s..%s: items = %v, err = %v, store got %v..%v", tc.from, tc.to, items, err, store.listFrom, store.listTo)
		}
	}
}
