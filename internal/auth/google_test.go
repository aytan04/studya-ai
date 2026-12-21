package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
)

const (
	testGoogleClientID    = "studya-test.apps.googleusercontent.com"
	testGoogleAccessToken = "ya29.a0-test-access-token"
)

// Google's answers for testGoogleAccessToken, made for testGoogleClientID.
// tokeninfo sends every value as a string, as Google does.
const (
	validTokenInfo = `{"azp":"studya-test.apps.googleusercontent.com","aud":"studya-test.apps.googleusercontent.com",` +
		`"sub":"1234567890","scope":"openid https://www.googleapis.com/auth/userinfo.email","exp":"1766338800",` +
		`"expires_in":"3599","email":"ann@gmail.com","email_verified":"true","access_type":"online"}`
	validUserInfo = `{"sub":"1234567890","name":"Ann Lee","given_name":"Ann","family_name":"Lee",` +
		`"picture":"https://lh3.googleusercontent.com/a/photo","email":"ann@gmail.com","email_verified":true}`
)

// replaced is s with old replaced by new. It panics if s has no old, so that a
// test never checks the valid answer while it means to check another.
func replaced(s, old, new string) string {
	if !strings.Contains(s, old) {
		panic(fmt.Sprintf("%q is not in %s", old, s))
	}
	return strings.Replace(s, old, new, 1)
}

// googleAnswer is what the fake Google answers at one endpoint.
type googleAnswer struct {
	status int
	body   string
}

func ok(body string) googleAnswer { return googleAnswer{http.StatusOK, body} }

var tokenInfoOK, userInfoOK = ok(validTokenInfo), ok(validUserInfo)

// googleRequests is what the fake Google was asked.
type googleRequests struct {
	mu        sync.Mutex
	tokenInfo []string // the access_token of each tokeninfo request
	userInfo  []string // the Authorization header of each userinfo request
}

func (g *googleRequests) get() (tokenInfo, userInfo []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.tokenInfo), slices.Clone(g.userInfo)
}

// newFakeGoogle returns an HTTPGoogleVerifier for testGoogleClientID that asks
// a fake Google, which gives these answers, and what that Google was asked.
func newFakeGoogle(t *testing.T, tokenInfo, userInfo googleAnswer) (*HTTPGoogleVerifier, *googleRequests) {
	t.Helper()
	got := &googleRequests{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := tokenInfo
		got.mu.Lock()
		if r.URL.Path == "/userinfo" {
			got.userInfo = append(got.userInfo, r.Header.Get("Authorization"))
			answer = userInfo
		} else {
			got.tokenInfo = append(got.tokenInfo, r.URL.Query().Get("access_token"))
		}
		got.mu.Unlock()
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body)
	}))
	t.Cleanup(srv.Close)
	v := NewHTTPGoogleVerifier(testGoogleClientID)
	v.tokenInfoURL = srv.URL + "/tokeninfo"
	v.userInfoURL = srv.URL + "/userinfo"
	return v, got
}

// wantGoogleError fails the test unless err wraps want, and not the other
// sentinel, and unless it keeps the access token out.
func wantGoogleError(t *testing.T, err, want error) {
	t.Helper()
	other := ErrGoogleUnavailable
	if want == ErrGoogleUnavailable {
		other = ErrInvalidGoogleToken
	}
	if !errors.Is(err, want) || errors.Is(err, other) {
		t.Errorf("Verify = %v, want %v", err, want)
	}
	if err != nil && strings.Contains(err.Error(), testGoogleAccessToken) {
		t.Errorf("the error holds the access token: %v", err)
	}
}

func TestNewHTTPGoogleVerifier(t *testing.T) {
	v := NewHTTPGoogleVerifier(testGoogleClientID)
	if v.clientID != testGoogleClientID || v.tokenInfoURL != "https://oauth2.googleapis.com/tokeninfo" ||
		v.userInfoURL != "https://www.googleapis.com/oauth2/v3/userinfo" {
		t.Errorf("checks for %q at %s and %s", v.clientID, v.tokenInfoURL, v.userInfoURL)
	}
	if v.client.Timeout != 10*time.Second {
		t.Errorf("client timeout = %v, want 10s", v.client.Timeout)
	}
}

func TestGoogleVerify(t *testing.T) {
	v, got := newFakeGoogle(t, tokenInfoOK, userInfoOK)

	user, err := v.Verify(context.Background(), testGoogleAccessToken)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if want := (GoogleUser{Sub: "1234567890", Email: "ann@gmail.com", Name: "Ann Lee", EmailVerified: true}); user != want {
		t.Errorf("Verify = %+v, want %+v", user, want)
	}
	// tokeninfo gets the token in the query, userinfo as a bearer token.
	tokenInfo, userInfo := got.get()
	if !slices.Equal(tokenInfo, []string{testGoogleAccessToken}) || !slices.Equal(userInfo, []string{"Bearer " + testGoogleAccessToken}) {
		t.Errorf("Google got access_token %q at tokeninfo and Authorization %q at userinfo", tokenInfo, userInfo)
	}
}

// Answers that differ from the valid ones in ways Google may send them.
func TestGoogleVerifyAccepts(t *testing.T) {
	for name, tt := range map[string]struct{ tokenInfo, userInfo string }{
		"azp when aud is empty": {replaced(validTokenInfo, `"aud":"studya-test.apps.googleusercontent.com"`, `"aud":""`), validUserInfo},
		"azp without aud":       {replaced(validTokenInfo, `"aud":"studya-test.apps.googleusercontent.com",`, ``), validUserInfo},
		"expires_in as number":  {replaced(validTokenInfo, `"expires_in":"3599"`, `"expires_in":3599`), validUserInfo},
	} {
		t.Run(name, func(t *testing.T) {
			v, _ := newFakeGoogle(t, ok(tt.tokenInfo), ok(tt.userInfo))
			if user, err := v.Verify(context.Background(), testGoogleAccessToken); user.Sub != "1234567890" || err != nil {
				t.Errorf("Verify = %+v, %v; want Ann's account", user, err)
			}
		})
	}
}

// Tokens that sign no one in: ErrInvalidGoogleToken.
func TestGoogleVerifyRefuses(t *testing.T) {
	otherApp := replaced(validTokenInfo, `"aud":"studya-test.apps.googleusercontent.com"`, `"aud":"other-app.apps.googleusercontent.com"`)
	for name, tt := range map[string]struct{ tokenInfo, userInfo googleAnswer }{
		"refused by tokeninfo": {googleAnswer{http.StatusBadRequest, `{"error":"invalid_token","error_description":"Invalid Value"}`}, userInfoOK},
		"another app's":        {ok(otherApp), userInfoOK},
		"another app's, by azp": {ok(replaced(replaced(validTokenInfo,
			`"aud":"studya-test.apps.googleusercontent.com"`, `"aud":""`),
			`"azp":"studya-test.apps.googleusercontent.com"`, `"azp":"other-app.apps.googleusercontent.com"`)), userInfoOK},
		"expired":             {ok(replaced(validTokenInfo, `"expires_in":"3599"`, `"expires_in":"0"`)), userInfoOK},
		"no expires_in":       {ok(replaced(validTokenInfo, `"expires_in":"3599",`, ``)), userInfoOK},
		"refused by userinfo": {tokenInfoOK, googleAnswer{http.StatusUnauthorized, `{"error":"invalid_request"}`}},
		"another account's":   {tokenInfoOK, ok(replaced(validUserInfo, `"sub":"1234567890"`, `"sub":"999"`))},
		"no email":            {tokenInfoOK, ok(replaced(validUserInfo, `,"email":"ann@gmail.com"`, ``))},
	} {
		t.Run(name, func(t *testing.T) {
			v, _ := newFakeGoogle(t, tt.tokenInfo, tt.userInfo)
			_, err := v.Verify(context.Background(), testGoogleAccessToken)
			wantGoogleError(t, err, ErrInvalidGoogleToken)
		})
	}

	// A token made for another app is not even shown to userinfo.
	v, got := newFakeGoogle(t, ok(otherApp), userInfoOK)
	_, _ = v.Verify(context.Background(), testGoogleAccessToken)
	if _, userInfo := got.get(); len(userInfo) != 0 {
		t.Error("asked userinfo about another app's token")
	}
}

// email_verified is true only when Google says true, as a boolean or a string.
func TestGoogleEmailVerified(t *testing.T) {
	for value, want := range map[string]bool{
		`true`: true, `"true"`: true,
		`false`: false, `"false"`: false, `"yes"`: false, `1`: false, `null`: false,
	} {
		v, _ := newFakeGoogle(t, tokenInfoOK, ok(replaced(validUserInfo, `"email_verified":true`, `"email_verified":`+value)))
		if user, err := v.Verify(context.Background(), testGoogleAccessToken); user.EmailVerified != want || err != nil {
			t.Errorf("email_verified %s: got %v, %v; want %v", value, user.EmailVerified, err, want)
		}
	}
	v, _ := newFakeGoogle(t, tokenInfoOK, ok(replaced(validUserInfo, `,"email_verified":true`, ``)))
	if user, err := v.Verify(context.Background(), testGoogleAccessToken); user.EmailVerified || err != nil {
		t.Errorf("without email_verified: got %v, %v; want false", user.EmailVerified, err)
	}
}

// When Google cannot say, the answer is ErrGoogleUnavailable, not
// ErrInvalidGoogleToken: the token may well be fine.
func TestGoogleUnavailable(t *testing.T) {
	for name, tt := range map[string]struct{ tokenInfo, userInfo googleAnswer }{
		"tokeninfo fails":       {googleAnswer{http.StatusInternalServerError, ``}, userInfoOK},
		"tokeninfo is down":     {googleAnswer{http.StatusServiceUnavailable, `<html>Unavailable</html>`}, userInfoOK},
		"tokeninfo rate limits": {googleAnswer{http.StatusTooManyRequests, ``}, userInfoOK},
		"tokeninfo is not JSON": {ok(`<html>Error</html>`), userInfoOK},
		"userinfo fails":        {tokenInfoOK, googleAnswer{http.StatusBadGateway, ``}},
	} {
		t.Run(name, func(t *testing.T) {
			v, _ := newFakeGoogle(t, tt.tokenInfo, tt.userInfo)
			_, err := v.Verify(context.Background(), testGoogleAccessToken)
			wantGoogleError(t, err, ErrGoogleUnavailable)
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// No answer at all. The client's error, a *url.Error, quotes tokeninfo's URL,
// which holds the token: Verify's error must not.
func TestGoogleUnreachable(t *testing.T) {
	v := NewHTTPGoogleVerifier(testGoogleClientID)
	v.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: connection refused")
	})}

	_, err := v.Verify(context.Background(), testGoogleAccessToken)
	wantGoogleError(t, err, ErrGoogleUnavailable)
}

// Without GOOGLE_CLIENT_ID no token could pass, so Google is not even asked,
// and the user is not told their token is wrong.
func TestGoogleVerifyWithoutClientID(t *testing.T) {
	v, got := newFakeGoogle(t, tokenInfoOK, userInfoOK)
	v.clientID = ""

	_, err := v.Verify(context.Background(), testGoogleAccessToken)
	wantGoogleError(t, err, ErrGoogleUnavailable)
	if tokenInfo, userInfo := got.get(); len(tokenInfo)+len(userInfo) != 0 {
		t.Errorf("asked Google %d times", len(tokenInfo)+len(userInfo))
	}
}

// fakeVerifier answers Verify with user and err, whatever the token.
type fakeVerifier struct {
	user GoogleUser
	err  error
}

func (f fakeVerifier) Verify(context.Context, string) (GoogleUser, error) { return f.user, f.err }

// annOnGoogle is a Google account whose email Google has verified.
var annOnGoogle = GoogleUser{Sub: "google-sub-ann", Email: "ann@gmail.com", Name: "Ann Lee", EmailVerified: true}

// loginWithGoogle signs in with Google on users, where Verify answers for g.
func loginWithGoogle(t *testing.T, users UserStore, g GoogleUser) (AuthResponse, error) {
	t.Helper()
	blocklist, _ := newTestBlocklist(t)
	svc := NewService(users, newTestTokens(), blocklist, PasswordReset{}, fakeVerifier{user: g}, testLogger)
	return svc.LoginWithGoogle(context.Background(), "a google access token")
}

// A Google account seen for the first time gets an account here, with Google's
// name and the email in lower case, as every email is stored.
func TestLoginWithGoogleCreatesAnAccount(t *testing.T) {
	users := newFakeStore()
	g := annOnGoogle
	g.Email = "Ann@Gmail.com"

	resp, err := loginWithGoogle(t, users, g)
	if err != nil {
		t.Fatalf("LoginWithGoogle: %v", err)
	}
	u, err := users.GetUserByGoogleID(context.Background(), g.Sub)
	if err != nil {
		t.Fatalf("no account has the Google id: %v", err)
	}
	if u.ID != resp.User.ID || u.Email != "ann@gmail.com" || u.Name != "Ann Lee" || u.PasswordHash != nil {
		t.Errorf("made %+v, want Ann's Google account, signed in", u)
	}
	wantStoredRefreshToken(t, users, u.ID, resp.Tokens.RefreshToken)
}

// Without a name from Google, a new account is named after its email.
func TestLoginWithGoogleNamesTheAccountAfterTheEmail(t *testing.T) {
	g := annOnGoogle
	g.Name = " "

	if resp, err := loginWithGoogle(t, newFakeStore(), g); resp.User.Name != "ann" || err != nil {
		t.Errorf("got name %q, %v; want \"ann\"", resp.User.Name, err)
	}
}

// The next sign-in finds the account by its Google id, whatever the Google
// account's email is by then.
func TestLoginWithGoogleFindsTheAccount(t *testing.T) {
	users := newFakeStore()
	first, err := loginWithGoogle(t, users, annOnGoogle)
	if err != nil {
		t.Fatalf("LoginWithGoogle: %v", err)
	}
	moved := annOnGoogle
	moved.Email = "ann.lee@example.com"

	again, err := loginWithGoogle(t, users, moved)
	if err != nil || again.User.ID != first.User.ID {
		t.Errorf("second sign-in: user %d, %v; want user %d", again.User.ID, err, first.User.ID)
	}
	if len(users.rows) != 1 {
		t.Errorf("%d accounts, want 1", len(users.rows))
	}
}

// An account with the same email that has no Google account yet gets this one.
func TestLoginWithGoogleLinksTheAccountWithTheEmail(t *testing.T) {
	users := newFakeStore()
	blocklist, _ := newTestBlocklist(t)
	registered := mustRegister(t, NewService(users, newTestTokens(), blocklist, PasswordReset{}, nil, testLogger), "ann@gmail.com", "password123")

	resp, err := loginWithGoogle(t, users, annOnGoogle)
	if err != nil || resp.User.ID != registered.User.ID {
		t.Fatalf("got user %d, %v; want user %d", resp.User.ID, err, registered.User.ID)
	}
	if u := users.rows[registered.User.ID]; u.GoogleID == nil || *u.GoogleID != annOnGoogle.Sub {
		t.Errorf("google_id = %v, want %q", u.GoogleID, annOnGoogle.Sub)
	}
	wantStoredRefreshToken(t, users, registered.User.ID, resp.Tokens.RefreshToken)
}

// An account linked to another Google account is not taken over by this one.
func TestLoginWithGoogleRefusesAnotherGoogleAccount(t *testing.T) {
	users := newFakeStore()
	users.addGoogleUser("ann@gmail.com") // linked to "google-ann@gmail.com"

	_, err := loginWithGoogle(t, users, annOnGoogle)
	if got := wantAppError(t, err, http.StatusConflict).Message; got != "This email is linked to another Google account" {
		t.Errorf("got message %q", got)
	}
	if u, _ := users.GetUserByEmail(context.Background(), "ann@gmail.com"); *u.GoogleID != "google-ann@gmail.com" {
		t.Errorf("google_id became %q", *u.GoogleID)
	}
}

// What Verify refuses, or an email Google has not verified, signs no one in,
// and neither creates nor links an account.
func TestLoginWithGoogleRefusals(t *testing.T) {
	unverified := annOnGoogle
	unverified.EmailVerified = false
	for name, tt := range map[string]struct {
		verifier fakeVerifier
		status   int
		message  string
	}{
		"invalid token":    {fakeVerifier{err: fmt.Errorf("%w: expired", ErrInvalidGoogleToken)}, http.StatusUnauthorized, "Invalid Google token"},
		"google is down":   {fakeVerifier{err: fmt.Errorf("%w: tokeninfo answered 503", ErrGoogleUnavailable)}, http.StatusBadGateway, "Google sign-in is unavailable, try again later"},
		"unverified email": {fakeVerifier{user: unverified}, http.StatusUnauthorized, "Google email is not verified"},
	} {
		t.Run(name, func(t *testing.T) {
			users := newFakeStore()
			blocklist, _ := newTestBlocklist(t)
			svc := NewService(users, newTestTokens(), blocklist, PasswordReset{}, tt.verifier, testLogger)
			registered := mustRegister(t, svc, "ann@gmail.com", "password123")

			_, err := svc.LoginWithGoogle(context.Background(), "a google access token")
			if got := wantAppError(t, err, tt.status).Message; got != tt.message {
				t.Errorf("got message %q, want %q", got, tt.message)
			}
			if len(users.rows) != 1 || users.rows[registered.User.ID].GoogleID != nil {
				t.Errorf("an account was created or linked: %d accounts", len(users.rows))
			}
		})
	}
}

// signUpRace is a store where another request acts just before
// CreateGoogleUser runs: between googleAccount's lookups and its insert.
type signUpRace struct {
	UserStore
	before func()
}

func (s signUpRace) CreateGoogleUser(ctx context.Context, arg db.CreateGoogleUserParams) (db.User, error) {
	s.before()
	return s.UserStore.CreateGoogleUser(ctx, arg)
}

// Two requests at once: CreateGoogleUser refuses this one as a duplicate, and
// it goes on with the account the other one made.
func TestLoginWithGoogleSignUpRace(t *testing.T) {
	for name, other := range map[string]func(*fakeStore){
		"the same sign-in twice": func(users *fakeStore) {
			_, _ = users.CreateGoogleUser(context.Background(), db.CreateGoogleUserParams{Email: "ann@gmail.com", Name: "Ann Lee", GoogleID: annOnGoogle.Sub})
		},
		"a sign-up with a password": func(users *fakeStore) {
			hash := "a password hash"
			_, _ = users.CreateUser(context.Background(), db.CreateUserParams{Email: "ann@gmail.com", Name: "Ann", PasswordHash: &hash})
		},
	} {
		t.Run(name, func(t *testing.T) {
			users := newFakeStore()
			racing := signUpRace{UserStore: users, before: func() { other(users) }}

			resp, err := loginWithGoogle(t, racing, annOnGoogle)
			if err != nil {
				t.Fatalf("LoginWithGoogle: %v", err)
			}
			if u := users.rows[resp.User.ID]; len(users.rows) != 1 || u.GoogleID == nil || *u.GoogleID != annOnGoogle.Sub {
				t.Errorf("%d accounts, signed in to %+v; want the other request's, with the Google id", len(users.rows), u)
			}
		})
	}
}

// duplicateGoogleID is a store where every new Google account is a duplicate,
// though no account has its email: the duplicate is the Google id, which an
// account with another email got in the meantime.
type duplicateGoogleID struct {
	*fakeStore
	emailLookups int
}

func (s *duplicateGoogleID) GetUserByEmail(context.Context, string) (db.User, error) {
	s.emailLookups++
	return db.User{}, pgx.ErrNoRows
}

func (s *duplicateGoogleID) CreateGoogleUser(context.Context, db.CreateGoogleUserParams) (db.User, error) {
	return db.User{}, &pgconn.PgError{Code: "23505", ConstraintName: "users_google_id_key"}
}

// After a duplicate, the email is looked up once more, and only once. When
// that finds nothing either, the sign-in fails with 500, not with the 404 that
// pgx.ErrNoRows would make it.
func TestLoginWithGoogleRetriesOnce(t *testing.T) {
	users := &duplicateGoogleID{fakeStore: newFakeStore()}

	_, err := loginWithGoogle(t, users, annOnGoogle)
	if got := response.FromError(err).Status; got != http.StatusInternalServerError {
		t.Errorf("got status %d (%v), want 500", got, err)
	}
	if users.emailLookups != 2 {
		t.Errorf("looked the email up %d times, want 2", users.emailLookups)
	}
}
