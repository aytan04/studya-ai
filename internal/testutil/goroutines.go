package testutil

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

// GoroutineCheck counts the goroutines that are running code whose name
// starts with prefix, a package path and more, such as
// "github.com/aytan04/studya/internal/resource.(*Processor)". It returns a
// function that fails the test if, within 2 seconds, more of them are
// running than at that count: the goroutines that the code in between
// started have not all ended. Call it before starting the code, and the
// function after stopping it:
//
//	check := testutil.GoroutineCheck(t, "github.com/aytan04/studya/internal/resource.(*Processor)")
//	p.Start(ctx)
//	…
//	p.Stop(ctx)
//	check()
//
// It looks at every goroutine of the test binary, so it is sure only in a
// test that runs alone (no t.Parallel).
func GoroutineCheck(t testing.TB, prefix string) func() {
	t.Helper()
	before := len(goroutinesIn(prefix))
	return func() {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			left := goroutinesIn(prefix)
			if len(left) <= before {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d goroutines in %s are still running, %d before:\n\n%s",
					len(left), prefix, before, strings.Join(left, "\n\n"))
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// goroutinesIn returns the stack of each goroutine but the caller's that has
// a function whose name starts with prefix.
func goroutinesIn(prefix string) []string {
	buf := make([]byte, 64<<10)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	var found []string
	// A blank line ends each goroutine, and the first one is the caller's.
	for _, g := range strings.Split(string(buf), "\n\n")[1:] {
		// After the "goroutine 7 [chan receive]:" line, a line of a function
		// starts at the left; the line of its file starts with a tab.
		for _, line := range strings.Split(g, "\n")[1:] {
			if strings.HasPrefix(line, prefix) {
				found = append(found, g)
				break
			}
		}
	}
	return found
}
