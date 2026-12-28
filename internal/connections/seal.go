package connections

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"slices"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/upstream"
)

// errSealed is tokens that this key does not open for this user.
var errSealed = errors.New("AuthenticationFailed")

type stored struct {
	Access  string  `json:"access"`
	Refresh *string `json:"refresh" femme:"required"`
}

// Sealed tokens are the nonce, the tag and the encrypted JSON.
const (
	nonceSize = chacha20poly1305.NonceSizeX
	tagSize   = chacha20poly1305.Overhead
)

// seal binds the tokens to the user, so that a row cannot be given those of another.
func seal(key *[32]byte, userID int64, tokens stored) ([]byte, error) {
	nonce := make([]byte, nonceSize)
	_, _ = rand.Read(nonce) // never fails
	return sealWith(key, nonce, userID, tokens)
}

func sealWith(key *[32]byte, nonce []byte, userID int64, tokens stored) ([]byte, error) {
	text, err := json.Marshal(tokens)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		return nil, err
	}
	sealed := aead.Seal(nil, nonce, text, owner(userID))
	return slices.Concat(nonce, sealed[len(text):], sealed[:len(text)]), nil
}

func unseal(key *[32]byte, userID int64, sealed []byte) (stored, error) {
	if len(sealed) < nonceSize+tagSize {
		return stored{}, errSealed
	}
	aead, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		return stored{}, err
	}
	nonce, tag, encrypted := sealed[:nonceSize], sealed[nonceSize:nonceSize+tagSize], sealed[nonceSize+tagSize:]
	text, err := aead.Open(nil, nonce, slices.Concat(encrypted, tag), owner(userID))
	if err != nil {
		return stored{}, errSealed
	}
	var tokens stored
	return tokens, parse(text, &tokens)
}

func owner(userID int64) []byte { return binary.LittleEndian.AppendUint64(nil, uint64(userID)) }

func parse(body []byte, v any) error {
	if compat.Unmarshal(body, v) != nil {
		return upstream.ErrBadResponse
	}
	return nil
}
