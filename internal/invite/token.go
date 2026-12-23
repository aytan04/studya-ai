package invite

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
)

// secretBytes is the length of the secret in an invite link. 256 random bits
// cannot be guessed, which is also why a fast SHA-256 is enough to store it,
// as for the password reset tokens: a slow hash like argon2id is for secrets
// people choose, which can be guessed.
const secretBytes = 32

// newSecret makes the secret for an invite link: 32 random bytes in base64url
// without padding, so it goes into a link as it is. It also returns the
// secret's hash, which is all the table keeps of it.
func newSecret() (secret, hash string) {
	b := make([]byte, secretBytes)
	rand.Read(b) // never fails: since Go 1.24 it crashes the program instead
	secret = base64.RawURLEncoding.EncodeToString(b)
	return secret, hashSecret(secret)
}

// hashSecret is what workspace_invites.token_hash holds of a secret:
// hex(SHA-256(secret)).
func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}
