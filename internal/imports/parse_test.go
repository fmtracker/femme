package imports

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/compat"
)

func TestAValueOfTheWrongTypeIsSkipped(t *testing.T) {
	nested := strings.Repeat("[", 50_000) + strings.Repeat("]", 50_000)
	for _, field := range []string{"listened_at", "duration_ms", "additional_info"} {
		if _, err := parse([]byte(`{"artist":"A","title":"T","` + field + `":` + nested + "}")); !errors.Is(err, errNotAnImport) {
			t.Errorf("%s: %v", field, err)
		}
	}
}

func TestLoose(t *testing.T) {
	for text, want := range map[string]int64{"1700000000.9": 1_700_000_000, "-1.5": -1, "1e3": 1000} {
		var got struct {
			N Loose[int64] `json:"n" femme:"optional"`
		}
		if err := compat.Unmarshal([]byte(`{"n":`+text+`}`), &got); err != nil || got.N.Value == nil || *got.N.Value != want {
			t.Errorf("%s = %v, %v", text, got.N.Value, err)
		}
	}
	for _, text := range []string{`"5"`, "1e15", "1e999", "null", "{}"} {
		var got struct {
			N Loose[int64] `json:"n" femme:"optional"`
		}
		if err := compat.Unmarshal([]byte(`{"n":`+text+`}`), &got); err != nil || got.N.Value != nil {
			t.Errorf("%s = %v, %v", text, got.N.Value, err)
		}
	}
}

func TestMinutesAreReadAsUTC(t *testing.T) {
	for text, want := range map[string]int64{"09 Jun 2008, 17:16": 1_213_031_760, "9 Jun 2008, 17:16": 1_213_031_760, "13 Feb 2005, 10:20": undated} {
		if got, ok := minuteSeconds(text); !ok || got != want {
			t.Errorf("%q = %d, %t", text, got, ok)
		}
	}
	for _, bad := range []string{"", "9 Jun 2008", "9 Foo 2008, 17:16", "9 Jun 2008, 17:16:10", "99999 Jun 2008, 17:16"} {
		if got, ok := minuteSeconds(bad); ok {
			t.Errorf("%q = %d", bad, got)
		}
	}
}

func TestSpotifysTimesAreReadAsUTC(t *testing.T) {
	for text, want := range map[string]int64{
		"2024-10-03T06:12:48Z": 1_727_935_968, "2024-10-03T06:12:48.123Z": 1_727_935_968, "2024-02-29T00:00:00Z": 1_709_164_800,
		"2024-03-01T00:00:00Z": 1_709_251_200, "1970-01-01T00:00:00Z": 0,
	} {
		if got, ok := UtcSeconds(text); !ok || got != want {
			t.Errorf("%q = %d, %t", text, got, ok)
		}
	}
	for _, bad := range []string{"2024-13-01T00:00:00Z", "2024-10-03 06:12"} {
		if got, ok := UtcSeconds(bad); ok {
			t.Errorf("%q = %d", bad, got)
		}
	}
}

// Parts written before an update are read after it, so their bytes are fixed.
func TestPartsKeepTheirShape(t *testing.T) {
	p, err := parse([]byte("\xef\xbb\xbf" + `{"type":"scrobble","artist":"A\u2028","title":"T","listened_at":1700000000,"client":"c"}
{"type":"love","kind":"artists","artist":"A"}
{"type":"correction","kind":"tracks","from":{"artist":"a","title":"b"},"to":{"artist":"c","title":"d"}}
{"type":"cover","artist":"A","title":"T","image":"aQ=="}
{"type":"user"}
{"type":"unknown"}`))
	if err != nil || p.ignored != 1 {
		t.Fatalf("ignored %d, %v", p.ignored, err)
	}
	data, err := encodePart(p.entries)
	if err != nil {
		t.Fatal(err)
	}
	want := "[" + `{"play":{"artist":"A` + "\u2028" + `","title":"T","album":null,"album_artist":null,"recording_mbid":null,"listened_at":1700000000,"duration_ms":null,"played_ms":null,"client":"c","rule":"client","slack_s":0,"slack_after_s":null}},` +
		`{"love":{"kind":"artists","name":{"artist":"A","title":""},"loved_at":null}},` +
		`{"correction":{"kind":"tracks","from":{"artist":"a","title":"b"},"to":{"artist":"c","title":"d"}}},` +
		`{"cover":{"name":{"artist":"A","title":"T"},"image":"aQ=="}}]`
	if string(data) != want {
		t.Errorf("got  %s\nwant %s", data, want)
	}
	var again []entry
	if err := compat.Unmarshal(data, &again); err != nil || !reflect.DeepEqual(again, p.entries) {
		t.Errorf("read back differently: %v", err)
	}
}

func TestTextInAnotherEncodingIsKept(t *testing.T) {
	p, err := parse([]byte("Bj\xf6rk,,Song,\"10 Jun 2008, 08:00\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := encodePart(p.entries)
	if err != nil || !strings.HasPrefix(string(data), `[{"play":{"artist":[66,106,246,114,107],"title":"Song","album":"",`) {
		t.Fatalf("%s, %v", data, err)
	}
	var again []entry
	if err := compat.Unmarshal(data, &again); err != nil || again[0].Play.Artist != "Bj\xf6rk" {
		t.Errorf("read back differently: %v", err)
	}
}

func TestAFileWithTooManyEntriesIsRefused(t *testing.T) {
	for _, format := range [][3]string{
		{"", "1700000000,,a,,b,,c,\n", ""},
		{"", "a,b,c,\"10 Jun 2008, 08:00\"\n", ""},
		{"", `{"artist":"a","title":"b","listened_at":1700000000}` + "\n", ""},
		{"[", `{"artist":"a","title":"b","listened_at":1700000000},`, "{}]"},
	} {
		if _, err := parse([]byte(format[0] + strings.Repeat(format[1], 500_001) + format[2])); !errors.Is(err, errTooManyEntries) {
			t.Errorf("%s: %v", format[1], err)
		}
	}
}
