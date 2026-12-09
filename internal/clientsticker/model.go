// Package clientsticker keeps the short notes a signed-in user pins to calendar days.
// A sticker belongs to its author alone: every query is scoped by the user id from the token.
package clientsticker

import (
	"errors"
	"time"
)

var (
	// ErrValidation marks a request the caller must correct; the handler answers it with 400.
	ErrValidation = errors.New("validation failed")
	// ErrUserNotFound means the account of the token no longer exists.
	ErrUserNotFound = errors.New("user not found")
)

const (
	// MaxTextLen is the longest sticker text, in Unicode code points, after trimming.
	MaxTextLen = 200
	// MaxRangeDays is the longest inclusive date range one list call may ask for.
	MaxRangeDays = 93
	// maxDaysAhead bounds a write: a year and a leap day ahead of the server's UTC date, plus
	// one day so that a user east of UTC, whose today is already tomorrow here, can still
	// write 366 days ahead of their own date.
	maxDaysAhead = 367
)

// Icons and Colors are the allowed values. They live in Go only, so a new one needs no
// migration.
var (
	Icons = []string{
		"run", "swim", "football", "yoga", "bike", "gym",
		"hike", "birthday", "weight", "sleep", "target", "sparkles",
	}
	Colors = []string{"yellow", "lime", "sky", "pink", "violet"}
)

// Sticker is one note on one day. Date is YYYY-MM-DD.
type Sticker struct {
	Date       string    `json:"date"`
	Icon       string    `json:"icon"`
	Color      string    `json:"color"`
	Text       string    `json:"text"`
	CreatedAt  time.Time `json:"created_at"`
	ModifiedAt time.Time `json:"modified_at"`
}

// PutRequest is the body of PUT /client/stickers/{date}.
type PutRequest struct {
	Icon  string `json:"icon"`
	Color string `json:"color"`
	Text  string `json:"text"`
}

// ListResponse is the body of GET /client/stickers, oldest day first.
type ListResponse struct {
	Items []Sticker `json:"items"`
}
