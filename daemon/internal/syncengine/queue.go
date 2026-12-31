package syncengine

import (
	"strings"
	"sync"
	"time"
)

const (
	// maxFiles is how many paths can wait before files make way for the folders they're
	// in. Copying a big folder would fill the memory otherwise.
	maxFiles = 1000
	// maxPaths is how many can wait at all. With more, it's simpler to look at everything.
	maxPaths = 10_000
)

// queue is what to look at, and when. Safe for concurrent use.
//
// A path that ends in / stands for what's directly in that folder, so / is the top. One
// that doesn't can be a folder too, and then it stands for everything in it.
type queue struct {
	quiet   time.Duration // how long to leave a file alone after a change
	longest time.Duration // how long to wait for a file that keeps changing
	wake    chan struct{}

	mu      sync.Mutex
	due     time.Time       // for added and all. Zero if there's nothing
	added   map[string]wait // without due
	all     bool
	busy    map[string]wait // files that were still changing
	taken   map[string]wait // what's being looked at now
	takenAt time.Time
	folders bool // files make way for their folders, until the next take
}

type wait struct {
	since, due time.Time
	last       time.Duration
	file       bool // it's known to be one
}

func newQueue(quiet, longest time.Duration) *queue {
	return &queue{
		quiet:   quiet,
		longest: longest,
		wake:    make(chan struct{}, 1),
		added:   map[string]wait{},
		busy:    map[string]wait{},
	}
}

// add says that something happened at path, and that it may be a folder. The first one
// decides when it's looked at, so that events that never stop can't hold it up.
func (q *queue) add(path string, now time.Time) { q.put(path, false, now) }

// addFile is add for what's certainly a file.
func (q *queue) addFile(path string, now time.Time) { q.put(path, true, now) }

func (q *queue) put(path string, file bool, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.all {
		return
	}
	if w, waits := q.busy[path]; waits {
		w.file = w.file && file
		q.busy[path] = w
		return
	}
	if file && q.folders {
		path = folderOf(path)
	}
	w, waits := q.added[path]
	if !waits {
		w = wait{since: now, last: q.quiet, file: file}
	}
	w.file = w.file && file
	q.added[path] = w
	q.soon(now.Add(q.quiet))
	q.limit()
}

// addAll says that everything has to be looked at.
func (q *queue) addAll(now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.all = true
	q.soon(now.Add(q.quiet))
}

func (q *queue) soon(due time.Time) {
	if q.due.IsZero() {
		q.due = due
		select {
		case q.wake <- struct{}{}:
		default:
		}
	}
}

// limit keeps what waits small.
func (q *queue) limit() {
	if len(q.added)+len(q.busy) > maxFiles && !q.folders {
		q.folders = true
		q.added, q.busy = fold(q.added), fold(q.busy)
	}
	if len(q.added)+len(q.busy) > maxPaths {
		q.all = true
		clear(q.added)
		clear(q.busy)
	}
}

// fold puts the folders of files in their place. A new map, because one that was big
// keeps its memory.
func fold(waits map[string]wait) map[string]wait {
	folded := map[string]wait{}
	for path, w := range waits {
		if w.file && !strings.HasSuffix(path, "/") {
			path = folderOf(path)
		}
		join(folded, path, w)
	}
	return folded
}

// join adds w, or makes the one that's there due as soon as either of them.
func join(waits map[string]wait, path string, w wait) {
	if other, ok := waits[path]; ok {
		w = wait{since: earlier(w.since, other.since), due: earlier(w.due, other.due), last: min(w.last, other.last),
			file: w.file && other.file}
	}
	waits[path] = w
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// folderOf returns the path that stands for what's directly in the same folder.
func folderOf(path string) string { return parent(path) + "/" }

// take returns what's due. Call finish afterwards.
func (q *queue) take(now time.Time) (paths []string, all bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	due := !q.due.IsZero() && !q.due.After(now)
	all = due && q.all
	q.taken, q.takenAt = map[string]wait{}, now
	for path, w := range q.busy {
		if _, again := q.added[path]; all || !w.due.After(now) || due && again {
			q.taken[path] = w
			delete(q.busy, path)
		}
	}
	if due {
		for path, w := range q.added {
			if before, ok := q.taken[path]; ok {
				w.since = before.since
			}
			q.taken[path] = w
		}
		clear(q.added)
		q.all, q.due = false, time.Time{}
	}
	if len(q.added) == 0 {
		q.folders = false
	}
	if all {
		return nil, true
	}
	for path := range q.taken {
		paths = append(paths, path)
	}
	return paths, false
}

// finish ends the last take. The files in again were still changing, and wait twice
// as long as before, unless they were only taken early because of others.
func (q *queue) finish(again []string, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, path := range again {
		w, ok := q.taken[path]
		if _, waits := q.busy[path]; waits && !ok {
			continue // it was only seen because of others in its folder
		}
		if ok {
			if q.takenAt.Sub(w.since) >= q.quiet {
				w.last *= 2
			}
		} else {
			w = wait{since: now, last: q.quiet}
			if folder, ok := q.taken[folderOf(path)]; ok {
				w.since = folder.since
			}
		}
		w.file = true
		w.due = now.Add(w.last)
		if end := w.since.Add(q.longest); w.due.After(end) {
			w.due = end
		}
		if soon := now.Add(q.quiet); w.due.Before(soon) { // or it would look without rest
			w.due = soon
		}
		if added, ok := q.added[path]; ok { // or it would be looked at too early
			w.file = added.file
			delete(q.added, path)
		}
		if q.folders && w.file && !strings.HasSuffix(path, "/") {
			path = folderOf(path)
		}
		join(q.busy, path, w)
		q.limit()
	}
	q.taken = nil
	if q.all {
		q.soon(now.Add(5 * q.quiet))
	}
}

// tired says whether a path that was taken, or its folder, has been changing for too
// long to wait.
func (q *queue) tired(path string, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	w, ok := q.taken[path]
	if !ok {
		w, ok = q.taken[folderOf(path)]
	}
	return ok && now.Sub(w.since) >= q.longest
}

// next returns when something is due.
func (q *queue) next() (at time.Time, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	at = q.due
	for _, w := range q.busy {
		if at.IsZero() || w.due.Before(at) {
			at = w.due
		}
	}
	return at, !at.IsZero()
}

// changed gets a value when next may be sooner than it was.
func (q *queue) changed() <-chan struct{} { return q.wake }
