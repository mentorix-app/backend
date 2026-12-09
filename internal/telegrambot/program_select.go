package telegrambot

import (
	"strings"

	"github.com/google/uuid"

	"mentorix-backend/internal/program"
)

// dayHasExercises reports whether the day is a training day: it has a block
// with at least one exercise. Counters, completion and week selection use it.
func dayHasExercises(day program.Day) bool {
	for _, block := range day.Blocks {
		if len(block.Exercises) > 0 {
			return true
		}
	}
	return false
}

// dayHasNote reports whether the day has a note block with text.
func dayHasNote(day program.Day) bool {
	for _, block := range day.Blocks {
		if block.BlockType == program.BlockTypeNote && strings.TrimSpace(block.Instruction) != "" {
			return true
		}
	}
	return false
}

// dayIsVisible reports whether the client sees the day: it is a training day
// or it has a note with text. Day buttons and navigation use it.
func dayIsVisible(day program.Day) bool {
	return dayHasExercises(day) || dayHasNote(day)
}

// weekHasSelectableDays reports whether the week has a training day. A week of
// rest days only cannot be published, so it needs no button of its own.
func weekHasSelectableDays(week program.Week) bool {
	for _, day := range week.Days {
		if dayHasExercises(day) {
			return true
		}
	}
	return false
}

func weekFullyCompleted(week program.Week, completed map[uuid.UUID]struct{}) bool {
	if len(completed) == 0 {
		return false
	}
	any := false
	for _, day := range week.Days {
		if !dayHasExercises(day) {
			continue
		}
		any = true
		if _, ok := completed[day.DayKey]; !ok {
			return false
		}
	}
	return any
}

func countSelectableWeeks(weeks []program.Week) int {
	n := 0
	for _, w := range weeks {
		if weekHasSelectableDays(w) {
			n++
		}
	}
	return n
}

func countSelectableDays(weeks []program.Week) int {
	n := 0
	for _, w := range weeks {
		for _, d := range w.Days {
			if dayHasExercises(d) {
				n++
			}
		}
	}
	return n
}

func findWeek(weeks []program.Week, weekNumber int) (*program.Week, bool) {
	for i := range weeks {
		if weeks[i].WeekNumber == weekNumber {
			return &weeks[i], true
		}
	}
	return nil, false
}

func findDay(days []program.Day, dayNumber int) (*program.Day, bool) {
	for i := range days {
		if days[i].DayNumber == dayNumber {
			return &days[i], true
		}
	}
	return nil, false
}

// nextSelectableDayInWeek returns the next day after currentDayNumber that the
// client can open, rest days included.
func nextSelectableDayInWeek(week program.Week, currentDayNumber int) (int, bool) {
	foundCurrent := false
	for _, d := range week.Days {
		if d.DayNumber == currentDayNumber {
			foundCurrent = true
			continue
		}
		if foundCurrent && dayIsVisible(d) {
			return d.DayNumber, true
		}
	}
	return 0, false
}

func nextSelectableWeek(weeks []program.Week, currentWeekNumber int) (int, bool) {
	foundCurrent := false
	for _, w := range weeks {
		if w.WeekNumber == currentWeekNumber {
			foundCurrent = true
			continue
		}
		if foundCurrent && weekHasSelectableDays(w) {
			return w.WeekNumber, true
		}
	}
	return 0, false
}
