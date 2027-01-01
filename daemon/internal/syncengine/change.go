package syncengine

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"log/slog"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// FileProblem is why something didn't happen to a file that somebody wants to move, copy or delete.
type FileProblem int

const (
	NoProblem FileProblem = iota
	NotThere
	NotAllowed // by the disk. A part of a folder may be done
	IntoItself
	NoRoomHere
	NotSent          // deleting it would lose something for good, so nothing was deleted
	ChangedMeanwhile // that's still there
)

// Result is what became of one file or folder.
type Result struct {
	Path    string
	Now     string // where it is now, or its copy
	Problem FileProblem
	NotSent int // files that the server doesn't have, if that's the problem
}

// errIntoItself means that a folder was to go into itself.
var errIntoItself = errors.New("a folder can't go into itself")

// What's below does to the folder what somebody could do in the Finder, and nothing to the table. The next
// look finds out, as always. It holds the table's lock, so that no upload or download is in the middle of
// something.

// MakeFolder makes a folder in the one at path, and returns where it is. If the name is taken, it gets a number.
func (g *Group) MakeFolder(ctx context.Context, in, name string) (string, error) {
	e, dir, err := g.engineAt(in)
	if err != nil {
		return "", err
	}
	if err := e.lockTable(ctx); err != nil {
		return "", err
	}
	defer e.table.Unlock()
	ground, at, err := openDir(e.folder, dir)
	if err != nil {
		return "", err
	}
	defer ground.close()
	if isBadName(ground, at.path, name) {
		return "", ErrBadName
	}
	made, err := e.settleName(ctx, ground, at, name, true, "", func(name string) error { return at.root.Mkdir(name, 0o777) })
	if err != nil {
		slog.Warn("can't make a folder", "folder", e.folder.Path, "err", err)
		if problemOf(err) == NoRoomHere {
			return "", ErrNoSpace
		}
		return "", ErrNotAllowed
	}
	e.changedAt(at, made)
	return filepath.Join(e.folder.Path, at.path, made), nil
}

// Move moves files and folders to the folder to. If a name is taken there, the one that comes gets a number.
func (g *Group) Move(ctx context.Context, paths []string, to string) ([]Result, error) {
	return g.bring(ctx, paths, to, g.moveOne)
}

// Copy copies files and folders to the folder to, with names as in Move.
func (g *Group) Copy(ctx context.Context, paths []string, to string) ([]Result, error) {
	return g.bring(ctx, paths, to, func(ctx context.Context, from *engine, inside string, to *engine, dir string) (string, error) {
		return g.copyOne(ctx, from, inside, to, dir, nil)
	})
}

// bring does one for each path, and returns what became of it.
func (g *Group) bring(ctx context.Context, paths []string, folder string,
	one func(ctx context.Context, from *engine, inside string, to *engine, dir string) (now string, err error)) ([]Result, error) {
	to, dir, err := g.engineAt(folder)
	if err != nil {
		return nil, err
	}
	ground, _, err := openDir(to.folder, dir)
	if err != nil {
		return nil, err
	}
	ground.close()
	return g.eachOf(ctx, paths, func(from *engine, inside string, r *Result) (err error) {
		r.Now, err = one(ctx, from, inside, to, dir)
		return err
	})
}

// eachOf does something with the file or folder at each path. Only the end of ctx ends it early.
func (g *Group) eachOf(ctx context.Context, paths []string, do func(e *engine, inside string, r *Result) error) ([]Result, error) {
	results := make([]Result, len(paths))
	for i, p := range paths {
		r := &results[i]
		r.Path = p
		e, inside, err := g.engineAt(p)
		switch {
		case err != nil:
			err = fs.ErrNotExist
		case inside == "":
			err = ErrNotAllowed // it's the whole library
		default:
			err = do(e, inside, r)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if r.Problem = problemOf(err); r.Problem == NotAllowed {
			slog.Warn("can't change a file", "path", p, "err", err)
		}
	}
	return results, nil
}

func problemOf(err error) FileProblem {
	switch {
	case err == nil:
		return NoProblem
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, errAway), errors.Is(err, ErrAway), errors.Is(err, ErrNoDir):
		return NotThere
	case errors.Is(err, errIntoItself):
		return IntoItself
	case errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT), errors.Is(err, ErrNoSpace):
		return NoRoomHere
	case errors.Is(err, ErrNotSent):
		return NotSent
	case errors.Is(err, errChanged), errors.Is(err, unix.ENOTEMPTY):
		return ChangedMeanwhile
	}
	return NotAllowed
}

// engineAt returns the engine of the folder that path is in, and path as seen from there.
func (g *Group) engineAt(path string) (e *engine, inside string, err error) {
	h, inside, err := g.historian(path)
	if err != nil {
		return nil, "", err
	}
	if e = g.engine(h.folder); e == nil {
		return nil, "", ErrNoFolder
	}
	return e, inside, nil
}

// openDir opens a folder to change something in it.
func openDir(folder Folder, dir string) (*ground, *spot, error) {
	ground, err := openGround(folder)
	if errors.Is(err, errAway) {
		return nil, nil, ErrAway
	}
	if err != nil {
		return nil, nil, errors.Join(ErrNotAllowed, err)
	}
	if dir != "" {
		// It checks the whole path, and not only that it can be reached.
		if _, _, err = ground.place(path.Join(dir, "x"), false); err != nil {
			ground.close()
			if errors.Is(err, fs.ErrNotExist) {
				return nil, nil, ErrNoDir
			}
			return nil, nil, errors.Join(ErrNotAllowed, err)
		}
	}
	at, err := ground.reach(dir, false)
	if err != nil {
		ground.close()
		return nil, nil, err
	}
	return ground, at, nil
}

// isBadName says whether no file or folder in dir may have this name.
func isBadName(g *ground, dir, name string) bool {
	return name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") || len(name) > maxNameLength ||
		len(path.Join(dir, name)) > maxPathLength || isClutter(name) || g.ignores(dir, name)
}

// numbered is name for 1, and "name 2" for 2. A number goes before a file's ending, but a folder has none.
func numbered(name string, nth int, dir bool) string {
	switch {
	case nth < 2:
		return name
	case dir:
		return joinName(name, " "+strconv.Itoa(nth), "")
	}
	return nameWith(name, " "+strconv.Itoa(nth))
}

// settleName tries do with name, and with a number behind it for as long as that's taken. serverFile is what
// gets the name, if the server knows it. That has its own name already.
func (e *engine) settleName(ctx context.Context, g *ground, at *spot, name string, dir bool, serverFile string, do func(name string) error) (string, error) {
	names, err := namesIn(at.root)
	if err != nil {
		return "", err
	}
	taken := make(map[string]bool, len(names))
	for _, n := range names {
		taken[nameKey(n)] = true
	}
	// What's on its way here would have to wait for the name.
	err = e.index.each(ctx, `SELECT name FROM incoming WHERE folder_id = ? AND deleted = 0 AND dir = ? AND server_file <> ?`,
		[]any{e.folder.ID, at.path, serverFile}, func(scan func(...any) error) error {
			var n string
			err := scan(&n)
			taken[nameKey(n)] = true
			return err
		})
	if err != nil {
		return "", err
	}
	for nth := 1; ; nth++ {
		one := numbered(name, nth, dir)
		if taken[nameKey(one)] {
			continue
		}
		if len(path.Join(at.path, one)) > maxPathLength || g.ignores(at.path, one) {
			return "", ErrNotAllowed
		}
		err := do(one)
		if errors.Is(err, fs.ErrExist) {
			continue // since just now
		}
		if err != nil {
			return "", err
		}
		at.names = nil
		if err := flush(at); err != nil {
			slog.Warn("a change may not survive a power failure", "folder", e.folder.Path, "err", err)
		}
		return one, nil
	}
}

// changedAt says that somebody has to look at these names. Not every drive tells.
func (e *engine) changedAt(at *spot, names ...string) {
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = path.Join(at.path, name)
	}
	e.asks.add(nil, paths)
}

// lockBoth locks the tables of two engines, which can be the same one. It's always in the same order, or two
// calls could wait for each other.
func lockBoth(ctx context.Context, a, b *engine) (unlock func(), err error) {
	if a == b {
		return a.table.Unlock, a.lockTable(ctx)
	}
	if a.folder.ID > b.folder.ID {
		a, b = b, a
	}
	if err := a.lockTable(ctx); err != nil {
		return nil, err
	}
	if err := b.lockTable(ctx); err != nil {
		a.table.Unlock()
		return nil, err
	}
	return func() { b.table.Unlock(); a.table.Unlock() }, nil
}

// source is a file or folder that's about to be changed.
type source struct {
	at   *spot
	name string // as the disk spells it
	info fs.FileInfo
}

func (s source) path() string { return path.Join(s.at.path, s.name) }

// openSource finds what's at a path in the folder.
func openSource(g *ground, inside string) (s source, err error) {
	if s.at, s.name, err = g.place(inside, false); err != nil {
		return s, err
	}
	if s.info, err = s.at.find(s.name); err != nil {
		return s, err
	}
	switch {
	case s.info == nil:
		return s, fs.ErrNotExist
	case !s.info.IsDir() && !s.info.Mode().IsRegular(), system(s.info).Dev != system(g.info).Dev:
		return s, ErrNotAllowed // it doesn't sync
	}
	s.name, err = s.at.spelled(s.name)
	return s, err
}

func (g *Group) moveOne(ctx context.Context, from *engine, inside string, to *engine, dir string) (now string, err error) {
	now, err = g.renameInto(ctx, from, inside, to, dir)
	if !errors.Is(err, unix.EXDEV) {
		return now, err
	}
	// It's on another drive. So it's copied, and then only what was copied is removed.
	copied := map[string]Stat{}
	if now, err = g.copyOne(ctx, from, inside, to, dir, copied); err != nil {
		return "", err
	}
	return now, from.removeCopied(ctx, inside, copied)
}

func (g *Group) renameInto(ctx context.Context, from *engine, inside string, to *engine, dir string) (now string, err error) {
	unlock, err := lockBoth(ctx, from, to)
	if err != nil {
		return "", err
	}
	defer unlock()
	there, into, err := openDir(to.folder, dir)
	if err != nil {
		return "", err
	}
	defer there.close()
	here := there
	if from != to {
		if here, _, err = openDir(from.folder, ""); err != nil {
			return "", err
		}
		defer here.close()
	}
	s, err := openSource(here, inside)
	if err != nil {
		return "", err
	}
	if sameSpot(s.at, into) {
		return filepath.Join(from.folder.Path, s.path()), nil
	}
	if isWithin(s, into, here == there) {
		return "", errIntoItself
	}
	serverFile := ""
	if from == to && !s.info.IsDir() {
		mine, err := from.index.first(ctx, from.index.db, isAt, s.at.path, s.name)
		if err != nil {
			return "", err
		}
		if mine != nil {
			serverFile = mine.ServerFile
		}
	}
	name, err := to.settleName(ctx, there, into, s.name, s.info.IsDir(), serverFile, func(name string) error { return renameNew(s.at, into, s.name, name) })
	if err != nil {
		return "", err
	}
	if err := flush(s.at); err != nil {
		slog.Warn("a move may not survive a power failure", "folder", from.folder.Path, "err", err)
	}
	// Both at once, or it would look deleted here and new there.
	if from == to {
		from.asks.add(nil, []string{s.path(), path.Join(into.path, name)})
	} else {
		from.changedAt(s.at, s.name)
		to.changedAt(into, name)
	}
	return filepath.Join(to.folder.Path, into.path, name), nil
}

func sameSpot(a, b *spot) bool {
	return system(a.info).Dev == system(b.info).Dev && system(a.info).Ino == system(b.info).Ino
}

// isWithin says whether into is the folder s, or anywhere in it.
func isWithin(s source, into *spot, same bool) bool {
	if !same || !s.info.IsDir() {
		return false
	}
	_, inside := within(s.path(), into.path)
	return inside
}

// Delete deletes files and folders. What the server doesn't have as it is here stays, with all of the folder
// that's asked for, unless it's forGood.
func (g *Group) Delete(ctx context.Context, paths []string, forGood bool) ([]Result, error) {
	return g.eachOf(ctx, paths, func(e *engine, inside string, r *Result) error {
		return e.delete(ctx, inside, forGood, r)
	})
}

func (e *engine) delete(ctx context.Context, inside string, forGood bool, r *Result) error {
	if err := e.lockTable(ctx); err != nil {
		return err
	}
	defer e.table.Unlock()
	if err := (&placer{e}).settled(ctx); err != nil { // or the table may not be right about what's here
		return err
	}
	g, _, err := openDir(e.folder, "")
	if err != nil {
		return err
	}
	defer g.close()
	s, err := openSource(g, inside)
	if err != nil {
		return err
	}
	d := deleter{ctx: ctx, engine: e, forGood: forGood, device: uint64(system(g.info).Dev)}
	known, err := d.rows(s.at.path)
	if err != nil {
		return err
	}
	if err := d.check(s.at, s.name, known); err != nil {
		return err
	}
	if d.unsent > 0 && !forGood {
		r.NotSent = d.unsent
		return ErrNotSent
	}
	defer e.changedAt(s.at, s.name) // also if only a part of it is gone
	if err := d.remove(s.at, s.name, known); err != nil {
		return err
	}
	if err := flush(s.at); err != nil {
		slog.Warn("a delete may not survive a power failure", "folder", e.folder.Path, "err", err)
	}
	return nil
}

// deleter deletes one file, or a folder with everything in it. It goes through that twice, and reads the table
// one folder at a time, so that it never holds all files at once.
type deleter struct {
	ctx context.Context
	*engine
	forGood bool
	device  uint64
	unsent  int
}

func (d *deleter) rows(dir string) (map[string]row, error) {
	rows, err := d.index.rows(d.ctx, `dir = ?`, dir)
	if err != nil {
		return nil, err
	}
	known := make(map[string]row, len(rows))
	for _, r := range rows {
		known[path.Base(r.Path)] = r
	}
	return known, nil
}

// isSent says whether the server has the file exactly as it is here.
func (d *deleter) isSent(info fs.FileInfo, r row) bool {
	return (r.Change == None || r.Change == Moved) && r.ServerVersion != "" && (&placer{d.engine}).matches(info, r.Stat)
}

// check counts what the server doesn't have, and fails if something can't be deleted.
func (d *deleter) check(at *spot, name string, known map[string]row) error {
	info, err := at.find(name)
	if err != nil || info == nil {
		return errors.Join(err, d.ctx.Err())
	}
	switch {
	case info.IsDir():
		if uint64(system(info).Dev) != d.device {
			return ErrNotAllowed
		}
		return d.inside(at, name, d.check)
	case info.Mode().IsRegular() && isClutter(name), d.isSent(info, known[name]):
	default:
		d.unsent++ // links and such too
	}
	return d.ctx.Err()
}

func (d *deleter) remove(at *spot, name string, known map[string]row) error {
	info, err := at.find(name)
	if err != nil || info == nil {
		return errors.Join(err, d.ctx.Err())
	}
	if info.IsDir() {
		if uint64(system(info).Dev) != d.device {
			return ErrNotAllowed
		}
		if err := d.inside(at, name, d.remove); err != nil {
			return err
		}
	} else if !d.forGood && !(info.Mode().IsRegular() && isClutter(name)) && !d.isSent(info, known[name]) {
		return errChanged // since it was checked
	}
	if err := at.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return d.ctx.Err()
}

// inside calls do for everything directly in a folder.
func (d *deleter) inside(at *spot, name string, do func(at *spot, name string, known map[string]row) error) error {
	next, err := at.enter(name)
	if err != nil {
		return err
	}
	defer next.close()
	names, err := namesIn(next.root)
	if err != nil {
		return err
	}
	known, err := d.rows(next.path)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := do(next, name, known); err != nil {
			return err
		}
	}
	return nil
}

// copyPrefix is how the name of an unfinished copy begins. No version's id has a point.
const copyPrefix = "copy."

// copyOne copies a file or folder. It's put together in .renao/incoming, so that nobody sees half of it, and
// without the lock, because it can take long. What was copied goes in copied, unless that's nil.
func (g *Group) copyOne(ctx context.Context, from *engine, inside string, to *engine, dir string, copied map[string]Stat) (now string, err error) {
	here, _, err := openDir(from.folder, "")
	if err != nil {
		return "", err
	}
	defer here.close()
	s, err := openSource(here, inside)
	if err != nil {
		return "", err
	}
	there, into, err := openDir(to.folder, dir)
	if err != nil {
		return "", err
	}
	defer there.close()
	if isWithin(s, into, from == to) {
		return "", errIntoItself
	}
	part := copyPrefix + rand.Text()
	if err := to.lockTable(ctx); err != nil {
		return "", err
	}
	to.copying[part] = true
	to.table.Unlock()
	defer func() {
		to.table.Lock()
		defer to.table.Unlock()
		delete(to.copying, part)
		if err := there.incoming.root.RemoveAll(part); err != nil {
			slog.Warn("can't remove what was left of a copy", "folder", to.folder.Path, "err", err)
		}
	}()
	c := copier{ctx: ctx, freeSpace: g.freeSpace, device: uint64(system(here.info).Dev), copied: copied}
	if err := c.copy(s.at, s.name, there.incoming, part); err != nil {
		return "", err
	}

	if err := to.lockTable(ctx); err != nil {
		return "", err
	}
	defer to.table.Unlock()
	there.forget() // it may be another folder by now
	if into, err = there.reach(dir, false); err != nil {
		return "", err
	}
	name, err := to.settleName(ctx, there, into, s.name, s.info.IsDir(), "", func(name string) error { return renameNew(there.incoming, into, part, name) })
	if err != nil {
		return "", err
	}
	to.changedAt(into, name)
	return filepath.Join(to.folder.Path, into.path, name), nil
}

// removeCopied removes what was copied to another drive, if it's still the same. Anything else stays.
func (e *engine) removeCopied(ctx context.Context, inside string, copied map[string]Stat) error {
	if err := e.lockTable(ctx); err != nil {
		return err
	}
	defer e.table.Unlock()
	g, _, err := openDir(e.folder, "")
	if err != nil {
		return err
	}
	defer g.close()
	s, err := openSource(g, inside)
	if err != nil {
		return err
	}
	defer e.changedAt(s.at, s.name)
	var remove func(at *spot, name string) error
	remove = func(at *spot, name string) error {
		info, err := at.find(name)
		if err != nil || info == nil {
			return err
		}
		if info.IsDir() {
			next, err := at.enter(name)
			if err != nil {
				return err
			}
			defer next.close()
			names, err := namesIn(next.root)
			if err != nil {
				return err
			}
			for _, n := range names {
				if err := remove(next, n); err != nil {
					return err
				}
			}
			if names, err = namesIn(next.root); err != nil || len(names) > 0 {
				return errors.Join(err, errChanged)
			}
		} else if info.Mode().IsRegular() && isClutter(name) {
			// Its folder goes, so it would only be in the way.
		} else if was, ok := copied[path.Join(at.path, name)]; !ok || !(&placer{e}).matches(info, was) {
			return errChanged
		}
		return at.root.Remove(name)
	}
	return errors.Join(remove(s.at, s.name), flush(s.at))
}
