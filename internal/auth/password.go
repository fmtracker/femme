package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"

	"github.com/fmtracker/femme/internal/app"
)

// dummyHash is verified for unknown usernames so their answer takes as long as a wrong password.
const dummyHash = "$argon2id$v=19$m=19456,t=2,p=1$c29tZXNhbHRzb21lc2FsdA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// HashPassword returns what the database keeps of a password.
func HashPassword(a *app.App, password string) string {
	a.PasswordSlots.Wait()
	defer a.PasswordSlots.Post()
	salt := make([]byte, 32)
	_, _ = rand.Read(salt) // never fails
	hash := argon2.IDKey([]byte(password), salt, 2, 19456, 1, 32)
	encode := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf("$argon2id$v=19$m=19456,t=2,p=1$%s$%s", encode(salt), encode(hash))
}

var errMalformedHash = errors.New("malformed password hash")

func passwordMatches(a *app.App, stored, password string) (bool, error) {
	a.PasswordSlots.Wait()
	defer a.PasswordSlots.Post()
	parts := strings.Split(stored, "$")
	if len(parts) != 6 || parts[1] != "argon2id" || parts[2] != "v=19" {
		return false, errMalformedHash
	}
	var memory, passes uint32
	var lanes uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &passes, &lanes); err != nil || passes == 0 || lanes == 0 {
		return false, errMalformedHash
	}
	salt, err := base64.RawStdEncoding.Strict().DecodeString(parts[4])
	if err != nil {
		return false, errMalformedHash
	}
	hash, err := base64.RawStdEncoding.Strict().DecodeString(parts[5])
	if err != nil || len(hash) == 0 {
		return false, errMalformedHash
	}
	return subtle.ConstantTimeCompare(argon2.IDKey([]byte(password), salt, passes, memory, lanes, uint32(len(hash))), hash) == 1, nil
}
