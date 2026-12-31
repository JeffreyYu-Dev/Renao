// Package folders keeps the list of folders that sync on this computer.
package folders

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"daemon/internal/syncengine"
)

// Folder is one that somebody chose.
type Folder struct {
	ID     int64
	Path   string
	Marker string // see syncengine.MakeMarker. Empty if it couldn't be made yet
}

// Status is the folders as they are now.
type Status struct {
	Folders []Folder
	// Chosen is true once somebody has set the folders, even if to none.
	Chosen bool
}

// Paths returns where the folders are.
func (s Status) Paths() []string {
	paths := make([]string, len(s.Folders))
	for i, folder := range s.Folders {
		paths[i] = folder.Path
	}
	return paths
}

// Roots returns the folders to watch: all of them, except those inside another.
func (s Status) Roots() []Folder {
	var roots []Folder
	for _, folder := range s.Folders {
		inside := func(other Folder) bool {
			rel, err := filepath.Rel(other.Path, folder.Path)
			return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
		}
		if !slices.ContainsFunc(s.Folders, inside) {
			roots = append(roots, folder)
		}
	}
	return roots
}

// at returns the folder at path, or a new one.
func (s Status) at(path string) Folder {
	for _, folder := range s.Folders {
		if folder.Path == path {
			return folder
		}
	}
	return Folder{Path: path}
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
		var next []Folder
		for _, path := range first {
			next = append(next, status.at(path))
		}
		status.Folders = next
	}
	for i, folder := range status.Folders {
		if folder.Marker != "" {
			continue
		}
		if status.Folders[i].Marker, err = syncengine.MakeMarker(folder.Path); err != nil {
			slog.Warn("can't sync this folder. Once it's there, remove it and choose it again", "folder", folder.Path, "err", err)
		}
	}
	if status, err = save(db, status); err != nil {
		return nil, fmt.Errorf("save the folders: %w", err)
	}
	return &Folders{db: db, status: status, changed: make(chan struct{})}, nil
}

func load(ctx context.Context, db *sql.DB) (Status, error) {
	var status Status
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM settings WHERE name = 'folders_chosen')`).Scan(&status.Chosen)
	if err != nil {
		return Status{}, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id, path, marker FROM folders ORDER BY position`)
	if err != nil {
		return Status{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var folder Folder
		if err := rows.Scan(&folder.ID, &folder.Path, &folder.Marker); err != nil {
			return Status{}, err
		}
		status.Folders = append(status.Folders, folder)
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
	next := Status{Chosen: true}
	for _, path := range paths {
		path = filepath.Clean(path)
		if slices.Contains(next.Paths(), path) {
			continue
		}
		folder := current.at(path)
		if folder.ID == 0 {
			if err := f.Check(path); err != nil {
				return err
			}
			marker, err := syncengine.MakeMarker(path)
			if err != nil {
				return &CantOpenError{Path: path, Err: err}
			}
			folder.Marker = marker
		}
		next.Folders = append(next.Folders, folder)
	}
	next, err := save(f.db, next)
	if err != nil {
		return fmt.Errorf("save the folders: %w", err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = next
	close(f.changed)
	f.changed = make(chan struct{})
	return nil
}

// save replaces the list, and returns it with the ids. A folder that stays keeps its
// id, so that what is known about the files in it can refer to that.
func save(db *sql.DB, status Status) (Status, error) {
	tx, err := db.Begin()
	if err != nil {
		return Status{}, err
	}
	defer tx.Rollback()
	// Positions start at 0, so those that are still -1 afterwards are gone.
	if _, err := tx.Exec(`UPDATE folders SET position = -1`); err != nil {
		return Status{}, err
	}
	saved := Status{Chosen: status.Chosen}
	for i, folder := range status.Folders {
		if err := tx.QueryRow(`
			INSERT INTO folders (path, position, marker) VALUES (?, ?, ?)
			ON CONFLICT (path) DO UPDATE SET position = excluded.position, marker = excluded.marker
			RETURNING id`, folder.Path, i, folder.Marker).Scan(&folder.ID); err != nil {
			return Status{}, err
		}
		saved.Folders = append(saved.Folders, folder)
	}
	if _, err := tx.Exec(`DELETE FROM folders WHERE position = -1`); err != nil {
		return Status{}, err
	}
	if status.Chosen {
		if _, err := tx.Exec(`INSERT INTO settings (name, value) VALUES ('folders_chosen', 1) ON CONFLICT DO NOTHING`); err != nil {
			return Status{}, err
		}
	}
	return saved, tx.Commit()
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
