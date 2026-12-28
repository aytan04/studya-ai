package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/fakeai"
	"github.com/aytan04/studya/internal/config"
	"github.com/aytan04/studya/internal/server/servertest"
)

// AI_PROVIDER=fake gives package fakeai's stand-ins, and a warning at
// startup that says so.
func TestNewAIFake(t *testing.T) {
	var logs bytes.Buffer
	model, files, err := newAI(context.Background(), &config.Config{AIProvider: config.AIProviderFake}, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := model.(*fakeai.Generator); !ok {
		t.Errorf("the model is a %T, want a *fakeai.Generator", model)
	}
	if _, ok := files.(*fakeai.FileStore); !ok {
		t.Errorf("the file store is a %T, want a *fakeai.FileStore", files)
	}
	if got := logs.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "AI_PROVIDER=fake: EVERY AI ANSWER IS MADE UP") {
		t.Errorf("the logs: %s; want the warning", got)
	}
}

// AI_PROVIDER=gemini gives one Gemini client for both. Without a key it
// sends nothing, and a warning says the Gemini steps are skipped.
func TestNewAIGeminiWithoutAKey(t *testing.T) {
	var logs bytes.Buffer
	cfg := &config.Config{AIProvider: config.AIProviderGemini, GeminiModel: "gemini-3.1-flash-lite"}
	model, files, err := newAI(context.Background(), cfg, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	gemini, ok := model.(*ai.Gemini)
	if !ok || files != ai.FileStore(gemini) || gemini.Configured() {
		t.Errorf("got %T and %T; want one Gemini client, without a key", model, files)
	}
	if got := logs.String(); !strings.Contains(got, "GEMINI_API_KEY is not set") || strings.Contains(got, "AI_PROVIDER=fake") {
		t.Errorf("the logs: %s; want the warning about the key only", got)
	}
}

// openSocket opens a socket on srv as user 42, and reads its system:ready.
func openSocket(t *testing.T, srv *servertest.Server) *websocket.Conn {
	t.Helper()
	conn, _, err := srv.Socket(t, "", http.Header{"Authorization": {"Bearer " + srv.Token(t, 42)}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, b, err := conn.Read(ctx); err != nil || !strings.Contains(string(b), "system:ready") {
		t.Fatalf("the first message: %s, %v", b, err)
	}
	return conn
}

// closeSockets closes every socket with 1001 "server restarting" and waits
// for them; from then on the hub refuses new ones the same way.
func TestCloseSockets(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	conn := openSocket(t, srv)
	closed := make(chan error, 1)
	go func() { // the client reads, so it answers the server's close
		_, _, err := conn.Read(context.Background())
		closed <- err
	}()
	closeSockets(srv.Hub, 5*time.Second, slog.New(slog.DiscardHandler))
	if n := srv.Hub.Count(); n != 0 {
		t.Errorf("%d sockets open after closeSockets, want none: it waits for them", n)
	}
	select {
	case err := <-closed:
		if websocket.CloseStatus(err) != websocket.StatusGoingAway || !strings.Contains(err.Error(), "server restarting") {
			t.Errorf("the socket ended with %v, want 1001 server restarting", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the socket did not close")
	}
	late, _, err := srv.Socket(t, "", http.Header{"Authorization": {"Bearer " + srv.Token(t, 43)}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := late.Read(ctx); websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Errorf("a socket after closeSockets: %v, want 1001", err)
	}
}

// closeSockets waits no longer than it is told. This client does not read,
// so it never answers the close; a warning says that a socket was left.
func TestCloseSocketsWaitsNoLonger(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	openSocket(t, srv)
	var logs bytes.Buffer
	start := time.Now()
	closeSockets(srv.Hub, 200*time.Millisecond, slog.New(slog.NewTextHandler(&logs, nil)))
	if took := time.Since(start); took < 200*time.Millisecond || took > 2*time.Second {
		t.Errorf("closeSockets took %v, want about 200ms", took)
	}
	if got := logs.String(); !strings.Contains(got, `msg="closing the WebSockets" open=1 wait=200ms`) ||
		!strings.Contains(got, `level=WARN msg="some WebSockets were still closing" open=1`) {
		t.Errorf("the logs: %s", got)
	}
}

// stopAnswers gives the answers being written their grace, then stops the
// rest, and says so in the log; from then on the hub takes no new one. An
// answer that ends within the grace is not cut.
func TestStopAnswers(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	quick, slow := make(chan error, 1), make(chan error, 1)
	srv.Hub.Go(context.Background(), func(ctx context.Context) {
		select {
		case <-time.After(50 * time.Millisecond):
			quick <- nil
		case <-ctx.Done():
			quick <- ctx.Err()
		}
	})
	srv.Hub.Go(context.Background(), func(ctx context.Context) {
		<-ctx.Done()
		slow <- ctx.Err()
	})
	var logs bytes.Buffer
	start := time.Now()
	stopAnswers(srv.Hub, 300*time.Millisecond, slog.New(slog.NewTextHandler(&logs, nil)))
	if took := time.Since(start); took < 300*time.Millisecond || took > 3*time.Second {
		t.Errorf("stopAnswers took %v, want the grace of 300ms", took)
	}
	if err := <-quick; err != nil {
		t.Errorf("the answer that ended in its grace was cut: %v", err)
	}
	if err := <-slow; err != context.Canceled {
		t.Errorf("the slow answer ended with %v, want context.Canceled", err)
	}
	if got := logs.String(); !strings.Contains(got, `msg="stopping the AI answers" running=2 grace=300ms`) ||
		!strings.Contains(got, `level=WARN msg="AI answers were stopped by the shutdown" stopped=1`) {
		t.Errorf("the logs: %s", got)
	}
	if srv.Hub.Go(context.Background(), func(context.Context) {}) {
		t.Error("the hub took new work after stopAnswers")
	}
}

// With no answer being written, stopAnswers returns at once, and warns of
// nothing.
func TestStopAnswersWithNone(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	var logs bytes.Buffer
	start := time.Now()
	stopAnswers(srv.Hub, 5*time.Second, slog.New(slog.NewTextHandler(&logs, nil)))
	if took := time.Since(start); took > time.Second || strings.Contains(logs.String(), "WARN") {
		t.Errorf("stopAnswers took %v, logs %s", took, logs.String())
	}
}
