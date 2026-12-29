package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/aytan04/studya/internal/observability/sentrytest"
	"github.com/aytan04/studya/internal/server"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/ws"
)

// socketEvent is a message from the server, as the client reads it.
type socketEvent struct {
	Event string          `json:"event"`
	ID    string          `json:"id"`
	Data  json.RawMessage `json:"data"`
}

// readEvent reads the socket's next message, within 5 seconds.
func readEvent(t *testing.T, conn *websocket.Conn) socketEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, b, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var e socketEvent
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatalf("not JSON: %s", b)
	}
	return e
}

// sendText writes msg to the socket.
func sendText(t *testing.T, conn *websocket.Conn, msg string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// closeOf reads until the socket closes, and returns its close frame.
func closeOf(t *testing.T, conn *websocket.Conn) websocket.CloseError {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		_, _, err := conn.Read(ctx)
		if err == nil {
			continue
		}
		var ce websocket.CloseError
		if !errors.As(err, &ce) {
			t.Fatalf("the socket ended with %v, want a close frame", err)
		}
		return ce
	}
}

// ticketOf asks POST /api/v1/chat/ws-ticket for a ticket, as the user of
// token.
func ticketOf(t *testing.T, srv *servertest.Server, token string) string {
	t.Helper()
	res := testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/chat/ws-ticket", token, nil), http.StatusCreated)
	return testutil.Data[ws.TicketResponse](t, res).Ticket
}

// openSocket opens a socket with a new ticket of the user of token, and
// reads its system:ready.
func openSocket(t *testing.T, srv *servertest.Server, token string) (*websocket.Conn, socketEvent) {
	t.Helper()
	conn, _, err := srv.Socket(t, "?ticket="+ticketOf(t, srv, token), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	ready := readEvent(t, conn)
	if ready.Event != ws.EventReady {
		t.Fatalf("first event %+v, want system:ready", ready)
	}
	return conn, ready
}

// The socket through the real router: a ticket from POST
// /api/v1/chat/ws-ticket opens GET /chat once; system:ping answers; the
// chat's events refuse data of the wrong shape with "Invalid message", and
// the message's id. Without a database, a message of the right shape makes
// the tutor panic: the client still gets its chat:error, and the log the
// stack.
func TestTheSocketThroughTheRouter(t *testing.T) {
	events := sentrytest.Start(t)
	logs := &lockedLog{}
	srv := servertest.New(t, servertest.Options{NoDatabase: true, Logger: slog.New(slog.NewTextHandler(logs, nil))})
	token := srv.Token(t, 42)
	res := testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/chat/ws-ticket", token, nil), http.StatusCreated)
	got := testutil.Data[ws.TicketResponse](t, res)
	if len(got.Ticket) != 43 || got.ExpiresIn != 30 || !strings.Contains(string(res.Data), `"expiresIn":30`) {
		t.Fatalf("the ticket route answered %s", res.Data)
	}
	conn, _, err := srv.Socket(t, "?ticket="+got.Ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e := readEvent(t, conn); e.Event != ws.EventReady || !strings.Contains(string(e.Data), `"userId":42`) {
		t.Fatalf("system:ready: %+v", e)
	}
	sendText(t, conn, `{"event":"system:ping","id":"p1"}`)
	if e := readEvent(t, conn); e.Event != ws.EventPong || e.ID != "p1" {
		t.Errorf("ping: %+v", e)
	}
	for _, msg := range []string{
		`{"event":"chat:sendMessage","id":"s1","data":{"chatId":"12","content":"What is a cell?"}}`,
		`{"event":"chat:sendMessage","id":"s1","data":{"chatId":12.5,"content":"What is a cell?"}}`,
		`{"event":"chat:sendMessage","id":"s1","data":{"chatId":0,"content":"What is a cell?"}}`,
		`{"event":"chat:sendMessage","id":"s1","data":{"chatId":12,"content":null}}`,
		`{"event":"chat:sendMessage","id":"s1","data":[12]}`,
		`{"event":"chat:editMessage","id":"s1","data":{"chatId":12,"content":"What is a gene?"}}`,
		`{"event":"chat:editMessage","id":"s1","data":{"chatId":12,"messageId":-40,"content":"What is a gene?"}}`,
	} {
		sendText(t, conn, msg)
		if e := readEvent(t, conn); e.Event != ws.EventError || e.ID != "s1" || string(e.Data) != `{"code":"invalid_message","message":"Invalid message"}` {
			t.Errorf("%s: %+v, want chat:error Invalid message", msg, e)
		}
	}
	sendText(t, conn, `{"event":"chat:sendMessage","id":"s2","data":{"chatId":12,"content":"What is a cell?"}}`)
	if e := readEvent(t, conn); e.Event != ws.EventError || e.ID != "s2" || string(e.Data) != `{"chatId":12,"code":"internal","message":"Internal server error"}` {
		t.Errorf("a panic of the tutor: %+v, want chat:error Internal server error", e)
	}
	if !strings.Contains(logs.String(), `msg="a chat message panicked" chat_id=12 user_id=42`) || !strings.Contains(logs.String(), `stack="goroutine `) {
		t.Errorf("the log has no panic with its stack:\n%s", logs)
	}
	// Sentry gets the panic, on the socket's hub: its route, and its user.
	if e := events.One(t); e.Tags["component"] != "chat" || e.Tags["route"] != "/chat" || e.User.ID != "42" {
		t.Errorf("the event: tags %v, user %+v", e.Tags, e.User)
	}
	again, _, err := srv.Socket(t, "?ticket="+got.Ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ce := closeOf(t, again); ce.Code != ws.CodeUnauthorized || ce.Reason != "unauthorized" {
		t.Errorf("the ticket a second time: %v, want 4401 unauthorized", ce)
	}
}

// GET /chat (outside /api/v1) is the WebSocket, and GET
// /api/v1/chat?workbenchId= the list of chats: two routes, so nothing has
// to look at the Upgrade header to choose. The list stays the list with an
// upgrade's headers, and /chat without them is no socket.
func TestTheSocketAndTheChatListAreTwoRoutes(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	token := srv.Token(t, 42)

	conn, _, err := srv.Socket(t, "", nil)
	if err != nil {
		t.Fatalf("GET /chat with an upgrade: %v", err)
	}
	if ce := closeOf(t, conn); ce.Code != ws.CodeUnauthorized {
		t.Errorf("GET /chat with an upgrade, without a ticket: %v, want a socket closed with 4401", ce)
	}
	testutil.MustStatus(t, testutil.Do(t, srv, http.MethodGet, "/chat", "", nil), http.StatusUpgradeRequired)

	upgrade := func(token string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/chat?workbenchId=abc", nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		return req
	}
	testutil.MustFail(t, testutil.Send(t, srv, upgrade(token)), http.StatusBadRequest, "Invalid number in the request")
	testutil.MustFail(t, testutil.Send(t, srv, upgrade("")), http.StatusUnauthorized, "Missing or invalid Authorization header")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL(t), "http")+"/api/v1/chat?workbenchId=1",
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {servertest.Origin}}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a WebSocket to /api/v1/chat: %v, %v; want the list's 401", resp, err)
	}
}

// The server's ReadTimeout and WriteTimeout do not cut a socket: net/http
// clears a connection's deadlines when the WebSocket takes it over
// (Hijack). Here all its timeouts are 1 second, which do cut a slow plain
// request, and a socket stays open for 3 seconds, with pings both ways.
func TestASocketOutlivesTheServerTimeouts(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true, Change: func(d *server.Deps) {
		d.WS.PingInterval = 200 * time.Millisecond // the server's own pings
	}})
	hs := httptest.NewUnstartedServer(srv.Router)
	hs.Config.ReadHeaderTimeout = time.Second
	hs.Config.ReadTimeout = time.Second
	hs.Config.WriteTimeout = time.Second
	hs.Config.IdleTimeout = time.Second
	hs.Start()
	t.Cleanup(hs.Close)

	// The timeouts are real: a request that never ends its headers is cut.
	raw, err := net.Dial("tcp", hs.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := fmt.Fprint(raw, "GET /health HTTP/1.1\r\nHost: test\r\n"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_ = raw.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := raw.Read(make([]byte, 1)); err == nil || time.Since(start) > 4*time.Second {
		t.Fatalf("a slow request: %v after %v, want the server to cut it after 1s", err, time.Since(start))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(hs.URL, "http")+"/chat?ticket="+ticketOf(t, srv, srv.Token(t, 42)),
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {servertest.Origin}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	events := make(chan socketEvent, 16)
	go func() { // reads all the time, so the server's pings get their pongs
		defer close(events)
		for {
			_, b, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			var e socketEvent
			_ = json.Unmarshal(b, &e)
			events <- e
		}
	}()
	if e := <-events; e.Event != ws.EventReady {
		t.Fatalf("first event %+v", e)
	}
	opened := time.Now()
	for i := 0; time.Since(opened) < 3*time.Second; i++ {
		sendText(t, conn, fmt.Sprintf(`{"event":"system:ping","id":"%d"}`, i))
		select {
		case e, ok := <-events:
			if !ok || e.Event != ws.EventPong || e.ID != fmt.Sprint(i) {
				t.Fatalf("after %v: %+v, %v; want pong %d", time.Since(opened), e, ok, i)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("after %v: no pong", time.Since(opened))
		}
		time.Sleep(500 * time.Millisecond)
	}
	if n := srv.Hub.Count(); n != 1 {
		t.Errorf("after 3s, %d sockets open, want 1", n)
	}
}

// When the server stops, main closes every socket with 1001 "server
// restarting" and waits for them, and new ones are refused the same way.
func TestTheSocketsCloseWhenTheServerStops(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	a, _ := openSocket(t, srv, srv.Token(t, 1))
	b, _ := openSocket(t, srv, srv.Token(t, 2))
	srv.Hub.CloseAll(websocket.StatusGoingAway, ws.ReasonRestarting)
	for _, conn := range []*websocket.Conn{a, b} {
		if ce := closeOf(t, conn); ce.Code != websocket.StatusGoingAway || ce.Reason != "server restarting" {
			t.Errorf("closed with %v, want 1001 server restarting", ce)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Hub.Wait(ctx); err != nil || srv.Hub.Count() != 0 {
		t.Fatalf("Wait = %v, %d open", err, srv.Hub.Count())
	}
	late, _, err := srv.Socket(t, "?ticket="+ticketOf(t, srv, srv.Token(t, 3)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if ce := closeOf(t, late); ce.Code != websocket.StatusGoingAway {
		t.Errorf("a socket after the stop: %v, want 1001", ce)
	}
}

// Through the real router, a page of another site is refused with 403
// before the upgrade: the CORS middleware answers first.
func TestTheSocketRefusesOtherSites(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	_, resp, err := srv.Socket(t, "?ticket="+ticketOf(t, srv, srv.Token(t, 42)), http.Header{"Origin": {"https://evil.example"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden || resp.Header.Get("Upgrade") != "" {
		t.Errorf("another site: %v, %v; want 403 and no upgrade", resp, err)
	}
}

// Each of the matrix's five users opens a socket that is signed in as
// themselves: a ticket is its own user's. (Today a socket serves no
// workspace's rows; Day 18's events will name chats, and must check them
// as the chat routes do.)
func TestEveryUserGetsTheirOwnSocket(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	w := newWorld(t, srv)
	for _, who := range roles {
		_, ready := openSocket(t, srv, srv.Token(t, w.users[who].ID))
		if want := fmt.Sprintf(`"userId":%d`, w.users[who].ID); !strings.Contains(string(ready.Data), want) {
			t.Errorf("%s's socket: %s, want %s", who, ready.Data, want)
		}
	}
}

// A logout through POST /auth/logout closes the user's open socket at the
// next session check, with 4401 "logged out": the socket asks the same
// blocklist that the logout writes.
func TestALogoutClosesTheSocket(t *testing.T) {
	srv := servertest.New(t, servertest.Options{Change: func(d *server.Deps) {
		d.Config.WSSessionCheck = 100 * time.Millisecond
	}})
	_, token := srv.User(t)
	conn, _ := openSocket(t, srv, token)
	testutil.MustOK(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/auth/logout", token, nil))
	if ce := closeOf(t, conn); ce.Code != ws.CodeUnauthorized || ce.Reason != "logged out" {
		t.Errorf("after the logout: %v, want 4401 logged out", ce)
	}
}

// Without a Hub in its Deps, the router makes one with the limits of the
// config: with WS_MAX_CONNS_PER_USER=1 a user may open one socket.
func TestTheRouterMakesAHubFromTheConfig(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true, Change: func(d *server.Deps) {
		d.Hub = nil
		d.Config.WSMaxConnsPerUser = 1
	}})
	token := srv.Token(t, 42)
	openSocket(t, srv, token)
	second, _, err := srv.Socket(t, "?ticket="+ticketOf(t, srv, token), nil)
	if err != nil {
		t.Fatal(err)
	}
	if ce := closeOf(t, second); ce.Code != ws.CodeTooManySockets || ce.Reason != "too many connections" {
		t.Errorf("a second socket: %v, want 4429 too many connections", ce)
	}
}

// lockedLog is a log buffer that the server's goroutines may write to at
// the same time.
type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
