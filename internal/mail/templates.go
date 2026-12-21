package mail

import (
	"fmt"
	htmltemplate "html/template"
	"strconv"
	"strings"
	texttemplate "text/template"
	"time"
)

// PasswordResetEmail is the email with resetURL, the link to choose a new
// password. The link works for expiresIn, which the email gives in minutes.
func PasswordResetEmail(toEmail, toName, resetURL string, expiresIn time.Duration) (Message, error) {
	return build("reset", toEmail, emailData{
		Subject:   "Reset your Studya password",
		Name:      toName,
		URL:       resetURL,
		ExpiresIn: inMinutes(expiresIn),
	})
}

// PasswordChangedEmail tells the user their password was just changed, so a
// change they did not make does not go unnoticed. It goes out after a reset.
func PasswordChangedEmail(toEmail, toName string) (Message, error) {
	return build("changed", toEmail, emailData{Subject: "Your Studya password was changed", Name: toName})
}

// emailData is what the templates get. Each email uses the fields it needs.
type emailData struct {
	Subject   string // also the <title> of the HTML version
	Name      string // the greeting leaves it out when empty
	URL       string
	ExpiresIn string // how long URL works, like "30 minutes"
}

// build renders the email called name, as HTML and as text, into a Message.
func build(name, toEmail string, data emailData) (Message, error) {
	// One line, however the name was typed: line breaks in it could make up
	// paragraphs of their own in the text version.
	data.Name = strings.Join(strings.Fields(data.Name), " ")

	var html, text strings.Builder
	if err := htmlTemplates.ExecuteTemplate(&html, name, data); err != nil {
		return Message{}, fmt.Errorf("render the %s email as HTML: %w", name, err)
	}
	if err := textTemplates.ExecuteTemplate(&text, name, data); err != nil {
		return Message{}, fmt.Errorf("render the %s email as text: %w", name, err)
	}
	return Message{ToEmail: toEmail, ToName: data.Name, Subject: data.Subject, HTML: html.String(), Text: text.String()}, nil
}

// inMinutes gives d in whole minutes, like "30 minutes" or "1 minute". It
// rounds down, so the email does not promise more time than the link has, but
// never says "0 minutes".
func inMinutes(d time.Duration) string {
	n := max(int(d/time.Minute), 1)
	if n == 1 {
		return "1 minute"
	}
	return strconv.Itoa(n) + " minutes"
}

// htmlTemplates holds the HTML version of each email, and the frame they share
// ("top" and "bottom"; inline styles, since many mail clients drop <style>).
// html/template escapes each value for where it goes, so a name like
// "<b>Ayten</b>" shows as typed instead of turning into markup.
var htmlTemplates = htmltemplate.Must(htmltemplate.New("html").Parse(`
{{define "top"}}<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Subject}}</title>
</head>
<body style="margin:0;padding:0;background-color:#f4f4f5;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background-color:#f4f4f5;">
<tr><td align="center" style="padding:32px 16px;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="max-width:480px;background-color:#ffffff;border-radius:8px;">
<tr><td style="padding:32px;font-family:Arial,Helvetica,sans-serif;font-size:16px;line-height:24px;color:#18181b;">
{{end}}

{{define "bottom"}}
</td></tr>
</table>
</td></tr>
</table>
</body>
</html>
{{end}}

{{define "reset"}}{{template "top" .}}
<p style="margin:0 0 16px;">Hi{{with .Name}} {{.}}{{end}},</p>
<p style="margin:0 0 24px;">We got a request to reset the password of your Studya account. Choose a new password with this button:</p>
<table role="presentation" cellpadding="0" cellspacing="0" style="margin:0 0 24px;"><tr>
<td style="border-radius:6px;background-color:#4f46e5;"><a href="{{.URL}}" style="display:inline-block;padding:12px 24px;font-weight:bold;color:#ffffff;text-decoration:none;">Reset password</a></td>
</tr></table>
<p style="margin:0 0 16px;">This link expires in {{.ExpiresIn}}.</p>
<p style="margin:0 0 24px;">If you did not ask for this, ignore this email. Your password stays the same.</p>
<p style="margin:0;font-size:13px;line-height:20px;color:#71717a;">If the button does not work, open this link:<br><a href="{{.URL}}" style="color:#4f46e5;word-break:break-all;">{{.URL}}</a></p>
{{template "bottom"}}{{end}}

{{define "changed"}}{{template "top" .}}
<p style="margin:0 0 16px;">Hi{{with .Name}} {{.}}{{end}},</p>
<p style="margin:0 0 16px;">The password of your Studya account was just changed.</p>
<p style="margin:0;">If this was you, there is nothing else to do. If it was not, reset your password right away from the Studya sign-in page.</p>
{{template "bottom"}}{{end}}
`))

// textTemplates holds the plain-text version of each email. text/template
// escapes nothing, which is right for plain text.
var textTemplates = texttemplate.Must(texttemplate.New("text").Parse(`
{{define "reset"}}Hi{{with .Name}} {{.}}{{end}},

We got a request to reset the password of your Studya account. To choose a new password, open this link:

{{.URL}}

This link expires in {{.ExpiresIn}}.

If you did not ask for this, ignore this email. Your password stays the same.
{{end}}

{{define "changed"}}Hi{{with .Name}} {{.}}{{end}},

The password of your Studya account was just changed.

If this was you, there is nothing else to do. If it was not, reset your password right away from the Studya sign-in page.
{{end}}
`))
