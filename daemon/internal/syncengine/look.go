package syncengine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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

// all lists everything.
func (lk looker) all(ctx context.Context) (look, error) {
	w, err := newWalk(ctx, lk)
	if err != nil {
		return look{}, err
	}
	return w.look, w.everything("")
}

// at lists the folder that each path is in. If the path is a folder itself, it also
// lists everything in that, because all of it may be new.
func (lk looker) at(ctx context.Context, paths []string) (look, error) {
	w, err := newWalk(ctx, lk)
	if err != nil {
		return look{}, err
	}
	for _, p := range paths {
		if p == "" {
			return w.look, w.everything("")
		}
		dir := parent(p)
		for !w.has(dir) {
			dir = parent(dir)
		}
		if err := w.list(dir); err != nil {
			return look{}, err
		}
		if w.dirs[parent(p)][path.Base(p)].dir {
			if err := w.everything(p); err != nil {
				return look{}, err
			}
		}
	}
	return w.look, nil
}

// walk is a look that's under way.
type walk struct {
	look
	looker
	ctx   context.Context
	drive bool // root is a whole drive
	now   time.Time

	// elsewhere says whether a folder is on another drive than root. Those aren't
	// listed, because unplugging one would look like deleting what's on it.
	elsewhere func(fs.FileInfo) bool
	left      map[string]bool // folders that aren't listed for that reason
}

func newWalk(ctx context.Context, lk looker) (*walk, error) {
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
		look:      look{dirs: map[string]map[string]entry{}, skipped: map[string]int{}},
		looker:    lk,
		ctx:       ctx,
		drive:     system(above).Dev != device,
		now:       time.Now(),
		elsewhere: func(info fs.FileInfo) bool { return system(info).Dev != device },
		left:      map[string]bool{},
	}, nil
}

// everything lists dir and all folders in it.
func (w *walk) everything(dir string) error {
	if w.left[dir] {
		return nil
	}
	if err := w.list(dir); err != nil {
		return err
	}
	for name, e := range w.dirs[dir] {
		if e.dir {
			if err := w.everything(path.Join(dir, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

// list lists dir, unless that's done. It only fails if there's no point in going on.
func (w *walk) list(dir string) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if _, done := w.dirs[dir]; done || slices.Contains(w.unreadable, dir) {
		return nil
	}
	if w.listing != nil {
		w.listing(dir)
	}
	entries, skipped, err := w.read(dir)
	switch {
	case err == nil:
		w.dirs[dir] = entries
		if skipped > 0 {
			w.skipped[dir] = skipped
		}
	case dir == "":
		return fmt.Errorf("look in the folder: %w", err)
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		// It went away just now. The folder above will show that next time.
	default:
		w.unreadable = append(w.unreadable, dir)
	}
	return nil
}

func (w *walk) read(dir string) (entries map[string]entry, skipped int, err error) {
	list, err := os.ReadDir(filepath.Join(w.root, dir))
	if err != nil {
		return nil, 0, err
	}
	entries = make(map[string]entry, len(list))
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
			return nil, 0, err
		}
		switch {
		case !utf8.ValidString(name):
			skipped++
		case info.IsDir():
			entries[name] = entry{dir: true}
			if w.elsewhere(info) {
				w.left[path.Join(dir, name)] = true
				skipped++
			}
		case info.Mode().IsRegular():
			entries[name] = w.file(info)
		default:
			skipped++
		}
	}
	return entries, skipped, nil
}

func (w *walk) file(info fs.FileInfo) entry {
	s := system(info)
	changed := changedAt(s)
	return entry{
		// A clock that was set back would make a file busy for long.
		busy: changed.After(w.now.Add(-w.quiet)) && !changed.After(w.now),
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
	if _, listed := w.dirs[dir]; listed || dir == "" {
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
