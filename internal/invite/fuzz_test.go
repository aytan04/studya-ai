package invite

import (
	"context"
	"strings"
	"testing"

	"github.com/aytan04/studya/internal/workspace"
)

// An invite token from outside never panics Accept, and no guess accepts
// the invite: only its own token does, and it still does after any number of
// wrong guesses. See question/fuzz_test.go for how the fuzz tests run.
func FuzzAcceptToken(f *testing.F) {
	for _, seed := range []string{
		"", "abc", strings.Repeat("A", 43), strings.Repeat("A", 44), "%41%42", "token with spaces\n", strings.Repeat("x", 101), "\xff\xfe",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, guess string) {
		st := newServiceTest()
		token := st.invite(t, "ana@mail.com", workspace.RoleMember)
		ana := st.repo.addUser("ana@mail.com")
		if guess == token {
			return // the fuzz test cannot know it; if it did, that was no guess
		}
		if got, err := st.svc.Accept(context.Background(), ana, guess); err == nil {
			t.Fatalf("Accept(%q) made Ana a member (%+v); only the token %q may", guess, got, token)
		}
		if _, err := st.svc.Accept(context.Background(), ana, token); err != nil {
			t.Fatalf("after the guess %q, the real token fails: %v", guess, err)
		}
	})
}
