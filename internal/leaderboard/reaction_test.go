package leaderboard

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestOvertaken(t *testing.T) {
	row := func(id uuid.UUID, rank int) standing {
		s := standing{UserID: id, Rank: rank}
		if rank > 0 {
			s.Result = &storedResult{}
		}
		return s
	}
	me, a, b, c := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for name, tc := range map[string]struct {
		before, after []standing
		want          []uuid.UUID
	}{
		"a first result pushes those below": {
			before: []standing{row(a, 1), row(b, 2), row(me, 0)},
			after:  []standing{row(me, 1), row(a, 2), row(b, 3)},
			want:   []uuid.UUID{a, b},
		},
		"former equals drop, those above stay": {
			before: []standing{row(a, 1), row(me, 2), row(b, 2), row(c, 4)},
			after:  []standing{row(a, 1), row(me, 2), row(b, 3), row(c, 4)},
			want:   []uuid.UUID{b},
		},
		"becoming equal moves nobody": {
			before: []standing{row(a, 1), row(me, 2)},
			after:  []standing{row(a, 1), row(me, 1)},
		},
		"a worse result moves nobody down": {
			before: []standing{row(me, 1), row(a, 2)},
			after:  []standing{row(a, 1), row(me, 2)},
		},
		"a place lost to somebody else is not the writer's": {
			before: []standing{row(a, 1), row(me, 3), row(b, 0)},
			after:  []standing{row(b, 1), row(a, 2), row(me, 3)},
		},
		"without a result there is no place to lose": {
			before: []standing{row(a, 0), row(me, 0)},
			after:  []standing{row(me, 1), row(a, 0)},
		},
		"a writer who left meanwhile overtakes nobody": {
			before: []standing{row(a, 1), row(me, 0)},
			after:  []standing{row(a, 2)},
		},
	} {
		got := overtaken(tc.before, tc.after, me)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestNextReactionsMessage(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	for name, tc := range map[string]struct {
		last       *time.Time
		schedule   bool
		since, due time.Time
	}{
		"first fire":                         {nil, true, time.Time{}, now.Add(5 * time.Minute)},
		"covered by the message not yet due": {ago(-time.Second), false, time.Time{}, time.Time{}},
		"at the due time the next one":       {ago(0), true, now, now.Add(time.Hour)},
		"inside the hour after":              {ago(time.Minute), true, now.Add(-time.Minute), now.Add(59 * time.Minute)},
		"close to the end of the hour":       {ago(58 * time.Minute), true, now.Add(-58 * time.Minute), now.Add(5 * time.Minute)},
		"long after":                         {ago(48 * time.Hour), true, now.Add(-48 * time.Hour), now.Add(5 * time.Minute)},
	} {
		since, due, schedule := nextReactionsMessage(tc.last, now)
		if schedule != tc.schedule || !since.Equal(tc.since) || !due.Equal(tc.due) {
			t.Errorf("%s: since %v, due %v, %v", name, since, due, schedule)
		}
	}
}

func TestReactionsInReads(t *testing.T) {
	rows := testStandings()
	rows[0].Result.ReactionsCount, rows[0].Result.ReactedByMe = 3, true
	rows[2].Result.ReactionsCount = 2
	viewer := rows[2].UserID

	got := buildRanking(testParticipation(), rows, viewer, testAvatar)
	if e := got.Entries[0]; e.ReactionsCount != 3 || !e.ReactedByMe {
		t.Errorf("first entry = %+v", e)
	}
	if e := got.Entries[2]; e.ReactionsCount != 2 || e.ReactedByMe {
		t.Errorf("own entry = %+v", e)
	}
	if item := buildListItem(testParticipation(), rows, viewer, testAvatar); item.MyReactionsCount != 2 {
		t.Errorf("my_reactions_count = %d", item.MyReactionsCount)
	}
	if item := buildListItem(testParticipation(), rows, rows[4].UserID, testAvatar); item.MyReactionsCount != 0 {
		t.Errorf("locked my_reactions_count = %d", item.MyReactionsCount)
	}
}

func TestNoteLimitIsAThousandCharacters(t *testing.T) {
	if _, err := NormalizeNote(strings.Repeat("я", 1000)); err != nil {
		t.Errorf("1000 characters: %v", err)
	}
	if _, err := NormalizeNote(strings.Repeat("я", 1001)); err == nil {
		t.Error("1001 characters were accepted")
	}
}
