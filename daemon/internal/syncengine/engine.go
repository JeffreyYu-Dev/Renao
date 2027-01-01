// Package syncengine notices what changes in the chosen folders, uploads that, and downloads
// what changes elsewhere.
//
// It remembers what every file looked like, and compares that with what's there.
// Events only say where to look, because they get lost, and none come while the
// daemon is off.
package syncengine

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Folder is one to sync.
type Folder struct {
	ID     int64
	Path   string
	Marker string // see MakeMarker
	// Library is what it is on the server. Without one, nothing is uploaded or downloaded.
	Library string
}

// Phase is what an engine is doing.
type Phase int

const (
	Looking  Phase = iota // at everything, for the first time
	Watching              // knows what changed, and hears of more
	Away                  // the folder isn't there
)

// State is how things are with a folder.
type State struct {
	Folder     Folder
	Phase      Phase
	Changes    int // files that aren't on the server as they are here, or that have two edits
	Skipped    int // links and other things that can't sync
	Unreadable int // folders that the daemon isn't allowed in

	// Changes that can't be uploaded for now.
	Outdated  int // the file has two edits, or was changed on another computer first
	NameTaken int // another file has that name on the server
	Failing   int // the file can't be read, is too large or has no room on the server, or its upload fails

	ToDownload      int   // files that the server has and this computer doesn't
	ToDownloadBytes int64 // what's left of them
	NotDownloaded   int   // files that can't be downloaded for now

	ToUploadBytes int64 // of files that aren't on the server yet, and don't wait

	syncedAt int64 // when a file was last uploaded or downloaded, in seconds
	revision int64 // counts whenever Changes or Finished may have something new
}

// timing is how long an engine waits for things.
type timing struct {
	quiet      time.Duration // after a change to a file
	longest    time.Duration // for a file that keeps changing
	marker     time.Duration // between checks that the folder is there
	everything time.Duration // between looks at everything
	unwatched  time.Duration // the same, if there are no events

	retry        time.Duration // after an upload or a download failed. Then twice as long each time
	longestRetry time.Duration
}

var usual = timing{
	quiet:        2 * time.Second,
	longest:      5 * time.Minute,
	marker:       30 * time.Second,
	everything:   6 * time.Hour,
	unwatched:    10 * time.Minute,
	retry:        time.Second,
	longestRetry: 5 * time.Minute,
}

// tellEvery is the least time between two counts of what's left while there's work. With
// many files, counting takes a while.
const tellEvery = time.Second

// manyFiles is how many a look has to compare before its memory is worth freeing.
const manyFiles = 1000

var errAway = errors.New("the folder isn't there")

// engine syncs one folder.
type engine struct {
	folder Folder
	index  index
	times  timing
	report func(State)
	batch  int
	gone   <-chan struct{} // closed when the folder goes away. Nil without a watcher
	looked func()          // for tests, whenever what was found is about to be used
	step   func(string)    // for tests, after each step of an upload or a download

	uploads   *uploads   // nil if nothing is uploaded
	downloads *downloads // nil if nothing is downloaded
	workers   *workers   // of both
	pause     *pause     // for both
	traffic   *traffic   // of both

	// swap and free, but for tests.
	swapFiles func(from, to *os.File, old, new string) error
	freeSpace func(dir *os.File) (int64, error)

	// table is held during a whole look, and while what the server said is read or saved.
	// Until a look ends, a file that moved can be in the table as added. While files are
	// uploaded, it also guards what's below up to underWay.
	table   sync.Mutex
	state   State
	leftOut leftOut
	looks   int       // that have ended
	told    time.Time // when the state was last counted
	stale   bool      // and whether something was uploaded or downloaded since
	// While the server is asked what's new: what it answered meanwhile about files, by their id there.
	answered map[string]int64
	// Something that a download did on disk may not be finished, so that comes first.
	unsettled bool
	probed    bool        // whether the next one is known
	loose     bool        // the drive can't swap files, and may not keep inodes either
	fileMode  fs.FileMode // what new files get here
	// The versions that a download is putting together. The news may be about newer ones by now.
	underWay map[*downloader][]string
	// The copies that are being made in .renao/incoming.
	copying map[string]bool

	looker looker
	queue  *queue

	asks   asks                     // what others want it to do
	closed atomic.Pointer[[]string] // the folders in it that can't be read, for others

	compared int // files in the last look
}

func newEngine(db *sql.DB, folder Folder, times timing, report func(State)) *engine {
	return &engine{
		folder: folder,
		index:  index{db: db, folder: folder.ID},
		times:  times,
		report: report,
		batch:  batchSize,
		looked: func() {},
		step:   func(string) {},

		swapFiles: swap,
		freeSpace: free,
		fileMode:  0o644,
		underWay:  map[*downloader][]string{},
		copying:   map[string]bool{},
		workers:   &workers{},
		pause:     newPause(),
		traffic:   newTraffic(),
		unsettled: true,

		looker:  looker{root: folder.Path, quiet: times.quiet},
		queue:   newQueue(times.quiet, times.longest),
		asks:    asks{wake: make(chan struct{}, 1)},
		state:   State{Folder: folder},
		leftOut: newLeftOut(),
	}
}

// run syncs the folder whenever it's there, until ctx ends.
func (e *engine) run(ctx context.Context) {
	for ctx.Err() == nil {
		if HasMarker(e.folder.Path, e.folder.Marker) {
			e.sync(ctx)
			continue
		}
		if e.state.Phase != Away {
			slog.Warn("the folder isn't there", "folder", e.folder.Path)
			e.state.Phase = Away
			e.report(e.state)
		}
		select {
		case <-ctx.Done():
		case <-time.After(e.times.marker):
		}
	}
}

// sync looks at everything, and then at what changes, until the folder is away or
// ctx ends.
func (e *engine) sync(ctx context.Context) {
	e.state.Phase = Looking
	e.report(e.state)
	e.queue = newQueue(e.times.quiet, e.times.longest)
	// First, so that nothing can happen between looking and watching.
	e.gone = nil
	watcher, err := newWatcher(e.folder.Path, e.queue)
	if err != nil {
		slog.Error("no events, looking now and then", "folder", e.folder.Path, "err", err)
		e.looker.listing = nil
	} else {
		defer watcher.close()
		slog.Info("watching", "folder", e.folder.Path)
		e.looker.listing = watcher.add
		e.gone = watcher.gone
	}

	marker := time.NewTicker(e.times.marker)
	defer marker.Stop()
	timer := time.NewTimer(0)
	defer timer.Stop()
	everything := time.Now()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	started := false
	e.workers = &workers{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.gone:
			return // even if it's back already, because the watcher stays behind
		case <-marker.C:
			if !HasMarker(e.folder.Path, e.folder.Marker) {
				return
			}
			continue
		case <-e.queue.changed():
		case <-e.asks.wake:
			if err := e.answerAsks(ctx); err != nil && ctx.Err() == nil {
				slog.Error("try files again", "folder", e.folder.Path, "err", err)
			}
		case <-timer.C:
			now := time.Now()
			paths, all := e.queue.take(now)
			if !now.Before(everything) {
				all = true
			}
			again, err := e.look(ctx, paths, all)
			if errors.Is(err, errAway) || ctx.Err() != nil {
				return
			}
			if err != nil {
				slog.Error("look for changes", "folder", e.folder.Path, "err", err)
				everything = time.Now().Add(e.times.marker)
			} else if all {
				every := e.times.everything
				if watcher == nil || !watcher.complete() {
					every = e.times.unwatched
				}
				everything = time.Now().Add(every)
			}
			if e.compared > manyFiles {
				// That took a lot of memory for a moment, and Go would keep it for minutes.
				debug.FreeOSMemory()
			}
			e.queue.finish(again, time.Now())
			if err == nil {
				if !started && e.folder.Library != "" {
					// Only now, because before the first look the table may be long out of date.
					started = true
					var waits []func()
					if e.uploads != nil {
						waits = append(waits, e.uploads.start(ctx, e))
					}
					if e.downloads != nil {
						waits = append(waits, e.downloads.start(ctx, e))
					}
					defer func() {
						stop()
						for _, wait := range waits {
							wait()
						}
					}()
				}
				e.workers.tell()
			}
		}
		next := everything
		if at, ok := e.queue.next(); ok && at.Before(next) {
			next = at
		}
		timer.Reset(time.Until(next))
	}
}

// look updates the table with what's in the folder, at paths or everywhere. It
// returns the paths that have to be looked at again later.
func (e *engine) look(ctx context.Context, paths []string, all bool) (again []string, err error) {
	if len(paths) == 0 && !all {
		return nil, nil
	}
	e.table.Lock()
	defer e.table.Unlock()
	e.compared = 0
	if err := (&placer{e}).settled(ctx); err != nil {
		return nil, err // or the look would take half a download for an edit
	}
	c := comparison{index: e.index, check: e.here, batch: e.batch}
	left := newLeftOut()
	if !all {
		left = e.leftOut.clone()
	}
	visit := func(l listing) error {
		e.looked()
		if !all {
			left.forget(l)
		}
		left.add(l)
		if l.unreadable {
			return nil
		}
		e.compared += len(l.entries)
		e.takeTired(l)
		return c.add(ctx, l)
	}
	if all {
		err = e.looker.all(ctx, visit)
	} else {
		err = e.looker.at(ctx, paths, visit)
	}
	if err == nil {
		err = c.finish(ctx)
	}
	// If it went away meanwhile, that explains any error.
	if away := e.here(); away != nil {
		return nil, away
	}
	if err == nil && (all || c.touched) {
		err = e.index.releaseAll(ctx) // it may have been what others waited for
	}
	if err != nil {
		return nil, err
	}
	if c.touched || !maps.Equal(e.leftOut.unreadable, left.unreadable) {
		e.stale = true
	}
	e.leftOut = left
	e.looks++
	return c.again, e.update(ctx)
}

// here returns errAway if the folder isn't there. Then what was found may be wrong.
func (e *engine) here() error {
	e.looked()
	select {
	case <-e.gone:
		return errAway // even if it's back already
	default:
	}
	if !HasMarker(e.folder.Path, e.folder.Marker) {
		return errAway
	}
	return nil
}

// awayOr returns errAway if the folder isn't there, because that explains err.
func (e *engine) awayOr(err error) error {
	if !HasMarker(e.folder.Path, e.folder.Marker) {
		return errAway
	}
	return err
}

// takeTired takes files as they are if they've been changing for too long to wait.
func (e *engine) takeTired(l listing) {
	now := time.Now()
	for name, file := range l.entries {
		if file.busy && e.queue.tired(path.Join(l.dir, name), now) {
			file.busy = false
			l.entries[name] = file
		}
	}
}

// update reports the state if it's another one now.
func (e *engine) update(ctx context.Context) error {
	next := State{Folder: e.folder, Phase: Watching, Unreadable: len(e.leftOut.unreadable)}
	closed := slices.Sorted(maps.Keys(e.leftOut.unreadable))
	e.closed.Store(&closed)
	for _, n := range e.leftOut.skipped {
		next.Skipped += n
	}
	var err error
	if next.Changes, err = e.index.count(ctx); err != nil {
		return err
	}
	waiting, err := e.index.waiting(ctx)
	if err != nil {
		return err
	}
	if err := e.index.countTwoEdits(ctx, &next, waiting); err != nil {
		return err
	}
	next.Outdated, next.NameTaken = next.Outdated+waiting[Outdated], waiting[NameTaken]
	next.Failing = waiting[Unreadable] + waiting[TooLarge] + waiting[StorageFull] + waiting[Failing]
	if err := e.countNews(ctx, &next); err != nil {
		return err
	}
	if err := e.index.db.QueryRowContext(ctx, selectToUploadBytes, e.folder.ID).Scan(&next.ToUploadBytes); err != nil {
		return err
	}
	if next.syncedAt, err = e.index.syncedAt(ctx); err != nil {
		return err
	}
	if next.revision = e.state.revision; e.stale {
		next.revision++
	}
	e.told, e.stale = time.Now(), false
	if next != e.state {
		e.state = next
		e.report(next)
	}
	return nil
}

// tell updates the state after something was uploaded or downloaded, but not too often unless it's the
// last time.
func (e *engine) tell(ctx context.Context, last bool) error {
	if !e.stale || !last && time.Since(e.told) < tellEvery {
		return nil
	}
	return e.update(ctx)
}

// leftOut is what doesn't sync, by folder.
type leftOut struct {
	skipped    map[string]int
	unreadable map[string]bool
}

func newLeftOut() leftOut { return leftOut{map[string]int{}, map[string]bool{}} }

func (o leftOut) clone() leftOut { return leftOut{maps.Clone(o.skipped), maps.Clone(o.unreadable)} }

func (o leftOut) add(l listing) {
	if l.skipped > 0 {
		o.skipped[l.dir] = l.skipped
	}
	if l.unreadable {
		o.unreadable[l.dir] = true
	}
}

// forget forgets what's known about a folder that was listed again, and about folders
// that aren't in it anymore.
func (o leftOut) forget(l listing) {
	if l.unreadable {
		return
	}
	old := func(dir string) bool {
		inside, ok := within(l.dir, dir)
		name, _, _ := strings.Cut(inside, "/")
		return ok && (inside == "" || !l.entries[name].dir)
	}
	maps.DeleteFunc(o.skipped, func(dir string, _ int) bool { return old(dir) })
	maps.DeleteFunc(o.unreadable, func(dir string, _ bool) bool { return old(dir) })
}

// within returns p as seen from dir, which is "" itself.
func within(dir, p string) (string, bool) {
	if p == dir {
		return "", true
	}
	if dir == "" {
		return p, true
	}
	return strings.CutPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}
