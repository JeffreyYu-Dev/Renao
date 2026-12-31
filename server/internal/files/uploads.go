package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"server/internal/bucket"
	"server/internal/libraries"
)

// Chunk is a piece of a file. Its name is made from its contents.
type Chunk struct {
	Name []byte `json:"name"`
	Size int    `json:"size"`
}

// NewVersion is what a file should become.
type NewVersion struct {
	FileID     uuid.UUID `json:"file_id"`  // none for a new file
	BasedOn    uuid.UUID `json:"based_on"` // the version it was made from. None for a new file
	Path       string    `json:"path"`     // only for a new file. Others are moved with Apply
	Size       int64     `json:"size"`
	ContentID  []byte    `json:"content_id"`
	ModifiedNS int64     `json:"modified_ns"`
	Executable bool      `json:"executable"`
	Chunks     []int     `json:"chunks"` // positions in the upload's chunks
	// Side makes it a side branch if it's outdated. Only then can an edit do without BasedOn: somebody has another
	// file at the same path, and doesn't know any version of this one.
	Side bool `json:"side"`
}

func (v NewVersion) contents() contents { return contents{v.ContentID, v.Executable} }

// Upload is one large file, or many small ones.
type Upload struct {
	ID     uuid.UUID    `json:"id"`
	Chunks []Chunk      `json:"chunks"` // each one once
	Files  []NewVersion `json:"files"`
}

// Sealed is an encrypted chunk that's ready to be sent.
type Sealed struct {
	Chunk  int    `json:"chunk"` // its position in the upload
	Size   int64  `json:"size"`
	SHA256 []byte `json:"sha256"`
}

func (u Upload) valid() bool {
	if u.ID == uuid.Nil() || len(u.Files) == 0 || len(u.Files) > maxFiles {
		return false
	}
	names := make(map[string]bool, len(u.Chunks))
	for _, chunk := range u.Chunks {
		if len(chunk.Name) != nameSize || names[string(chunk.Name)] || chunk.Size < 1 || chunk.Size > maxChunkSize {
			return false
		}
		names[string(chunk.Name)] = true
	}
	for _, file := range u.Files {
		isNew := file.FileID == uuid.Nil()
		if isNew && file.BasedOn != uuid.Nil() || !isNew && !file.Side && file.BasedOn == uuid.Nil() || isNew != (file.Path != "") || isNew && !validPath(file.Path) {
			return false
		}
		var size int64
		for _, position := range file.Chunks {
			if position < 0 || position >= len(u.Chunks) {
				return false
			}
			size += int64(u.Chunks[position].Size)
		}
		if size != file.Size || size > maxFileSize || len(file.ContentID) != nameSize {
			return false
		}
	}
	return true
}

// Start starts an upload, and returns the positions of the chunks that aren't stored yet, or a StorageFullError.
// It's safe to try again with the same id.
func (s *Service) Start(ctx context.Context, user, library uuid.UUID, u Upload) (missing []int, err error) {
	if !u.valid() {
		return nil, ErrInvalid
	}
	request, err := json.Marshal(u.Files)
	if err != nil {
		return nil, err
	}
	for try := 1; ; try++ {
		missing, err = s.start(ctx, user, library, u, request)
		// The cleanup removed a chunk just before the upload could refer to it. The next try makes it again.
		if refused, ok := errors.AsType[*pgconn.PgError](err); !ok || refused.Code != chunkIsGone || try == 5 {
			return missing, wrap("start an upload", err)
		}
	}
}

// chunkIsGone is what Postgres says if a row refers to one that isn't there.
const chunkIsGone = "23503"

func (s *Service) start(ctx context.Context, user, library uuid.UUID, u Upload, request []byte) (missing []int, err error) {
	names, sizes := make([][]byte, len(u.Chunks)), make([]int, len(u.Chunks))
	for i, chunk := range u.Chunks {
		names[i], sizes[i] = chunk.Name, chunk.Size
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var found bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM libraries WHERE `+libraries.MayUse+` AND id = $2)`,
			user, library).Scan(&found); err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}
		made, err := tx.Exec(ctx, `
			INSERT INTO uploads (id, library_id, request, expires_at) VALUES ($1, $2, $3, now() + $4)
			ON CONFLICT (id) DO NOTHING`, u.ID, library, request, uploadLasts)
		if err != nil {
			return err
		}
		if made.RowsAffected() == 0 {
			in, err := find(ctx, tx, user, u.ID)
			if err == nil && in != library {
				err = ErrNotFound
			}
			if err != nil {
				return err
			}
			missing, err = missingFrom(ctx, tx, u.ID)
			return err
		}
		// In order, so that two uploads with the same chunks can't wait for each other.
		if _, err := tx.Exec(ctx, `
			INSERT INTO chunks (library_id, name, size, object_key)
			SELECT $1, name, size, gen_random_uuid() FROM unnest($2::bytea[], $3::integer[]) AS new (name, size) ORDER BY name
			ON CONFLICT DO NOTHING`, library, names, sizes); err != nil {
			return err
		}
		var differ bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM unnest($2::bytea[], $3::integer[]) AS new (name, size)
				JOIN chunks ON library_id = $1 AND chunks.name = new.name AND chunks.size <> new.size)`,
			library, names, sizes).Scan(&differ); err != nil {
			return err
		}
		if differ {
			return ErrInvalid
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO upload_chunks (upload_id, library_id, chunk, position)
			SELECT $1, $2, name, position - 1 FROM unnest($3::bytea[]) WITH ORDINALITY AS new (name, position)`,
			u.ID, library, names); err != nil {
			return err
		}
		if err := s.hasRoom(ctx, tx, library, u.ID); err != nil {
			return err
		}
		missing, err = missingFrom(ctx, tx, u.ID)
		return err
	})
	return missing, err
}

// hasRoom returns a StorageFullError if what's missing of a new upload would pass the limit of the library's owner.
// Several uploads that start together can pass it a little.
func (s *Service) hasRoom(ctx context.Context, tx pgx.Tx, library, upload uuid.UUID) error {
	var added, used int64
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT coalesce(sum(size + $3), 0) FROM upload_chunks u JOIN chunks c ON c.library_id = u.library_id AND name = chunk
				WHERE upload_id = $2 AND stored_at IS NULL),
			(SELECT sum(stored_bytes)::bigint FROM libraries WHERE owner_id = (SELECT owner_id FROM libraries WHERE id = $1))`,
		library, upload, overhead).Scan(&added, &used); err != nil {
		return err
	}
	if over := used + added - s.limit; added > 0 && over > 0 {
		return &StorageFullError{Missing: over}
	}
	return nil
}

// Storage is how much somebody has stored, in all their libraries and with old versions.
type Storage struct {
	Used  int64 `json:"used_bytes"`
	Limit int64 `json:"limit_bytes"`
}

// Storage returns that for user.
func (s *Service) Storage(ctx context.Context, user uuid.UUID) (Storage, error) {
	stored := Storage{Limit: s.limit}
	err := s.db.QueryRow(ctx, `SELECT coalesce(sum(stored_bytes), 0)::bigint FROM libraries WHERE owner_id = $1`, user).Scan(&stored.Used)
	return stored, wrap("add up what's stored", err)
}

// Missing returns the positions of the chunks that aren't stored yet.
func (s *Service) Missing(ctx context.Context, user, upload uuid.UUID) ([]int, error) {
	if _, err := find(ctx, s.db, user, upload); err != nil {
		return nil, wrap("find an upload", err)
	}
	missing, err := missingFrom(ctx, s.db, upload)
	return missing, wrap("list missing chunks", err)
}

// Links returns a link for each chunk, in the same order. It only works for exactly what
// was sealed.
func (s *Service) Links(ctx context.Context, user, upload uuid.UUID, sealed []Sealed) ([]bucket.Link, error) {
	positions := make([]int, len(sealed))
	for i, one := range sealed {
		positions[i] = one.Chunk
	}
	chunks, _, err := s.chunks(ctx, user, upload, positions)
	if err != nil {
		return nil, err
	}
	links := make([]bucket.Link, len(sealed))
	for i, one := range sealed {
		if !chunks[one.Chunk].possible(one.Size) || len(one.SHA256) != 32 {
			return nil, ErrInvalid
		}
		if links[i], err = s.bucket.Link(ctx, chunks[one.Chunk].object, one.Size, [32]byte(one.SHA256)); err != nil {
			return nil, err
		}
	}
	return links, nil
}

// Stored looks for these chunks in the bucket, and returns those that aren't there.
func (s *Service) Stored(ctx context.Context, user, upload uuid.UUID, positions []int) (missing []int, err error) {
	chunks, library, err := s.chunks(ctx, user, upload, positions)
	if err != nil {
		return nil, err
	}
	if err := s.measure(ctx, chunks); err != nil {
		return nil, err
	}
	var stored, wrong []uuid.UUID
	var sizes []int64
	missing = []int{}
	done := map[int]bool{}
	for _, position := range positions {
		chunk := chunks[position]
		if done[position] || chunk.stored {
			continue
		}
		done[position] = true
		switch {
		case !chunk.there:
			missing = append(missing, position)
		case !chunk.possible(chunk.found):
			// Links never replace an object, so this one would be in the way forever.
			missing = append(missing, position)
			wrong = append(wrong, chunk.object)
		default:
			stored, sizes = append(stored, chunk.object), append(sizes, chunk.found)
		}
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Always first, so that nobody waits for each other.
		if err := lock(ctx, tx, user, library); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE uploads SET expires_at = now() + $2 WHERE id = $1`, upload, uploadLasts); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			WITH new AS (
				UPDATE chunks SET stored_size = found.size, stored_at = now()
				FROM unnest($2::uuid[], $3::integer[]) AS found (object, size)
				WHERE object_key = found.object AND stored_at IS NULL
				RETURNING stored_size
			) UPDATE libraries SET stored_bytes = stored_bytes + (SELECT coalesce(sum(stored_size), 0) FROM new) WHERE id = $1`,
			library, stored, sizes); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			WITH old AS (
				UPDATE chunks SET object_key = gen_random_uuid()
				FROM unnest($1::uuid[]) AS bad (object) WHERE object_key = bad.object AND stored_at IS NULL
				RETURNING bad.object
			) INSERT INTO bucket_trash (object_key) SELECT object FROM old`, wrong)
		return err
	})
	return missing, wrap("save stored chunks", err)
}

// chunkRow is a chunk of an upload.
type chunkRow struct {
	object uuid.UUID
	size   int
	stored bool

	// What the bucket says.
	there bool
	found int64
}

// possible says whether the chunk can have this size once it's encrypted.
func (c *chunkRow) possible(size int64) bool {
	return size > overhead && size <= int64(c.size)+overhead
}

// chunks returns the chunks at these positions, and the library they're in.
func (s *Service) chunks(ctx context.Context, user, upload uuid.UUID, positions []int) (map[int]*chunkRow, uuid.UUID, error) {
	library, err := find(ctx, s.db, user, upload)
	if err != nil {
		return nil, library, wrap("find an upload", err)
	}
	if len(positions) == 0 || len(positions) > maxAtOnce {
		return nil, library, ErrInvalid
	}
	rows, err := s.db.Query(ctx, `
		SELECT position, object_key, size, stored_at IS NOT NULL
		FROM upload_chunks JOIN chunks ON chunks.library_id = upload_chunks.library_id AND name = chunk
		WHERE upload_id = $1 AND position = ANY ($2)`, upload, positions)
	if err != nil {
		return nil, library, wrap("read chunks", err)
	}
	chunks := map[int]*chunkRow{}
	var position int
	chunk := chunkRow{}
	if _, err := pgx.ForEachRow(rows, []any{&position, &chunk.object, &chunk.size, &chunk.stored}, func() error {
		one := chunk
		chunks[position] = &one
		return nil
	}); err != nil {
		return nil, library, wrap("read chunks", err)
	}
	for _, position := range positions {
		if chunks[position] == nil {
			return nil, library, ErrInvalid
		}
	}
	return chunks, library, nil
}

// measure asks the bucket about the chunks that aren't stored yet, some at a time.
func (s *Service) measure(ctx context.Context, chunks map[int]*chunkRow) error {
	const atOnce = 16
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	turns := make(chan struct{}, atOnce)
	var asking sync.WaitGroup
	for _, chunk := range chunks {
		if chunk.stored {
			continue
		}
		asking.Go(func() {
			turns <- struct{}{}
			defer func() { <-turns }()
			size, err := s.bucket.Size(ctx, chunk.object)
			switch {
			case err == nil:
				chunk.there, chunk.found = true, size
			case !errors.Is(err, bucket.ErrMissing):
				cancel(err)
			}
		})
	}
	asking.Wait()
	return context.Cause(ctx)
}

// queryer is a connection, a pool or a transaction.
type queryer interface {
	Query(ctx context.Context, query string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, query string, args ...any) pgx.Row
}

// find returns the library of an upload that can still be used.
func find(ctx context.Context, db queryer, user, upload uuid.UUID) (library uuid.UUID, err error) {
	err = db.QueryRow(ctx, `
		SELECT library_id FROM uploads JOIN libraries ON libraries.id = library_id
		WHERE `+libraries.MayUse+` AND uploads.id = $2 AND expires_at > now()`, user, upload).Scan(&library)
	return library, orNotFound(err)
}

// lock keeps everybody else from changing a library, until the transaction ends.
func lock(ctx context.Context, tx pgx.Tx, user, library uuid.UUID) error {
	var id uuid.UUID
	return orNotFound(tx.QueryRow(ctx, `SELECT id FROM libraries WHERE `+libraries.MayUse+` AND id = $2 FOR NO KEY UPDATE`,
		user, library).Scan(&id))
}

func missingFrom(ctx context.Context, db queryer, upload uuid.UUID) ([]int, error) {
	rows, err := db.Query(ctx, `
		SELECT position FROM upload_chunks JOIN chunks ON chunks.library_id = upload_chunks.library_id AND name = chunk
		WHERE upload_id = $1 AND stored_at IS NULL ORDER BY position`, upload)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]int{}, rows, pgx.RowTo[int])
}

func orNotFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// wrap says what failed, unless it's an error that callers know.
func wrap(what string, err error) error {
	if err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalid) {
		return err
	}
	return fmt.Errorf("%s: %w", what, err)
}
