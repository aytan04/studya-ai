package migrations

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
)

// FS holds every .sql file of this folder, and nothing else: a migration
// that is not in the binary would never run in the Docker image.
func TestFSHoldsEveryMigration(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var onDisk []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			onDisk = append(onDisk, e.Name())
		}
	}
	var embedded []string
	err = fs.WalkDir(FS, ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			embedded = append(embedded, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(onDisk) == 0 || !slices.Equal(embedded, onDisk) {
		t.Errorf("embedded %d files %v; the folder has %d .sql files %v", len(embedded), embedded, len(onDisk), onDisk)
	}
}
