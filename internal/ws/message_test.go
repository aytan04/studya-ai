package ws

import (
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// parse takes a text message with a JSON object that names an event, and
// an id of up to 64 characters. When it refuses one, it keeps the id it
// could trust, for the error.
func TestParse(t *testing.T) {
	for _, tt := range []struct {
		name            string
		typ             websocket.MessageType
		in              string
		event, id, data string
		ok              bool
	}{
		{"a ping", websocket.MessageText, `{"event":"system:ping","id":"a"}`, "system:ping", "a", "", true},
		{"with data", websocket.MessageText, `{"event":"chat:sendMessage","data":{"chatId":1}}`, "chat:sendMessage", "", `{"chatId":1}`, true},
		{"more fields", websocket.MessageText, `{"event":"x","extra":1}`, "x", "", "", true},
		{"an id of 64", websocket.MessageText, `{"event":"x","id":"` + strings.Repeat("i", 64) + `"}`, "x", strings.Repeat("i", 64), "", true},
		{"binary", websocket.MessageBinary, `{"event":"x"}`, "", "", "", false},
		{"not JSON", websocket.MessageText, `{`, "", "", "", false},
		{"an array", websocket.MessageText, `[]`, "", "", "", false},
		{"no event", websocket.MessageText, `{"id":"a"}`, "", "a", "", false},
		{"an id of 65", websocket.MessageText, `{"event":"x","id":"` + strings.Repeat("i", 65) + `"}`, "", "", "", false},
		{"an id that is a number", websocket.MessageText, `{"event":"x","id":1}`, "", "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, ok := parse(tt.typ, []byte(tt.in))
			if ok != tt.ok || m.Event != tt.event || m.ID != tt.id || string(m.Data) != tt.data {
				t.Errorf("parse = %+v (%s), %v; want %q %q %s, %v", m, m.Data, ok, tt.event, tt.id, tt.data, tt.ok)
			}
		})
	}
}

// The bucket lets 10 messages through at once, then one a second; it never
// saves up more than 10.
func TestBucket(t *testing.T) {
	var b bucket
	start := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	for i := range messageBurst {
		if !b.allow(start) {
			t.Fatalf("message %d was refused", i+1)
		}
	}
	if b.allow(start) {
		t.Error("message 11 at once was let through")
	}
	if b.allow(start.Add(900 * time.Millisecond)) {
		t.Error("a message 0.9s later was let through")
	}
	if !b.allow(start.Add(1100 * time.Millisecond)) {
		t.Error("a message 1.1s later was refused")
	}
	if b.allow(start.Add(1200 * time.Millisecond)) {
		t.Error("a second message 1.2s later was let through")
	}
	later := start.Add(time.Hour)
	for i := range messageBurst {
		if !b.allow(later) {
			t.Fatalf("an hour later, message %d was refused", i+1)
		}
	}
	if b.allow(later) {
		t.Error("an hour later, message 11 was let through: the bucket saved up more than 10")
	}
}

// Options left zero take the defaults; others stay.
func TestOptionsDefaults(t *testing.T) {
	o := Options{SessionCheck: time.Second}.withDefaults()
	if o.PingInterval != 30*time.Second || o.PingTimeout != 10*time.Second || o.WriteTimeout != 10*time.Second || o.SessionCheck != time.Second {
		t.Errorf("got %+v", o)
	}
	if o := (Options{}).withDefaults(); o.SessionCheck != time.Minute {
		t.Errorf("SessionCheck %v, want 1m", o.SessionCheck)
	}
}
