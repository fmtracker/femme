package connections

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"
)

// Made by the seal function femme had before this package, with key 7…7, nonce 0…23 and user 258.
func TestTokensSealedByEarlierVersionsOpen(t *testing.T) {
	key := [32]byte(bytes.Repeat([]byte{7}, 32))
	nonce := make([]byte, nonceSize)
	for i := range nonce {
		nonce[i] = byte(i)
	}
	refresh := "AQ_r1"
	for sealed, want := range map[string]stored{
		"000102030405060708090a0b0c0d0e0f1011121314151617f6c441089c8ea87b5c285c745fb931dbd335cae6997928d607fda305b7a682f07d15914b48d86b04c32d86e7b8e0b6e56658fd0986fc7cca34a06522459dd281": {Access: "BQD-\"é\\/\x1f", Refresh: &refresh},
		"000102030405060708090a0b0c0d0e0f1011121314151617d4efd3a00aeac5ac3ea834ba8cbf9e42d335cae6997928d607fda326d7c0838e2db35e6571845f53c973c2edf6b1":                                     {Access: "a1"},
	} {
		old, err := hex.DecodeString(sealed)
		if err != nil {
			t.Fatal(err)
		}
		got, err := unseal(&key, 258, old)
		if err != nil || got.Access != want.Access || (got.Refresh == nil) != (want.Refresh == nil) || got.Refresh != nil && *got.Refresh != *want.Refresh {
			t.Errorf("got %+v, %v; want %+v", got, err, want)
		}
		// The other way round: the same input gives the same bytes.
		if again, err := sealWith(&key, nonce, 258, want); err != nil || !bytes.Equal(again, old) {
			t.Errorf("sealed as %x, %v; want %s", again, err, sealed)
		}
		if _, err := unseal(&key, 259, old); !errors.Is(err, errSealed) {
			t.Errorf("another user: %v", err)
		}
		other := [32]byte(bytes.Repeat([]byte{8}, 32))
		if _, err := unseal(&other, 258, old); !errors.Is(err, errSealed) {
			t.Errorf("another key: %v", err)
		}
		if _, err := unseal(&key, 258, old[:39]); !errors.Is(err, errSealed) {
			t.Errorf("cut short: %v", err)
		}
	}
}
