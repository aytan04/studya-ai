package aigen

import (
	"context"
	"errors"
	"log/slog"

	"golang.org/x/sync/errgroup"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/response"
)

// The files that a generation sends to the AI.

const (
	// MaxFiles is the most files one generation reads. Each file goes to the
	// AI whole, and the free tier limits the tokens per minute.
	MaxFiles = 10
	// CopyWorkers is how many Gemini copies one generation makes at the same
	// time.
	CopyWorkers = 3
)

// FileMessages are the 400s that a feature answers when its files cannot be
// used. They say where the files come from: the links of a workbench, or a
// list that the client sent.
type FileMessages struct {
	None       string // there is no file at all
	Unreadable string // every file failed, or none of them has a Gemini copy
	TooMany    string // more than MaxFiles files can be read
}

// UsableFiles returns the files that the AI reads, in their order: those
// whose processing is over, without the failed ones (their file could not
// be read). Images ('skipped') are read by the AI as they are. It refuses:
//
//   - no file at all: 400 m.None;
//   - a file that is still pending or processing: 409, so that the client
//     tries again in a moment;
//   - only failed files: 400 m.Unreadable;
//   - more than MaxFiles files that can be read: 400 m.TooMany.
func UsableFiles(files []resource.Resource, m FileMessages) ([]resource.Resource, error) {
	if len(files) == 0 {
		return nil, response.BadRequest(m.None)
	}
	usable := make([]resource.Resource, 0, len(files))
	for _, f := range files {
		// The extraction_status values of the resources table.
		switch f.ExtractionStatus {
		case "pending", "processing":
			return nil, response.Conflict("Some files are still being processed. Try again in a moment.")
		case "failed":
			continue
		}
		usable = append(usable, f)
	}
	if len(usable) == 0 {
		return nil, response.BadRequest(m.Unreadable)
	}
	if len(usable) > MaxFiles {
		return nil, response.BadRequest(m.TooMany)
	}
	return usable, nil
}

// GeminiFiles gives a fresh Gemini copy of a resource's file:
// resource.Service is one. Tests pass a fake.
type GeminiFiles interface {
	EnsureGeminiFile(ctx context.Context, res resource.Resource) (ai.FileRef, error)
}

// Copies returns a fresh Gemini copy of each file, in the files' order,
// CopyWorkers at a time. A file that is gone (deleted a moment ago), or whose
// copy cannot be made for a reason of its own (Gemini refuses it), is left
// out, with a warning: so the list may be shorter than files, or even empty.
// An error that would hit every file stops them all (see stopsGeneration).
func Copies(ctx context.Context, gf GeminiFiles, files []resource.Resource, logger *slog.Logger) ([]ai.FileRef, error) {
	refs, _, err := copies(ctx, gf, files, logger, stopsGeneration)
	return refs, err
}

// CopiesOrSkip is Copies for a feature that answers without its files when
// it must: the chat. A copy that cannot be made, for any reason (an outage,
// the end of ctx), leaves out only its own file, with a warning, and never
// stops the others. It returns the copies, in the files' order, and how
// many files it left out.
func CopiesOrSkip(ctx context.Context, gf GeminiFiles, files []resource.Resource, logger *slog.Logger) ([]ai.FileRef, int) {
	refs, skipped, _ := copies(ctx, gf, files, logger, func(error) bool { return false })
	return refs, skipped
}

// copies makes the copies of Copies and CopiesOrSkip. An error for which
// stop is true stops them all, and is returned; any other leaves out its
// file, and is counted.
func copies(ctx context.Context, gf GeminiFiles, files []resource.Resource, logger *slog.Logger, stop func(error) bool) ([]ai.FileRef, int, error) {
	refs := make([]*ai.FileRef, len(files))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(CopyWorkers)
	for i, f := range files {
		g.Go(func() error {
			ref, err := gf.EnsureGeminiFile(gctx, f)
			if err == nil {
				refs[i] = &ref
				return nil
			}
			if stop(err) {
				return err
			}
			logger.WarnContext(ctx, "a file is left out of the AI request: its Gemini copy cannot be made",
				"resource_id", f.ID, "error_class", ai.ErrorClass(err), "error", err)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, 0, err
	}
	list := make([]ai.FileRef, 0, len(refs))
	for _, ref := range refs {
		if ref != nil {
			list = append(list, *ref)
		}
	}
	return list, len(files) - len(list), nil
}

// stopsGeneration reports whether an error of EnsureGeminiFile ends the
// whole generation, instead of leaving out its one file: no key, a 429, an
// outage, a key or a model that Gemini refuses, the end of the time budget,
// a client that has gone.
func stopsGeneration(err error) bool {
	for _, stop := range []error{ai.ErrNotConfigured, ai.ErrRateLimited, ai.ErrUnavailable, ai.ErrBadAPIKey,
		ai.ErrBadModel, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, stop) {
			return true
		}
	}
	return false
}
