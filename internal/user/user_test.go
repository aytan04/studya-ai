package user

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/db"
)

func TestToResponse(t *testing.T) {
	hash, googleID := "$argon2id$v=19$m=19456,t=2,p=1$c2FsdA$a2V5", "google-1"
	created := time.Date(2026, 3, 1, 16, 0, 0, 0, time.FixedZone("UTC+4", 4*60*60))

	got := ToResponse(db.User{ID: 1, Email: "ann@example.com", Name: "Ann", PasswordHash: &hash, CreatedAt: created})
	want := Response{ID: 1, Email: "ann@example.com", Name: "Ann", HasPassword: true, CreatedAt: created.UTC()}
	if got != want || got.CreatedAt.Location() != time.UTC {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if google := ToResponse(db.User{GoogleID: &googleID}); google.HasPassword || !google.GoogleLinked {
		t.Errorf("a Google-only account: got %+v, want no password and Google linked", google)
	}
}

// The JSON holds these fields and nothing else: no hash, however the user row grows.
func TestResponseJSONFields(t *testing.T) {
	hash := "secret-hash"
	body, err := json.Marshal(ToResponse(db.User{PasswordHash: &hash, RefreshTokenHash: &hash}))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	want := []string{"createdAt", "email", "googleLinked", "hasPassword", "id", "name"}
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, want) {
		t.Errorf("got fields %v, want %v", got, want)
	}
}
