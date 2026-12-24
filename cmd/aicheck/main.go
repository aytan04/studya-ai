// Command aicheck checks the Gemini settings in .env, GEMINI_API_KEY and
// GEMINI_MODEL, against the real Gemini API. It uploads a tiny text file,
// asks the model one question about it, prints the answer, and deletes the
// file again:
//
//	go run ./cmd/aicheck
//
// That uses one upload and one question of the free tier's limits. The
// answer goes to the terminal only: aicheck logs nothing.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/joho/godotenv"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/config"
)

// The test file, the question about it, and the word the answer must hold.
const (
	testFile    = "The capital of Azerbaijan is Baku."
	question    = "Using only the attached file, what is the capital? Answer in one word."
	rightAnswer = "baku"
)

// deleteTimeout is how long the delete of the test file may take. It runs
// last, even after an error or Ctrl+C.
const deleteTimeout = 30 * time.Second

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "FAILED:", err)
		os.Exit(1)
	}
}

func run() error {
	// As in cmd/api: .env is for local development, and a variable that is
	// set already wins over it.
	_ = godotenv.Load()
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// The ai package would log each call: aicheck says itself what happened.
	gemini, err := ai.NewGemini(ctx, cfg.GeminiAPIKey, cfg.GeminiModel, slog.New(slog.DiscardHandler))
	if err != nil {
		return explain(err)
	}
	if !gemini.Configured() {
		return explain(ai.ErrNotConfigured)
	}
	return check(ctx, os.Stdout, gemini, gemini, gemini.Model())
}

// check uploads the test file to files, asks gen about it, and deletes the
// file again, whatever happened in between. It writes each step to out.
// Tests pass fakes for files and gen.
func check(ctx context.Context, out io.Writer, files ai.FileStore, gen ai.Generator, model string) error {
	start := time.Now()
	fmt.Fprintln(out, "Model: ", model)

	f, err := files.Upload(ctx, strings.NewReader(testFile), "text/plain", "studya-aicheck")
	if err != nil {
		return explain(err)
	}
	// Upload returns once Gemini has the file ready: its state is ACTIVE.
	fmt.Fprintf(out, "Upload: %s is ACTIVE (%v)\n", f.Name, since(start))
	defer deleteTestFile(out, files, f.Name)

	asked := time.Now()
	answer, err := gen.GenerateText(ctx, ai.Request{Prompt: question, FileURIs: []ai.FileRef{f.Ref()}})
	if err != nil {
		return explain(err)
	}
	answer = strings.TrimSpace(answer)
	fmt.Fprintf(out, "Answer: %s (%v)\n", answer, since(asked))
	fmt.Fprintf(out, "Time:   %v in all\n", since(start))
	if !strings.Contains(strings.ToLower(answer), rightAnswer) {
		return errors.New(`the model answered, but not "Baku": check that GEMINI_MODEL is a model that reads files`)
	}
	fmt.Fprintln(out, "OK: GEMINI_API_KEY and GEMINI_MODEL work.")
	return nil
}

// deleteTestFile deletes the test file, with a context of its own: the file
// goes even after an error or Ctrl+C. One it cannot delete, Gemini deletes
// within 48 hours.
func deleteTestFile(out io.Writer, files ai.FileStore, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), deleteTimeout)
	defer cancel()
	if err := files.Delete(ctx, name); err != nil {
		fmt.Fprintf(out, "Delete: %s was not deleted (%s); Gemini deletes it within 48 hours\n", name, ai.ErrorClass(err))
		return
	}
	fmt.Fprintf(out, "Delete: %s is deleted\n", name)
}

// explain says what to do about an error of package ai, then names its class
// and gives its text. Neither holds the key, the question or the answer.
func explain(err error) error {
	var hint string
	switch {
	case errors.Is(err, ai.ErrNotConfigured):
		return errors.New("GEMINI_API_KEY is empty: put your key from Google AI Studio in .env")
	case errors.Is(err, ai.ErrRateLimited):
		hint = "free tier limit reached, wait a minute"
		if wait := ai.RetryAfter(err); wait > 0 {
			hint += fmt.Sprintf(" (Gemini asks to wait %v)", wait)
		}
	case errors.Is(err, ai.ErrBadAPIKey):
		hint = "check GEMINI_API_KEY: Gemini refuses it"
	case errors.Is(err, ai.ErrBadModel):
		hint = "check GEMINI_MODEL: Gemini has no such model for this key"
	case errors.Is(err, ai.ErrUnavailable):
		hint = "Gemini is down or too slow right now: try again later"
	case errors.Is(err, context.Canceled):
		hint = "stopped"
	default:
		hint = "Gemini refused the request"
	}
	return fmt.Errorf("%s [%s: %w]", hint, ai.ErrorClass(err), err)
}

// since is the time from start, rounded for people to read.
func since(start time.Time) time.Duration {
	return time.Since(start).Round(time.Millisecond)
}
