// Package user stores users through the sqlc queries in internal/db and turns
// database errors into ErrNotFound and ErrEmailTaken, so callers need no pgx.
package user

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/aytan04/studya/internal/db"
)

var (
	ErrNotFound   = errors.New("user not found")
	ErrEmailTaken = errors.New("email already registered")
)

// Repository reads and writes users.
type Repository struct {
	q *db.Queries
}

func NewRepository(q *db.Queries) *Repository {
	return &Repository{q: q}
}

// Create returns ErrEmailTaken if the email is already registered in any letter
// case (unique index users_email_lower_idx).
func (r *Repository) Create(ctx context.Context, p db.CreateUserParams) (db.User, error) {
	u, err := r.q.CreateUser(ctx, p)

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "users_email_lower_idx" {
		return db.User{}, ErrEmailTaken
	}
	return u, err
}

func (r *Repository) GetByID(ctx context.Context, id int64) (db.User, error) {
	return orNotFound(r.q.GetUserByID(ctx, id))
}

// GetByEmail ignores letter case.
func (r *Repository) GetByEmail(ctx context.Context, email string) (db.User, error) {
	return orNotFound(r.q.GetUserByEmail(ctx, email))
}

// SetRefreshTokenHash stores the hash of a new session's refresh token, which
// ends the previous session. nil ends the session without a new one.
func (r *Repository) SetRefreshTokenHash(ctx context.Context, id int64, hash *string) error {
	return r.q.SetRefreshTokenHash(ctx, db.SetRefreshTokenHashParams{ID: id, RefreshTokenHash: hash})
}

// RotateRefreshTokenHash replaces oldHash with newHash only while oldHash is the
// stored one. It returns ErrNotFound if it is not (the token was already used,
// or the session ended) or if the user is gone.
func (r *Repository) RotateRefreshTokenHash(ctx context.Context, id int64, oldHash, newHash string) (db.User, error) {
	return orNotFound(r.q.RotateRefreshTokenHash(ctx, db.RotateRefreshTokenHashParams{ID: id, OldHash: oldHash, NewHash: newHash}))
}

// orNotFound turns pgx.ErrNoRows into ErrNotFound.
func orNotFound(u db.User, err error) (db.User, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return db.User{}, ErrNotFound
	}
	return u, err
}
