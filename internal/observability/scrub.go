package observability

import (
	"regexp"
	"strings"

	"github.com/getsentry/sentry-go"
)

// droppedHeaders are the request headers that never reach Sentry: the ones
// that carry a token or a cookie, the ones that carry the client's IP, and
// Referer, the page that sent the request, whose URL can hold a token (the
// reset link's ?token=, when the frontend and the API share a domain). The
// names are in lower case.
var droppedHeaders = map[string]bool{
	"authorization":   true,
	"cookie":          true,
	"set-cookie":      true,
	"x-forwarded-for": true,
	"x-real-ip":       true,
	"forwarded":       true,
	"referer":         true,
}

var (
	// tokenPattern finds a JSON Web Token: three base64url parts, the
	// first of which starts with "eyJ", as the header of every JWT does
	// (`{"` encoded). So an IP address like 127.0.0.1, or a version like
	// 1.2.3, is left alone.
	tokenPattern = regexp.MustCompile(`eyJ[A-Za-z0-9_-]*\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`)
	// emailPattern finds what looks like an email address, in any
	// alphabet: aytən@example.com too.
	emailPattern = regexp.MustCompile(`[\p{L}\p{N}._%+-]+@[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)+`)
)

// Scrub is the BeforeSend of every event and the BeforeSendTransaction of
// every transaction (see ClientOptions). It takes out of event what must
// never leave the server, and returns it:
//
//   - the request's body, its cookies and its query string, which can hold
//     a WebSocket ticket or a token, and the headers of droppedHeaders;
//   - the user, but for their id: no email, no IP address;
//   - every email address and JWT in the message, in the exceptions and in
//     the breadcrumbs, which become "[email]" and "[token]".
//
// It changes event, and reads nothing else: a test can check it as it is.
func Scrub(event *sentry.Event, _ *sentry.EventHint) *sentry.Event {
	if event == nil {
		return nil
	}
	if r := event.Request; r != nil {
		r.Data, r.Cookies, r.QueryString, r.Env = "", "", "", nil
		url, _, _ := strings.Cut(r.URL, "?")
		r.URL = scrubText(url)
		for name := range r.Headers {
			if droppedHeaders[strings.ToLower(name)] {
				delete(r.Headers, name)
			}
		}
	}
	event.User = sentry.User{ID: event.User.ID}
	event.Message = scrubText(event.Message)
	for i := range event.Exception {
		event.Exception[i].Value = scrubText(event.Exception[i].Value)
	}
	for _, b := range event.Breadcrumbs {
		if b != nil {
			b.Message = scrubText(b.Message)
		}
	}
	return event
}

// scrubText puts "[token]" for each JWT of s, and "[email]" for each email
// address.
func scrubText(s string) string {
	s = tokenPattern.ReplaceAllString(s, "[token]")
	return emailPattern.ReplaceAllString(s, "[email]")
}
