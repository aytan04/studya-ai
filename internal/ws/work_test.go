package ws

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/aytan04/studya/internal/observability/sentrytest"
	"github.com/aytan04/studya/internal/testutil"
)

// The tests of the hub's work: Go and StopWork.

// workKey is the key of a value that a test puts in Go's ctx.
type workKey struct{}

// Go's work keeps the values of the ctx it got, but not its end: it runs
// on until StopWork ends it.
func TestHubWorkKeepsTheValuesButNotTheEnd(t *testing.T) {
	check := testutil.GoroutineCheck(t, "github.com/aytan04/studya/internal/ws.(*Hub)")
	h := NewHub(0, 0, nil)
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), workKey{}, "request-7"))
	started := make(chan context.Context, 1)
	if !h.Go(ctx, func(ctx context.Context) {
		started <- ctx
		<-ctx.Done()
	}) {
		t.Fatal("Go refused work before StopWork")
	}
	work := <-started
	if v, _ := work.Value(workKey{}).(string); v != "request-7" {
		t.Errorf("the work's ctx has %q, want the value of Go's ctx", v)
	}
	cancel() // the socket ends
	time.Sleep(50 * time.Millisecond)
	if work.Err() != nil || h.Working() != 1 {
		t.Fatalf("the work ended with Go's ctx (err %v, %d working)", work.Err(), h.Working())
	}
	cut, err := h.StopWork(20*time.Millisecond, 5*time.Second)
	if cut != 1 || err != nil || work.Err() == nil || h.Working() != 0 {
		t.Errorf("StopWork = %d, %v (work ctx %v, %d working); want 1 stopped, ended", cut, err, work.Err(), h.Working())
	}
	check()
}

// StopWork gives the running work grace to end by itself, refuses new work
// from its start, then ends the work's context, and waits for it to save.
func TestStopWork(t *testing.T) {
	check := testutil.GoroutineCheck(t, "github.com/aytan04/studya/internal/ws.(*Hub)")
	h := NewHub(0, 0, nil)
	quick := make(chan struct{})
	h.Go(context.Background(), func(context.Context) { <-quick })
	saved := make(chan time.Time, 1)
	h.Go(context.Background(), func(ctx context.Context) {
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond) // saving what it did
		saved <- time.Now()
	})
	if n := h.Working(); n != 2 {
		t.Fatalf("%d working, want 2", n)
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		close(quick) // the first one ends within grace
	}()
	start := time.Now()
	cut, err := h.StopWork(200*time.Millisecond, 5*time.Second)
	took := time.Since(start)
	if cut != 1 || err != nil {
		t.Errorf("StopWork = %d, %v; want the one that was still running, no error", cut, err)
	}
	select {
	case at := <-saved:
		if at.Before(start.Add(200 * time.Millisecond)) {
			t.Errorf("the work's ctx ended %v after the start, before the grace of 200ms", at.Sub(start))
		}
	default:
		t.Error("StopWork returned before the work had saved")
	}
	if took < 300*time.Millisecond || took > 3*time.Second {
		t.Errorf("StopWork took %v, want the grace and the save: about 300ms", took)
	}
	ran := false
	if h.Go(context.Background(), func(context.Context) { ran = true }) || ran {
		t.Error("Go took new work after StopWork")
	}
	check()
}

// Work that ends by itself within grace is not cut: StopWork returns 0 at
// once. Work that does not end even after wait is an error.
func TestStopWorkEnds(t *testing.T) {
	h := NewHub(0, 0, nil)
	if cut, err := h.StopWork(time.Hour, time.Hour); cut != 0 || err != nil {
		t.Errorf("with no work: %d, %v", cut, err)
	}

	h = NewHub(0, 0, nil)
	h.Go(context.Background(), func(context.Context) { time.Sleep(20 * time.Millisecond) })
	start := time.Now()
	if cut, err := h.StopWork(5*time.Second, 5*time.Second); cut != 0 || err != nil || time.Since(start) > 2*time.Second {
		t.Errorf("work that ends in grace: %d, %v after %v; want 0 at once", cut, err, time.Since(start))
	}

	h = NewHub(0, 0, nil)
	stuck := make(chan struct{})
	h.Go(context.Background(), func(context.Context) { <-stuck }) // ignores its ctx
	cut, err := h.StopWork(10*time.Millisecond, 50*time.Millisecond)
	if cut != 1 || err == nil || !strings.Contains(err.Error(), "1 of the hub's work had not ended") {
		t.Errorf("work that never ends: %d, %v; want 1 and an error", cut, err)
	}
	close(stuck)
}

// A panic in the work is logged with its stack; the hub counts that work as
// ended, and takes more.
func TestAPanicInTheHubsWork(t *testing.T) {
	events := sentrytest.Start(t)
	logs := &syncBuffer{}
	h := NewHub(0, 0, slog.New(slog.NewTextHandler(logs, nil)))
	h.Go(context.Background(), func(context.Context) { panic("a bug in the work") })
	eventually(t, "the panic's end", func() bool { return h.Working() == 0 })
	if line := logs.String(); !strings.Contains(line, `msg="websocket work panicked" panic="a bug in the work" stack="goroutine `) {
		t.Errorf("the log has no panic with its stack:\n%s", line)
	}
	if e := events.One(t); e.Tags["component"] != "websocket" || e.Message != "a bug in the work" {
		t.Errorf("the event: tags %v, message %q", e.Tags, e.Message)
	}
	done := make(chan struct{})
	if !h.Go(context.Background(), func(context.Context) { close(done) }) {
		t.Fatal("the hub took no more work after a panic")
	}
	<-done
}

// The work of a socket's message goes on when the socket is gone: the
// student closed the tab, and the answer is still written. CloseAll does
// not end it; StopWork does.
func TestTheWorkOutlivesItsSocket(t *testing.T) {
	ended := make(chan error, 1)
	st := newSocketTest(t, func(d *Deps) {
		hub := d.Hub
		d.Handlers["test:work"] = func(ctx context.Context, c *Client, m Message) {
			hub.Go(ctx, func(ctx context.Context) {
				c.Reply(m, "test:started", nil)
				<-ctx.Done()
				ended <- ctx.Err()
			})
		}
	})
	conn, _ := st.open(7)
	send(t, conn, `{"event":"test:work","id":"w"}`)
	if e := read(t, conn); e.Event != "test:started" || e.ID != "w" {
		t.Fatalf("got %s, want test:started", e.raw)
	}
	if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the socket out of the hub", func() bool { return st.hub.Count() == 0 })
	st.hub.CloseAll(websocket.StatusGoingAway, ReasonRestarting)
	select {
	case err := <-ended:
		t.Fatalf("the work ended with its socket: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if cut, err := st.hub.StopWork(10*time.Millisecond, 5*time.Second); cut != 1 || err != nil {
		t.Errorf("StopWork = %d, %v", cut, err)
	}
	if err := <-ended; err != context.Canceled {
		t.Errorf("the work's ctx ended with %v, want context.Canceled", err)
	}
}
