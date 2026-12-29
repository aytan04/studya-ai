package resource

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/extract"
	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/storage"
)

// The processor's numbers.
const (
	queueSize     = 100              // resource ids waiting for a worker
	jobTimeout    = 2 * time.Minute  // one resource, all its steps
	sweepInterval = 2 * time.Minute  // how often the sweeper looks for work
	stuckAfter    = 10 * time.Minute // 'processing' longer than this: its server stopped
	// geminiWindow: the sweeper makes the missing Gemini copies of files
	// uploaded this recently. Gemini deletes a copy after 48 hours, so the
	// copy of an older file would be gone again before anyone used it: such
	// a file gets one when a feature needs it (EnsureGeminiFile).
	geminiWindow  = 48 * time.Hour
	freshFor      = time.Hour        // EnsureGeminiFile keeps a copy that lasts at least this much longer
	copyTimeout   = 3 * time.Minute  // one new Gemini copy: ai's Upload alone may wait 2 minutes
	deleteTimeout = 30 * time.Second // one background delete of Gemini copies, all of them
	saveTimeout   = 10 * time.Second // the database writes after a job's own time is up
	releaseGrace  = 3 * time.Second  // how long Stop waits for cancelled jobs to give their resources back
	// The pauses of all Gemini steps: after a 429 that names no wait of its
	// own, and after the API refused the key or the model.
	rateLimitPause = time.Minute
	badConfigPause = 10 * time.Minute
	// refuseFor: a file whose Gemini copy failed for a reason that trying
	// again at once would not fix (Gemini refused it, say) is not tried again
	// for this long. Not for ever: the reason may have been a passing one,
	// like a database that did not answer.
	refuseFor = time.Hour
)

// The extraction_status values that filetype.go does not set.
const (
	statusProcessing = "processing"
	statusDone       = "done"
	statusFailed     = "failed"
)

// The only sentences that extraction_error holds: the user may see them.
const (
	reasonUnreadable = "This file could not be read"
	reasonTooLong    = "Processing took too long"
	reasonFailed     = "Processing failed"
)

// Resource is a resource as the processor and EnsureGeminiFile see it: its
// file and its Gemini copy.
type Resource db.GetResourceForProcessingRow

// ProcessorRepository is what the processor needs from the database, so
// tests can pass a fake. ErrNotFound means: the resource is gone; for Claim,
// it is not pending (any more); for Finish and Release, it is not
// 'processing' any more.
type ProcessorRepository interface {
	GetForProcessing(ctx context.Context, id int64) (Resource, error)
	Claim(ctx context.Context, id int64) (Resource, error)
	Finish(ctx context.Context, id int64, html *string, status string, reason *string) error
	Release(ctx context.Context, id int64) error
	// SaveGeminiFile records f as the resource's copy, only if its copy is
	// still oldName (nil: none). false: it was not, or the resource is gone.
	SaveGeminiFile(ctx context.Context, id int64, oldName *string, f ai.UploadedFile) (bool, error)
	ResetStuck(ctx context.Context, startedBefore time.Time) (int64, error)
	ListToProcess(ctx context.Context, withGemini bool, since time.Time, limit int32) ([]int64, error)
}

// Processor works on the resources in the background, after their upload:
// it extracts the text of PDF and text files into content_html, and makes
// the Gemini copy of every file. It also keeps those copies: EnsureGeminiFile
// makes a new one when needed, DeleteCopies deletes them.
//
// It is a small pool of workers that take resource ids from a queue. The
// database decides, not the queue: a sweeper looks at the database at the
// start and every sweepInterval, and queues what still has work. So nothing
// is lost when the queue is full or the server restarts, and a resource that
// a stopped server left in 'processing' is taken again.
type Processor struct {
	repo    ProcessorRepository
	files   storage.Storage
	gemini  ai.FileStore
	logger  *slog.Logger
	workers int
	// withGemini: there is a key, so the Gemini steps run.
	withGemini bool

	queue  chan int64
	flight singleflight.Group // one new Gemini copy per resource at a time

	// jobTimeout and sweepInterval; tests make them shorter.
	jobTimeout    time.Duration
	sweepInterval time.Duration

	mu          sync.Mutex
	queued      map[int64]bool      // in the queue, or being worked on: Enqueue skips them
	refused     map[int64]time.Time // their Gemini copy failed for good (see geminiFailed): not tried again before this time
	pausedUntil time.Time           // no Gemini steps before this time

	stop   chan struct{}      // closed by Stop, under mu: take no new work
	cancel context.CancelFunc // ends the running jobs; Start sets it
	wg     sync.WaitGroup     // the workers, the sweeper and the background deletes
}

// errCopyPanicked: making a Gemini copy panicked. The stack is in the log.
var errCopyPanicked = errors.New("making the Gemini copy panicked")

// ErrRefused: EnsureGeminiFile did not try. Making the resource's Gemini copy
// failed within the last refuseFor, for a reason that trying again at once
// would not fix, like a file that Gemini refuses. A feature leaves such a
// file out.
var ErrRefused = errors.New("the resource's Gemini copy failed a moment ago")

// NewProcessor returns a Processor with this many workers (cfg.AIWorkers).
// It does nothing until Start. gemini may have no key (ai.Gemini reports it
// with Configured): then the Gemini steps are skipped, and the text is
// extracted all the same.
func NewProcessor(repo ProcessorRepository, files storage.Storage, gemini ai.FileStore, logger *slog.Logger, workers int) *Processor {
	withGemini := gemini != nil
	if c, ok := gemini.(interface{ Configured() bool }); ok {
		withGemini = c.Configured()
	}
	return &Processor{
		repo:          repo,
		files:         files,
		gemini:        gemini,
		logger:        logger,
		workers:       max(workers, 1),
		withGemini:    withGemini,
		queue:         make(chan int64, queueSize),
		jobTimeout:    jobTimeout,
		sweepInterval: sweepInterval,
		queued:        map[int64]bool{},
		refused:       map[int64]time.Time{},
		stop:          make(chan struct{}),
	}
}

// Start starts the workers, and the sweeper, which runs at once and then
// every sweepInterval. They run until Stop. When ctx ends, they stop at once
// too, like a Stop that has no time to wait: main passes a ctx that never
// ends. Call Start once, before Stop.
func (p *Processor) Start(ctx context.Context) {
	ctx, p.cancel = context.WithCancel(ctx)
	for range p.workers {
		p.wg.Go(func() { p.work(ctx) })
	}
	p.wg.Go(func() { p.sweep(ctx) })
}

// Stop stops the processor: the workers take no new ids, and the sweeper
// stops. It waits for the running jobs, and the background deletes, until
// ctx ends. Then it cancels the jobs, and each one gives its resource back,
// 'pending', for the next start to take at once; it waits releaseGrace for
// that, and returns ctx's error.
func (p *Processor) Stop(ctx context.Context) error {
	// Under mu, where DeleteCopies looks at it: a delete then starts (wg.Go)
	// before the close, and so before the Wait below, or not at all. A wg.Go
	// at the same moment as the Wait would be a misuse of the WaitGroup.
	p.mu.Lock()
	if !p.stopped() {
		close(p.stop)
	}
	p.mu.Unlock()
	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
	}
	if p.cancel != nil {
		p.cancel()
	}
	select {
	case <-done:
	case <-time.After(releaseGrace):
	}
	return ctx.Err()
}

// stopped reports whether Stop has been called.
func (p *Processor) stopped() bool {
	select {
	case <-p.stop:
		return true
	default:
		return false
	}
}

// Enqueue asks for the resource to be worked on soon: Upload calls it once
// the row is saved. It never waits: when the queue is full, it does nothing,
// and the sweeper queues the resource later. A resource that is in the queue
// already, or being worked on, is not queued twice.
func (p *Processor) Enqueue(id int64) {
	if p.stopped() {
		return // the sweeper of the next start finds it
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.queued[id] {
		return
	}
	select {
	case p.queue <- id:
		p.queued[id] = true
	default:
		p.logger.Debug("the processing queue is full: the sweeper queues the resource later", "resource_id", id)
	}
}

// work is one worker: it takes ids from the queue until the processor stops.
func (p *Processor) work(ctx context.Context) {
	for {
		// Stop first: a worker must not take one more id after it.
		if p.stopped() || ctx.Err() != nil {
			return
		}
		select {
		case <-p.stop:
			return
		case <-ctx.Done():
			return
		case id := <-p.queue:
			p.process(ctx, id)
			p.mu.Lock()
			delete(p.queued, id)
			p.mu.Unlock()
		}
	}
}

// sweep queues the work the database still holds, at once and then every
// sweepInterval.
func (p *Processor) sweep(ctx context.Context) {
	ticker := time.NewTicker(p.sweepInterval)
	defer ticker.Stop()
	for {
		p.sweepOnce(ctx)
		select {
		case <-p.stop:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sweepOnce sets the stuck resources back to 'pending', then queues every
// resource that still has work: its text is pending, or, with a key and
// while the Gemini steps are not paused, it was uploaded within geminiWindow
// and has no Gemini copy yet.
func (p *Processor) sweepOnce(ctx context.Context) {
	n, err := p.repo.ResetStuck(ctx, time.Now().Add(-stuckAfter))
	if err != nil {
		p.sweepFailed(ctx, err)
		return
	}
	if n > 0 {
		p.logger.WarnContext(ctx, "resources that a stopped server left in processing are pending again", "count", n)
	}
	withGemini := p.withGemini && !p.geminiPaused()
	ids, err := p.repo.ListToProcess(ctx, withGemini, time.Now().Add(-geminiWindow), queueSize)
	if err != nil {
		p.sweepFailed(ctx, err)
		return
	}
	for _, id := range ids {
		p.Enqueue(id)
	}
}

// sweepFailed logs a sweep that the database failed; the next one tries
// again. A sweep cut short by the processor's stop is no failure.
func (p *Processor) sweepFailed(ctx context.Context, err error) {
	if ctx.Err() == nil {
		p.logger.ErrorContext(ctx, "the processor's sweep failed; the next one tries again", "error", err)
	}
}

// process does the work on one resource, in at most jobTimeout: its text
// first, when that is pending, then its Gemini copy, when it has none. The
// text comes first because it is quick, so a slow Gemini cannot use up the
// job's time before it. A resource that another worker has ('processing')
// is left to it. A panic fails the resource (Sentry gets it), and the worker
// goes on.
func (p *Processor) process(ctx context.Context, id int64) {
	ctx, cancel := context.WithTimeout(ctx, p.jobTimeout)
	defer cancel()
	claimed := false
	defer func() {
		if r := recover(); r != nil {
			p.logger.ErrorContext(ctx, "processing a resource panicked", "resource_id", id, "panic", r, "stack", string(debug.Stack()))
			observability.Panic(ctx, observability.ComponentProcessor, r)
			if claimed {
				p.finish(ctx, id, nil, statusFailed, reasonFailed)
			}
		}
	}()

	res, err := p.repo.GetForProcessing(ctx, id)
	if err != nil {
		p.readFailed(ctx, id, err)
		return
	}
	switch res.ExtractionStatus {
	case statusProcessing:
		return
	case statusPending:
		res, err = p.repo.Claim(ctx, id)
		if err != nil {
			p.readFailed(ctx, id, err) // ErrNotFound: another worker was first
			return
		}
		claimed = true
		p.extract(ctx, res)
	}
	if res.GeminiFileUri == nil {
		p.copyToGemini(ctx, res)
	}
}

// readFailed logs a read of the row that failed. ErrNotFound is quiet: the
// resource is gone, or another worker has it.
func (p *Processor) readFailed(ctx context.Context, id int64, err error) {
	if !errors.Is(err, ErrNotFound) {
		p.logger.ErrorContext(ctx, "a resource to process could not be read; the sweeper tries again", "resource_id", id, "error", err)
	}
}

// extract reads the text of a claimed resource, and records the result:
// 'done' with its HTML, or 'failed' with a reason the user may see. A file
// without any text, like a PDF of scanned pages, is 'done' too, with no HTML:
// Gemini can still read the file itself, through its copy. When the server
// stops in the middle (Stop ran out of time), the resource goes back to
// 'pending' instead.
func (p *Processor) extract(ctx context.Context, res Resource) {
	start := time.Now()
	result, err := p.readText(ctx, res)
	switch {
	case err == nil:
		var html *string
		if result.HasText {
			html = &result.HTML
		}
		p.finish(ctx, res.ID, html, statusDone, "")
		p.logger.InfoContext(ctx, "a resource's text is extracted", "resource_id", res.ID, "has_text", result.HasText,
			"pages", result.Pages, "truncated", result.Truncated, "duration", time.Since(start).Round(time.Millisecond))
	case errors.Is(err, context.Canceled):
		p.release(ctx, res.ID)
	case errors.Is(err, extract.ErrUnreadable):
		// Its text names only the kind of trouble, never the file's content.
		p.logger.WarnContext(ctx, "a resource's file could not be read", "resource_id", res.ID, "error", err)
		p.finish(ctx, res.ID, nil, statusFailed, reasonUnreadable)
	case errors.Is(err, context.DeadlineExceeded):
		p.logger.WarnContext(ctx, "a resource's text took too long to extract", "resource_id", res.ID, "timeout", p.jobTimeout)
		p.finish(ctx, res.ID, nil, statusFailed, reasonTooLong)
	default:
		p.logger.ErrorContext(ctx, "a resource's text could not be extracted", "resource_id", res.ID, "error", err)
		p.finish(ctx, res.ID, nil, statusFailed, reasonFailed)
	}
}

// readText opens the resource's file and reads its text.
func (p *Processor) readText(ctx context.Context, res Resource) (extract.Result, error) {
	rc, err := p.files.Open(ctx, res.FilePath)
	if err != nil {
		return extract.Result{}, fmt.Errorf("open the file: %w", err)
	}
	defer rc.Close()
	// The types are allowedTypes' (filetype.go): .txt and .md are text/plain.
	switch res.MimeType {
	case "application/pdf":
		r, err := readerAt(rc, res.SizeBytes)
		if err != nil {
			return extract.Result{}, err
		}
		return extract.FromPDF(ctx, r, res.SizeBytes)
	case "text/plain":
		return extract.FromText(ctx, rc)
	}
	return extract.Result{}, fmt.Errorf("a file of type %s has no text to extract", res.MimeType)
}

// readerAt is what FromPDF reads from: the file itself when it can read at
// any place (a LocalStorage file can), or else the whole file in memory,
// which an upload limits to MAX_UPLOAD_MB.
func readerAt(r io.Reader, size int64) (io.ReaderAt, error) {
	if ra, ok := r.(io.ReaderAt); ok {
		return ra, nil
	}
	data, err := io.ReadAll(io.LimitReader(r, size))
	if err != nil {
		return nil, fmt.Errorf("read the file: %w", err)
	}
	return bytes.NewReader(data), nil
}

// finish records how the extraction of a claimed resource went. It has a
// context of its own: the job's may be over, and the result must be saved.
func (p *Processor) finish(ctx context.Context, id int64, html *string, status, reason string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	var r *string
	if reason != "" {
		r = &reason
	}
	// ErrNotFound: the resource was deleted in the meantime, so there is
	// nothing to record.
	if err := p.repo.Finish(ctx, id, html, status, r); err != nil && !errors.Is(err, ErrNotFound) {
		p.logger.ErrorContext(ctx, "a resource's extraction could not be saved; it is tried again in 10 minutes",
			"resource_id", id, "error", err)
	}
}

// release gives a claimed resource back, 'pending' again.
func (p *Processor) release(ctx context.Context, id int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	if err := p.repo.Release(ctx, id); err != nil && !errors.Is(err, ErrNotFound) {
		p.logger.WarnContext(ctx, "a resource could not be given back; it is taken again in 10 minutes",
			"resource_id", id, "error", err)
	}
}

// copyToGemini makes the resource's Gemini copy, which it has none of yet. A
// failure only skips the step: the sweeper, or EnsureGeminiFile, tries again.
func (p *Processor) copyToGemini(ctx context.Context, res Resource) {
	// A job whose time is up leaves the copy to the sweeper.
	if !p.withGemini || p.geminiPaused() || p.isRefused(res.ID) || ctx.Err() != nil {
		return
	}
	if _, err := p.copyOf(ctx, res.ID); err != nil {
		p.geminiFailed(ctx, res.ID, err)
		return
	}
	// "AI copy", not "Gemini copy": with AI_PROVIDER=fake the copy is a
	// made-up one, and nothing goes to Gemini.
	p.logger.InfoContext(ctx, "a resource's AI copy is made", "resource_id", res.ID)
}

// EnsureGeminiFile returns a Gemini copy of res's file that lasts at least
// freshFor more: the copy it has, or a new one, uploaded from the storage.
// Without a key it is ai.ErrNotConfigured; for a resource that is gone,
// ErrNotFound; for one whose copy failed a moment ago for good, ErrRefused,
// without a new try; otherwise the errors of package ai.
func (p *Processor) EnsureGeminiFile(ctx context.Context, res Resource) (ai.FileRef, error) {
	if ref, ok := freshCopy(res, time.Now()); ok {
		return ref, nil
	}
	if !p.withGemini {
		return ai.FileRef{}, ai.ErrNotConfigured
	}
	// Gemini would only refuse the file again: each new try would cost an
	// upload, which may take two minutes.
	if p.isRefused(res.ID) {
		return ai.FileRef{}, ErrRefused
	}
	ref, err := p.copyOf(ctx, res.ID)
	if err != nil {
		p.geminiFailed(ctx, res.ID, err)
		return ai.FileRef{}, err
	}
	return ref, nil
}

// copyOf makes a new Gemini copy of the resource's file, one per resource at
// a time in this server: a second caller for the same resource waits for the
// first one's copy (singleflight). Each caller stops waiting when its own ctx
// ends, but the upload goes on, for the others, within copyTimeout.
func (p *Processor) copyOf(ctx context.Context, id int64) (ai.FileRef, error) {
	ch := p.flight.DoChan(strconv.FormatInt(id, 10), func() (ref any, err error) {
		// This runs in a goroutine of singleflight's: the job's recover does
		// not reach it, and singleflight would crash the server with a panic.
		defer func() {
			if r := recover(); r != nil {
				p.logger.ErrorContext(ctx, "making a Gemini copy panicked", "resource_id", id, "panic", r, "stack", string(debug.Stack()))
				observability.Panic(ctx, observability.ComponentProcessor, r)
				ref, err = nil, errCopyPanicked
			}
		}()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyTimeout)
		defer cancel()
		return p.newCopy(ctx, id)
	})
	select {
	case r := <-ch:
		if r.Err != nil {
			return ai.FileRef{}, r.Err
		}
		return r.Val.(ai.FileRef), nil
	case <-ctx.Done():
		return ai.FileRef{}, ctx.Err()
	}
}

// newCopy uploads the resource's file to Gemini, and records the copy. It
// reads the row first, and uses a fresh copy that another upload has just
// made. If the row changed while the file was sent (another upload was
// recorded first, or the resource was deleted), the new copy is deleted again.
func (p *Processor) newCopy(ctx context.Context, id int64) (ai.FileRef, error) {
	res, err := p.repo.GetForProcessing(ctx, id)
	if err != nil {
		return ai.FileRef{}, err
	}
	if ref, ok := freshCopy(res, time.Now()); ok {
		return ref, nil
	}
	rc, err := p.files.Open(ctx, res.FilePath)
	if err != nil {
		return ai.FileRef{}, fmt.Errorf("open the file: %w", err)
	}
	// The label in Gemini's list is the resource's id, not the user's file name.
	f, err := p.gemini.Upload(ctx, rc, res.MimeType, "resource-"+strconv.FormatInt(id, 10))
	_ = rc.Close() // only read from
	if err != nil {
		return ai.FileRef{}, err
	}
	saved, err := p.repo.SaveGeminiFile(ctx, id, res.GeminiFileName, f)
	if err == nil && saved {
		return f.Ref(), nil
	}
	// No row points to the new copy: no one would ever use it.
	p.DeleteCopies(ctx, []string{f.Name}, "resource_id", id)
	if err != nil {
		return ai.FileRef{}, fmt.Errorf("record the Gemini copy: %w", err)
	}
	res, err = p.repo.GetForProcessing(ctx, id)
	if err != nil {
		return ai.FileRef{}, err
	}
	if ref, ok := freshCopy(res, time.Now()); ok {
		return ref, nil
	}
	return ai.FileRef{}, errors.New("the resource's Gemini copy changed while a new one was uploaded")
}

// freshCopy is the resource's Gemini copy, when it has one that lasts at
// least freshFor after now.
func freshCopy(res Resource, now time.Time) (ai.FileRef, bool) {
	if res.GeminiFileUri == nil || res.GeminiExpiresAt == nil || !res.GeminiExpiresAt.After(now.Add(freshFor)) {
		return ai.FileRef{}, false
	}
	return ai.FileRef{URI: *res.GeminiFileUri, MIMEType: res.MimeType}, true
}

// geminiFailed logs a Gemini step that failed, and decides what it means for
// the next ones. A 429 pauses all Gemini steps for as long as the API asked
// (or rateLimitPause): its limits are per project, so the next files would
// only get a 429 too. A key or model that the API refuses pauses them for
// badConfigPause. A file that Gemini refuses, or whose copy failed in
// another way that a new try at once would not fix, is not tried again for
// refuseFor, by the sweeper or by EnsureGeminiFile. Anything else the
// sweeper tries again.
func (p *Processor) geminiFailed(ctx context.Context, id int64, err error) {
	class := ai.ErrorClass(err)
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, context.Canceled), errors.Is(err, ai.ErrNotConfigured):
		// The resource is gone, or the server is stopping, or there is no key.
	case errors.Is(err, ai.ErrRateLimited):
		wait := ai.RetryAfter(err)
		if wait <= 0 {
			wait = rateLimitPause
		}
		p.pauseGemini(wait)
		p.logger.WarnContext(ctx, "Gemini's rate limit is reached: the Gemini steps wait", "resource_id", id, "wait", wait)
	case errors.Is(err, ai.ErrBadAPIKey), errors.Is(err, ai.ErrBadModel):
		p.pauseGemini(badConfigPause)
		p.logger.ErrorContext(ctx, "Gemini refuses the API key or the model: the Gemini steps wait; check GEMINI_API_KEY and GEMINI_MODEL",
			"error_class", class, "wait", badConfigPause)
		observability.Misconfigured(ctx, observability.ComponentProcessor, err)
	case errors.Is(err, ai.ErrUnavailable), errors.Is(err, context.DeadlineExceeded):
		p.logger.WarnContext(ctx, "a resource's Gemini copy could not be made; the sweeper tries again", "resource_id", id, "error_class", class)
	default:
		p.refuse(id)
		p.logger.WarnContext(ctx, "a resource's Gemini copy could not be made; it is not tried again until a restart",
			"resource_id", id, "error_class", class, "error", err)
	}
}

func (p *Processor) pauseGemini(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if until := time.Now().Add(d); until.After(p.pausedUntil) {
		p.pausedUntil = until
	}
}

func (p *Processor) geminiPaused() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Now().Before(p.pausedUntil)
}

func (p *Processor) refuse(id int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refused[id] = time.Now().Add(refuseFor)
}

// isRefused reports whether the resource's copy failed for good within the
// last refuseFor. An older refusal is forgotten, and the file is tried again.
func (p *Processor) isRefused(id int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	until, ok := p.refused[id]
	if ok && !time.Now().Before(until) {
		delete(p.refused, id)
		return false
	}
	return ok
}

// DeleteCopies deletes Gemini copies in the background, once their rows are
// gone: the resource service and the workspace service call it. It does not
// wait, and does not stop when ctx ends (the request is over by then); all
// the copies have deleteTimeout together. Each copy is logged, with args
// (like "resource_id", 12): deleted, or not. One that is not deleted is only
// a warning: Gemini deletes it after 48 hours anyway. Stop waits for it. Once
// Stop is called, it deletes nothing.
func (p *Processor) DeleteCopies(ctx context.Context, names []string, args ...any) {
	if len(names) == 0 || !p.withGemini {
		return
	}
	ctx = context.WithoutCancel(ctx)
	// Under mu, where Stop closes p.stop: see Stop.
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped() {
		return
	}
	p.wg.Go(func() {
		ctx, cancel := context.WithTimeout(ctx, deleteTimeout)
		defer cancel()
		for _, name := range names {
			fields := slices.Concat(args, []any{"file", name})
			if err := p.gemini.Delete(ctx, name); err != nil {
				p.logger.WarnContext(ctx, "a Gemini copy was not deleted; Gemini deletes it within 48 hours",
					append(fields, "error_class", ai.ErrorClass(err))...)
				continue
			}
			p.logger.InfoContext(ctx, "a Gemini copy is deleted", fields...)
		}
	})
}

// liveCopy is the name of a row's Gemini copy, if it has one that has not
// expired yet: one worth deleting.
func liveCopy(name *string, expiresAt *time.Time, now time.Time) (string, bool) {
	if name == nil || (expiresAt != nil && !expiresAt.After(now)) {
		return "", false
	}
	return *name, true
}
