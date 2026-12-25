// Package clienthealth keeps the daily health totals the app reads from Apple Health or
// Health Connect. The owner's routes are scoped by the user id from the token. A trainer reads a
// client's days only while their link is active and the client shares health data with them.
// Metric values never go into an error text or a log line.
package clienthealth

import (
	"errors"
	"time"
)

var (
	// ErrValidation marks a request the caller must correct; the handler answers it with 400.
	ErrValidation = errors.New("validation failed")
	// ErrUserNotFound means the account of the token no longer exists.
	ErrUserNotFound = errors.New("user not found")
	// ErrClientNotFound means the trainer has no link with that client, or there is no such
	// client; the two are not told apart.
	ErrClientNotFound = errors.New("client not found")
	// ErrSharingDisabled means the link exists but does not open the client's health data.
	ErrSharingDisabled = errors.New("the client does not share health data")
)

const (
	// MaxItems is the most days one sync may carry.
	MaxItems = 31
	// MaxRangeDays is the longest inclusive date range one read may ask for.
	MaxRangeDays = 366
	// maxDaysBack and maxDaysAhead bound a write around the server's UTC date. One day
	// ahead is for a user east of UTC, who is already in tomorrow. The window limits what
	// one account can store.
	maxDaysBack  = 366
	maxDaysAhead = 1
)

// The accepted range of each metric, both ends included. The table's CHECK constraints
// hold the same numbers.
const (
	MinSteps, MaxSteps                       = 0, 200000
	MinActiveEnergyKcal, MaxActiveEnergyKcal = 0, 20000
	MinHeartRate, MaxHeartRate               = 20, 250
	MinSleepMinutes, MaxSleepMinutes         = 0, 1440
	MinBodyWeightKg, MaxBodyWeightKg         = 20, 400
)

// Sources are the health systems a phone reads from.
var Sources = []string{"ios_healthkit", "android_health_connect"}

// PutDay is one day of a sync. An absent metric and null both mean no data. The integer
// metrics are decoded as float64 so that a fraction can be refused by date and field.
type PutDay struct {
	Date             string   `json:"date"`
	Steps            *float64 `json:"steps"`
	ActiveEnergyKcal *float64 `json:"active_energy_kcal"`
	RestingHeartRate *float64 `json:"resting_heart_rate"`
	AvgHeartRate     *float64 `json:"avg_heart_rate"`
	SleepMinutes     *float64 `json:"sleep_minutes"`
	BodyWeightKg     *float64 `json:"body_weight_kg"`
}

// PutRequest is the body of PUT /client/health/daily.
type PutRequest struct {
	Source string   `json:"source"`
	Items  []PutDay `json:"items"`
}

// Metrics are the checked values of one day. A nil field means no data.
type Metrics struct {
	Steps            *int
	ActiveEnergyKcal *int
	RestingHeartRate *int
	AvgHeartRate     *int
	SleepMinutes     *int
	BodyWeightKg     *float64
}

// DayValues is one day as it is written. Date is a UTC midnight.
type DayValues struct {
	Date time.Time
	Metrics
}

// Day is one stored day. Date is YYYY-MM-DD.
type Day struct {
	Date             string    `json:"date"`
	Steps            *int      `json:"steps"`
	ActiveEnergyKcal *int      `json:"active_energy_kcal"`
	RestingHeartRate *int      `json:"resting_heart_rate"`
	AvgHeartRate     *int      `json:"avg_heart_rate"`
	SleepMinutes     *int      `json:"sleep_minutes"`
	BodyWeightKg     *float64  `json:"body_weight_kg"`
	Source           string    `json:"source"`
	SyncedAt         time.Time `json:"synced_at"`
}

// ListResponse is the body of a health read, oldest day first.
type ListResponse struct {
	Items []Day `json:"items"`
}
