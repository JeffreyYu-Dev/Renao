package files

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"uuid"

	"github.com/jackc/pgx/v5"
)

// Result is what became of a change.
type Result string

const (
	Committed Result = "committed"
	Outdated  Result = "outdated"   // the file was changed by somebody else first
	NameTaken Result = "name_taken" // another file has that name
	Branched  Result = "branched"   // the file was changed by somebody else first, so it's on a side branch
	Gone      Result = "gone"       // the file was deleted so long ago that only its id is left
)

// Outcome is the answer to a change. If it's Outdated, NameTaken or Gone, nothing changed. Then it has no ids, but
// for a new file whose exact path is taken: FileID and Change say by which one.
type Outcome struct {
	Result    Result    `json:"result"`
	FileID    uuid.UUID `json:"file_id"`
	VersionID uuid.UUID `json:"version_id"` // the newest, on its side branch if it's Branched. An old one if somebody joins with that
	Number    int       `json:"number"`     // of that version
	Change    int64     `json:"change"`     // the library's number when the file last changed. 0 in old answers
	Branch    uuid.UUID `json:"branch"`     // the side branch, if it's Branched
}

// Author is who changes something, and where.
type Author struct {
	User   uuid.UUID
	Device string
}

// Finished is the answer to Finish: either chunks that are still missing, or what became
// of each file.
type Finished struct {
	Missing []int     `json:"missing"`
	Files   []Outcome `json:"files"`
}

// fileRow is a file with its newest version. If it's gone for good, there's no such version anymore.
type fileRow struct {
	id, version uuid.UUID
	number      int
	change      int64
	path        string
	key         []byte
	contents
	deleted bool
}

const selectFile = `
	SELECT files.id, version_id, coalesce(number, 0), last_change, coalesce(path, ''), path_key, content_id, coalesce(executable, false),
		deleted_at IS NOT NULL
	FROM files LEFT JOIN versions ON versions.id = version_id `

func (f *fileRow) fields() []any {
	return []any{&f.id, &f.version, &f.number, &f.change, &f.path, &f.key, &f.contents.id, &f.executable, &f.deleted}
}

// gone says whether a file was deleted so long ago that only its id is left.
func (f *fileRow) gone() bool { return f.path == "" }

func (f *fileRow) outcome() Outcome {
	return Outcome{Result: Committed, FileID: f.id, VersionID: f.version, Number: f.number, Change: f.change}
}

// Finish makes a new version of each file in an upload, all at once. A second call gets
// the same answer.
func (s *Service) Finish(ctx context.Context, by Author, upload uuid.UUID) (Finished, error) {
	var finished Finished
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		library, err := find(ctx, tx, by.User, upload)
		if err != nil {
			return err
		}
		if err := lock(ctx, tx, by.User, library); err != nil {
			return err
		}
		var request, result []byte
		// It may have run out while this waited for the lock.
		if err := tx.QueryRow(ctx, `SELECT request, result FROM uploads WHERE id = $1`, upload).Scan(&request, &result); err != nil {
			return orNotFound(err)
		}
		if result != nil {
			return json.Unmarshal(result, &finished)
		}
		missing, err := missingFrom(ctx, tx, upload)
		if err != nil || len(missing) > 0 {
			finished.Missing = missing
			return err
		}
		var files []NewVersion
		if err := json.Unmarshal(request, &files); err != nil {
			return err
		}
		for _, file := range files {
			outcome, err := commit(ctx, tx, by, library, upload, file)
			if err != nil {
				return err
			}
			finished.Files = append(finished.Files, outcome)
		}
		if result, err = json.Marshal(finished); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE uploads SET result = $2 WHERE id = $1`, upload, result); err != nil {
			return err
		}
		if slices.ContainsFunc(finished.Files, func(o Outcome) bool { return o.Result != Committed && o.Result != Branched }) {
			return nil // the upload keeps the chunks of refused edits, until it runs out
		}
		_, err = tx.Exec(ctx, `DELETE FROM upload_chunks WHERE upload_id = $1`, upload)
		return err
	})
	return finished, wrap("finish an upload", err)
}

// commit makes one new version. If somebody else was first, that's on a side branch, or there's none. The
// library has to be locked.
func commit(ctx context.Context, tx pgx.Tx, by Author, library, upload uuid.UUID, file NewVersion) (Outcome, error) {
	var old fileRow
	isNew := file.FileID == uuid.Nil()
	var err error
	if isNew {
		err = tx.QueryRow(ctx, selectFile+`WHERE library_id = $1 AND path_key = $2 AND deleted_at IS NULL`,
			library, pathKey(file.Path)).Scan(old.fields()...)
	} else {
		err = tx.QueryRow(ctx, selectFile+`WHERE library_id = $1 AND files.id = $2`, library, file.FileID).Scan(old.fields()...)
	}
	found := !errors.Is(err, pgx.ErrNoRows)
	switch {
	case err != nil && found:
		return Outcome{}, err
	case found && isNew:
		return joins(ctx, tx, &old, file)
	case found && old.gone():
		return Outcome{Result: Gone}, nil
	case found && old.deleted:
		return bringBack(ctx, tx, by, library, upload, &old, file)
	case found:
		return edit(ctx, tx, by, library, upload, &old, file)
	case !isNew:
		return Outcome{Result: Outdated}, nil // it was never in this library
	}
	next := fileRow{id: uuid.New()}
	if _, err := tx.Exec(ctx, `INSERT INTO files (id, library_id, path, path_key, last_change) VALUES ($1, $2, $3, $4, 0)`,
		next.id, library, file.Path, pathKey(file.Path)); err != nil {
		return Outcome{}, err
	}
	return next.advance(ctx, tx, by, library, upload, file)
}

// joins answers for a new file whose name one has here. If that's the same file from another computer, or was
// once, nothing has to be made.
func joins(ctx context.Context, tx pgx.Tx, old *fileRow, file NewVersion) (Outcome, error) {
	if !samePath(old.path, file.Path) {
		return Outcome{Result: NameTaken}, nil
	}
	if old.same(file.contents()) {
		return old.outcome(), nil
	}
	branches, err := branchesOf(ctx, tx, old.id)
	if err != nil {
		return Outcome{}, err
	}
	if o, known, err := old.has(ctx, tx, branches[old.id], file.contents()); known || err != nil {
		return o, err
	}
	return Outcome{Result: NameTaken, FileID: old.id, Change: old.change}, nil
}

// has returns the answer for somebody who doesn't know any version of the file, but has these contents: the
// side branch that ends with them, or the version that had them.
func (f *fileRow) has(ctx context.Context, tx pgx.Tx, branches []sideBranch, c contents) (o Outcome, known bool, err error) {
	if at := slices.IndexFunc(branches, func(b sideBranch) bool { return b.same(c) }); at >= 0 {
		return branches[at].branched(f), true, nil
	}
	return f.earlier(ctx, tx, c)
}

// bringBack is for an edit of a file that was deleted. The edit wins.
func bringBack(ctx context.Context, tx pgx.Tx, by Author, library, upload uuid.UUID, old *fileRow, file NewVersion) (Outcome, error) {
	same := old.same(file.contents())
	if !same && old.version != file.BasedOn {
		return Outcome{Result: Outdated}, nil
	}
	if ok, err := old.undelete(ctx, tx, library); err != nil || !ok {
		return Outcome{Result: NameTaken}, err
	}
	if same {
		err := old.touch(ctx, tx, library)
		return old.outcome(), err
	}
	return old.advance(ctx, tx, by, library, upload, file)
}

// undelete brings a deleted file back, unless another one has its name by now.
func (f *fileRow) undelete(ctx context.Context, tx pgx.Tx, library uuid.UUID) (ok bool, err error) {
	done, err := tx.Exec(ctx, `
		UPDATE files SET deleted_at = NULL WHERE id = $1
			AND NOT EXISTS (SELECT 1 FROM files WHERE library_id = $2 AND path_key = $3 AND deleted_at IS NULL)`, f.id, library, f.key)
	if err != nil || done.RowsAffected() == 0 {
		return false, err
	}
	f.deleted = false
	return true, nil
}

// edit is for a file that's there.
func edit(ctx context.Context, tx pgx.Tx, by Author, library, upload uuid.UUID, old *fileRow, file NewVersion) (Outcome, error) {
	all, err := branchesOf(ctx, tx, old.id)
	if err != nil {
		return Outcome{}, err
	}
	branches, now := all[old.id], file.contents()
	on := slices.IndexFunc(branches, func(b sideBranch) bool { return b.version == file.BasedOn })
	switch {
	case old.same(now) && on < 0:
		return old.outcome(), nil
	case old.same(now): // so there's nothing left to settle
		err := errors.Join(endBranch(ctx, tx, branches[on]), old.touch(ctx, tx, library))
		return old.outcome(), err
	case on >= 0 && branches[on].same(now):
		return branches[on].branched(old), nil
	case on >= 0:
		b := branches[on]
		if err := replaced(ctx, tx, b.version); err != nil {
			return Outcome{}, err
		}
		if b.version, b.number, err = (newVersion{file: old.id, parent: b.version, by: by}).upload(ctx, tx, upload, file); err != nil {
			return Outcome{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE side_branches SET version_id = $2 WHERE id = $1`, b.id, b.version); err != nil {
			return Outcome{}, err
		}
		err := old.touch(ctx, tx, library)
		return b.branched(old), err
	}

	based, known, err := old.knows(ctx, tx, file.BasedOn)
	if err != nil {
		return Outcome{}, err
	}
	if known && old.same(based) {
		for _, b := range branches {
			if b.same(now) { // both sides agree now
				if err := endBranch(ctx, tx, b); err != nil {
					return Outcome{}, err
				}
			}
		}
		return old.advance(ctx, tx, by, library, upload, file)
	}
	if !file.Side {
		return Outcome{Result: Outdated}, nil
	}
	if at := slices.IndexFunc(branches, func(b sideBranch) bool { return b.same(now) }); at >= 0 {
		return branches[at].branched(old), nil
	}
	if file.BasedOn == uuid.Nil() {
		if o, known, err := old.earlier(ctx, tx, now); known || err != nil {
			return o, err
		}
	}
	next := newVersion{file: old.id, by: by}
	if known {
		next.parent = file.BasedOn
	}
	b := sideBranch{id: uuid.New()}
	if b.version, b.number, err = next.upload(ctx, tx, upload, file); err != nil {
		return Outcome{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO side_branches (id, file_id, version_id, device_name) VALUES ($1, $2, $3, $4)`,
		b.id, old.id, b.version, by.Device); err != nil {
		return Outcome{}, err
	}
	err = old.touch(ctx, tx, library)
	return b.branched(old), err
}

// advance makes an upload the newest version on the main line.
func (f *fileRow) advance(ctx context.Context, tx pgx.Tx, by Author, library, upload uuid.UUID, file NewVersion) (Outcome, error) {
	next, number, err := newVersion{file: f.id, parent: f.version, by: by}.upload(ctx, tx, upload, file)
	if err != nil {
		return Outcome{}, err
	}
	err = f.follow(ctx, tx, library, next, number)
	return f.outcome(), err
}

// follow puts a new version at the end of the main line.
func (f *fileRow) follow(ctx context.Context, tx pgx.Tx, library, next uuid.UUID, number int) error {
	if err := replaced(ctx, tx, f.version); err != nil {
		return err
	}
	f.version, f.number = next, number
	if _, err := tx.Exec(ctx, `UPDATE files SET version_id = $2 WHERE id = $1`, f.id, next); err != nil {
		return err
	}
	return f.touch(ctx, tx, library)
}

// count takes the library's next n change numbers, and returns the last of them. Whoever
// watches the library is told once the transaction is done.
func count(ctx context.Context, tx pgx.Tx, library uuid.UUID, n int) (last int64, err error) {
	err = tx.QueryRow(ctx, `UPDATE libraries SET last_change = last_change + $2 WHERE id = $1 RETURNING last_change`, library, n).Scan(&last)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `SELECT pg_notify('`+newsChannel+`', $1)`, library.String()+" "+strconv.FormatInt(last, 10))
	return last, err
}
