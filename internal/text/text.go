// Package text cleans what users type.
package text

import (
	"strings"
	"unicode/utf8"

	"github.com/fmtracker/femme/internal/compat"
)

const maxName = 800

// Clean returns the trimmed name if it is 1 to 800 bytes of UTF-8 without control characters.
func Clean(raw string) (string, bool) {
	name := strings.Trim(raw, " \t\r\n")
	if name == "" || len(name) > maxName || !utf8.ValidString(name) || strings.ContainsFunc(name, isControl) {
		return "", false
	}
	return name, true
}

// CleanLine returns the trimmed text if it is 1 to most characters that show and keep their order:
// the ones that hide or turn text around could make one name look like another.
func CleanLine(raw string, most int) (string, bool) {
	name, ok := Clean(raw)
	if !ok || utf8.RuneCountInString(name) > most || strings.ContainsFunc(name, isHidden) {
		return "", false
	}
	return name, true
}

// CleanBlock returns the trimmed text if it is at most `most` characters. Line breaks and tabs are
// the only control characters it may have.
func CleanBlock(raw string, most int) (string, bool) {
	block := strings.Trim(strings.ReplaceAll(raw, "\r\n", "\n"), " \t\n")
	if !utf8.ValidString(block) || utf8.RuneCountInString(block) > most ||
		strings.ContainsFunc(block, func(r rune) bool { return r != '\n' && r != '\t' && isControl(r) }) {
		return "", false
	}
	return block, true
}

// CleanColor returns `#rrggbb` in lowercase. Pure black and white are refused, on which either the
// page or the text would vanish.
func CleanColor(raw string) (string, bool) {
	if len(raw) != 7 || raw[0] != '#' {
		return "", false
	}
	for i := 1; i < len(raw); i++ {
		if !compat.IsHex(raw[i]) {
			return "", false
		}
	}
	color := compat.Lower(raw)
	return color, color != "#000000" && color != "#ffffff"
}

func isControl(r rune) bool { return r < 0x20 || r >= 0x7f && r <= 0x9f }

func isHidden(r rune) bool {
	switch {
	case r == 0x61c, r == 0x200b, r == 0x200e, r == 0x200f, r == 0xfeff:
		return true
	}
	return r >= 0x2028 && r <= 0x202e || r >= 0x2060 && r <= 0x206f
}
