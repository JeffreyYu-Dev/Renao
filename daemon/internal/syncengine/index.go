package syncengine

import (
	"context"
	"database/sql"
	"path"
	"slices"
)

// index is the table with the files of one folder.
type index struct {
	db     *sql.DB
	folder int64
}

const selectFiles = `
	SELECT id, dir, name, size, modified_ns, inode, executable, change, moved_from
	FROM files WHERE folder_id = ? `

func (x index) all(ctx context.Context) ([]File, error) {
	return x.query(ctx, selectFiles, x.folder)
}

// in returns the files directly in dirs and anywhere below deep, each once.
func (x index) in(ctx context.Context, dirs, deep []string) ([]File, error) {
	var files []File
	seen := map[int64]bool{}
	add := func(query string, args ...any) error {
		found, err := x.query(ctx, query, args...)
		for _, f := range found {
			if !seen[f.ID] {
				seen[f.ID] = true
				files = append(files, f)
			}
		}
		return err
	}
	for _, dir := range deep {
		if dir == "" {
			return x.all(ctx)
		}
		// 0 comes right after /, so between them is everything that starts with dir/.
		if err := add(selectFiles+`AND dir > ? AND dir < ?`, x.folder, dir+"/", dir+"0"); err != nil {
			return nil, err
		}
	}
	for _, dir := range slices.Concat(dirs, deep) {
		if err := add(selectFiles+`AND dir = ?`, x.folder, dir); err != nil {
			return nil, err
		}
	}
	return files, nil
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
