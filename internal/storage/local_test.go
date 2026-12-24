package storage

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// newStorage is a LocalStorage on a new, empty folder, which is deleted when
// the test ends.
func newStorage(t *testing.T) *LocalStorage {
	t.Helper()
	s, err := NewLocalStorage(filepath.Join(t.TempDir(), "uploads"))
	if err != nil {
		t.Fatalf("NewLocalStorage: %v", err)
	}
	return s
}

// filesIn lists the names in the folder dir, sorted; none if dir is missing.
func filesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the folder %s: %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// read returns what the file under key holds, through Open.
func read(t *testing.T, s *LocalStorage, key string) string {
	t.Helper()
	f, err := s.Open(context.Background(), key)
	if err != nil {
		t.Fatalf("Open(%q): %v", key, err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("read %q: %v", key, err)
	}
	return string(b)
}

// readerFunc makes a function an io.Reader, for readers that fail or watch.
type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// NewLocalStorage creates the folder and its parents, and leaves nothing in
// it: the file it writes to check the folder is gone again.
func TestNewLocalStorageCreatesTheFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data", "uploads")
	s, err := NewLocalStorage(dir)
	if err != nil {
		t.Fatalf("NewLocalStorage: %v", err)
	}
	if s.Root() != dir {
		t.Errorf("Root() = %q, want %q", s.Root(), dir)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("the folder is not there: %v", err)
	}
	if names := filesIn(t, dir); len(names) != 0 {
		t.Errorf("the new folder holds %v, want nothing", names)
	}
	// A folder that is there already is fine too: that is every start but the first.
	if _, err := NewLocalStorage(dir); err != nil {
		t.Errorf("NewLocalStorage on an existing folder: %v", err)
	}
}

// A relative folder starts from the folder the server runs in, and Root gives
// its full path, which main writes to the log.
func TestNewLocalStorageGivesTheFullPath(t *testing.T) {
	wd := t.TempDir()
	t.Chdir(wd)
	s, err := NewLocalStorage("./uploads")
	if err != nil {
		t.Fatalf("NewLocalStorage: %v", err)
	}
	if want := filepath.Join(wd, "uploads"); s.Root() != want {
		t.Errorf("Root() = %q, want %q", s.Root(), want)
	}
}

// NewLocalStorage fails, and says which folder, when there is no folder it
// can use: so the server stops at startup with a clear message.
func TestNewLocalStorageFails(t *testing.T) {
	file := filepath.Join(t.TempDir(), "uploads")
	if err := os.WriteFile(file, []byte("not a folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, dir, want string }{
		{"no folder", "", "the upload folder is not set"},
		{"a folder of spaces", "   ", "the upload folder is not set"},
		{"a file where the folder should be", file, file},
		{"a folder inside a file", filepath.Join(file, "sub"), file},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewLocalStorage(tt.dir); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("NewLocalStorage(%q) = %v, want an error that says %q", tt.dir, err, tt.want)
			}
		})
	}
}

// Save, Open and Delete, one after the other. The "/" in a key is a folder on
// the disk, and deleting twice is fine.
func TestSaveOpenDelete(t *testing.T) {
	s := newStorage(t)
	ctx := context.Background()
	const key = "12/notes.txt"

	if size, err := s.Save(ctx, key, strings.NewReader("hello"), 100); err != nil || size != 5 {
		t.Fatalf("Save = %d, %v; want 5, nil", size, err)
	}
	if got := read(t, s, key); got != "hello" {
		t.Errorf("Open gave %q, want %q", got, "hello")
	}
	if _, err := os.Stat(filepath.Join(s.Root(), "12", "notes.txt")); err != nil {
		t.Errorf("the file is not at <root>/12/notes.txt: %v", err)
	}
	for i := 1; i <= 2; i++ {
		if err := s.Delete(ctx, key); err != nil {
			t.Fatalf("Delete number %d: %v", i, err)
		}
	}
	if _, err := s.Open(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Errorf("Open after Delete = %v, want ErrNotFound", err)
	}
}

// A key with no file: Open says ErrNotFound, and Delete says nothing went
// wrong, also when the workspace's folder is missing.
func TestMissingFiles(t *testing.T) {
	s := newStorage(t)
	ctx := context.Background()
	if _, err := s.Save(ctx, "12/other.txt", strings.NewReader("x"), 10); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"12/never-saved.pdf", "99/never-saved.pdf"} {
		if _, err := s.Open(ctx, key); !errors.Is(err, ErrNotFound) {
			t.Errorf("Open(%q) = %v, want ErrNotFound", key, err)
		}
		if err := s.Delete(ctx, key); err != nil {
			t.Errorf("Delete(%q) = %v, want nil", key, err)
		}
	}
}

// Save takes a file of exactly maxBytes, and refuses one more byte with
// ErrTooLarge, leaving nothing behind. It stops reading right after the
// limit, even when the reader would never end.
func TestSaveSizeLimit(t *testing.T) {
	s := newStorage(t)
	ctx := context.Background()
	const maxBytes = 10

	for _, n := range []int{0, maxBytes} {
		key := "12/fits-" + strings.Repeat("a", n) + ".txt"
		if size, err := s.Save(ctx, key, strings.NewReader(strings.Repeat("a", n)), maxBytes); err != nil || size != int64(n) {
			t.Errorf("Save of %d bytes = %d, %v; want %d, nil", n, size, err, n)
		}
	}
	if size, err := s.Save(ctx, "12/big.txt", strings.NewReader(strings.Repeat("a", maxBytes+1)), maxBytes); !errors.Is(err, ErrTooLarge) || size != 0 {
		t.Errorf("Save of %d bytes = %d, %v; want 0, ErrTooLarge", maxBytes+1, size, err)
	}

	var readBytes int64
	endless := readerFunc(func(p []byte) (int, error) {
		readBytes += int64(len(p))
		return len(p), nil
	})
	if _, err := s.Save(ctx, "12/endless.txt", endless, maxBytes); !errors.Is(err, ErrTooLarge) {
		t.Errorf("Save of an endless reader = %v, want ErrTooLarge", err)
	}
	if readBytes > maxBytes+1 {
		t.Errorf("Save read %d bytes, want at most %d", readBytes, maxBytes+1)
	}

	want := []string{"fits-.txt", "fits-aaaaaaaaaa.txt"}
	if names := filesIn(t, filepath.Join(s.Root(), "12")); !slices.Equal(names, want) {
		t.Errorf("the folder holds %v, want %v", names, want)
	}
	if _, err := s.Save(ctx, "12/negative.txt", strings.NewReader("x"), -1); err == nil {
		t.Error("Save with a negative maxBytes worked, want an error")
	}
}

// While Save is still reading, the key has no file yet: the bytes go into a
// temp file, which becomes the file only when it is whole.
func TestSaveNeverShowsAHalfWrittenFile(t *testing.T) {
	s := newStorage(t)
	ctx := context.Background()
	const key = "12/notes.txt"
	folder := filepath.Join(s.Root(), "12")

	parts := []string{"hel", "lo"}
	r := readerFunc(func(p []byte) (int, error) {
		if len(parts) == 0 {
			return 0, io.EOF
		}
		if len(parts) == 1 { // "hel" is written, "lo" not yet
			if _, err := s.Open(ctx, key); !errors.Is(err, ErrNotFound) {
				t.Errorf("during Save, Open(%q) = %v, want ErrNotFound", key, err)
			}
			if names := filesIn(t, folder); len(names) != 1 || !strings.HasPrefix(names[0], ".upload-") {
				t.Errorf("during Save the folder holds %v, want one temp file", names)
			}
		}
		n := copy(p, parts[0])
		parts = parts[1:]
		return n, nil
	})
	if _, err := s.Save(ctx, key, r, 100); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if got := read(t, s, key); got != "hello" {
		t.Errorf("Open gave %q, want %q", got, "hello")
	}
	if names := filesIn(t, folder); !slices.Equal(names, []string{"notes.txt"}) {
		t.Errorf("after Save the folder holds %v, want only notes.txt", names)
	}
}

// When reading fails half-way (the client's connection broke), Save returns
// that error and leaves no file: none under the key, and no temp file.
func TestSaveLeavesNothingWhenReadingFails(t *testing.T) {
	s := newStorage(t)
	broken := errors.New("connection reset")
	r := io.MultiReader(strings.NewReader("the first half"), readerFunc(func([]byte) (int, error) {
		return 0, broken
	}))
	if _, err := s.Save(context.Background(), "12/half.txt", r, 100); !errors.Is(err, broken) {
		t.Fatalf("Save = %v, want the reader's error", err)
	}
	if names := filesIn(t, filepath.Join(s.Root(), "12")); len(names) != 0 {
		t.Errorf("the folder holds %v, want nothing", names)
	}
}

// Save stops when its context ends, before it starts or while it reads, and
// leaves nothing behind.
func TestSaveStopsWhenTheContextEnds(t *testing.T) {
	s := newStorage(t)

	t.Run("ended before", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := s.Save(ctx, "12/a.txt", strings.NewReader("hello"), 100); !errors.Is(err, context.Canceled) {
			t.Errorf("Save = %v, want context.Canceled", err)
		}
	})
	t.Run("ends while reading", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// Each read sends some bytes and ends the context, as a client does that
		// goes away in the middle of an upload. Without the context, Save
		// would read on until ErrTooLarge.
		r := readerFunc(func(p []byte) (int, error) {
			cancel()
			return copy(p, "some bytes"), nil
		})
		if _, err := s.Save(ctx, "12/b.txt", r, 100); !errors.Is(err, context.Canceled) {
			t.Errorf("Save = %v, want context.Canceled", err)
		}
	})
	if names := filesIn(t, filepath.Join(s.Root(), "12")); len(names) != 0 {
		t.Errorf("the folder holds %v, want nothing", names)
	}
}

// A key that names no file inside the root is refused by Save, Open and
// Delete alike, and nothing outside the root is touched: not the file next to
// the root, and not the root itself.
func TestBadKeysAreRefused(t *testing.T) {
	parent := t.TempDir()
	s, err := NewLocalStorage(filepath.Join(parent, "uploads"))
	if err != nil {
		t.Fatalf("NewLocalStorage: %v", err)
	}
	outside := filepath.Join(parent, "secret.txt")
	if err := os.WriteFile(outside, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}

	keys := []string{
		"",                    // no key
		".",                   // the root itself
		"12/..",               // the root itself, the long way
		"..",                  // the folder the root is in
		"../secret.txt",       // the file next to the root
		"12/../../secret.txt", // the same, the long way
		"../uploads-2/a.pdf",  // a folder next to the root
		"/etc/passwd",         // a full path
	}
	if runtime.GOOS == "windows" {
		keys = append(keys, `..\secret.txt`, `C:\Windows\win.ini`, "C:secret.txt", "NUL", "12/CON")
	}
	ctx := context.Background()
	for _, key := range keys {
		if _, err := s.Save(ctx, key, strings.NewReader("x"), 100); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Save(%q) = %v, want ErrInvalidKey", key, err)
		}
		if f, err := s.Open(ctx, key); !errors.Is(err, ErrInvalidKey) {
			if err == nil {
				f.Close()
			}
			t.Errorf("Open(%q) = %v, want ErrInvalidKey", key, err)
		}
		if err := s.Delete(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Delete(%q) = %v, want ErrInvalidKey", key, err)
		}
	}

	if b, err := os.ReadFile(outside); err != nil || string(b) != "keep me" {
		t.Errorf("the file next to the root changed: %q, %v", b, err)
	}
	if names := filesIn(t, parent); !slices.Equal(names, []string{"secret.txt", "uploads"}) {
		t.Errorf("the folder around the root holds %v, want [secret.txt uploads]", names)
	}
	if names := filesIn(t, s.Root()); len(names) != 0 {
		t.Errorf("the root holds %v, want nothing", names)
	}
}

// Folders get at most 0o750 and files exactly 0o640, so other users of the
// server cannot read the uploads. (The umask may take more bits away from a
// new folder, never add any.)
func TestPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix file modes")
	}
	s := newStorage(t)
	if _, err := s.Save(context.Background(), "12/notes.txt", strings.NewReader("hello"), 100); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{s.Root(), filepath.Join(s.Root(), "12")} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode&^dirPerm != 0 {
			t.Errorf("folder %s has mode %o, want no more than %o", dir, mode, dirPerm)
		}
	}
	info, err := os.Stat(filepath.Join(s.Root(), "12", "notes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != filePerm {
		t.Errorf("the file has mode %o, want %o", mode, filePerm)
	}
}

// The storage's errors name the key, never the path of the root on the disk:
// they reach the logs. errors.Is still sees what the os error was.
func TestErrorsNameNoDiskPath(t *testing.T) {
	s := newStorage(t)
	ctx := context.Background()

	// A file named 12, where the folder of workspace 12 should be: Save
	// cannot make the folder.
	if err := os.WriteFile(filepath.Join(s.Root(), "12"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, saveErr := s.Save(ctx, "12/a.pdf", strings.NewReader("x"), 10)
	// A folder that is not empty, where a file should be: Delete cannot
	// remove it.
	if err := os.MkdirAll(filepath.Join(s.Root(), "13", "b.pdf", "inside"), 0o750); err != nil {
		t.Fatal(err)
	}
	deleteErr := s.Delete(ctx, "13/b.pdf")

	for key, err := range map[string]error{"12/a.pdf": saveErr, "13/b.pdf": deleteErr} {
		if err == nil {
			t.Errorf("%s: got no error", key)
			continue
		}
		if msg := err.Error(); strings.Contains(msg, s.Root()) || !strings.Contains(msg, key) {
			t.Errorf("%s: the error %q holds the root, or not the key", key, msg)
		}
		var pathErr *fs.PathError
		if !errors.As(err, &pathErr) {
			t.Errorf("%s: the error %q holds no *fs.PathError any more", key, err)
		}
	}
}
