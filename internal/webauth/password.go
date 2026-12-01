// Package webauth holds the pieces of browser sign-in that do not touch the
// network or the database: hashing and checking a password, and the rules a
// username and a password must meet.
//
// It imports nothing of the daemon, so the boot configuration can use it to
// refuse a stored hash it cannot read.
package webauth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Limits on what a user may choose.
const (
	// MinPasswordLength is the fewest characters a password may have.
	MinPasswordLength = 10
	// MaxPasswordBytes bounds a password so a request cannot make the hash
	// work on megabytes.
	MaxPasswordBytes = 1024
	// MaxUsernameLength is the most characters a username may have.
	MaxUsernameLength = 64
)

// Argon2id cost for a new hash: 64 MiB, one pass, four lanes. A stored hash
// carries its own cost, so these can be raised later without breaking the
// hashes already written.
const (
	argonMemoryKiB = 64 * 1024
	argonTime      = 1
	argonThreads   = 4
	argonKeyLen    = 32
	saltLen        = 16
)

// Largest cost a stored hash may ask for. The hash comes from the config file,
// which the owner writes, but a hash that asks for gigabytes would still hang
// the daemon at the first sign-in.
const (
	maxMemoryKiB = 256 * 1024
	maxTime      = 10
	maxThreads   = 16
	maxKeyLen    = 1024
)

// ErrInvalidHash is returned for a stored hash that is not a readable argon2id
// hash.
var ErrInvalidHash = errors.New("webauth: not an argon2id hash")

// Hash returns the argon2id hash of password as a PHC string
// ($argon2id$v=19$m=65536,t=1,p=4$salt$key). The same password gives a
// different string each time: the salt is random.
func Hash(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("webauth: salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyLen)
	return encode(argonMemoryKiB, argonTime, argonThreads, salt, key), nil
}

func encode(memory, passes uint32, threads uint8, salt, key []byte) string {
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, memory, passes, threads, b64.EncodeToString(salt), b64.EncodeToString(key))
}

type params struct {
	memory  uint32
	passes  uint32
	threads uint8
	salt    []byte
	key     []byte
	keyLen  uint32
}

func decode(hash string) (params, error) {
	parts := strings.Split(hash, "$")
	// "" "argon2id" "v=19" "m=..,t=..,p=.." salt key
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return params{}, ErrInvalidHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return params{}, ErrInvalidHash
	}
	var p params
	for field := range strings.SplitSeq(parts[3], ",") {
		name, value, ok := strings.Cut(field, "=")
		n, err := strconv.ParseUint(value, 10, 32)
		if !ok || err != nil {
			return params{}, ErrInvalidHash
		}
		switch name {
		case "m":
			p.memory = uint32(n)
		case "t":
			p.passes = uint32(n)
		case "p":
			if n > 255 {
				return params{}, ErrInvalidHash
			}
			p.threads = uint8(n)
		default:
			return params{}, ErrInvalidHash
		}
	}
	if p.memory == 0 || p.memory > maxMemoryKiB || p.passes == 0 || p.passes > maxTime ||
		p.threads == 0 || p.threads > maxThreads {
		return params{}, ErrInvalidHash
	}
	b64 := base64.RawStdEncoding
	var err error
	if p.salt, err = b64.DecodeString(parts[4]); err != nil || len(p.salt) < 8 {
		return params{}, ErrInvalidHash
	}
	if p.key, err = b64.DecodeString(parts[5]); err != nil || len(p.key) < 16 || len(p.key) > maxKeyLen {
		return params{}, ErrInvalidHash
	}
	p.keyLen = uint32(len(p.key)) //nolint:gosec // bounded by maxKeyLen above
	return p, nil
}

// ValidHash reports whether hash is an argon2id hash Verify can use.
func ValidHash(hash string) bool {
	_, err := decode(hash)
	return err == nil
}

// Verify reports whether password is the one hash was made from. The compare
// takes the same time whatever the password. An unreadable hash never matches.
func Verify(hash, password string) bool {
	p, err := decode(hash)
	if err != nil || len(password) > MaxPasswordBytes {
		return false
	}
	key := argon2.IDKey([]byte(password), p.salt, p.passes, p.memory, p.threads, p.keyLen)
	return subtle.ConstantTimeCompare(key, p.key) == 1
}

// CheckPassword says why password may not be used, or returns nil.
func CheckPassword(password string) error {
	switch {
	case len(password) > MaxPasswordBytes:
		return fmt.Errorf("the password is longer than %d bytes", MaxPasswordBytes)
	case utf8.RuneCountInString(password) < MinPasswordLength:
		return fmt.Errorf("the password needs at least %d characters", MinPasswordLength)
	case strings.TrimSpace(password) == "":
		return errors.New("the password cannot be only spaces")
	}
	return nil
}

// CheckUsername says why username may not be used, or returns nil. A username
// has no leading or trailing space and no control characters.
func CheckUsername(username string) error {
	n := utf8.RuneCountInString(username)
	switch {
	case n == 0:
		return errors.New("the username cannot be empty")
	case n > MaxUsernameLength:
		return fmt.Errorf("the username is longer than %d characters", MaxUsernameLength)
	case username != strings.TrimSpace(username):
		return errors.New("the username cannot start or end with a space")
	}
	for _, r := range username {
		if unicode.IsControl(r) {
			return errors.New("the username cannot hold control characters")
		}
	}
	return nil
}

// SameUsername reports whether a and b name the same user, in constant time.
// Usernames are case-sensitive.
func SameUsername(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
