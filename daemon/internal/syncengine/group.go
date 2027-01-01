package syncengine

import (
	"context"
	"database/sql"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"
)

const (
	// reportEvery is the least time between two reports to someone who watches.
	reportEvery = 250 * time.Millisecond
	// changesAtOnce is how many changes are read from the table at a time.
	changesAtOnce = 500
)

// Group syncs all chosen folders. It's safe for concurrent use.
type Group struct {
	db        *sql.DB
	server    Server // nil without one
	uploads   *uploads
	downloads *downloads
	times     timing
	pause     *pause
	traffic   *traffic
	opened    string                            // where versions go that somebody opens
	freeSpace func(dir *os.File) (int64, error) // free, but for tests
	choosing  sync.Mutex                        // held while a setting changes

	mu          sync.Mutex
	states      []State       // nil until the folders are known
	changed     chan struct{} // closed and replaced at every change
	paused      bool
	uploadLimit int64
	offline     bool
	revision    int64
	engines     map[int64]*engine // that run, by folder
}

// Overview is how syncing goes on this computer.
type Overview struct {
	Folders []State
	Paused  bool // nothing is uploaded or downloaded until somebody ends that
	// UploadLimit is how many bytes a second all uploads together may send. 0 is no limit.
	UploadLimit int64
	Offline     bool      // the server can't be reached
	SyncedAt    time.Time // when a file was last uploaded or downloaded, or zero

	Transfers                  []Transfer // the largest files that are on their way
	UploadSpeed, DownloadSpeed int64      // in bytes a second, or 0 if it's not known

	// Revision is another one whenever Changes or Finished may have something new.
	Revision int64
}

func (o Overview) equal(other Overview) bool {
	folders := slices.Equal(o.Folders, other.Folders)
	o.Folders, other.Folders = nil, nil
	return folders && reflect.DeepEqual(o, other)
}

// NewGroup returns a Group that remembers files in db, and keeps them the same as on server.
// Without a server it only notices what changes.
func NewGroup(db *sql.DB, server Server, keys Keys, limits Limits) *Group {
	g := &Group{db: db, server: server, times: usual, pause: newPause(), traffic: newTraffic(), changed: make(chan struct{}), engines: map[int64]*engine{}, freeSpace: free}
	if server != nil {
		g.uploads, g.downloads = newUploads(server, keys, limits), newDownloads(server, keys, limits)
		g.downloads.news.online = g.setOnline
	}
	g.traffic.tell = func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.tell()
	}
	g.recall(limits)
	return g
}

// Run syncs whichever folders came last, until the channel closes.
func (g *Group) Run(ctx context.Context, folders <-chan []Folder) {
	if g.downloads != nil {
		listening, stop := context.WithCancel(ctx)
		var done sync.WaitGroup
		done.Go(func() { g.downloads.news.run(listening, g.times) })
		defer func() {
			stop()
			done.Wait()
		}()
	}
	running := map[Folder]func(){} // and how to stop them
	for list := range folders {
		for folder, stop := range running {
			if !slices.Contains(list, folder) {
				stop()
				delete(running, folder)
			}
		}
		g.arrange(list)
		for _, folder := range list {
			if running[folder] == nil {
				running[folder] = g.start(ctx, folder)
			}
		}
	}
	for _, stop := range running {
		stop()
	}
}

// start runs an engine. stop returns once it's done.
func (g *Group) start(ctx context.Context, folder Folder) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	e := newEngine(g.db, folder, g.times, g.report)
	e.uploads, e.downloads, e.pause, e.traffic = g.uploads, g.downloads, g.pause, g.traffic
	g.mu.Lock()
	g.engines[folder.ID] = e
	g.mu.Unlock()
	go func() {
		defer close(done)
		e.run(ctx)
	}()
	return func() {
		cancel()
		<-done
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.engines[folder.ID] == e {
			delete(g.engines, folder.ID)
		}
	}
}

// arrange puts the states in the order of folders, and forgets others.
func (g *Group) arrange(folders []Folder) {
	g.mu.Lock()
	defer g.mu.Unlock()
	states := make([]State, len(folders))
	for i, folder := range folders {
		states[i] = State{Folder: folder}
		if at := g.at(folder); at >= 0 {
			states[i] = g.states[at]
		}
	}
	g.states = states
	g.revision++
	g.tell()
}

func (g *Group) report(state State) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if at := g.at(state.Folder); at >= 0 {
		if g.states[at].revision != state.revision {
			g.revision++
		}
		g.states[at] = state
		g.tell()
	}
}

func (g *Group) at(folder Folder) int {
	return slices.IndexFunc(g.states, func(s State) bool { return s.Folder == folder })
}

func (g *Group) tell() {
	close(g.changed)
	g.changed = make(chan struct{})
}

func (g *Group) current() ([]State, <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.states), g.changed
}

func (g *Group) overview() (Overview, <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := Overview{Folders: slices.Clone(g.states), Paused: g.paused, UploadLimit: g.uploadLimit, Offline: g.offline, Revision: g.revision}
	latest := int64(0)
	for i, state := range now.Folders {
		latest = max(latest, state.syncedAt)
		now.Folders[i].revision, now.Folders[i].syncedAt = 0, 0 // they're in the whole
	}
	if latest > 0 {
		now.SyncedAt = time.Unix(latest, 0)
	}
	g.traffic.report(&now)
	return now, g.changed
}

func (g *Group) setOnline(online bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.offline == online {
		g.offline = !online
		g.tell()
	}
}

// Watch sends how it goes, once the folders are known, and again whenever that changes,
// but not too often. A slow reader misses what happened in between, but always gets
// the latest. The channel closes when ctx ends.
func (g *Group) Watch(ctx context.Context) <-chan Overview {
	out := make(chan Overview)
	go func() {
		defer close(out)
		var last *Overview
		for {
			now, changed := g.overview()
			if now.Folders != nil && (last == nil || !now.equal(*last)) {
				select {
				case <-ctx.Done():
					return
				case <-changed:
					continue
				case out <- now:
					last = &now
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(reportEvery):
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
			}
		}
	}()
	return out
}
