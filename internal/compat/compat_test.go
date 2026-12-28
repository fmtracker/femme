package compat

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"
)

func TestHash(t *testing.T) {
	for seed, tt := range []struct {
		in   string
		want uint64
	}{
		{"", 0x0409638ee2bde459}, {"a", 0xa8412d091b5fe0a9}, {"abc", 0x32dd92e4b2915153}, {"message digest", 0x8619124089a3a16b},
		{"abcdefghijklmnopqrstuvwxyz", 0x7a43afb61d7f5f40},
		{"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789", 0xff42329b90e50d58},
		{strings.Repeat("1234567890", 8), 0xc39cab13b115aad3},
	} {
		if got := Hash(uint64(seed), []byte(tt.in)); got != tt.want {
			t.Errorf("Hash(%d, %q) = %#x, want %#x", seed, tt.in, got, tt.want)
		}
	}
	// Every length up to 255, as the reference verifies itself.
	var all, in []byte
	for i := range 256 {
		all = binary.LittleEndian.AppendUint64(all, Hash(uint64(256-i), in))
		in = append(in, byte(i))
	}
	if got := uint32(Hash(0, all)); got != 0xBD5E840C {
		t.Errorf("verification = %#x", got)
	}
}

type color string

func (color) Names() []string { return []string{"red", "blue"} }

func TestUnmarshal(t *testing.T) {
	type inner struct {
		N int64 `json:"n"`
	}
	type body struct {
		Name  string  `json:"name"`
		Note  *string `json:"note"`
		Count int32   `json:"count" femme:"optional"`
		Must  *int64  `json:"must" femme:"required"`
		Color color   `json:"color" femme:"optional"`
		List  []inner `json:"list" femme:"optional"`
	}
	for in, want := range map[string]string{
		`{"name":"a","must":null}`:                                   "a",
		`{"name":[97,"98",99.0],"must":1}`:                           "abc",
		`{"name":"a","must":"1_000","x":{"y":1,"y":2},"x":3}`:        "a",
		`{"name":"a","must":1e3,"color":1,"count":-0}`:               "a",
		`{"name":"a","must":9223372036854775807.0,"color":"red"}`:    "a",
		`{"name":"a","must":1,"list":[{"n":1},{"n":"2"}],"note":""}`: "a",
		` {"n\u0061me":"a","must":1e-5000} `:                         "a",
	} {
		var got body
		if err := Unmarshal([]byte(in), &got); err != nil || got.Name != want {
			t.Errorf("%s: %+v, %v", in, got, err)
		}
	}
	for _, in := range []string{
		``, ` `, `null`, `[]`, `{"name":"a"}`, `{"must":1}`, `{"name":null,"must":1}`, `{"name":"a","must":1,"count":null}`,
		`{"name":"a","name":"a","must":1}`, `{"name":"a","must":1.5}`, `{"name":"a","must":" 1"}`, `{"name":"a","must":true}`,
		`{"name":"a","must":9223372036854775808}`, `{"name":"a","must":1}x`, `{"name":"a","must":1,"color":"green"}`,
		`{"name":"a","must":1,"color":2}`, `{"name":"a","must":1,"color":1.0}`, `{"name":"a","must":1,"color":[]}`,
		`{"name":"a","must":1,"color":[114,101,100]}`, `{"name":[256],"must":1}`, `{"name":1,"must":1}`,
		`{"name":"a","must":1,"count":2147483648}`, `{"name":"a","must":1,"list":[{}]}`, `{"name":"a","must":"0x10"}`, "{\"name\":\"\xff\",\"must\":1}",
	} {
		if err := Unmarshal([]byte(in), new(body)); err == nil {
			t.Errorf("%s was accepted", in)
		}
	}
}

func TestALongNumberIsRefusedAtOnce(t *testing.T) {
	long := strings.Repeat("7", 2_000_000) + ".0"
	for _, in := range []string{`{"n":` + long + `}`, `{"n":"` + long + `"}`, `{"s":[` + long + `]}`} {
		start := time.Now()
		if err := Unmarshal([]byte(in), new(struct {
			N int64  `json:"n" femme:"optional"`
			S string `json:"s" femme:"optional"`
		})); err == nil {
			t.Errorf("%.10s... was accepted", in)
		}
		if took := time.Since(start); took > time.Second {
			t.Errorf("%.10s... took %v", in, took)
		}
	}
}

func TestParseInt(t *testing.T) {
	for in, want := range map[string]int64{"5": 5, "+5": 5, "-0": 0, "007": 7, "1_000": 1000, "1__0": 10} {
		if got, ok := ParseInt(in, 64); !ok || got != want {
			t.Errorf("ParseInt(%q) = %d, %t", in, got, ok)
		}
	}
	for _, in := range []string{"", "+", "_1", "1_", "+_1", " 5", "0x10", "1.0", "9223372036854775808"} {
		if _, ok := ParseInt(in, 64); ok {
			t.Errorf("ParseInt(%q) was accepted", in)
		}
	}
}

func TestParseValues(t *testing.T) {
	got, err := ParseValues("a&b=1&b=2&&=x&c=d=e;&f=%41+%2b", MaxQuery)
	want := Values{{"a", ""}, {"b", "1"}, {"b", "2"}, {"", ""}, {"", "x"}, {"c", "d=e;"}, {"f", "A +"}}
	if err != nil || len(got) != len(want) {
		t.Fatalf("got %q, %v", got, err)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("pair %d = %q, want %q", i, got[i], want[i])
		}
	}
	for _, in := range []string{"a=%", "a=%4", "a=%zz", strings.Repeat("a&", 40) + "%"} {
		if _, err := ParseValues(in, MaxQuery); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}
