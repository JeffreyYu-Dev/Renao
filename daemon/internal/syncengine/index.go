package syncengine

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"strings"
)

// index is the table with the files of one folder.
type index struct {
	db     *sql.DB
	folder int64
}

const selectFiles = `
	SELECT id, dir, name, size, modified_ns, inode, executable, change, moved_from
	FROM files WHERE folder_id = ? `

// in returns the files directly in dir.
func (x index) in(ctx context.Context, dir string) ([]File, error) {
	return x.query(ctx, selectFiles+`AND dir = ?`, x.folder, dir)
}

// file returns the one with this id.
func (x index) file(ctx context.Context, id int64) (File, error) {
	files, err := x.query(ctx, selectFiles+`AND id = ?`, x.folder, id)
	if err == nil && len(files) == 0 {
		err = sql.ErrNoRows
	}
	if err != nil {
		return File{}, err
	}
	return files[0], nil
}

// added returns the added files that look like this. That's the same file under
// another name.
func (x index) added(ctx context.Context, stat Stat) ([]File, error) {
	return x.query(ctx, selectFiles+`AND change = 'added'
		AND inode = ? AND size = ? AND modified_ns = ? AND executable = ? ORDER BY id`,
		x.folder, stat.Inode, stat.Size, stat.ModifiedNS, stat.Executable)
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
func (x index) changed(ctx context.Context, after File, limit int) ([]File, error) {
	dir, name := split(after.Path)
	return x.query(ctx, selectFiles+`AND change <> 'none' AND (dir, name) > (?, ?) ORDER BY dir, name LIMIT ?`,
		x.folder, dir, name, limit)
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
			&f.Change, &f.MovedFrom); err != nil {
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
			moved_from = excluded.moved_from`)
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
