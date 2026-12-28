package ws

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/response"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	response.UseJSONFieldNames()
	os.Exit(m.Run())
}

// testOrigin is the frontend that the test's handler lets in.
const testOrigin = "http://localhost:5173"

var errRedisDown = errors.New("connection refused")

// fakeBlocklist is a token blocklist in memory. With err set, every check
// fails with it, as when Redis is down.
type fakeBlocklist struct {
	mu      sync.Mutex
	revoked map[string]bool
	err     error
}

func (b *fakeBlocklist) Revoke(_ context.Context, jti string, _ time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revoked[jti] = true
	return nil
}

func (b *fakeBlocklist) IsRevoked(_ context.Context, jti string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return false, b.err
	}
	return b.revoked[jti], nil
}

func (b *fakeBlocklist) fail(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.err = err
}

// syncBuffer is a log that many goroutines may write at once.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// socketTest is the socket's two routes on a real HTTP server: the tickets
// in Redis (miniredis), the real Authenticator on a fake blocklist, and the
// logs in a buffer. Its handler serves the event "test:echo" too.
type socketTest struct {
	t       *testing.T
	redis   *miniredis.Miniredis
	tickets *RedisTickets
	tokens  *auth.TokenManager
	blocks  *fakeBlocklist
	hub     *Hub
	h       *Handler
	logs    *syncBuffer
	base    string // the server's URL: http://127.0.0.1:port
}

// echo answers "test:echo" with its data.
func echo(_ context.Context, c *Client, m Message) {
	c.Reply(m, "test:echo", m.Data)
}

// newSocketTest starts the server; change may change the Deps first. When
// the test ends, the hub's sockets are closed and waited for.
func newSocketTest(t *testing.T, change ...func(*Deps)) *socketTest {
	t.Helper()
	st := &socketTest{t: t, redis: miniredis.RunT(t), blocks: &fakeBlocklist{revoked: map[string]bool{}}, logs: &syncBuffer{}}
	rdb := redis.NewClient(&redis.Options{Addr: st.redis.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	st.tickets = NewRedisTickets(rdb)
	st.tokens = auth.NewTokenManager(&config.Config{
		JWTAccessSecret:  "test-access-secret-at-least-32-chars",
		JWTRefreshSecret: "test-refresh-secret-at-least-32-chars",
		JWTAccessTTL:     15 * time.Minute,
		JWTRefreshTTL:    time.Hour,
	})
	logger := slog.New(slog.NewTextHandler(st.logs, nil))
	authn := auth.NewAuthenticator(st.tokens, st.blocks, logger)
	d := Deps{
		Tickets:   st.tickets,
		Auth:      authn,
		Blocklist: st.blocks,
		Hub:       NewHub(0, 0, logger),
		Handlers:  Handlers{"test:echo": echo},
		Origins:   []string{testOrigin},
		Logger:    logger,
	}
	for _, c := range change {
		c(&d)
	}
	st.hub = d.Hub
	st.h = NewHandler(d)
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/chat", st.h.Connect)
	r.POST("/ticket", authn.RequireAuth(), st.h.Ticket)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	st.base = srv.URL
	t.Cleanup(func() {
		st.hub.CloseAll(websocket.StatusGoingAway, ReasonRestarting)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := st.hub.Wait(ctx); err != nil {
			t.Errorf("the sockets did not end in 10s: %v", err)
		}
	})
	return st
}

// principal signs userID in, as POST /auth/login would: the access token,
// and who it proves.
func (st *socketTest) principal(userID int64) (auth.Principal, string) {
	st.t.Helper()
	pair, err := st.tokens.Issue(userID)
	if err != nil {
		st.t.Fatal(err)
	}
	p, err := auth.NewAuthenticator(st.tokens, &fakeBlocklist{revoked: map[string]bool{}}, slog.New(slog.DiscardHandler)).
		Authenticate(context.Background(), pair.AccessToken)
	if err != nil {
		st.t.Fatal(err)
	}
	return p, pair.AccessToken
}

// ticket is a new ticket for p.
func (st *socketTest) ticket(p auth.Principal) string {
	st.t.Helper()
	ticket, err := st.tickets.Issue(context.Background(), p)
	if err != nil {
		st.t.Fatal(err)
	}
	return ticket
}

// dial opens a socket to /chat with the query, from testOrigin unless
// header names another Origin (or "" for none).
func (st *socketTest) dial(query string, header http.Header) (*websocket.Conn, *http.Response, error) {
	st.t.Helper()
	h := http.Header{"Origin": {testOrigin}}
	for k, v := range header {
		h[k] = v
	}
	if h.Get("Origin") == "" {
		h.Del("Origin")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(st.base, "http")+"/chat"+query, &websocket.DialOptions{HTTPHeader: h})
	if conn != nil {
		st.t.Cleanup(func() { _ = conn.CloseNow() })
	}
	return conn, resp, err
}

// open opens a socket as the user, with a ticket, and reads its
// system:ready.
func (st *socketTest) open(userID int64) (*websocket.Conn, auth.Principal) {
	st.t.Helper()
	p, _ := st.principal(userID)
	conn, _, err := st.dial("?ticket="+st.ticket(p), nil)
	if err != nil {
		st.t.Fatalf("dial: %v", err)
	}
	if e := read(st.t, conn); e.Event != EventReady {
		st.t.Fatalf("first event %+v, want system:ready", e)
	}
	return conn, p
}

// received is an event as the client reads it.
type received struct {
	Event string          `json:"event"`
	ID    string          `json:"id"`
	Data  json.RawMessage `json:"data"`
	raw   string
}

// read reads the next message, within 5 seconds.
func read(t *testing.T, conn *websocket.Conn) received {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	typ, b, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var e received
	if typ != websocket.MessageText || json.Unmarshal(b, &e) != nil {
		t.Fatalf("not a JSON text message: %s", b)
	}
	e.raw = string(b)
	return e
}

// send writes v as a JSON text message, or v itself when it is a string.
func send(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	b, ok := v.(string)
	if !ok {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		b = string(raw)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, []byte(b)); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// wantClose reads until the socket closes, and fails the test unless it
// closes with code and reason. It returns the messages read before.
func wantClose(t *testing.T, conn *websocket.Conn, code websocket.StatusCode, reason string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var before []string
	for {
		_, b, err := conn.Read(ctx)
		if err == nil {
			before = append(before, string(b))
			continue
		}
		var ce websocket.CloseError
		if !errors.As(err, &ce) || ce.Code != code || ce.Reason != reason {
			t.Fatalf("closed with %v, want %d %q (after %d messages)", err, code, reason, len(before))
		}
		return before
	}
}

// errorOf is the message of a chat:error, and fails the test for any other
// event.
func errorOf(t *testing.T, e received) string {
	t.Helper()
	var d struct {
		Message string `json:"message"`
	}
	if e.Event != EventError || json.Unmarshal(e.Data, &d) != nil {
		t.Fatalf("got %s, want a chat:error", e.raw)
	}
	return d.Message
}

// codeOf is the code of a chat:error.
func codeOf(t *testing.T, e received) string {
	t.Helper()
	var d ErrorData
	if e.Event != EventError || json.Unmarshal(e.Data, &d) != nil {
		t.Fatalf("got %s, want a chat:error", e.raw)
	}
	return d.Code
}

// eventually waits up to 5 seconds for ok.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("after 5s, still not %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
