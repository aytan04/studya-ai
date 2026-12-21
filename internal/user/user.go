// Package user holds what more than one feature needs about a user: the JSON
// the API sends for one, and the error for one that is gone. It imports no
// feature, so auth, settings and later ones can all use it.
package user

import (
	"errors"
	"time"

	"github.com/aytan04/studya/internal/db"
)

// ErrNotFound means the user is not in the database: the account was deleted,
// though an access token for it may still be valid.
var ErrNotFound = errors.New("user not found")

// Response is a user as the API sends one. A handler never sends a db.User: it
// holds the password and refresh token hashes.
type Response struct {
	ID           int64     `json:"id"`
	Email        string    `json:"email"`
	Name         string    `json:"name"`
	HasPassword  bool      `json:"hasPassword"`  // false for accounts that sign in with Google only
	GoogleLinked bool      `json:"googleLinked"` // true when a Google account is linked, so Google sign-in works
	CreatedAt    time.Time `json:"createdAt"`
}

// ToResponse sends times in UTC, like the timestamp in error bodies.
func ToResponse(u db.User) Response {
	return Response{
		ID:           u.ID,
		Email:        u.Email,
		Name:         u.Name,
		HasPassword:  u.PasswordHash != nil,
		GoogleLinked: u.GoogleID != nil,
		CreatedAt:    u.CreatedAt.UTC(),
	}
}
