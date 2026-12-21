package settings

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/user"
)

// queriesRepository is the Repository on the sqlc queries.
type queriesRepository struct {
	q *db.Queries
}

// NewRepository returns the Repository on the sqlc queries.
func NewRepository(q *db.Queries) Repository {
	return queriesRepository{q: q}
}

func (r queriesRepository) GetByID(ctx context.Context, id int64) (db.User, error) {
	u, err := r.q.GetUserByID(ctx, id)
	return u, notFound(err)
}

func (r queriesRepository) UpdateName(ctx context.Context, id int64, name string) (db.User, error) {
	u, err := r.q.UpdateUserName(ctx, db.UpdateUserNameParams{ID: id, Name: name})
	return u, notFound(err)
}

// notFound turns the missing row pgx reports into user.ErrNotFound.
func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return user.ErrNotFound
	}
	return err
}
