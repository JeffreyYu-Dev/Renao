package files

import (
	"context"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"server/internal/bucket"
	"server/internal/libraries"
)

// maxListed is how many changed files are listed at once.
const maxListed = 1000

// File is one as it is now.
type File struct {
	ID         uuid.UUID `json:"id"`
	VersionID  uuid.UUID `json:"version_id"` // the newest
	Path       string    `json:"path"`       // empty once a deleted file is gone for good
	Size       int64     `json:"size"`
	ContentID  []byte    `json:"content_id"`
	ModifiedNS int64     `json:"modified_ns"`
	Executable bool      `json:"executable"`
	Deleted    bool      `json:"deleted"`
	Change     int64     `json:"change"`   // the library's number when it last changed
	Device     string    `json:"device"`   // where its newest version was made
	Branches   []Branch  `json:"branches"` // the oldest first. A deleted file has none
}

// Changes returns the files that changed after a number, the oldest change first. Each is
// there once, as it is now. One that's gone for good still has its id and a content id of zeros, because
// daemons refuse a list with less. If there are 1,000, there may be more after the last one.
func (s *Service) Changes(ctx context.Context, user, library uuid.UUID, after int64) ([]File, error) {
	if after < 0 {
		return nil, ErrInvalid
	}
	if err := s.mayUse(ctx, user, library); err != nil {
		return nil, wrap("list changes", err)
	}
	rows, err := s.db.Query(ctx, `
		SELECT files.id, version_id, coalesce(path, ''), coalesce(size, 0), coalesce(content_id, decode(repeat('00', 32), 'hex')),
			coalesce(modified_at, 'epoch'), coalesce(executable, false), deleted_at IS NOT NULL, last_change, coalesce(versions.device_name, ''),
			(SELECT coalesce(json_agg(json_build_object('id', b.id, 'version_id', b.version_id, 'device', b.device_name) ORDER BY b.created_at, b.id), '[]')
				FROM side_branches b WHERE b.file_id = files.id)
		FROM files LEFT JOIN versions ON versions.id = version_id
		WHERE library_id = $1 AND last_change > $2 ORDER BY last_change LIMIT $3`, library, after, maxListed)
	if err != nil {
		return nil, wrap("list changes", err)
	}
	files, err := pgx.AppendRows([]File{}, rows, func(row pgx.CollectableRow) (File, error) {
		var file File
		var modified time.Time
		err := row.Scan(&file.ID, &file.VersionID, &file.Path, &file.Size, &file.ContentID, &modified, &file.Executable, &file.Deleted, &file.Change, &file.Device, &file.Branches)
		file.ModifiedNS = modified.UnixNano()
		return file, err
	})
	return files, wrap("list changes", err)
}

// Versions returns the chunks of each version, in order.
func (s *Service) Versions(ctx context.Context, user, library uuid.UUID, versions []uuid.UUID) ([][]Chunk, error) {
	if len(versions) == 0 || len(versions) > maxAtOnce {
		return nil, ErrInvalid
	}
	if err := s.mayUse(ctx, user, library); err != nil {
		return nil, wrap("list chunks", err)
	}
	// A version without chunks is an empty file, and has one row without a name.
	rows, err := s.db.Query(ctx, `
		SELECT versions.id, chunks.name, coalesce(chunks.size, 0)
		FROM versions JOIN files ON files.id = file_id
		LEFT JOIN version_chunks ON version_chunks.version_id = versions.id
		LEFT JOIN chunks ON chunks.library_id = version_chunks.library_id AND chunks.name = chunk
		WHERE files.library_id = $1 AND versions.id = ANY ($2)
		ORDER BY versions.id, version_chunks.position`, library, versions)
	if err != nil {
		return nil, wrap("list chunks", err)
	}
	found := map[uuid.UUID][]Chunk{}
	var id uuid.UUID
	var chunk Chunk
	if _, err := pgx.ForEachRow(rows, []any{&id, &chunk.Name, &chunk.Size}, func() error {
		if found[id] == nil {
			found[id] = []Chunk{}
		}
		if chunk.Name != nil {
			found[id] = append(found[id], chunk)
		}
		return nil
	}); err != nil {
		return nil, wrap("list chunks", err)
	}
	lists := make([][]Chunk, len(versions))
	for i, version := range versions {
		if lists[i] = found[version]; lists[i] == nil {
			return nil, ErrNotFound
		}
	}
	return lists, nil
}

// Downloads returns a link to get each chunk, in the same order.
func (s *Service) Downloads(ctx context.Context, user, library uuid.UUID, names [][]byte) ([]bucket.Link, error) {
	if len(names) == 0 || len(names) > maxAtOnce {
		return nil, ErrInvalid
	}
	if err := s.mayUse(ctx, user, library); err != nil {
		return nil, wrap("find chunks", err)
	}
	rows, err := s.db.Query(ctx, `SELECT name, object_key FROM chunks WHERE library_id = $1 AND name = ANY ($2) AND stored_at IS NOT NULL`,
		library, names)
	if err != nil {
		return nil, wrap("find chunks", err)
	}
	objects := map[string]uuid.UUID{}
	var name []byte
	var object uuid.UUID
	if _, err := pgx.ForEachRow(rows, []any{&name, &object}, func() error {
		objects[string(name)] = object
		return nil
	}); err != nil {
		return nil, wrap("find chunks", err)
	}
	links := make([]bucket.Link, len(names))
	for i, name := range names {
		object, ok := objects[string(name)]
		if !ok {
			return nil, ErrNotFound
		}
		if links[i], err = s.bucket.Download(ctx, object); err != nil {
			return nil, err
		}
	}
	return links, nil
}

// mayUse returns ErrNotFound unless user may use library.
func (s *Service) mayUse(ctx context.Context, user, library uuid.UUID) error {
	var id uuid.UUID
	return orNotFound(s.db.QueryRow(ctx, `SELECT id FROM libraries WHERE `+libraries.MayUse+` AND id = $2`, user, library).Scan(&id))
}
