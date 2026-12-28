package ai

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// funcGenerator is a Generator that runs its three functions.
type funcGenerator struct {
	text   func(ctx context.Context, req Request) (string, error)
	json   func(ctx context.Context, req Request, schema *Schema, out any) error
	stream func(ctx context.Context, req Request, onChunk func(string) error) (StreamResult, error)
}

func (g funcGenerator) GenerateText(ctx context.Context, req Request) (string, error) {
	return g.text(ctx, req)
}

func (g funcGenerator) GenerateJSON(ctx context.Context, req Request, schema *Schema, out any) error {
	return g.json(ctx, req, schema, out)
}

func (g funcGenerator) StreamText(ctx context.Context, req Request, onChunk func(string) error) (StreamResult, error) {
	return g.stream(ctx, req, onChunk)
}

// gate is a Generator whose calls wait until open is closed. Each call sends
// on started when it begins, and running counts the calls that run.
type gate struct {
	open    chan struct{}
	started chan struct{}
	running atomic.Int32
	most    atomic.Int32 // the most calls that ran at the same time
}

func newGate() *gate {
	return &gate{open: make(chan struct{}), started: make(chan struct{}, 100)}
}

func (g *gate) generator() Generator {
	wait := func() {
		n := g.running.Add(1)
		defer g.running.Add(-1)
		for m := g.most.Load(); n > m && !g.most.CompareAndSwap(m, n); m = g.most.Load() {
		}
		g.started <- struct{}{}
		<-g.open
	}
	return funcGenerator{
		text: func(context.Context, Request) (string, error) { wait(); return "text", nil },
		json: func(context.Context, Request, *Schema, any) error { wait(); return nil },
		stream: func(context.Context, Request, func(string) error) (StreamResult, error) {
			wait()
			return StreamResult{Text: "text", FinishReason: "STOP"}, nil
		},
	}
}

// Ten calls at once, through a limit of 3: three run, the others wait, and
// all of them end once the first ones do.
func TestConcurrencyLimitRunsAtMostNCalls(t *testing.T) {
	g := newGate()
	limited := WithConcurrencyLimit(g.generator(), 3)
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			var err error
			if i%2 == 0 {
				_, err = limited.GenerateText(context.Background(), Request{Prompt: "p"})
			} else {
				err = limited.GenerateJSON(context.Background(), Request{Prompt: "p"}, &Schema{Type: TypeString}, new(string))
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	for range 3 {
		<-g.started
	}
	select {
	case <-g.started:
		t.Fatal("a fourth call started while three ran")
	case <-time.After(50 * time.Millisecond):
	}
	close(g.open)
	wg.Wait()
	if most := g.most.Load(); most != 3 {
		t.Errorf("at most %d calls ran at the same time, want 3", most)
	}
}

// A call gets gen's own answer: what it asked reaches gen unchanged, and
// what gen returns comes back.
func TestConcurrencyLimitPassesCallsThrough(t *testing.T) {
	failure := errors.New("refused")
	schema := &Schema{Type: TypeString}
	var gotReq Request
	var gotSchema *Schema
	var gotOut any
	limited := WithConcurrencyLimit(funcGenerator{
		text: func(_ context.Context, req Request) (string, error) {
			gotReq = req
			return "the answer", failure
		},
		json: func(_ context.Context, req Request, s *Schema, out any) error {
			gotReq, gotSchema, gotOut = req, s, out
			*out.(*string) = "filled"
			return nil
		},
	}, 2)

	req := Request{System: "s", Prompt: "p", FileURIs: []FileRef{{URI: "u", MIMEType: "application/pdf"}}, MaxOutputTokens: 7}
	text, err := limited.GenerateText(context.Background(), req)
	if text != "the answer" || err != failure || gotReq.Prompt != "p" || gotReq.FileURIs[0].URI != "u" || gotReq.MaxOutputTokens != 7 {
		t.Errorf("GenerateText = %q, %v, asked %+v", text, err, gotReq)
	}
	var out string
	if err := limited.GenerateJSON(context.Background(), req, schema, &out); err != nil || out != "filled" ||
		gotSchema != schema || gotOut != &out || gotReq.System != "s" {
		t.Errorf("GenerateJSON = %v, out %q, schema %p (want %p), out %v", err, out, gotSchema, schema, gotOut)
	}
}

// A call that waits for a place stops when its context ends: a deadline is
// ErrUnavailable, like a timeout of the API, and a cancel stays a cancel.
// Neither reaches gen.
func TestConcurrencyLimitStopsWaitingWhenTheContextEnds(t *testing.T) {
	g := newGate()
	limited := WithConcurrencyLimit(g.generator(), 1)
	first := make(chan struct{})
	go func() {
		defer close(first)
		_, _ = limited.GenerateText(context.Background(), Request{Prompt: "first"})
	}()
	<-g.started // the one place is taken

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := limited.GenerateText(ctx, Request{Prompt: "p"})
	if !errors.Is(err, ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) || ErrorClass(err) != "unavailable" {
		t.Errorf("after the deadline: err = %v, want ErrUnavailable with context.DeadlineExceeded", err)
	}

	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	err = limited.GenerateJSON(ctx, Request{Prompt: "p"}, &Schema{Type: TypeString}, new(string))
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnavailable) {
		t.Errorf("after a cancel: err = %v, want context.Canceled alone", err)
	}

	close(g.open)
	<-first
	if n := len(g.started); n != 0 {
		t.Errorf("%d calls that stopped waiting ran after all", n)
	}
}

// A context that has ended gets no place, even while one is free. (Without
// the check, select would take the free place about half of the time.)
func TestConcurrencyLimitWithAContextThatEnded(t *testing.T) {
	calls := 0
	limited := WithConcurrencyLimit(funcGenerator{
		text: func(context.Context, Request) (string, error) { calls++; return "", nil },
		json: func(context.Context, Request, *Schema, any) error { calls++; return nil },
	}, 3)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 20 {
		if _, err := limited.GenerateText(ctx, Request{Prompt: "p"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if err := limited.GenerateJSON(ctx, Request{Prompt: "p"}, &Schema{Type: TypeString}, new(string)); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	}
	if calls != 0 {
		t.Errorf("%d calls reached gen, want none", calls)
	}
}

// A call gives its place back when it ends, even with an error or a panic.
func TestConcurrencyLimitGivesThePlaceBack(t *testing.T) {
	failure := errors.New("refused")
	limited := WithConcurrencyLimit(funcGenerator{
		text: func(context.Context, Request) (string, error) { return "", failure },
		json: func(context.Context, Request, *Schema, any) error { panic("the model panicked") },
	}, 1)
	if _, err := limited.GenerateText(context.Background(), Request{Prompt: "p"}); err != failure {
		t.Fatalf("err = %v, want gen's error", err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = limited.GenerateJSON(context.Background(), Request{Prompt: "p"}, &Schema{Type: TypeString}, new(string))
	}()
	// With the place still taken, this call would wait until its deadline.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := limited.GenerateText(ctx, Request{Prompt: "p"}); err != failure {
		t.Errorf("the next call: err = %v, want gen's error (it ran)", err)
	}
}

// A limit below 1 is a limit of 1.
func TestConcurrencyLimitOfZero(t *testing.T) {
	for _, n := range []int{0, -3} {
		l, ok := WithConcurrencyLimit(funcGenerator{}, n).(*limitedGenerator)
		if !ok || cap(l.places) != 1 {
			t.Errorf("n = %d: %d places, want 1", n, cap(l.places))
		}
	}
}

// A stream holds its place until it ends: through a limit of 1, a call that
// comes while a stream is still being written waits for its end, and runs
// then. The stream's chunks, result and error pass through as they are.
func TestConcurrencyLimitHoldsThePlaceForTheWholeStream(t *testing.T) {
	release, firstOut := make(chan struct{}), make(chan struct{})
	errCut := errors.New("cut off")
	inner := funcGenerator{
		text: func(context.Context, Request) (string, error) { return "text", nil },
		stream: func(_ context.Context, _ Request, onChunk func(string) error) (StreamResult, error) {
			_ = onChunk("first")
			close(firstOut)
			<-release // the answer is still being written
			_ = onChunk(" second")
			return StreamResult{Text: "first second", FinishReason: "MAX_TOKENS"}, errCut
		},
	}
	limited := WithConcurrencyLimit(inner, 1)
	type outcome struct {
		res    StreamResult
		err    error
		chunks []string
	}
	done := make(chan outcome, 1)
	go func() {
		var chunks []string
		res, err := limited.StreamText(context.Background(), Request{Prompt: "p"}, collect(&chunks))
		done <- outcome{res, err, chunks}
	}()
	<-firstOut
	waited := make(chan string, 1)
	go func() {
		s, _ := limited.GenerateText(context.Background(), Request{Prompt: "p"})
		waited <- s
	}()
	select {
	case <-waited:
		t.Fatal("a call ran while a stream held the only place")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	got := <-done
	if !errors.Is(got.err, errCut) || got.res.Text != "first second" || got.res.FinishReason != "MAX_TOKENS" ||
		!slices.Equal(got.chunks, []string{"first", " second"}) {
		t.Errorf("the stream: %+v, %v, %q; want it passed through", got.res, got.err, got.chunks)
	}
	select {
	case s := <-waited:
		if s != "text" {
			t.Errorf("the waiting call: %q", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting call never ran: the stream kept its place")
	}
}

// A stream that waits for a place stops waiting when its ctx ends, as the
// other calls do, and never reaches the model.
func TestConcurrencyLimitStreamStopsWaiting(t *testing.T) {
	g := newGate()
	limited := WithConcurrencyLimit(g.generator(), 1)
	go func() { _, _ = limited.GenerateText(context.Background(), Request{Prompt: "p"}) }()
	<-g.started
	defer close(g.open)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := limited.StreamText(ctx, Request{Prompt: "p"}, func(string) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled while waiting: %v, want context.Canceled", err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := limited.StreamText(ctx, Request{Prompt: "p"}, func(string) error { return nil }); !errors.Is(err, ErrUnavailable) {
		t.Errorf("past the deadline while waiting: %v, want ErrUnavailable", err)
	}
	if n := g.most.Load(); n != 1 {
		t.Errorf("%d calls ran at once, want 1: the waiting streams never ran", n)
	}
}
