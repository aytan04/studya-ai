package invite

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/user"
	"github.com/aytan04/studya/internal/workspace"
)

// The repository's own errors. The service turns each into the answer the
// client gets.
var (
	// ErrAlreadyMember: AddMember found the user in the workspace already,
	// added by a request that came at the same time.
	ErrAlreadyMember = errors.New("user is already a member of the workspace")
	// ErrInviteNotFound: no invite has this token.
	ErrInviteNotFound = errors.New("no invite has this token")
	// ErrInviteNotPending: AcceptInvite found the invite no longer pending
	// when it went to mark it accepted.
	ErrInviteNotPending = errors.New("invite is not pending")
)

// queriesRepository is the Repository on the sqlc queries.
type queriesRepository struct {
	conn database.Conn // for transactions
	q    *db.Queries   // on conn, for everything else
}

// NewRepository returns the Repository on conn: the connection pool, or in
// tests a transaction, inside which AddMember and AcceptInvite use savepoints.
func NewRepository(conn database.Conn) Repository {
	return queriesRepository{conn: conn, q: db.New(conn)}
}

func (r queriesRepository) GetMembership(ctx context.Context, workspaceID, userID int64) (workspace.Role, error) {
	role, err := r.q.GetMembership(ctx, db.GetMembershipParams{WorkspaceID: workspaceID, UserID: userID})
	return workspace.Role(role), noRowsAs(err, workspace.ErrNotMember)
}

func (r queriesRepository) GetWorkspaceName(ctx context.Context, workspaceID int64) (string, error) {
	name, err := r.q.GetWorkspaceName(ctx, workspaceID)
	return name, noRowsAs(err, workspace.ErrNotFound)
}

func (r queriesRepository) GetUserByEmail(ctx context.Context, email string) (db.User, error) {
	u, err := r.q.GetUserByEmail(ctx, email)
	return u, noRowsAs(err, user.ErrNotFound)
}

func (r queriesRepository) GetUserByID(ctx context.Context, userID int64) (db.User, error) {
	u, err := r.q.GetUserByID(ctx, userID)
	return u, noRowsAs(err, user.ErrNotFound)
}

// AddMember makes the user a member now, in one transaction with two writes to
// the invites. A pending invite to the same email stops working: the user got
// in without its link, and a member removed later must not get back in with
// it. And an accepted invite records who added them.
func (r queriesRepository) AddMember(ctx context.Context, m NewMember) error {
	return database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		_, err := q.AddMember(ctx, db.AddMemberParams{WorkspaceID: m.WorkspaceID, UserID: m.UserID, Role: string(m.Role)})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation of (workspace_id, user_id)
			return ErrAlreadyMember
		}
		if err != nil {
			return fmt.Errorf("insert the member row: %w", err)
		}
		if err := q.RevokePendingInvite(ctx, db.RevokePendingInviteParams{WorkspaceID: m.WorkspaceID, Email: m.Email}); err != nil {
			return fmt.Errorf("revoke the pending invite: %w", err)
		}
		_, err = q.CreateAcceptedInvite(ctx, db.CreateAcceptedInviteParams{
			WorkspaceID:  m.WorkspaceID,
			Email:        m.Email,
			Role:         string(m.Role),
			InvitedByID:  m.InvitedByID,
			AcceptedByID: m.UserID,
		})
		if err != nil {
			return fmt.Errorf("insert the accepted invite: %w", err)
		}
		return nil
	})
}

func (r queriesRepository) SavePendingInvite(ctx context.Context, p db.UpsertPendingInviteParams) (db.WorkspaceInvite, error) {
	return r.q.UpsertPendingInvite(ctx, p)
}

// AcceptInvite accepts, for userID, the invite whose token has the hash
// tokenHash. All of it is one transaction:
//
//  1. It finds the invite and locks its row (SELECT … FOR UPDATE). A second
//     request with the same link waits here until the first one has finished,
//     and then sees the invite as the first one left it: accepted.
//  2. check, a function the service passes in, says whether userID may
//     accept the invite. An error from check undoes the transaction and comes
//     back as it is.
//  3. The user becomes a member with the invite's role, unless they are one
//     already: then their role stays as it is.
//  4. The invite is marked accepted.
//
// It returns the invite and the user's role in its workspace now. An unknown
// token gives ErrInviteNotFound.
func (r queriesRepository) AcceptInvite(ctx context.Context, tokenHash string, userID int64, check func(db.WorkspaceInvite) error) (db.WorkspaceInvite, workspace.Role, error) {
	var inv db.WorkspaceInvite
	var role workspace.Role
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		var err error
		inv, err = q.GetInviteByTokenHashForUpdate(ctx, tokenHash)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInviteNotFound
		}
		if err != nil {
			return fmt.Errorf("find the invite: %w", err)
		}
		if err := check(inv); err != nil {
			return err
		}
		err = q.AddMemberIfAbsent(ctx, db.AddMemberIfAbsentParams{WorkspaceID: inv.WorkspaceID, UserID: userID, Role: inv.Role})
		if err != nil {
			return fmt.Errorf("insert the member row: %w", err)
		}
		n, err := q.MarkInviteAccepted(ctx, db.MarkInviteAcceptedParams{ID: inv.ID, AcceptedByID: userID})
		if err != nil {
			return fmt.Errorf("mark the invite accepted: %w", err)
		}
		if n == 0 {
			return ErrInviteNotPending
		}
		got, err := q.GetMembership(ctx, db.GetMembershipParams{WorkspaceID: inv.WorkspaceID, UserID: userID})
		if err != nil {
			return fmt.Errorf("read the role: %w", err)
		}
		role = workspace.Role(got)
		return nil
	})
	if err != nil {
		return db.WorkspaceInvite{}, "", err
	}
	return inv, role, nil
}

// noRowsAs turns the missing row pgx reports into sentinel.
func noRowsAs(err, sentinel error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return sentinel
	}
	return err
}
