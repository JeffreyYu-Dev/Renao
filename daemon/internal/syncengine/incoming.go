package syncengine

import (
	"context"
	"database/sql"
	"fmt"
	"path"
	"time"
)

const (
	selectIncoming = `
		SELECT id, server_file, version, change, dir, name, size, modified_ns, executable, content_id, deleted, waiting, retry_at, behind,
			doing, put_size, put_modified_ns, put_inode, put_executable, put_version, put_path, put_content_id, put_version_executable
		FROM incoming WHERE folder_id = ? AND `

	// Conditions for rows.
	isAt       = `dir = ? AND name = ?`
	isOnServer = `server_file <> '' AND server_file = ?`

	selectDoing = `doing <> '' ORDER BY id`

	// What waits for something here to happen, and not for time to pass.
	waitsForUs = `waiting <> '' AND waiting IN ('queued', 'outdated', 'name_taken')`

	letGo         = `UPDATE incoming SET waiting = '', retry_at = 0, behind = 0 WHERE folder_id = ? AND `
	releaseFile   = letGo + `server_file = ? AND ` + waitsForUs
	releaseBehind = letGo + `behind <> 0 AND behind = ? AND ` + waitsForUs
	releaseEach   = letGo + waitsForUs
	// What isn't behind a file, and so may have waited for an answer.
	releaseUnknown = letGo + `waiting <> '' AND waiting = 'queued' AND behind = 0 AND retry_at = 0`
	releaseDue     = letGo + `waiting <> '' AND retry_at > 0 AND retry_at <= ?`

	selectNewsDeleted = `waiting = '' AND deleted = 1 ORDER BY id LIMIT ?`
	// About files that are here, or were.
	selectNewsKnown = `waiting = '' AND deleted = 0 AND id > ? AND EXISTS (
		SELECT 1 FROM files WHERE files.folder_id = incoming.folder_id AND files.server_file <> '' AND files.server_file = incoming.server_file
	) ORDER BY id LIMIT ?`
	selectNewsRetryAt = `SELECT coalesce(min(retry_at), 0) FROM incoming WHERE folder_id = ? AND waiting <> '' AND retry_at > 0`

	selectNewsReady = `SELECT count(*), coalesce(sum(size), 0) FROM incoming WHERE folder_id = ? AND waiting = '' AND deleted = 0`
	selectNewsStuck = `SELECT count(*) FROM incoming WHERE folder_id = ? AND ` + isStuck
	isStuck         = `waiting <> '' AND waiting IN ('name_taken', 'no_room', 'unwritable', 'failing')`

	// A file here that couldn't have its name on the server, once the one that has it there
	// goes to another place.
	freeName = `UPDATE files SET waiting = '', retry_at = 0 WHERE +folder_id = ? AND waiting = 'name_taken' AND id IN (
		SELECT behind FROM incoming WHERE folder_id = ? AND server_file = ? AND change < ? AND behind <> 0 AND (? OR dir <> ? OR name <> ?))`
)

// toDownload is the condition for the news about files of this lane. As with toUpload, the
// size is in it because of the index. So is the +, or SQLite would take the other one.
func (l *lane) toDownload() string {
	which := fmt.Sprintf("deleted = 0 AND size <= %d", l.limit)
	if l.large {
		which = fmt.Sprintf("+deleted = 0 AND size > %d", l.limit)
	}
	return `waiting = '' AND ` + which + ` AND id > ? ORDER BY id LIMIT ?`
}

// incoming returns the news for which condition is true.
func (x index) incoming(ctx context.Context, db executor, condition string, args ...any) ([]incoming, error) {
	found, err := db.QueryContext(ctx, selectIncoming+condition, append([]any{x.folder}, args...)...)
	if err != nil {
		return nil, err
	}
	defer found.Close()
	var list []incoming
	for found.Next() {
		var (
			in              incoming
			dir, name       string
			id, putID       []byte
			r, put, putStat = &in.Remote, &in.Put, &in.Put.Stat
		)
		if err := found.Scan(&in.ID, &r.FileID, &r.VersionID, &r.Change, &dir, &name, &r.Size, &r.ModifiedNS, &r.Executable, &id, &r.Deleted,
			&in.Waiting, &in.RetryAt, &in.Behind, &in.Doing, &putStat.Size, &putStat.ModifiedNS, &putStat.Inode, &putStat.Executable,
			&put.Version, &put.Path, &putID, &put.Executable); err != nil {
			return nil, err
		}
		in.Path = path.Join(dir, name)
		copy(in.ContentID[:], id)
		copy(put.ContentID[:], putID)
		list = append(list, in)
	}
	return list, found.Err()
}

// heard returns the library's last change that this folder has heard of.
func (x index) heard(ctx context.Context) (change int64, err error) {
	err = x.db.QueryRowContext(ctx, `SELECT heard FROM folders WHERE id = ?`, x.folder).Scan(&change)
	return change, err
}

// hear saves what the server said, and how far that goes. answered has, for some files, the
// change that the server answered with since it was asked for list. What's older than that is
// left out, and so is what this computer has already.
func (x index) hear(ctx context.Context, list []Remote, answered map[string]int64) error {
	if len(list) == 0 {
		return nil
	}
	return x.atOnce(ctx, func(tx *sql.Tx) error {
		last := int64(0)
		for _, r := range list {
			last = max(last, r.Change)
			if r.Change < answered[r.FileID] {
				continue
			}
			if err := x.setEdits(ctx, tx, r); err != nil {
				return err
			}
			dir, name := split(r.Path)
			if _, err := tx.ExecContext(ctx, freeName, x.folder, x.folder, r.FileID, r.Change, r.Deleted, dir, name); err != nil {
				return err
			}
			mine, err := x.first(ctx, tx, isOnServer, r.FileID)
			if err != nil {
				return err
			}
			forget := mine == nil && isClutter(name)
			if do, _, _ := decide(incoming{Remote: r}, mine, nil); do == toForget && !forget {
				maybe := false
				if mine == nil {
					if maybe, err = x.mayBeOurs(ctx, tx); err != nil {
						return err
					}
				}
				forget = !maybe
			}
			if forget {
				err = x.outdate(ctx, tx, r.FileID, r.Change+1)
			} else {
				err = x.keep(ctx, tx, r)
			}
			if err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE folders SET heard = max(heard, ?) WHERE id = ?`, last, x.folder)
		return err
	})
}

// first returns the row for which condition is true, or nil.
func (x index) first(ctx context.Context, db executor, condition string, args ...any) (*row, error) {
	rows, err := x.rowsIn(ctx, db, condition+` LIMIT 1`, args...)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// keep saves news, unless there's newer news about the same file.
func (x index) keep(ctx context.Context, tx *sql.Tx, r Remote) error {
	dir, name := split(r.Path)
	_, err := tx.ExecContext(ctx, `
		INSERT INTO incoming (folder_id, server_file, version, change, dir, name, size, modified_ns, executable, content_id, deleted)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (folder_id, server_file) DO UPDATE SET
			version = excluded.version, change = excluded.change, dir = excluded.dir, name = excluded.name, size = excluded.size,
			modified_ns = excluded.modified_ns, executable = excluded.executable, content_id = excluded.content_id,
			deleted = excluded.deleted, waiting = '', retry_at = 0, behind = 0
			WHERE excluded.change > change`,
		x.folder, r.FileID, r.VersionID, r.Change, dir, name, r.Size, r.ModifiedNS, r.Executable, r.ContentID[:], r.Deleted)
	return err
}

// outdate forgets news about a file from before change, because newer news is still to come.
func (x index) outdate(ctx context.Context, tx *sql.Tx, serverFile string, change int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM incoming WHERE folder_id = ? AND server_file = ? AND change < ? AND doing = ''`,
		x.folder, serverFile, change)
	return err
}

// note saves what's about to be done on disk, or that it's done if what is empty.
func (x index) note(ctx context.Context, db executor, id int64, what doing, put putting) error {
	_, err := db.ExecContext(ctx, `
		UPDATE incoming SET doing = ?, put_size = ?, put_modified_ns = ?, put_inode = ?, put_executable = ?, put_version = ?, put_path = ?,
			put_content_id = ?, put_version_executable = ? WHERE id = ? AND folder_id = ?`,
		what, put.Stat.Size, put.Stat.ModifiedNS, put.Stat.Inode, put.Stat.Executable, put.Version, put.Path, put.ContentID[:], put.Executable, id, x.folder)
	return err
}

// done is for news after something was done on disk. now is the file's row, if it has one.
// Without anything left to do, the news goes.
func (x index) done(ctx context.Context, tx *sql.Tx, id int64, now *row) error {
	list, err := x.incoming(ctx, tx, `id = ?`, id)
	if err != nil || len(list) == 0 {
		return err
	}
	if do, _, _ := decide(list[0], now, nil); do == toForget {
		_, err = tx.ExecContext(ctx, `DELETE FROM incoming WHERE id = ?`, id)
		return err
	}
	if err := x.note(ctx, tx, id, "", putting{}); err != nil {
		return err
	}
	return x.hold(ctx, tx, id, "", 0, 0)
}

// placeRow saves a whole row, also where the file is and what it looks like. Without an ID
// it's a new one.
func (x index) placeRow(ctx context.Context, tx *sql.Tx, r row) (row, error) {
	dir, name := split(r.Path)
	var err error
	if r.ID == 0 {
		err = tx.QueryRowContext(ctx, `
			INSERT INTO files (folder_id, dir, name, size, modified_ns, inode, executable, change) VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			x.folder, dir, name, r.Stat.Size, r.Stat.ModifiedNS, r.Stat.Inode, r.Stat.Executable, r.Change).Scan(&r.ID)
	} else {
		_, err = tx.ExecContext(ctx, `
			UPDATE files SET dir = ?, name = ?, size = ?, modified_ns = ?, inode = ?, executable = ? WHERE id = ? AND folder_id = ?`,
			dir, name, r.Stat.Size, r.Stat.ModifiedNS, r.Stat.Inode, r.Stat.Executable, r.ID, x.folder)
	}
	if err != nil {
		return r, err
	}
	return r, x.setRow(ctx, tx, r)
}

// hold lets news wait. behind is the row that's in its way, or 0.
func (x index) hold(ctx context.Context, db executor, id int64, why Reason, behind, retry int64) error {
	_, err := db.ExecContext(ctx, `UPDATE incoming SET waiting = ?, behind = ?, retry_at = ? WHERE id = ? AND folder_id = ?`,
		why, behind, retry, id, x.folder)
	return err
}

// release lets the news go on that waited for this file on the server, or for this row.
func (x index) release(ctx context.Context, tx *sql.Tx, serverFile string, id int64) error {
	if _, err := tx.ExecContext(ctx, releaseFile, x.folder, serverFile); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, releaseBehind, x.folder, id)
	return err
}

// releaseUnknown lets the news go on that waited until it was clear whose files it's about.
func (x index) releaseUnknown(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, releaseUnknown, x.folder)
	return err
}

// releaseAll lets all news go on that waited for something here.
func (x index) releaseAll(ctx context.Context) error {
	_, err := x.db.ExecContext(ctx, releaseEach, x.folder)
	return err
}

// releaseDue lets the news go on that waited long enough.
func (x index) releaseDue(ctx context.Context, now time.Time) (any bool, err error) {
	result, err := x.db.ExecContext(ctx, releaseDue, x.folder, now.Unix())
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

// newsRetryAt returns when news is next worth another try, in seconds, or 0.
func (x index) newsRetryAt(ctx context.Context) (at int64, err error) {
	err = x.db.QueryRowContext(ctx, selectNewsRetryAt, x.folder).Scan(&at)
	return at, err
}

// countNews adds to a state what isn't here yet.
func (e *engine) countNews(ctx context.Context, s *State) error {
	x := e.index
	if err := x.db.QueryRowContext(ctx, selectNewsReady, x.folder).Scan(&s.ToDownload, &s.ToDownloadBytes); err != nil {
		return err
	}
	for d := range e.underWay {
		s.ToDownloadBytes -= d.arrived.Load()
	}
	s.ToDownloadBytes = max(s.ToDownloadBytes, 0)
	return x.db.QueryRowContext(ctx, selectNewsStuck, x.folder).Scan(&s.NotDownloaded)
}

// stuck returns up to limit files that can't be downloaded for now, after the one with this ID.
func (x index) stuck(ctx context.Context, after File, limit int) ([]Unsent, error) {
	news, err := x.incoming(ctx, x.db, isStuck+` AND id > ? ORDER BY id LIMIT ?`, after.ID, limit)
	files := make([]Unsent, len(news))
	for i, in := range news {
		files[i] = Unsent{File: File{ID: in.ID, Path: in.Path, Change: Download}, Waiting: in.Waiting}
	}
	return files, err
}

// hear asks the server what's new, and says whether there may be more.
func (e *engine) hear(ctx context.Context, server Server, library string) (more bool, err error) {
	e.table.Lock()
	after, err := e.index.heard(ctx)
	if err == nil {
		e.answered = map[string]int64{}
	}
	e.table.Unlock()
	if err != nil {
		return false, err
	}
	list, err := server.ChangesAfter(ctx, library, after)
	e.table.Lock()
	defer e.table.Unlock()
	answered := e.answered
	e.answered = nil
	if err != nil {
		return false, err
	}
	e.stale = e.stale || len(list) > 0
	return len(list) == maxListed, e.index.hear(ctx, list, answered)
}

// answer notes that the server answered about the file in now. What was heard before that is old,
// and other news may have waited for it.
func (e *engine) answer(ctx context.Context, tx *sql.Tx, now row, o Outcome) error {
	if o.FileID != "" {
		if err := e.index.outdate(ctx, tx, o.FileID, o.Change); err != nil {
			return err
		}
		if e.answered != nil {
			e.answered[o.FileID] = max(e.answered[o.FileID], o.Change)
		}
	}
	if o.FileID != now.ServerFile {
		if err := e.index.release(ctx, tx, o.FileID, now.ID); err != nil {
			return err
		}
	}
	return e.index.release(ctx, tx, now.ServerFile, now.ID)
}
