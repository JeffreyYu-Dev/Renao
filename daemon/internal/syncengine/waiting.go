package syncengine

import (
	"cmp"
	"context"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Unsent is a file that isn't on the server as it is here, one from there that can't be
// downloaded, or one with two edits. That's always Edited and Outdated. Or it's a folder that can't
// be read, which is Closed and Unreadable.
type Unsent struct {
	File
	Waiting   Reason
	Computers []string // where the other versions were made, if there are two edits
	RetryAt   int64    // when it's tried again, in seconds, or 0 if it isn't by itself
	Kept      int64    // how many bytes of it the server has already
	Other     string   // the file that has its name, if it's known. On the server, or here if this is a download
}

// Changes calls each with what isn't on the server yet, some files of one folder at a time.
// After those of a folder comes what can't be downloaded into it. With stuck, there's only what waits
// for somebody or for another try, and then the folders that can't be read.
func (g *Group) Changes(ctx context.Context, stuck bool, each func(folder string, files []Unsent) error) error {
	states, _ := g.current()
	for _, state := range states {
		x := unsentList{index: index{db: g.db, folder: state.Folder.ID}, stuck: stuck}
		for _, list := range []func(context.Context, File, int) ([]Unsent, error){x.here, x.there} {
			for after := (File{}); ; {
				files, err := list(ctx, after, changesAtOnce)
				if err != nil {
					return err
				}
				if len(files) == 0 {
					break
				}
				if err := each(state.Folder.Path, files); err != nil {
					return err
				}
				after = files[len(files)-1].File
			}
		}
		if !stuck {
			continue
		}
		for dirs := range slices.Chunk(g.closedIn(state.Folder), changesAtOnce) {
			files := make([]Unsent, len(dirs))
			for i, dir := range dirs {
				files[i] = Unsent{File: File{Path: dir, Change: Closed}, Waiting: Unreadable}
			}
			if err := each(state.Folder.Path, files); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *Group) engine(folder Folder) *engine {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.engines[folder.ID]
}

// closedIn returns the folders in one that can't be read, in order.
func (g *Group) closedIn(folder Folder) []string {
	if e := g.engine(folder); e != nil {
		if closed := e.closed.Load(); closed != nil {
			return *closed
		}
	}
	return nil
}

const (
	ofChanged = `(dir, name) > (?, ?) ORDER BY dir, name LIMIT ?`
	isChanged = `change <> 'none' AND ` + ofChanged
	// The + is for SQLite, so that it starts with the few that wait and not with all that changed.
	isWaiting = `waiting <> '' AND +change <> 'none' AND (+dir, +name) > (?, ?) ORDER BY +dir, +name LIMIT ?`
	// What has two edits and isn't in the one above. Which one that is depends on the list.
	isOnlyApart   = `change = 'none' AND ` + isApart
	isApartToSend = `change <> 'deleted' AND (change = 'none' OR waiting = '') AND ` + isApart

	selectNameTaken   = `SELECT dir, name FROM files WHERE folder_id = ? AND waiting <> '' AND waiting = 'name_taken'`
	selectServerNames = `
		SELECT server_file, CASE WHEN moved_from <> '' THEN moved_from WHEN dir = '' THEN name ELSE dir || '/' || name END
			FROM files WHERE folder_id = ? AND server_file <> '' AND server_version <> ''
		UNION ALL SELECT server_file, CASE WHEN dir = '' THEN name ELSE dir || '/' || name END FROM incoming WHERE folder_id = ? AND deleted = 0`
)

// unsentList reads what Changes lists of one folder.
type unsentList struct {
	index
	stuck   bool
	holders map[string]holder // of the names that files here can't have. Nil until one is needed
}

// here returns up to limit files with a change or with two edits, in order, after one.
func (l *unsentList) here(ctx context.Context, after File, limit int) ([]Unsent, error) {
	changed, apart := isChanged, isOnlyApart
	if l.stuck {
		changed, apart = isWaiting, isApartToSend
	}
	dir, name := split(after.Path)
	rows, err := l.rows(ctx, changed, dir, name, limit)
	if err != nil {
		return nil, err
	}
	only, err := l.rows(ctx, apart, dir, name, limit)
	if err != nil {
		return nil, err
	}
	rows = append(rows, only...)
	slices.SortFunc(rows, func(a, b row) int {
		dirA, nameA := split(a.Path)
		dirB, nameB := split(b.Path)
		return cmp.Or(strings.Compare(dirA, dirB), strings.Compare(nameA, nameB))
	})
	rows = rows[:min(len(rows), limit)]
	versions, err := l.versionsOf(ctx, rows)
	if err != nil {
		return nil, err
	}
	files := make([]Unsent, len(rows))
	for i, r := range rows {
		files[i] = Unsent{File: r.File, Waiting: r.Waiting, RetryAt: r.RetryAt}
		one := &files[i]
		if all := versions[r.ServerFile]; len(all) > 0 && r.Change != Deleted {
			one.Change, one.Waiting, one.Computers, one.RetryAt = Edited, Outdated, devices(others(r, all)), 0
			continue
		}
		if r.Waiting != "" {
			one.Kept = r.Kept
		}
		if r.Waiting == NameTaken {
			if one.Other, err = l.holderOf(ctx, r); err != nil {
				return nil, err
			}
		}
	}
	return files, nil
}

// there returns up to limit files that can't be downloaded for now, after the one with this ID.
func (l *unsentList) there(ctx context.Context, after File, limit int) ([]Unsent, error) {
	news, err := l.incoming(ctx, l.db, isStuck+` AND id > ? ORDER BY id LIMIT ?`, after.ID, limit)
	if err != nil {
		return nil, err
	}
	var behind []int64
	for _, in := range news {
		if in.Behind != 0 {
			behind = append(behind, in.Behind)
		}
	}
	inTheWay, err := l.files(ctx, behind)
	if err != nil {
		return nil, err
	}
	paths := map[int64]string{}
	for _, f := range inTheWay {
		paths[f.ID] = f.Path
	}
	files := make([]Unsent, len(news))
	for i, in := range news {
		files[i] = Unsent{File: File{ID: in.ID, Path: in.Path, Stat: Stat{Size: in.Size}, Change: Download}, Waiting: in.Waiting,
			RetryAt: in.RetryAt, Other: paths[in.Behind]}
	}
	return files, nil
}

// holderOf returns which file has the name on the server that r wants. It finds those of all files at
// once, because that goes through the whole table.
func (l *unsentList) holderOf(ctx context.Context, r row) (string, error) {
	if l.holders == nil {
		rows, err := l.db.QueryContext(ctx, selectNameTaken, l.folder)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		var wanted []string
		for rows.Next() {
			var dir, name string
			if err := rows.Scan(&dir, &name); err != nil {
				return "", err
			}
			wanted = append(wanted, path.Join(dir, name))
		}
		if err := rows.Err(); err != nil {
			return "", err
		}
		rows.Close() // there's only one connection
		if l.holders, err = l.findHolders(ctx, wanted); err != nil {
			return "", err
		}
	}
	if h := l.holders[nameKey(r.Path)]; h.serverFile != r.ServerFile {
		return h.path, nil
	}
	return "", nil
}

// holder is a file that has a name on the server.
type holder struct{ serverFile, path string }

// findHolders returns who has these names on the server, by nameKey.
func (x index) findHolders(ctx context.Context, wanted []string) (map[string]holder, error) {
	found := make(map[string]holder, len(wanted))
	for _, p := range wanted {
		found[nameKey(p)] = holder{}
	}
	rows, err := x.db.QueryContext(ctx, selectServerNames, x.folder, x.folder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h holder
		if err := rows.Scan(&h.serverFile, &h.path); err != nil {
			return nil, err
		}
		key := nameKey(h.path)
		if _, wanted := found[key]; wanted {
			found[key] = h
		}
	}
	return found, rows.Err()
}

// nameKey is the same for paths that can't exist together on the server, as in server/internal/files.
func nameKey(p string) string {
	if !strings.ContainsFunc(p, func(r rune) bool { return r >= utf8.RuneSelf }) {
		return strings.ToLower(p)
	}
	return norm.NFC.String(cases.Fold().String(norm.NFD.String(p)))
}

// asks is what others want an engine to do. It does that by itself, between two looks.
type asks struct {
	mu    sync.Mutex
	again []string // files and folders to try again
	look  []string // where to look
	wake  chan struct{}
}

func (a *asks) add(again, look []string) {
	a.mu.Lock()
	a.again, a.look = append(a.again, again...), append(a.look, look...)
	a.mu.Unlock()
	signal(a.wake)
}

func (a *asks) take() (again, look []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	again, look = a.again, a.look
	a.again, a.look = nil, nil
	return again, look
}

// TryNow tries what waits at path again soon, without waiting for its time: a file, or everything in a folder.
// If path is empty, that's everything. It doesn't wait for how it goes.
func (g *Group) TryNow(ctx context.Context, path string) error {
	states, _ := g.current()
	found := path == ""
	for _, state := range states {
		inside, ok := "", path == ""
		if !ok {
			inside, ok = insideOf(state.Folder.Path, path)
		}
		if ok {
			found = true
			if e := g.engine(state.Folder); e != nil {
				e.asks.add([]string{inside}, nil)
			}
		}
	}
	if !found {
		return ErrNoFolder
	}
	return nil
}

const (
	// What's in a folder, or a file.
	isInside = `((dir = ? AND name = ?) OR dir = ? OR dir >= ? AND dir < ?)`

	// What somebody has to choose, or can't change, is still so.
	tryFiles = `UPDATE files SET waiting = '', retry_at = 0
		WHERE folder_id = ? AND waiting <> '' AND waiting IN ('name_taken', 'unreadable', 'failing', 'storage_full') AND ` + isInside
	tryNews = letGo + isStuck + ` AND ` + isInside
)

// answerAsks does what others asked for.
func (e *engine) answerAsks(ctx context.Context) error {
	again, look := e.asks.take()
	now := time.Now()
	for _, p := range look {
		e.queue.add(p, now)
	}
	if len(again) == 0 {
		return nil
	}
	e.table.Lock()
	defer e.table.Unlock()
	for _, p := range again {
		for dir := range e.leftOut.unreadable {
			if _, ok := within(p, dir); ok {
				e.queue.add(dir, now)
			}
		}
		dir, name := split(p)
		from, to := below(p)
		for _, query := range []string{tryFiles, tryNews} {
			if _, err := e.index.db.ExecContext(ctx, query, e.folder.ID, dir, name, p, from, to); err != nil {
				return err
			}
		}
	}
	e.stale = true
	e.workers.tell()
	if e.state.Phase != Watching {
		return nil // it's counted after the first look
	}
	return e.update(ctx)
}

// lockTable is table.Lock, unless ctx ends first. A look can take a while.
func (e *engine) lockTable(ctx context.Context) error {
	for !e.table.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return nil
}
