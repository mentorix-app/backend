package leaderboard

import (
	"errors"
	"strings"
	"testing"
)

func TestReportReasonValid(t *testing.T) {
	for _, r := range []ReportReason{"inappropriate_name", "inappropriate_avatar", "fake_result", "other"} {
		if !r.Valid() {
			t.Errorf("%q is not valid", r)
		}
	}
	for _, r := range []ReportReason{"", "Other", "spam"} {
		if r.Valid() {
			t.Errorf("%q is valid", r)
		}
	}
}

func TestNormalizeReportComment(t *testing.T) {
	for in, want := range map[string]string{
		"":                        "",
		"  \n ":                   "",
		" two\nlines\tand a tab ": "two\nlines\tand a tab",
		"👍🏽 👨‍👩‍👧 ❤️ 🇰🇿":                 "👍🏽 👨‍👩‍👧 ❤️ 🇰🇿",
		strings.Repeat("я", 500):         strings.Repeat("я", 500),
		" " + strings.Repeat("a", 500):   strings.Repeat("a", 500),
		"Robert'); DROP TABLE users; --": "Robert'); DROP TABLE users; --",
	} {
		got, err := NormalizeReportComment(in)
		if err != nil || got != want {
			t.Errorf("%q = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{
		strings.Repeat("a", 501), "a\x00b", "a\x1bb", "a\u202eb", "a\u2066b", "a\u200fb", "a\ufeffb", "a\xffb",
	} {
		if _, err := NormalizeReportComment(in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%q: %v, want ErrInvalidInput", in, err)
		}
	}
}

func TestOneLineTextRefusesLineSeparators(t *testing.T) {
	for _, in := range []string{"a\u2028b", "a\u2029b"} {
		if _, err := NormalizeTitle(in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("title %q: %v", in, err)
		}
		if _, err := NormalizeHideReason(in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("reason %q: %v", in, err)
		}
	}
}
