package syncengine

import (
	"cmp"
	"path"
	"slices"
	"strings"
)

// Stat is what a file looks like from outside. A file whose Stat is the same is
// taken to have the same contents.
type Stat struct {
	Size, ModifiedNS, Inode int64
	Executable              bool
}

// Change is what happened to a file since the server last knew it.
type Change string

const (
	None    Change = "none"
	Added   Change = "added"
	Edited  Change = "edited"
	Moved   Change = "moved"
	Deleted Change = "deleted"
)

// File is one that's in a folder, or was. Its paths are inside that folder, with /.
type File struct {
	ID        int64 // 0 until it's saved
	Path      string
	Stat      Stat
	Change    Change
	MovedFrom string // the path the server knows, if it's another one
}

// entry is a file or folder that was found.
type entry struct {
	dir, busy bool // busy: it changed a moment ago
	stat      Stat
}

// look is what was found. A folder that isn't in dirs wasn't listed, so nothing is
// known about what's in it.
type look struct {
	dirs       map[string]map[string]entry // folder, then name. The top is ""
	skipped    map[string]int              // things that can't sync, by folder
	unreadable []string
}

// update is what has to change in the table.
type update struct {
	save   []File
	remove []int64
	again  []string // paths to look at again once they're quiet
}

// compare works out what changed. It needs every file that's directly in a listed
// folder, and may get more.
func compare(files []File, l look) update {
	var (
		u     update
		gone  []File
		known = make(map[string]bool, len(files))
	)
	for _, f := range files {
		known[f.Path] = true
		found, where := l.find(f.Path)
		switch {
		case where == unknown:
		case where == missing:
			if f.Change != Deleted {
				gone = append(gone, f)
			}
		case found.busy:
			u.again = append(u.again, f.Path)
		case found.stat != f.Stat || f.Change == Deleted:
			f.Stat = found.stat
			if f.Change != Added {
				f.Change = Edited
			}
			u.save = append(u.save, f)
		}
	}

	moved := make(map[Stat][]File, len(gone))
	for _, f := range gone {
		moved[f.Stat] = append(moved[f.Stat], f)
	}
	busy := map[int64]bool{}
	for dir, entries := range l.dirs {
		for name, e := range entries {
			p := path.Join(dir, name)
			switch {
			case e.dir || known[p]:
			case e.busy:
				busy[e.stat.Inode] = true
				u.again = append(u.again, p)
			case len(moved[e.stat]) > 0:
				f := moved[e.stat][0]
				moved[e.stat] = moved[e.stat][1:]
				u.save = append(u.save, move(f, p))
			default:
				u.save = append(u.save, File{Path: p, Stat: e.stat, Change: Added})
			}
		}
	}
	for _, left := range moved {
		for _, f := range left {
			switch {
			case busy[f.Stat.Inode]: // a rename also makes a file busy
				u.again = append(u.again, f.Path)
			case f.Change == Added:
				u.remove = append(u.remove, f.ID)
			default:
				f.Change = Deleted
				u.save = append(u.save, f)
			}
		}
	}

	slices.SortFunc(u.save, func(a, b File) int { return cmp.Compare(a.Path, b.Path) })
	slices.Sort(u.remove)
	slices.Sort(u.again)
	return u
}

// move returns f at its new path.
func move(f File, to string) File {
	if f.MovedFrom == "" && f.Change != Added {
		f.MovedFrom = f.Path
	}
	f.Path = to
	if f.Change == None {
		f.Change = Moved
	}
	if f.MovedFrom == to {
		f.MovedFrom = ""
		if f.Change == Moved {
			f.Change = None
		}
	}
	return f
}

type presence int

const (
	unknown presence = iota // nobody looked there
	missing
	there
)

// find says whether the file at p was found. If a folder above it is gone, so is
// the file.
func (l look) find(p string) (entry, presence) {
	dir, rest := "", p
	for {
		name, below, isDir := strings.Cut(rest, "/")
		if entries, listed := l.dirs[dir]; listed {
			e, found := entries[name]
			if !found || e.dir != isDir {
				return entry{}, missing
			}
			if !isDir {
				return e, there
			}
		}
		if !isDir {
			return entry{}, unknown
		}
		dir, rest = path.Join(dir, name), below
	}
}

// settles says whether it's known how things are in dir: it was listed, or it's gone.
func (l look) settles(dir string) bool {
	if _, listed := l.dirs[dir]; listed || dir == "" {
		return listed
	}
	_, where := l.find(dir + "/.") // no file has that name
	return where == missing
}
