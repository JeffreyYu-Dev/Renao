// Package folders keeps the list of folders that sync on this computer, for each
// person who signs in.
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
	"unicode"
	"uuid"

	"daemon/internal/syncengine"
)

// Folder is one that somebody chose.
type Folder struct {
	ID     int64
	Path   string
	Marker string // see syncengine.MakeMarker. Empty if it couldn't be made yet
	// Library is the id of the folder's library. It's empty without a marker, and in a
	// folder that has always synced as part of another.
	Library string
	// OnServer is true once the server has that library.
	OnServer bool
}

// Name returns what to call the folder's library. It's always one that the server
// accepts.
func (f Folder) Name() string {
	name := strings.ToValidUTF8(filepath.Base(f.Path), "\uFFFD")
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, name))
	if name == "" || name == string(filepath.Separator) {
		return "Files"
	}
	return name
}

// Status is the folders of whoever is signed in.
type Status struct {
	User    string // empty if that's nobody. Then there are no folders
	Folders []Folder
	// Chosen is true once they have set their folders, even if to none.
	Chosen bool
}

// ErrNobody means that nobody is signed in, so there's no list to change.
var ErrNobody = errors.New("nobody is signed in")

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
		if !slices.ContainsFunc(s.Folders, func(other Folder) bool { return inside(other.Path, folder.Path) }) {
			roots = append(roots, folder)
		}
	}
	return roots
}

// inside returns whether path is somewhere in outer. It isn't inside itself.
func inside(outer, path string) bool {
	rel, err := filepath.Rel(outer, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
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
	db    *sql.DB
	base  string   // where Connect makes folders
	first []string // what syncs until somebody chooses

	// setting is held during every change. That can take long, because the system may
	// ask the person whether the daemon is allowed in.
	setting sync.Mutex

	mu      sync.Mutex
	status  Status
	changed chan struct{} // closed and replaced at every change
}

// Open reads the list from db, for whoever was signed in last. Until somebody sets
// theirs, it's first. Connect makes folders in base.
func Open(ctx context.Context, db *sql.DB, base string, first ...string) (*Folders, error) {
	f := &Folders{db: db, base: base, first: first, changed: make(chan struct{})}
	var user string
	err := db.QueryRowContext(ctx, `SELECT value FROM settings WHERE name = 'user'`).Scan(&user)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("read who was signed in: %w", err)
	}
	return f, f.SetUser(user)
}

// SetUser changes whose folders these are. An empty id is nobody, and then nothing
// syncs. If it fails, nothing syncs either.
func (f *Folders) SetUser(id string) error {
	f.setting.Lock()
	defer f.setting.Unlock()
	if current, _ := f.current(); current.User == id {
		return nil
	}
	status, err := f.switchTo(id)
	if err != nil {
		f.change(Status{})
		return err
	}
	f.change(status)
	return nil
}

func (f *Folders) switchTo(user string) (Status, error) {
	if err := remember(f.db, user); err != nil {
		return Status{}, fmt.Errorf("save who is signed in: %w", err)
	}
	if user == "" {
		return Status{}, nil
	}
	status, err := load(f.db, user)
	if err != nil {
		return Status{}, fmt.Errorf("read the folders: %w", err)
	}
	if !status.Chosen {
		var next []Folder
		for _, path := range f.first {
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
	if status, err = save(f.db, status); err != nil {
		return Status{}, fmt.Errorf("save the folders: %w", err)
	}
	return status, nil
}

// remember saves who is signed in. Folders from before there were accounts go to the
// first one who is.
func remember(db *sql.DB, user string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
		INSERT INTO settings (name, value) VALUES ('user', ?)
		ON CONFLICT (name) DO UPDATE SET value = excluded.value`, user); err != nil {
		return err
	}
	if user != "" {
		if _, err := tx.Exec(`
			UPDATE folders SET user_id = ?1 WHERE user_id = '';
			INSERT INTO chose_folders (user_id) SELECT ?1 FROM settings WHERE name = 'folders_chosen';
			DELETE FROM settings WHERE name = 'folders_chosen'`, user); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func load(db *sql.DB, user string) (Status, error) {
	status := Status{User: user}
	err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM chose_folders WHERE user_id = ?)`, user).Scan(&status.Chosen)
	if err != nil {
		return Status{}, err
	}
	rows, err := db.Query(`
		SELECT id, path, marker, coalesce(library_id, ''), on_server
		FROM folders WHERE user_id = ? ORDER BY position`, user)
	if err != nil {
		return Status{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var folder Folder
		if err := rows.Scan(&folder.ID, &folder.Path, &folder.Marker, &folder.Library, &folder.OnServer); err != nil {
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
// as on a drive that isn't connected. One with two names is only in it once, see settle.
func (f *Folders) Set(paths []string) error {
	f.setting.Lock()
	defer f.setting.Unlock()
	current, _ := f.current()
	if current.User == "" {
		return ErrNobody
	}
	next := Status{User: current.User, Chosen: true}
	paths = slices.Clone(paths)
	for i, path := range paths {
		paths[i] = filepath.Clean(path)
	}
	for _, path := range settle(paths, func(path string) bool { return current.at(path).ID != 0 }) {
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
	f.change(next)
	return nil
}

// MadeLibrary notes that the server has the library with this id.
func (f *Folders) MadeLibrary(library string) error {
	f.setting.Lock()
	defer f.setting.Unlock()
	next, _ := f.current()
	next.Folders = slices.Clone(next.Folders)
	at := slices.IndexFunc(next.Folders, func(folder Folder) bool { return folder.Library == library })
	if library == "" || at < 0 {
		return nil // it was removed meanwhile, or somebody else signed in
	}
	if _, err := f.db.Exec(`UPDATE folders SET on_server = 1 WHERE id = ?`, next.Folders[at].ID); err != nil {
		return fmt.Errorf("save that a library was made: %w", err)
	}
	next.Folders[at].OnServer = true
	f.change(next)
	return nil
}

// change replaces the folders, and tells everyone who watches.
func (f *Folders) change(next Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = next
	close(f.changed)
	f.changed = make(chan struct{})
}

// save replaces the list of one user, and returns it with the ids. A folder that
// stays keeps its id, also in another place, so that what is known about the files in it
// can refer to that.
// One without an id starts anew, even if there was one at that path. Each root gets a
// library, before the server hears of it.
func save(db *sql.DB, status Status) (Status, error) {
	tx, err := db.Begin()
	if err != nil {
		return Status{}, err
	}
	defer tx.Rollback()
	// Positions start at 0, so those that are still -1 afterwards are gone.
	if _, err := tx.Exec(`UPDATE folders SET position = -1 WHERE user_id = ?`, status.User); err != nil {
		return Status{}, err
	}
	saved := Status{User: status.User, Chosen: status.Chosen}
	roots := Status{Folders: status.Roots()}.Paths()
	for i, folder := range status.Folders {
		if folder.Library == "" && folder.Marker != "" && slices.Contains(roots, folder.Path) {
			folder.Library = uuid.New().String()
		}
		if folder.ID == 0 {
			// Or one with its library, which was somewhere else.
			if _, err := tx.Exec(`DELETE FROM folders WHERE user_id = ? AND (path = ? OR library_id = ?)`,
				status.User, folder.Path, folder.Library); err != nil {
				return Status{}, err
			}
		} else if _, err := tx.Exec(`UPDATE folders SET path = ? WHERE id = ? AND path <> ?`, folder.Path, folder.ID, folder.Path); err != nil {
			return Status{}, err
		}
		if err := tx.QueryRow(`
			INSERT INTO folders (user_id, path, position, marker, library_id, on_server)
			VALUES (?, ?, ?, ?, nullif(?, ''), ?)
			ON CONFLICT (user_id, path) DO UPDATE SET position = excluded.position, marker = excluded.marker,
				library_id = excluded.library_id, on_server = excluded.on_server
			RETURNING id`, status.User, folder.Path, i, folder.Marker, folder.Library, folder.OnServer).Scan(&folder.ID); err != nil {
			return Status{}, err
		}
		saved.Folders = append(saved.Folders, folder)
	}
	if _, err := tx.Exec(`DELETE FROM folders WHERE user_id = ? AND position = -1`, status.User); err != nil {
		return Status{}, err
	}
	if status.Chosen {
		if _, err := tx.Exec(`INSERT INTO chose_folders (user_id) VALUES (?) ON CONFLICT DO NOTHING`, status.User); err != nil {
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

// Current returns the folders as they are now.
func (f *Folders) Current() Status {
	status, _ := f.current()
	return status
}

// current returns the folders, and a channel that closes when they change.
func (f *Folders) current() (Status, <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status, f.changed
}
