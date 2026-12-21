package mail

import (
	"strings"
	"testing"
	"time"
)

// wantIn fails the test unless body, an email's version called what (HTML or
// text), holds part.
func wantIn(t *testing.T, what, body, part string) {
	t.Helper()
	if !strings.Contains(body, part) {
		t.Errorf("%s version lacks %q:\n%s", what, part, body)
	}
}

func TestPasswordResetEmail(t *testing.T) {
	const link = "https://studya.app/reset-password?token=abc123&lang=en"
	m, err := PasswordResetEmail("ayten@example.com", "Ayten", link, 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	if m.ToEmail != "ayten@example.com" || m.ToName != "Ayten" || m.Subject != "Reset your Studya password" {
		t.Errorf("got %q to %q <%s>", m.Subject, m.ToName, m.ToEmail)
	}
	for _, part := range []string{
		"Hi Ayten,",
		"This link expires in 30 minutes.",
		"If you did not ask for this, ignore this email.",
	} {
		wantIn(t, "HTML", m.HTML, part)
		wantIn(t, "text", m.Text, part)
	}
	// In HTML the & between the query parameters is written &amp;, which the
	// browser reads back as &. The text version has the link as it is.
	wantIn(t, "HTML", m.HTML, `href="https://studya.app/reset-password?token=abc123&amp;lang=en"`)
	wantIn(t, "text", m.Text, "\n"+link+"\n")
	if strings.Contains(m.Text, "<") {
		t.Errorf("text version holds markup:\n%s", m.Text)
	}
}

func TestPasswordChangedEmail(t *testing.T) {
	m, err := PasswordChangedEmail("ayten@example.com", "Ayten")
	if err != nil {
		t.Fatal(err)
	}

	if m.ToEmail != "ayten@example.com" || m.ToName != "Ayten" || m.Subject != "Your Studya password was changed" {
		t.Errorf("got %q to %q <%s>", m.Subject, m.ToName, m.ToEmail)
	}
	for _, part := range []string{"Hi Ayten,", "The password of your Studya account was just changed."} {
		wantIn(t, "HTML", m.HTML, part)
		wantIn(t, "text", m.Text, part)
	}
}

func TestGreeting(t *testing.T) {
	tests := []struct {
		name, toName, greeting string
	}{
		{"Ayten", "Ayten", "Hi Ayten,"},
		{"", "", "Hi,"},
		// One line, however it was typed: no paragraphs of its own in the email.
		{" Ayten\n\nYunus\t", "Ayten Yunus", "Hi Ayten Yunus,"},
	}
	for _, tt := range tests {
		m, err := PasswordChangedEmail("ayten@example.com", tt.name)
		if err != nil {
			t.Fatal(err)
		}
		if m.ToName != tt.toName {
			t.Errorf("name %q: ToName = %q, want %q", tt.name, m.ToName, tt.toName)
		}
		wantIn(t, "HTML", m.HTML, ">"+tt.greeting+"</p>")
		if !strings.HasPrefix(m.Text, tt.greeting+"\n") {
			t.Errorf("name %q: text version starts %q, want %q", tt.name, strings.SplitN(m.Text, "\n", 2)[0], tt.greeting)
		}
	}
}

// The HTML version escapes the name, so it shows as typed and adds no markup:
// no script, no link. The text version has it as typed.
func TestNameIsEscapedInHTML(t *testing.T) {
	const script = `<script>alert("hi")</script>`
	reset, err := PasswordResetEmail("ayten@example.com", script, "https://studya.app/reset-password?token=abc", 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := PasswordChangedEmail("ayten@example.com", script)
	if err != nil {
		t.Fatal(err)
	}
	for email, m := range map[string]Message{"reset": reset, "changed": changed} {
		wantIn(t, email+" HTML", m.HTML, "Hi &lt;script&gt;alert(&#34;hi&#34;)&lt;/script&gt;,")
		if strings.Contains(m.HTML, "<script") {
			t.Errorf("%s email: the name is a script in the HTML version:\n%s", email, m.HTML)
		}
		wantIn(t, email+" text", m.Text, "Hi "+script+",")
	}

	// The "changed" email has no link of its own, so any <a would be the name's.
	const link = `<a href="https://evil.example">Ayten</a>`
	m, err := PasswordChangedEmail("ayten@example.com", link)
	if err != nil {
		t.Fatal(err)
	}
	wantIn(t, "HTML", m.HTML, "Hi &lt;a href=&#34;https://evil.example&#34;&gt;Ayten&lt;/a&gt;,")
	if strings.Contains(m.HTML, "<a ") {
		t.Errorf("the name became a link in the HTML version:\n%s", m.HTML)
	}
}

func TestInMinutes(t *testing.T) {
	tests := []struct {
		d    time.Duration
		want string
	}{
		{30 * time.Minute, "30 minutes"},
		{time.Hour, "60 minutes"},
		{time.Minute, "1 minute"},
		{90 * time.Second, "1 minute"}, // rounded down: no more than the link has
		{10 * time.Second, "1 minute"}, // but never "0 minutes"
	}
	for _, tt := range tests {
		if got := inMinutes(tt.d); got != tt.want {
			t.Errorf("inMinutes(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}
