package mail

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/config"
)

// testBrevoConfig is what the BrevoSenders in these tests are built from.
var testBrevoConfig = &config.Config{
	BrevoAPIKey:   "xkeysib-test-key",
	MailFromEmail: "noreply@studya.test",
	MailFromName:  "Studya",
}

var testMessage = Message{
	ToEmail: "ayten@example.com",
	ToName:  "Ayten",
	Subject: "Reset your Studya password",
	HTML:    "<p>Hi Ayten</p>",
	Text:    "Hi Ayten",
}

// brevoRequest is a request as the fake Brevo got it.
type brevoRequest struct {
	method, path string
	header       http.Header
	body         []byte
}

// newFakeBrevo starts a server that plays Brevo: it answers every request with
// status and answer, and passes the request it got to the returned channel. The
// returned BrevoSender sends to it.
func newFakeBrevo(t *testing.T, status int, answer string) (*BrevoSender, <-chan brevoRequest) {
	t.Helper()
	got := make(chan brevoRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case got <- brevoRequest{method: r.Method, path: r.URL.Path, header: r.Header.Clone(), body: body}:
		default:
			t.Error("Brevo got more than one request")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	s := NewBrevoSender(testBrevoConfig)
	s.baseURL = srv.URL + "/v3"
	return s, got
}

// wantNoKey fails the test if err holds the API key.
func wantNoKey(t *testing.T, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), testBrevoConfig.BrevoAPIKey) {
		t.Errorf("error holds the API key: %v", err)
	}
}

func TestBrevoSend(t *testing.T) {
	s, got := newFakeBrevo(t, http.StatusCreated, `{"messageId":"<202612211200.1@smtp-relay.mailin.fr>"}`)
	if err := s.Send(context.Background(), testMessage); err != nil {
		t.Fatalf("Send = %v, want nil", err)
	}

	req := <-got
	if req.method != http.MethodPost || req.path != "/v3/smtp/email" {
		t.Errorf("got %s %s, want POST /v3/smtp/email", req.method, req.path)
	}
	for name, want := range map[string]string{
		"api-key":      testBrevoConfig.BrevoAPIKey,
		"Content-Type": "application/json",
		"Accept":       "application/json",
	} {
		if v := req.header.Get(name); v != want {
			t.Errorf("header %s = %q, want %q", name, v, want)
		}
	}
	// The field names are Brevo's, so compare with JSON written by hand.
	var body, want any
	if err := json.Unmarshal(req.body, &body); err != nil {
		t.Fatalf("body is not JSON: %v: %s", err, req.body)
	}
	err := json.Unmarshal([]byte(`{
		"sender": {"name": "Studya", "email": "noreply@studya.test"},
		"to": [{"email": "ayten@example.com", "name": "Ayten"}],
		"subject": "Reset your Studya password",
		"htmlContent": "<p>Hi Ayten</p>",
		"textContent": "Hi Ayten"
	}`), &want)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body = %s\nwant %v", req.body, want)
	}
}

// Any 2xx means Brevo took the email. Any other status is an error that says
// what Brevo answered.
func TestBrevoSendStatus(t *testing.T) {
	tests := []struct {
		status  int
		answer  string
		wantErr string // "" for no error
	}{
		{http.StatusOK, `{}`, ""},
		{http.StatusCreated, `{"messageId":"<1@smtp-relay.mailin.fr>"}`, ""},
		{http.StatusAccepted, ``, ""},
		{http.StatusBadRequest, `{"code":"missing_parameter","message":"sender is missing"}` + "\n",
			`brevo answered 400 Bad Request: {"code":"missing_parameter","message":"sender is missing"}`},
		{http.StatusUnauthorized, `{"code":"unauthorized","message":"Key not found"}`,
			`brevo answered 401 Unauthorized: {"code":"unauthorized","message":"Key not found"}`},
		{http.StatusInternalServerError, ``, "brevo answered 500 Internal Server Error"},
	}
	for _, tt := range tests {
		t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
			s, _ := newFakeBrevo(t, tt.status, tt.answer)
			err := s.Send(context.Background(), testMessage)
			var got string
			if err != nil {
				got = err.Error()
			}
			if got != tt.wantErr {
				t.Errorf("Send = %q, want %q", got, tt.wantErr)
			}
			wantNoKey(t, err)
		})
	}
}

// A long answer, like an HTML error page from a proxy, is cut at maxErrorBody.
func TestBrevoErrorKeepsTheStartOfTheAnswer(t *testing.T) {
	start := strings.Repeat("a", maxErrorBody)
	s, _ := newFakeBrevo(t, http.StatusBadGateway, start+"past the limit")

	err := s.Send(context.Background(), testMessage)
	if err == nil || !strings.Contains(err.Error(), start) || strings.Contains(err.Error(), "past the limit") {
		t.Errorf("Send = %.100v..., want an error with the answer's first %d bytes only", err, maxErrorBody)
	}
}

// The key goes in the api-key header and nowhere else, even when an answer
// repeats it.
func TestBrevoErrorHidesTheKey(t *testing.T) {
	s, _ := newFakeBrevo(t, http.StatusUnauthorized, `{"message":"Key `+testBrevoConfig.BrevoAPIKey+` not found"}`)

	err := s.Send(context.Background(), testMessage)
	if err == nil || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("Send = %v, want an error with the key redacted", err)
	}
	wantNoKey(t, err)
}

// A Brevo that does not answer in time makes Send fail, with no key in the
// error. The test shortens the client's timeout; TestNewSender checks its 10s.
func TestBrevoSendTimesOut(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // then the server notices when the client gives up
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs first, so Close does not wait for the handler
	s := NewBrevoSender(testBrevoConfig)
	s.baseURL = srv.URL
	s.client.Timeout = 50 * time.Millisecond

	err := s.Send(context.Background(), testMessage)
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Errorf("Send = %v, want a timeout", err)
	}
	wantNoKey(t, err)
}

// Send stops when ctx does, before the request leaves.
func TestBrevoSendStopsWithContext(t *testing.T) {
	s, got := newFakeBrevo(t, http.StatusCreated, `{}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := s.Send(ctx, testMessage)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Send = %v, want context.Canceled", err)
	}
	wantNoKey(t, err)
	select {
	case <-got:
		t.Error("the request reached Brevo")
	default:
	}
}

// A redirect is not followed: Go would send the api-key header along to
// wherever it points.
func TestBrevoSendDoesNotFollowRedirects(t *testing.T) {
	var reached atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
	t.Cleanup(elsewhere.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	s := NewBrevoSender(testBrevoConfig)
	s.baseURL = redirect.URL

	err := s.Send(context.Background(), testMessage)
	if err == nil || !strings.Contains(err.Error(), "307") {
		t.Errorf("Send = %v, want an error about the 307", err)
	}
	if reached.Load() {
		t.Error("the redirect was followed")
	}
}
