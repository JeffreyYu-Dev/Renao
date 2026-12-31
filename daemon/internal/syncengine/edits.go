package syncengine

import (
	"cmp"
	"context"
	"database/sql"
	"path"
	"slices"
	"strings"
)

const (
	deleteEdits = `DELETE FROM edits WHERE folder_id = ? AND server_file = ?`

	// Whether nobody has settled the side branch that a row in files is on.
	isOpen = `branch <> '' AND EXISTS (SELECT 1 FROM edits
		WHERE edits.folder_id = files.folder_id AND edits.server_file = files.server_file AND edits.branch = files.branch)`

	// The files with two edits, but for those that were deleted here. That's about to be sent. The cross
	// join starts with the edits, which are few, and not with all files.
	selectTwoEdits = `
		SELECT files.change = 'none', files.waiting, count(*) FROM edits CROSS JOIN files
			ON files.folder_id = edits.folder_id AND files.server_file = edits.server_file AND files.server_file <> ''
		WHERE edits.folder_id = ? AND edits.branch = '' AND files.change <> 'deleted' GROUP BY 1, 2`

	selectEdited = `SELECT server_file FROM edits WHERE folder_id = ? AND server_file > ? AND branch = '' ORDER BY server_file LIMIT ?`

	// The rows of those that have no other change.
	isOnlyApart = `change = 'none' AND server_file <> '' AND EXISTS (SELECT 1 FROM edits
		WHERE edits.folder_id = files.folder_id AND edits.server_file = files.server_file AND edits.branch = '')
		AND (dir, name) > (?, ?) ORDER BY dir, name LIMIT ?`
)

// setEdits saves which versions of a file somebody has to choose from, or that there's nothing to
// choose. That's as new as the news.
func (x index) setEdits(ctx context.Context, tx *sql.Tx, r Remote) error {
	if _, err := tx.ExecContext(ctx, deleteEdits, x.folder, r.FileID); err != nil {
		return err
	}
	if len(r.Branches) == 0 || r.Deleted {
		return nil
	}
	if isClutter(path.Base(r.Path)) {
		if known, err := x.isKnownAs(ctx, tx, r.FileID, 0); err != nil || !known {
			return err // it won't be here
		}
	}
	for _, b := range append([]Branch{{Version: r.VersionID, Device: r.Device}}, r.Branches...) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO edits (folder_id, server_file, branch, version, device) VALUES (?, ?, ?, ?, ?)`,
			x.folder, r.FileID, b.ID, b.Version, b.Device); err != nil {
			return err
		}
	}
	return nil
}

// edited returns the ids of up to limit files with two edits, in order, after one.
func (x index) edited(ctx context.Context, after string, limit int) (files []string, err error) {
	rows, err := x.db.QueryContext(ctx, selectEdited, x.folder, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var file string
		if err := rows.Scan(&file); err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, rows.Err()
}

// versionsOf returns the versions that there are of each of these files, if there's a choice. The main
// line comes first. A Branch without an ID is that one.
func (x index) versionsOf(ctx context.Context, files []row) (map[string][]Branch, error) {
	ids := make([]string, len(files))
	for i, r := range files {
		ids[i] = r.ServerFile
	}
	rows, err := x.db.QueryContext(ctx, `
		SELECT server_file, branch, version, device FROM edits
		WHERE folder_id = ? AND server_file IN (SELECT value FROM json_each(?)) ORDER BY server_file, branch`, x.folder, texts(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := map[string][]Branch{}
	for rows.Next() {
		var (
			file string
			b    Branch
		)
		if err := rows.Scan(&file, &b.ID, &b.Version, &b.Device); err != nil {
			return nil, err
		}
		versions[file] = append(versions[file], b)
	}
	return versions, rows.Err()
}

// countTwoEdits adds the files with two edits to a state. Each file counts once, so waiting, which has
// the reasons why files wait, loses those.
func (x index) countTwoEdits(ctx context.Context, s *State, waiting map[Reason]int) error {
	rows, err := x.db.QueryContext(ctx, selectTwoEdits, x.folder)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			unchanged bool
			why       Reason
			n         int
		)
		if err := rows.Scan(&unchanged, &why, &n); err != nil {
			return err
		}
		if unchanged {
			s.Changes += n
		}
		waiting[why] -= n
		s.Outdated += n
	}
	return rows.Err()
}

// apart returns up to limit files with a change or with two edits, in order, after one.
func (x index) apart(ctx context.Context, after File, limit int) ([]Unsent, error) {
	dir, name := split(after.Path)
	rows, err := x.rows(ctx, `change <> 'none' AND (dir, name) > (?, ?) ORDER BY dir, name LIMIT ?`, dir, name, limit)
	if err != nil {
		return nil, err
	}
	only, err := x.rows(ctx, isOnlyApart, dir, name, limit)
	if err != nil {
		return nil, err
	}
	rows = append(rows, only...)
	slices.SortFunc(rows, func(a, b row) int {
		dirA, nameA := split(a.Path)
		dirB, nameB := split(b.Path)
		return cmp.Or(strings.Compare(dirA, dirB), strings.Compare(nameA, nameB))
	})
	rows = rows[:min(len(rows), limit)]
	versions, err := x.versionsOf(ctx, rows)
	if err != nil {
		return nil, err
	}
	files := make([]Unsent, len(rows))
	for i, r := range rows {
		files[i] = Unsent{File: r.File, Waiting: r.Waiting}
		if all := versions[r.ServerFile]; len(all) > 0 && r.Change != Deleted {
			files[i].Change, files[i].Waiting, files[i].Computers = Edited, Outdated, devices(others(r, all))
		}
	}
	return files, nil
}
