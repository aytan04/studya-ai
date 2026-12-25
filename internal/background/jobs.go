// Package background runs the work that a response does not wait for, such
// as sending an email, and lets the server wait for that work before it
// stops: an email that a request started just before Ctrl+C or a deploy
// still goes out.
package background

import (
	"context"
	"sync"
)

// Jobs runs each job in a goroutine of its own, and keeps count of them, so
// that Wait can wait for the ones still running. The zero Jobs is ready to
// use. main makes one for the whole server, and waits for it when it stops.
type Jobs struct {
	mu      sync.Mutex
	waiting bool // Wait was called: the server is stopping
	wg      sync.WaitGroup
}

// Run runs work in a goroutine of its own. Once Wait has been called, it
// runs work at once instead, in the caller's goroutine: the server is
// stopping, and no one would wait for a new goroutine.
func (j *Jobs) Run(work func()) {
	j.mu.Lock()
	if j.waiting {
		j.mu.Unlock()
		work()
		return
	}
	// Still under mu: Wait sets waiting under it too, so a job is either
	// counted before Wait waits, or runs at once above. A WaitGroup must
	// not count a new job while someone waits on it.
	j.wg.Go(work)
	j.mu.Unlock()
}

// Wait waits until every job has ended, and returns nil. If ctx ends first,
// it returns ctx's error: the jobs still running go on, but nothing waits
// for them any more.
func (j *Jobs) Wait(ctx context.Context) error {
	j.mu.Lock()
	j.waiting = true
	j.mu.Unlock()
	done := make(chan struct{})
	go func() {
		j.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
