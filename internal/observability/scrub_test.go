package observability

import (
	"reflect"
	"testing"

	"github.com/getsentry/sentry-go"
)

// A JWT as the app makes them: header, claims and signature, base64url.
const testJWT = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiI0MiIsImV4cCI6MTc5ODcwMDAwMH0.c2lnbmF0dXJlLW9mLXRoZS10b2tlbg"

func TestScrub(t *testing.T) {
	event := &sentry.Event{
		Message: "login of ana@example.com with " + testJWT,
		Request: &sentry.Request{
			URL:         "https://api.studya.app/api/v1/users/ana@example.com?token=secret",
			Method:      "POST",
			Data:        `{"password":"hunter2"}`,
			QueryString: "token=secret&ticket=abc",
			Cookies:     "refresh_token=xyz",
			Headers: map[string]string{
				"Authorization":   "Bearer " + testJWT,
				"Cookie":          "refresh_token=xyz",
				"Set-Cookie":      "refresh_token=xyz",
				"X-Forwarded-For": "203.0.113.7",
				"X-Real-Ip":       "203.0.113.7",
				"Forwarded":       "for=203.0.113.7",
				// The page the request came from: a reset link holds its token.
				"Referer":      "https://studya.app/reset-password?token=12.secret",
				"Content-Type": "application/json",
				"User-Agent":   "Mozilla/5.0",
			},
			Env: map[string]string{"REMOTE_ADDR": "203.0.113.7", "REMOTE_PORT": "5000"},
		},
		User: sentry.User{ID: "42", Email: "ana@example.com", IPAddress: "203.0.113.7", Username: "ana", Name: "Ana"},
		Exception: []sentry.Exception{
			{Type: "*pgconn.PgError", Value: `duplicate key: Key (lower(email))=(aytən@example.com) already exists`},
			{Type: "*fmt.wrapError", Value: "create user: dial tcp 127.0.0.1:5432: connection refused"},
		},
		Breadcrumbs: []*sentry.Breadcrumb{{Message: "sent to ana@example.com"}, nil},
	}

	got := Scrub(event, nil)

	want := &sentry.Event{
		Message: "login of [email] with [token]",
		Request: &sentry.Request{
			URL:     "https://api.studya.app/api/v1/users/[email]",
			Method:  "POST",
			Headers: map[string]string{"Content-Type": "application/json", "User-Agent": "Mozilla/5.0"},
		},
		User: sentry.User{ID: "42"},
		Exception: []sentry.Exception{
			{Type: "*pgconn.PgError", Value: `duplicate key: Key (lower(email))=([email]) already exists`},
			// An IP address is no JWT: three numbers and dots stay.
			{Type: "*fmt.wrapError", Value: "create user: dial tcp 127.0.0.1:5432: connection refused"},
		},
		Breadcrumbs: []*sentry.Breadcrumb{{Message: "sent to [email]"}, nil},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Scrub =\n%+v\nwant\n%+v", got, want)
	}
	if got != event {
		t.Error("Scrub returned another event: BeforeSend must hand on the one it got")
	}
}

// An event without a request, or no event, is fine too.
func TestScrubWithoutRequest(t *testing.T) {
	if Scrub(nil, nil) != nil {
		t.Error("Scrub(nil) is not nil")
	}
	e := Scrub(&sentry.Event{Message: "plain", User: sentry.User{Email: "ana@example.com"}}, nil)
	if e.Message != "plain" || e.Request != nil || !e.User.IsEmpty() {
		t.Errorf("Scrub = %+v", e)
	}
}

func TestScrubText(t *testing.T) {
	tests := []struct{ in, want string }{
		{"", ""},
		{"ana@example.com", "[email]"},
		{"<Ana.Visitor+tag@mail.example.co.uk>", "<[email]>"},
		{"aytən@nümunə.az wrote", "[email] wrote"},
		{"two: a@x.io, b@y.io", "two: [email], [email]"},
		{"Bearer " + testJWT + " is old", "Bearer [token] is old"},
		// A JWT whose signature is empty (alg "none") is a JWT too.
		{"eyJhbGciOiJub25lIn0.eyJzdWIiOiI0MiJ9.", "[token]"},
		// What is no email and no JWT stays.
		{"no at sign here", "no at sign here"},
		{"user@localhost", "user@localhost"},
		{"v1.2.3 and 127.0.0.1", "v1.2.3 and 127.0.0.1"},
		{"/api/v1/quizzes/42", "/api/v1/quizzes/42"},
	}
	for _, tt := range tests {
		if got := scrubText(tt.in); got != tt.want {
			t.Errorf("scrubText(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
