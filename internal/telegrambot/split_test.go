package telegrambot

import (
	"strings"
	"testing"
	"unicode/utf16"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"mentorix-backend/internal/program"
)

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

func sendDay(t *testing.T, day program.Day) []tgbotapi.MessageConfig {
	t.Helper()
	api := &fakeTelegramAPI{}
	bot := New(api, &fakeTrainerClient{})
	weeks := []program.Week{{WeekNumber: 1, Days: []program.Day{day}}}
	bot.sendProgramDay(1, 1, 1, day, weeks, false, nil)
	return api.sent
}

func TestSendProgramDay_normalDayIsOneMessage(t *testing.T) {
	sent := sendDay(t, program.Day{DayNumber: 1, Blocks: []program.DayBlock{trainingBlock(), noteBlock("Вода")}})
	if len(sent) != 1 {
		t.Fatalf("messages = %d, want 1", len(sent))
	}
	if _, ok := sent[0].ReplyMarkup.(tgbotapi.InlineKeyboardMarkup); !ok {
		t.Fatalf("reply markup = %T, want inline keyboard", sent[0].ReplyMarkup)
	}
}

func TestSendProgramDay_longDaySplitsAtBlockBoundaries(t *testing.T) {
	blocks := []program.DayBlock{trainingBlock()}
	for i := 0; i < 6; i++ {
		blocks = append(blocks, noteBlock(strings.Repeat(string(rune('a'+i)), 1000)))
	}
	sent := sendDay(t, program.Day{DayNumber: 1, Blocks: blocks})
	if len(sent) < 2 {
		t.Fatalf("messages = %d, want several", len(sent))
	}
	var joined []string
	for i, m := range sent {
		if n := utf16Len(m.Text); n > messageLimit {
			t.Fatalf("message %d has %d units", i, n)
		}
		_, inline := m.ReplyMarkup.(tgbotapi.InlineKeyboardMarkup)
		if inline != (i == len(sent)-1) {
			t.Fatalf("message %d inline keyboard = %v", i, inline)
		}
		joined = append(joined, m.Text)
	}
	all := strings.Join(joined, "\n\n")
	last := -1
	for i := 0; i < 6; i++ {
		pos := strings.Index(all, strings.Repeat(string(rune('a'+i)), 1000))
		if pos <= last {
			t.Fatalf("note %d is missing or out of order", i)
		}
		last = pos
	}
}

func TestSendProgramDay_oversizeBlockSplitsAtLines(t *testing.T) {
	line := strings.Repeat("я", 99)
	text := strings.TrimSuffix(strings.Repeat(line+"\n", 100), "\n") // 9999 units
	sent := sendDay(t, program.Day{DayNumber: 1, Blocks: []program.DayBlock{noteBlock(text)}})
	if len(sent) < 3 {
		t.Fatalf("messages = %d, want at least 3", len(sent))
	}
	var got strings.Builder
	for i, m := range sent {
		if n := utf16Len(m.Text); n > messageLimit {
			t.Fatalf("message %d has %d units", i, n)
		}
		for _, l := range strings.Split(strings.TrimPrefix(m.Text, "📝 "), "\n") {
			if l != "" && l != line && !strings.HasPrefix(l, "📆") && l != restDayLabel {
				t.Fatalf("line was cut: %q", l)
			}
		}
		got.WriteString(m.Text)
	}
	if strings.Count(got.String(), line) != 100 {
		t.Fatalf("lines lost: %d", strings.Count(got.String(), line))
	}
}

func TestSplitMessage_runeFallbackKeepsEscapesAndSurrogates(t *testing.T) {
	// The leading "a" shifts every escape pair to an odd offset, so a naive cut at
	// the limit would land between a backslash and the character it escapes.
	text := "a" + strings.Repeat(`\_😀`, 3000)
	chunks := splitMessages([]string{text}, 100)
	if len(chunks) < 2 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	for i, c := range chunks {
		if utf16Len(c) > 100 {
			t.Fatalf("chunk %d has %d units", i, utf16Len(c))
		}
		if trailing := len(c) - len(strings.TrimRight(c, `\`)); trailing%2 != 0 {
			t.Fatalf("chunk %d ends with an odd run of backslashes", i)
		}
	}
	if strings.Join(chunks, "") != text {
		t.Fatal("content changed by the split")
	}
}

func TestSplitPart_keepsBlankLineAfterFlushedPiece(t *testing.T) {
	full := strings.Repeat("x", 10)
	part := full + "\n\nb"
	pieces := splitPart(part, 10)
	if got := strings.Join(pieces, "\n"); got != part {
		t.Fatalf("pieces %q rejoin to %q, want %q", pieces, got, part)
	}
}

func TestSplitPart_keepsLeadingBlankLines(t *testing.T) {
	part := "\n\na"
	if got := strings.Join(splitPart(part, 10), "\n"); got != part {
		t.Fatalf("rejoined %q, want %q", got, part)
	}
}

func TestSplitMessages_limitBoundaries(t *testing.T) {
	const limit = 10
	tests := []struct {
		name  string
		parts []string
		want  []string
	}{
		{"part exactly at the limit", []string{strings.Repeat("a", limit)}, []string{strings.Repeat("a", limit)}},
		{"part one over the limit", []string{strings.Repeat("a", limit+1)}, []string{strings.Repeat("a", limit), "a"}},
		{"line exactly at the limit among lines", []string{"aa\n" + strings.Repeat("b", limit)}, []string{"aa", strings.Repeat("b", limit)}},
		{"sum plus separator equals the limit", []string{"abcd", "efgh"}, []string{"abcd\n\nefgh"}},
		{"sum plus separator is one over", []string{"abcd", "efghi"}, []string{"abcd", "efghi"}},
		{"empty part skipped", []string{"abcd", "", "efgh"}, []string{"abcd\n\nefgh"}},
		{"only empty parts", []string{"", ""}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := splitMessages(tt.parts, limit)
			if len(got) != len(tt.want) {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("got %q, want %q", got, tt.want)
				}
			}
		})
	}
}

func TestSplitMessages_packsBlocksUnderLimit(t *testing.T) {
	got := splitMessages([]string{"a", "b", "c"}, 100)
	if len(got) != 1 || got[0] != "a\n\nb\n\nc" {
		t.Fatalf("got %q", got)
	}
}
