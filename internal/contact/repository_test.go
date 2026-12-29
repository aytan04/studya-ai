package contact

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/testutil"
)

// These tests run on the real, migrated database (TEST_DATABASE_URL), each in
// a transaction that is rolled back at its end.

// Create saves the message as 'pending', with the IP, or NULL for "", and
// SetStatus changes only the status of its own row.
func TestRepositoryWithPostgres(t *testing.T) {
	tx := testutil.Tx(t)
	ctx := context.Background()
	repo := NewRepository(tx)

	id, err := repo.Create(ctx, testMessage, testIP)
	if err != nil {
		t.Fatalf("Create = %v", err)
	}
	other, err := repo.Create(ctx, testMessage, "")
	if err != nil {
		t.Fatalf("Create without an IP = %v", err)
	}
	if err := repo.SetStatus(ctx, id, statusSent); err != nil {
		t.Fatalf("SetStatus = %v", err)
	}

	read := func(id int64) (m db.ContactMessage) {
		t.Helper()
		err := tx.QueryRow(ctx, `SELECT id, name, email, subject, message, ip, status, created_at
			FROM contact_messages WHERE id = $1`, id).
			Scan(&m.ID, &m.Name, &m.Email, &m.Subject, &m.Message, &m.Ip, &m.Status, &m.CreatedAt)
		if err != nil {
			t.Fatalf("read message %d: %v", id, err)
		}
		return m
	}
	got := read(id)
	if got.Name != testMessage.Name || got.Email != testMessage.Email || got.Subject != testMessage.Subject ||
		got.Message != testMessage.Message || got.Ip == nil || *got.Ip != testIP || got.Status != statusSent || got.CreatedAt.IsZero() {
		t.Errorf("row %d = %+v, want the test message from %s, %s", id, got, testIP, statusSent)
	}
	if got := read(other); got.Ip != nil || got.Status != "pending" {
		t.Errorf("row %d: ip %v, status %q; want NULL and pending", other, got.Ip, got.Status)
	}
}

// The table's CHECKs refuse what the handler's checks refuse, in case a bug
// ever lets something through: the 400 "Invalid data" of a CHECK, not a
// broken row. Each case gets its own transaction, since a refused statement
// ends the one it ran in.
func TestTheTableRefusesBadRows(t *testing.T) {
	tests := []struct {
		name   string
		change func(m *MessageRequest)
	}{
		{"an empty name", func(m *MessageRequest) { m.Name = "" }},
		{"a name of 101 characters", func(m *MessageRequest) { m.Name = strings.Repeat("ə", 101) }},
		{"an email of 255 characters", func(m *MessageRequest) { m.Email = strings.Repeat("a", 255) }},
		{"an empty subject", func(m *MessageRequest) { m.Subject = "" }},
		{"a subject of 201 characters", func(m *MessageRequest) { m.Subject = strings.Repeat("s", 201) }},
		{"a message of 9 characters", func(m *MessageRequest) { m.Message = "012345678" }},
		{"a message of 5001 characters", func(m *MessageRequest) { m.Message = strings.Repeat("m", 5001) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := testMessage
			tt.change(&msg)
			_, err := NewRepository(testutil.Tx(t)).Create(context.Background(), msg, testIP)
			if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "23514" {
				t.Errorf("Create = %v, want a CHECK violation (23514)", err)
			}
		})
	}

	t.Run("a status of its own", func(t *testing.T) {
		tx := testutil.Tx(t)
		repo := NewRepository(tx)
		id, err := repo.Create(context.Background(), testMessage, testIP)
		if err != nil {
			t.Fatal(err)
		}
		err = repo.SetStatus(context.Background(), id, "delivered")
		if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "23514" {
			t.Errorf("SetStatus(delivered) = %v, want a CHECK violation (23514)", err)
		}
	})

	// The limits count characters, as the handler's checks do: 100 letters
	// of two bytes each still fit the name.
	t.Run("100 two-byte letters fit the name", func(t *testing.T) {
		msg := testMessage
		msg.Name = strings.Repeat("ə", 100)
		if _, err := NewRepository(testutil.Tx(t)).Create(context.Background(), msg, testIP); err != nil {
			t.Errorf("Create = %v, want nil", err)
		}
	})
}
