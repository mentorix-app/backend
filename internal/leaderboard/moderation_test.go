package leaderboard

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// hide marks the result of a row hidden, as the standings query returns it.
func hide(s standing, reason string) standing {
	r := *s.Result
	r.Hidden = &Hidden{HiddenAt: at(40), Reason: reason}
	s.Result = &r
	return s
}

// hiddenStandings is testStandings with a late, much liked result of "Hidden" hidden.
func hiddenStandings() ([]standing, standing) {
	secret := hide(athlete("Hidden", 99, 1, 30), "wrong weight")
	rows := testStandings()
	rows = append(rows[:4:4], secret, rows[4])
	return rows, secret
}

func TestHidden_othersSeeNoTrace(t *testing.T) {
	rows, secret := hiddenStandings()
	p := testParticipation()
	for name, viewer := range map[string]uuid.UUID{"open": rows[0].UserID, "locked": rows[5].UserID} {
		ranking := buildRanking(p, rows, viewer, testAvatar)
		item := buildListItem(p, rows, viewer, testAvatar)
		for what, v := range map[string]any{"ranking": ranking, "list item": item} {
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			body := string(raw)
			for _, forbidden := range []string{"Hidden", secret.UserID.String(), secret.Result.ID.String(), "wrong weight"} {
				if strings.Contains(body, `"`+forbidden) || strings.Contains(body, forbidden+`"`) || strings.Contains(body, forbidden+`/`) {
					t.Errorf("%s %s contains %s: %s", name, what, forbidden, body)
				}
			}
		}
		if ranking.ParticipantsCount != 6 || ranking.SubmittedCount != 4 || ranking.NotSubmittedCount != 1 {
			t.Errorf("%s counts = %d %d %d, want 6 4 1", name, ranking.ParticipantsCount, ranking.SubmittedCount, ranking.NotSubmittedCount)
		}
		if item.LastResultAt == nil || !item.LastResultAt.Equal(at(10)) {
			t.Errorf("%s last_result_at = %v, want %v", name, item.LastResultAt, at(10))
		}
	}
}

func TestHidden_authorSeesTheRankingWithoutTheirOwnRow(t *testing.T) {
	rows, secret := hiddenStandings()
	p := testParticipation()

	got := buildRanking(p, rows, secret.UserID, testAvatar)
	if got.Locked || len(got.TeaserAvatars) != 0 || len(got.Entries) != 4 {
		t.Fatalf("locked=%v teasers=%d entries=%d", got.Locked, len(got.TeaserAvatars), len(got.Entries))
	}
	if slices.ContainsFunc(got.Entries, func(e Entry) bool { return e.IsMe }) {
		t.Error("the hidden author has an entry")
	}
	my := got.MyResult
	if my == nil || my.Rank != nil || my.Hidden == nil || my.Hidden.Reason != "wrong weight" || *my.Score.Reps != 99 {
		t.Fatalf("my_result = %+v", my)
	}
	raw, _ := json.Marshal(my)
	if !strings.Contains(string(raw), `"rank":null`) {
		t.Errorf("my_result = %s", raw)
	}

	item := buildListItem(p, rows, secret.UserID, testAvatar)
	if item.MyStatus != MyStatusHidden || item.MyRank != nil || item.MyScore == nil || len(item.Top) != 3 {
		t.Errorf("list item = %+v", item)
	}
}

func TestOvertaken_leavesHiddenResultsOut(t *testing.T) {
	a, b, c := athlete("a", 10, 1, 1), athlete("b", 5, 2, 2), athlete("c", 20, 1, 3)
	after := []standing{c, withRank(a, 2), withRank(b, 3)}
	before := []standing{a, b}

	if got := overtaken(before, after, c.UserID); !slices.Equal(got, []uuid.UUID{a.UserID, b.UserID}) {
		t.Fatalf("visible writer: %v", got)
	}
	if got := overtaken(before, []standing{hide(c, "r"), a, b}, c.UserID); got != nil {
		t.Errorf("a hidden writer overtook %v", got)
	}
	if got := overtaken(before, []standing{c, hide(withRank(a, 2), "r"), withRank(b, 3)}, c.UserID); !slices.Equal(got, []uuid.UUID{b.UserID}) {
		t.Errorf("a hidden result was overtaken: %v", got)
	}
}

func withRank(s standing, rank int) standing {
	s.Rank = rank
	return s
}

func TestNormalizeHideReason(t *testing.T) {
	long := strings.Repeat("я", MaxHideReasonLen)
	for raw, want := range map[string]string{
		"  Not the workout  ":           "Not the workout",
		"x":                             "x",
		long:                            long,
		"ok \U0001F468\u200d\U0001F469": "ok \U0001F468\u200d\U0001F469",
	} {
		if got, err := NormalizeHideReason(raw); err != nil || got != want {
			t.Errorf("NormalizeHideReason(%q) = %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "   ", long + "я", "two\nlines", "a\tb", "a\u202eb", "\u200b", string([]byte{0xff}), "nul\x00"} {
		if _, err := NormalizeHideReason(raw); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("NormalizeHideReason(%q) = %v, want ErrInvalidInput", raw, err)
		}
	}
}
