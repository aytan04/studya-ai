// Package contact serves the public contact form, POST /contact: anyone, signed
// in or not, writes to the team, and the team's inbox gets the message by
// email.
package contact

import (
	"strings"
	"unicode"
)

// MessageRequest is the body of POST /contact. The handler checks its limits
// on the clean text only: after clean has tidied it up.
//
// Website is the honeypot: a field that the frontend hides from people, so
// that only a bot fills it in (see Service.Send). It is left out of the API
// docs, so that bots do not read about it there.
type MessageRequest struct {
	Name    string `json:"name" binding:"required,max=100"`
	Email   string `json:"email" binding:"required,email,max=254"`
	Subject string `json:"subject" binding:"required,max=200"`
	Message string `json:"message" binding:"required,min=10,max=5000"`
	Website string `json:"website" swaggerignore:"true"`
}

// MessageResponse is the answer of POST /contact.
type MessageResponse struct {
	Message string `json:"message"`
}

// thanks is the answer to every message that passes the checks, a person's
// or a bot's: a bot must not learn that its message was dropped.
const thanks = "Thanks! We will reply to your email soon."

// clean returns req with its text tidied up:
//
//   - The name, the email and the subject go on one line: each run of
//     spaces, tabs, line breaks and other control characters (such as NUL,
//     which Postgres cannot store) becomes one space, and the ends lose
//     theirs. The name and the subject end up in the email's headers (the
//     subject, the reply-to name), where a line break could start a header
//     of the visitor's own. An email with a space left inside fails the
//     check after.
//   - The message keeps its tabs and its line breaks, each written as \n,
//     and loses its other control characters and the spaces at its ends.
//   - The honeypot loses the spaces at its ends.
func (req MessageRequest) clean() MessageRequest {
	return MessageRequest{
		Name:    oneLine(req.Name),
		Email:   oneLine(req.Email),
		Subject: oneLine(req.Subject),
		Message: strings.TrimSpace(withoutControls(lineBreaks(req.Message))),
		Website: strings.TrimSpace(req.Website),
	}
}

// oneLine puts the words of s on one line, one space apart. A control
// character counts as a space, so a NUL between two words parts them.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// withoutControls drops the control characters of s, but for its tabs and
// its line breaks, \n. It is for the message.
func withoutControls(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1 // drop it
		}
		return r
	}, s)
}

// lineBreaks writes each line break of s as \n, however it was typed: \r\n
// (as Windows does) or \r.
func lineBreaks(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}
