package contact

import (
	"context"

	"github.com/aytan04/studya/internal/db"
)

// queriesRepository is the Repository on the sqlc queries.
type queriesRepository struct {
	q *db.Queries
}

// NewRepository returns the Repository on conn: the connection pool, or in
// tests a transaction.
func NewRepository(conn db.DBTX) Repository {
	return queriesRepository{q: db.New(conn)}
}

// Create saves msg as 'pending'. An empty ip is saved as NULL.
func (r queriesRepository) Create(ctx context.Context, msg MessageRequest, ip string) (int64, error) {
	var ipOrNull *string
	if ip != "" {
		ipOrNull = &ip
	}
	return r.q.CreateContactMessage(ctx, db.CreateContactMessageParams{
		Name:    msg.Name,
		Email:   msg.Email,
		Subject: msg.Subject,
		Message: msg.Message,
		Ip:      ipOrNull,
	})
}

func (r queriesRepository) SetStatus(ctx context.Context, id int64, status string) error {
	return r.q.SetContactMessageStatus(ctx, db.SetContactMessageStatusParams{ID: id, Status: status})
}
