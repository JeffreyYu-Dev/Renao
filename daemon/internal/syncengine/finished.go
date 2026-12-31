package syncengine

import (
	"context"
	"database/sql"
	"time"
)

// keepFinished is how many files are remembered that were uploaded or downloaded, in all folders.
const keepFinished = 1000

const (
	selectSynced   = `SELECT coalesce(max(at), 0) FROM finished WHERE folder_id = ?`
	deleteFinished = `DELETE FROM finished WHERE id <= ?`
)

// Finished is a file that was uploaded or downloaded.
type Finished struct {
	Folder   string // the full path
	Path     string // inside it
	Size     int64
	Download bool
	At       time.Time
}

// finished remembers that a file arrived.
func (x index) finished(ctx context.Context, tx *sql.Tx, path string, size int64, download bool) error {
	var id int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO finished (folder_id, path, size, download, at) VALUES (?, ?, ?, ?, ?) RETURNING id`,
		x.folder, path, size, download, time.Now().Unix()).Scan(&id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, deleteFinished, id-keepFinished)
	return err
}

// syncedAt returns when a file last arrived, in seconds, or 0.
func (x index) syncedAt(ctx context.Context) (at int64, err error) {
	err = x.db.QueryRowContext(ctx, selectSynced, x.folder).Scan(&at)
	return at, err
}

// Finished returns the last files that were uploaded or downloaded since then, the newest first. There
// are never more than 1,000.
func (g *Group) Finished(ctx context.Context, since time.Time) ([]Finished, error) {
	states, _ := g.current()
	folders := map[int64]string{}
	for _, state := range states {
		folders[state.Folder.ID] = state.Folder.Path
	}
	rows, err := g.db.QueryContext(ctx, `SELECT folder_id, path, size, download, at FROM finished WHERE at >= ? ORDER BY id DESC`, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Finished
	for rows.Next() {
		var (
			f          Finished
			folder, at int64
			there      bool
		)
		if err := rows.Scan(&folder, &f.Path, &f.Size, &f.Download, &at); err != nil {
			return nil, err
		}
		if f.Folder, there = folders[folder]; there { // it may be somebody else's
			f.At = time.Unix(at, 0)
			list = append(list, f)
		}
	}
	return list, rows.Err()
}
