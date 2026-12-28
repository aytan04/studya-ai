package ai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"google.golang.org/genai"
)

// apiError is an error that mapError made, or WithConcurrencyLimit. kind is
// one of the package's errors, err is what the SDK (or the context) returned,
// and retryAfter is how long a 429 asked to wait. errors.Is finds kind, and
// errors.As still finds the SDK's genai.APIError inside err.
type apiError struct {
	kind       error
	err        error
	retryAfter time.Duration
}

func (e *apiError) Error() string   { return e.kind.Error() + ": " + e.err.Error() }
func (e *apiError) Unwrap() []error { return []error{e.kind, e.err} }

// errFileGone: the file does not exist, or no longer: it expired, or was
// deleted. Delete takes it as success. Elsewhere it is not one of the
// package's errors for the services: trying again would not help.
var errFileGone = errors.New("ai: the file does not exist")

// codeInText finds the HTTP code in the text of a genai.APIError, which
// starts "Error 429, Message: …".
var codeInText = regexp.MustCompile(`Error (\d{3}), Message: `)

// delayInText finds the wait of a 429 in the same text, where the details
// are printed like "map[@type:type.googleapis.com/google.rpc.RetryInfo retryDelay:17s]".
var delayInText = regexp.MustCompile(`retryDelay:([0-9.]+s)`)

// bodyInError marks the SDK errors whose text quotes a whole request or
// answer: what the user sent, or what the model wrote. mapError replaces
// them, so no log ever holds a prompt or an answer. A stream's chunk that
// the SDK cannot read comes back as "iterateResponseStream: … data:{the
// chunk}".
var bodyInError = []string{"error unmarshalling response", "error encoding body", "error reading response body", "iterateResponseStream:"}

// mapError turns an error of the SDK into one of the package's errors. It is
// the one place that knows how the SDK and the API report errors. ctx is the
// call's context, with its own timeout. notFound is what a 404 means in this
// call: ErrBadModel when it asked the model, errFileGone when it asked for a
// file, nil when a 404 means nothing special.
//
// It decides by the HTTP code, not by the status name: the upload server
// answers in plain text, so its 429 has the status "429 Too Many Requests",
// not RESOURCE_EXHAUSTED.
func mapError(ctx context.Context, err, notFound error) error {
	if err == nil {
		return nil
	}
	// Mapped already (safeCall does it for a panic).
	var mapped *apiError
	if errors.As(err, &mapped) {
		return err
	}
	for _, marker := range bodyInError {
		if strings.Contains(err.Error(), marker) {
			return &apiError{kind: ErrUnavailable, err: errors.New("the SDK could not read the API's answer (the text is left out)")}
		}
	}
	// The call's timeout passed, or the caller's deadline. The SDK does not
	// always wrap the context's error (see below), so ctx is asked too, and
	// the error then always holds context.DeadlineExceeded: a service can
	// tell "too slow" from "down".
	if errors.Is(err, context.DeadlineExceeded) {
		return &apiError{kind: ErrUnavailable, err: err}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &apiError{kind: ErrUnavailable, err: fmt.Errorf("%w (%w)", err, context.DeadlineExceeded)}
	}
	// The caller gave up, for example because the server is stopping: no
	// fault of the API, and no reason to try again. The error stays as it
	// is, so errors.Is still finds context.Canceled.
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return err
	}
	var apiErr genai.APIError
	if errors.As(err, &apiErr) {
		return classify(err, apiErr.Code, apiErr.Message, apiErr.Details, notFound)
	}
	// Files.Upload turns the error of its first request into text (with %s,
	// not %w), so the APIError is lost. Its text still holds the code:
	// "Failed to create file. Ran into an error: Error 429, Message: …".
	if m := codeInText.FindStringSubmatch(err.Error()); m != nil {
		code, _ := strconv.Atoi(m[1])
		return classify(err, code, err.Error(), nil, notFound)
	}
	// The network: the request could not be sent, or the answer broke off.
	// "error sending request" is how that reads after Files.Upload made it
	// text.
	var netErr net.Error
	if errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF) ||
		strings.Contains(err.Error(), "error sending request") {
		return &apiError{kind: ErrUnavailable, err: err}
	}
	return err
}

// classify picks the package's error for an API error with this HTTP code,
// message and details. An error that fits none comes back as err.
func classify(err error, code int, message string, details []map[string]any, notFound error) error {
	var kind error
	var wait time.Duration
	switch {
	case code == http.StatusTooManyRequests:
		kind, wait = ErrRateLimited, retryDelay(message, details)
	case fileGone(code, message):
		kind = errFileGone
	case code == http.StatusUnauthorized || code == http.StatusForbidden || badKey(message, details):
		kind = ErrBadAPIKey
	case code == http.StatusNotFound && notFound != nil:
		kind = notFound
	case code == http.StatusRequestTimeout || code >= http.StatusInternalServerError:
		kind = ErrUnavailable
	default:
		return err // a 400 and the rest: the request itself is refused
	}
	return &apiError{kind: kind, err: err, retryAfter: wait}
}

// fileGone reports whether the API says that a file does not exist. For a
// file that expired, Gemini answers 404, or 403 "You do not have permission
// to access the File … or it may not exist": a 403 that is not about the
// key.
func fileGone(code int, message string) bool {
	return (code == http.StatusNotFound || code == http.StatusForbidden) && strings.Contains(message, "may not exist")
}

// badKey reports whether an error is about the key: Gemini answers a key
// that does not exist with 400 INVALID_ARGUMENT, reason API_KEY_INVALID.
func badKey(message string, details []map[string]any) bool {
	for _, d := range details {
		if d["reason"] == "API_KEY_INVALID" {
			return true
		}
	}
	return strings.Contains(message, "API_KEY_INVALID") || strings.Contains(message, "API key not valid")
}

// retryDelay reads how long a 429 asks to wait, from its RetryInfo detail:
// {"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "17s"},
// or from the text of an Upload error. 0: the API said nothing.
func retryDelay(message string, details []map[string]any) time.Duration {
	for _, d := range details {
		if typ, _ := d["@type"].(string); strings.HasSuffix(typ, "google.rpc.RetryInfo") {
			if s, ok := d["retryDelay"].(string); ok {
				return parseDelay(s)
			}
		}
	}
	if m := delayInText.FindStringSubmatch(message); m != nil {
		return parseDelay(m[1])
	}
	return 0
}

// parseDelay reads a delay like "17s" or "0.5s"; anything else is 0.
func parseDelay(s string) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0
	}
	return d
}

// ErrorClass names the kind of err for the logs, like "rate_limited". The
// services log it too, so a log says what kind of trouble Gemini had.
func ErrorClass(err error) string {
	for _, c := range []struct {
		err  error
		name string
	}{
		{ErrNotConfigured, "not_configured"},
		{ErrRateLimited, "rate_limited"},
		{ErrUnavailable, "unavailable"},
		{ErrBadAPIKey, "bad_api_key"},
		{ErrBadModel, "bad_model"},
		{ErrInvalidOutput, "invalid_output"},
		{ErrTruncated, "truncated"},
		{errFileGone, "file_gone"},
		{context.Canceled, "canceled"},
	} {
		if errors.Is(err, c.err) {
			return c.name
		}
	}
	return "other"
}

// httpStatus is the HTTP code of an API error, for the logs; 0 when err is
// not one.
func httpStatus(err error) int {
	var apiErr genai.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	if m := codeInText.FindStringSubmatch(err.Error()); m != nil {
		code, _ := strconv.Atoi(m[1])
		return code
	}
	return 0
}
