package server_test

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/workspace"
)

// The security checks of day 14 that need the whole app: the real router,
// Redis, the storage. The checks of single parts are next to their code:
// the same answer to every failed login (auth's
// TestLoginFailuresAllGetTheSameAnswer), the refresh rotation and its reuse
// (TestRefreshRotatesTheToken, TestRefreshDetectsReuse), the reset tokens
// (auth/reset_test.go), an invite for another email (the isolation matrix),
// and no secret in any answer (the isolation matrix's last check).

// createWorkspace creates a workspace through the router, as the user of
// token, and returns its id.
func createWorkspace(t *testing.T, srv *servertest.Server, token string) int64 {
	t.Helper()
	res := testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/workspaces", token, `{"name":"Biology"}`), http.StatusCreated)
	return testutil.Data[workspace.WorkspaceResponse](t, res).ID
}

// After a logout, the access token of the session is refused by every
// route: it is on the blocklist, though it has not expired.
func TestLogoutRevokesTheAccessToken(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	u, _ := srv.User(t, testutil.WithPassword("correct horse"))
	token := srv.Login(t, u.Email, "correct horse")
	testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, "/api/v1/auth/me", token, nil))

	testutil.MustOK(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/auth/logout", token, nil))
	for _, path := range []string{"/api/v1/auth/me", "/api/v1/workspaces", "/api/v1/settings/profile"} {
		testutil.MustFail(t, testutil.Do(t, srv, http.MethodGet, path, token, nil), http.StatusUnauthorized, "Token has been revoked")
	}
	// A new login works: the logout ended that session only.
	testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, "/api/v1/auth/me", srv.Login(t, u.Email, "correct horse"), nil))
}

// refresh sends a refresh token in the body, as a client without cookies
// does.
func refresh(t *testing.T, srv *servertest.Server, refreshToken string) testutil.Result {
	t.Helper()
	return testutil.Do(t, srv, http.MethodPost, "/api/v1/auth/refresh", "", auth.RefreshRequest{RefreshToken: refreshToken})
}

// A refresh gives a new pair of tokens, and the refresh token it used stops
// working. Using that one again counts as theft: the answer is 401, and the
// session ends, so the newest refresh token stops working too. A user has
// one session (users.refresh_token_hash), so this signs them out on every
// device. The access tokens already given keep working until they expire
// (JWT_ACCESS_TTL): only a logout puts one on the blocklist.
func TestRefreshReuseEndsTheSession(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	u, _ := srv.User(t, testutil.WithPassword("correct horse"))
	res := testutil.MustOK(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/auth/login", "",
		auth.LoginRequest{Email: u.Email, Password: "correct horse"}))
	first := testutil.Data[auth.AuthResponse](t, res).Tokens

	second := testutil.Data[auth.AuthResponse](t, testutil.MustOK(t, refresh(t, srv, first.RefreshToken))).Tokens
	if second.RefreshToken == first.RefreshToken || second.AccessToken == first.AccessToken {
		t.Fatal("the refresh gave the same tokens back")
	}
	testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, "/api/v1/auth/me", second.AccessToken, nil))

	// A thief uses a copy of the first refresh token.
	testutil.MustFail(t, refresh(t, srv, first.RefreshToken), http.StatusUnauthorized, "Invalid or expired refresh token")
	testutil.MustFail(t, refresh(t, srv, second.RefreshToken), http.StatusUnauthorized, "Invalid or expired refresh token")
	testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, "/api/v1/auth/me", second.AccessToken, nil))

	// Signing in again starts a new session.
	testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, "/api/v1/auth/me", srv.Login(t, u.Email, "correct horse"), nil))
}

// With Redis down, the blocklist cannot say whether a token was revoked, so
// a signed-in route answers 503 rather than let the token in (it fails
// closed). The rate limits cannot count either, and they let requests
// through (they fail open): signing in still works, as it needs only the
// database.
func TestRedisDown(t *testing.T) {
	srv := servertest.New(t, servertest.Options{RateLimit: true})
	u, token := srv.User(t, testutil.WithPassword("correct horse"))
	srv.Redis.Close()

	for _, path := range []string{"/api/v1/auth/me", "/api/v1/workspaces"} {
		testutil.MustFail(t, testutil.Do(t, srv, http.MethodGet, path, token, nil), http.StatusServiceUnavailable, "Service temporarily unavailable")
	}
	res := testutil.MustOK(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/auth/login", "",
		auth.LoginRequest{Email: u.Email, Password: "correct horse"}))
	if got := testutil.Data[auth.AuthResponse](t, res); got.User.ID != u.ID || got.Tokens.AccessToken == "" {
		t.Errorf("the login with Redis down: %+v, want the user's tokens", got)
	}
}

// filesUnder lists every file below root, as paths relative to it.
func filesUnder(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		files = append(files, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// The upload route judges a file by its bytes, not its name: a program
// named .pdf is 415. A file one byte over the limit is 413. Neither leaves
// a file in the storage. A name with "../" in it keeps only its last part,
// and the file goes inside the workspace's folder, under a name of the
// server's choosing.
func TestUploadsThroughTheRouter(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoProcessor: true}) // MAX_UPLOAD_MB is 1
	_, token := srv.User(t)
	ws := createWorkspace(t, srv, token)
	root := srv.Files.Root()

	program := "MZ\x90\x00\x03\x00\x00\x00\x04\x00\x00\x00\xff\xff\x00\x00" + strings.Repeat("\x00", 200) // a Windows program
	testutil.MustFail(t, srv.Upload(t, token, ws, "report.pdf", program),
		http.StatusUnsupportedMediaType, "Unsupported file type. Allowed: PDF, PNG, JPG, WEBP, TXT, MD")
	testutil.MustFail(t, srv.Upload(t, token, ws, "big.txt", strings.Repeat("a", 1<<20+1)),
		http.StatusRequestEntityTooLarge, "File is too large (max 1 MB)")
	if files := filesUnder(t, root); len(files) != 0 {
		t.Fatalf("after the refused uploads, the storage holds %v, want nothing", files)
	}

	// Go's form parser already drops a path with "/" (multipart's FileName
	// calls filepath.Base). On Linux that keeps a Windows path with "\"
	// whole, and only the resource package's cleanName cuts it.
	for _, name := range []string{"../../etc/passwd.txt", `..\..\etc\passwd.txt`} {
		res := testutil.MustStatus(t, srv.Upload(t, token, ws, name, "root:x:0:0"), http.StatusCreated)
		if got := testutil.Data[resource.ResourceResponse](t, res); got.OriginalName != "passwd.txt" {
			t.Errorf("the upload %q is named %q, want passwd.txt", name, got.OriginalName)
		}
	}
	files := filesUnder(t, root)
	if len(files) != 2 {
		t.Errorf("the storage holds %v, want the 2 uploads", files)
	}
	for _, file := range files {
		if !strings.HasPrefix(file, strconv.FormatInt(ws, 10)+"/") || strings.Count(file, "/") != 1 || !strings.HasSuffix(file, ".txt") ||
			strings.Contains(file, "passwd") {
			t.Errorf("the storage holds %q, want <workspace id>/<the server's name>.txt", file)
		}
	}
	for _, outside := range []string{filepath.Join(root, "..", "etc"), filepath.Join(root, "etc")} {
		if _, err := os.Stat(outside); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists: %v", outside, err)
		}
	}
}

// An error answer carries the security headers and the CORS headers too: a
// 401 and a 429 as much as a success, so that the browser shows the
// frontend the real error, and stays strict with it.
func TestErrorsCarrySecurityHeadersAndCORS(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true, RateLimit: true})
	send := func(method, path, body string) testutil.Result {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Origin", servertest.Origin)
		req.Header.Set("Content-Type", "application/json")
		return testutil.Send(t, srv, req)
	}
	unauthorized := send(http.MethodGet, "/api/v1/auth/me", "")
	var limited testutil.Result
	for range 6 { // the login limit allows 5 a minute
		limited = send(http.MethodPost, "/api/v1/auth/login", `{}`)
	}
	for _, tt := range []struct {
		res    testutil.Result
		status int
	}{{unauthorized, http.StatusUnauthorized}, {limited, http.StatusTooManyRequests}} {
		if tt.res.Status != tt.status {
			t.Errorf("%v; want %d", tt.res, tt.status)
			continue
		}
		for header, want := range map[string]string{
			"X-Content-Type-Options":            "nosniff",
			"X-Frame-Options":                   "DENY",
			"Referrer-Policy":                   "no-referrer",
			"Content-Security-Policy":           "default-src 'none'; frame-ancestors 'none'",
			"Cross-Origin-Opener-Policy":        "same-origin",
			"Cross-Origin-Resource-Policy":      "same-site",
			"X-Permitted-Cross-Domain-Policies": "none",
			"Access-Control-Allow-Origin":       servertest.Origin,
			"Access-Control-Allow-Credentials":  "true",
		} {
			if got := tt.res.Header.Get(header); got != want {
				t.Errorf("the %d: %s is %q, want %q", tt.status, header, got, want)
			}
		}
	}
	if limited.Header.Get("Retry-After") == "" {
		t.Errorf("the 429 has no Retry-After: %v", limited.Header)
	}
}
