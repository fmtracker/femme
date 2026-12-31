package tests

import (
	"net/http"
	"strings"
	"testing"
)

func TestAThemeCanBeCopiedAndNamesItsMakerUntilItIsChanged(t *testing.T) {
	s := start(t, nil)
	ada, bob, eve := s.user("ada"), s.user("bob"), s.user("eve")
	look := func(name string) string {
		t.Helper()
		profile := parse[struct {
			Accent *string `json:"accent_color"`
			Theme  struct {
				Font    string  `json:"font"`
				Corners string  `json:"corners"`
				Texture string  `json:"texture"`
				Cards   string  `json:"cards"`
				By      *string `json:"by"`
			} `json:"theme"`
		}](t, s.want(200, s.request(http.MethodGet, "/v1/users/"+name, "")))
		text := profile.Theme.Font + " " + profile.Theme.Corners + " " + profile.Theme.Texture + " " + profile.Theme.Cards
		if profile.Accent != nil {
			text += " " + *profile.Accent
		}
		if profile.Theme.By != nil {
			text += " by " + *profile.Theme.By
		}
		return text
	}
	change := func(u user, body object) response { return s.json(http.MethodPatch, "/v1/me", u.token, body) }
	take := func(u user, from string) response {
		return s.json(http.MethodPut, "/v1/me/theme", u.token, object{"from": from})
	}
	theme := func(font string) object {
		return object{"font": font, "corners": "round", "texture": "dots", "cards": "glass"}
	}
	standard := object{"font": "standard", "corners": "standard", "texture": "none", "cards": "standard"}

	equal(t, "standard standard none standard", look("ada"))
	s.want(400, take(bob, "ada"))
	s.want(200, change(ada, object{"theme": theme("serif"), "accent": "banner"}))
	s.want(204, putImage(s, "/v1/me/banner", ada.token, pngImage))
	s.want(200, change(ada, object{"banner_color": "#20c040"}))

	// Eve has it from Bob, who has it from Ada.
	s.want(204, take(bob, "ada"))
	s.want(204, take(eve, "bob"))
	equal(t, "serif round dots glass #20c040 by ada", look("eve"))
	s.want(204, take(ada, "eve"))
	equal(t, "serif round dots glass #20c040", look("ada"))
	s.want(400, take(ada, "ada"))

	// Saving it as it is changes nothing, and another colour leaves the theme.
	s.want(200, change(eve, object{"theme": theme("serif"), "accent": "#ffb454"}))
	equal(t, "serif round dots glass #ffb454 by ada", look("eve"))
	s.want(200, change(eve, object{"theme": theme("mono")}))
	equal(t, "mono round dots glass #ffb454", look("eve"))
	s.want(200, change(eve, object{"theme": standard}))
	equal(t, "standard standard none standard #ffb454", look("eve"))
	s.want(400, take(bob, "eve"))

	s.want(200, change(eve, object{"theme": theme("Playfair Display")}))
	equal(t, "Playfair Display round dots glass #ffb454", look("eve"))
	s.want(204, take(bob, "eve"))
	equal(t, "Playfair Display round dots glass #ffb454 by eve", look("bob"))
	s.want(204, take(bob, "ada"))

	s.want(200, change(ada, object{"is_private": true}))
	equal(t, "serif round dots glass #20c040", look("bob"))
	s.want(404, take(eve, "ada"))
	s.want(401, take(user{}, "bob"))

	for _, bad := range []any{
		theme("comic"), object{"font": "serif"}, "serif",
		theme(`Lora"; color: red`), theme("Lora "), theme(""), theme("L" + strings.Repeat("o", 50)),
		object{"font": "serif", "corners": "round", "texture": "url(https://a.example)", "cards": "glass"},
	} {
		s.want(400, change(bob, object{"theme": bad}))
	}
	contains(t, s.json(http.MethodGet, "/v1/me/export", bob.token, nil).body, `"texture"`)
}
