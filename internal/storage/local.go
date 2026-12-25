package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// The permissions of what LocalStorage creates. Folders: the server's user
// may do anything, its group may list and enter them, others nothing. Files:
// the server's user may read and write, its group may read, others nothing.
// Windows has no such modes and ignores them.
const (
	dirPerm  fs.FileMode = 0o750
	filePerm fs.FileMode = 0o640
)

// tempPattern names the temp files that Save writes into (os.CreateTemp puts
// random characters in place of the *). The dot in front hides them in a Unix
// folder listing. A server that crashes in the middle of a Save can leave one
// behind; nothing else uses such names, so they are safe to delete.
const tempPattern = ".upload-*.tmp"

// LocalStorage keeps the files in a folder on this server's disk, its root:
// the file with key "12/abc.pdf" is <root>/12/abc.pdf. Never serve the root as
// static files: a file must only reach a user through a route that checks
// they may see it.
type LocalStorage struct {
	root string // a full, clean path
}

// LocalStorage is a Storage: this line stops compiling if it ever is not.
var _ Storage = (*LocalStorage)(nil)

// NewLocalStorage returns the LocalStorage on the folder dir, and creates the
// folder (with its parents) if it is missing. A relative dir starts from the
// folder the server was started in; Root gives the full path.
//
// It fails when it cannot create dir, or the server cannot write in it: it
// writes and deletes a small file to check. main calls it at startup, so then
// the server does not start, rather than fail at the first upload. Its errors
// name the folder on purpose: they say which folder to fix.
func NewLocalStorage(dir string) (*LocalStorage, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("storage: the upload folder is not set")
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("storage: find the full path of the upload folder %q: %w", dir, err)
	}
	if err := os.MkdirAll(root, dirPerm); err != nil {
		return nil, fmt.Errorf("storage: create the upload folder %s: %w", root, err)
	}
	probe, err := os.CreateTemp(root, tempPattern)
	if err != nil {
		return nil, fmt.Errorf("storage: cannot write in the upload folder %s: %w", root, err)
	}
	// Close, then delete: Windows cannot delete a file that is still open.
	closeErr := probe.Close()
	removeErr := os.Remove(probe.Name())
	if err := errors.Join(closeErr, removeErr); err != nil {
		return nil, fmt.Errorf("storage: cannot write in the upload folder %s: %w", root, err)
	}
	return &LocalStorage{root: root}, nil
}

// Root is the full path of the folder the files are in.
func (s *LocalStorage) Root() string {
	return s.root
}

// Save writes r into a temp file in the key's folder, then renames the temp
// file to the key. A rename is one step, so the file under key is always
// whole: no one ever sees it half-written.
//
// It reads through io.LimitReader(r, maxBytes+1): getting that last byte means
// r holds more than maxBytes, and Save stops with ErrTooLarge. It also stops
// when ctx ends, for example when the client goes away. On any error it
// deletes the temp file, so nothing is left behind.
func (s *LocalStorage) Save(ctx context.Context, key string, r io.Reader, maxBytes int64) (int64, error) {
	path, err := s.resolve(key)
	if err != nil {
		return 0, err
	}
	// maxBytes+1 below must not overflow.
	if maxBytes < 0 || maxBytes == math.MaxInt64 {
		return 0, fmt.Errorf("storage: save %q: maxBytes %d is out of range", key, maxBytes)
	}
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("storage: save %q: %w", key, err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return 0, fmt.Errorf("storage: save %q: create its folder: %w", key, hidePath(err, key))
	}
	tmp, err := os.CreateTemp(dir, tempPattern)
	if err != nil {
		return 0, fmt.Errorf("storage: save %q: create the temp file: %w", key, hidePath(err, key))
	}
	// Until the rename has made it the file, any return deletes the temp file.
	renamed := false
	defer func() {
		if !renamed {
			_ = tmp.Close() // an error here only means it is closed already
			_ = os.Remove(tmp.Name())
		}
	}()

	size, err := io.Copy(tmp, io.LimitReader(ctxReader{ctx: ctx, r: r}, maxBytes+1))
	if err != nil {
		return 0, fmt.Errorf("storage: save %q: %w", key, hidePath(err, key))
	}
	if size > maxBytes {
		return 0, ErrTooLarge
	}
	// os.CreateTemp makes the file 0o600.
	if err := tmp.Chmod(filePerm); err != nil {
		return 0, fmt.Errorf("storage: save %q: %w", key, hidePath(err, key))
	}
	// Sync puts the bytes on the disk before the rename. Without it, a power
	// cut right after the rename can leave an empty file under the key.
	if err := tmp.Sync(); err != nil {
		return 0, fmt.Errorf("storage: save %q: %w", key, hidePath(err, key))
	}
	// Close before the rename: Windows cannot rename a file that is open.
	if err := tmp.Close(); err != nil {
		return 0, fmt.Errorf("storage: save %q: %w", key, hidePath(err, key))
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return 0, fmt.Errorf("storage: save %q: %w", key, hidePath(err, key))
	}
	renamed = true
	return size, nil
}

// Open opens the file under key for reading; the caller must close it. A key
// with no file is ErrNotFound. Opening a local file is quick, so Open does not
// look at ctx: it is there for storages that work over the network, like S3.
func (s *LocalStorage) Open(_ context.Context, key string) (io.ReadCloser, error) {
	path, err := s.resolve(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path) //nolint:gosec // G304: path comes from resolve, which keeps every key inside the root
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("storage: open %q: %w", key, hidePath(err, key))
	}
	return f, nil
}

// Delete deletes the file under key. A key with no file is not an error, so
// deleting twice is fine.
//
// Delete does not look at ctx. Deleting a local file is quick, and Delete
// often runs after the file's database row is gone, when the request may
// already be cancelled: stopping then would leave the file behind.
func (s *LocalStorage) Delete(_ context.Context, key string) error {
	path, err := s.resolve(key)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("storage: delete %q: %w", key, hidePath(err, key))
	}
	return nil
}

// resolve turns key into the full path of its file, and makes sure the path
// is inside the root. A key from NewKey always is. The check is there so that
// a bug, or a bad file_path in the database, can never make the storage read,
// write or delete a file somewhere else: "../../etc/passwd" is refused, not
// followed.
func (s *LocalStorage) resolve(key string) (string, error) {
	name := filepath.FromSlash(key) // on Windows, "12/abc.pdf" becomes 12\abc.pdf
	// IsLocal refuses an empty key, a full path ("/etc/passwd"), one that
	// climbs out with "..", and on Windows names like NUL or C:x.
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	// Then the joined path must still be inside the root. "." is the root
	// itself (a key like "." or "12/.."), which is no file. Starting with ".."
	// is outside; this also refuses a name like "..notes", which NewKey never
	// makes.
	path := filepath.Join(s.root, name)
	rel, err := filepath.Rel(s.root, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	return path, nil
}

// hidePath puts key in place of the full paths that the errors of the os
// package hold ("remove C:\srv\uploads\12\a.pdf: Access is denied."). Those
// errors reach the logs, and the logs must not show where the files are on
// the server. It looks only at the error itself, not at what it wraps: the os
// calls return their *fs.PathError or *os.LinkError as they are, while a
// reader's error that io.Copy hands up must keep all it wraps. errors.Is
// still finds fs.ErrNotExist and the rest in the new error.
func hidePath(err error, key string) error {
	switch e := err.(type) {
	case *fs.PathError:
		return &fs.PathError{Op: e.Op, Path: key, Err: e.Err}
	case *os.LinkError:
		return &os.LinkError{Op: e.Op, Old: "a temp file", New: key, Err: e.Err}
	}
	return err
}

// ctxReader reads from r until ctx ends, and then fails with ctx's error. So
// a Save stops soon after its request is cancelled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
