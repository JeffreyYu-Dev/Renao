package syncengine

import "path"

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

	// Download is only for Group.Changes: it's the server's file that isn't here.
	Download Change = "download"
	// Closed is only for that too: a folder that can't be read.
	Closed Change = "closed"
)

// File is one that's in a folder, or was. Its paths are inside that folder, with /.
type File struct {
	ID        int64 // 0 until it's saved
	Path      string
	Stat      Stat
	Change    Change
	MovedFrom string // the path the server knows, if it's another one
	Sending   bool   // the server may have it any moment
}

// entry is a file or folder that was found.
type entry struct {
	dir, busy bool // busy: it changed a moment ago
	stat      Stat
}

// update is what has to change in the table.
type update struct {
	save   []File
	remove []int64
}

// difference is what's different in one folder.
type difference struct {
	save []File   // new and edited files
	gone []int64  // files that aren't there. Where they went is found out later
	busy []string // files that changed a moment ago
	new  []int64  // the inodes of those that are both busy and new
}

// compare works out what changed directly in one folder. It needs all files that the
// table has there.
func compare(files []File, l listing) difference {
	var d difference
	known := make(map[string]bool, len(files))
	for _, f := range files {
		name := path.Base(f.Path)
		known[name] = true
		found, ok := l.entries[name]
		switch {
		case !ok || found.dir:
			if f.Change != Deleted {
				d.gone = append(d.gone, f.ID)
			}
		case found.busy:
			d.busy = append(d.busy, f.Path)
		case found.stat != f.Stat || f.Change == Deleted:
			f.Stat = found.stat
			if f.Change != Added {
				f.Change = Edited
			}
			d.save = append(d.save, f)
		}
	}
	for name, e := range l.entries {
		p := path.Join(l.dir, name)
		switch {
		case e.dir || known[name]:
		case e.busy:
			d.busy = append(d.busy, p)
			d.new = append(d.new, e.stat.Inode)
		default:
			d.save = append(d.save, File{Path: p, Stat: e.stat, Change: Added})
		}
	}
	return d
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
