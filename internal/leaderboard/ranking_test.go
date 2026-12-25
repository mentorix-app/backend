package leaderboard

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func ptr[T any](v T) *T { return &v }

func testAvatar(userID uuid.UUID, filePath, etag string) *string {
	if filePath == "" && etag == "" {
		return nil
	}
	return ptr("/users/" + userID.String() + "/avatar")
}

func at(minute int) time.Time { return time.Date(2026, 1, 2, 3, minute, 0, 0, time.UTC) }

// athlete is a participant; reps 0 means no result yet.
func athlete(name string, reps, rank, minute int) standing {
	s := standing{UserID: uuid.New(), DisplayName: name, AvatarEtag: "e"}
	if reps > 0 {
		s.Rank = rank
		s.Result = &storedResult{
			ID: uuid.New(), Score: Score{Reps: ptr(reps)}, Note: "secret note of " + name,
			SubmittedAt: at(minute), ModifiedAt: at(minute + 1),
		}
	}
	return s
}

func testParticipation() participation {
	return participation{
		LeaderboardID: uuid.New(), Title: "Fran", ScoreType: ScoreTypeReps,
		TrainerID: uuid.New(), TrainerDisplayName: "Coach", ProgramID: uuid.New(), ProgramName: "P",
		BlockType: "amrap", DayKey: uuid.New(), WeekNumber: 2, DayNumber: 3,
	}
}

// Rows come in ranking order, as the standings query returns them.
func testStandings() []standing {
	return []standing{
		athlete("Anna", 30, 1, 5), athlete("Boris", 20, 2, 1), athlete("Carl", 20, 2, 9),
		athlete("Dina", 10, 4, 3), athlete("Egor", 0, 0, 0),
	}
}

func TestBuildRanking_locked_carriesNoNameResultRankOrUserID(t *testing.T) {
	rows := testStandings()
	viewer := rows[4].UserID
	got := buildRanking(testParticipation(), rows, viewer, testAvatar)
	if !got.Locked || got.MyResult != nil || len(got.Entries) != 0 {
		t.Fatalf("locked=%v my=%v entries=%d", got.Locked, got.MyResult, len(got.Entries))
	}
	if got.ParticipantsCount != 5 || got.SubmittedCount != 4 || got.NotSubmittedCount != 1 {
		t.Errorf("counts = %d %d %d", got.ParticipantsCount, got.SubmittedCount, got.NotSubmittedCount)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, forbidden := range []string{"Anna", "Boris", "secret note", `"user_id"`, `"display_name"`, `"rank"`, `"score"`, `"result_id"`} {
		if strings.Contains(body, forbidden) {
			t.Errorf("locked ranking contains %s: %s", forbidden, body)
		}
	}
	if !strings.Contains(body, `"entries":[]`) || !strings.Contains(body, `"my_result":null`) {
		t.Errorf("body = %s", body)
	}
}

func TestBuildRanking_locked_teasersAreTheLatestFive(t *testing.T) {
	rows := []standing{
		athlete("a", 9, 1, 1), athlete("b", 8, 2, 2), athlete("c", 7, 3, 3), athlete("d", 6, 4, 4),
		athlete("e", 5, 5, 5), athlete("f", 4, 6, 6),
	}
	rows[5].AvatarEtag = "" // the latest athlete has no photo
	// The earliest athlete edits last: teasers follow the first submission, not the edit.
	rows[0].Result.ModifiedAt = at(30)
	got := buildRanking(testParticipation(), rows, uuid.New(), testAvatar)
	if len(got.TeaserAvatars) != 5 {
		t.Fatalf("teasers = %d, want 5", len(got.TeaserAvatars))
	}
	if got.TeaserAvatars[0].AvatarURL != nil {
		t.Error("latest has no photo, want null")
	}
	for i, want := range []int{4, 3, 2, 1} {
		url := got.TeaserAvatars[i+1].AvatarURL
		if url == nil || !strings.Contains(*url, rows[want].UserID.String()) {
			t.Errorf("teaser %d is not athlete %d", i+1, want)
		}
	}
}

func TestBuildRanking_open(t *testing.T) {
	rows := testStandings()
	got := buildRanking(testParticipation(), rows, rows[2].UserID, testAvatar)
	if got.Locked || len(got.TeaserAvatars) != 0 || len(got.Entries) != 4 {
		t.Fatalf("locked=%v teasers=%d entries=%d", got.Locked, len(got.TeaserAvatars), len(got.Entries))
	}
	var ranks []int
	for _, e := range got.Entries {
		ranks = append(ranks, e.Rank)
		if e.IsMe != (e.UserID == rows[2].UserID) || e.ReactionsCount != 0 || e.ReactedByMe {
			t.Errorf("entry %+v", e)
		}
	}
	if ranks[0] != 1 || ranks[1] != 2 || ranks[2] != 2 || ranks[3] != 4 {
		t.Errorf("ranks = %v", ranks)
	}
	my := got.MyResult
	if my == nil || my.Rank == nil || *my.Rank != 2 || my.Note != "secret note of Carl" || my.Hidden != nil ||
		!my.SubmittedAt.Equal(at(9)) || !my.ModifiedAt.Equal(at(10)) {
		t.Fatalf("my_result = %+v", my)
	}
	raw, _ := json.Marshal(got)
	if n := strings.Count(string(raw), "secret note"); n != 1 {
		t.Errorf("notes in the answer = %d, want only the viewer's own", n)
	}
	if !strings.Contains(string(raw), `"hidden":null`) || !strings.Contains(string(raw), `"time_sec":null`) {
		t.Errorf("body = %s", raw)
	}
}

func TestBuildListItem(t *testing.T) {
	rows := testStandings()
	p := testParticipation()

	locked := buildListItem(p, rows, rows[4].UserID, testAvatar)
	if locked.MyStatus != MyStatusNotSubmitted || locked.MyRank != nil || locked.MyScore != nil ||
		len(locked.Top) != 0 || len(locked.TeaserAvatars) != 4 {
		t.Errorf("locked = %+v", locked)
	}
	raw, _ := json.Marshal(locked)
	for _, forbidden := range []string{"Anna", "secret note", `"user_id"`, `"display_name"`} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("locked item contains %s: %s", forbidden, raw)
		}
	}
	if !strings.Contains(string(raw), `"top":[]`) {
		t.Errorf("item = %s", raw)
	}

	open := buildListItem(p, rows, rows[3].UserID, testAvatar)
	if open.MyStatus != MyStatusSubmitted || open.MyRank == nil || *open.MyRank != 4 ||
		open.MyScore == nil || *open.MyScore.Reps != 10 || len(open.Top) != 3 || len(open.TeaserAvatars) != 0 {
		t.Errorf("open = %+v", open)
	}
	if open.LastResultAt == nil || !open.LastResultAt.Equal(at(10)) {
		t.Errorf("last_result_at = %v", open.LastResultAt)
	}
	if empty := buildListItem(p, rows[4:], rows[4].UserID, testAvatar); empty.LastResultAt != nil || empty.TeaserAvatars == nil {
		t.Errorf("empty = %+v", empty)
	}
}

func TestSortListItems_latestResultFirst(t *testing.T) {
	item := func(title string, last *time.Time) ListItem {
		return ListItem{Card: Card{Title: title}, LastResultAt: last}
	}
	items := []ListItem{item("none", nil), item("old", ptr(at(1))), item("none2", nil), item("new", ptr(at(2)))}
	sortListItems(items)
	var got []string
	for _, i := range items {
		got = append(got, i.Title)
	}
	if strings.Join(got, ",") != "new,old,none,none2" {
		t.Errorf("order = %v", got)
	}
}

func TestPlanWrite(t *testing.T) {
	version := uuid.New()
	p := participation{ScoreType: ScoreTypeTime, ProgramVersionID: version, TimeCapSec: ptr(600)}
	stored := &storedResult{Score: Score{TimeSec: ptr(500)}, Note: "n"}
	req := func(v uuid.UUID, score Score, note string) ResultRequest {
		return ResultRequest{ProgramVersionID: v, Score: score, Note: note}
	}
	for name, tc := range map[string]struct {
		stored *storedResult
		req    ResultRequest
		write  bool
		err    error
	}{
		"first result":            {nil, req(version, Score{TimeSec: ptr(500)}, "n"), true, nil},
		"same again":              {stored, req(version, Score{TimeSec: ptr(500)}, "n"), false, nil},
		"other time":              {stored, req(version, Score{TimeSec: ptr(499)}, "n"), true, nil},
		"other note":              {stored, req(version, Score{TimeSec: ptr(500)}, ""), true, nil},
		"capped":                  {stored, req(version, Score{IsCapped: true, Reps: ptr(5)}, "n"), true, nil},
		"old version":             {nil, req(uuid.New(), Score{TimeSec: ptr(500)}, ""), false, ErrProgramChanged},
		"old version beats score": {nil, req(uuid.New(), Score{Reps: ptr(1)}, ""), false, ErrProgramChanged},
		"over the cap":            {nil, req(version, Score{TimeSec: ptr(601)}, ""), false, ErrInvalidScore},
		"field of another type":   {nil, req(version, Score{Reps: ptr(1)}, ""), false, ErrInvalidScore},
	} {
		t.Run(name, func(t *testing.T) {
			write, err := planWrite(p, tc.stored, tc.req)
			if write != tc.write || !errors.Is(err, tc.err) {
				t.Errorf("write=%v err=%v, want %v %v", write, err, tc.write, tc.err)
			}
		})
	}
}

func TestNormalizeNote(t *testing.T) {
	for name, tc := range map[string]struct {
		in, want string
		ok       bool
	}{
		"empty":         {"", "", true},
		"trimmed":       {"  a\nb\t ", "a\nb", true},
		"emoji":         {"go 💪", "go 💪", true},
		"at the limit":  {strings.Repeat("я", MaxNoteLen), strings.Repeat("я", MaxNoteLen), true},
		"over":          {strings.Repeat("я", MaxNoteLen+1), "", false},
		"nul":           {"a\x00b", "", false},
		"escape":        {"a\x1bb", "", false},
		"invalid utf-8": {"a\xffb", "", false},
	} {
		got, err := NormalizeNote(tc.in)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}
