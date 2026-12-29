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

// MemberAddedEmail tells a user that the owner of a workspace added them to
// it. workspaceURL is the link that opens the workspace.
func MemberAddedEmail(toEmail, toName, workspaceName, workspaceURL string) (Message, error) {
	return build("added", toEmail, emailData{
		Subject:   "You were added to " + oneLine(workspaceName),
		Name:      toName,
		Workspace: workspaceName,
		URL:       workspaceURL,
	})
}

// InviteEmail invites someone without an account to a workspace. acceptURL is
// the link that accepts the invite. It works for expiresIn, which the email
// gives in days.
func InviteEmail(toEmail, workspaceName, acceptURL string, expiresIn time.Duration) (Message, error) {
	return build("invite", toEmail, emailData{
		Subject:   "You're invited to " + oneLine(workspaceName) + " on Studya",
		Workspace: workspaceName,
		URL:       acceptURL,
		ExpiresIn: inDays(expiresIn),
	})
}

// contactSubject starts the subject of every contact email, so that the
// inbox can sort them.
const contactSubject = "[studya contact] "

// ContactMessage is one message of the contact form, as ContactEmail needs
// it. ID is its row in contact_messages.
type ContactMessage struct {
	ID                            int64
	Name, Email, Subject, Message string
}

// ContactEmail is the email that takes msg to the team's inbox, toEmail
// (CONTACT_TO_EMAIL). It comes from the app's own sender, never from the
// visitor's address, which mail servers would refuse as forged. Its
// Reply-To is the visitor instead, so a reply from the inbox reaches them.
// The message keeps its line breaks; the name and the subject go on one
// line each.
func ContactEmail(toEmail string, msg ContactMessage) (Message, error) {
	data := contactData{
		Subject: contactSubject + oneLine(msg.Subject),
		ID:      msg.ID,
		Name:    oneLine(msg.Name),
		Email:   msg.Email,
		Topic:   oneLine(msg.Subject),
		Lines:   lines(msg.Message),
	}
	html, text, err := render("contact", data)
	if err != nil {
		return Message{}, err
	}
	return Message{
		ToEmail:      toEmail,
		ReplyToEmail: msg.Email,
		ReplyToName:  data.Name,
		Subject:      data.Subject,
		HTML:         html,
		Text:         text,
	}, nil
}

// contactData is what the contact email's templates get.
type contactData struct {
	Subject string   // the email's subject, also the <title> of the HTML version
	ID      int64    // the message's row in contact_messages
	Name    string   // the visitor's name
	Email   string   // the visitor's email address
	Topic   string   // the subject that the visitor wrote
	Lines   []string // the message, one item per line
}

// emailData is what the templates get. Each email uses the fields it needs.
type emailData struct {
	Subject   string // also the <title> of the HTML version
	Name      string // the greeting leaves it out when empty
	Workspace string // the workspace's name, in the invite emails
	URL       string
	ExpiresIn string // how long URL works, like "30 minutes"
}

// build renders the email called name, as HTML and as text, into a Message.
func build(name, toEmail string, data emailData) (Message, error) {
	// One line each, however they were typed: line breaks in them could make
	// up paragraphs of their own in the text version.
	data.Name = oneLine(data.Name)
	data.Workspace = oneLine(data.Workspace)

	html, text, err := render(name, data)
	if err != nil {
		return Message{}, err
	}
	return Message{ToEmail: toEmail, ToName: data.Name, Subject: data.Subject, HTML: html, Text: text}, nil
}

// render renders the email called name with data, as HTML and as text.
func render(name string, data any) (html, text string, err error) {
	var h, t strings.Builder
	if err := htmlTemplates.ExecuteTemplate(&h, name, data); err != nil {
		return "", "", fmt.Errorf("render the %s email as HTML: %w", name, err)
	}
	if err := textTemplates.ExecuteTemplate(&t, name, data); err != nil {
		return "", "", fmt.Errorf("render the %s email as text: %w", name, err)
	}
	return h.String(), t.String(), nil
}

// oneLine puts the words of s on one line, one space apart: no line breaks,
// no tabs, no spaces at the ends. A subject must be one line too.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// lines splits s into its lines, whether they end in \n, \r\n or \r.
func lines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Split(strings.ReplaceAll(s, "\r", "\n"), "\n")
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

// inDays gives d in whole days, like "7 days" or "1 day", rounded down as
// inMinutes does, and never "0 days".
func inDays(d time.Duration) string {
	n := max(int(d/(24*time.Hour)), 1)
	if n == 1 {
		return "1 day"
	}
	return strconv.Itoa(n) + " days"
}

// htmlTemplates holds the HTML version of each email, and the frame they share
// ("top" and "bottom"; inline styles, since many mail clients drop <style>).
// html/template escapes each value for where it goes, so a name like
// "<b>Ayten</b>" shows as typed instead of turning into markup. So does a
// workspace's name, which any owner can choose, and all that a visitor
// writes in the contact form.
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

{{define "added"}}{{template "top" .}}
<p style="margin:0 0 16px;">Hi{{with .Name}} {{.}}{{end}},</p>
<p style="margin:0 0 24px;">You were added to the workspace <strong>{{.Workspace}}</strong> on Studya. Open it with this button:</p>
<table role="presentation" cellpadding="0" cellspacing="0" style="margin:0 0 24px;"><tr>
<td style="border-radius:6px;background-color:#4f46e5;"><a href="{{.URL}}" style="display:inline-block;padding:12px 24px;font-weight:bold;color:#ffffff;text-decoration:none;">Open the workspace</a></td>
</tr></table>
<p style="margin:0;font-size:13px;line-height:20px;color:#71717a;">If the button does not work, open this link:<br><a href="{{.URL}}" style="color:#4f46e5;word-break:break-all;">{{.URL}}</a></p>
{{template "bottom"}}{{end}}

{{define "invite"}}{{template "top" .}}
<p style="margin:0 0 16px;">Hi,</p>
<p style="margin:0 0 16px;">You're invited to the workspace <strong>{{.Workspace}}</strong> on Studya.</p>
<p style="margin:0 0 24px;">Create an account with this email address, then open the link.</p>
<table role="presentation" cellpadding="0" cellspacing="0" style="margin:0 0 24px;"><tr>
<td style="border-radius:6px;background-color:#4f46e5;"><a href="{{.URL}}" style="display:inline-block;padding:12px 24px;font-weight:bold;color:#ffffff;text-decoration:none;">Accept the invite</a></td>
</tr></table>
<p style="margin:0 0 16px;">This link expires in {{.ExpiresIn}}.</p>
<p style="margin:0 0 24px;">If you did not expect this invite, ignore this email.</p>
<p style="margin:0;font-size:13px;line-height:20px;color:#71717a;">If the button does not work, open this link:<br><a href="{{.URL}}" style="color:#4f46e5;word-break:break-all;">{{.URL}}</a></p>
{{template "bottom"}}{{end}}

{{define "contact"}}{{template "top" .}}
<p style="margin:0 0 16px;">A new message came through the contact form of Studya.</p>
<p style="margin:0 0 16px;"><strong>From:</strong> {{.Name}} &lt;{{.Email}}&gt;<br><strong>Subject:</strong> {{.Topic}}</p>
<p style="margin:0 0 24px;padding:16px;background-color:#f4f4f5;border-radius:6px;word-break:break-word;">{{range $i, $line := .Lines}}{{if $i}}<br>{{end}}{{$line}}{{end}}</p>
<p style="margin:0;font-size:13px;line-height:20px;color:#71717a;">Reply to this email to answer {{.Name}}. This is contact message {{.ID}}.</p>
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

{{define "added"}}Hi{{with .Name}} {{.}}{{end}},

You were added to the workspace {{.Workspace}} on Studya. To open it, open this link:

{{.URL}}
{{end}}

{{define "invite"}}Hi,

You're invited to the workspace {{.Workspace}} on Studya.

Create an account with this email address, then open the link:

{{.URL}}

This link expires in {{.ExpiresIn}}.

If you did not expect this invite, ignore this email.
{{end}}

{{define "contact"}}A new message came through the contact form of Studya.

From: {{.Name}} <{{.Email}}>
Subject: {{.Topic}}

{{range .Lines}}{{.}}
{{end}}
Reply to this email to answer {{.Name}}. This is contact message {{.ID}}.
{{end}}
`))
