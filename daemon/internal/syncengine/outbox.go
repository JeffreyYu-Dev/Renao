package syncengine

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"time"

	"daemon/internal/chunks"
)

// chunkBytes is how long a chunk is in the table: its name, and 4 bytes for its size.
const chunkBytes = 36

// openUpload is an upload that isn't finished.
type openUpload struct {
	id    string
	large bool
	asked bool // the server was asked to finish it, and may have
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

const selectRows = `
	SELECT id, dir, name, size, modified_ns, inode, executable, change, moved_from, sending,
		server_file, server_version, branch, ` + isOpen + `, server_executable, content_id, asked, waiting, retry_at, kept
	FROM files WHERE folder_id = ? AND `

// rows returns the files of the folder for which condition is true, in order.
func (x index) rows(ctx context.Context, condition string, args ...any) ([]row, error) {
	return x.rowsIn(ctx, x.db, condition, args...)
}

func (x index) rowsIn(ctx context.Context, db executor, condition string, args ...any) ([]row, error) {
	found, err := db.QueryContext(ctx, selectRows+condition, append([]any{x.folder}, args...)...)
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
			&r.MovedFrom, &r.Sending, &r.ServerFile, &r.ServerVersion, &r.Branch, &r.Open, &r.ServerExecutable, &id, &r.Asked, &r.Waiting, &r.RetryAt, &r.Kept); err != nil {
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

// isKnownAs says whether another file of the folder than id is this one on the server.
func (x index) isKnownAs(ctx context.Context, tx *sql.Tx, serverFile string, id int64) (known bool, err error) {
	err = tx.QueryRowContext(ctx, selectKnownAs, x.folder, serverFile, id).Scan(&known)
	return known, err
}

// setRow saves what the server has of a file, and how it's going. Where the file is and what
// it looks like is up to the looks.
func (x index) setRow(ctx context.Context, db executor, r row) error {
	_, err := db.ExecContext(ctx, `
		UPDATE files SET change = ?, moved_from = ?, sending = ?, server_file = ?, server_version = ?, branch = ?, server_executable = ?,
			content_id = ?, asked = ?, waiting = ?, retry_at = ?, kept = ? WHERE id = ? AND folder_id = ?`,
		r.Change, r.MovedFrom, r.Sending, r.ServerFile, r.ServerVersion, r.Branch, r.ServerExecutable, r.ContentID[:], r.Asked, r.Waiting, r.RetryAt, r.Kept,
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

const (
	// isReady is true for what isn't being sent and doesn't wait, or not any longer.
	isReady = `NOT sending AND (waiting = '' OR retry_at > 0 AND retry_at <= ?)`

	// It begins as its index does, or SQLite wouldn't use that.
	selectToChange = `(change = 'deleted' OR moved_from <> '' OR asked <> '') AND server_file <> '' AND ` + isReady + ` ORDER BY id LIMIT ?`
	selectToUpload = `change <> 'none' AND size %s %d AND change IN ('added', 'edited') AND moved_from = '' AND asked = '' AND ` + isReady + `
		AND id NOT IN (SELECT value FROM json_each(?)) ORDER BY dir, name LIMIT ?`

	selectKnownAs = `SELECT EXISTS (SELECT 1 FROM files WHERE folder_id = ? AND server_file <> '' AND server_file = ? AND id <> ?)`

	selectToUploadBytes = `SELECT coalesce(sum(size), 0) FROM files
		WHERE folder_id = ? AND change <> 'none' AND change IN ('added', 'edited') AND waiting = ''`

	selectRetryAt = `SELECT coalesce(min(retry_at), 0) FROM files WHERE folder_id = ? AND waiting <> '' AND retry_at > 0`
	selectWaiting = `SELECT waiting, count(*) FROM files WHERE folder_id = ? AND waiting <> '' GROUP BY waiting`
)

// toChange returns what has to be moved or deleted on the server, up to limit files.
func (x index) toChange(ctx context.Context, now time.Time, limit int) ([]row, error) {
	return x.rows(ctx, selectToChange, now.Unix(), limit)
}

// ask notes that the server is about to be asked to move or delete these files.
func (x index) ask(ctx context.Context, rows []row) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	// It may have deleted a file that's here again, so that's worth more than a move.
	_, err := x.db.ExecContext(ctx, `
		UPDATE files SET waiting = '', retry_at = 0,
			asked = CASE WHEN change = 'deleted' OR asked = 'deleted' THEN 'deleted' ELSE 'moved' END
		WHERE +folder_id = ? AND id IN (SELECT value FROM json_each(?))`, x.folder, list(ids))
	return err
}

// toUpload is the condition for the files of this lane. The size is in it, and not an
// argument, or SQLite wouldn't use the index for large files.
func (l *lane) toUpload() string {
	compare := "<="
	if l.large {
		compare = ">"
	}
	return fmt.Sprintf(selectToUpload, compare, l.limit)
}

// toUpload returns the files that go into one upload: a large one, or as many small ones
// as fit in a batch. except has ids.
func (x index) toUpload(ctx context.Context, now time.Time, l *lane, except map[int64]bool) ([]row, error) {
	limit := batchFiles
	if l.large {
		limit = 1
	}
	rows, err := x.rows(ctx, l.toUpload(), now.Unix(), list(slices.Collect(maps.Keys(except))), limit)
	if err != nil {
		return nil, err
	}
	var size int64
	for i, r := range rows {
		if size += r.Stat.Size; i > 0 && size > batchBytes {
			return rows[:i], nil
		}
	}
	return rows, nil
}

// retryAt returns when a file is next worth another try, in seconds, or 0.
func (x index) retryAt(ctx context.Context) (at int64, err error) {
	err = x.db.QueryRowContext(ctx, selectRetryAt, x.folder).Scan(&at)
	return at, err
}

// waiting returns how many files wait, by reason.
func (x index) waiting(ctx context.Context) (map[Reason]int, error) {
	rows, err := x.db.QueryContext(ctx, selectWaiting, x.folder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[Reason]int{}
	for rows.Next() {
		var why Reason
		var n int
		if err := rows.Scan(&why, &n); err != nil {
			return nil, err
		}
		counts[why] = n
	}
	return counts, rows.Err()
}

// forgetNameTaken lets files try again that couldn't have their names.
func (x index) forgetNameTaken(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `UPDATE files SET waiting = '', retry_at = 0 WHERE folder_id = ? AND waiting <> '' AND waiting = 'name_taken'`, x.folder)
	return err
}

// openUploads returns the ids of the uploads that aren't finished, of large files or of
// small ones.
func (x index) openUploads(ctx context.Context, large bool) (ids []string, err error) {
	rows, err := x.db.QueryContext(ctx, `SELECT id FROM uploads WHERE folder_id = ? AND large = ? ORDER BY rowid`, x.folder, large)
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
	err := x.db.QueryRowContext(ctx, `SELECT large, asked FROM uploads WHERE id = ? AND folder_id = ?`, id, x.folder).Scan(&u.large, &u.asked)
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

// setAsked notes whether the server was asked to finish an upload, and hasn't answered.
func (x index) setAsked(ctx context.Context, db executor, id string, asked bool) error {
	_, err := db.ExecContext(ctx, `UPDATE uploads SET asked = ? WHERE id = ?`, asked, id)
	return err
}

// mayBeOurs says whether a file on the server that nobody here knows may be one from here, because
// the answer to its upload isn't here yet.
func (x index) mayBeOurs(ctx context.Context, tx *sql.Tx) (maybe bool, err error) {
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM uploads WHERE folder_id = ? AND asked
			AND EXISTS (SELECT 1 FROM upload_files WHERE upload_id = uploads.id AND server_file = ''))`, x.folder).Scan(&maybe)
	return maybe, err
}

func (x index) removeUpload(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM uploads WHERE id = ?`, id)
	return err
}
