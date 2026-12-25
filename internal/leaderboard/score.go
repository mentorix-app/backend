// Package leaderboard holds the rules of the Arena, the leaderboard of one program block.
// internal/program imports it, so it must not import internal/program.
package leaderboard

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ScoreType says what an athlete enters and how results are ordered.
type ScoreType string

const (
	ScoreTypeTime       ScoreType = "time"
	ScoreTypeRoundsReps ScoreType = "rounds_reps"
	ScoreTypeReps       ScoreType = "reps"
	ScoreTypeLoadKg     ScoreType = "load_kg"
	ScoreTypeDistanceM  ScoreType = "distance_m"
	ScoreTypeCalories   ScoreType = "calories"
)

// ErrInvalidInput marks a title, score type or score that breaks the rules.
var ErrInvalidInput = errors.New("invalid leaderboard input")

// MaxTitleLen is the longest title, in characters.
const MaxTitleLen = 60

// Score is one result as the athlete enters it. Only the fields of the leaderboard's
// score type are set.
type Score struct {
	TimeSec   *int     `json:"time_sec"`
	IsCapped  bool     `json:"is_capped"`
	Rounds    *int     `json:"rounds"`
	Reps      *int     `json:"reps"`
	LoadKg    *float64 `json:"load_kg"`
	DistanceM *int     `json:"distance_m"`
	Calories  *int     `json:"calories"`
}

// Field names of Score, as the athlete API names them.
const (
	fieldTimeSec   = "time_sec"
	fieldRounds    = "rounds"
	fieldReps      = "reps"
	fieldLoadKg    = "load_kg"
	fieldDistanceM = "distance_m"
	fieldCalories  = "calories"
)

// bounds is the allowed range of a field. A value must be a whole number of steps.
type bounds struct{ min, max, step float64 }

// scoreRules lists, per score type, the fields a result has. Every listed field is
// required and every other field must be absent.
var scoreRules = map[ScoreType]map[string]bounds{
	ScoreTypeTime:       {fieldTimeSec: {1, 86400, 1}},
	ScoreTypeRoundsReps: {fieldRounds: {0, 1000, 1}, fieldReps: {0, 9999, 1}},
	ScoreTypeReps:       {fieldReps: {1, 100000, 1}},
	ScoreTypeLoadKg:     {fieldLoadKg: {0.25, 1000, 0.25}},
	ScoreTypeDistanceM:  {fieldDistanceM: {1, 1000000, 1}},
	ScoreTypeCalories:   {fieldCalories: {1, 100000, 1}},
}

// cappedRules replaces the rules of a time result that did not finish within the cap.
var cappedRules = map[string]bounds{fieldReps: {0, 100000, 1}}

// cappedRankBase puts every capped result below every finishing time.
const cappedRankBase = 1_000_000

// roundRankWeight is above the most reps a round count can carry.
const roundRankWeight = 10_000

// Valid reports whether t is a known score type.
func (t ScoreType) Valid() bool {
	_, ok := scoreRules[t]
	return ok
}

// NormalizeTitle returns the trimmed title, 1 to MaxTitleLen characters on one line.
func NormalizeTitle(raw string) (string, error) {
	return normalizeLine(raw, "title", MaxTitleLen)
}

// isFormatCharacter reports a format character, such as a direction control. The
// zero-width space and joiners stay allowed, because emoji sequences need them.
func isFormatCharacter(r rune) bool {
	return unicode.Is(unicode.Cf, r) && r != '\u200b' && r != '\u200c' && r != '\u200d'
}

// normalizeLine returns the trimmed line of text. It needs 1 to maxLen characters, at
// least one of them visible, and no control, format or line separator characters.
func normalizeLine(raw, field string, maxLen int) (string, error) {
	line := strings.TrimSpace(raw)
	if !utf8.ValidString(line) {
		return "", fmt.Errorf("%w: %s is not valid UTF-8", ErrInvalidInput, field)
	}
	visible := false
	for _, r := range line {
		if unicode.IsControl(r) || isFormatCharacter(r) || unicode.In(r, unicode.Zl, unicode.Zp) {
			return "", fmt.Errorf("%w: %s contains control characters", ErrInvalidInput, field)
		}
		if unicode.IsGraphic(r) && !unicode.IsSpace(r) {
			visible = true
		}
	}
	if !visible {
		return "", fmt.Errorf("%w: %s is required", ErrInvalidInput, field)
	}
	if utf8.RuneCountInString(line) > maxLen {
		return "", fmt.Errorf("%w: %s exceeds %d characters", ErrInvalidInput, field, maxLen)
	}
	return line, nil
}

// values returns the fields that are set.
func (s Score) values() map[string]float64 {
	out := map[string]float64{}
	for name, v := range map[string]*int{
		fieldTimeSec: s.TimeSec, fieldRounds: s.Rounds, fieldReps: s.Reps,
		fieldDistanceM: s.DistanceM, fieldCalories: s.Calories,
	} {
		if v != nil {
			out[name] = float64(*v)
		}
	}
	if s.LoadKg != nil {
		out[fieldLoadKg] = *s.LoadKg
	}
	return out
}

// Validate checks a result against the score type of its leaderboard. timeCapSec is
// the time cap of the block the athlete did, nil when it has none.
func (s Score) Validate(t ScoreType, timeCapSec *int) error {
	rules, ok := scoreRules[t]
	if !ok {
		return fmt.Errorf("%w: unknown score_type", ErrInvalidInput)
	}
	if s.IsCapped {
		if t != ScoreTypeTime || timeCapSec == nil {
			return fmt.Errorf("%w: is_capped needs a time result of a block with a time cap", ErrInvalidInput)
		}
		rules = cappedRules
	}
	values := s.values()
	for name, b := range rules {
		v, ok := values[name]
		if !ok {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, name)
		}
		// The negated range also refuses NaN.
		if !(v >= b.min && v <= b.max) || math.Mod(v, b.step) != 0 {
			return fmt.Errorf("%w: %s must be %v to %v in steps of %v", ErrInvalidInput, name, b.min, b.max, b.step)
		}
	}
	for name := range values {
		if _, ok := rules[name]; !ok {
			return fmt.Errorf("%w: %s does not belong to this result", ErrInvalidInput, name)
		}
	}
	if t == ScoreTypeTime && !s.IsCapped && timeCapSec != nil && *s.TimeSec > *timeCapSec {
		return fmt.Errorf("%w: time_sec exceeds the time cap", ErrInvalidInput)
	}
	return nil
}

// RankValue is the sort key of a result: the lower, the better. Call it only for a
// score that passed Validate for t.
func (s Score) RankValue(t ScoreType) float64 {
	values := s.values()
	switch t {
	case ScoreTypeTime:
		if s.IsCapped {
			return cappedRankBase - values[fieldReps]
		}
		return values[fieldTimeSec]
	case ScoreTypeRoundsReps:
		return -(values[fieldRounds]*roundRankWeight + values[fieldReps])
	case ScoreTypeReps:
		return -values[fieldReps]
	case ScoreTypeLoadKg:
		return -values[fieldLoadKg]
	case ScoreTypeDistanceM:
		return -values[fieldDistanceM]
	case ScoreTypeCalories:
		return -values[fieldCalories]
	}
	return 0
}
