package contact

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/middleware"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/testutil"
)

// thanksBody is the whole answer to a message that passes the checks.
const thanksBody = `{"success":true,"data":{"message":"Thanks! We will reply to your email soon."}}`

// newTestRouter serves POST /contact on repo and mailer, with the error
// middleware that turns errors into answers, as the real router does, and
// no rate limit. The email goes out before the answer.
func newTestRouter(repo *fakeRepository, mailer *fakeMailer) *gin.Engine {
	gin.SetMode(gin.TestMode)
	response.UseJSONFieldNames()
	s := NewService(repo, mailer, testInbox, slog.New(slog.DiscardHandler))
	s.runAsync = func(work func()) { work() }
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	RegisterRoutes(r, NewHandler(s), func(*gin.Context) {})
	return r
}

// body is a message as JSON, with these fields changed.
func body(t *testing.T, change func(m map[string]any)) string {
	t.Helper()
	m := map[string]any{
		"name":    testMessage.Name,
		"email":   testMessage.Email,
		"subject": testMessage.Subject,
		"message": testMessage.Message,
		"website": "",
	}
	if change != nil {
		change(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHandlerThanks(t *testing.T) {
	repo, mailer := &fakeRepository{}, &fakeMailer{}
	r := newTestRouter(repo, mailer)

	res := testutil.Do(t, r, http.MethodPost, "/contact", "", body(t, func(m map[string]any) {
		m["name"] = " Ana\r\nVisitor "
		m["email"] = " ana@example.com " // a phone keyboard adds the space
	}))
	testutil.MustStatus(t, res, http.StatusOK)
	if string(res.Body) != thanksBody {
		t.Errorf("body = %s, want %s", res.Body, thanksBody)
	}
	// Saved clean, with the client's IP (httptest's is 192.0.2.1).
	want := testMessage
	if rows := repo.rows(); len(rows) != 1 || rows[0].msg != want || rows[0].ip != testIP {
		t.Errorf("saved %+v, want %+v from %s", rows, want, testIP)
	}
	if sent := mailer.emails(); len(sent) != 1 || sent[0].ReplyToEmail != "ana@example.com" {
		t.Errorf("sent %+v, want one email that replies to ana@example.com", sent)
	}
}

// A bot that fills the honeypot gets the very same answer as a person:
// status, headers and body, byte for byte. Nothing is saved or sent.
func TestHandlerHoneypotLooksTheSame(t *testing.T) {
	person := testutil.Do(t, newTestRouter(&fakeRepository{}, &fakeMailer{}), http.MethodPost, "/contact", "", body(t, nil))

	repo, mailer := &fakeRepository{}, &fakeMailer{}
	bot := testutil.Do(t, newTestRouter(repo, mailer), http.MethodPost, "/contact", "", body(t, func(m map[string]any) {
		m["website"] = "https://spam.example"
	}))

	if bot.Status != person.Status || !bytes.Equal(bot.Body, person.Body) || !reflect.DeepEqual(bot.Header, person.Header) {
		t.Errorf("the bot got %d %v %s,\nthe person %d %v %s", bot.Status, bot.Header, bot.Body, person.Status, person.Header, person.Body)
	}
	if rows, sent := repo.rows(), mailer.emails(); len(rows) != 0 || len(sent) != 0 {
		t.Errorf("saved %+v and sent %+v for the bot, want nothing", rows, sent)
	}
}

// The checks count the clean text. What fails them is never saved.
func TestHandlerChecksTheCleanText(t *testing.T) {
	tests := []struct {
		name   string
		change func(m map[string]any)
		want   []response.FieldError // nil: the message passes
	}{
		{"nothing sent", func(m map[string]any) { clear(m) }, []response.FieldError{
			{Field: "name", Message: "is required"},
			{Field: "email", Message: "is required"},
			{Field: "subject", Message: "is required"},
			{Field: "message", Message: "is required"},
		}},
		{"a name of spaces", func(m map[string]any) { m["name"] = " \r\n\t " }, []response.FieldError{{Field: "name", Message: "is required"}}},
		{"a subject of spaces", func(m map[string]any) { m["subject"] = "   " }, []response.FieldError{{Field: "subject", Message: "is required"}}},
		{"a message short once trimmed", func(m map[string]any) { m["message"] = "     short     " }, []response.FieldError{{Field: "message", Message: "must be at least 10"}}},
		{"a message of 9 characters once trimmed", func(m map[string]any) { m["message"] = " 012345678 " }, []response.FieldError{{Field: "message", Message: "must be at least 10"}}},
		{"a message of 10 characters", func(m map[string]any) { m["message"] = " 0123456789 " }, nil},
		{"a name of 101 characters", func(m map[string]any) { m["name"] = strings.Repeat("ə", 101) }, []response.FieldError{{Field: "name", Message: "must be at most 100"}}},
		// The limit counts the trimmed text, and letters, not bytes.
		{"a name of 100 characters, with spaces around", func(m map[string]any) { m["name"] = "  " + strings.Repeat("ə", 100) + "  " }, nil},
		{"a subject of 201 characters", func(m map[string]any) { m["subject"] = strings.Repeat("s", 201) }, []response.FieldError{{Field: "subject", Message: "must be at most 200"}}},
		{"a message of 5001 characters", func(m map[string]any) { m["message"] = strings.Repeat("m", 5001) }, []response.FieldError{{Field: "message", Message: "must be at most 5000"}}},
		{"a message of 5000 characters", func(m map[string]any) { m["message"] = strings.Repeat("m", 5000) }, nil},
		{"not an email", func(m map[string]any) { m["email"] = "ana" }, []response.FieldError{{Field: "email", Message: "must be a valid email"}}},
		{"two lines in the email", func(m map[string]any) { m["email"] = "ana@example.com\r\nBcc: x@evil.example" }, []response.FieldError{{Field: "email", Message: "must be a valid email"}}},
		{"an email of 255 characters", func(m map[string]any) { m["email"] = strings.Repeat("a", 243) + "@example.com" }, []response.FieldError{{Field: "email", Message: "must be at most 254"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &fakeRepository{}
			res := testutil.Do(t, newTestRouter(repo, &fakeMailer{}), http.MethodPost, "/contact", "", body(t, tt.change))
			if tt.want == nil {
				testutil.MustStatus(t, res, http.StatusOK)
				if len(repo.rows()) != 1 {
					t.Errorf("saved %d messages, want 1", len(repo.rows()))
				}
				return
			}
			testutil.MustFail(t, res, http.StatusBadRequest, "Validation failed")
			if !reflect.DeepEqual(res.Errors, tt.want) {
				t.Errorf("errors = %+v, want %+v", res.Errors, tt.want)
			}
			if len(repo.rows()) != 0 {
				t.Errorf("saved %+v, want nothing", repo.rows())
			}
		})
	}
}

// The honeypot is checked after the fields: a bot's mistakes get the same
// 400 as a person's, so a filled honeypot shows in no answer.
func TestHandlerChecksBeforeTheHoneypot(t *testing.T) {
	bad := func(website string) testutil.Result {
		return testutil.Do(t, newTestRouter(&fakeRepository{}, &fakeMailer{}), http.MethodPost, "/contact", "", body(t, func(m map[string]any) {
			m["email"], m["website"] = "ana", website
		}))
	}
	person, bot := bad(""), bad("https://spam.example")
	if bot.Status != http.StatusBadRequest || bot.Status != person.Status || bot.Message != person.Message || !reflect.DeepEqual(bot.Errors, person.Errors) {
		t.Errorf("the bot got %s,\nthe person %s", bot, person)
	}
}

// A body that is not the JSON of a message gets the API's usual 400s.
func TestHandlerBadBodies(t *testing.T) {
	tests := []struct {
		name, body, message string
	}{
		{"no body", "", "Request body is empty"},
		{"broken JSON", `{"name": "Ana"`, "Invalid JSON body"},
		{"not an object", `["Ana"]`, "Invalid JSON body"},
		{"a number for a text", `{"name": 42}`, "Invalid JSON body"},
		// null decodes into an empty message, which the checks refuse.
		{"null", `null`, "Validation failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &fakeRepository{}
			res := testutil.Do(t, newTestRouter(repo, &fakeMailer{}), http.MethodPost, "/contact", "", tt.body)
			testutil.MustFail(t, res, http.StatusBadRequest, tt.message)
			if len(repo.rows()) != 0 {
				t.Errorf("saved %+v, want nothing", repo.rows())
			}
		})
	}
}
