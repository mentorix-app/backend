package displayname

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClean(t *testing.T) {
	const (
		blackFlag = "\U0001F3F4"
		cancelTag = "\U000E007F"
		// Tag letters "gbeng": the flag of England.
		england = blackFlag + "\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067" + cancelTag
	)
	// tags spells s in tag characters.
	tags := func(s string) string {
		return strings.Map(func(r rune) rune { return r + 0xE0000 }, s)
	}
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"plain", "Ivan Petrov", "Ivan Petrov"},

		{"line breaks and tab", "Ivan\r\n\tPetrov", "Ivan Petrov"},
		{"vertical tab and form feed", "Ivan\v\fPetrov", "Ivan Petrov"},
		{"next line and line separators", "a\u0085b\u2028c\u2029d", "a b c d"},
		{"other spaces", "a\u00a0b\u2003c\u3000d", "a b c d"},
		{"runs collapse and ends are trimmed", "  Ivan    Petrov \n", "Ivan Petrov"},

		{"control characters", "I\x00v\x01a\x1bn\x7f\u009f", "Ivan"},
		{"zero width space, BOM, soft hyphen, word joiner", "\ufeffI\u200bv\u00ada\u2060n", "Ivan"},
		{"direction controls", "\u202a\u202b\u202c\u202d\u202eIvan\u2066\u2067\u2068\u2069\u200e\u200f\u061c", "Ivan"},
		{"removed character between spaces leaves one space", "Ivan \u200b Petrov", "Ivan Petrov"},
		{"removed character at the end leaves no space", "Ivan \u202e", "Ivan"},
		{"invalid UTF-8", "Iv\xffan\xc3", "Ivan"},
		{"encoded surrogate", "Ivan\xed\xa0\x80", "Ivan"},
		{"replacement character that was typed stays", "Iv\ufffdn", "Iv\ufffdn"},

		{"cyrillic", "Алёна Йовович-Щукина", "Алёна Йовович-Щукина"},
		{"accents and apostrophe", "Zoë O'Brien-Núñez, Jr.", "Zoë O'Brien-Núñez, Jr."},
		{"combining marks", "Jose\u0301 Nguye\u0302\u0303n", "Jose\u0301 Nguye\u0302\u0303n"},
		{"chinese and arabic", "王小明 محمد", "王小明 محمد"},
		{"persian with ZWNJ", "علی\u200cرضا", "علی\u200cرضا"},
		{"devanagari with ZWJ after virama", "क्\u200dष", "क्\u200dष"},
		{"devanagari with ZWNJ after virama", "क्\u200cष", "क्\u200cष"},
		{"bengali with ZWJ before virama", "র\u200d\u09cdয", "র\u200d\u09cdয"},
		{"sinhala with ZWJ", "ශ්\u200dරී", "ශ්\u200dරී"},
		{"private use character", "\uf8ff Ivan", "\uf8ff Ivan"},
		{"emoji", "Ivan 💪🔥", "Ivan 💪🔥"},
		{"joined family", "👨\u200d👩\u200d👧\u200d👦", "👨\u200d👩\u200d👧\u200d👦"},
		{"joined with skin tone and variation selector", "🏋🏽\u200d♀\ufe0f", "🏋🏽\u200d♀\ufe0f"},
		{"joined after variation selector", "🏳\ufe0f\u200d🌈", "🏳\ufe0f\u200d🌈"},
		{"joined with an arrow", "🙂\u200d↔\ufe0f", "🙂\u200d↔\ufe0f"},
		{"country flag and keycap", "🇺🇿 1\ufe0f\u20e3", "🇺🇿 1\ufe0f\u20e3"},
		{"subdivision flag", england, england},

		{"joiner at the end", "Ivan\u200d", "Ivan"},
		{"joiner at the start", "\u200cIvan", "Ivan"},
		{"joiner next to a space", "Ivan\u200d \u200cPetrov", "Ivan Petrov"},
		{"joiner next to punctuation", "Jr.\u200c Ivan\u200d-Petrov", "Jr. Ivan-Petrov"},
		{"joiner before a space", "علی\u200d رضا", "علی رضا"},
		{"joiner before punctuation", "علی\u200c-رضا", "علی-رضا"},
		{"joiner after punctuation", "علی،\u200cرضا", "علی،رضا"},
		{"separator after selector", "ᠠ\u180b\u180eᠠ", "ᠠ\u180b\u180eᠠ"},
		{"repeated joiners", "علی\u200c\u200c\u200dرضا", "علی\u200cرضا"},
		{"repeated joiners at the end", "Ivan\u200d\u200c\u200d", "Ivan"},
		{"joiner before a removed character at the end", "Ivan\u200d\u200b", "Ivan"},
		{"tags without a flag", "Ivan\U000E0067\U000E007F", "Ivan"},
		{"unterminated flag tags", blackFlag + "\U000E0067\U000E0062", blackFlag},
		{"cancel tag alone after flag", blackFlag + cancelTag, blackFlag},

		{"only spaces", " \t\u3000 ", ""},
		{"only invisible format characters", "\u200b\ufeff\u00ad\u2060", ""},
		{"only joiners", "\u200d\u200c", ""},
		{"only variation selector and grapheme joiner", "\ufe0f\u034f", ""},
		{"only blank fillers", "\u3164 \u115f\u1160\uffa0\u2800", ""},
		{"filler next to a letter", "a\u3164", "a"},

		{"invisible characters after a name", "Ivan\u3164\u034f\ufe0f\u2065\U000E0100\u115f\uffa0\u17b4", "Ivan"},
		{"noncharacters", "Iv\ufdd0a\ufffen\U0010ffff", "Ivan"},
		{"braille blank is a space", "Ivan\u2800\u2800Petrov\u2800", "Ivan Petrov"},
		{"musical null notehead", "Ivan\U0001D159", "Ivan"},

		{"malayalam chillu at the end", "മോഹന\u0d4d\u200d", "മോഹന\u0d4d\u200d"},
		{"malayalam chillu before a space", "മോഹന\u0d4d\u200d കുമാര\u0d4d\u200d", "മോഹന\u0d4d\u200d കുമാര\u0d4d\u200d"},
		{"malayalam chillu before a hyphen", "സുനില\u0d4d\u200d-രാജ\u0d4d", "സുനില\u0d4d\u200d-രാജ\u0d4d"},
		{"bengali khanda ta", "সত\u09cd\u200d", "সত\u09cd\u200d"},
		{"devanagari half form at the end", "क\u094d\u200d", "क\u094d\u200d"},
		{"sinhala at the end", "ක\u0dca\u200d", "ක\u0dca\u200d"},
		{"one joiner after a virama", "സത\u0d4d\u200d\u200d\u200c", "സത\u0d4d\u200d"},
		{"ZWNJ after a virama at the end", "क\u094d\u200c", "क\u094d"},

		{"second variation selector", "❤\ufe0f\ufe0f\ufe0e", "❤\ufe0f"},
		{"selector after punctuation and space", "Ivan.\ufe0f \ufe0fPetrov", "Ivan. Petrov"},
		{"selector after accented, cyrillic and greek letters", "e\u0301\ufe0f é\ufe00 Ян\ufe0f Νίκος\ufe0f", "e\u0301 é Ян Νίκος"},
		{"selector after a joiner", "😀\u200d\ufe0f", "😀"},
		{"selector with only a joiner before its mark", "\u200d\u20e3\ufe0f", "\u20e3"},
		{"selector after a joiner that is dropped", "a\u200d\u0301\ufe0f", "a\u0301"},
		{"selector after a subdivision flag", blackFlag + tags("gbeng") + cancelTag + "\ufe0f", england},
		{"supplementary selector after Han", "葛\U000E0100城", "葛\U000E0100城"},
		{"second supplementary selector", "葛\U000E0100\U000E0101", "葛\U000E0100"},
		{"supplementary selector elsewhere", "☺\U000E0100 ア\U000E01EF", "☺ ア"},
		{"mongolian selector and vowel separator", "ᠠ\u180b ᠨ\u180eᠠ ᠠ\u180f", "ᠠ\u180b ᠨ\u180eᠠ ᠠ\u180f"},
		{"repeated mongolian selector and separator", "ᠠ\u180b\u180c ᠨ\u180e\u180eᠠ", "ᠠ\u180b ᠨ\u180eᠠ"},
		{"mongolian characters elsewhere", "Ivan\u180e Petrov\u180b \u180d王\u180e", "Ivan Petrov 王"},

		{"hidden text after a flag", blackFlag + tags("hello") + cancelTag, blackFlag},
		{"unknown subdivision", blackFlag + tags("usca") + cancelTag, blackFlag},

		{"joiner between latin letters", "Iv\u200can\u200d", "Ivan"},
		{"joiner between cyrillic and greek letters", "Ив\u200dан Νί\u200cκος", "Иван Νίκος"},
		{"joiner after a combining mark on a latin letter", "e\u0301\u200dx", "e\u0301x"},
		{"joiner after ASCII", "1\u200d2 +\u200c+ a\u200d👍", "12 ++ a👍"},

		{"large input", strings.Repeat("a\u200b\n", 100_000), strings.TrimSpace(strings.Repeat("a ", 100_000))},
	}
	// Real emoji and names, which come out byte for byte the same.
	for _, s := range []string{
		"#\ufe0f\u20e3 *\ufe0f\u20e3 0\ufe0f\u20e3 9\ufe0f\u20e3 🔟",
		"🇺🇿 🇰🇿 🇷🇺 🇬🇧 🇺🇸",
		blackFlag + tags("gbeng") + cancelTag,
		blackFlag + tags("gbsct") + cancelTag,
		blackFlag + tags("gbwls") + cancelTag,
		"👨\u200d👩\u200d👦 👩\u200d👩\u200d👧\u200d👧 🧑\u200d🧑\u200d🧒\u200d🧒",
		"👍🏻 👍🏼 👍🏽 👍🏾 👍🏿",
		"👩\u200d⚕\ufe0f 👨🏿\u200d🚒 🧑🏽\u200d💻 🏃\u200d♀\ufe0f\u200d➡\ufe0f 🧔\u200d♂\ufe0f ⛹🏾\u200d♀\ufe0f",
		"❤\ufe0f\u200d🔥 ❤\ufe0f\u200d🩹 👩\u200d❤\ufe0f\u200d💋\u200d👨 🧑🏻\u200d🤝\u200d🧑🏿 🫱🏻\u200d🫲🏿",
		"🏳\ufe0f\u200d🌈 🏳\ufe0f\u200d⚧\ufe0f 🏴\u200d☠\ufe0f",
		"👁\ufe0f\u200d🗨\ufe0f 🐕\u200d🦺 🐈\u200d⬛ 🐦\u200d🔥 🍋\u200d🟩 😮\u200d💨",
		"©\ufe0f ®\ufe0f ™\ufe0f ‼\ufe0f ⁉\ufe0f ℹ\ufe0f Ⓜ\ufe0f 🅰\ufe0f 〰\ufe0f ㊗\ufe0f ☺\ufe0e",
		"Ґанна Їжакевич, Әсел Нұрғалиева, O‘g‘iloy Shoʻrayev",
		"Γιώργος Παπαδόπουλος, Հայկ, ნინო",
		"דָּוִד כֹּהֵן", "مُحَمَّد عبد الله", "می\u200cترا حسین\u200cزاده", "ڕۆژان", "عائشہ",
		"प्रिया शर्मा, दर\u094d\u200dया", "প্রিয়াঙ্কা", "ਗੁਰਪ੍ਰੀਤ", "પ્રિયા", "ପ୍ରିୟା", "பிரியா", "ప్రియ", "ಪ್ರಿಯಾ",
		"അനില\u0d4d\u200d", "ප\u0dca\u200dරියන\u0dca\u200dත",
		"สมชาย ใจดี", "ສົມພອນ", "សុខា", "အောင်ဆန်း", "བསྟན་འཛིན", "አበበ",
		"김민준", "\u1100\u1161\u11a8", "王秀英", "渡邊\U000E0101 辻\U000E0100", "さくら コウキ",
		"Nguyễn Thị Hương", "Đặng", "Łukasz Żółć", "Þórdís Æsa", "ᠪᠠᠲᠤ",
	} {
		tests = append(tests, struct{ name, in, want string }{"unchanged " + s, s, s})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Clean(tt.in)
			if got != tt.want {
				t.Errorf("Clean(%+q) = %+q, want %+q", tt.in, got, tt.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("Clean(%+q) is not valid UTF-8", tt.in)
			}
			if again := Clean(got); again != got {
				t.Errorf("Clean is not idempotent: %+q then %+q", got, again)
			}
		})
	}
}
