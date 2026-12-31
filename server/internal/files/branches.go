package files

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
)

// Branch is an edit of a file that was made without knowing about a newer one. It's beside the
// main line until somebody settles it.
type Branch struct {
	ID        uuid.UUID `json:"id"`
	VersionID uuid.UUID `json:"version_id"` // the newest on it
	Device    string    `json:"device"`     // where it was made
}

// contents is what makes two versions the same.
type contents struct {
	id         []byte
	executable bool
}

func (c contents) same(other contents) bool {
	return c.executable == other.executable && bytes.Equal(c.id, other.id)
}

// sideBranch is one with its newest version.
type sideBranch struct {
	id     uuid.UUID
	author Author
	contents
	version uuid.UUID
	number  int
}

// branched is the answer for a file that's on this side branch.
func (b *sideBranch) branched(file *fileRow) Outcome {
	return Outcome{Result: Branched, FileID: file.id, VersionID: b.version, Number: b.number, Change: file.change, Branch: b.id}
}

// branchesOf returns the side branches of each of these files, the oldest first. The library has to be locked.
func branchesOf(ctx context.Context, tx pgx.Tx, files ...uuid.UUID) (map[uuid.UUID][]sideBranch, error) {
	rows, err := tx.Query(ctx, `
		SELECT b.file_id, b.id, v.user_id, b.device_name, v.content_id, v.executable, v.id, v.number
		FROM side_branches b JOIN versions v ON v.id = b.version_id
		WHERE b.file_id = ANY ($1) ORDER BY b.created_at, b.id`, files)
	if err != nil {
		return nil, err
	}
	branches := map[uuid.UUID][]sideBranch{}
	var file uuid.UUID
	var b sideBranch
	_, err = pgx.ForEachRow(rows, []any{&file, &b.id, &b.author.User, &b.author.Device, &b.contents.id, &b.executable, &b.version, &b.number}, func() error {
		one := b
		one.contents.id = slices.Clone(b.contents.id)
		branches[file] = append(branches[file], one)
		return nil
	})
	return branches, err
}

// endBranch ends a side branch. Its versions stay.
func endBranch(ctx context.Context, tx pgx.Tx, b sideBranch) error {
	if _, err := tx.Exec(ctx, `DELETE FROM side_branches WHERE id = $1`, b.id); err != nil {
		return err
	}
	return replaced(ctx, tx, b.version)
}

// replaced notes that there's a newer version than this one, or that nobody needs it anymore.
func replaced(ctx context.Context, tx pgx.Tx, version uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE versions SET replaced_at = now() WHERE id = $1`, version)
	return err
}

// touch gives a file the library's next change number.
func (f *fileRow) touch(ctx context.Context, tx pgx.Tx, library uuid.UUID) (err error) {
	if f.change, err = count(ctx, tx, library, 1); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE files SET last_change = $2 WHERE id = $1`, f.id, f.change)
	return err
}

// knows returns what's in one of the file's versions. ok is false if it has no such version, or not anymore.
func (f *fileRow) knows(ctx context.Context, tx pgx.Tx, version uuid.UUID) (c contents, ok bool, err error) {
	if version == f.version {
		return f.contents, true, nil
	}
	err = tx.QueryRow(ctx, `SELECT content_id, executable FROM versions WHERE id = $1 AND file_id = $2`, version, f.id).Scan(&c.id, &c.executable)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	return c, err == nil, err
}

// earlier returns the file's latest version with these contents, as an answer, if it ever had one.
func (f *fileRow) earlier(ctx context.Context, tx pgx.Tx, c contents) (o Outcome, ok bool, err error) {
	o = Outcome{Result: Committed, FileID: f.id, Change: f.change}
	err = tx.QueryRow(ctx, `
		SELECT id, number FROM versions WHERE file_id = $1 AND content_id = $2 AND executable = $3 ORDER BY number DESC LIMIT 1`,
		f.id, c.id, c.executable).Scan(&o.VersionID, &o.Number)
	if errors.Is(err, pgx.ErrNoRows) {
		return Outcome{}, false, nil
	}
	return o, err == nil, err
}

// newVersion is one that's about to be made. Its number is the file's next.
type newVersion struct {
	file           uuid.UUID
	parent, merged uuid.UUID // or none
	by             Author
}

func orNone(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil() {
		return nil
	}
	return &id
}

const nextNumber = `(SELECT coalesce(max(number), 0) + 1 FROM versions WHERE file_id = $2)`

// upload makes the version from an upload.
func (v newVersion) upload(ctx context.Context, tx pgx.Tx, upload uuid.UUID, file NewVersion) (id uuid.UUID, number int, err error) {
	id = uuid.New()
	if err := tx.QueryRow(ctx, `
		INSERT INTO versions (id, file_id, size, content_id, modified_at, executable, user_id, device_name, number, parent_id, merged_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, `+nextNumber+`, $9, $10) RETURNING number`,
		id, v.file, file.Size, file.ContentID, time.Unix(0, file.ModifiedNS), file.Executable,
		v.by.User, v.by.Device, orNone(v.parent), orNone(v.merged)).Scan(&number); err != nil {
		return id, 0, err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO version_chunks (version_id, position, library_id, chunk)
		SELECT $1, wanted.nth - 1, library_id, chunk
		FROM unnest($3::integer[]) WITH ORDINALITY AS wanted (position, nth)
		JOIN upload_chunks ON upload_id = $2 AND upload_chunks.position = wanted.position`, id, upload, file.Chunks)
	return id, number, err
}

// copy makes the version with the contents of another one. No chunk is sent for that.
func (v newVersion) copy(ctx context.Context, tx pgx.Tx, from uuid.UUID) (id uuid.UUID, number int, err error) {
	id = uuid.New()
	if err := tx.QueryRow(ctx, `
		INSERT INTO versions (id, file_id, size, content_id, modified_at, executable, user_id, device_name, number, parent_id, merged_id)
		SELECT $1, $2, size, content_id, modified_at, executable, $4, $5, `+nextNumber+`, $6, $7 FROM versions WHERE id = $3 RETURNING number`,
		id, v.file, from, v.by.User, v.by.Device, orNone(v.parent), orNone(v.merged)).Scan(&number); err != nil {
		return id, 0, err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO version_chunks (version_id, position, library_id, chunk)
		SELECT $1, position, library_id, chunk FROM version_chunks WHERE version_id = $2`, id, from)
	return id, number, err
}

// merge ends a side branch with a new version on the main line that has the contents of keep.
func (f *fileRow) merge(ctx context.Context, tx pgx.Tx, by Author, b sideBranch, keep uuid.UUID) error {
	next, number, err := newVersion{file: f.id, parent: f.version, merged: b.version, by: by}.copy(ctx, tx, keep)
	if err != nil {
		return err
	}
	if err := errors.Join(replaced(ctx, tx, f.version), endBranch(ctx, tx, b)); err != nil {
		return err
	}
	f.version, f.number = next, number
	_, err = tx.Exec(ctx, `UPDATE files SET version_id = $2 WHERE id = $1`, f.id, next)
	return err
}
