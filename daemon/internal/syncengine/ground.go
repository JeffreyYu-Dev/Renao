package syncengine

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// unfinished is the folder in .renao with files that aren't in their place yet.
const unfinished = "incoming"

// maxSpots is how many folders stay open while files are put in place.
const maxSpots = 200

// errNoSwap means that a drive can't swap two files, or rename without replacing.
var errNoSwap = errors.New("this drive can't swap files")

// blockedError means that a file can't go to its path.
type blockedError struct {
	why     Reason
	path    string // what's in the way, or empty if the path itself is bad
	regular bool   // it's a file
}

func (e *blockedError) Error() string {
	if e.path == "" {
		return "no file may be there"
	}
	return "something is in the way: " + e.path
}

// ground is the synced folder, opened to write in it. Every folder in it is reached one step
// at a time, and stays the same one even if it's renamed or unplugged meanwhile.
type ground struct {
	top      *spot
	incoming *spot
	hidden   fs.FileInfo
	info     fs.FileInfo // of the top
	drive    bool        // it's a whole one
	spots    map[string]*spot
}

// spot is one opened folder.
type spot struct {
	root  *os.Root
	dir   *os.File // the same one, for what os.Root can't do
	info  fs.FileInfo
	path  string // in the synced folder, as the disk spells it
	names []string
}

func newSpot(root *os.Root, p string) (*spot, error) {
	dir, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, err
	}
	s := &spot{root: root, dir: dir, path: p}
	if s.info, err = dir.Stat(); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *spot) close() {
	s.dir.Close()
	s.root.Close()
}

// find returns what has this name, or nil if there's nothing.
func (s *spot) find(name string) (fs.FileInfo, error) {
	info, err := s.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return info, err
}

// enter opens a folder in this one. A link isn't one.
func (s *spot) enter(name string) (*spot, error) {
	info, err := s.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	at := path.Join(s.path, name)
	if !info.IsDir() {
		return nil, &blockedError{NameTaken, at, info.Mode().IsRegular()}
	}
	root, err := s.root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	next, err := newSpot(root, at)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, next.info) {
		next.close()
		return nil, errChanged
	}
	return next, nil
}

// spelled returns name as this folder lists it, once there's something with that name. It
// leaves capitals alone.
func (s *spot) spelled(name string) (string, error) {
	if !spellings(name) {
		return name, nil
	}
	return s.listed(name)
}

// listed returns name as this folder lists it, in whichever capitals.
func (s *spot) listed(name string) (string, error) {
	if s.names == nil {
		var err error
		if s.names, err = namesIn(s.root); err != nil {
			return "", err
		}
	}
	for _, same := range []func(a, b string) bool{func(a, b string) bool { return a == b }, strings.EqualFold} {
		if i := slices.IndexFunc(s.names, func(n string) bool { return same(spelling(n), spelling(name)) }); i >= 0 {
			return s.names[i], nil
		}
	}
	return "", errChanged
}

// openGround opens a synced folder, if it has its marker.
func openGround(folder Folder) (*ground, error) {
	real, err := realPath(folder.Path)
	if err != nil {
		return nil, errAway
	}
	root, err := os.OpenRoot(real)
	if err != nil {
		return nil, errAway
	}
	g := &ground{spots: map[string]*spot{}}
	if g.top, err = newSpot(root, ""); err != nil {
		return nil, err
	}
	if err := g.openHidden(folder.Marker); err != nil {
		g.close()
		return nil, err
	}
	g.info = g.top.info
	if g.drive, err = isDrive(real, g.info); err != nil {
		g.close()
		return nil, err
	}
	return g, nil
}

// openHidden reads the marker through the opened folder, so that it's about that one, and
// opens the folder for unfinished files.
func (g *ground) openHidden(marker string) error {
	own, err := g.top.enter(hidden)
	if err != nil {
		return errAway
	}
	defer own.close()
	g.hidden = own.info
	info, err := own.root.Lstat("id")
	if err != nil || !info.Mode().IsRegular() || info.Size() > longestMarker {
		return errAway
	}
	if found, err := own.root.ReadFile("id"); err != nil || string(found) != marker {
		return errAway
	}
	if err := own.root.Mkdir(unfinished, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	g.incoming, err = own.enter(unfinished)
	return err
}

func (g *ground) close() {
	g.forget()
	for _, s := range []*spot{g.incoming, g.top} {
		if s != nil {
			s.close()
		}
	}
}

// forget closes all folders but the top.
func (g *ground) forget() {
	for _, s := range g.spots {
		s.close()
	}
	clear(g.spots)
}

// reach opens the folder dir. With create, it makes what's missing. It never goes through a
// link, to another drive, or where a look wouldn't go: a file there would seem deleted.
func (g *ground) reach(dir string, create bool) (*spot, error) {
	at := g.top
	if dir == "" {
		return at, nil
	}
	asked := ""
	for name := range strings.SplitSeq(dir, "/") {
		asked = path.Join(asked, name)
		if known := g.spots[asked]; known != nil {
			at = known
			continue
		}
		next, err := g.enter(at, name, create)
		if err != nil {
			return nil, err
		}
		g.spots[asked], at = next, next
	}
	return at, nil
}

func (g *ground) enter(at *spot, name string, create bool) (*spot, error) {
	next, err := at.enter(name)
	if errors.Is(err, fs.ErrNotExist) && create {
		if err := at.root.Mkdir(name, 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		at.names = nil
		if err := flush(at); err != nil {
			return nil, err
		}
		next, err = at.enter(name)
	}
	if err != nil {
		return nil, err
	}
	if os.SameFile(next.info, g.hidden) || system(next.info).Dev != system(g.info).Dev {
		next.close()
		return nil, &blockedError{why: Unwritable}
	}
	real := ""
	if spellings(name) {
		real, err = at.spelled(name)
	} else {
		real, err = nameOf(next.dir, name)
	}
	if err != nil {
		next.close()
		return nil, err
	}
	next.path = path.Join(at.path, real)
	return next, nil
}

// ignores says whether a look ignores name in dir, in any capitals.
func (g *ground) ignores(dir, name string) bool {
	return strings.EqualFold(name, hidden) || dir == "" && g.drive &&
		slices.ContainsFunc(systemFolders, func(f string) bool { return strings.EqualFold(f, name) })
}

// place opens the folder that the file at p is in, or goes in.
func (g *ground) place(p string, create bool) (at *spot, name string, err error) {
	bad := !fs.ValidPath(p) || p == "." || strings.Contains(p, "\x00")
	for part := p; part != "" && !bad; part = parent(part) { // all of it, before any folder is made
		bad = g.ignores(parent(part), path.Base(part))
	}
	if bad {
		return nil, "", &blockedError{why: Unwritable}
	}
	at, err = g.reach(parent(p), create)
	return at, path.Base(p), err
}

// renameNew renames a file, but never over another.
func renameNew(from, to *spot, old, new string) error {
	from.names, to.names = nil, nil
	err := renameExclusive(from.dir, to.dir, old, new)
	if !errors.Is(err, errNoSwap) {
		return err
	}
	// This drive can't check that in the same step.
	there, err := to.find(new)
	if err != nil {
		return err
	}
	if there != nil {
		self, err := from.find(old)
		if err != nil {
			return err
		}
		if self == nil || !os.SameFile(self, there) { // the same one if only capitals change
			return fs.ErrExist
		}
	}
	return replace(from, to, old, new)
}

// replace renames a file, over the one that's there.
func replace(from, to *spot, old, new string) error {
	from.names, to.names = nil, nil
	return unix.Renameat(int(from.dir.Fd()), old, int(to.dir.Fd()), new)
}

// removeEmpty removes a folder and those it's in, as long as there's nothing in them.
func (g *ground) removeEmpty(dir string) {
	for ; dir != ""; dir = parent(dir) {
		above, err := g.reach(parent(dir), false)
		if err != nil {
			return
		}
		// Never a file, even if one took its place just now.
		remove := func() error { return unix.Unlinkat(int(above.dir.Fd()), path.Base(dir), unix.AT_REMOVEDIR) }
		if remove() != nil && (!g.removeFinderFile(dir) || remove() != nil) {
			return
		}
		above.names = nil
		for asked, s := range g.spots {
			if s.path == dir {
				s.close()
				delete(g.spots, asked)
			}
		}
	}
}

// removeFinderFile removes the .DS_Store of a folder with nothing else in it, and says whether it did.
// Other clutter stays, because somebody could have made it.
func (g *ground) removeFinderFile(dir string) bool {
	at, err := g.reach(dir, false)
	if err != nil {
		return false
	}
	names, err := namesIn(at.root)
	if err != nil || len(names) != 1 || names[0] != finderFile {
		return false
	}
	info, err := at.find(finderFile)
	return err == nil && info != nil && info.Mode().IsRegular() && at.root.Remove(finderFile) == nil
}

// flush makes sure that what was renamed or made in these folders survives a power failure.
func flush(spots ...*spot) error {
	for _, s := range spots {
		if err := unix.Fsync(int(s.dir.Fd())); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOTSUP) {
			return os.NewSyscallError("fsync", err)
		}
	}
	return nil
}
