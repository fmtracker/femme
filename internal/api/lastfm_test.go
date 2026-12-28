package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/scrobbles"
)

func answerOf(t *testing.T, asJSON bool, answer map[string]any) string {
	t.Helper()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	call := &lastfmCall{Request: &Request{gin: c}, asJSON: asJSON}
	if err := call.ok(answer); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(strings.TrimPrefix(string(call.body), xmlDeclaration+"<lfm status=\"ok\">\n"), "</lfm>\n")
}

func TestLastfmEscapesXML(t *testing.T) {
	for in, want := range map[string]string{
		`<a href="x">Tom & 'Jerry'</a>`: "&lt;a href=&quot;x&quot;&gt;Tom &amp; &apos;Jerry&apos;&lt;/a&gt;",
		"\xef\xbf\xbe\xef\xbf\xbf":      "\xef\xbf\xbd\xef\xbf\xbd",
		"\xc2\xbe\xc2\xbf\xef\xbf\xbd":  "\xc2\xbe\xc2\xbf\xef\xbf\xbd",
		"Björk 椎名林檎":                    "Björk 椎名林檎",
	} {
		if got := escapeXML(in); got != want {
			t.Errorf("escapeXML(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLastfmShapes(t *testing.T) {
	album := "A&B"
	entry := newScrobbleEntry(&catalog.Submission{Artist: " Tom ", Title: "bad\x01", Album: &album}, scrobbles.OutcomeBadTrack)
	entry.Timestamp = new("1700000000")
	type rank struct {
		Rank int `json:"rank"`
	}
	type item struct {
		Name string `json:"name"`
		Attr *rank  `json:"@attr,omitzero"`
	}
	tests := []struct {
		answer    map[string]any
		xml, json string
	}{
		{nil, "", `{}`},
		{map[string]any{"token": "ab"}, "  <token>ab</token>\n", `{"token":"ab"}`},
		{map[string]any{"scrobble": entry},
			"  <scrobble>\n    <track corrected=\"0\"></track>\n    <artist corrected=\"0\">Tom</artist>\n" +
				"    <album corrected=\"0\">A&amp;B</album>\n    <albumArtist corrected=\"0\"></albumArtist>\n" +
				"    <timestamp>1700000000</timestamp>\n    <ignoredMessage code=\"2\"></ignoredMessage>\n  </scrobble>\n",
			`{"scrobble":{"track":{"corrected":"0","#text":""},"artist":{"corrected":"0","#text":"Tom"},` +
				`"album":{"corrected":"0","#text":"A&B"},"albumArtist":{"corrected":"0","#text":""},` +
				`"timestamp":"1700000000","ignoredMessage":{"code":"2","#text":""}}}`},
		{map[string]any{"item": []item{{"a", &rank{1}}, {"b", nil}}},
			"  <item rank=\"1\">\n    <name>a</name>\n  </item>\n  <item>\n    <name>b</name>\n  </item>\n",
			`{"item":[{"name":"a","@attr":{"rank":1}},{"name":"b"}]}`},
		{map[string]any{"results": lastfmResults{TotalResults: "0", ArtistMatches: &lastfmMatches{Artist: []lastfmMatch{}}}},
			"  <results xmlns:opensearch=\"\">\n    <opensearch:Query role=\"\" searchTerms=\"\" startPage=\"\"></opensearch:Query>\n" +
				"    <opensearch:totalResults>0</opensearch:totalResults>\n    <opensearch:startIndex></opensearch:startIndex>\n" +
				"    <opensearch:itemsPerPage></opensearch:itemsPerPage>\n    <artistmatches>\n    </artistmatches>\n  </results>\n",
			`{"results":{"@attr":{"xmlns:opensearch":""},"opensearch:Query":{"#text":"","role":"","searchTerms":"","startPage":""},` +
				`"opensearch:totalResults":"0","opensearch:startIndex":"","opensearch:itemsPerPage":"","artistmatches":{"artist":[]}}}`},
	}
	for _, test := range tests {
		if got := answerOf(t, false, test.answer); got != test.xml {
			t.Errorf("XML is\n%s\nwant\n%s", got, test.xml)
		}
		if got := answerOf(t, true, test.answer); got != test.json {
			t.Errorf("JSON is\n%s\nwant\n%s", got, test.json)
		}
	}
}

func TestParseSeconds(t *testing.T) {
	for in, want := range map[string]int64{"1797925659.4576037": 1797925659, "123.": 123, "-5.9": -5} {
		if got, ok := parseSeconds(in); !ok || got != want {
			t.Errorf("parseSeconds(%q) = %d, %t", in, got, ok)
		}
	}
	for _, in := range []string{"", ".5", "1.2.3", "1.x", " 1"} {
		if _, ok := parseSeconds(in); ok {
			t.Errorf("parseSeconds(%q) succeeded", in)
		}
	}
}

func TestValidCallback(t *testing.T) {
	for uri, want := range map[string]bool{
		"https://app.example/cb?x=1": true, "http://nas:8080": true, "http://nas/@%": true,
		"https://good.example@evil.example/": false, "https://a%2eb/": false, "https://:80/": false, "https:///x": false,
		`https://a\b/`: false, "https://a/#x": false, "ftp://a/": false, "HTTPS://a/": false,
	} {
		if got := validCallback(uri); got != want {
			t.Errorf("validCallback(%q) = %t", uri, got)
		}
	}
}
