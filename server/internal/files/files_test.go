package files

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"

	"server/internal/bucket"
	"server/internal/database/databasetest"
)

// fakeBucket has only the sizes of its objects.
type fakeBucket struct {
	mu      sync.Mutex
	objects map[uuid.UUID]int64
}

func (b *fakeBucket) Link(_ context.Context, object uuid.UUID, size int64, _ [32]byte) (bucket.Link, error) {
	return bucket.Link{URL: fmt.Sprintf("https://bucket/%s?size=%d", object, size)}, nil
}

func (b *fakeBucket) Download(_ context.Context, object uuid.UUID) (bucket.Link, error) {
	return bucket.Link{URL: "https://bucket/" + object.String()}, nil
}

func (b *fakeBucket) Size(_ context.Context, object uuid.UUID) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	size, ok := b.objects[object]
	if !ok {
		return 0, bucket.ErrMissing
	}
	return size, nil
}

func (b *fakeBucket) Delete(_ context.Context, object uuid.UUID) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.objects, object)
	return nil
}

func (b *fakeBucket) put(object uuid.UUID, size int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[object] = size
}

// world has two people with a library each.
type world struct {
	*Service
	db              *pgxpool.Pool
	bucket          *fakeBucket
	ada, bo         uuid.UUID
	library, others uuid.UUID // Ada's and Bo's
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{db: databasetest.New(t), bucket: &fakeBucket{objects: map[uuid.UUID]int64{}}}
	w.Service = NewService(w.db, w.bucket, 1<<40)
	person := func(name string) (id uuid.UUID) {
		w.scan(t, []any{&id}, `INSERT INTO users (name, email) VALUES ($1, $1) RETURNING id`, name)
		return id
	}
	w.ada, w.bo = person("ada"), person("bo")
	w.library, w.others = w.newLibrary(t, w.ada), w.newLibrary(t, w.bo)
	return w
}

func (w *world) newLibrary(t *testing.T, owner uuid.UUID) (id uuid.UUID) {
	t.Helper()
	w.scan(t, []any{&id}, `INSERT INTO libraries (owner_id, name, wrapped_key) VALUES ($1, 'Documents', 'key') RETURNING id`, owner)
	return id
}

func (w *world) scan(t *testing.T, into []any, query string, args ...any) {
	t.Helper()
	if err := w.db.QueryRow(t.Context(), query, args...).Scan(into...); err != nil {
		t.Fatal(err)
	}
}

func (w *world) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := w.db.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// nameOf returns a chunk's name, which is also a file's content id.
func nameOf(contents string) []byte {
	sum := sha256.Sum256([]byte(contents))
	return sum[:]
}

// chunk returns one of 1,000 bytes.
func chunk(contents string) Chunk { return Chunk{Name: nameOf(contents), Size: 1000} }

// newFile returns a new file with one chunk, at position.
func newFile(path, contents string, position int) NewVersion {
	return NewVersion{Path: path, Size: 1000, ContentID: nameOf(contents), ModifiedNS: 1_798_588_800_000_000_000, Chunks: []int{position}}
}

// upload returns one with a file for each path, whose contents are the path itself.
func upload(paths ...string) Upload {
	u := Upload{ID: uuid.New()}
	for i, path := range paths {
		u.Chunks = append(u.Chunks, chunk(path))
		u.Files = append(u.Files, newFile(path, path, i))
	}
	return u
}

func (w *world) start(t *testing.T, u Upload) []int {
	t.Helper()
	missing, err := w.Start(t.Context(), w.ada, w.library, u)
	if err != nil {
		t.Fatal(err)
	}
	return missing
}

// send puts chunks in the bucket, all with this size.
func (w *world) send(t *testing.T, upload uuid.UUID, size int64, positions ...int) {
	t.Helper()
	for _, position := range positions {
		w.bucket.put(w.object(t, upload, position), size)
	}
}

func (w *world) object(t *testing.T, upload uuid.UUID, position int) (object uuid.UUID) {
	t.Helper()
	w.scan(t, []any{&object}, `
		SELECT object_key FROM upload_chunks u JOIN chunks c ON c.library_id = u.library_id AND c.name = u.chunk
		WHERE upload_id = $1 AND position = $2`, upload, position)
	return object
}

func (w *world) stored(t *testing.T, upload uuid.UUID, positions ...int) []int {
	t.Helper()
	missing, err := w.Stored(t.Context(), w.ada, upload, positions)
	if err != nil {
		t.Fatal(err)
	}
	return missing
}

func (w *world) storedBytes(t *testing.T) (n int64) {
	t.Helper()
	w.scan(t, []any{&n}, `SELECT stored_bytes FROM libraries WHERE id = $1`, w.library)
	return n
}

func expect(t *testing.T, what string, got []int, want ...int) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func expectError(t *testing.T, what string, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}
