package files

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
	"uuid"

	"github.com/jackc/pgx/v5"

	"server/internal/libraries"
)

const (
	// deletedLasts is how long a deleted file can be brought back.
	deletedLasts = 30 * 24 * time.Hour

	maxLabelLength = 100 // of a title or a tag, in characters
)

// Version is what a file was at one moment.
type Version struct {
	ID         uuid.UUID `json:"id"`
	Number     int       `json:"number"`
	Size       int64     `json:"size"`
	ContentID  []byte    `json:"content_id"`
	ModifiedNS int64     `json:"modified_ns"`
	Executable bool      `json:"executable"`
	CreatedAt  time.Time `json:"created_at"`
	Device     string    `json:"device"`    // where it was made
	ParentID   uuid.UUID `json:"parent_id"` // what it was made from, or none
	MergedID   uuid.UUID `json:"merged_id"` // the side branch it brought in, or none
	Title      string    `json:"title"`
	Tag        string    `json:"tag"`
	Newest     bool      `json:"newest"` // on the main line
	Branch     uuid.UUID `json:"branch"` // the open side branch that it's the newest of, or none
}

// History is a file with its versions, the newest first.
type History struct {
	FileID    uuid.UUID `json:"file_id"`
	LibraryID uuid.UUID `json:"library_id"`
	Path      string    `json:"path"`
	Deleted   bool      `json:"deleted"`
	Versions  []Version `json:"versions"`
}

// DeletedFile is one that can still be brought back.
type DeletedFile struct {
	ID        uuid.UUID `json:"id"`
	VersionID uuid.UUID `json:"version_id"` // the newest
	Path      string    `json:"path"`
	Size      int64     `json:"size"`
	Device    string    `json:"device"` // where its newest version was made
	DeletedAt time.Time `json:"deleted_at"`
	GoneAt    time.Time `json:"gone_at"` // when it's removed for good, or soon after
	Change    int64     `json:"change"`  // the library's number when it was deleted
}

// History returns the versions of a file with a number below before, or all if that's 0. If there are 1,000,
// there may be more before the last one.
func (s *Service) History(ctx context.Context, user, file uuid.UUID, before int) (History, error) {
	if before < 0 {
		return History{}, ErrInvalid
	}
	h := History{FileID: file}
	if err := s.db.QueryRow(ctx, `
		SELECT library_id, path, deleted_at IS NOT NULL FROM files JOIN libraries ON libraries.id = library_id
		WHERE `+libraries.MayUse+` AND files.id = $2 AND path IS NOT NULL`, user, file).Scan(&h.LibraryID, &h.Path, &h.Deleted); err != nil {
		return History{}, wrap("find a file", orNotFound(err))
	}
	rows, err := s.db.Query(ctx, `
		SELECT v.id, number, size, content_id, modified_at, executable, v.created_at, v.device_name, parent_id, merged_id,
			coalesce(title, ''), coalesce(tag, ''), v.id = files.version_id, b.id
		FROM versions v JOIN files ON files.id = v.file_id LEFT JOIN side_branches b ON b.version_id = v.id
		WHERE v.file_id = $1 AND ($2 = 0 OR number < $2) ORDER BY number DESC LIMIT $3`, file, before, maxListed)
	if err != nil {
		return History{}, wrap("list versions", err)
	}
	h.Versions, err = pgx.AppendRows([]Version{}, rows, func(row pgx.CollectableRow) (v Version, err error) {
		var modified time.Time
		var parent, merged, branch *uuid.UUID
		err = row.Scan(&v.ID, &v.Number, &v.Size, &v.ContentID, &modified, &v.Executable, &v.CreatedAt, &v.Device, &parent, &merged,
			&v.Title, &v.Tag, &v.Newest, &branch)
		v.ModifiedNS, v.ParentID, v.MergedID, v.Branch = modified.UnixNano(), orNil(parent), orNil(merged), orNil(branch)
		return v, err
	})
	return h, wrap("list versions", err)
}

func orNil(id *uuid.UUID) uuid.UUID {
	if id == nil {
		return uuid.Nil()
	}
	return *id
}

// Deleted returns the files that can still be brought back, the last deleted first. before is the change of the
// last one that's known, or 0. If there are 1,000, there may be more.
func (s *Service) Deleted(ctx context.Context, user, library uuid.UUID, before int64) ([]DeletedFile, error) {
	if before < 0 {
		return nil, ErrInvalid
	}
	if err := s.mayUse(ctx, user, library); err != nil {
		return nil, wrap("list deleted files", err)
	}
	rows, err := s.db.Query(ctx, `
		SELECT files.id, version_id, path, size, device_name, deleted_at, deleted_at + $4, last_change
		FROM files JOIN versions ON versions.id = version_id
		WHERE library_id = $1 AND deleted_at IS NOT NULL AND path IS NOT NULL AND ($2 = 0 OR last_change < $2)
		ORDER BY last_change DESC LIMIT $3`, library, before, maxListed, deletedLasts)
	if err != nil {
		return nil, wrap("list deleted files", err)
	}
	files, err := pgx.AppendRows([]DeletedFile{}, rows, func(row pgx.CollectableRow) (f DeletedFile, err error) {
		return f, row.Scan(&f.ID, &f.VersionID, &f.Path, &f.Size, &f.Device, &f.DeletedAt, &f.GoneAt, &f.Change)
	})
	return files, wrap("list deleted files", err)
}

// Restore makes an old version of a file the newest again, as a new version with the same chunks. A deleted file
// comes back, with its newest version if none is given. If its name is taken by now, nothing changes.
func (s *Service) Restore(ctx context.Context, by Author, file, version uuid.UUID) (o Outcome, err error) {
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var library uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT library_id FROM files WHERE id = $1`, file).Scan(&library); err != nil {
			return orNotFound(err)
		}
		if err := lock(ctx, tx, by.User, library); err != nil {
			return err
		}
		files, err := filesByID(ctx, tx, library, []uuid.UUID{file})
		if err != nil {
			return err
		}
		now := files[file]
		if now == nil || now.gone() {
			return ErrNotFound
		}
		if version == uuid.Nil() {
			version = now.version
		}
		old, known, err := now.knows(ctx, tx, version)
		if err != nil {
			return err
		}
		if !known {
			return ErrNotFound
		}
		was := now.deleted
		if was {
			if ok, err := now.undelete(ctx, tx, library); err != nil || !ok {
				o = Outcome{Result: NameTaken}
				return err
			}
		}
		switch {
		case !now.same(old):
			next, number, err := newVersion{file: file, parent: now.version, by: by}.copy(ctx, tx, version)
			if err != nil {
				return err
			}
			if err := now.follow(ctx, tx, library, next, number); err != nil {
				return err
			}
		case was:
			if err := now.touch(ctx, tx, library); err != nil {
				return err
			}
		}
		o = now.outcome()
		return nil
	})
	if err != nil {
		return Outcome{}, wrap("restore a file", err)
	}
	return o, nil
}

// Label gives a version a title or a tag, and leaves what's nil as it is. An empty one takes it away. A version
// with either stays as long as its file.
func (s *Service) Label(ctx context.Context, user, version uuid.UUID, title, tag *string) error {
	for _, text := range []*string{title, tag} {
		if text == nil {
			continue
		}
		if *text = strings.TrimSpace(*text); !utf8.ValidString(*text) || utf8.RuneCountInString(*text) > maxLabelLength || strings.ContainsFunc(*text, unicode.IsControl) {
			return ErrInvalid
		}
	}
	if title == nil && tag == nil {
		return ErrInvalid
	}
	done, err := s.db.Exec(ctx, `
		UPDATE versions SET title = CASE WHEN $3::text IS NULL THEN title ELSE nullif($3, '') END,
			tag = CASE WHEN $4::text IS NULL THEN tag ELSE nullif($4, '') END
		FROM files JOIN libraries ON libraries.id = library_id
		WHERE `+libraries.MayUse+` AND versions.id = $2 AND files.id = versions.file_id`, user, version, title, tag)
	if err == nil && done.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return wrap("label a version", err)
}
