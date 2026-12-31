// Package files keeps what's in libraries: files, their versions, and the uploads that
// make them. What's in the files is encrypted, and goes straight to the bucket.
package files

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"

	"server/internal/bucket"
)

const (
	maxChunkSize  = 8 << 20 // more than the daemon makes, so that it can change its sizes
	maxFileSize   = 100 << 30
	maxFiles      = 100  // in an upload
	maxAtOnce     = 100  // links, or chunks that are stored
	maxChanges    = 1000 // moves and deletes
	maxPathLength = 4096 // in bytes

	// overhead is how much longer an encrypted chunk can be. See the daemon's chunks.
	overhead = 42
	nameSize = 32

	uploadLasts = 30 * 24 * time.Hour // after the last chunk

	hidden = ".renao" // where daemons keep things of their own
)

var (
	// ErrNotFound means there's no such library or upload, or that it's somebody else's.
	ErrNotFound = errors.New("not found")
	// ErrInvalid means a request can't be right.
	ErrInvalid = errors.New("invalid request")
)

// StorageFullError means that an upload would pass its owner's limit.
type StorageFullError struct {
	Missing int64 // by how many bytes
}

func (e *StorageFullError) Error() string {
	return fmt.Sprintf("the storage is full by %d bytes", e.Missing)
}

// Bucket is where the chunks are. bucket.Bucket is one.
type Bucket interface {
	Link(ctx context.Context, object uuid.UUID, size int64, sha256 [32]byte) (bucket.Link, error)
	Download(ctx context.Context, object uuid.UUID) (bucket.Link, error)
	Size(ctx context.Context, object uuid.UUID) (int64, error)
}

// Service manages files. It is safe for concurrent use.
type Service struct {
	db     *pgxpool.Pool
	bucket Bucket
	limit  int64
	news   *news
}

// NewService returns a Service that stores files in db, and their chunks in bucket. All libraries of a person
// together may have up to limit bytes there.
// Run Listen, or those who watch only hear how things are at first.
func NewService(db *pgxpool.Pool, bucket Bucket, limit int64) *Service {
	return &Service{db: db, bucket: bucket, limit: limit, news: newNews()}
}

// validPath says whether a file can have this path in a library. It could end up on any
// computer, so it mustn't lead out of the folder.
func validPath(path string) bool {
	return fs.ValidPath(path) && path != "." && len(path) <= maxPathLength && !strings.ContainsRune(path, 0) &&
		!slices.Contains(strings.Split(path, "/"), hidden)
}
