package auth

import (
	"sync"

	"github.com/alexedwards/argon2id"
)

// passwordParams are OWASP's recommendation for argon2id: 19 MiB of memory,
// 2 passes, 1 thread. Every hash records the params it was made with, so
// changing them later does not break the hashes already stored.
var passwordParams = &argon2id.Params{
	Memory:      19 * 1024, // KiB
	Iterations:  2,
	Parallelism: 1,
	SaltLength:  16,
	KeyLength:   32,
}

// HashPassword returns an argon2id hash of plain with a random salt, in the
// form "$argon2id$v=19$m=19456,t=2,p=1$<salt>$<key>".
func HashPassword(plain string) (string, error) {
	return argon2id.CreateHash(plain, passwordParams)
}

// CheckPassword reports whether plain is the password hash was made from.
// It returns an error only if hash is not an argon2id hash.
func CheckPassword(plain, hash string) (bool, error) {
	return argon2id.ComparePasswordAndHash(plain, hash)
}

// dummyHash is a real hash made with passwordParams, so checking a password
// against it takes as long as checking it against a user's hash.
var dummyHash = sync.OnceValue(func() string {
	hash, err := HashPassword("dummy password")
	if err != nil {
		panic(err) // only crypto/rand can fail here, and since Go 1.24 it crashes instead
	}
	return hash
})

// fakeCheckPassword takes as long as CheckPassword and ignores the answer.
// Login calls it when there is no hash to check (unknown email, or an account
// that signs in with Google), so those failures take as long as a wrong
// password and the response time does not reveal which emails have an account.
func fakeCheckPassword(plain string) {
	_, _ = CheckPassword(plain, dummyHash())
}
