package storage

import (
	"regexp"
	"testing"
)

// A key is the workspace's folder, then a random UUID and the extension in
// lower case: nothing in it comes from the client.
func TestNewKey(t *testing.T) {
	const uuidV4 = `[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}`
	for _, tt := range []struct {
		workspaceID int64
		ext         string
		want        string // a regular expression
	}{
		{12, ".pdf", `^12/` + uuidV4 + `\.pdf$`},
		{12, ".PDF", `^12/` + uuidV4 + `\.pdf$`},
		{7, "", `^7/` + uuidV4 + `$`},
	} {
		if key := NewKey(tt.workspaceID, tt.ext); !regexp.MustCompile(tt.want).MatchString(key) {
			t.Errorf("NewKey(%d, %q) = %q, want a match for %s", tt.workspaceID, tt.ext, key, tt.want)
		}
	}
	// Random: two files of one workspace never get the same key.
	if a, b := NewKey(12, ".pdf"), NewKey(12, ".pdf"); a == b {
		t.Errorf("NewKey gave %q twice", a)
	}
}
