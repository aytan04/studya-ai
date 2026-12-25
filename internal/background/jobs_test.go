package background

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/testutil"
)

// Wait returns once every job has ended, and not before.
func TestWaitWaitsForTheJobs(t *testing.T) {
	var jobs Jobs
	var done atomic.Int32
	for range 3 {
		jobs.Run(func() {
			time.Sleep(50 * time.Millisecond)
			done.Add(1)
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := jobs.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if n := done.Load(); n != 3 {
		t.Errorf("Wait returned when %d of the 3 jobs were done", n)
	}
}

// A job that does not end in time makes Wait return ctx's error. The job
// goes on, and a later Wait still waits for it.
func TestWaitStopsAtItsDeadline(t *testing.T) {
	var jobs Jobs
	release := make(chan struct{})
	jobs.Run(func() { <-release })
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := jobs.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait = %v, want the deadline's error", err)
	}
	close(release)
	if err := jobs.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Once Wait has been called, the server is stopping: Run then does its work
// at once, in the caller's goroutine, so nothing has to wait for it.
func TestRunAfterWaitRunsAtOnce(t *testing.T) {
	var jobs Jobs
	if err := jobs.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	var ran atomic.Bool
	jobs.Run(func() { ran.Store(true) })
	if !ran.Load() {
		t.Error("Run after Wait returned before its work ran")
	}
}

// Requests may start jobs while the server begins to stop. Every job runs
// once, and none is lost: Wait waits for those that started before it, and
// the others run at once. With -race, this also shows that Run and Wait
// share the jobs safely.
func TestRunAndWaitAtTheSameTime(t *testing.T) {
	var jobs Jobs
	var ran atomic.Int32
	var requests sync.WaitGroup
	for range 50 {
		requests.Go(func() { jobs.Run(func() { ran.Add(1) }) })
	}
	if err := jobs.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	requests.Wait()
	if n := ran.Load(); n != 50 {
		t.Errorf("%d of the 50 jobs ran", n)
	}
}

// slowJob is a job with a name of its own, for GoroutineCheck.
func slowJob() { time.Sleep(20 * time.Millisecond) }

// Once Wait has returned, no goroutine of a job is left.
func TestNoGoroutineIsLeft(t *testing.T) {
	check := testutil.GoroutineCheck(t, "github.com/aytan04/studya/internal/background.slowJob")
	var jobs Jobs
	for range 3 {
		jobs.Run(slowJob)
	}
	if err := jobs.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	check()
}
