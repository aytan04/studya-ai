package auth

import "github.com/alexedwards/argon2id"

// HashToken returns an argon2id hash of a refresh token, made with the same
// params as a password hash. The users table stores it instead of the token,
// so a leaked database holds no usable sessions.
func HashToken(token string) (string, error) {
	return argon2id.CreateHash(token, passwordParams)
}

// CheckToken reports whether token is the one hash was made from.
// It returns an error only if hash is not an argon2id hash.
func CheckToken(token, hash string) (bool, error) {
	return argon2id.ComparePasswordAndHash(token, hash)
}
