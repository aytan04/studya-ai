package response

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// AppError is an error that knows its HTTP status.
// Services return these; handlers pass them to response.Error.
type AppError struct {
	Status  int
	Message string
	Fields  []FieldError
	Err     error // the real cause, logged but never sent to the client
	// RetryAfter, when more than 0, is how long the client should wait before
	// it tries again: Abort sends it as the Retry-After header, in whole
	// seconds. A 429 or a 503 may have one.
	RetryAfter time.Duration
}

type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (e *AppError) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}

func (e *AppError) Unwrap() error { return e.Err }

func New(status int, message string) *AppError {
	return &AppError{Status: status, Message: message}
}

func BadRequest(message string) *AppError   { return New(http.StatusBadRequest, message) }
func Unauthorized(message string) *AppError { return New(http.StatusUnauthorized, message) }
func Forbidden(message string) *AppError    { return New(http.StatusForbidden, message) }
func NotFound(message string) *AppError     { return New(http.StatusNotFound, message) }
func Conflict(message string) *AppError     { return New(http.StatusConflict, message) }
func TooManyRequests() *AppError {
	return New(http.StatusTooManyRequests, "Too many requests, try again later")
}

func Internal(err error) *AppError {
	return &AppError{Status: http.StatusInternalServerError, Message: "Internal server error", Err: err}
}

// FromError turns any error into an AppError.
// It does the job of Nextudy's HttpExceptionFilter + PrismaClientExceptionFilter.
func FromError(err error) *AppError {
	var appErr *AppError
	if errors.As(err, &appErr) {
		return appErr
	}

	// Request body problems (gin binding).
	// The JSON decoder hands up the reader's error as it is: past
	// middleware.BodyLimit, that is a *http.MaxBytesError.
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return New(http.StatusRequestEntityTooLarge, "Request body is too large")
	}
	var ve validator.ValidationErrors
	if errors.As(err, &ve) {
		fields := make([]FieldError, 0, len(ve))
		for _, fe := range ve {
			fields = append(fields, FieldError{Field: fe.Field(), Message: fieldMessage(fe)})
		}
		return &AppError{Status: http.StatusBadRequest, Message: "Validation failed", Fields: fields}
	}
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	// A body cut off mid-JSON comes back from the decoder as io.ErrUnexpectedEOF.
	if errors.As(err, &syntaxErr) || errors.As(err, &typeErr) || errors.Is(err, io.ErrUnexpectedEOF) {
		return BadRequest("Invalid JSON body")
	}
	if errors.Is(err, io.EOF) {
		return BadRequest("Request body is empty")
	}
	// Binding a query or a form hands up strconv's error as it is for a value
	// that is not a number, like ?workspaceId=abc. It is the client's mistake,
	// not a 500.
	var numErr *strconv.NumError
	if errors.As(err, &numErr) {
		return BadRequest("Invalid number in the request")
	}

	// Database problems (the Prisma filter in Nextudy).
	if errors.Is(err, pgx.ErrNoRows) {
		return NotFound("Resource not found")
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505": // unique_violation (Prisma P2002)
			return &AppError{Status: http.StatusConflict, Message: "Resource already exists", Err: err}
		case "23503": // foreign_key_violation (Prisma P2003)
			return &AppError{Status: http.StatusBadRequest, Message: "Related resource does not exist", Err: err}
		case "23502", "22P02", "23514": // not null, bad input syntax, check constraint
			return &AppError{Status: http.StatusBadRequest, Message: "Invalid data", Err: err}
		case "22021", "22P05": // a NUL byte (U+0000), which no text (22021) or jsonb (22P05) value can hold
			return &AppError{Status: http.StatusBadRequest, Message: "Invalid data", Err: err}
		}
	}

	return Internal(err)
}

func fieldMessage(fe validator.FieldError) string {
	switch fe.Tag() {
	case "required":
		return "is required"
	case "email":
		return "must be a valid email"
	case "min":
		return fmt.Sprintf("must be at least %s", fe.Param())
	case "max":
		return fmt.Sprintf("must be at most %s", fe.Param())
	case "oneof":
		return fmt.Sprintf("must be one of: %s", fe.Param())
	default:
		return "is invalid"
	}
}

// UseJSONFieldNames makes validation errors name a field the way the JSON body
// does ("email", not "Email"). Call it before any request is bound: the
// validator keeps a struct's field names from the first time it checks one.
// server.NewRouter calls it, and so must a test that builds its own engine.
func UseJSONFieldNames() {
	if v, ok := binding.Validator.Engine().(*validator.Validate); ok {
		v.RegisterTagNameFunc(jsonFieldName)
	}
}

// jsonFieldName names a struct field the way the request does: by its json
// tag or, in a struct for a query or a form, which has none, by its form tag.
func jsonFieldName(f reflect.StructField) string {
	tag := f.Tag.Get("json")
	if tag == "" {
		tag = f.Tag.Get("form")
	}
	name, _, _ := strings.Cut(tag, ",")
	if name == "-" {
		return ""
	}
	return name
}
