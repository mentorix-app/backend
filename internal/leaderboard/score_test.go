package leaderboard

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
)

func n(v int) *int          { return &v }
func kg(v float64) *float64 { return &v }

func TestScoreType_Valid(t *testing.T) {
	for _, v := range []ScoreType{"time", "rounds_reps", "reps", "load_kg", "distance_m", "calories"} {
		if !v.Valid() {
			t.Errorf("%q.Valid() = false, want true", v)
		}
	}
	for _, v := range []ScoreType{"", "Time", "weight", "time "} {
		if v.Valid() {
			t.Errorf("%q.Valid() = true, want false", v)
		}
	}
}

func TestNormalizeTitle(t *testing.T) {
	sixty := strings.Repeat("я", 60)
	for name, tc := range map[string]struct{ in, want string }{
		"plain":                    {"Fran", "Fran"},
		"trimmed":                  {"  Thruster + Pull-up \n", "Thruster + Pull-up"},
		"one character":            {"A", "A"},
		"sixty runes":              {sixty, sixty},
		"sixty runes after trim":   {" " + sixty + " ", sixty},
		"emoji with a zero joiner": {"👨‍👩‍👧 WOD", "👨‍👩‍👧 WOD"},
		"quotes and SQL":           {`Murph'; DROP "x" --`, `Murph'; DROP "x" --`},
	} {
		got, err := NormalizeTitle(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("%s: NormalizeTitle(%q) = %q, %v, want %q", name, tc.in, got, err, tc.want)
		}
	}
	for name, in := range map[string]string{
		"empty":            "",
		"spaces":           "  \t ",
		"sixty one":        sixty + "я",
		"line break":       "a\nb",
		"tab":              "a\tb",
		"NUL":              "a\x00b",
		"delete":           "a\x7fb",
		"right to left":    "a\u202eb",
		"zero width only":  "\u200b\u200d",
		"invalid encoding": "a\xffb",
	} {
		if _, err := NormalizeTitle(in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: NormalizeTitle(%q) error = %v, want ErrInvalidInput", name, in, err)
		}
	}
}

func TestScore_Validate(t *testing.T) {
	ok := []struct {
		name    string
		typ     ScoreType
		score   Score
		timeCap *int
	}{
		{"time min", ScoreTypeTime, Score{TimeSec: n(1)}, nil},
		{"time max", ScoreTypeTime, Score{TimeSec: n(86400)}, nil},
		{"time at the cap", ScoreTypeTime, Score{TimeSec: n(600)}, n(600)},
		{"capped, no reps done", ScoreTypeTime, Score{IsCapped: true, Reps: n(0)}, n(600)},
		{"capped max reps", ScoreTypeTime, Score{IsCapped: true, Reps: n(100000)}, n(600)},
		{"rounds min", ScoreTypeRoundsReps, Score{Rounds: n(0), Reps: n(0)}, nil},
		{"rounds max", ScoreTypeRoundsReps, Score{Rounds: n(1000), Reps: n(9999)}, nil},
		{"rounds ignore the cap", ScoreTypeRoundsReps, Score{Rounds: n(3), Reps: n(1)}, n(60)},
		{"reps min", ScoreTypeReps, Score{Reps: n(1)}, nil},
		{"reps max", ScoreTypeReps, Score{Reps: n(100000)}, nil},
		{"load min", ScoreTypeLoadKg, Score{LoadKg: kg(0.25)}, nil},
		{"load max", ScoreTypeLoadKg, Score{LoadKg: kg(1000)}, nil},
		{"load step", ScoreTypeLoadKg, Score{LoadKg: kg(102.75)}, nil},
		{"distance min", ScoreTypeDistanceM, Score{DistanceM: n(1)}, nil},
		{"distance max", ScoreTypeDistanceM, Score{DistanceM: n(1000000)}, nil},
		{"calories min", ScoreTypeCalories, Score{Calories: n(1)}, nil},
		{"calories max", ScoreTypeCalories, Score{Calories: n(100000)}, nil},
	}
	for _, tc := range ok {
		if err := tc.score.Validate(tc.typ, tc.timeCap); err != nil {
			t.Errorf("%s: Validate() = %v, want nil", tc.name, err)
		}
	}

	bad := []struct {
		name    string
		typ     ScoreType
		score   Score
		timeCap *int
	}{
		{"unknown type", "weight", Score{Reps: n(1)}, nil},
		{"nothing", ScoreTypeReps, Score{}, nil},
		{"time zero", ScoreTypeTime, Score{TimeSec: n(0)}, nil},
		{"time over a day", ScoreTypeTime, Score{TimeSec: n(86401)}, nil},
		{"time over the cap", ScoreTypeTime, Score{TimeSec: n(601)}, n(600)},
		{"time missing", ScoreTypeTime, Score{}, nil},
		{"time with reps", ScoreTypeTime, Score{TimeSec: n(10), Reps: n(1)}, nil},
		{"capped without a cap", ScoreTypeTime, Score{IsCapped: true, Reps: n(1)}, nil},
		{"capped with time", ScoreTypeTime, Score{IsCapped: true, TimeSec: n(10), Reps: n(1)}, n(600)},
		{"capped without reps", ScoreTypeTime, Score{IsCapped: true}, n(600)},
		{"capped negative reps", ScoreTypeTime, Score{IsCapped: true, Reps: n(-1)}, n(600)},
		{"capped too many reps", ScoreTypeTime, Score{IsCapped: true, Reps: n(100001)}, n(600)},
		{"capped reps type", ScoreTypeReps, Score{IsCapped: true, Reps: n(1)}, n(600)},
		{"rounds without reps", ScoreTypeRoundsReps, Score{Rounds: n(1)}, nil},
		{"reps without rounds", ScoreTypeRoundsReps, Score{Reps: n(1)}, nil},
		{"rounds negative", ScoreTypeRoundsReps, Score{Rounds: n(-1), Reps: n(0)}, nil},
		{"rounds too many", ScoreTypeRoundsReps, Score{Rounds: n(1001), Reps: n(0)}, nil},
		{"round reps negative", ScoreTypeRoundsReps, Score{Rounds: n(1), Reps: n(-1)}, nil},
		{"round reps too many", ScoreTypeRoundsReps, Score{Rounds: n(1), Reps: n(10000)}, nil},
		{"reps zero", ScoreTypeReps, Score{Reps: n(0)}, nil},
		{"reps too many", ScoreTypeReps, Score{Reps: n(100001)}, nil},
		{"load zero", ScoreTypeLoadKg, Score{LoadKg: kg(0)}, nil},
		{"load too heavy", ScoreTypeLoadKg, Score{LoadKg: kg(1000.25)}, nil},
		{"load off step", ScoreTypeLoadKg, Score{LoadKg: kg(100.1)}, nil},
		{"load NaN", ScoreTypeLoadKg, Score{LoadKg: kg(math.NaN())}, nil},
		{"load infinite", ScoreTypeLoadKg, Score{LoadKg: kg(math.Inf(1))}, nil},
		{"distance zero", ScoreTypeDistanceM, Score{DistanceM: n(0)}, nil},
		{"distance too far", ScoreTypeDistanceM, Score{DistanceM: n(1000001)}, nil},
		{"calories zero", ScoreTypeCalories, Score{Calories: n(0)}, nil},
		{"calories too many", ScoreTypeCalories, Score{Calories: n(100001)}, nil},
		{"field of another type", ScoreTypeCalories, Score{Calories: n(1), DistanceM: n(1)}, nil},
	}
	for _, tc := range bad {
		if err := tc.score.Validate(tc.typ, tc.timeCap); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: Validate() = %v, want ErrInvalidInput", tc.name, err)
		}
	}
}

func TestScore_RankValue(t *testing.T) {
	for name, tc := range map[string]struct {
		typ   ScoreType
		score Score
		want  float64
	}{
		"time":        {ScoreTypeTime, Score{TimeSec: n(468)}, 468},
		"capped":      {ScoreTypeTime, Score{IsCapped: true, Reps: n(142)}, 999858},
		"rounds_reps": {ScoreTypeRoundsReps, Score{Rounds: n(18), Reps: n(7)}, -180007},
		"reps":        {ScoreTypeReps, Score{Reps: n(142)}, -142},
		"load_kg":     {ScoreTypeLoadKg, Score{LoadKg: kg(102.5)}, -102.5},
		"distance_m":  {ScoreTypeDistanceM, Score{DistanceM: n(2000)}, -2000},
		"calories":    {ScoreTypeCalories, Score{Calories: n(45)}, -45},
	} {
		if got := tc.score.RankValue(tc.typ); got != tc.want {
			t.Errorf("%s: RankValue() = %v, want %v", name, got, tc.want)
		}
	}
}

// Lower is better: every finisher is above every capped athlete, and among capped
// athletes more reps come first.
func TestScore_RankValue_order(t *testing.T) {
	best := []Score{
		{TimeSec: n(1)},
		{TimeSec: n(86400)},
		{IsCapped: true, Reps: n(100000)},
		{IsCapped: true, Reps: n(0)},
	}
	ranks := make([]float64, 0, len(best))
	for _, s := range best {
		ranks = append(ranks, s.RankValue(ScoreTypeTime))
	}
	if !slices.IsSorted(ranks) {
		t.Errorf("time ranks = %v, want ascending", ranks)
	}

	moreRounds := Score{Rounds: n(2), Reps: n(0)}.RankValue(ScoreTypeRoundsReps)
	moreReps := Score{Rounds: n(1), Reps: n(9999)}.RankValue(ScoreTypeRoundsReps)
	if moreRounds >= moreReps {
		t.Errorf("2+0 ranks %v, 1+9999 ranks %v, want the extra round to win", moreRounds, moreReps)
	}
}
