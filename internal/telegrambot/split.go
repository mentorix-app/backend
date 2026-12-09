package telegrambot

import (
	"strings"
	"unicode/utf16"
)

// messageLimit is the largest message we send, in UTF-16 code units. Telegram
// allows 4096 and counts in UTF-16; the margin absorbs entity parsing.
const messageLimit = 4000

const messageSeparator = "\n\n"

func utf16Units(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// splitMessages packs parts, which are joined by a blank line, into messages of
// at most limit UTF-16 units. A part is never cut unless it alone exceeds the
// limit; then splitPart cuts it.
func splitMessages(parts []string, limit int) []string {
	var messages []string
	current := ""
	flush := func() {
		if current != "" {
			messages = append(messages, current)
			current = ""
		}
	}
	for _, part := range parts {
		if part == "" {
			continue
		}
		if current != "" && utf16Units(current)+utf16Units(messageSeparator)+utf16Units(part) <= limit {
			current += messageSeparator + part
			continue
		}
		flush()
		if utf16Units(part) <= limit {
			current = part
			continue
		}
		pieces := splitPart(part, limit)
		messages = append(messages, pieces[:len(pieces)-1]...)
		current = pieces[len(pieces)-1]
	}
	flush()
	return messages
}

// splitPart cuts one oversize part at line boundaries; a line that alone
// exceeds the limit is cut at rune boundaries.
func splitPart(part string, limit int) []string {
	var pieces []string
	current := ""
	started := false // current holds a line, possibly an empty one
	for _, line := range strings.Split(part, "\n") {
		if started && utf16Units(current)+1+utf16Units(line) <= limit {
			current += "\n" + line
			continue
		}
		if started {
			pieces = append(pieces, current)
		}
		started = true
		if utf16Units(line) <= limit {
			current = line
			continue
		}
		runes := splitRunes(line, limit)
		pieces = append(pieces, runes[:len(runes)-1]...)
		current = runes[len(runes)-1]
	}
	return append(pieces, current)
}

// splitRunes cuts s at rune boundaries. A backslash and the character it
// escapes stay together, so a Markdown escape is never torn apart. Only escapes
// and runes are kept whole, not *bold* or _italic_ entities; a cut inside one
// makes Telegram refuse the chunk and the plain-text fallback sends it instead.
func splitRunes(s string, limit int) []string {
	var pieces []string
	var cur strings.Builder
	units := 0
	runes := []rune(s)
	for i := 0; i < len(runes); {
		token := runes[i : i+1]
		if runes[i] == '\\' && i+1 < len(runes) {
			token = runes[i : i+2]
		}
		size := 0
		for _, r := range token {
			size += utf16.RuneLen(r)
		}
		if units+size > limit && cur.Len() > 0 {
			pieces = append(pieces, cur.String())
			cur.Reset()
			units = 0
		}
		cur.WriteString(string(token))
		units += size
		i += len(token)
	}
	return append(pieces, cur.String())
}
