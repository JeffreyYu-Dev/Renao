package syncengine

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"daemon/internal/chunks"
)

// newsAtOnce is how much news is dealt with before others may use the table.
const newsAtOnce = 500

// downloads is what all folders share to download files.
type downloads struct {
	server Server
	keys   Keys
	lanes  [2]*lane
	news   *listener
}

func newDownloads(server Server, keys Keys, limits Limits) *downloads {
	return &downloads{server: server, keys: keys, lanes: newLanes(limits), news: newListener(server)}
}

// start downloads what changes on the server until ctx ends, and wait returns once that's done.
func (d *downloads) start(ctx context.Context, e *engine) (wait func()) {
	var running sync.WaitGroup
	library, badID := uuid.Parse(e.folder.Library)
	receivers := [2]*receiver{}
	for i, lane := range d.lanes {
		receivers[i] = &receiver{downloader: newDownloader(e, d.server, library, chunks.Keys{}, lane),
			wake: e.workers.add(), news: make(chan struct{}, 1)}
	}
	running.Go(func() {
		keys, err := d.keys(ctx, e.folder.Library)
		if err = errors.Join(badID, err); err != nil {
			if ctx.Err() == nil {
				slog.Error("can't download", "folder", e.folder.Path, "err", err)
			}
			return
		}
		// First, so that nothing can change between asking and listening.
		remove := d.news.add(e.folder.Library, func(change int64) {
			for _, r := range receivers {
				r.latest.Store(change)
				signal(r.news)
			}
		})
		defer remove()
		var both sync.WaitGroup
		for _, r := range receivers {
			r.downloader.keys = keys
			both.Go(func() { r.run(ctx) })
		}
		both.Wait()
	})
	return running.Wait
}

// receiver downloads what changes elsewhere in one folder, large files or small ones. The one
// for small files also hears what's new, and moves and deletes files.
type receiver struct {
	*downloader
	wake   <-chan struct{}
	news   chan struct{}
	latest atomic.Int64 // the library's number, as far as the server said

	asked bool  // the server was asked what's new, for the first time
	upTo  int64 // and what latest was, the last time

	// A pass goes through all news about files that are here, some at a time.
	fresh   bool  // there may be something for another one
	passing bool  // one is going on
	after   int64 // and it has come this far
}

// run downloads whatever there is, whenever it's woken, until ctx ends.
func (r *receiver) run(ctx context.Context) {
	r.work(ctx, job{what: "download", who: r.downloader, lane: r.lane, wake: r.wake, news: r.news, retryAt: r.index.newsRetryAt,
		everything: func(ctx context.Context) (bool, error) {
			r.progress = false
			err := r.everything(ctx)
			return r.progress, err
		}})
}

// everything does all there is to do, until there's nothing left or something fails.
func (r *receiver) everything(ctx context.Context) error {
	r.fresh, r.passing = true, false
	for {
		more, err := r.round(ctx)
		if err == nil && more {
			continue
		}
		return errors.Join(err, r.rest(ctx, err == nil))
	}
}

// rest is for when there's nothing left to do, or not for now. If something failed, what has
// arrived is still under way.
func (r *receiver) rest(ctx context.Context, done bool) error {
	r.table.Lock()
	defer r.table.Unlock()
	if done {
		delete(r.underWay, r.downloader)
		r.arrived.Store(0)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := r.tidy(ctx); err != nil {
		slog.Debug("can't tidy up", "folder", r.folder.Path, "err", err) // the next time will do
	}
	return r.tell(ctx, true)
}

// tidy removes unfinished downloads that turned out not to be needed.
func (r *receiver) tidy(ctx context.Context) error {
	p := &placer{r.engine}
	if err := p.settled(ctx); err != nil {
		return err
	}
	g, err := openGround(r.folder)
	if err != nil {
		return err
	}
	defer g.close()
	return p.clean(ctx, g)
}

// round does the next thing there is to do, and says whether there may be more.
func (r *receiver) round(ctx context.Context) (more bool, err error) {
	select {
	case <-r.wake:
		r.fresh = true
	default:
	}
	if !r.lane.large {
		if err := r.ask(ctx); err != nil {
			return false, err
		}
	}
	if err := r.tryAgain(ctx); err != nil {
		return false, err
	}
	if !r.lane.large {
		if settled, err := r.settle(ctx); err != nil || !settled {
			return true, err
		}
	}
	files, err := r.claim(ctx)
	if err != nil || len(files) == 0 {
		return !r.lane.large && r.fresh, err
	}
	done, err := r.get(ctx, files)
	if err != nil {
		return false, err
	}
	return true, r.place(ctx, done)
}

// ask asks the server what's new, unless there's nothing.
func (r *receiver) ask(ctx context.Context) error {
	latest := r.latest.Load()
	if r.asked {
		heard, err := r.index.heard(ctx)
		if err != nil || latest <= max(heard, r.upTo) {
			return err
		}
	}
	for more := true; more; {
		var err error
		if more, err = r.hear(ctx, r.server, r.library.String()); err != nil {
			return err
		}
	}
	r.asked, r.upTo, r.fresh = true, latest, true
	r.workers.tell()
	return nil
}

// tryAgain lets news go on that waited long enough.
func (r *receiver) tryAgain(ctx context.Context) error {
	r.table.Lock()
	defer r.table.Unlock()
	any, err := r.index.releaseDue(ctx, time.Now())
	if any {
		r.fresh, r.stale = true, true
		r.workers.tell()
	}
	return err
}

// settle does some of what needs no download: first deletes, and then moves and whatever else
// there's to do about files that are here. It returns true once there's nothing left.
func (r *receiver) settle(ctx context.Context) (settled bool, err error) {
	if !r.passing {
		if !r.fresh {
			return true, nil
		}
		r.passing, r.fresh, r.after = true, false, 0
	}
	r.table.Lock()
	defer r.table.Unlock()
	p := &placer{r.engine}
	if err := p.settled(ctx); err != nil {
		return false, err
	}
	list, err := r.index.incoming(ctx, r.index.db, selectNewsDeleted, newsAtOnce)
	if err == nil && len(list) == 0 {
		if list, err = r.index.incoming(ctx, r.index.db, selectNewsKnown, r.after, newsAtOnce); len(list) > 0 {
			r.after = list[len(list)-1].ID
		}
	}
	if err != nil {
		return false, err
	}
	if len(list) == 0 {
		r.passing = false
		return !r.fresh, nil
	}
	var removes []removing
	var moves []moving
	if err := r.considerAll(ctx, func(tx *sql.Tx, g *ground) error {
		for _, in := range list {
			do, mine, err := r.consider(ctx, tx, g, &in)
			switch {
			case err != nil:
				return err
			case do == toDelete:
				removes = append(removes, removing{in, *mine})
			case do == toMove:
				moves = append(moves, moving{in, *mine})
			}
		}
		moves, err = r.withOthers(ctx, tx, g, moves)
		return err
	}); err != nil {
		return false, err
	}
	if len(removes)+len(moves) > 0 {
		r.changed()
	}
	if len(removes) > 0 {
		if err := p.remove(ctx, removes); err != nil {
			return false, err
		}
	}
	if len(moves) > 0 {
		if err := p.move(ctx, moves); err != nil {
			return false, err
		}
	}
	return false, r.tell(ctx, false)
}

// changed notes that something is different now, so there may be more to do for everyone.
func (r *receiver) changed() {
	r.progress, r.fresh, r.stale = true, true, true
	r.workers.tell()
}

// withOthers adds the moves of files that are in the way of these. Files that take each other's
// places have to be moved together.
func (r *receiver) withOthers(ctx context.Context, tx *sql.Tx, g *ground, moves []moving) ([]moving, error) {
	known := map[int64]bool{}
	for _, m := range moves {
		known[m.mine.ID] = true
	}
	for i := 0; i < len(moves); i++ {
		there, err := r.holder(ctx, tx, g, moves[i].in.Path)
		if err != nil {
			return nil, err
		}
		if there == nil || known[there.ID] || there.ServerFile == "" {
			continue
		}
		known[there.ID] = true
		list, err := r.index.incoming(ctx, tx, isOnServer, there.ServerFile)
		if err != nil {
			return nil, err
		}
		if len(list) == 0 || list[0].Deleted || list[0].Waiting != "" && list[0].Waiting != NameTaken {
			continue
		}
		do, mine, err := r.consider(ctx, tx, g, &list[0])
		if err != nil {
			return nil, err
		}
		if do == toMove {
			moves = append(moves, moving{list[0], *mine})
		}
	}
	return moves, nil
}

// considerAll opens the folder, to see how it spells paths, and saves all of what do does or
// nothing.
func (r *receiver) considerAll(ctx context.Context, do func(tx *sql.Tx, g *ground) error) error {
	g, err := openGround(r.folder)
	if err != nil {
		return err
	}
	defer g.close()
	return r.index.atOnce(ctx, func(tx *sql.Tx) error { return do(tx, g) })
}

// consider does what there is to do about news in the table. What's left is to move, delete or
// download mine, or nothing for now. in gets its path as it's spelled here.
func (r *receiver) consider(ctx context.Context, tx *sql.Tx, g *ground, in *incoming) (do action, mine *row, err error) {
	if len(g.spots) > maxSpots {
		g.forget()
	}
	if !in.Deleted {
		var ok bool
		if in.Path, ok = g.spell(in.Path); !ok {
			slog.Warn("no file may be there", "folder", r.folder.Path, "file", in.Path)
			r.stale = true
			return toWait, nil, r.index.hold(ctx, tx, in.ID, Unwritable, 0, retryAt(Unwritable, time.Now()))
		}
	}
	for {
		if mine, err = r.index.first(ctx, tx, isOnServer, in.FileID); err != nil {
			return toWait, nil, err
		}
		if mine == nil {
			if maybe, err := r.index.mayBeOurs(ctx, tx); err != nil {
				return toWait, nil, err
			} else if maybe {
				r.stale = true
				return toWait, nil, r.index.hold(ctx, tx, in.ID, Queued, 0, 0)
			}
		}
		var there *row
		if !in.Deleted && (mine == nil || mine.Change == Deleted) {
			if there, err = r.holder(ctx, tx, g, in.Path); err != nil {
				return toWait, nil, err
			}
		}
		do, next, why := decide(*in, mine, there)
		switch do {
		case toForget:
			r.stale = true
			_, err := tx.ExecContext(ctx, `DELETE FROM incoming WHERE id = ?`, in.ID)
			return do, mine, err
		case toWait:
			r.stale = true
			behind := int64(0)
			if there != nil {
				behind = there.ID
			}
			return do, mine, r.index.hold(ctx, tx, in.ID, why, behind, retryAt(why, time.Now()))
		case toRelabel:
			if next.ID == 0 {
				err = r.index.removeRow(ctx, tx, mine.ID)
			} else {
				err = r.index.setRow(ctx, tx, next)
			}
			if err = errors.Join(err, r.index.release(ctx, tx, "", mine.ID)); err != nil {
				return toWait, nil, err
			}
			r.changed()
		default:
			return do, mine, nil
		}
	}
}

// holder returns the row of the file that has the place p here, or nil.
func (r *receiver) holder(ctx context.Context, db executor, g *ground, p string) (*row, error) {
	dir, name := split(p)
	there, err := r.index.first(ctx, db, isAt, dir, name)
	if err != nil || there != nil {
		return there, err
	}
	at, name, err := g.place(p, false)
	if err != nil {
		return nil, nil // there's no such folder
	}
	if found, err := at.find(name); err != nil || found == nil {
		return nil, nil
	}
	if name, err = at.listed(name); err != nil { // it may be there in other capitals
		return nil, nil
	}
	return r.index.first(ctx, db, isAt, dir, name)
}

// claim returns what to download next: a large file, or as many small ones as fit in a batch.
func (r *receiver) claim(ctx context.Context) (files []wanted, err error) {
	r.table.Lock()
	defer r.table.Unlock()
	if err := (&placer{r.engine}).settled(ctx); err != nil {
		return nil, err
	}
	most := batchFiles
	if r.lane.large {
		most = 1
	}
	var size int64
	for after, done := int64(0), false; !done; {
		list, err := r.index.incoming(ctx, r.index.db, r.lane.toDownload(), after, batchFiles)
		if err != nil || len(list) == 0 {
			return files, err
		}
		if err := r.considerAll(ctx, func(tx *sql.Tx, g *ground) error {
			for _, in := range list {
				if done = len(files) == most || len(files) > 0 && size+in.Size > batchBytes; done {
					return nil
				}
				after = in.ID
				do, mine, err := r.consider(ctx, tx, g, &in)
				if err != nil {
					return err
				}
				if do == toMove {
					r.fresh = true // that comes first
				}
				if do == toDownload {
					files, size = append(files, wanted{in, mine}), size+in.Size
				}
			}
			return nil
		}); err != nil {
			return nil, err
		}
		done = done || len(files) > 0 && len(list) < batchFiles
	}
	return files, nil
}

// place puts what was downloaded in place, unless it isn't wanted there anymore. If there's a newer
// version by now, that one comes next. Or a file that's edited often would never arrive.
func (r *receiver) place(ctx context.Context, done []finished) error {
	r.table.Lock()
	defer r.table.Unlock()
	p := &placer{r.engine}
	if err := p.settled(ctx); err != nil {
		return err
	}
	var ready []finished
	if err := r.considerAll(ctx, func(tx *sql.Tx, g *ground) error {
		for _, f := range done {
			// Not by its number here. News about another file can have that by now.
			now, err := r.index.incoming(ctx, tx, `server_file = ?`, f.in.FileID)
			if err != nil {
				return err
			}
			if len(now) == 0 {
				continue
			}
			do, mine, err := r.consider(ctx, tx, g, &now[0])
			if err != nil {
				return err
			}
			if do == toMove {
				r.fresh = true
			}
			if do == toDownload {
				in := now[0]
				in.VersionID, in.ContentID, in.Executable, in.Size, in.ModifiedNS =
					f.in.VersionID, f.in.ContentID, f.in.Executable, f.in.Size, f.in.ModifiedNS
				ready = append(ready, finished{in: in, mine: mine, stat: f.stat})
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if len(ready) > 0 {
		if err := p.put(ctx, ready); err != nil {
			return err
		}
	}
	r.arrived.Store(0)
	r.progress, r.stale = true, true
	return r.tell(ctx, false)
}

// spell returns p as this disk spells its folders, as far as they exist. A file's own
// capitals can change, so they stay. ok is false if no file may be there.
func (g *ground) spell(p string) (spelled string, ok bool) {
	at, name, err := g.place(p, false)
	if err == nil {
		return path.Join(at.path, name), true
	}
	if blocked, is := errors.AsType[*blockedError](err); is && blocked.path == "" {
		return p, false
	}
	for dir, rest := parent(p), path.Base(p); dir != ""; dir, rest = parent(dir), path.Join(path.Base(dir), rest) {
		if at, err := g.reach(dir, false); err == nil {
			return path.Join(at.path, rest), true
		}
	}
	return p, true
}
