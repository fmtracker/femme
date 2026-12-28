package settings

import "testing"

func TestABannerLinksToAPageOrTheWeb(t *testing.T) {
	for _, good := range []string{"/charts", "https://example.org/a?b#c", "http://example.org"} {
		if !isLink(good) {
			t.Errorf("%q was refused", good)
		}
	}
	for _, bad := range []string{"//evil.example", "/\\evil.example", "javascript:alert(1)", "charts", "https://a b", "data:text/html,x"} {
		if isLink(bad) {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestEncode(t *testing.T) {
	for _, tt := range []struct{ key, value, want string }{
		{"shouts", "false", "false"}, {"anon_rate", "0", "0"}, {"accent", `"#ABCDEF"`, "#abcdef"}, {"home_title", `""`, ""}, {"site_name", `" a "`, "a"},
	} {
		if got, ok := Encode(tt.key, []byte(tt.value)); !ok || got != tt.want {
			t.Errorf("Encode(%s, %s) = %q, %t", tt.key, tt.value, got, ok)
		}
	}
	for _, tt := range [][2]string{{"shouts", `"true"`}, {"anon_rate", "5.0"}, {"anon_rate", `"5"`}, {"anon_rate", "-0"}, {"anon_rate", "100001"}, {"site_name", `""`}, {"nothing", "1"}} {
		if got, ok := Encode(tt[0], []byte(tt[1])); ok {
			t.Errorf("Encode(%s, %s) = %q", tt[0], tt[1], got)
		}
	}
}
