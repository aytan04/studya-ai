package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/config"
)

func TestNewSender(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	t.Run("Brevo with a key", func(t *testing.T) {
		sender := NewSender(testBrevoConfig, logger)
		s, ok := sender.(*BrevoSender)
		if !ok {
			t.Fatalf("got %T, want *BrevoSender", sender)
		}
		wantFrom := brevoContact{Name: "Studya", Email: "noreply@studya.test"}
		if s.apiKey != testBrevoConfig.BrevoAPIKey || s.from != wantFrom || s.baseURL != brevoBaseURL {
			t.Errorf("sends to %s from %+v, want %s from %+v, with the config's key", s.baseURL, s.from, brevoBaseURL, wantFrom)
		}
		if s.client.Timeout != 10*time.Second {
			t.Errorf("client timeout = %v, want 10s", s.client.Timeout)
		}
	})

	t.Run("log in development without a key", func(t *testing.T) {
		if sender := NewSender(&config.Config{AppEnv: "development"}, logger); sender == nil {
			t.Fatal("got nil")
		} else if _, ok := sender.(*LogSender); !ok {
			t.Errorf("got %T, want *LogSender", sender)
		}
	})

	// config.Load refuses this, so only a Config made by hand gets here. Reset
	// links must not end up in the production log all the same.
	t.Run("panic in production without a key", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Error("NewSender returned, want a panic")
			}
		}()
		NewSender(&config.Config{AppEnv: "production"}, logger)
	})
}

func TestLogSender(t *testing.T) {
	var logs bytes.Buffer
	s := NewLogSender(slog.New(slog.NewJSONHandler(&logs, nil)))
	m := Message{
		ToEmail: "ayten@example.com",
		ToName:  "Ayten",
		Subject: "Reset your Studya password",
		HTML:    "<p>the HTML version</p>",
		Text:    "Open http://localhost:5173/reset-password?token=abc",
	}

	if err := s.Send(context.Background(), m); err != nil {
		t.Fatalf("Send = %v, want nil", err)
	}
	var entry map[string]any
	if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
		t.Fatalf("want one JSON log entry: %v\n%s", err, logs.String())
	}
	for key, want := range map[string]string{
		"msg":     "email not sent (dev mode)",
		"to":      m.ToEmail,
		"subject": m.Subject,
		"text":    m.Text, // the link to copy is in there
	} {
		if entry[key] != want {
			t.Errorf("log %s = %v, want %q", key, entry[key], want)
		}
	}
	if strings.Contains(logs.String(), "the HTML version") {
		t.Errorf("the HTML version is in the log: %s", logs.String())
	}
	if _, ok := entry["reply_to"]; ok {
		t.Errorf("a message without a reply-to logs one: %s", logs.String())
	}
}

// The log names the reply-to address of an email that has one, such as the
// contact form's.
func TestLogSenderReplyTo(t *testing.T) {
	var logs bytes.Buffer
	s := NewLogSender(slog.New(slog.NewJSONHandler(&logs, nil)))
	m := Message{ToEmail: "team@example.com", ReplyToEmail: "visitor@example.com", ReplyToName: "Ana", Subject: "[studya contact] Hi", Text: "Hello"}

	if err := s.Send(context.Background(), m); err != nil {
		t.Fatalf("Send = %v, want nil", err)
	}
	var entry map[string]any
	if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
		t.Fatalf("want one JSON log entry: %v\n%s", err, logs.String())
	}
	if entry["to"] != m.ToEmail || entry["reply_to"] != m.ReplyToEmail || entry["text"] != m.Text {
		t.Errorf("log = %v, want to, reply_to and text of the message", entry)
	}
}
