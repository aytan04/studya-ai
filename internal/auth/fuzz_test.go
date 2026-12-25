package auth

import (
	"context"
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"
)

// memoryResetStore is a ResetStore in a map: Redis would make each of the
// fuzz test's many runs slow.
type memoryResetStore struct{ hashes map[int64]string }

func (m *memoryResetStore) Save(_ context.Context, userID int64, secretHash string, _ time.Duration) error {
	m.hashes[userID] = secretHash
	return nil
}

func (m *memoryResetStore) Get(_ context.Context, userID int64) (string, error) {
	h, ok := m.hashes[userID]
	if !ok {
		return "", ErrResetTokenNotFound
	}
	return h, nil
}

func (m *memoryResetStore) DeleteIfMatch(_ context.Context, userID int64, secretHash string) (bool, error) {
	if h, ok := m.hashes[userID]; ok && h == secretHash {
		delete(m.hashes, userID)
		return true, nil
	}
	return false, nil
}

// A reset token from outside never panics the parser, and a token that the
// parser takes has the form of newResetToken's. No guess resets a password:
// not one of the right form with another secret, nor anything else; and a
// wrong guess leaves the real token in place. See question/fuzz_test.go for
// how the fuzz tests run.
func FuzzResetToken(f *testing.F) {
	real, hash := newResetToken(42)
	_, secret, _ := strings.Cut(real, ".")
	other, _ := newResetToken(42) // the right form, another secret
	_, otherSecret, _ := strings.Cut(other, ".")
	for _, seed := range []string{
		other, "7." + otherSecret, "0." + otherSecret, "-1." + otherSecret, "+42." + otherSecret,
		"42.", ".", "", "42", "x.y", "42." + otherSecret + "=", "9223372036854775808." + otherSecret,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, token string) {
		userID, s, err := parseResetToken(token)
		if err == nil {
			raw, decodeErr := base64.RawURLEncoding.DecodeString(s)
			if userID <= 0 || decodeErr != nil || len(raw) != resetSecretBytes {
				t.Fatalf("parseResetToken(%q) = %d, %q: not a user id and a secret of %d bytes", token, userID, s, resetSecretBytes)
			}
			if id, s2, err := parseResetToken(strconv.FormatInt(userID, 10) + "." + s); err != nil || id != userID || s2 != s {
				t.Fatalf("parseResetToken(%q) = %d, %q, which does not parse again: %d, %q, %v", token, userID, s, id, s2, err)
			}
		}
		if strings.Contains(token, secret) {
			return // the real secret, written some way: no guess
		}
		store := &memoryResetStore{hashes: map[int64]string{42: hash}}
		if id, err := consumeResetToken(context.Background(), store, token); err == nil {
			t.Fatalf("consumeResetToken(%q) reset the password of user %d", token, id)
		}
		if store.hashes[42] != hash {
			t.Fatalf("consumeResetToken(%q) took the real token away", token)
		}
	})
}
