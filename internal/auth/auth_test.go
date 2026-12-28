package auth

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/app"
)

func TestClientIP(t *testing.T) {
	socket := netip.MustParseAddr("10.0.0.1")
	for forwarded, want := range map[string]string{
		"1.2.3.4": "1.2.3.4:0", "::ffff:1.2.3.4": "1.2.3.4:0", "9.9.9.9, 1.2.3.4 ": "1.2.3.4:0", "2001:db8:1:2:3:4:5:6": "[2001:db8:1:2::]:0",
		"::1": "[::]:0", "64:ff9b::1.2.3.4": "[64:ff9b::0.0.0.0]:0", "1:2:3:4::5:6:7:8": "[1:2:3:4::]:0", "": "10.0.0.1:0", "1.2.3.4,": "10.0.0.1:0",
		"1.2.3.4:80": "1.2.3.4:80", "[::1]": "[::1]", "fe80::1%eth0": "fe80::1%eth0", "01.2.3.4": "01.2.3.4", "unknown": "unknown",
	} {
		if got := ClientIP(true, socket, &forwarded); got != want {
			t.Errorf("%q: %s, want %s", forwarded, got, want)
		}
		if got := ClientIP(false, socket, &forwarded); got != "10.0.0.1:0" {
			t.Errorf("untrusted %q: %s", forwarded, got)
		}
	}
}

func TestPasswords(t *testing.T) {
	a := &app.App{PasswordSlots: make(app.Slots, 1)}
	hash := HashPassword(a, "correct horse")
	if len(hash) != 118 || !strings.HasPrefix(hash, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("hash = %q", hash)
	}
	for password, want := range map[string]bool{"correct horse": true, "wrong horse": false} {
		if got, err := passwordMatches(a, hash, password); err != nil || got != want {
			t.Errorf("%q: %t, %v", password, got, err)
		}
	}
	if ok, err := passwordMatches(a, dummyHash, "correct horse"); err != nil || ok {
		t.Errorf("dummy: %t, %v", ok, err)
	}
	if _, err := passwordMatches(a, "unused", "x"); err == nil {
		t.Error("a malformed hash was accepted")
	}
}
