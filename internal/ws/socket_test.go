package ws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/testutil"
)

// A ticket opens a socket, which says system:ready with the user's id and
// the server's time, in UTC.
func TestATicketOpensASocket(t *testing.T) {
	st := newSocketTest(t)
	p, _ := st.principal(7)
	conn, _, err := st.dial("?ticket="+st.ticket(p), nil)
	if err != nil {
		t.Fatal(err)
	}
	e := read(t, conn)
	var d struct {
		UserID     int64     `json:"userId"`
		ServerTime time.Time `json:"serverTime"`
	}
	if err := json.Unmarshal(e.Data, &d); err != nil || d.UserID != 7 || time.Since(d.ServerTime).Abs() > 5*time.Second ||
		!strings.HasPrefix(e.raw, `{"event":"system:ready","data":{"userId":7,"serverTime":"`) || !strings.HasSuffix(e.raw, `Z"}}`) {
		t.Errorf("got %s, want system:ready for user 7, with the time now in UTC", e.raw)
	}
	eventually(t, "1 socket in the hub", func() bool { return st.hub.Count() == 1 })
}

// A client that can send headers may sign in with its access token instead.
func TestAnAccessTokenOpensASocket(t *testing.T) {
	st := newSocketTest(t)
	_, token := st.principal(8)
	conn, _, err := st.dial("", http.Header{"Authorization": {"Bearer " + token}})
	if err != nil {
		t.Fatal(err)
	}
	if e := read(t, conn); e.Event != EventReady || !strings.Contains(string(e.Data), `"userId":8`) {
		t.Errorf("got %s, want system:ready for user 8", e.raw)
	}
}

// Everything but a good ticket or token is closed at once with 4401
// "unauthorized", after the upgrade, so a browser can read why.
func TestTheHandshakeRefusesBadCredentials(t *testing.T) {
	st := newSocketTest(t)
	p, token := st.principal(7)
	refresh, err := st.tokens.Issue(7)
	if err != nil {
		t.Fatal(err)
	}
	used := st.ticket(p)
	if _, err := st.tickets.Redeem(context.Background(), used); err != nil {
		t.Fatal(err)
	}
	expired := st.ticket(p)
	st.redis.FastForward(TicketTTL + time.Second)
	tokenGone := st.ticket(auth.Principal{UserID: 7, JTI: "jti-gone", ExpiresAt: time.Now().Add(-time.Second)})
	loggedOut := st.ticket(auth.Principal{UserID: 7, JTI: "jti-out", ExpiresAt: time.Now().Add(time.Hour)})
	if err := st.blocks.Revoke(context.Background(), "jti-out", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	revokedPair, err := st.tokens.Issue(9)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		query  string
		header http.Header
	}{
		{"nothing", "", nil},
		{"an empty ticket", "?ticket=", nil},
		{"a ticket that is not one", "?ticket=abc", nil},
		{"a ticket that was never made", "?ticket=" + strings.Repeat("A", ticketLength), nil},
		{"a used ticket", "?ticket=" + used, nil},
		{"an expired ticket", "?ticket=" + expired, nil},
		{"a ticket whose token has expired", "?ticket=" + tokenGone, nil},
		{"a ticket whose token was revoked", "?ticket=" + loggedOut, nil},
		{"a used ticket with a good header: the ticket counts", "?ticket=" + used, http.Header{"Authorization": {"Bearer " + token}}},
		{"no Bearer", "", http.Header{"Authorization": {token}}},
		{"a wrong token", "", http.Header{"Authorization": {"Bearer not-a-token"}}},
		{"a refresh token", "", http.Header{"Authorization": {"Bearer " + refresh.RefreshToken}}},
		{"the token in the query", "?token=" + token, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			conn, _, err := st.dial(tt.query, tt.header)
			if err != nil {
				t.Fatalf("the upgrade failed: %v; want it to succeed, then a close", err)
			}
			wantClose(t, conn, CodeUnauthorized, "unauthorized")
		})
	}
	t.Run("a revoked access token", func(t *testing.T) {
		got, err := st.tokens.Parse(revokedPair.AccessToken, auth.TokenAccess)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.blocks.Revoke(context.Background(), got.ID, got.ExpiresAt.Time); err != nil {
			t.Fatal(err)
		}
		conn, _, err := st.dial("", http.Header{"Authorization": {"Bearer " + revokedPair.AccessToken}})
		if err != nil {
			t.Fatal(err)
		}
		wantClose(t, conn, CodeUnauthorized, "unauthorized")
	})
	if n := st.hub.Count(); n != 0 {
		t.Errorf("%d sockets in the hub, want none", n)
	}
}

// A ticket opens one socket: the second that brings it is refused.
func TestATicketWorksOnce(t *testing.T) {
	st := newSocketTest(t)
	p, _ := st.principal(7)
	ticket := st.ticket(p)
	first, _, err := st.dial("?ticket="+ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e := read(t, first); e.Event != EventReady {
		t.Fatalf("first: %s", e.raw)
	}
	second, _, err := st.dial("?ticket="+ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantClose(t, second, CodeUnauthorized, "unauthorized")
}

// When Redis cannot tell (the tickets, the blocklist), the socket closes
// with 1011 "try again later": the frontend tries again, and does not take
// it for a sign-out.
func TestTheHandshakeWhenRedisIsDown(t *testing.T) {
	t.Run("the tickets", func(t *testing.T) {
		st := newSocketTest(t)
		p, _ := st.principal(7)
		ticket := st.ticket(p)
		st.redis.Close()
		conn, _, err := st.dial("?ticket="+ticket, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantClose(t, conn, websocket.StatusInternalError, "try again later")
	})
	t.Run("the blocklist, with a ticket", func(t *testing.T) {
		st := newSocketTest(t)
		p, _ := st.principal(7)
		ticket := st.ticket(p)
		st.blocks.fail(errRedisDown)
		conn, _, err := st.dial("?ticket="+ticket, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantClose(t, conn, websocket.StatusInternalError, "try again later")
	})
	t.Run("the blocklist, with a header", func(t *testing.T) {
		st := newSocketTest(t)
		_, token := st.principal(7)
		st.blocks.fail(errRedisDown)
		conn, _, err := st.dial("", http.Header{"Authorization": {"Bearer " + token}})
		if err != nil {
			t.Fatal(err)
		}
		wantClose(t, conn, websocket.StatusInternalError, "try again later")
	})
}

// A page of another site is refused before the upgrade, with 403: it
// cannot open a socket in the user's browser. A client without an Origin
// (not a browser) and a page of the API's own host may.
func TestTheOriginIsCheckedBeforeTheUpgrade(t *testing.T) {
	st := newSocketTest(t)
	for _, origin := range []string{"https://evil.example", "https://localhost:5173", "http://localhost:5174", "null"} {
		p, _ := st.principal(7)
		_, resp, err := st.dial("?ticket="+st.ticket(p), http.Header{"Origin": {origin}})
		if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Errorf("Origin %s: %v, %v; want 403 and no socket", origin, resp, err)
		}
	}
	for _, origin := range []string{testOrigin, "", st.base} {
		p, _ := st.principal(7)
		conn, _, err := st.dial("?ticket="+st.ticket(p), http.Header{"Origin": {origin}})
		if err != nil {
			t.Fatalf("Origin %q: %v", origin, err)
		}
		if e := read(t, conn); e.Event != EventReady {
			t.Errorf("Origin %q: %s", origin, e.raw)
		}
	}
}

// The origins go to coder/websocket as exact names: path.Match's special
// characters are escaped, so an IPv6 host matches itself.
func TestOriginPatterns(t *testing.T) {
	st := newSocketTest(t, func(d *Deps) { d.Origins = []string{"http://[::1]:5173"} })
	p, _ := st.principal(7)
	conn, _, err := st.dial("?ticket="+st.ticket(p), http.Header{"Origin": {"http://[::1]:5173"}})
	if err != nil {
		t.Fatalf("an IPv6 origin: %v", err)
	}
	if e := read(t, conn); e.Event != EventReady {
		t.Errorf("an IPv6 origin: %s", e.raw)
	}
	if got := originPatterns([]string{`a*b?c[d\e`}); len(got) != 1 || got[0] != `a\*b\?c\[d\\e` {
		t.Errorf("originPatterns = %q", got)
	}
}

// A GET that asks for no upgrade gets 426, not a socket.
func TestAPlainGETIsNoSocket(t *testing.T) {
	st := newSocketTest(t)
	resp, err := http.Get(st.base + "/chat")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUpgradeRequired {
		t.Errorf("status %d, want 426", resp.StatusCode)
	}
}

// A user may have WS_MAX_CONNS_PER_USER sockets, and everyone together
// WS_MAX_CONNS: past either, the new one closes with 4429. A socket that
// ends frees its place.
func TestTheConnectionLimits(t *testing.T) {
	st := newSocketTest(t, func(d *Deps) { d.Hub = NewHub(2, 3) })
	a1, _ := st.open(1)
	st.open(1)
	p, _ := st.principal(1)
	third, _, err := st.dial("?ticket="+st.ticket(p), nil)
	if err != nil {
		t.Fatal(err)
	}
	wantClose(t, third, 4429, "too many connections")
	st.open(2)
	p3, _ := st.principal(3)
	over, _, err := st.dial("?ticket="+st.ticket(p3), nil)
	if err != nil {
		t.Fatal(err)
	}
	wantClose(t, over, 4429, "too many connections")
	if err := a1.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	eventually(t, "2 sockets", func() bool { return st.hub.Count() == 2 })
	st.open(3)
}

// The events that a socket serves now: system:ping, the errors, and a
// handler of the registry. Each answer carries the id of its message; a
// message that cannot be served leaves the socket open. The clock moves a
// second before each message, so the message limit never counts.
func TestEvents(t *testing.T) {
	st := newSocketTest(t)
	clock := &fakeClock{now: time.Now()}
	st.h.now = clock.Now
	conn, _ := st.open(7)
	ask := func(msg string) received {
		t.Helper()
		clock.add(time.Second)
		send(t, conn, msg)
		return read(t, conn)
	}

	if e := ask(`{"event":"system:ping","id":"abc"}`); e.Event != EventPong || e.ID != "abc" || string(e.Data) != "{}" {
		t.Errorf("ping: %s, want system:pong with id abc and data {}", e.raw)
	}
	if e := ask(`{"event":"system:ping"}`); e.raw != `{"event":"system:pong","data":{}}` {
		t.Errorf("ping without an id: %s", e.raw)
	}
	if e := ask(`{"event":"test:echo","id":"e1","data":{"n":1}}`); e.Event != "test:echo" || e.ID != "e1" || string(e.Data) != `{"n":1}` {
		t.Errorf("echo: %s", e.raw)
	}
	for _, tt := range []struct {
		name, msg, id, want string
	}{
		{"not JSON", `{"event":`, "", "Invalid message"},
		{"JSON but no object", `[1,2]`, "", "Invalid message"},
		{"null", `null`, "", "Invalid message"},
		{"no event", `{"id":"x1"}`, "x1", "Invalid message"},
		{"an empty event", `{"event":"","id":"x2"}`, "x2", "Invalid message"},
		{"an id that is a number", `{"event":"system:ping","id":5}`, "", "Invalid message"},
		{"an id of 65 characters", `{"event":"system:ping","id":"` + strings.Repeat("i", 65) + `"}`, "", "Invalid message"},
		{"an unknown event", `{"event":"chat:dance","id":"u1"}`, "u1", "Unknown event"},
	} {
		e := ask(tt.msg)
		if got := errorOf(t, e); got != tt.want || e.ID != tt.id {
			t.Errorf("%s: %s, want chat:error %q with id %q", tt.name, e.raw, tt.want, tt.id)
		}
	}
	clock.add(time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageBinary, []byte(`{"event":"system:ping"}`)); err != nil {
		t.Fatal(err)
	}
	if got := errorOf(t, read(t, conn)); got != "Invalid message" {
		t.Errorf("a binary message: %q, want Invalid message", got)
	}
	if e := ask(`{"event":"system:ping","id":"` + strings.Repeat("i", 64) + `"}`); e.Event != EventPong || len(e.ID) != 64 {
		t.Errorf("an id of 64 characters: %s", e.raw)
	}
	if e := ask(`{"event":"chat:dance","id":"u2"}`); e.raw != `{"event":"chat:error","id":"u2","data":{"message":"Unknown event"}}` {
		t.Errorf("an error as JSON: %s", e.raw)
	}
}

// A message may hold 16 KB: one byte more closes the socket with 1009.
func TestTheMessageSizeLimit(t *testing.T) {
	const limit = 16 << 10 // the number itself, not readLimit: the test pins it
	st := newSocketTest(t)
	conn, _ := st.open(7)
	head, tail := `{"event":"system:ping","id":"big","data":"`, `"}`
	send(t, conn, head+strings.Repeat("x", limit-len(head)-len(tail))+tail)
	if e := read(t, conn); e.Event != EventPong || e.ID != "big" {
		t.Fatalf("a message of 16 KB: %s", e.raw)
	}
	send(t, conn, head+strings.Repeat("x", limit-len(head)-len(tail)+1)+tail)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := conn.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusMessageTooBig {
		t.Errorf("a message of 16 KB + 1: %v, want a close with 1009", err)
	}
	// The spec's 20 KB, on a socket of its own: 1009 too, also for a client
	// that reads it only later. The server reads the rest of the message
	// before it closes the connection: closed with unread data, it would be
	// reset, and the client's system would drop the 1009 it had not read.
	second, _ := st.open(8)
	send(t, second, head+strings.Repeat("x", 20<<10)+tail)
	time.Sleep(300 * time.Millisecond)
	if _, _, err := second.Read(ctx); websocket.CloseStatus(err) != websocket.StatusMessageTooBig {
		t.Errorf("a message of 20 KB, read later: %v, want a close with 1009", err)
	}
	want := `msg="websocket closed" user_id=8 code=1009 reason="message too big" duration=`
	eventually(t, "the close in the log", func() bool { return strings.Contains(st.logs.String(), want) })
}

// fakeClock is a clock that moves only when the test moves it.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// 10 messages may come in 10 seconds. The next ones get chat:error "Too
// many messages, slow down", and the third of them closes the socket with
// 1008. A second later, one more may come again.
func TestTheMessageLimit(t *testing.T) {
	st := newSocketTest(t)
	clock := &fakeClock{now: time.Now()}
	st.h.now = clock.Now
	conn, _ := st.open(7)
	for i := range 10 {
		send(t, conn, fmt.Sprintf(`{"event":"system:ping","id":"p%d"}`, i))
		if e := read(t, conn); e.Event != EventPong {
			t.Fatalf("message %d: %s", i+1, e.raw)
		}
	}
	send(t, conn, `{"event":"system:ping","id":"over1"}`)
	if e := read(t, conn); errorOf(t, e) != "Too many messages, slow down" || e.ID != "over1" {
		t.Errorf("message 11: %s, want chat:error Too many messages, slow down, with its id", e.raw)
	}
	clock.add(time.Second) // one more token
	send(t, conn, `{"event":"system:ping","id":"later"}`)
	if e := read(t, conn); e.Event != EventPong {
		t.Errorf("a second later: %s, want a pong", e.raw)
	}
	send(t, conn, `{"event":"system:ping","id":"over2"}`)
	if e := read(t, conn); errorOf(t, e) != "Too many messages, slow down" {
		t.Errorf("the second over: %s", e.raw)
	}
	send(t, conn, `{"event":"system:ping","id":"over3"}`)
	wantClose(t, conn, websocket.StatusPolicyViolation, "too many messages")
}

// Every message counts toward the limit, one that cannot be served too: a
// client cannot flood the server with messages that are not JSON.
func TestEveryMessageCountsTowardTheLimit(t *testing.T) {
	st := newSocketTest(t)
	st.h.now = (&fakeClock{now: time.Now()}).Now
	conn, _ := st.open(7)
	for i := range 10 {
		send(t, conn, `not JSON`)
		if got := errorOf(t, read(t, conn)); got != "Invalid message" {
			t.Fatalf("message %d: %q", i+1, got)
		}
	}
	send(t, conn, `not JSON`)
	if got := errorOf(t, read(t, conn)); got != "Too many messages, slow down" {
		t.Errorf("message 11: %q, want Too many messages, slow down", got)
	}
}

// The spec's flood, with no time passing: of 11 messages, the 11th gets
// chat:error; 3 more close the socket with 1008. (The third message over
// the limit closes it, so the 12th may still get its chat:error first.)
func TestAFloodIsClosed(t *testing.T) {
	st := newSocketTest(t)
	st.h.now = (&fakeClock{now: time.Now()}).Now
	conn, _ := st.open(7)
	for i := range 11 {
		send(t, conn, fmt.Sprintf(`{"event":"system:ping","id":"%d"}`, i))
	}
	for i := range 10 {
		if e := read(t, conn); e.Event != EventPong {
			t.Fatalf("message %d: %s", i+1, e.raw)
		}
	}
	if got := errorOf(t, read(t, conn)); got != "Too many messages, slow down" {
		t.Fatalf("message 11: %q, want Too many messages, slow down", got)
	}
	for range 3 {
		send(t, conn, `{"event":"system:ping"}`)
	}
	before := wantClose(t, conn, websocket.StatusPolicyViolation, "too many messages")
	for _, msg := range before {
		if !strings.Contains(msg, "Too many messages, slow down") {
			t.Errorf("before the close: %s, want only chat:error", msg)
		}
	}
}

// With the default limit, WS_MAX_CONNS_PER_USER=5, a user's 6th socket is
// closed with 4429, and the 5 others stay open.
func TestTheSixthSocketOfAUser(t *testing.T) {
	st := newSocketTest(t) // NewHub(0, 0): the defaults, 5 and 1000
	var open []*websocket.Conn
	for range 5 {
		conn, _ := st.open(7)
		open = append(open, conn)
	}
	p, _ := st.principal(7)
	sixth, _, err := st.dial("?ticket="+st.ticket(p), nil)
	if err != nil {
		t.Fatal(err)
	}
	wantClose(t, sixth, 4429, "too many connections")
	for i, conn := range open {
		send(t, conn, `{"event":"system:ping","id":"still"}`)
		if e := read(t, conn); e.Event != EventPong || e.ID != "still" {
			t.Errorf("socket %d after the 6th: %s", i+1, e.raw)
		}
	}
}

// A client that does not read what the server sends lets the messages pile
// up: once sendBuffer wait, the socket closes with 1008 "slow consumer".
func TestASlowConsumerIsClosed(t *testing.T) {
	st := newSocketTest(t)
	conn, _ := st.open(7)
	conn.SetReadLimit(1 << 20) // the client's own limit, not the server's
	// 500 calls of 60 KB: 30 MB, more than the connection holds, so the
	// queue fills up. (100 small ones may all fit in the connection.)
	big := strings.Repeat("x", 60000)
	sent := 0
	start := time.Now()
	for range 500 {
		n, err := st.hub.SendToUser(7, "test:big", big)
		if err != nil {
			t.Fatal(err)
		}
		sent += n
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("500 SendToUser calls took %v: Send must never wait for a slow client", took)
	}
	if sent >= 500 {
		t.Fatalf("all %d messages were taken, want the queue to fill up", sent)
	}
	got := wantClose(t, conn, websocket.StatusPolicyViolation, "slow consumer")
	if len(got) == 0 || len(got) > sent {
		t.Errorf("%d messages came before the close, %d were taken", len(got), sent)
	}
}

// newTestClient is a client as the handler makes it, without a connection:
// enough for what does not write or read.
func newTestClient(userID int64, handlers Handlers) *Client {
	h := NewHandler(Deps{Hub: NewHub(0, 0), Handlers: handlers, Logger: slog.New(slog.DiscardHandler)})
	return h.newClient(context.Background(), nil, auth.Principal{UserID: userID})
}

// Send never waits: past 64 waiting messages it closes the socket with 1008
// "slow consumer", and sends nothing more. A stopped socket takes nothing,
// even with room left.
func TestSendNeverWaits(t *testing.T) {
	c := newTestClient(7, nil)
	for i := range 64 {
		if !c.Send(Event{Event: "test:n", Data: i}) {
			t.Fatalf("message %d was not taken", i+1)
		}
	}
	start := time.Now()
	if c.Send(Event{Event: "test:n"}) {
		t.Error("message 65 was taken")
	}
	if time.Since(start) > time.Second || c.code != websocket.StatusPolicyViolation || c.reason != "slow consumer" {
		t.Errorf("after %v: code %d %q, want 1008 slow consumer at once", time.Since(start), c.code, c.reason)
	}
	select {
	case <-c.done:
	default:
		t.Error("the socket was not stopped")
	}
	if c.Send(Event{Event: "test:n"}) || len(c.send) != 64 {
		t.Error("a stopped socket takes messages")
	}
	if b := <-c.send; string(b) != `{"event":"test:n","data":0}` {
		t.Errorf("the first message: %s", b)
	}
	if c.Context().Err() == nil {
		t.Error("the context of a stopped socket has not ended")
	}
	stopped := newTestClient(8, nil)
	stopped.stop(websocket.StatusNormalClosure, "")
	if stopped.Send(Event{Event: "test:n"}) || len(stopped.send) != 0 {
		t.Error("a stopped socket with room took a message")
	}
}

// Once the socket is stopped, a message that is still read is not served:
// Day 18's handlers start no AI work for a socket that is closing.
func TestNothingIsServedAfterTheStop(t *testing.T) {
	served := 0
	c := newTestClient(7, Handlers{"test:count": func(context.Context, *Client, Message) { served++ }})
	c.handle(websocket.MessageText, []byte(`{"event":"test:count"}`))
	c.stop(websocket.StatusNormalClosure, "")
	c.handle(websocket.MessageText, []byte(`{"event":"test:count"}`))
	if served != 1 {
		t.Errorf("served %d messages, want only the one before the stop", served)
	}
}

// An event as JSON: data that is nil is {}, and an empty id is left out.
func TestEncode(t *testing.T) {
	for _, tt := range []struct {
		e    Event
		want string
	}{
		{Event{Event: "x"}, `{"event":"x","data":{}}`},
		{Event{Event: "x", ID: "a", Data: []int{1}}, `{"event":"x","id":"a","data":[1]}`},
	} {
		if b, err := encode(tt.e); err != nil || string(b) != tt.want {
			t.Errorf("encode(%+v) = %s, %v; want %s", tt.e, b, err, tt.want)
		}
	}
	if _, err := encode(Event{Event: "x", Data: func() {}}); err == nil {
		t.Error("a func encoded")
	}
}

// stop records the first code only, and wakes the others once.
func TestTheFirstStopWins(t *testing.T) {
	cancelled := 0
	c := &Client{done: make(chan struct{}), cancel: func() { cancelled++ }}
	c.stop(CodeUnauthorized, "token expired")
	c.stop(websocket.StatusNormalClosure, "closed by the client")
	if c.code != CodeUnauthorized || c.reason != "token expired" || cancelled != 1 {
		t.Errorf("code %d %q, cancelled %d times", c.code, c.reason, cancelled)
	}
}

// The server pings: a client that reads answers, and stays; one that
// stops answering is dropped, without a close frame.
func TestKeepAlive(t *testing.T) {
	st := newSocketTest(t, func(d *Deps) {
		d.Options.PingInterval, d.Options.PingTimeout = 50*time.Millisecond, 200*time.Millisecond
	})
	live, _ := st.open(7)
	events := make(chan received, 10)
	go func() {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, b, err := live.Read(ctx) // a Read answers the server's pings
			cancel()
			if err != nil {
				close(events)
				return
			}
			var e received
			_ = json.Unmarshal(b, &e)
			events <- e
		}
	}()
	time.Sleep(600 * time.Millisecond) // a dozen pings
	send(t, live, `{"event":"system:ping","id":"still"}`)
	if e := <-events; e.Event != EventPong || e.ID != "still" {
		t.Errorf("a client that answers the pings: %+v, want it still open", e)
	}

	silent, _ := st.open(8)
	eventually(t, "the silent socket dropped", func() bool { return st.hub.Count() == 1 })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := silent.Read(ctx)
	if err == nil || websocket.CloseStatus(err) != -1 {
		t.Errorf("the silent client reads %v, want the connection gone, without a close frame", err)
	}
	if !strings.Contains(st.logs.String(), `code=1006 reason="no answer to ping"`) {
		t.Errorf("the log does not say why: %s", st.logs.String())
	}
}

// The socket ends when its access token expires: 4401 "token expired",
// and the frontend gets a new ticket.
func TestTheTokenExpires(t *testing.T) {
	st := newSocketTest(t)
	expiresAt := time.Now().Add(time.Second)
	ticket := st.ticket(auth.Principal{UserID: 7, JTI: "jti-short", ExpiresAt: expiresAt})
	conn, _, err := st.dial("?ticket="+ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e := read(t, conn); e.Event != EventReady {
		t.Fatal(e.raw)
	}
	wantClose(t, conn, CodeUnauthorized, "token expired")
	if late := time.Since(expiresAt); late < -50*time.Millisecond || late > 2*time.Second {
		t.Errorf("closed %v after the token expired, want right at it (1 s after the start)", late)
	}
}

// Every SessionCheck the socket asks the blocklist: a logout closes it with
// 4401 "logged out", and a blocklist that cannot be asked with 1011.
func TestTheSessionChecks(t *testing.T) {
	short := func(d *Deps) { d.Options.SessionCheck = 100 * time.Millisecond }
	t.Run("a logout", func(t *testing.T) {
		st := newSocketTest(t, short)
		conn, p := st.open(7)
		send(t, conn, `{"event":"system:ping"}`)
		read(t, conn) // still open after a check or two
		revokedAt := time.Now()
		if err := st.blocks.Revoke(context.Background(), p.JTI, p.ExpiresAt); err != nil {
			t.Fatal(err)
		}
		wantClose(t, conn, CodeUnauthorized, "logged out")
		// A check every 100 ms: about 200 ms at most, 1 s for a slow machine.
		if took := time.Since(revokedAt); took > time.Second {
			t.Errorf("closed %v after the logout, want within about 200 ms", took)
		}
	})
	t.Run("Redis down", func(t *testing.T) {
		st := newSocketTest(t, short)
		conn, _ := st.open(7)
		st.blocks.fail(errRedisDown)
		wantClose(t, conn, websocket.StatusInternalError, "try again later")
	})
}

// CloseAll closes every socket with its code, and Wait returns once all
// have ended; a socket opened after is refused with the same code.
func TestCloseAll(t *testing.T) {
	check := testutil.GoroutineCheck(t, "github.com/aytan04/studya/internal/ws")
	st := newSocketTest(t)
	a, _ := st.open(1)
	b, _ := st.open(2)
	st.hub.CloseAll(websocket.StatusGoingAway, ReasonRestarting)
	wantClose(t, a, websocket.StatusGoingAway, "server restarting")
	wantClose(t, b, websocket.StatusGoingAway, "server restarting")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := st.hub.Wait(ctx); err != nil || st.hub.Count() != 0 {
		t.Fatalf("Wait = %v with %d sockets, want nil and none", err, st.hub.Count())
	}
	p, _ := st.principal(3)
	late, _, err := st.dial("?ticket="+st.ticket(p), nil)
	if err != nil {
		t.Fatal(err)
	}
	wantClose(t, late, websocket.StatusGoingAway, "server restarting")
	check() // no goroutine of the sockets is left
}

// SendToUser reaches every socket of the user, and nobody else's. Data
// that cannot be JSON goes to nobody, and is an error.
func TestSendToUser(t *testing.T) {
	st := newSocketTest(t)
	a1, _ := st.open(1)
	a2, _ := st.open(1)
	b, _ := st.open(2)
	if n, err := st.hub.SendToUser(1, "test:hello", map[string]int{"n": 1}); n != 2 || err != nil {
		t.Errorf("SendToUser = %d, %v; want 2 sockets", n, err)
	}
	for _, conn := range []*websocket.Conn{a1, a2} {
		if e := read(t, conn); e.raw != `{"event":"test:hello","data":{"n":1}}` {
			t.Errorf("user 1 got %s", e.raw)
		}
	}
	send(t, b, `{"event":"system:ping","id":"b"}`)
	if e := read(t, b); e.Event != EventPong {
		t.Errorf("user 2's next message is %s, want only the pong", e.raw)
	}
	if n, err := st.hub.SendToUser(2, "test:empty", nil); n != 1 || err != nil {
		t.Errorf("SendToUser with no data = %d, %v", n, err)
	}
	if e := read(t, b); e.raw != `{"event":"test:empty","data":{}}` {
		t.Errorf("no data: %s, want data {}", e.raw)
	}
	if n, err := st.hub.SendToUser(3, "test:hello", nil); n != 0 || err != nil {
		t.Errorf("a user without sockets: %d, %v", n, err)
	}
	if n, err := st.hub.SendToUser(1, "test:bad", func() {}); n != 0 || err == nil {
		t.Errorf("data that is no JSON: %d, %v; want 0 and an error", n, err)
	}
}

// A write that does not end within WriteTimeout means the client is gone:
// the connection is dropped. This client never reads, so the server's
// writes fill the connection and wait.
func TestAWriteThatHangsDropsTheSocket(t *testing.T) {
	st := newSocketTest(t, func(d *Deps) { d.Options.WriteTimeout = 200 * time.Millisecond })
	st.open(7)
	big := strings.Repeat("x", 1<<20)
	for range 30 { // 30 MB: more than the connection holds, fewer messages than the queue
		if _, err := st.hub.SendToUser(7, "test:big", big); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "the socket dropped", func() bool { return st.hub.Count() == 0 })
	eventually(t, "the drop in the log", func() bool {
		return strings.Contains(st.logs.String(), `code=1006 reason="write timed out"`)
	})
}

// A handler's context ends when its socket ends: Day 18's AI work stops
// with the socket.
func TestAHandlersContextEndsWithTheSocket(t *testing.T) {
	got := make(chan context.Context, 1)
	st := newSocketTest(t, func(d *Deps) {
		d.Handlers["test:keep"] = func(ctx context.Context, c *Client, m Message) {
			got <- ctx
			c.Reply(m, "test:kept", nil)
		}
	})
	conn, _ := st.open(7)
	send(t, conn, `{"event":"test:keep"}`)
	read(t, conn)
	ctx := <-got
	if ctx.Err() != nil {
		t.Fatal("the context ended while the socket is open")
	}
	if err := conn.Close(websocket.StatusNormalClosure, "bye"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Error("the handler's context did not end with the socket")
	}
}

// The socket outlives the request's own context: a deadline that a
// middleware gives every request must not end the socket's work (the
// handlers' context) when it passes. Here it is 100 ms.
func TestARequestDeadlineDoesNotEndTheSocket(t *testing.T) {
	got := make(chan context.Context, 1)
	st := newSocketTest(t, func(d *Deps) {
		d.Handlers["test:keep"] = func(ctx context.Context, c *Client, m Message) {
			got <- ctx
			c.Reply(m, "test:kept", nil)
		}
	})
	r := gin.New()
	r.GET("/chat", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 100*time.Millisecond)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}, st.h.Connect)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	p, _ := st.principal(7)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/chat?ticket="+st.ticket(p),
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {testOrigin}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	if e := read(t, conn); e.Event != EventReady {
		t.Fatalf("first event %s", e.raw)
	}
	time.Sleep(300 * time.Millisecond) // past the request's deadline
	send(t, conn, `{"event":"test:keep","id":"k"}`)
	if e := read(t, conn); e.Event != "test:kept" || e.ID != "k" {
		t.Fatalf("after the deadline: %s", e.raw)
	}
	if hctx := <-got; hctx.Err() != nil {
		t.Errorf("the handler's context ended with the request's deadline: %v", hctx.Err())
	}
}

// One line when a socket opens and one when it closes, with the user, the
// code and how long it was open; never the ticket, the token or what the
// messages said.
func TestTheLogs(t *testing.T) {
	st := newSocketTest(t)
	p, token := st.principal(7)
	ticket := st.ticket(p)
	conn, _, err := st.dial("?ticket="+ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	read(t, conn)
	send(t, conn, `{"event":"test:echo","data":"my secret question"}`)
	read(t, conn)
	if err := conn.Close(websocket.StatusNormalClosure, "bye"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the close in the log", func() bool { return strings.Contains(st.logs.String(), "websocket closed") })
	logs := st.logs.String()
	for _, want := range []string{`msg="websocket connected" user_id=7`, `msg="websocket closed" user_id=7 code=1000 reason="closed by the client" duration=`} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log has no %s:\n%s", want, logs)
		}
	}
	for _, secret := range []string{ticket, token, "my secret question", "bye"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the log holds %q:\n%s", secret, logs)
		}
	}
	refused, _, err := st.dial("?ticket="+ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantClose(t, refused, CodeUnauthorized, "unauthorized")
	eventually(t, "the refusal in the log", func() bool { return strings.Contains(st.logs.String(), "websocket refused") })
	if logs := st.logs.String(); !strings.Contains(logs, `msg="websocket refused" code=4401 reason=unauthorized`) || strings.Contains(logs, ticket) {
		t.Errorf("the refusal's log: %s", logs)
	}
}

// Whichever way a socket ends, every goroutine it started ends too.
func TestNoGoroutineOutlivesItsSocket(t *testing.T) {
	check := testutil.GoroutineCheck(t, "github.com/aytan04/studya/internal/ws")
	st := newSocketTest(t, func(d *Deps) { d.Options.PingInterval = 50 * time.Millisecond })
	closedByClient, _ := st.open(1)
	expiring := st.ticket(auth.Principal{UserID: 2, JTI: "jti-2", ExpiresAt: time.Now().Add(200 * time.Millisecond)})
	expires, _, err := st.dial("?ticket="+expiring, nil)
	if err != nil {
		t.Fatal(err)
	}
	read(t, expires)
	dropped, _ := st.open(3)
	flooded, _ := st.open(4)
	if err := closedByClient.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	wantClose(t, expires, CodeUnauthorized, "token expired")
	_ = dropped.CloseNow() // no close frame: the connection just goes
	for range messageBurst + maxStrikes {
		send(t, flooded, `{"event":"system:ping"}`)
	}
	wantClose(t, flooded, websocket.StatusPolicyViolation, "too many messages")
	eventually(t, "no socket left", func() bool { return st.hub.Count() == 0 })
	check()
}

// Two sockets of one user that open at the same moment cannot both take its
// last place.
func TestTheLimitHoldsForSocketsOpenedTogether(t *testing.T) {
	st := newSocketTest(t, func(d *Deps) { d.Hub = NewHub(1, 100) })
	tickets := make([]string, 8)
	for i := range tickets {
		p, _ := st.principal(7)
		tickets[i] = st.ticket(p)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	opened := 0
	for _, ticket := range tickets {
		wg.Go(func() {
			conn, _, err := st.dial("?ticket="+ticket, nil)
			if err != nil {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, b, err := conn.Read(ctx)
			if err == nil && strings.Contains(string(b), EventReady) {
				mu.Lock()
				opened++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if opened != 1 || st.hub.Count() != 1 {
		t.Errorf("%d sockets opened, %d in the hub; want 1", opened, st.hub.Count())
	}
}

// The ticket route answers 201 {ticket, expiresIn}; Redis down is a 503.
func TestTheTicketRoute(t *testing.T) {
	st := newSocketTest(t)
	_, token := st.principal(7)
	post := func(token string) (*http.Response, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, st.base+"/ticket", nil)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var body map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return resp, body
	}
	resp, body := post(token)
	data, _ := body["data"].(map[string]any)
	ticket, _ := data["ticket"].(string)
	if resp.StatusCode != http.StatusCreated || len(data) != 2 || len(ticket) != ticketLength || data["expiresIn"] != float64(30) {
		t.Fatalf("POST answered %d %v", resp.StatusCode, body)
	}
	conn, _, err := st.dial("?ticket="+ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e := read(t, conn); e.Event != EventReady || !strings.Contains(string(e.Data), `"userId":7`) {
		t.Errorf("the route's ticket opens %s", e.raw)
	}
	if resp, _ := post(""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without a token: %d", resp.StatusCode)
	}
	st.redis.Close()
	if resp, body := post(token); resp.StatusCode != http.StatusServiceUnavailable || body["message"] != "Service temporarily unavailable" {
		t.Errorf("with Redis down: %d %v", resp.StatusCode, body)
	}
}

// Register checks the limits and adds under one lock; Unregister frees the
// place; after CloseAll, Register refuses all.
func TestHubRegister(t *testing.T) {
	h := NewHub(2, 3)
	client := func(userID int64) *Client {
		return &Client{UserID: userID, done: make(chan struct{}), cancel: func() {}}
	}
	a, b := client(1), client(1)
	for _, c := range []*Client{a, b, client(2)} {
		if err := h.Register(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.Register(client(1)); !errors.Is(err, ErrTooManySockets) {
		t.Errorf("a third of user 1: %v", err)
	}
	if err := h.Register(client(3)); !errors.Is(err, ErrTooManySockets) {
		t.Errorf("a fourth in all: %v", err)
	}
	h.Unregister(a)
	h.Unregister(a) // twice does nothing
	if h.Count() != 2 {
		t.Errorf("Count %d, want 2", h.Count())
	}
	if err := h.Register(client(3)); err != nil {
		t.Errorf("after one left: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := h.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Wait with sockets open = %v, want the deadline", err)
	}
	h.CloseAll(websocket.StatusGoingAway, ReasonRestarting)
	if b.code != websocket.StatusGoingAway || b.reason != ReasonRestarting {
		t.Errorf("CloseAll stopped b with %d %q", b.code, b.reason)
	}
	if err := h.Register(client(4)); !errors.Is(err, ErrClosing) {
		t.Errorf("after CloseAll: %v", err)
	}
	for _, d := range []*Hub{NewHub(0, 0), NewHub(-1, -1)} {
		if d.maxPerUser != 5 || d.maxTotal != 1000 {
			t.Errorf("the defaults: %d, %d; want 5 and 1000", d.maxPerUser, d.maxTotal)
		}
	}
	if err := NewHub(0, 0).Wait(context.Background()); err != nil {
		t.Errorf("Wait on an empty hub: %v", err)
	}
	// A user whose last socket ends is forgotten: the map does not grow
	// with every user who ever opened one.
	gone := NewHub(0, 0)
	c := client(9)
	if err := gone.Register(c); err != nil {
		t.Fatal(err)
	}
	gone.Unregister(c)
	if len(gone.users) != 0 || gone.Count() != 0 {
		t.Errorf("after the last socket: %d users, %d sockets", len(gone.users), gone.Count())
	}
}

// Work that a handler starts with Go keeps its socket in the hub until it
// ends: its ctx ends with the socket, and the hub's Wait, the server's
// shutdown, waits until the work has saved what it did.
func TestTheSocketWaitsForItsWork(t *testing.T) {
	check := testutil.GoroutineCheck(t, "github.com/aytan04/studya/internal/ws")
	saved := make(chan time.Time, 2)
	st := newSocketTest(t, func(d *Deps) {
		d.Handlers["test:work"] = func(_ context.Context, c *Client, m Message) {
			c.Go(func(ctx context.Context) {
				c.Reply(m, "test:started", nil)
				<-ctx.Done()                       // the socket ended
				time.Sleep(200 * time.Millisecond) // saving what it did
				saved <- time.Now()
			})
		}
	})
	conn, _ := st.open(7)
	send(t, conn, `{"event":"test:work"}`)
	if e := read(t, conn); e.Event != "test:started" {
		t.Fatalf("got %s, want test:started", e.raw)
	}
	if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if n := st.hub.Count(); n != 1 {
		t.Errorf("%d sockets in the hub while the work saves, want 1", n)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := st.hub.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-saved:
	default:
		t.Error("Wait returned before the work had saved")
	}

	// The server's shutdown: CloseAll ends the work's ctx, Wait waits for it.
	other, _ := st.open(8)
	send(t, other, `{"event":"test:work"}`)
	read(t, other)
	answered := make(chan struct{})
	go func() { // the client reads, so it answers the close
		defer close(answered)
		_, _, _ = other.Read(context.Background())
	}()
	start := time.Now()
	st.hub.CloseAll(websocket.StatusGoingAway, ReasonRestarting)
	if err := st.hub.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Errorf("Wait took %v, want the 200 ms of the work at least", d)
	}
	select {
	case <-saved:
	default:
		t.Error("Wait returned before the work had saved")
	}
	<-answered
	check()
}

// A panic in a handler's work is logged with its stack, and closes that
// socket with 1011 "server error"; the server goes on serving.
func TestAPanicInTheWorkClosesOnlyItsSocket(t *testing.T) {
	st := newSocketTest(t, func(d *Deps) {
		d.Handlers["test:boom"] = func(_ context.Context, c *Client, _ Message) {
			c.Go(func(context.Context) { panic("a bug in the work") })
		}
	})
	conn, _ := st.open(7)
	send(t, conn, `{"event":"test:boom"}`)
	wantClose(t, conn, websocket.StatusInternalError, "server error")
	if logs := st.logs.String(); !strings.Contains(logs, `msg="websocket work panicked" user_id=7 panic="a bug in the work" stack="goroutine `) {
		t.Errorf("the log has no panic with its stack:\n%s", logs)
	}
	other, _ := st.open(8)
	send(t, other, `{"event":"system:ping","id":"x"}`)
	if e := read(t, other); e.Event != EventPong {
		t.Errorf("after the panic: %s, want the server to go on", e.raw)
	}
}
