package testutil

import (
	"strings"
	"testing"
)

// parkedUntil keeps its goroutine until release is closed. Its name is what
// the checks below look for.
func parkedUntil(release chan struct{}, started chan<- struct{}) {
	started <- struct{}{}
	<-release
}

const parked = "github.com/aytan04/studya/internal/testutil.parkedUntil"

// start starts n goroutines in parkedUntil, and returns once they all run.
func start(n int, release chan struct{}) {
	started := make(chan struct{})
	for range n {
		go parkedUntil(release, started)
	}
	for range n {
		<-started
	}
}

// inOwnGoroutine runs fn in a goroutine of its own and waits for it: a
// fakeT's Fatalf stops the goroutine that calls it, as the real one does.
func inOwnGoroutine(fn func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	<-done
}

// A goroutine that is still running fails the check, which shows its stack;
// once it has ended, the check passes. The check reports to the testing.TB
// that GoroutineCheck got, here a fakeT.
func TestGoroutineCheck(t *testing.T) {
	release := make(chan struct{})
	f := &fakeT{TB: t}
	check := GoroutineCheck(f, parked)
	start(2, release)
	if n := len(goroutinesIn(parked)); n != 2 {
		t.Fatalf("goroutinesIn found %d, want 2", n)
	}
	if g := try(t, func(tb testing.TB) { GoroutineCheck(tb, "nothing.like.this")() }); g.failed {
		t.Errorf("a prefix that no goroutine has failed: %s", g.message)
	}

	inOwnGoroutine(check)
	if !f.failed || !strings.Contains(f.message, "2 goroutines in "+parked+" are still running, 0 before") ||
		!strings.Contains(f.message, parked+"(") {
		t.Errorf("two goroutines left: failed %v, %q", f.failed, f.message)
	}

	close(release)
	f.failed, f.message = false, ""
	inOwnGoroutine(check)
	if f.failed {
		t.Errorf("after the goroutines ended: %s", f.message)
	}
}

// Goroutines that ran before the check are not counted against it.
func TestGoroutineCheckCountsOnlyNewOnes(t *testing.T) {
	old, release := make(chan struct{}), make(chan struct{})
	defer close(old)
	start(1, old)
	f := &fakeT{TB: t}
	check := GoroutineCheck(f, parked)
	start(1, release)
	close(release)
	inOwnGoroutine(check)
	if f.failed {
		t.Errorf("one goroutine that ran before the check: %s", f.message)
	}
}
