// Package displayname cleans the name one user sees for another, so that it cannot
// break or reorder a row on someone else's screen, or hide characters in it.
package displayname

import (
	"strings"
	"unicode"
)

const (
	zeroWidthNonJoiner = '\u200c'
	zeroWidthJoiner    = '\u200d'
	brailleBlank       = '\u2800'
	nullNotehead       = '\U0001D159'

	// The Mongolian free variation selectors and the vowel separator between them.
	firstMongolianMark = '\u180b'
	vowelSeparator     = '\u180e'
	lastMongolianMark  = '\u180f'

	blackFlag = '\U0001F3F4'
)

// subdivisionFlags are the tag sequences that follow the black flag in the flags of
// England, Scotland and Wales. Each is six runes long.
var subdivisionFlags = map[string]bool{tags("gbeng"): true, tags("gbsct"): true, tags("gbwls"): true}

// tags spells code in tag characters and ends it with the cancel tag.
func tags(code string) string {
	return strings.Map(func(r rune) rune { return r + 0xE0000 }, code+"\x7f")
}

// viramas are those of the Indic scripts, Devanagari to Malayalam and Sinhala.
var viramas = &unicode.RangeTable{R16: []unicode.Range16{
	{Lo: 0x094D, Hi: 0x0D4D, Stride: 0x80},
	{Lo: 0x0DCA, Hi: 0x0DCA, Stride: 1},
}}

// Clean returns the display name as it is stored. Whitespace becomes single spaces with
// the ends trimmed; invalid UTF-8 and characters that show nothing are removed, except
// where letters and emoji need them. A name with nothing left is empty. It never refuses
// a name and applies no length limit.
func Clean(raw string) string {
	return join(strip([]rune(strings.ToValidUTF8(raw, ""))))
}

// strip turns blanks into plain spaces and drops invisible characters. It keeps the
// joiners for join to decide on, and the selectors and flag tags that change what is shown.
func strip(runes []rune) []rune {
	out := make([]rune, 0, len(runes))
	// prev is the last rune kept, base the last one a mark or a selector can belong to.
	var prev, base rune
	keep := func(r rune) {
		out = append(out, r)
		prev = r
		if isBase(r) {
			base = r
		}
	}
	for i := 0; i < len(runes); i++ {
		switch r := runes[i]; {
		case unicode.IsSpace(r) || r == brailleBlank:
			keep(' ')
		case r == blackFlag:
			keep(r)
			if end := i + 7; end <= len(runes) && subdivisionFlags[string(runes[i+1:end])] {
				for _, tag := range runes[i+1 : end] {
					keep(tag)
				}
				i += 6
			}
		case isJoiner(r):
			keep(r)
		case r >= firstMongolianMark && r <= lastMongolianMark:
			// A selector follows its letter; the separator may follow a selector.
			letter := prev
			if r == vowelSeparator {
				letter = base
			}
			if unicode.IsLetter(letter) && unicode.Is(unicode.Mongolian, letter) {
				keep(r)
			}
		case unicode.Is(unicode.Variation_Selector, r):
			if takesSelector(r, prev, base) {
				keep(r)
			}
		case r != nullNotehead && !unicode.In(r, unicode.Cc, unicode.Cf,
			unicode.Other_Default_Ignorable_Code_Point, unicode.Noncharacter_Code_Point):
			keep(r)
		}
	}
	return out
}

// takesSelector reports whether the variation selector r means something after prev.
// base is the character prev belongs to.
func takesSelector(r, prev, base rune) bool {
	switch {
	case unicode.Is(unicode.Cf, prev) || unicode.Is(unicode.Variation_Selector, prev):
		return false
	case r >= 0xE0100:
		return unicode.Is(unicode.Han, prev)
	default:
		return !isPlain(base) || strings.ContainsRune("0123456789#*", base)
	}
}

// join collapses and trims the spaces and drops the joiners that change nothing.
func join(runes []rune) string {
	out := make([]rune, 0, len(runes))
	var base rune
	// next is the first rune at or after i+1 that is not a joiner.
	next := 0
	for i, r := range runes {
		switch {
		case r == ' ':
			if len(out) == 0 || out[len(out)-1] == ' ' {
				continue
			}
		case isJoiner(r):
			for next <= i || (next < len(runes) && isJoiner(runes[next])) {
				next++
			}
			if len(out) == 0 {
				continue
			}
			// After a virama ZWJ changes the letter by itself, whatever follows.
			prev := out[len(out)-1]
			if r != zeroWidthJoiner || !unicode.Is(viramas, prev) {
				if isPlain(base) || !joinable(prev) || next == len(runes) || !joinable(runes[next]) {
					continue
				}
			}
		}
		out = append(out, r)
		if isBase(r) {
			base = r
		}
	}
	return strings.TrimSuffix(string(out), " ")
}

func isJoiner(r rune) bool { return r == zeroWidthJoiner || r == zeroWidthNonJoiner }

// isBase reports whether r is neither a combining mark nor a joiner.
func isBase(r rune) bool { return !unicode.IsMark(r) && !isJoiner(r) }

// joinable reports whether a joiner next to r can join something.
func joinable(r rune) bool { return r != ' ' && !isJoiner(r) && !unicode.IsPunct(r) }

// isPlain reports whether r is ASCII or a Latin, Cyrillic or Greek letter. A joiner or a
// variation selector after one shows nothing.
func isPlain(r rune) bool {
	return r <= unicode.MaxASCII || unicode.IsLetter(r) && unicode.In(r, unicode.Latin, unicode.Cyrillic, unicode.Greek)
}
