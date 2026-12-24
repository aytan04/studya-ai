// Package storage keeps the files that users upload. The services only see
// the Storage interface, so where the files live can change (a folder on this
// server today, S3 or R2 later) without changing the services.
package storage

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// Storage saves, opens and deletes files by key. A key is a path inside the
// storage with "/" between its parts, like "12/0b5c3c1e-….pdf". NewKey makes
// it, and the resources table keeps it in file_path.
type Storage interface {
	// Save stores what r holds under key and returns its size. It reads at
	// most maxBytes: a bigger file is ErrTooLarge. On any error nothing is
	// stored under key, not even part of the file.
	Save(ctx context.Context, key string, r io.Reader, maxBytes int64) (size int64, err error)
	// Open returns the file stored under key; the caller must close it. A key
	// with no file is ErrNotFound.
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	// Delete removes the file stored under key. A key with no file is not an
	// error, so deleting twice is fine.
	Delete(ctx context.Context, key string) error
}

// The storage's errors. A service that uses a Storage turns each into the
// answer the client gets.
var (
	// ErrTooLarge: Save read more than maxBytes. An upload answers 413.
	ErrTooLarge = errors.New("file is larger than the upload limit")
	// ErrNotFound: Open found no file under the key.
	ErrNotFound = errors.New("no file under this key")
	// ErrInvalidKey: the key is not one NewKey makes. It is empty, or it names
	// the storage's own folder or a place outside it, or (on Windows) it holds
	// a name like NUL or C:x. Keys come from NewKey and from our database,
	// never from the client, so only a bug in our code can cause it: it stays
	// a 500.
	ErrInvalidKey = errors.New("invalid storage key")
)

// NewKey makes the key that a new file of the workspace is saved under:
// "<workspaceID>/<random UUID><ext>", for example
// "12/0b5c3c1e-4f9a-4b8e-9d3e-2a8f6c1d7e90.pdf". So each workspace's files are
// in a folder of their own.
//
// ext must come from our own list of allowed file types (".pdf", or "" for
// none), never from the client's file name: a name like "../../etc/passwd"
// must not get into the path. The client's name is kept only in
// resources.original_name. NewKey writes ext in lower case.
func NewKey(workspaceID int64, ext string) string {
	return strconv.FormatInt(workspaceID, 10) + "/" + uuid.NewString() + strings.ToLower(ext)
}
