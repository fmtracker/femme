package api

import (
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/compat"
)

// The first setting that is refused decides the message, so the order has to be kept.
func TestSettingChangesKeepTheirOrder(t *testing.T) {
	for document, want := range map[string]string{
		`{"changes":{"b":1,"a":null,"c":{"x":[2]}}}`: `b=1 a=null c={"x":[2]}`,
		`{"changes":{}}`:                   "",
		`{"changes":{"a":1,"\u0061":2}}`:   "refused",
		`{"changes":{"a":{"x":1,"x":2}}}`:  "refused",
		`{"changes":{"a":1},"changes":{}}`: "refused",
		`{"changes":[]}`:                   "refused",
		`{"changes":null}`:                 "refused",
		`{}`:                               "refused",
		`{"changes":{"a":1},"x":1,"x":{}}`: "a=1",
	} {
		var body struct {
			Changes settingChanges `json:"changes"`
		}
		got := "refused"
		if compat.Unmarshal([]byte(document), &body) == nil {
			var parts []string
			for _, change := range body.Changes {
				parts = append(parts, change.key+"="+string(change.value))
			}
			got = strings.Join(parts, " ")
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", document, got, want)
		}
	}
}
