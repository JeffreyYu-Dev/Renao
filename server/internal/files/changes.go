package files

import (
	"context"
	"errors"
	"slices"
	"uuid"

	"github.com/jackc/pgx/v5"
)

// Change moves or deletes a file.
type Change struct {
	FileID  uuid.UUID `json:"file_id"`
	BasedOn uuid.UUID `json:"based_on"` // the version it was made from
	Path    string    `json:"path"`     // where it is now. Empty if it's deleted
	Deleted bool      `json:"deleted"`
	Branch  uuid.UUID `json:"branch"` // the side branch that a deleted file was on, or none
}

func validChanges(changes []Change) bool {
	if len(changes) == 0 || len(changes) > maxChanges {
		return false
	}
	seen := make(map[uuid.UUID]bool, len(changes))
	for _, change := range changes {
		if change.FileID == uuid.Nil() || change.BasedOn == uuid.Nil() || seen[change.FileID] {
			return false
		}
		if change.Deleted != (change.Path == "") || !change.Deleted && !validPath(change.Path) {
			return false
		}
		seen[change.FileID] = true
	}
	return true
}

// Apply moves and deletes files, all at once, and answers for each. It's safe to try again.
// Deletes come first, so that their names are free. A move doesn't care about edits made
// elsewhere, but a delete does: if there are side branches, the oldest one takes the place of
// what's deleted. Deleting a file that's on a side branch only gives up that one.
func (s *Service) Apply(ctx context.Context, by Author, library uuid.UUID, changes []Change) ([]Outcome, error) {
	if !validChanges(changes) {
		return nil, ErrInvalid
	}
	var outcomes []Outcome
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := lock(ctx, tx, by.User, library); err != nil {
			return err
		}
		ids := make([]uuid.UUID, len(changes))
		for i, change := range changes {
			ids[i] = change.FileID
		}
		files, err := filesByID(ctx, tx, library, ids)
		if err != nil {
			return err
		}
		branches, err := branchesOf(ctx, tx, ids...)
		if err != nil {
			return err
		}
		outcomes = make([]Outcome, len(changes))
		var deletes, moves []move
		for i, change := range changes {
			file := files[change.FileID]
			switch {
			case file == nil, !change.Deleted && file.deleted:
				outcomes[i].Result = Outdated
				continue
			case change.Deleted && !file.deleted:
				gone, result, err := file.giveUp(ctx, tx, library, change, branches[file.id])
				if err != nil {
					return err
				}
				if result != Committed {
					outcomes[i].Result = result
					continue
				}
				if gone {
					deletes = append(deletes, move{file: file.id, nth: i})
				}
			case !change.Deleted && file.path != change.Path:
				moves = append(moves, move{file: file.id, nth: i, path: change.Path, key: pathKey(change.Path)})
			}
			outcomes[i] = file.outcome()
		}
		last, err := deleteAll(ctx, tx, library, deletes)
		if err != nil {
			return err
		}
		number(outcomes, deletes, last)
		moved, refused, last, err := moveAll(ctx, tx, library, moves)
		number(outcomes, moved, last)
		for _, one := range refused {
			outcomes[one.nth] = Outcome{Result: NameTaken}
		}
		return err
	})
	if err != nil {
		return nil, wrap("move and delete files", err)
	}
	return outcomes, nil
}

// giveUp works out what a delete does to a file that's there. gone says whether to delete it.
func (f *fileRow) giveUp(ctx context.Context, tx pgx.Tx, library uuid.UUID, change Change, branches []sideBranch) (gone bool, result Result, err error) {
	based, known, err := f.knows(ctx, tx, change.BasedOn)
	if err != nil {
		return false, "", err
	}
	if known && f.same(based) {
		if len(branches) == 0 {
			return true, Committed, nil
		}
		// An edit is worth more than a delete.
		oldest := branches[0]
		return false, Outdated, errors.Join(f.merge(ctx, tx, oldest.author, oldest, oldest.version), f.touch(ctx, tx, library))
	}
	if change.Branch == uuid.Nil() {
		return false, Outdated, nil
	}
	at := slices.IndexFunc(branches, func(b sideBranch) bool { return b.id == change.Branch })
	if at < 0 {
		return false, Committed, nil // it's settled already
	}
	if branches[at].version == change.BasedOn {
		if err := endBranch(ctx, tx, branches[at]); err != nil {
			return false, "", err
		}
	}
	return false, Committed, f.touch(ctx, tx, library) // so that the device hears of the main line
}

// number puts the change numbers of files in their answers. The last one has last.
func number(outcomes []Outcome, changed []move, last int64) {
	for i, one := range changed {
		outcomes[one.nth].Change = last - int64(len(changed)-1-i)
	}
}

func filesByID(ctx context.Context, tx pgx.Tx, library uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]*fileRow, error) {
	rows, err := tx.Query(ctx, selectFile+`WHERE library_id = $1 AND files.id = ANY ($2)`, library, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	files := make(map[uuid.UUID]*fileRow, len(ids))
	for rows.Next() {
		file := &fileRow{}
		if err := rows.Scan(file.fields()...); err != nil {
			return nil, err
		}
		files[file.id] = file
	}
	return files, rows.Err()
}

// deleteAll deletes files in order, and returns the last one's change number.
func deleteAll(ctx context.Context, tx pgx.Tx, library uuid.UUID, deletes []move) (last int64, err error) {
	if len(deletes) == 0 {
		return 0, nil
	}
	files := make([]uuid.UUID, len(deletes))
	for i, one := range deletes {
		files[i] = one.file
	}
	if last, err = count(ctx, tx, library, len(files)); err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `
		UPDATE files SET deleted_at = now(), last_change = $1 + nth
		FROM unnest($2::uuid[]) WITH ORDINALITY AS gone (id, nth) WHERE files.id = gone.id`, last-int64(len(files)), files)
	return last, err
}

// move is a file that gets another path, or none if it's deleted.
type move struct {
	file uuid.UUID
	nth  int // among the changes
	path string
	key  []byte
}

// moveAll moves files, also if they take each other's names, and returns those that moved,
// in order, those that can't, and the last one's change number.
func moveAll(ctx context.Context, tx pgx.Tx, library uuid.UUID, moves []move) (moved, refused []move, last int64, err error) {
	if len(moves) == 0 {
		return nil, nil, 0, nil
	}
	keys := make([][]byte, len(moves))
	for i, one := range moves {
		keys[i] = one.key
	}
	rows, err := tx.Query(ctx, `SELECT path_key, id FROM files WHERE library_id = $1 AND path_key = ANY ($2) AND deleted_at IS NULL`,
		library, keys)
	if err != nil {
		return nil, nil, 0, err
	}
	holders := map[string]uuid.UUID{}
	var key []byte
	var holder uuid.UUID
	if _, err := pgx.ForEachRow(rows, []any{&key, &holder}, func() error {
		holders[string(key)] = holder
		return nil
	}); err != nil {
		return nil, nil, 0, err
	}

	moves, refused = possible(moves, holders)
	if len(moves) == 0 {
		return nil, refused, 0, nil
	}
	if last, err = count(ctx, tx, library, len(moves)); err != nil {
		return nil, nil, 0, err
	}
	var (
		files []uuid.UUID
		paths []string
	)
	keys = nil
	for _, one := range moves {
		files, paths, keys = append(files, one.file), append(paths, one.path), append(keys, one.key)
	}
	// First they all let go of their names, because one may take another's.
	if _, err := tx.Exec(ctx, `UPDATE files SET path_key = NULL WHERE id = ANY ($1)`, files); err != nil {
		return nil, nil, 0, err
	}
	_, err = tx.Exec(ctx, `
		UPDATE files SET path = moved.path, path_key = moved.key, last_change = $1 + nth
		FROM unnest($2::uuid[], $3::text[], $4::bytea[]) WITH ORDINALITY AS moved (id, path, key, nth)
		WHERE files.id = moved.id`, last-int64(len(moves)), files, paths, keys)
	return moves, refused, last, err
}

// possible splits moves into those that work and those that don't. holders are the files
// that have the names that are wanted. A name is free if its holder moves away. If that
// one is refused, it isn't, so it looks again until nothing changes.
func possible(moves []move, holders map[string]uuid.UUID) (fine, refused []move) {
	fine = moves
	for {
		moving, taken := map[uuid.UUID]bool{}, map[string]bool{}
		for _, one := range fine {
			moving[one.file] = true
		}
		var next []move
		for _, one := range fine {
			holder, held := holders[string(one.key)]
			if taken[string(one.key)] || held && !moving[holder] {
				refused = append(refused, one)
				continue
			}
			taken[string(one.key)] = true
			next = append(next, one)
		}
		if len(next) == len(fine) {
			return fine, refused
		}
		fine = next
	}
}
