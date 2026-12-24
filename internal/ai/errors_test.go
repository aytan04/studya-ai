package ai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/genai"
)

// sentinels are the package's errors that a service may test for, and
// errFileGone, which Delete tests for.
var sentinels = []error{
	ErrNotConfigured, ErrRateLimited, ErrUnavailable, ErrBadAPIKey, ErrBadModel,
	ErrInvalidOutput, ErrTruncated, errFileGone,
}

// checkKind checks that err is want and none of the other sentinels. A nil
// want means: none of them.
func checkKind(t *testing.T, err, want error) {
	t.Helper()
	if err == nil {
		t.Fatalf("err = nil, want %v", want)
	}
	for _, s := range sentinels {
		if got := errors.Is(err, s); got != (s == want) {
			t.Errorf("errors.Is(err, %q) = %v, want %v (err: %v)", s, got, !got, err)
		}
	}
}

func retryInfo(delay string) map[string]any {
	return map[string]any{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": delay}
}

func keyInvalid() map[string]any {
	return map[string]any{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "API_KEY_INVALID", "domain": "googleapis.com"}
}

func TestMapErrorAPIErrors(t *testing.T) {
	quota := map[string]any{"@type": "type.googleapis.com/google.rpc.QuotaFailure"}
	tests := []struct {
		name     string
		err      genai.APIError
		notFound error
		want     error // nil: none of the sentinels
		wantWait time.Duration
	}{
		{"429 with RetryInfo", genai.APIError{Code: 429, Status: "RESOURCE_EXHAUSTED", Message: "Quota exceeded", Details: []map[string]any{quota, retryInfo("17s")}}, nil, ErrRateLimited, 17 * time.Second},
		{"429 with a delay in parts of a second", genai.APIError{Code: 429, Status: "RESOURCE_EXHAUSTED", Details: []map[string]any{retryInfo("1.5s")}}, nil, ErrRateLimited, 1500 * time.Millisecond},
		{"429 without RetryInfo", genai.APIError{Code: 429, Status: "429 Too Many Requests", Message: "Too Many Requests"}, nil, ErrRateLimited, 0},
		{"429 with a delay that is no duration", genai.APIError{Code: 429, Details: []map[string]any{retryInfo("soon")}}, nil, ErrRateLimited, 0},
		{"401", genai.APIError{Code: 401, Status: "UNAUTHENTICATED", Message: "API key missing"}, nil, ErrBadAPIKey, 0},
		{"403 for a leaked key", genai.APIError{Code: 403, Status: "PERMISSION_DENIED", Message: "Your API key was reported as leaked. Please use another API key."}, nil, ErrBadAPIKey, 0},
		{"400 API_KEY_INVALID", genai.APIError{Code: 400, Status: "INVALID_ARGUMENT", Message: "API key not valid. Please pass a valid API key.", Details: []map[string]any{keyInvalid()}}, nil, ErrBadAPIKey, 0},
		{"400 API_KEY_INVALID, in other words", genai.APIError{Code: 400, Status: "INVALID_ARGUMENT", Message: "The key is expired.", Details: []map[string]any{keyInvalid()}}, nil, ErrBadAPIKey, 0},
		{"403 for a file that is gone", genai.APIError{Code: 403, Status: "PERMISSION_DENIED", Message: "You do not have permission to access the File abc-123 or it may not exist."}, ErrBadModel, errFileGone, 0},
		{"404 when the model was asked", genai.APIError{Code: 404, Status: "NOT_FOUND", Message: "models/gemini-x is not found for API version v1"}, ErrBadModel, ErrBadModel, 0},
		{"404 when a file was asked", genai.APIError{Code: 404, Status: "NOT_FOUND", Message: "Requested entity was not found."}, errFileGone, errFileGone, 0},
		{"404 that means nothing special", genai.APIError{Code: 404, Status: "NOT_FOUND"}, nil, nil, 0},
		{"400 for the request", genai.APIError{Code: 400, Status: "INVALID_ARGUMENT", Message: "Request contains an invalid argument."}, ErrBadModel, nil, 0},
		{"408", genai.APIError{Code: 408, Status: "408 Request Timeout"}, nil, ErrUnavailable, 0},
		{"500", genai.APIError{Code: 500, Status: "INTERNAL", Message: "An internal error has occurred."}, nil, ErrUnavailable, 0},
		{"503", genai.APIError{Code: 503, Status: "UNAVAILABLE", Message: "The model is overloaded."}, nil, ErrUnavailable, 0},
		{"504", genai.APIError{Code: 504, Status: "DEADLINE_EXCEEDED"}, nil, ErrUnavailable, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// As the SDK hands it up: wrapped with %w.
			got := mapError(context.Background(), fmt.Errorf("doRequest: %w", tt.err), tt.notFound)
			checkKind(t, got, tt.want)
			if wait := RetryAfter(got); wait != tt.wantWait {
				t.Errorf("RetryAfter = %v, want %v", wait, tt.wantWait)
			}
			// The SDK's error stays inside, for whoever needs its details.
			var apiErr genai.APIError
			if !errors.As(got, &apiErr) || apiErr.Code != tt.err.Code {
				t.Errorf("errors.As found no genai.APIError with code %d in %v", tt.err.Code, got)
			}
		})
	}
}

// Files.Upload makes the error of its first request text, with %s: mapError
// reads the code, and the wait, from the text.
func TestMapErrorUploadText(t *testing.T) {
	asText := func(e genai.APIError) error {
		return fmt.Errorf("Failed to create file. Ran into an error: %s", e)
	}
	tests := []struct {
		name     string
		err      error
		want     error
		wantWait time.Duration
	}{
		{"429", asText(genai.APIError{Code: 429, Status: "RESOURCE_EXHAUSTED", Message: "Quota exceeded", Details: []map[string]any{retryInfo("2.5s")}}), ErrRateLimited, 2500 * time.Millisecond},
		{"400 API_KEY_INVALID", asText(genai.APIError{Code: 400, Status: "INVALID_ARGUMENT", Message: "API key not valid. Please pass a valid API key.", Details: []map[string]any{keyInvalid()}}), ErrBadAPIKey, 0},
		{"403", asText(genai.APIError{Code: 403, Status: "PERMISSION_DENIED", Message: "Method doesn't allow unregistered callers"}), ErrBadAPIKey, 0},
		{"503 in plain text", asText(genai.APIError{Code: 503, Status: "503 Service Unavailable", Message: "Service Unavailable"}), ErrUnavailable, 0},
		{"400 for the file", asText(genai.APIError{Code: 400, Status: "INVALID_ARGUMENT", Message: "Unsupported MIME type"}), nil, 0},
		{"the network", errors.New(`Failed to create file. Ran into an error: doRequest: error sending request: Post "https://generativelanguage.googleapis.com/upload/v1/files": dial tcp: lookup generativelanguage.googleapis.com: no such host`), ErrUnavailable, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mapError(context.Background(), tt.err, nil)
			if tt.want == nil {
				if got != tt.err {
					t.Errorf("mapError = %v, want the error as it is", got)
				}
				return
			}
			checkKind(t, got, tt.want)
			if wait := RetryAfter(got); wait != tt.wantWait {
				t.Errorf("RetryAfter = %v, want %v", wait, tt.wantWait)
			}
		})
	}
}

func TestMapErrorOtherErrors(t *testing.T) {
	bg := context.Background()
	expired, cancel := context.WithTimeout(bg, -time.Second)
	defer cancel()
	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want error // nil: none of the sentinels
	}{
		{"a network error", bg, fmt.Errorf("doRequest: error sending request: %w", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}), ErrUnavailable},
		{"an answer that broke off", bg, fmt.Errorf("read the answer: %w", io.ErrUnexpectedEOF), ErrUnavailable},
		{"the call's timeout", bg, fmt.Errorf("doRequest: %w", context.DeadlineExceeded), ErrUnavailable},
		{"a timeout that the SDK made text", expired, errors.New("Failed to create file. Ran into an error: context deadline exceeded"), ErrUnavailable},
		{"something else", bg, errors.New("send finalize command but doesn't receive final status"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mapError(tt.ctx, tt.err, nil)
			if tt.want == nil {
				if got != tt.err {
					t.Errorf("mapError = %v, want the error as it is", got)
				}
				return
			}
			checkKind(t, got, tt.want)
		})
	}

	t.Run("the caller cancelled", func(t *testing.T) {
		ctx, stop := context.WithCancel(bg)
		stop()
		err := fmt.Errorf("doRequest: %w", context.Canceled)
		got := mapError(ctx, err, nil)
		if got != err || !errors.Is(got, context.Canceled) {
			t.Errorf("mapError = %v, want the error as it is", got)
		}
	})
	t.Run("nil", func(t *testing.T) {
		if got := mapError(bg, nil, ErrBadModel); got != nil {
			t.Errorf("mapError(nil) = %v, want nil", got)
		}
	})
	t.Run("mapped already", func(t *testing.T) {
		err := &apiError{kind: ErrUnavailable, err: errors.New("the Gemini SDK panicked")}
		if got := mapError(bg, err, nil); got != err {
			t.Errorf("mapError = %v, want the same error", got)
		}
	})
}

// An SDK error that quotes a request or an answer is replaced, so that no
// log can hold a prompt or a model's answer.
func TestMapErrorLeavesOutBodies(t *testing.T) {
	for _, text := range []string{
		"deserializeUnaryResponse: error unmarshalling response: unexpected EOF\n{\"candidates\": [{\"content\": {\"parts\": [{\"text\": \"SECRET answer",
		"buildRequest: error encoding body map[contents:SECRET prompt]: json: unsupported value",
		"newAPIError: error reading response body: unexpected EOF. Response: SECRET answer",
	} {
		got := mapError(context.Background(), errors.New(text), nil)
		checkKind(t, got, ErrUnavailable)
		if strings.Contains(got.Error(), "SECRET") {
			t.Errorf("mapError kept the body: %v", got)
		}
	}
}

func TestErrorClassAndStatus(t *testing.T) {
	tests := []struct {
		err        error
		wantClass  string
		wantStatus int
	}{
		{&apiError{kind: ErrRateLimited, err: genai.APIError{Code: 429}}, "rate_limited", 429},
		{&apiError{kind: ErrBadAPIKey, err: errors.New("Failed to create file. Ran into an error: Error 403, Message: x, Status: PERMISSION_DENIED, Details: []")}, "bad_api_key", 403},
		{fmt.Errorf("%w: empty", ErrInvalidOutput), "invalid_output", 0},
		{ErrNotConfigured, "not_configured", 0},
		{fmt.Errorf("doRequest: %w", context.Canceled), "canceled", 0},
		{errors.New("something else"), "other", 0},
	}
	for _, tt := range tests {
		if got := ErrorClass(tt.err); got != tt.wantClass {
			t.Errorf("ErrorClass(%v) = %q, want %q", tt.err, got, tt.wantClass)
		}
		if got := httpStatus(tt.err); got != tt.wantStatus {
			t.Errorf("httpStatus(%v) = %d, want %d", tt.err, got, tt.wantStatus)
		}
	}
}

func TestRateLimitError(t *testing.T) {
	err := RateLimitError(3 * time.Minute)
	checkKind(t, err, ErrRateLimited)
	if wait := RetryAfter(fmt.Errorf("upload: %w", err)); wait != 3*time.Minute {
		t.Errorf("RetryAfter = %v, want 3m, even when wrapped", wait)
	}
}

func TestRetryAfterOfOtherErrors(t *testing.T) {
	for _, err := range []error{nil, errors.New("x"), ErrRateLimited, &apiError{kind: ErrUnavailable, err: errors.New("x")}} {
		if got := RetryAfter(err); got != 0 {
			t.Errorf("RetryAfter(%v) = %v, want 0", err, got)
		}
	}
}
