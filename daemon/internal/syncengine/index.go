package syncengine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"strings"
)

// index is the table with the files of one folder.
type index struct {
	db     *sql.DB
	folder int64
}

const (
	selectFiles = `
		SELECT id, dir, name, size, modified_ns, inode, executable, change, moved_from, sending
		FROM files WHERE folder_id = ? `

	// The + keeps SQLite from going through all files of the folder.
	selectByID = `
		SELECT id, dir, name, size, modified_ns, inode, executable, change, moved_from, sending
		FROM files WHERE +folder_id = ? AND id IN (SELECT value FROM json_each(?)) ORDER BY id`

	// Cross joins, so that it starts with the ids and not with all added files.
	selectTwins = `
		SELECT f.id, twin.id, twin.dir, twin.name
		FROM json_each(?) AS ids CROSS JOIN files AS f ON f.id = ids.value CROSS JOIN files AS twin
			ON twin.change = 'added' AND NOT twin.sending AND twin.folder_id = f.folder_id AND twin.inode = f.inode AND twin.id <> f.id
			AND twin.size = f.size AND twin.modified_ns = f.modified_ns AND twin.executable = f.executable
		WHERE f.folder_id = ? ORDER BY twin.id`
)

// in returns the files directly in dir.
func (x index) in(ctx context.Context, dir string) ([]File, error) {
	return x.query(ctx, selectFiles+`AND dir = ?`, x.folder, dir)
}

// files returns those with these ids.
func (x index) files(ctx context.Context, ids []int64) ([]File, error) {
	return x.query(ctx, selectByID, x.folder, list(ids))
}

// twins returns, for each of these ids, the added files that look the same. That's the
// same file under another name.
func (x index) twins(ctx context.Context, ids []int64) (map[int64][]File, error) {
	rows, err := x.db.QueryContext(ctx, selectTwins, list(ids), x.folder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	twins := map[int64][]File{}
	for rows.Next() {
		var (
			id        int64
			twin      File
			dir, name string
		)
		if err := rows.Scan(&id, &twin.ID, &dir, &name); err != nil {
			return nil, err
		}
		twin.Path = path.Join(dir, name)
		twins[id] = append(twins[id], twin)
	}
	return twins, rows.Err()
}

// list returns ids as json_each reads them.
func list(ids []int64) string {
	if len(ids) == 0 {
		return "[]" // null would be read as one id, which is like no other
	}
	text, _ := json.Marshal(ids) // numbers always work
	return string(text)
}

// folders returns the names of the folders in dir that have files, some of them twice.
func (x index) folders(ctx context.Context, dir string) ([]string, error) {
	from, to := below(dir)
	inside := ""
	if dir != "" {
		inside = dir + "/"
	}
	var names []string
	for {
		// This jumps from folder to folder, and doesn't read all files.
		var next string
		err := x.db.QueryRowContext(ctx, `SELECT dir FROM files WHERE folder_id = ? AND dir >= ? AND dir < ? ORDER BY dir LIMIT 1`,
			x.folder, from, to).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			return names, nil
		}
		if err != nil {
			return nil, err
		}
		name, _, deeper := strings.Cut(next[len(inside):], "/")
		names = append(names, name)
		if from = next + "\x00"; deeper {
			_, from = below(inside + name)
		}
	}
}

// present returns the ids of the files anywhere in dir that aren't deleted.
func (x index) present(ctx context.Context, dir string) (ids []int64, err error) {
	from, to := below(dir)
	rows, err := x.db.QueryContext(ctx, `
		SELECT id FROM files WHERE folder_id = ?1 AND dir = ?2 AND change <> 'deleted'
		UNION ALL
		SELECT id FROM files WHERE folder_id = ?1 AND dir >= ?3 AND dir < ?4 AND change <> 'deleted'`,
		x.folder, dir, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// below returns the range of all folders in dir, at any depth: from <= x < to.
func below(dir string) (from, to string) {
	if dir == "" {
		return "\x01", "\xff" // no folder's name is outside that
	}
	return dir + "/", dir + "0" // 0 comes right after /
}

// changed returns up to limit files with a change, in order, after one.
func (x index) changed(ctx context.Context, after File, limit int) ([]Unsent, error) {
	dir, name := split(after.Path)
	rows, err := x.rows(ctx, `change <> 'none' AND (dir, name) > (?, ?) ORDER BY dir, name LIMIT ?`, dir, name, limit)
	files := make([]Unsent, len(rows))
	for i, r := range rows {
		files[i] = Unsent{File: r.File, Waiting: r.Waiting}
	}
	return files, err
}

// count returns how many files have a change.
func (x index) count(ctx context.Context) (n int, err error) {
	err = x.db.QueryRowContext(ctx, `SELECT count(*) FROM files WHERE folder_id = ? AND change <> 'none'`, x.folder).Scan(&n)
	return n, err
}

func (x index) query(ctx context.Context, query string, args ...any) ([]File, error) {
	rows, err := x.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var files []File
	for rows.Next() {
		var (
			f         File
			dir, name string
		)
		if err := rows.Scan(&f.ID, &dir, &name, &f.Stat.Size, &f.Stat.ModifiedNS, &f.Stat.Inode, &f.Stat.Executable,
			&f.Change, &f.MovedFrom, &f.Sending); err != nil {
			return nil, err
		}
		f.Path = path.Join(dir, name)
		files = append(files, f)
	}
	return files, rows.Err()
}

// apply does all of the update or nothing.
func (x index) apply(ctx context.Context, u update) error {
	if len(u.save) == 0 && len(u.remove) == 0 {
		return nil
	}
	tx, err := x.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// First, because a file may take the place of one that goes.
	for _, id := range u.remove {
		if _, err := tx.ExecContext(ctx, `DELETE FROM files WHERE id = ?`, id); err != nil {
			return err
		}
	}
	save, err := tx.PrepareContext(ctx, `
		INSERT INTO files (id, folder_id, dir, name, size, modified_ns, inode, executable, change, moved_from)
		VALUES (nullif(?, 0), ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET
			dir = excluded.dir, name = excluded.name, size = excluded.size, modified_ns = excluded.modified_ns,
			inode = excluded.inode, executable = excluded.executable, change = excluded.change,
			moved_from = excluded.moved_from, waiting = '', retry_at = 0,
			-- A new file is only an edit of the server's for as long as it has its path.
			server_file = CASE WHEN server_version = '' AND NOT sending AND (dir, name) <> (excluded.dir, excluded.name)
				THEN '' ELSE server_file END`)
	if err != nil {
		return err
	}
	defer save.Close()
	for _, f := range u.save {
		dir, name := split(f.Path)
		if _, err := save.ExecContext(ctx, f.ID, x.folder, dir, name, f.Stat.Size, f.Stat.ModifiedNS, f.Stat.Inode,
			f.Stat.Executable, f.Change, f.MovedFrom); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func split(p string) (dir, name string) {
	if p == "" {
		return "", ""
	}
	return parent(p), path.Base(p)
}
