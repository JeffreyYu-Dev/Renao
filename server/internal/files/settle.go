package files

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
	"uuid"

	"github.com/jackc/pgx/v5"
)

const (
	maxNameLength = 255 // in bytes. Most disks take no more
	// In a new name, what's longer than these is cut, or isn't taken for an ending.
	maxDeviceLength = 100
	maxEndingLength = 20
)

// Settling says which version of a file wins.
type Settling struct {
	FileID   uuid.UUID `json:"file_id"`
	Keep     uuid.UUID `json:"keep"`     // one of Seen. None if they become separate files
	Separate bool      `json:"separate"` // each side branch becomes a file beside it
	// Seen is what there was to choose from: the newest version of the main line and of each side branch, in any
	// order. If there's something newer by now, nothing happens.
	Seen []uuid.UUID `json:"seen"`
}

func validSettling(files []Settling) bool {
	if len(files) == 0 || len(files) > maxChanges {
		return false
	}
	known := make(map[uuid.UUID]bool, len(files))
	for _, file := range files {
		if file.FileID == uuid.Nil() || known[file.FileID] || len(file.Seen) == 0 || file.Separate != (file.Keep == uuid.Nil()) ||
			!file.Separate && !slices.Contains(file.Seen, file.Keep) {
			return false
		}
		known[file.FileID] = true
	}
	return true
}

// Settle ends all side branches of files, all at once, and answers for each. Every version stays, so that a wrong
// choice can be undone.
func (s *Service) Settle(ctx context.Context, by Author, library uuid.UUID, files []Settling) ([]Outcome, error) {
	if !validSettling(files) {
		return nil, ErrInvalid
	}
	outcomes := make([]Outcome, len(files))
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := lock(ctx, tx, by.User, library); err != nil {
			return err
		}
		ids := make([]uuid.UUID, len(files))
		for i, file := range files {
			ids[i] = file.FileID
		}
		known, err := filesByID(ctx, tx, library, ids)
		if err != nil {
			return err
		}
		branches, err := branchesOf(ctx, tx, ids...)
		if err != nil {
			return err
		}
		for i, settling := range files {
			file, sides := known[settling.FileID], branches[settling.FileID]
			if file == nil || len(sides) == 0 || !settling.saw(file, sides) {
				outcomes[i].Result = Outdated
				continue
			}
			for _, side := range sides {
				if settling.Separate {
					err = file.separate(ctx, tx, library, side)
				} else {
					err = file.merge(ctx, tx, by, side, settling.Keep)
				}
				if err != nil {
					return err
				}
			}
			if err := file.touch(ctx, tx, library); err != nil {
				return err
			}
			outcomes[i] = file.outcome()
		}
		return nil
	})
	if err != nil {
		return nil, wrap("settle files", err)
	}
	return outcomes, nil
}

// saw says whether these are exactly the versions that somebody chose from.
func (s Settling) saw(file *fileRow, sides []sideBranch) bool {
	now := map[uuid.UUID]bool{file.version: true}
	for _, side := range sides {
		now[side.version] = true
	}
	for _, version := range s.Seen {
		if !now[version] {
			return false
		}
		delete(now, version)
	}
	return len(now) == 0
}

// separate ends a side branch, and makes a new file with its contents.
func (f *fileRow) separate(ctx context.Context, tx pgx.Tx, library uuid.UUID, side sideBranch) error {
	beside, key := "", []byte(nil)
	for nth := 1; ; nth++ {
		beside = besideName(f.path, side.author.Device, nth)
		key = pathKey(beside)
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM files WHERE library_id = $1 AND path_key = $2 AND deleted_at IS NULL)`,
			library, key).Scan(&taken); err != nil {
			return err
		}
		if !taken {
			break
		}
	}
	if !validPath(beside) {
		return fmt.Errorf("a file can't be called %q", beside)
	}
	next := fileRow{id: uuid.New()}
	if _, err := tx.Exec(ctx, `INSERT INTO files (id, library_id, path, path_key, last_change) VALUES ($1, $2, $3, $4, 0)`,
		next.id, library, beside, key); err != nil {
		return err
	}
	version, _, err := newVersion{file: next.id, by: side.author}.copy(ctx, tx, side.version)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE files SET version_id = $2 WHERE id = $1`, next.id, version); err != nil {
		return err
	}
	if err := next.touch(ctx, tx, library); err != nil {
		return err
	}
	return endBranch(ctx, tx, side)
}

// besideName is what a file is called that comes from a side branch of the one at p: Soil report (MacBook Pro).docx.
func besideName(p, device string, nth int) string {
	dir, name := path.Split(p)
	ending := path.Ext(name)
	stem := strings.TrimSuffix(name, ending)
	if stem == "" || len(ending) > maxEndingLength {
		stem, ending = name, ""
	}
	device = strings.Map(func(r rune) rune {
		if r == '/' || unicode.IsControl(r) {
			return '-'
		}
		return r
	}, device)
	added := " (" + cut(device, maxDeviceLength)
	if nth > 1 {
		added += fmt.Sprint(" ", nth)
	}
	added += ")"
	room := min(maxNameLength, maxPathLength-len(dir)) - len(added) - len(ending)
	return dir + cut(stem, room) + added + ending
}

// cut returns text without its end, if it's longer than this many bytes.
func cut(text string, most int) string {
	for len(text) > max(most, 0) {
		_, size := utf8.DecodeLastRuneInString(text)
		text = text[:len(text)-size]
	}
	return text
}
