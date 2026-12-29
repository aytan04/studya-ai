package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/mail"
	"github.com/aytan04/studya/internal/observability/sentrytest"
	"github.com/aytan04/studya/internal/response"
)

// These tests cover ForgotPassword and ResetPassword. The tokens and their
// store have reset_test.go.

// fakeMailer is a mail.Sender that keeps every email it is asked to send, and
// then returns err. onSend, if set, runs first, with the ctx Send got.
type fakeMailer struct {
	mu     sync.Mutex
	sent   []mail.Message
	err    error
	onSend func(ctx context.Context)
}

var _ mail.Sender = (*fakeMailer)(nil)

func (f *fakeMailer) Send(ctx context.Context, m mail.Message) error {
	if f.onSend != nil {
		f.onSend(ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, m)
	return f.err
}

// emails returns what the mailer was asked to send so far.
func (f *fakeMailer) emails() []mail.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

// last returns the last email the mailer was asked to send.
func (f *fakeMailer) last(t *testing.T) mail.Message {
	t.Helper()
	sent := f.emails()
	if len(sent) == 0 {
		t.Fatal("no email was sent")
	}
	return sent[len(sent)-1]
}

// testFrontendURL is where the links in the test emails point.
const testFrontendURL = "https://studya.test"

// resetTokenIn returns the token of the reset link in m. The text version has
// the link on a line of its own.
func resetTokenIn(t *testing.T, m mail.Message) string {
	t.Helper()
	_, rest, ok := strings.Cut(m.Text, "\n"+testFrontendURL+"/reset-password?")
	if !ok {
		t.Fatalf("no link to %s/reset-password in the email:\n%s", testFrontendURL, m.Text)
	}
	query, _, _ := strings.Cut(rest, "\n")
	values, err := url.ParseQuery(query)
	if err != nil || len(values) != 1 || values.Get("token") == "" {
		t.Fatalf("the link's query %q is not token=<token> (%v)", query, err)
	}
	return values.Get("token")
}

// resetTest is a Service set up for password resets: accounts in a fakeStore,
// tokens in miniredis, emails in a fakeMailer and logs in a buffer, at every
// level (development logs Debug too). Background work runs at once, before the
// call that starts it returns.
type resetTest struct {
	svc    *Service
	users  *fakeStore
	mailer *fakeMailer
	mr     *miniredis.Miniredis
	logs   *bytes.Buffer
}

func newResetTest(t *testing.T) *resetTest {
	t.Helper()
	rdb, mr := newTestRedis(t)
	rt := &resetTest{users: newFakeStore(), mailer: &fakeMailer{}, mr: mr, logs: &bytes.Buffer{}}
	rt.svc = NewService(rt.users, newTestTokens(), NewRedisBlocklist(rdb), PasswordReset{
		Store:       NewRedisResetStore(rdb),
		Mailer:      rt.mailer,
		TTL:         30 * time.Minute,
		FrontendURL: testFrontendURL + "/", // NewService drops the slash
	}, nil, slog.New(slog.NewTextHandler(rt.logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	rt.svc.runAsync = func(work func()) { work() }
	return rt
}

// forgot asks for a reset link for email and returns the token in it.
func (rt *resetTest) forgot(t *testing.T, email string) string {
	t.Helper()
	if err := rt.svc.ForgotPassword(context.Background(), email); err != nil {
		t.Fatalf("ForgotPassword = %v, want nil", err)
	}
	return resetTokenIn(t, rt.mailer.last(t))
}

// wantLogsWith fails the test unless the logs hold each of parts.
func (rt *resetTest) wantLogsWith(t *testing.T, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(rt.logs.String(), part) {
			t.Errorf("the logs lack %q:\n%s", part, rt.logs)
		}
	}
}

// wantLogsWithout fails the test if the logs hold any of secrets.
func (rt *resetTest) wantLogsWithout(t *testing.T, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(rt.logs.String(), secret) {
			t.Errorf("the logs hold %q:\n%s", secret, rt.logs)
		}
	}
}

func TestForgotPassword(t *testing.T) {
	rt := newResetTest(t)
	s := mustRegister(t, rt.svc, "ann@example.com", "password123")

	// The email is normalized, as for signing in. resetTokenIn checks that the
	// link starts with FrontendURL.
	token := rt.forgot(t, "  Ann@Example.COM ")
	if sent := rt.mailer.emails(); len(sent) != 1 {
		t.Errorf("sent %d emails, want exactly one", len(sent))
	}
	if m := rt.mailer.last(t); m.ToEmail != "ann@example.com" || m.Subject != "Reset your Studya password" {
		t.Errorf("sent %q to %s, want the reset link to ann@example.com", m.Subject, m.ToEmail)
	}
	if userID, _, err := parseResetToken(token); userID != s.User.ID || err != nil {
		t.Errorf("token %q is not user %d's (%v)", token, s.User.ID, err)
	}
	// Redis holds the secret's hash, not the secret, for PASSWORD_RESET_TTL.
	_, secret, _ := strings.Cut(token, ".")
	key := resetKey(s.User.ID)
	if val, _ := rt.mr.Get(key); val != hashResetSecret(secret) {
		t.Errorf("%s = %q, want the secret's hash", key, val)
	}
	if ttl := rt.mr.TTL(key); ttl != 30*time.Minute {
		t.Errorf("%s expires in %v, want 30m", key, ttl)
	}
	// The log says whose link went out, and nothing a reader could reset the password with.
	rt.wantLogsWith(t, fmt.Sprintf(`msg="password reset link sent" user_id=%d`, s.User.ID))
	rt.wantLogsWithout(t, secret, "reset-password", "ann@example.com")
}

// An unknown email gets the same nil, and nothing else happens: no token, no
// email, no log line.
func TestForgotPasswordUnknownEmail(t *testing.T) {
	rt := newResetTest(t)

	if err := rt.svc.ForgotPassword(context.Background(), "nobody@example.com"); err != nil {
		t.Fatalf("ForgotPassword = %v, want nil", err)
	}
	if sent := rt.mailer.emails(); len(sent) != 0 {
		t.Errorf("sent %d emails, want none", len(sent))
	}
	if keys := rt.mr.Keys(); len(keys) != 0 {
		t.Errorf("stored %v, want nothing", keys)
	}
	if rt.logs.Len() != 0 {
		t.Errorf("logged %s, want nothing", rt.logs)
	}
}

// An account that signs in with Google only gets a link too, and adds a
// password with it.
func TestForgotPasswordGoogleOnlyAccount(t *testing.T) {
	rt := newResetTest(t)
	rt.users.addGoogleUser("ann@gmail.com")

	token := rt.forgot(t, "ann@gmail.com")
	if err := rt.svc.ResetPassword(context.Background(), token, "new password 456"); err != nil {
		t.Fatalf("ResetPassword = %v, want nil", err)
	}
	if _, err := login(rt.svc, "ann@gmail.com", "new password 456"); err != nil {
		t.Errorf("signing in with the new password: %v", err)
	}
}

// A link that cannot be sent is logged with the user id, and ForgotPassword
// still answers nil. The log holds neither the link nor the token.
func TestForgotPasswordMailFails(t *testing.T) {
	events := sentrytest.Start(t)
	rt := newResetTest(t)
	s := mustRegister(t, rt.svc, "ann@example.com", "password123")
	rt.mailer.err = errors.New("brevo answered 500 Internal Server Error")

	token := rt.forgot(t, "ann@example.com") // from the email it tried to send
	rt.wantLogsWith(t, "password reset: cannot send the link", fmt.Sprintf("user_id=%d", s.User.ID), "brevo answered 500")
	// Sentry gets it too, as a warning.
	if e := events.One(t); e.Level != "warning" || e.Tags["component"] != "email" || e.Tags["email"] != "send password reset link" {
		t.Errorf("the event: level %q, tags %v", e.Level, e.Tags)
	}
	_, secret, _ := strings.Cut(token, ".")
	rt.wantLogsWithout(t, secret, "reset-password", "ann@example.com")
}

// With Redis down there is no token, so no email goes out. That too is only
// logged.
func TestForgotPasswordWithRedisDown(t *testing.T) {
	rt := newResetTest(t)
	s := mustRegister(t, rt.svc, "ann@example.com", "password123")
	rt.mr.Close()

	if err := rt.svc.ForgotPassword(context.Background(), "ann@example.com"); err != nil {
		t.Fatalf("ForgotPassword = %v, want nil", err)
	}
	if sent := rt.mailer.emails(); len(sent) != 0 {
		t.Errorf("sent %d emails, want none", len(sent))
	}
	rt.wantLogsWith(t, "password reset: cannot send the link", fmt.Sprintf("user_id=%d", s.User.ID))
}

// slowLookup is a fakeStore whose GetUserByEmail waits until release is closed.
type slowLookup struct {
	*fakeStore
	release chan struct{}
}

func (s slowLookup) GetUserByEmail(ctx context.Context, email string) (db.User, error) {
	<-s.release
	return s.fakeStore.GetUserByEmail(ctx, email)
}

// ForgotPassword answers before the account is even looked up, so the answer
// takes as long for an unknown email as for a known one. The work goes on in a
// goroutine of its own.
func TestForgotPasswordAnswersAtOnce(t *testing.T) {
	users := slowLookup{fakeStore: newFakeStore(), release: make(chan struct{})}
	sent := make(chan struct{})
	mailer := &fakeMailer{onSend: func(context.Context) { close(sent) }}
	rdb, _ := newTestRedis(t)
	svc := NewService(users, newTestTokens(), NewRedisBlocklist(rdb), PasswordReset{
		Store: NewRedisResetStore(rdb), Mailer: mailer, TTL: time.Minute, FrontendURL: testFrontendURL,
	}, nil, testLogger)
	mustRegister(t, svc, "ann@example.com", "password123")

	answered := make(chan error, 1)
	go func() { answered <- svc.ForgotPassword(context.Background(), "ann@example.com") }()
	select {
	case err := <-answered:
		if err != nil {
			t.Fatalf("ForgotPassword = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ForgotPassword waited for the lookup")
	}

	close(users.release)
	select {
	case <-sent:
	case <-time.After(5 * time.Second):
		t.Fatal("the link was never sent")
	}
}

// The work outlives the request: its ctx keeps the request's values but is not
// cancelled with it, and it has a deadline of its own, 30 seconds away.
func TestForgotPasswordOutlivesTheRequest(t *testing.T) {
	rt := newResetTest(t)
	mustRegister(t, rt.svc, "ann@example.com", "password123")
	var ctxErr error
	var left time.Duration
	var hasDeadline bool
	rt.mailer.onSend = func(ctx context.Context) {
		ctxErr = ctx.Err()
		var deadline time.Time
		deadline, hasDeadline = ctx.Deadline()
		left = time.Until(deadline)
	}
	ctx, cancel := context.WithCancel(response.WithRequestID(context.Background(), "req-42"))
	cancel() // the response has gone out

	if err := rt.svc.ForgotPassword(ctx, "ann@example.com"); err != nil {
		t.Fatalf("ForgotPassword = %v, want nil", err)
	}
	if sent := rt.mailer.emails(); len(sent) != 1 {
		t.Fatalf("sent %d emails, want the link", len(sent))
	}
	if ctxErr != nil {
		t.Errorf("the work's ctx ended with the request's: %v", ctxErr)
	}
	if !hasDeadline || left > backgroundTimeout || left < backgroundTimeout-5*time.Second {
		t.Errorf("the work had %v left (deadline set: %v), want about %v", left, hasDeadline, backgroundTimeout)
	}
	rt.wantLogsWith(t, "request_id=req-42")
}

// A panic in background work is logged, goes to Sentry, and goes no further:
// no Recovery middleware is around it, and it would crash the server.
func TestBackgroundPanicIsLogged(t *testing.T) {
	events := sentrytest.Start(t)
	rt := newResetTest(t)
	mustRegister(t, rt.svc, "ann@example.com", "password123")
	rt.mailer.onSend = func(context.Context) { panic("mailer exploded") }

	if err := rt.svc.ForgotPassword(context.Background(), "ann@example.com"); err != nil {
		t.Fatalf("ForgotPassword = %v, want nil", err)
	}
	rt.wantLogsWith(t, "panic recovered in background job", `job="send password reset link"`, "mailer exploded")
	if e := events.One(t); e.Level != "fatal" || e.Tags["component"] != "email" || e.Message != "mailer exploded" {
		t.Errorf("the event: level %q, tags %v, message %q", e.Level, e.Tags, e.Message)
	}
}

func TestResetPassword(t *testing.T) {
	rt := newResetTest(t)
	before := mustRegister(t, rt.svc, "ann@example.com", "password123")
	token := rt.forgot(t, "ann@example.com")
	oldHash := *rt.users.rows[before.User.ID].PasswordHash

	if err := rt.svc.ResetPassword(context.Background(), token, "new password 456"); err != nil {
		t.Fatalf("ResetPassword = %v, want nil", err)
	}
	// The store has a hash of the new password, and no refresh token hash.
	u := rt.users.rows[before.User.ID]
	if ok, err := CheckPassword("new password 456", *u.PasswordHash); *u.PasswordHash == oldHash || !ok || err != nil {
		t.Errorf("password_hash is not a new hash of the new password (%v)", err)
	}
	if u.RefreshTokenHash != nil {
		t.Error("refresh_token_hash is still set")
	}
	// Every session ended: the refresh token from before is refused.
	_, err := rt.svc.Refresh(context.Background(), before.Tokens.RefreshToken)
	wantRefreshRefused(t, err)
	// The new password works, the old one no longer does.
	if _, err := login(rt.svc, "ann@example.com", "new password 456"); err != nil {
		t.Errorf("signing in with the new password: %v", err)
	}
	_, err = login(rt.svc, "ann@example.com", "password123")
	wantAppError(t, err, http.StatusUnauthorized)
	// The user hears of it.
	if m := rt.mailer.last(t); m.ToEmail != "ann@example.com" || m.Subject != "Your Studya password was changed" {
		t.Errorf("sent %q to %s, want the password changed email to ann@example.com", m.Subject, m.ToEmail)
	}
	// The link works once.
	wantResetRefused(t, rt.svc.ResetPassword(context.Background(), token, "third password 789"))

	rt.wantLogsWith(t, fmt.Sprintf(`msg="password reset" user_id=%d`, before.User.ID))
	_, secret, _ := strings.Cut(token, ".")
	rt.wantLogsWithout(t, secret, "new password 456")
}

// A second request for a link makes the first one stop working: only the
// newest link works.
func TestForgotPasswordTwice(t *testing.T) {
	rt := newResetTest(t)
	mustRegister(t, rt.svc, "ann@example.com", "password123")
	first := rt.forgot(t, "ann@example.com")
	second := rt.forgot(t, "ann@example.com")

	wantResetRefused(t, rt.svc.ResetPassword(context.Background(), first, "new password 456"))
	if err := rt.svc.ResetPassword(context.Background(), second, "new password 456"); err != nil {
		t.Errorf("the second link: %v", err)
	}
}

// Every token that does not work gets the same 400, whatever is wrong with it
// (TestParseResetToken has every malformed kind), and none uses up the real one.
func TestResetPasswordRefusesBadTokens(t *testing.T) {
	rt := newResetTest(t)
	s := mustRegister(t, rt.svc, "ann@example.com", "password123")
	token := rt.forgot(t, "ann@example.com")
	id, secret, _ := strings.Cut(token, ".")
	wrong, _ := newResetToken(s.User.ID)

	for name, bad := range map[string]string{
		"no dot":         id + secret,
		"bad base64":     id + "." + secret[1:] + "!",
		"16-byte secret": id + "." + base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
		"another user's": "999." + secret,
		"wrong secret":   wrong,
	} {
		t.Run(name, func(t *testing.T) {
			wantResetRefused(t, rt.svc.ResetPassword(context.Background(), bad, "new password 456"))
		})
	}
	if err := rt.svc.ResetPassword(context.Background(), token, "new password 456"); err != nil {
		t.Errorf("the real token after the bad ones: %v", err)
	}
}

func TestResetPasswordExpiredLink(t *testing.T) {
	rt := newResetTest(t)
	mustRegister(t, rt.svc, "ann@example.com", "password123")
	token := rt.forgot(t, "ann@example.com")
	rt.mr.FastForward(30 * time.Minute)

	err := rt.svc.ResetPassword(context.Background(), token, "new password 456")
	wantResetRefused(t, err)
	if !errors.Is(err, ErrResetTokenNotFound) {
		t.Errorf("got %v, want ErrResetTokenNotFound as the cause", err)
	}
}

func TestResetPasswordWithRedisDown(t *testing.T) {
	rt := newResetTest(t)
	mustRegister(t, rt.svc, "ann@example.com", "password123")
	token := rt.forgot(t, "ann@example.com")
	rt.mr.Close()

	wantServiceUnavailable(t, rt.svc.ResetPassword(context.Background(), token, "new password 456"))
}

// An account deleted after the link went out gets the same 400, and no email.
func TestResetPasswordAccountGone(t *testing.T) {
	rt := newResetTest(t)
	s := mustRegister(t, rt.svc, "ann@example.com", "password123")
	token := rt.forgot(t, "ann@example.com")
	delete(rt.users.rows, s.User.ID)

	err := rt.svc.ResetPassword(context.Background(), token, "new password 456")
	wantResetRefused(t, err)
	if !errors.Is(err, errUserGone) {
		t.Errorf("got %v, want errUserGone as the cause", err)
	}
	if sent := rt.mailer.emails(); len(sent) != 1 {
		t.Errorf("sent %d emails, want only the link", len(sent))
	}
}

// A "password changed" email that cannot go out is only logged: the password
// is changed all the same.
func TestResetPasswordMailFails(t *testing.T) {
	events := sentrytest.Start(t)
	rt := newResetTest(t)
	s := mustRegister(t, rt.svc, "ann@example.com", "password123")
	token := rt.forgot(t, "ann@example.com")
	rt.mailer.err = errors.New("brevo answered 500 Internal Server Error")

	if err := rt.svc.ResetPassword(context.Background(), token, "new password 456"); err != nil {
		t.Fatalf("ResetPassword = %v, want nil", err)
	}
	if _, err := login(rt.svc, "ann@example.com", "new password 456"); err != nil {
		t.Errorf("signing in with the new password: %v", err)
	}
	rt.wantLogsWith(t, "cannot send the password changed email", fmt.Sprintf("user_id=%d", s.User.ID))
	if e := events.One(t); e.Level != "warning" || e.Tags["email"] != "send password changed email" {
		t.Errorf("the event: level %q, tags %v", e.Level, e.Tags)
	}
}
