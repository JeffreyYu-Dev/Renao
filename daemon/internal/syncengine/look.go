package syncengine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// hidden is the folder where the daemon keeps things of its own. It never syncs.
const hidden = ".renao"

// systemFolders are what macOS keeps at the top of a drive.
var systemFolders = []string{".Trashes", ".Spotlight-V100", ".fseventsd"}

// looker lists what's in a folder.
type looker struct {
	root    string
	quiet   time.Duration    // a file is busy if it changed less than this ago
	listing func(dir string) // is told about each folder before it's listed, unless nil
}

// listing is what's directly in a folder.
type listing struct {
	dir        string
	entries    map[string]entry // by name
	skipped    int              // things that can't sync
	unreadable bool             // so nothing is known about what's in it
}

// all lists everything. It tells visit about each folder before it lists the next, so
// that nobody has to remember them all.
func (lk looker) all(ctx context.Context, visit func(listing) error) error {
	w, err := newWalk(ctx, lk, visit)
	if err != nil {
		return err
	}
	return w.everything("")
}

// at lists the folder that each path is in. If the path is a folder itself, it also
// lists everything in that, because all of it may be new. But if it ends in /, it only
// lists that folder. No folder is listed twice.
func (lk looker) at(ctx context.Context, paths []string, visit func(listing) error) error {
	w, err := newWalk(ctx, lk, visit)
	if err != nil {
		return err
	}
	within := map[string][]string{} // the names to look at, by folder
	for _, p := range paths {
		if p == "" {
			return w.everything("")
		}
		dir, name := parent(p), path.Base(p)
		if only, ok := strings.CutSuffix(p, "/"); ok {
			dir, name = only, "" // no folder has that name
		}
		within[dir] = append(within[dir], name)
	}
	names := map[string][]string{} // the same, but only in folders that are there
	for dir, list := range within {
		if w.has(dir) {
			names[dir] = append(names[dir], list...)
			continue
		}
		for !w.has(dir) {
			dir = parent(dir)
		}
		names[dir] = append(names[dir], "")
	}
	w.listed = map[string]bool{}
	// A folder comes before those in it. So if one was listed already, all of it was.
	for _, dir := range slices.Sorted(maps.Keys(names)) {
		if w.listed[dir] {
			continue
		}
		folders, err := w.list(dir)
		if err != nil {
			return err
		}
		for _, name := range folders {
			if slices.Contains(names[dir], name) {
				if err := w.everything(path.Join(dir, name)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// walk is a look that's under way.
type walk struct {
	looker
	ctx    context.Context
	visit  func(listing) error
	drive  bool            // root is a whole drive
	listed map[string]bool // unless nil, because no folder can come twice

	// elsewhere says whether a folder is on another drive than root. Those aren't
	// listed, because unplugging one would look like deleting what's on it.
	elsewhere func(fs.FileInfo) bool
}

func newWalk(ctx context.Context, lk looker, visit func(listing) error) (*walk, error) {
	var err error
	if lk.root, err = realPath(lk.root); err != nil {
		return nil, err
	}
	info, err := os.Lstat(lk.root)
	if err != nil {
		return nil, err
	}
	above, err := os.Lstat(filepath.Dir(lk.root))
	if err != nil {
		return nil, err
	}
	device := system(info).Dev
	return &walk{
		looker:    lk,
		ctx:       ctx,
		visit:     visit,
		drive:     system(above).Dev != device,
		elsewhere: func(info fs.FileInfo) bool { return system(info).Dev != device },
	}, nil
}

// everything lists dir and all folders in it.
func (w *walk) everything(dir string) error {
	folders, err := w.list(dir)
	if err != nil {
		return err
	}
	for _, name := range folders {
		if err := w.everything(path.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

// list lists dir, tells visit, and returns the names of the folders in it that can be
// listed too. It only fails if there's no point in going on.
func (w *walk) list(dir string) (folders []string, err error) {
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	if w.listed != nil {
		w.listed[dir] = true
	}
	if w.listing != nil {
		w.listing(dir)
	}
	l, folders, err := w.read(dir)
	switch {
	case err == nil:
		return folders, w.visit(l)
	case dir == "":
		return nil, fmt.Errorf("look in the folder: %w", err)
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		// It went away just now. The folder above will show that next time.
		return nil, nil
	default:
		return nil, w.visit(listing{dir: dir, unreadable: true})
	}
}

func (w *walk) read(dir string) (l listing, folders []string, err error) {
	list, err := os.ReadDir(filepath.Join(w.root, dir))
	if err != nil {
		return listing{}, nil, err
	}
	l = listing{dir: dir, entries: make(map[string]entry, len(list))}
	for _, item := range list {
		name := item.Name()
		if w.ignores(dir, name) {
			continue
		}
		info, err := item.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return listing{}, nil, err
		}
		switch {
		case !utf8.ValidString(name):
			l.skipped++
		case info.IsDir():
			l.entries[name] = entry{dir: true}
			if w.elsewhere(info) {
				l.skipped++
			} else {
				folders = append(folders, name)
			}
		case info.Mode().IsRegular():
			l.entries[name] = w.file(info)
		default:
			l.skipped++
		}
	}
	return l, folders, nil
}

func (w *walk) file(info fs.FileInfo) entry {
	s := system(info)
	changed, now := changedAt(s), time.Now()
	return entry{
		// A clock that was set back would make a file busy for long.
		busy: changed.After(now.Add(-w.quiet)) && !changed.After(now),
		stat: Stat{
			Size:       info.Size(),
			ModifiedNS: info.ModTime().UnixNano(),
			Inode:      int64(s.Ino),
			Executable: info.Mode()&0o100 != 0,
		},
	}
}

// has says whether dir is a folder to look in, by exactly this name.
func (w *walk) has(dir string) bool {
	if dir == "" {
		return true
	}
	above := ""
	for name := range strings.SplitSeq(dir, "/") {
		if w.ignores(above, name) {
			return false
		}
		above = path.Join(above, name)
	}
	full := filepath.Join(w.root, dir)
	if real, err := realPath(full); err != nil || real != full {
		// One that's closed exists too, and list will say that it can't be read.
		if !errors.Is(err, fs.ErrPermission) {
			return false
		}
	}
	info, err := os.Lstat(full)
	return err == nil && info.IsDir() && !w.elsewhere(info)
}

func (w *walk) ignores(dir, name string) bool {
	return name == hidden || dir == "" && w.drive && slices.Contains(systemFolders, name)
}

func parent(p string) string {
	if dir := path.Dir(p); dir != "." {
		return dir
	}
	return ""
}

func system(info fs.FileInfo) *syscall.Stat_t { return info.Sys().(*syscall.Stat_t) }
