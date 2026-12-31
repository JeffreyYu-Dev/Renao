package syncengine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// aside is the ending of a file in .renao/incoming that was here before, and not downloaded.
const aside = ".old"

// errNotBack means that a file from here is still in .renao/incoming. Its note has to stay, so
// that it's brought back later.
var errNotBack = errors.New("a file isn't back in its place")

// placer puts downloaded files in place, and moves and deletes files as the server says.
// Everything in it is called with the table's lock.
//
// What's about to happen is noted first. Then it's done on disk, checked, and saved in the
// table. After a crash the note says what was going on, so nothing of that looks like
// something that a person did. And nothing is removed before it was compared with what both
// sides agreed on, once nobody can open it anymore.
type placer struct{ *engine }

// finished is a new version that's in .renao/incoming, complete.
type finished struct {
	in   incoming // as it was when its download began
	mine *row     // the file here, if there is one
	stat Stat     // of the new one
}

// removing is a file that was deleted on the server.
type removing struct {
	in   incoming
	mine row
}

// settled brings to an end what was interrupted, if anything was.
func (p *placer) settled(ctx context.Context) error {
	if !p.unsettled {
		return nil
	}
	if err := p.recover(ctx); err != nil {
		return err
	}
	p.unsettled = false
	return nil
}

// open opens the folder to write in it.
func (p *placer) open() (*ground, error) {
	g, err := openGround(p.folder)
	if err != nil || p.probed {
		return g, err
	}
	names := []string{"swap-1", "swap-2"}
	for _, name := range names {
		file, err := g.incoming.root.Create(name)
		if err != nil {
			return g, nil // it's asked again next time
		}
		defer g.incoming.root.Remove(name)
		info, err := file.Stat()
		file.Close()
		if err != nil {
			return g, nil
		}
		p.fileMode = info.Mode().Perm()
	}
	err = p.swapFiles(g.incoming.dir, g.incoming.dir, names[0], names[1])
	p.probed, p.loose = err == nil || errors.Is(err, errNoSwap), err != nil
	return g, nil
}

// matches says whether info is of the file that looked like want.
func (p *placer) matches(info fs.FileInfo, want Stat) bool {
	if info == nil || !info.Mode().IsRegular() {
		return false
	}
	found := statOf(info)
	if p.loose {
		found.Inode = want.Inode
	}
	return found == want
}

// is says whether info is of that same file, even if it was edited since.
func (p *placer) is(info fs.FileInfo, want Stat) bool {
	return p.matches(info, want) || !p.loose && info != nil && info.Mode().IsRegular() && statOf(info).Inode == want.Inode
}

// putJob is one file that put is working on.
type putJob struct {
	finished
	at       *spot
	name     string
	path     string // as the disk spells it
	replaces bool
	old      bool // the old one is in .renao/incoming now
}

// put moves finished files from .renao/incoming to their places, and saves their rows. It does
// each step for all of them before the next. One that can't be put waits, and says why.
func (p *placer) put(ctx context.Context, files []finished) error {
	if err := errors.Join(ctx.Err(), p.settled(ctx)); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx) // from here on it's quick, and better done than undone
	g, err := p.open()
	if err != nil {
		return err
	}
	defer g.close()
	var jobs []*putJob
	each := func(do func(j *putJob) error) error {
		var left []*putJob
		for _, j := range jobs {
			if err := do(j); err == nil {
				left = append(left, j)
			} else if err := p.refuse(ctx, j.in, j.path, err); err != nil {
				return err
			}
		}
		jobs = left
		return nil
	}

	for _, f := range files {
		jobs = append(jobs, &putJob{finished: f})
	}
	if err := each(func(j *putJob) error { return p.compare(ctx, g, j) }); err != nil || len(jobs) == 0 {
		return err
	}
	p.unsettled = true
	if err := p.index.atOnce(ctx, func(tx *sql.Tx) error {
		for _, j := range jobs {
			put := putting{Stat: j.stat, Version: j.in.VersionID, Path: j.path, ContentID: j.in.ContentID, Executable: j.in.Executable}
			if err := p.index.note(ctx, tx, j.in.ID, puttingNew, put); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	p.step("noted")
	if err := each(func(j *putJob) error { return p.exchange(g, j) }); err != nil {
		return err
	}
	if err := each(func(j *putJob) error { return p.check(g, j) }); err != nil {
		return err
	}
	spots := []*spot{g.incoming}
	for _, j := range jobs {
		if !slices.Contains(spots, j.at) {
			spots = append(spots, j.at)
		}
	}
	if err := flush(spots...); err != nil {
		return err
	}
	g.incoming.dir.Sync() // on a Mac that also empties the disk's own memory
	if err := p.index.atOnce(ctx, func(tx *sql.Tx) error {
		for _, j := range jobs {
			if err := p.savePut(ctx, tx, g, j); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	p.stale = true
	p.step("saved")
	for _, j := range jobs {
		if j.old {
			if err := p.removeOld(ctx, g, j.in.ID, j.in.VersionID, j.mine.Stat, j.path); err != nil {
				return err
			}
		}
	}
	p.unsettled = false
	return nil
}

// compare finds the place of a file, and checks that nothing happened there that the table
// doesn't know.
func (p *placer) compare(ctx context.Context, g *ground, j *putJob) (err error) {
	defer p.step("compared")
	if len(g.spots) > maxSpots {
		return errChanged // too many folders at once. It gets another turn
	}
	if j.replaces = j.mine != nil && j.mine.Change != Deleted; j.replaces {
		j.path = j.mine.Path
	} else {
		j.path = j.in.Path
	}
	if ready, err := g.incoming.find(j.in.VersionID); err != nil || !p.matches(ready, j.stat) {
		return errors.Join(err, errChanged)
	}
	if j.at, j.name, err = g.place(j.path, !j.replaces); err != nil {
		return err
	}
	found, err := j.at.find(j.name)
	if err != nil {
		return err
	}
	if j.replaces {
		if !p.matches(found, j.mine.Stat) {
			return errChanged
		}
		return nil
	}
	j.path = path.Join(j.at.path, j.name)
	return p.isFree(ctx, j.at, j.path, found, j.mine)
}

// isFree returns an error if something is at a path in the folder to: found, or a row that isn't
// mine.
func (p *placer) isFree(ctx context.Context, to *spot, at string, found fs.FileInfo, mine *row) error {
	dir, name := split(at)
	if found != nil {
		if listed, err := to.listed(name); err == nil {
			at = path.Join(dir, listed)
		}
		return &blockedError{NameTaken, at, found.Mode().IsRegular()}
	}
	there, err := p.index.first(ctx, p.index.db, isAt, dir, name)
	if err == nil && there != nil && (mine == nil || there.ID != mine.ID) {
		err = &blockedError{NameTaken, at, true}
	}
	return err
}

// exchange puts the new file in place, and gets the old one for it.
func (p *placer) exchange(g *ground, j *putJob) error {
	defer p.step("swapped")
	if !j.replaces {
		err := renameNew(g.incoming, j.at, j.in.VersionID, j.name)
		if errors.Is(err, fs.ErrExist) {
			return &blockedError{NameTaken, j.path, true}
		}
		return err
	}
	err := p.swapFiles(g.incoming.dir, j.at.dir, j.in.VersionID, j.name)
	if j.old = err == nil; !errors.Is(err, errNoSwap) {
		return err
	}
	found, err := j.at.find(j.name)
	if err == nil && !p.matches(found, j.mine.Stat) {
		err = errChanged
	}
	if err != nil {
		return err
	}
	return replace(g.incoming, j.at, j.in.VersionID, j.name)
}

// check looks at the old file, now that nobody can open it anymore. If somebody saved it just
// before that, it goes back.
func (p *placer) check(g *ground, j *putJob) error {
	defer p.step("checked")
	if !j.old {
		return nil
	}
	found, err := g.incoming.find(j.in.VersionID)
	if err != nil {
		return err
	}
	if p.matches(found, j.mine.Stat) {
		return nil
	}
	if err := p.giveBack(g, j.in.VersionID, j.at, j.name, j.stat); err != nil {
		return fmt.Errorf("%w: %w", errNotBack, err)
	}
	return errChanged
}

// giveBack puts an old file back in its place, from where the new one comes back. If that was
// edited too, there are two edits for one place, so it's put beside.
func (p *placer) giveBack(g *ground, version string, at *spot, name string, ours Stat) error {
	at.names = nil
	err := p.swapFiles(g.incoming.dir, at.dir, version, name)
	if errors.Is(err, fs.ErrNotExist) { // somebody took the new one away
		if err = renameNew(g.incoming, at, version, name); err == nil {
			return nil
		}
	}
	if err != nil {
		return p.putBeside(g, version, path.Join(at.path, name))
	}
	p.step("gave back")
	found, err := g.incoming.find(version)
	if err != nil || p.matches(found, ours) {
		return err
	}
	return p.putBeside(g, version, path.Join(at.path, name))
}

// putBeside puts a file from .renao/incoming beside the one at that path, under a name of its own.
// If that folder can't be written to, it goes to the top.
func (p *placer) putBeside(g *ground, name, beside string) error {
	if at, err := g.reach(parent(beside), true); err == nil && at != g.top {
		if err := p.keep(g, name, at, beside); err == nil {
			return nil
		}
	}
	return p.keep(g, name, g.top, beside)
}

func (p *placer) keep(g *ground, name string, at *spot, beside string) error {
	now := time.Now()
	for nth := 1; ; nth++ {
		kept := keptName(path.Base(beside), now, nth)
		err := renameNew(g.incoming, at, name, kept)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err == nil {
			slog.Warn("a file was edited twice at once, and both are kept", "folder", p.folder.Path, "file", beside, "kept", kept)
			p.queue.addFile(path.Join(at.path, kept), now)
			err = flush(at)
		}
		return err
	}
}

// keptName is what a file is called that's kept beside another.
func keptName(name string, at time.Time, nth int) string {
	ending := path.Ext(name)
	stem := strings.TrimSuffix(name, ending)
	if stem == "" {
		stem, ending = name, ""
	}
	added := at.Format(" (kept 2006-01-02 15.04)")
	if nth > 1 {
		added += fmt.Sprint(" ", nth)
	}
	for len(stem)+len(added)+len(ending) > 255 && stem != "" {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	return stem + added + ending
}

// savePut saves the row of a file that was put in place. After a crash, the place may be gone.
func (p *placer) savePut(ctx context.Context, tx *sql.Tx, g *ground, j *putJob) error {
	now := row{File: File{Change: None}}
	if j.mine != nil {
		now = *j.mine
	}
	if j.replaces {
		now = same(now)
	} else {
		now.Path = j.path
		if j.at != nil {
			if name, err := j.at.spelled(j.name); err == nil { // or it's gone already, and the next look says so
				now.Path = path.Join(j.at.path, name)
			}
		}
		now.Change, now.MovedFrom, now.Asked, now.Waiting, now.RetryAt = None, "", "", "", 0
	}
	now.Stat = j.stat
	if j.at != nil {
		if found, err := j.at.find(j.name); err == nil && p.matches(found, j.stat) {
			now.Stat = statOf(found)
		}
	}
	now.Branch, now.Open = "", false
	now.ServerFile, now.ServerVersion, now.ServerExecutable, now.ContentID = j.in.FileID, j.in.VersionID, j.in.Executable, j.in.ContentID
	now, err := p.index.placeRow(ctx, tx, now)
	if err != nil {
		return err
	}
	if err := p.index.finished(ctx, tx, now.Path, j.in.Size, true); err != nil {
		return err
	}
	if err := p.index.release(ctx, tx, "", now.ID); err != nil {
		return err
	}
	if j.old {
		return p.index.note(ctx, tx, j.in.ID, removingOld, putting{Stat: j.mine.Stat, Version: j.in.VersionID, Path: now.Path})
	}
	return p.index.done(ctx, tx, j.in.ID, &now)
}

// removeOld removes the version from before, unless somebody still had it open and wrote to it.
func (p *placer) removeOld(ctx context.Context, g *ground, id int64, version string, agreed Stat, beside string) error {
	found, err := g.incoming.find(version)
	switch {
	case err != nil:
		return err
	case found == nil:
	case p.matches(found, agreed):
		err = g.incoming.root.Remove(version)
	default:
		err = p.putBeside(g, version, beside)
	}
	if err != nil {
		return err
	}
	p.step("removed")
	return p.finish(ctx, id)
}

// finish ends what was noted for news.
func (p *placer) finish(ctx context.Context, id int64) error {
	return p.index.atOnce(ctx, func(tx *sql.Tx) error {
		list, err := p.index.incoming(ctx, tx, `id = ?`, id)
		if err != nil || len(list) == 0 {
			return err
		}
		now, err := p.index.first(ctx, tx, isOnServer, list[0].FileID)
		if err != nil {
			return err
		}
		return p.index.done(ctx, tx, id, now)
	})
}

// refuse lets news wait after err. It returns an error if that says nothing about this file.
func (p *placer) refuse(ctx context.Context, in incoming, at string, err error) error {
	if errors.Is(err, errNotBack) {
		return err
	}
	now := time.Now()
	hold := func(why Reason, behind, retry int64) error {
		p.stale = true
		if err := p.index.note(ctx, p.index.db, in.ID, "", putting{}); err != nil {
			return err
		}
		return p.index.hold(ctx, p.index.db, in.ID, why, behind, retry)
	}
	// Whatever is there, the table doesn't know it yet.
	lookFirst := func(at string) error {
		p.queue.addFile(at, now)
		return hold(Queued, 0, now.Add(5*p.times.quiet).Unix()+1)
	}
	blocked, isBlocked := errors.AsType[*blockedError](err)
	switch {
	case !hasMarker(p.folder.Path, p.folder.Marker):
		return errAway
	case isBlocked && blocked.path != "":
		dir, name := split(blocked.path)
		there, err := p.index.first(ctx, p.index.db, isAt, dir, name)
		if err != nil {
			return err
		}
		if there == nil && blocked.regular {
			return lookFirst(blocked.path)
		}
		if there == nil {
			return hold(NameTaken, 0, retryAt(NameTaken, now))
		}
		_, _, why := arrive(nil, there)
		if why == "" { // it's this file itself
			why = NameTaken
		}
		return hold(why, there.ID, retryAt(why, now))
	case errors.Is(err, errChanged), errors.Is(err, fs.ErrNotExist):
		return lookFirst(at)
	case errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		return hold(NoRoom, 0, retryAt(NoRoom, now))
	}
	slog.Warn("can't write a file", "folder", p.folder.Path, "file", at, "err", err)
	return hold(Unwritable, 0, retryAt(Unwritable, now))
}

// move moves files to where they are on the server. One that can't be moved waits.
func (p *placer) move(ctx context.Context, moves []moving) error {
	if err := errors.Join(ctx.Err(), p.settled(ctx)); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	g, err := p.open()
	if err != nil {
		return err
	}
	defer g.close()
	for len(moves) > 0 {
		holders := map[string]int64{}
		for _, m := range moves {
			dir, name := split(m.in.Path)
			there, err := p.index.first(ctx, p.index.db, isAt, dir, name)
			if err != nil {
				return err
			}
			if there != nil {
				holders[there.Path] = there.ID
			}
			holders[m.mine.Path] = m.mine.ID
		}
		steps, blocked := order(moves, holders)
		progress := false
		moves = nil
		var errs []error
		for _, m := range blocked {
			moves, errs = append(moves, m), append(errs, &blockedError{NameTaken, m.in.Path, true})
		}
		for _, s := range steps {
			if len(g.spots) > maxSpots {
				g.forget()
			}
			m := s.file
			now, there, err := p.index.row(ctx, p.index.db, m.mine.ID)
			if err != nil {
				return err
			}
			if !there {
				continue
			}
			m.mine = now
			var with *row
			if s.with != nil {
				if with, err = p.index.first(ctx, p.index.db, `id = ?`, s.with.mine.ID); err != nil {
					return err
				}
			}
			err = p.moveOne(ctx, g, m, with)
			if _, isBlocked := errors.AsType[*blockedError](err); isBlocked {
				moves, errs = append(moves, m), append(errs, err) // it may be free later
			} else if err != nil {
				if err := p.refuse(ctx, m.in, m.mine.Path, err); err != nil {
					return err
				}
			} else {
				progress = true
			}
		}
		if !progress {
			for i, m := range moves {
				if err := p.refuse(ctx, m.in, m.in.Path, errs[i]); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return nil
}

// moveOne moves a file to its path on the server. with is the one that's there, if they swap.
func (p *placer) moveOne(ctx context.Context, g *ground, m moving, with *row) error {
	from, old, err := g.place(m.mine.Path, false)
	if err != nil {
		return err
	}
	if err := p.isStill(from, old, m.mine.Stat); err != nil {
		return err
	}
	to, new, err := g.place(m.in.Path, true)
	blocked, isBlocked := errors.AsType[*blockedError](err)
	switch {
	case isBlocked && blocked.path == m.mine.Path: // the file becomes a folder, with itself in it
		return p.moveAside(ctx, g, m, nil, from, old, nil, "")
	case err != nil:
		return err
	case with == nil:
		p.step("compared")
		target := path.Join(to.path, new)
		found, err := to.find(new)
		if self, ownErr := from.find(old); err == nil && ownErr == nil && found != nil && (self == nil || !os.SameFile(self, found)) {
			err = &blockedError{NameTaken, target, found.Mode().IsRegular()}
		}
		if err == nil {
			err = p.isFree(ctx, to, target, nil, &m.mine)
		}
		if err == nil {
			if err = renameNew(from, to, old, new); errors.Is(err, fs.ErrExist) {
				err = &blockedError{NameTaken, target, true}
			}
		}
		if err != nil {
			return err
		}
		// Without a note: after a crash a look finds a move, and the server has that already.
		p.step("swapped")
		if err := flush(from, to); err != nil {
			return err
		}
		if err := p.saveMove(ctx, g, m.mine, to, new); err != nil {
			return err
		}
		return p.finish(ctx, m.in.ID)
	}
	if with.Path != path.Join(to.path, new) {
		return &blockedError{NameTaken, m.in.Path, true}
	}
	if err := p.isStill(to, new, with.Stat); err != nil {
		return err
	}
	p.step("compared")
	if p.loose {
		return p.moveAside(ctx, g, m, with, from, old, to, new)
	}
	if err := p.noteMove(ctx, m); err != nil {
		return err
	}
	if err := p.swapFiles(from.dir, to.dir, old, new); err != nil {
		return errors.Join(err, p.finishMove(ctx, g, m.in.ID))
	}
	p.step("swapped")
	if err := flush(from, to); err != nil {
		return err
	}
	return p.finishMove(ctx, g, m.in.ID)
}

func (p *placer) isStill(at *spot, name string, want Stat) error {
	found, err := at.find(name)
	if err == nil && !p.matches(found, want) {
		err = errChanged
	}
	return err
}

func (p *placer) noteMove(ctx context.Context, m moving) error {
	p.unsettled = true
	if err := p.index.note(ctx, p.index.db, m.in.ID, movingFile, putting{Stat: m.mine.Stat, Version: m.in.VersionID, Path: m.in.Path}); err != nil {
		return err
	}
	p.step("noted")
	return nil
}

// moveAside moves a file by way of .renao/incoming. Meanwhile with, if there is one, goes from
// to, where it's called new, to the place that got free.
func (p *placer) moveAside(ctx context.Context, g *ground, m moving, with *row, from *spot, old string, to *spot, new string) error {
	if err := p.noteMove(ctx, m); err != nil {
		return err
	}
	err := renameNew(from, g.incoming, old, m.in.VersionID+aside)
	if err == nil {
		p.step("aside")
		if with != nil {
			err = renameNew(to, from, new, old)
			p.step("swapped")
		}
	}
	if err == nil {
		err = flush(g.incoming, from)
	}
	return errors.Join(err, p.finishMove(ctx, g, m.in.ID))
}

// finishMove ends a move that was noted, however far it came. Two files can look the same but
// for their inodes, which not every drive keeps. So for a file in .renao/incoming, only what's
// free and what the table says counts.
func (p *placer) finishMove(ctx context.Context, g *ground, id int64) error {
	in, mine, err := p.noted(ctx, id)
	if err != nil {
		return err
	}
	left, err := g.incoming.find(in.Put.Version + aside)
	if err != nil {
		return err
	}
	switch {
	case left != nil && mine != nil:
		err = p.bringBack(ctx, g, in, *mine)
	case left != nil:
		err = p.bringOut(g, in.Put.Version+aside, in.Put.Path)
	case mine != nil && !p.loose:
		var at *spot
		var name string
		var found fs.FileInfo
		if at, name, err = g.place(in.Put.Path, false); err == nil {
			found, err = at.find(name)
		}
		if err != nil {
			err = nil // it didn't get there
		} else if p.is(found, in.Put.Stat) && path.Join(at.path, name) != mine.Path {
			err = p.saveMove(ctx, g, *mine, at, name)
		}
	}
	if err != nil {
		return err
	}
	if err := p.finish(ctx, id); err != nil {
		return err
	}
	p.unsettled = false
	return nil
}

// bringBack moves a file from .renao/incoming to where it goes, or back if that's still taken.
// The table comes first: with the file still in .renao, it's clear how far this came.
func (p *placer) bringBack(ctx context.Context, g *ground, in incoming, mine row) error {
	name := in.Put.Version + aside
	at, new, err := g.place(in.Put.Path, true)
	var found fs.FileInfo
	if err == nil {
		found, err = at.find(new)
	}
	if err != nil || found != nil {
		return p.bringOut(g, name, mine.Path)
	}
	if mine.Path != path.Join(at.path, new) {
		if err := p.saveMove(ctx, g, mine, at, new); err != nil {
			return err
		}
	}
	return p.bringOut(g, name, in.Put.Path)
}

// bringOut moves a file from .renao/incoming to the first of these paths that's free, or
// beside the last one.
func (p *placer) bringOut(g *ground, name string, to ...string) error {
	for _, target := range to {
		at, new, err := g.place(target, true)
		if err != nil {
			continue
		}
		if renameNew(g.incoming, at, name, new) == nil {
			return flush(at)
		}
	}
	return p.putBeside(g, name, to[len(to)-1])
}

// noted returns news that something is being done for, and the row of its file.
func (p *placer) noted(ctx context.Context, id int64) (in incoming, mine *row, err error) {
	list, err := p.index.incoming(ctx, p.index.db, `id = ?`, id)
	if err != nil || len(list) == 0 {
		return in, nil, errors.Join(err, sql.ErrNoRows)
	}
	mine, err = p.index.first(ctx, p.index.db, isOnServer, list[0].FileID)
	return list[0], mine, err
}

// saveMove saves that a file is at another place now. If the table has another one there, that
// one has this one's old place.
func (p *placer) saveMove(ctx context.Context, g *ground, mine row, at *spot, name string) error {
	spelled, err := at.spelled(name)
	if err != nil {
		spelled = name
	}
	was := mine.Path
	mine.Path = path.Join(at.path, spelled)
	if found, err := at.find(name); err == nil && p.matches(found, mine.Stat) {
		mine.Stat = statOf(found)
	}
	swapped := false
	err = p.index.atOnce(ctx, func(tx *sql.Tx) error {
		dir, name := split(mine.Path)
		there, err := p.index.first(ctx, tx, isAt, dir, name)
		if err != nil {
			return err
		}
		if swapped = there != nil && there.ID != mine.ID; swapped {
			// No file has this path, and it's only for a moment.
			if _, err := tx.ExecContext(ctx, `UPDATE files SET dir = '', name = '/' WHERE id = ?`, there.ID); err != nil {
				return err
			}
		}
		if _, err := p.index.placeRow(ctx, tx, mine); err != nil {
			return err
		}
		if err := p.index.release(ctx, tx, "", mine.ID); err != nil || !swapped {
			return err
		}
		there.Path = was
		if _, err := p.index.placeRow(ctx, tx, *there); err != nil {
			return err
		}
		if err := p.index.release(ctx, tx, "", there.ID); err != nil {
			return err
		}
		its, err := p.index.incoming(ctx, tx, isOnServer, there.ServerFile)
		if err != nil || len(its) == 0 {
			return err
		}
		return p.index.done(ctx, tx, its[0].ID, there)
	})
	if err != nil {
		return err
	}
	p.stale = true
	p.step("saved")
	if !swapped {
		g.removeEmpty(parent(was))
	}
	p.step("emptied")
	return nil
}

// remove deletes files that were deleted on the server. What was edited here stays, and so
// does a folder with anything else in it.
func (p *placer) remove(ctx context.Context, files []removing) error {
	if err := errors.Join(ctx.Err(), p.settled(ctx)); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	g, err := p.open()
	if err != nil {
		return err
	}
	defer g.close()
	for _, f := range files {
		if len(g.spots) > maxSpots {
			g.forget()
		}
		if err := p.removeOne(ctx, g, f); err != nil {
			if err := p.refuse(ctx, f.in, f.mine.Path, err); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *placer) removeOne(ctx context.Context, g *ground, f removing) error {
	at, name, err := g.place(f.mine.Path, false)
	if err != nil {
		return err
	}
	if err := p.isStill(at, name, f.mine.Stat); err != nil {
		return err
	}
	p.step("compared")
	p.unsettled = true
	put := putting{Stat: f.mine.Stat, Version: f.in.VersionID, Path: f.mine.Path}
	if err := p.index.note(ctx, p.index.db, f.in.ID, deleting, put); err != nil {
		return err
	}
	p.step("noted")
	err = renameNew(at, g.incoming, name, f.in.VersionID+aside)
	if err == nil {
		p.step("aside")
		err = flush(at, g.incoming)
	}
	if err != nil {
		return errors.Join(err, p.finishRemove(ctx, g, f.in.ID))
	}
	return p.finishRemove(ctx, g, f.in.ID)
}

// finishRemove ends a delete that was noted, however far it came.
func (p *placer) finishRemove(ctx context.Context, g *ground, id int64) error {
	in, mine, err := p.noted(ctx, id)
	if err != nil {
		return err
	}
	name := in.Put.Version + aside
	left, err := g.incoming.find(name)
	if err != nil {
		return err
	}
	switch {
	case left != nil && p.matches(left, in.Put.Stat):
		if err := g.incoming.root.Remove(name); err != nil {
			return err
		}
		p.step("removed")
	case left != nil: // somebody saved it in that instant
		if err := p.bringOut(g, name, in.Put.Path); err != nil {
			return err
		}
		p.unsettled = false
		return p.refuse(ctx, in, in.Put.Path, errChanged)
	default:
		at, name, err := g.place(in.Put.Path, false)
		var found fs.FileInfo
		if err == nil {
			found, err = at.find(name)
		}
		_, isBlocked := errors.AsType[*blockedError](err)
		if err == nil && found != nil || err != nil && !isBlocked && !errors.Is(err, fs.ErrNotExist) {
			// It didn't happen, or there's a new one, or nobody can tell. So it begins again.
			p.unsettled = false
			return p.finish(ctx, id)
		}
	}
	if err := p.index.atOnce(ctx, func(tx *sql.Tx) error {
		if mine != nil {
			if err := errors.Join(p.index.release(ctx, tx, "", mine.ID), p.index.removeRow(ctx, tx, mine.ID)); err != nil {
				return err
			}
		}
		return p.index.done(ctx, tx, id, nil)
	}); err != nil {
		return err
	}
	p.unsettled, p.stale = false, true
	p.step("saved")
	g.removeEmpty(parent(in.Put.Path))
	p.step("emptied")
	return nil
}

// recover brings to an end what was going on when the daemon stopped, or undoes it. It comes
// before the first look, which would take half of it for something that a person did.
func (p *placer) recover(ctx context.Context) error {
	list, err := p.index.incoming(ctx, p.index.db, selectDoing)
	if err != nil {
		return err
	}
	g, err := p.open()
	if err != nil {
		if len(list) == 0 && !errors.Is(err, errAway) {
			return nil // nobody can write there, but its files can still go up
		}
		return err
	}
	defer g.close()
	for _, in := range list {
		if len(g.spots) > maxSpots {
			g.forget()
		}
		slog.Info("finishing what was interrupted", "folder", p.folder.Path, "file", in.Put.Path, "doing", in.Doing)
		switch in.Doing {
		case puttingNew:
			err = p.recoverPut(ctx, g, in)
		case removingOld:
			err = p.removeOld(ctx, g, in.ID, in.Put.Version, in.Put.Stat, in.Put.Path)
		case movingFile:
			err = p.finishMove(ctx, g, in.ID)
		case deleting:
			err = p.finishRemove(ctx, g, in.ID)
		}
		if err != nil {
			return fmt.Errorf("finish what was interrupted with %s: %w", in.Put.Path, err)
		}
	}
	return p.clean(ctx, g)
}

func (p *placer) recoverPut(ctx context.Context, g *ground, in incoming) error {
	mine, err := p.index.first(ctx, p.index.db, isOnServer, in.FileID)
	if err != nil {
		return err
	}
	j := &putJob{finished: finished{in: in, mine: mine, stat: in.Put.Stat}, path: in.Put.Path}
	j.in.VersionID, j.in.ContentID, j.in.Executable = in.Put.Version, in.Put.ContentID, in.Put.Executable
	j.replaces = mine != nil && mine.Change != Deleted
	left, err := g.incoming.find(in.Put.Version)
	if err != nil {
		return err
	}
	if left != nil && (p.loose || p.matches(left, in.Put.Stat)) {
		return p.finish(ctx, in.ID) // it never happened, or it was undone
	}
	if j.at, j.name, err = g.place(in.Put.Path, false); err != nil {
		j.at = nil // its folder is gone by now, or closed
	}
	if j.old = left != nil; j.old && j.at != nil {
		found, _ := j.at.find(j.name)
		if j.replaces && !p.matches(left, mine.Stat) && p.matches(found, in.Put.Stat) {
			// Somebody saved the old one in that instant.
			if err := p.giveBack(g, in.Put.Version, j.at, j.name, in.Put.Stat); err != nil {
				return err
			}
			return p.finish(ctx, in.ID)
		}
	}
	// It was put there. Whatever happened to it since, the next look finds out.
	spots := []*spot{g.incoming}
	if j.at != nil {
		spots = append(spots, j.at)
	}
	if err := flush(spots...); err != nil {
		return err
	}
	if err := p.index.atOnce(ctx, func(tx *sql.Tx) error { return p.savePut(ctx, tx, g, j) }); err != nil || !j.old {
		return err
	}
	return p.removeOld(ctx, g, in.ID, in.Put.Version, mine.Stat, in.Put.Path)
}

// clean removes unfinished downloads that nobody needs anymore. What it doesn't know, it
// leaves alone.
func (p *placer) clean(ctx context.Context, g *ground) error {
	names, err := namesIn(g.incoming.root)
	if err != nil || len(names) == 0 {
		return err
	}
	list, err := p.index.incoming(ctx, p.index.db, `true`)
	if err != nil {
		return err
	}
	needed := map[string]bool{}
	for _, in := range list {
		needed[in.VersionID] = true
	}
	for _, versions := range p.underWay {
		for _, version := range versions {
			needed[version] = true
		}
	}
	for _, name := range names {
		if isVersion(name) && !needed[name] {
			if err := g.incoming.root.Remove(name); err != nil {
				slog.Warn("can't remove an old download", "folder", p.folder.Path, "err", err)
			}
		}
	}
	return nil
}

// isVersion says whether name can be the id of a version, and so a download.
func isVersion(name string) bool {
	return !strings.ContainsFunc(name, func(r rune) bool {
		return !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || r == '-')
	})
}
