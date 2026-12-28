package api

import "testing"

func TestVerifierMatches(t *testing.T) {
	// The example of RFC 7636, appendix B.
	const verifier, challenge = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk", "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if !validChallenge(challenge) || !verifierMatches(verifier, challenge) {
		t.Error("the example of the RFC is refused")
	}
	for _, pair := range [][2]string{{verifier + "x", challenge}, {verifier[1:], challenge}, {verifier, challenge[:42] + "N"}, {verifier, challenge + "="}} {
		if verifierMatches(pair[0], pair[1]) {
			t.Errorf("%q matches %q", pair[0], pair[1])
		}
	}
	if validChallenge(challenge+"=") || validChallenge(challenge[:42]+"+") {
		t.Error("a challenge that is not unpadded base64url is accepted")
	}
}

func TestRegistered(t *testing.T) {
	const known = "https://app.example/cb\nhttp://127.0.0.1/cb\ncom.example.app:/cb"
	for uri, want := range map[string]bool{
		"https://app.example/cb": true, "http://127.0.0.1:4321/cb": true, "http://127.0.0.1/cb": true, "com.example.app:/cb": true,
		"https://app.example/cb2": false, "http://127.0.0.1:4321/other": false, "http://[::1]/cb": false,
		"http://127.0.0.1.evil.example/cb": false, "http://127.0.0.1:80x/cb": false, "javascript:/cb": false, "": false,
	} {
		if got := registered(known, uri); got != want {
			t.Errorf("registered(%q) = %t", uri, got)
		}
	}
}

func TestValidRedirectURI(t *testing.T) {
	for uri, want := range map[string]bool{
		"https://a": true, "https://": false, "http://a.example/": false, "http://[::1]:80?x": true, "a.b:": true,
		"1a.b:/x": false, "javascript:alert(1)": false, "https://a/#f": false, "https://a b": false, "a_b.c:/x": false,
	} {
		if got := validRedirectURI(uri); got != want {
			t.Errorf("validRedirectURI(%q) = %t", uri, got)
		}
	}
}

func TestWithParams(t *testing.T) {
	if got := withParams("https://a/?x=1", uriParam{"error", new("a b/ü")}, uriParam{"state", nil}, uriParam{"c", new("")}); got != "https://a/?x=1&error=a%20b%2F%C3%BC&c=" {
		t.Error(got)
	}
	if got := withParams("https://a/", uriParam{"state", nil}, uriParam{"code", new("1")}); got != "https://a/?code=1" {
		t.Error(got)
	}
}

func TestUserCode(t *testing.T) {
	if code, ok := normalizeUserCode("bcdf-ghjk "); !ok || code != "BCDFGHJK" {
		t.Error(code, ok)
	}
	for _, text := range []string{"", "BCDF-GHJ", "BCDFGHJKL", "BCDF-GHJA", "BCDF_GHJK"} {
		if _, ok := normalizeUserCode(text); ok {
			t.Errorf("%q is accepted", text)
		}
	}
	if code, ok := normalizeUserCode(newUserCode()); !ok || len(code) != 8 {
		t.Error(code)
	}
}

func TestShowsAsWritten(t *testing.T) {
	if !showsAsWritten("Björk 椎名林檎 👩") {
		t.Error("an ordinary name is refused")
	}
	for _, name := range []string{"a\nb", "a\u200bb", "a\u202eb", "a\u2066b", "a\ufeffb", "a\u0085b"} {
		if showsAsWritten(name) {
			t.Errorf("%q is accepted", name)
		}
	}
}
