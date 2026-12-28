package compat

import (
	"errors"
	"strings"
)

// ErrEscape is a percent sign that two hex digits do not follow.
var ErrEscape = errors.New("invalid percent escape")

// Values are the pairs of a query string or a form, in order.
type Values []Pair

// Pair is one name and its value.
type Pair struct{ Name, Value string }

// The most pairs that are kept; later ones are dropped.
const (
	MaxQuery = 32
	MaxForm  = 640
)

// ParseValues splits a query string or form. net/url would refuse ";" and skip empty pairs.
func ParseValues(raw string, most int) (Values, error) {
	if raw == "" {
		return nil, nil
	}
	var out Values
	for part := range strings.SplitSeq(raw, "&") {
		name, value, _ := strings.Cut(part, "=")
		name, err := unescape(name)
		if err != nil {
			return nil, err
		}
		if value, err = unescape(value); err != nil {
			return nil, err
		}
		if len(out) < most {
			out = append(out, Pair{name, value})
		}
	}
	return out, nil
}

// Get returns the first value of name.
func (v Values) Get(name string) (string, bool) {
	for _, pair := range v {
		if pair.Name == name {
			return pair.Value, true
		}
	}
	return "", false
}

// Ptr is Get with nil for a missing name.
func (v Values) Ptr(name string) *string {
	if value, ok := v.Get(name); ok {
		return &value
	}
	return nil
}

func unescape(s string) (string, error) {
	if !strings.ContainsAny(s, "%+") {
		return s, nil
	}
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '+':
			out.WriteByte(' ')
		case '%':
			if i+2 >= len(s) || !IsHex(s[i+1]) || !IsHex(s[i+2]) {
				return "", ErrEscape
			}
			out.WriteByte(nibble(s[i+1])<<4 | nibble(s[i+2]))
			i += 2
		default:
			out.WriteByte(s[i])
		}
	}
	return out.String(), nil
}

// Encode percent-encodes everything but unreserved characters.
func Encode(s string) string {
	const digits = "0123456789ABCDEF"
	var out strings.Builder
	for i := range len(s) {
		if c := s[i]; IsAlnum(c) || strings.IndexByte("-._~", c) >= 0 {
			out.WriteByte(c)
		} else {
			out.Write([]byte{'%', digits[c>>4], digits[c&15]})
		}
	}
	return out.String()
}

func nibble(c byte) byte {
	if c <= '9' {
		return c - '0'
	}
	return c | 0x20 - 'a' + 10
}

// IsHex reports whether c is an ASCII hex digit.
func IsHex(c byte) bool { return IsDigit(c) || c|0x20 >= 'a' && c|0x20 <= 'f' }

// IsDigit reports whether c is an ASCII digit.
func IsDigit(c byte) bool { return c >= '0' && c <= '9' }

// IsAlnum reports whether c is an ASCII letter or digit.
func IsAlnum(c byte) bool { return IsDigit(c) || c|0x20 >= 'a' && c|0x20 <= 'z' }

// Lower lowercases ASCII letters only; strings.ToLower would also change others.
func Lower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}
