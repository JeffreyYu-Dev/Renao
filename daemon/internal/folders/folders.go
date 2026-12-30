// Package folders keeps the list of folders that sync on this computer.
package folders

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Status is the folders as they are now.
type Status struct {
	Paths []string
	// Chosen is true once somebody has set the folders, even if to none.
	Chosen bool
}

// Roots returns the folders to watch: all of them, except those inside another.
func (s Status) Roots() []string {
	var roots []string
	for _, path := range s.Paths {
		inside := func(other string) bool {
			rel, err := filepath.Rel(other, path)
			return err == nil && other != path && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
		}
		if !slices.ContainsFunc(s.Paths, inside) {
			roots = append(roots, path)
		}
	}
	return roots
}

// CantOpenError means the daemon can't open a folder.
type CantOpenError struct {
	Path string
	Err  error
}

func (e *CantOpenError) Error() string { return fmt.Sprintf("open folder %s: %v", e.Path, e.Err) }
func (e *CantOpenError) Unwrap() error { return e.Err }

// Folders keeps the list in the database, and tells everyone who watches. It is
// safe for concurrent use.
type Folders struct {
	db *sql.DB

	// setting is held during Set. It can take long, because the system may ask
	// the person whether the daemon is allowed in.
	setting sync.Mutex

	mu      sync.Mutex
	status  Status
	changed chan struct{} // closed and replaced at every change
}

// Open reads the list from db. Until somebody sets it, the list is first.
func Open(ctx context.Context, db *sql.DB, first ...string) (*Folders, error) {
	status, err := load(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("read the folders: %w", err)
	}
	if !status.Chosen {
		status.Paths = first
	}
	return &Folders{db: db, status: status, changed: make(chan struct{})}, nil
}

func load(ctx context.Context, db *sql.DB) (Status, error) {
	var status Status
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM settings WHERE name = 'folders_chosen')`).Scan(&status.Chosen)
	if err != nil {
		return Status{}, err
	}
	rows, err := db.QueryContext(ctx, `SELECT path FROM folders ORDER BY position`)
	if err != nil {
		return Status{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return Status{}, err
		}
		status.Paths = append(status.Paths, path)
	}
	return status, rows.Err()
}

// Check returns a *CantOpenError if the daemon can't open the folder at path.
func (f *Folders) Check(path string) error {
	if err := check(path); err != nil {
		return &CantOpenError{Path: path, Err: err}
	}
	return nil
}

func check(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("not a full path")
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	// Reading fails for files. The system may also only refuse here.
	if _, err := dir.ReadDir(1); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// Set replaces the list. It returns a *CantOpenError, and changes nothing, if a
// new folder can't be opened. Those already in the list may be away for now, such
// as on a drive that isn't connected.
func (f *Folders) Set(paths []string) error {
	f.setting.Lock()
	defer f.setting.Unlock()
	current, _ := f.current()
	next := Status{Paths: []string{}, Chosen: true}
	for _, path := range paths {
		path = filepath.Clean(path)
		if slices.Contains(next.Paths, path) {
			continue
		}
		if !slices.Contains(current.Paths, path) {
			if err := f.Check(path); err != nil {
				return err
			}
		}
		next.Paths = append(next.Paths, path)
	}
	if err := save(f.db, next.Paths); err != nil {
		return fmt.Errorf("save the folders: %w", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = next
	close(f.changed)
	f.changed = make(chan struct{})
	return nil
}

// save replaces the list. A folder that stays keeps its id, so that what is known
// about the files in it can refer to that.
func save(db *sql.DB, paths []string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Positions start at 0, so those that are still -1 afterwards are gone.
	if _, err := tx.Exec(`UPDATE folders SET position = -1`); err != nil {
		return err
	}
	for i, path := range paths {
		if _, err := tx.Exec(`
			INSERT INTO folders (path, position) VALUES (?, ?)
			ON CONFLICT (path) DO UPDATE SET position = excluded.position`, path, i); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM folders WHERE position = -1`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO settings (name, value) VALUES ('folders_chosen', 1) ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	return tx.Commit()
}

// Watch sends the folders, and sends them again whenever they change. A slow
// reader misses what happened in between, but always gets the latest. The channel
// closes when ctx ends.
func (f *Folders) Watch(ctx context.Context) <-chan Status {
	statuses := make(chan Status)
	go func() {
		defer close(statuses)
		for {
			status, changed := f.current()
			select {
			case <-ctx.Done():
				return
			case <-changed:
				continue
			case statuses <- status:
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
			}
		}
	}()
	return statuses
}

// current returns the folders, and a channel that closes when they change.
func (f *Folders) current() (Status, <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status, f.changed
}
