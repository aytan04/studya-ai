// Package invite lets the owner of a workspace bring people in by email, and
// lets them accept.
//
// Why a token: signing up checks no email address. If an invite to
// ana@mail.com were accepted just by signing up with that address, anyone
// could sign up as ana@mail.com first and take her place in the workspace. So
// the email carries a link with a secret token, and accepting needs both the
// token and a signed-in account with that email address.
package invite

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"github.com/aytan04/studya/internal/background"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/mail"
	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/user"
	"github.com/aytan04/studya/internal/workspace"
)

// Repository is what the service needs from the database, so tests can pass a
// fake. A user it cannot find comes back as user.ErrNotFound, a workspace as
// workspace.ErrNotFound, a membership as workspace.ErrNotMember.
type Repository interface {
	workspace.MembershipReader
	GetWorkspaceName(ctx context.Context, workspaceID int64) (string, error)
	GetUserByEmail(ctx context.Context, email string) (db.User, error)
	GetUserByID(ctx context.Context, userID int64) (db.User, error)
	AddMember(ctx context.Context, m NewMember) error
	SavePendingInvite(ctx context.Context, p db.UpsertPendingInviteParams) (db.WorkspaceInvite, error)
	AcceptInvite(ctx context.Context, tokenHash string, userID int64, check func(db.WorkspaceInvite) error) (db.WorkspaceInvite, workspace.Role, error)
}

// NewMember is a user with an account whom InvitedByID adds to the workspace
// at once.
type NewMember struct {
	WorkspaceID, UserID, InvitedByID int64
	Email                            string
	Role                             workspace.Role
}

// inviteTTL is how long the link in an invite email works.
const inviteTTL = 7 * 24 * time.Hour

// backgroundTimeout bounds the work inBackground runs.
const backgroundTimeout = 30 * time.Second

// Service sends invites and accepts them.
type Service struct {
	repo        Repository
	access      *workspace.Access
	mailer      mail.Sender
	frontendURL string // where the links in the emails point: FRONTEND_URL
	logger      *slog.Logger
	now         func() time.Time // the clock, which tests set
	// runAsync runs work the response does not wait for, sending the emails:
	// in a goroutine of its own, or on the server's background.Jobs (see
	// SetBackground). Tests replace it to run the work at once. See
	// inBackground.
	runAsync func(func())
}

func NewService(repo Repository, mailer mail.Sender, frontendURL string, logger *slog.Logger) *Service {
	return &Service{
		repo:   repo,
		access: workspace.NewAccess(repo),
		mailer: mailer,
		// One slash before /workspaces and /invites, even if FRONTEND_URL ends in one.
		frontendURL: strings.TrimRight(frontendURL, "/"),
		logger:      logger,
		now:         time.Now,
		runAsync:    func(work func()) { go work() },
	}
}

// SetBackground makes the service send its emails on jobs instead of in a
// bare goroutine, as auth.Service.SetBackground does: main waits for jobs
// before the server stops. Call it before the service handles a request.
func (s *Service) SetBackground(jobs *background.Jobs) {
	s.runAsync = jobs.Run
}

// Invite brings email into the workspace with role. Only the owner may. What
// happens depends on the email:
//
//   - It is the owner's own: 400.
//   - Its account is a member already: 409.
//   - Its account is not a member: it becomes one now, and gets an email that
//     says so. The owner chose a known account, as when sharing a Google Doc,
//     so no token is needed. Status "added".
//   - It has no account: it gets an email with a link, which works for 7
//     days. A second invite to the same email gives the invite a new link,
//     which stops the old one, and the new role, and sends it again. Status
//     "invited".
//
// The status tells the owner whether the email has an account. That is
// acceptable: only owners can invite, and the invite rate limit (20 an hour)
// stops anyone from checking many emails this way.
//
// The emails go out in the background: a failure to send one is only logged.
func (s *Service) Invite(ctx context.Context, userID, workspaceID int64, email string, role workspace.Role) (InviteResponse, error) {
	if _, err := s.access.Require(ctx, userID, workspaceID, workspace.PermManage); err != nil {
		return InviteResponse{}, err
	}
	// The handler's binding has refused any other role already; this check is
	// for a caller that skips the handler. An invite never makes an owner.
	if role != workspace.RoleEditor && role != workspace.RoleMember {
		return InviteResponse{}, response.BadRequest("Role must be editor or member")
	}
	email = normalizeEmail(email)
	u, err := s.repo.GetUserByEmail(ctx, email)
	if errors.Is(err, user.ErrNotFound) {
		return s.invitePending(ctx, userID, workspaceID, email, role)
	}
	if err != nil {
		return InviteResponse{}, fmt.Errorf("look up the invited email: %w", err)
	}
	// No two accounts share an email, so the owner's own email finds the owner.
	if u.ID == userID {
		return InviteResponse{}, response.BadRequest("You cannot invite yourself")
	}
	return s.addMember(ctx, userID, workspaceID, email, u, role)
}

// addMember is Invite for an email that has an account, u.
func (s *Service) addMember(ctx context.Context, inviterID, workspaceID int64, email string, u db.User, role workspace.Role) (InviteResponse, error) {
	_, err := s.repo.GetMembership(ctx, workspaceID, u.ID)
	if err == nil {
		return InviteResponse{}, response.Conflict("User is already a member")
	}
	if !errors.Is(err, workspace.ErrNotMember) {
		return InviteResponse{}, fmt.Errorf("check whether user %d is in workspace %d: %w", u.ID, workspaceID, err)
	}
	name, err := s.workspaceName(ctx, workspaceID)
	if err != nil {
		return InviteResponse{}, err
	}
	err = s.repo.AddMember(ctx, NewMember{WorkspaceID: workspaceID, UserID: u.ID, InvitedByID: inviterID, Email: email, Role: role})
	if errors.Is(err, ErrAlreadyMember) {
		return InviteResponse{}, response.Conflict("User is already a member")
	}
	if err != nil {
		return InviteResponse{}, fmt.Errorf("add user %d to workspace %d: %w", u.ID, workspaceID, err)
	}

	link := fmt.Sprintf("%s/workspaces/%d", s.frontendURL, workspaceID)
	s.inBackground(ctx, "send the member added email", func(ctx context.Context) {
		m, err := mail.MemberAddedEmail(u.Email, u.Name, name, link)
		if err == nil {
			err = s.mailer.Send(ctx, m)
		}
		s.logSent(ctx, "member added email", err, "workspace_id", workspaceID, "user_id", u.ID)
	})
	return InviteResponse{Status: StatusAdded, Email: email, Role: role}, nil
}

// invitePending is Invite for an email without an account: it saves a pending
// invite with a new token, or gives the one already there a new token, and
// emails the link with the token.
func (s *Service) invitePending(ctx context.Context, inviterID, workspaceID int64, email string, role workspace.Role) (InviteResponse, error) {
	name, err := s.workspaceName(ctx, workspaceID)
	if err != nil {
		return InviteResponse{}, err
	}
	secret, hash := newSecret()
	inv, err := s.repo.SavePendingInvite(ctx, db.UpsertPendingInviteParams{
		WorkspaceID: workspaceID,
		Email:       email,
		Role:        string(role),
		InvitedByID: inviterID,
		TokenHash:   hash,
		ExpiresAt:   s.now().Add(inviteTTL),
	})
	if err != nil {
		return InviteResponse{}, fmt.Errorf("save the invite of workspace %d: %w", workspaceID, err)
	}

	// The secret and the link stay out of the log, whatever happens.
	link := s.frontendURL + "/invites/accept?token=" + url.QueryEscape(secret)
	s.inBackground(ctx, "send the invite email", func(ctx context.Context) {
		m, err := mail.InviteEmail(email, name, link, inviteTTL)
		if err == nil {
			err = s.mailer.Send(ctx, m)
		}
		s.logSent(ctx, "invite email", err, "workspace_id", workspaceID, "invite_id", inv.ID)
	})
	var expiresAt *time.Time
	if inv.ExpiresAt != nil {
		utc := inv.ExpiresAt.UTC()
		expiresAt = &utc
	}
	return InviteResponse{Status: StatusInvited, Email: email, Role: role, ExpiresAt: expiresAt}, nil
}

// Accept makes the user a member of the workspace the token's invite is for,
// with the invite's role, and marks the invite accepted, in one transaction
// (see queriesRepository.AcceptInvite). The invite must be pending and not
// expired, and the user's email must be the one it was sent to: the token
// alone is not enough, and neither is the email alone. Every token that does
// not work gets the same 400, including the same link a second time.
func (s *Service) Accept(ctx context.Context, userID int64, token string) (AcceptResponse, error) {
	u, err := s.repo.GetUserByID(ctx, userID)
	if errors.Is(err, user.ErrNotFound) {
		// The account was deleted, and its access token is still valid.
		return AcceptResponse{}, response.NotFound("User not found")
	}
	if err != nil {
		return AcceptResponse{}, fmt.Errorf("get user %d: %w", userID, err)
	}
	email := normalizeEmail(u.Email)

	inv, role, err := s.repo.AcceptInvite(ctx, hashSecret(token), userID, func(inv db.WorkspaceInvite) error {
		if inv.Status != "pending" {
			return invalidInvite(fmt.Errorf("invite %d is %s", inv.ID, inv.Status))
		}
		if inv.ExpiresAt == nil || inv.ExpiresAt.Before(s.now()) {
			return invalidInvite(fmt.Errorf("invite %d has expired", inv.ID))
		}
		if normalizeEmail(inv.Email) != email {
			return response.Forbidden("This invite was sent to a different email address")
		}
		return nil
	})
	if errors.Is(err, ErrInviteNotFound) || errors.Is(err, ErrInviteNotPending) {
		return AcceptResponse{}, invalidInvite(err)
	}
	if err != nil {
		return AcceptResponse{}, fmt.Errorf("user %d accepts an invite: %w", userID, err)
	}
	return AcceptResponse{WorkspaceID: inv.WorkspaceID, Role: role}, nil
}

// workspaceName is the name the emails give the workspace. A workspace
// deleted since Require let the user in is a 404.
func (s *Service) workspaceName(ctx context.Context, workspaceID int64) (string, error) {
	name, err := s.repo.GetWorkspaceName(ctx, workspaceID)
	if errors.Is(err, workspace.ErrNotFound) {
		return "", response.NotFound("Workspace not found")
	}
	if err != nil {
		return "", fmt.Errorf("get the name of workspace %d: %w", workspaceID, err)
	}
	return name, nil
}

// invalidInvite is the one answer every invite token that does not work gets,
// so the client cannot learn why. cause only goes to the log.
func invalidInvite(cause error) *response.AppError {
	return &response.AppError{Status: http.StatusBadRequest, Message: "Invalid or expired invite", Err: cause}
}

// normalizeEmail is how emails are stored and compared: trimmed, in lower case,
// as auth does it.
func normalizeEmail(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// logSent logs how sending an email went: an error, which Sentry gets too, or
// that it went out. args say whose email it was. Never the address, the link
// or the token.
func (s *Service) logSent(ctx context.Context, what string, err error, args ...any) {
	args = append(args, "request_id", response.RequestIDFrom(ctx))
	if err != nil {
		s.logger.ErrorContext(ctx, "cannot send the "+what, append(args, "error", err)...)
		observability.MailFailure(ctx, "send the "+what, err)
		return
	}
	s.logger.InfoContext(ctx, what+" sent", args...)
}

// inBackground runs job through s.runAsync, as auth.Service.inBackground does.
// The request's ctx ends when the response is sent, so job gets one that keeps
// its values (the request id) but not its end, with 30 seconds of its own. A
// panic in job is logged, and reported to Sentry: no Recovery middleware is
// around it, and it would crash the server. name says in the log which job it
// was.
func (s *Service) inBackground(ctx context.Context, name string, job func(ctx context.Context)) {
	ctx = context.WithoutCancel(ctx)
	s.runAsync(func() {
		ctx, cancel := context.WithTimeout(ctx, backgroundTimeout)
		defer cancel()
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.ErrorContext(ctx, "panic recovered in background job",
					"job", name,
					"panic", rec,
					"request_id", response.RequestIDFrom(ctx),
					"stack", string(debug.Stack()),
				)
				observability.Panic(ctx, observability.ComponentEmail, rec)
			}
		}()
		job(ctx)
	})
}
