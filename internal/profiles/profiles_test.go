package profiles

import (
	"strings"
	"testing"
)

func TestDisplayNameIs1To50VisibleCharacters(t *testing.T) {
	if name, ok := CleanName("  Björk 🎧 "); !ok || name != "Björk 🎧" {
		t.Errorf("got %q, %t", name, ok)
	}
	if name, ok := CleanName(strings.Repeat("é", 50)); !ok || len(name) != 100 {
		t.Errorf("50 characters: got %q, %t", name, ok)
	}
	for _, bad := range []string{"", "  ", strings.Repeat("é", 51), "a\nb", "evil\u202emoc", "a\u200bda", "\xff"} {
		if name, ok := CleanName(bad); ok {
			t.Errorf("%q became %q", bad, name)
		}
	}
}

func TestCountries(t *testing.T) {
	if len(countries) != 250 || !IsCountry("XK") || IsCountry("xk") || IsCountry("UK") || IsCountry("") || IsCountry("AD AE") {
		t.Errorf("%d countries", len(countries))
	}
}
