package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
)

// Result is what became of a change.
type Result string

const (
	Committed Result = "committed"
	Outdated  Result = "outdated"   // the file was changed by somebody else first
	NameTaken Result = "name_taken" // another file has that name
)

// Outcome is the answer to a change. Without Committed, nothing changed, and it has no ids.
type Outcome struct {
	Result    Result    `json:"result"`
	FileID    uuid.UUID `json:"file_id"`
	VersionID uuid.UUID `json:"version_id"` // the newest
	Number    int       `json:"number"`     // of that version
	Change    int64     `json:"change"`     // the library's number when the file last changed. 0 in old answers
}

// Author is who changes something, and where.
type Author struct {
	User   uuid.UUID
	Device string
}

// Finished is the answer to Finish: either chunks that are still missing, or what became
// of each file.
type Finished struct {
	Missing []int     `json:"missing"`
	Files   []Outcome `json:"files"`
}

// fileRow is a file with its newest version.
type fileRow struct {
	id, version uuid.UUID
	number      int
	change      int64
	path        string
	key         []byte
	contentID   []byte
	executable  bool
	deleted     bool
}

const selectFile = `
	SELECT files.id, version_id, number, last_change, coalesce(path, ''), path_key, content_id, executable, deleted_at IS NOT NULL
	FROM files JOIN versions ON versions.id = version_id `

func (f *fileRow) fields() []any {
	return []any{&f.id, &f.version, &f.number, &f.change, &f.path, &f.key, &f.contentID, &f.executable, &f.deleted}
}

func (f *fileRow) outcome() Outcome {
	return Outcome{Result: Committed, FileID: f.id, VersionID: f.version, Number: f.number, Change: f.change}
}

// Finish makes a new version of each file in an upload, all at once. A second call gets
// the same answer.
func (s *Service) Finish(ctx context.Context, by Author, upload uuid.UUID) (Finished, error) {
	var finished Finished
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		library, err := find(ctx, tx, by.User, upload)
		if err != nil {
			return err
		}
		if err := lock(ctx, tx, by.User, library); err != nil {
			return err
		}
		var request, result []byte
		if err := tx.QueryRow(ctx, `SELECT request, result FROM uploads WHERE id = $1`, upload).Scan(&request, &result); err != nil {
			return err
		}
		if result != nil {
			return json.Unmarshal(result, &finished)
		}
		missing, err := missingFrom(ctx, tx, upload)
		if err != nil || len(missing) > 0 {
			finished.Missing = missing
			return err
		}
		var files []NewVersion
		if err := json.Unmarshal(request, &files); err != nil {
			return err
		}
		for _, file := range files {
			outcome, err := commit(ctx, tx, by, library, upload, file)
			if err != nil {
				return err
			}
			finished.Files = append(finished.Files, outcome)
		}
		if result, err = json.Marshal(finished); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE uploads SET result = $2 WHERE id = $1`, upload, result); err != nil {
			return err
		}
		if slices.ContainsFunc(finished.Files, func(o Outcome) bool { return o.Result != Committed }) {
			return nil // the upload keeps the chunks of refused edits, until it runs out
		}
		_, err = tx.Exec(ctx, `DELETE FROM upload_chunks WHERE upload_id = $1`, upload)
		return err
	})
	return finished, wrap("finish an upload", err)
}

// commit makes one new version, if nobody else was first. The library has to be locked.
func commit(ctx context.Context, tx pgx.Tx, by Author, library, upload uuid.UUID, file NewVersion) (Outcome, error) {
	var old fileRow
	isNew := file.FileID == uuid.Nil()
	var err error
	if isNew {
		err = tx.QueryRow(ctx, selectFile+`WHERE library_id = $1 AND path_key = $2 AND deleted_at IS NULL`,
			library, pathKey(file.Path)).Scan(old.fields()...)
	} else {
		err = tx.QueryRow(ctx, selectFile+`WHERE library_id = $1 AND files.id = $2`, library, file.FileID).Scan(old.fields()...)
	}
	found := !errors.Is(err, pgx.ErrNoRows)
	if err != nil && found {
		return Outcome{}, err
	}
	same := found && bytes.Equal(old.contentID, file.ContentID) && old.executable == file.Executable
	switch {
	case isNew && found:
		if same && samePath(old.path, file.Path) {
			return old.outcome(), nil // the same file, from another computer
		}
		return Outcome{Result: NameTaken}, nil
	case !isNew && !found:
		return Outcome{Result: Outdated}, nil // it was deleted so long ago that it's gone
	case same && !old.deleted:
		return old.outcome(), nil
	case !isNew && !same && old.version != file.BasedOn:
		return Outcome{Result: Outdated}, nil
	case old.deleted: // the edit wins, and the file comes back
		var taken bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM files WHERE library_id = $1 AND path_key = $2 AND deleted_at IS NULL)`,
			library, old.key).Scan(&taken); err != nil {
			return Outcome{}, err
		}
		if taken {
			return Outcome{Result: NameTaken}, nil
		}
	}

	change, err := count(ctx, tx, library, 1)
	if err != nil {
		return Outcome{}, err
	}
	if same {
		old.change = change
		_, err := tx.Exec(ctx, `UPDATE files SET deleted_at = NULL, last_change = $2 WHERE id = $1`, old.id, change)
		return old.outcome(), err
	}
	next := fileRow{id: old.id, version: uuid.New(), number: old.number + 1, change: change}
	var parent *uuid.UUID
	if isNew {
		next.id = uuid.New()
		if _, err := tx.Exec(ctx, `INSERT INTO files (id, library_id, path, path_key, last_change) VALUES ($1, $2, $3, $4, $5)`,
			next.id, library, file.Path, pathKey(file.Path), change); err != nil {
			return Outcome{}, err
		}
	} else {
		parent = &old.version
		if _, err := tx.Exec(ctx, `UPDATE versions SET replaced_at = now() WHERE id = $1`, old.version); err != nil {
			return Outcome{}, err
		}
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO versions (id, file_id, size, content_id, modified_at, executable, user_id, device_name, number, parent_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		next.version, next.id, file.Size, file.ContentID, time.Unix(0, file.ModifiedNS), file.Executable,
		by.User, by.Device, next.number, parent); err != nil {
		return Outcome{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO version_chunks (version_id, position, library_id, chunk)
		SELECT $1, wanted.nth - 1, library_id, chunk
		FROM unnest($3::integer[]) WITH ORDINALITY AS wanted (position, nth)
		JOIN upload_chunks ON upload_id = $2 AND upload_chunks.position = wanted.position`,
		next.version, upload, file.Chunks); err != nil {
		return Outcome{}, err
	}
	_, err = tx.Exec(ctx, `UPDATE files SET version_id = $2, deleted_at = NULL, last_change = $3 WHERE id = $1`, next.id, next.version, change)
	return next.outcome(), err
}

// count takes the library's next n change numbers, and returns the last of them. Whoever
// watches the library is told once the transaction is done.
func count(ctx context.Context, tx pgx.Tx, library uuid.UUID, n int) (last int64, err error) {
	err = tx.QueryRow(ctx, `UPDATE libraries SET last_change = last_change + $2 WHERE id = $1 RETURNING last_change`, library, n).Scan(&last)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `SELECT pg_notify('`+newsChannel+`', $1)`, library.String()+" "+strconv.FormatInt(last, 10))
	return last, err
}
