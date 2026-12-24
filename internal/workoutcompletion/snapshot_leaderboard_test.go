package workoutcompletion

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"mentorix-backend/internal/program"
)

// A saved day is history; the leaderboard of a block is not part of it.
func TestBuildDaySnapshot_leavesOutTheLeaderboard(t *testing.T) {
	raw, err := buildDaySnapshot(program.Day{Blocks: []program.DayBlock{{
		BlockType:   program.BlockTypeAMRAP,
		Leaderboard: &program.BlockLeaderboard{LeaderboardID: uuid.New(), Title: "Fran title"},
	}}})
	if err != nil {
		t.Fatalf("buildDaySnapshot: %v", err)
	}
	if s := string(raw); strings.Contains(s, "leaderboard") || strings.Contains(s, "Fran title") {
		t.Errorf("snapshot = %s, want no leaderboard", s)
	}
}
