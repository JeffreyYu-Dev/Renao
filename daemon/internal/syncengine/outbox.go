package syncengine

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"path"

	"daemon/internal/chunks"
)

// chunkBytes is how long a chunk is in the table: its name, and 4 bytes for its size.
const chunkBytes = 36

// openUpload is an upload that isn't finished.
type openUpload struct {
	id    string
	large bool
	files []openFile
}

type openFile struct {
	sentFile
	serverFile, basedOn string
	chunks              []chunks.Chunk
}

// executor is a database or a transaction.
type executor interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// rows returns the files of the folder for which condition is true, in order.
func (x index) rows(ctx context.Context, condition string, args ...any) ([]row, error) {
	return x.rowsIn(ctx, x.db, condition, args...)
}

func (x index) rowsIn(ctx context.Context, db executor, condition string, args ...any) ([]row, error) {
	found, err := db.QueryContext(ctx, `
		SELECT id, dir, name, size, modified_ns, inode, executable, change, moved_from, sending,
			server_file, server_version, server_executable, content_id, waiting, retry_at
		FROM files WHERE folder_id = ? AND `+condition, append([]any{x.folder}, args...)...)
	if err != nil {
		return nil, err
	}
	defer found.Close()
	var rows []row
	for found.Next() {
		var (
			r         row
			dir, name string
			id        []byte
		)
		if err := found.Scan(&r.ID, &dir, &name, &r.Stat.Size, &r.Stat.ModifiedNS, &r.Stat.Inode, &r.Stat.Executable, &r.Change,
			&r.MovedFrom, &r.Sending, &r.ServerFile, &r.ServerVersion, &r.ServerExecutable, &id, &r.Waiting, &r.RetryAt); err != nil {
			return nil, err
		}
		r.Path = path.Join(dir, name)
		copy(r.ContentID[:], id)
		rows = append(rows, r)
	}
	return rows, found.Err()
}

// row returns the file with this id, if it's still there.
func (x index) row(ctx context.Context, db executor, id int64) (r row, there bool, err error) {
	rows, err := x.rowsIn(ctx, db, `id = ?`, id)
	if err != nil || len(rows) == 0 {
		return row{}, false, err
	}
	return rows[0], true, nil
}

// setRow saves what the server has of a file, and how it's going. Where the file is and what
// it looks like is up to the looks.
func (x index) setRow(ctx context.Context, db executor, r row) error {
	_, err := db.ExecContext(ctx, `
		UPDATE files SET change = ?, moved_from = ?, sending = ?, server_file = ?, server_version = ?, server_executable = ?,
			content_id = ?, waiting = ?, retry_at = ? WHERE id = ? AND folder_id = ?`,
		r.Change, r.MovedFrom, r.Sending, r.ServerFile, r.ServerVersion, r.ServerExecutable, r.ContentID[:], r.Waiting, r.RetryAt,
		r.ID, x.folder)
	return err
}

func (x index) removeRow(ctx context.Context, db executor, id int64) error {
	_, err := db.ExecContext(ctx, `DELETE FROM files WHERE id = ? AND folder_id = ?`, id, x.folder)
	return err
}

// atOnce does all of do or nothing.
func (x index) atOnce(ctx context.Context, do func(tx *sql.Tx) error) error {
	tx, err := x.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := do(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// openUploads returns the ids of the uploads that aren't finished.
func (x index) openUploads(ctx context.Context) (ids []string, err error) {
	rows, err := x.db.QueryContext(ctx, `SELECT id FROM uploads WHERE folder_id = ? ORDER BY rowid`, x.folder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (x index) saveUpload(ctx context.Context, tx *sql.Tx, u openUpload) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO uploads (id, folder_id, large) VALUES (?, ?, ?)`, u.id, x.folder, u.large); err != nil {
		return err
	}
	for i, f := range u.files {
		packed := make([]byte, 0, len(f.chunks)*chunkBytes)
		for _, chunk := range f.chunks {
			packed = append(packed, chunk.Name[:]...)
			packed = binary.BigEndian.AppendUint32(packed, uint32(chunk.Size))
		}
		stat := f.File.Stat
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO upload_files (upload_id, position, file_id, path, size, modified_ns, inode, executable, server_file, based_on, content_id, chunks)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, u.id, i, f.File.ID, f.File.Path, stat.Size, stat.ModifiedNS, stat.Inode, stat.Executable,
			f.serverFile, f.basedOn, f.ContentID[:], packed); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE files SET sending = 1, waiting = '', retry_at = 0 WHERE id = ?`, f.File.ID); err != nil {
			return err
		}
	}
	return nil
}

// readUpload returns an upload, or one without files if there's none.
func (x index) readUpload(ctx context.Context, id string) (openUpload, error) {
	u := openUpload{id: id}
	err := x.db.QueryRowContext(ctx, `SELECT large FROM uploads WHERE id = ? AND folder_id = ?`, id, x.folder).Scan(&u.large)
	if errors.Is(err, sql.ErrNoRows) {
		return u, nil
	}
	if err != nil {
		return u, err
	}
	rows, err := x.db.QueryContext(ctx, `
		SELECT file_id, path, size, modified_ns, inode, executable, server_file, based_on, content_id, chunks
		FROM upload_files WHERE upload_id = ? ORDER BY position`, id)
	if err != nil {
		return u, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			f                 openFile
			contentID, packed []byte
		)
		stat := &f.File.Stat
		if err := rows.Scan(&f.File.ID, &f.File.Path, &stat.Size, &stat.ModifiedNS, &stat.Inode, &stat.Executable, &f.serverFile, &f.basedOn,
			&contentID, &packed); err != nil {
			return u, err
		}
		if len(packed)%chunkBytes != 0 {
			return u, fmt.Errorf("the chunks of upload %s are damaged", id)
		}
		copy(f.ContentID[:], contentID)
		f.chunks = make([]chunks.Chunk, 0, len(packed)/chunkBytes)
		for ; len(packed) > 0; packed = packed[chunkBytes:] {
			f.chunks = append(f.chunks, chunks.Chunk{Name: chunks.Name(packed[:32]), Size: int(binary.BigEndian.Uint32(packed[32:]))})
		}
		u.files = append(u.files, f)
	}
	return u, rows.Err()
}

func (x index) renameUpload(ctx context.Context, from, to string) error {
	_, err := x.db.ExecContext(ctx, `UPDATE uploads SET id = ? WHERE id = ?`, to, from)
	return err
}

func (x index) removeUpload(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM uploads WHERE id = ?`, id)
	return err
}
