package syncengine

import (
	"sync"
	"time"
)

// maxPaths is how many paths can wait. With more, it's simpler to look at everything.
const maxPaths = 10_000

// queue is what to look at, and when. Safe for concurrent use.
type queue struct {
	quiet   time.Duration // how long to leave a file alone after a change
	longest time.Duration // how long to wait for a file that keeps changing
	wake    chan struct{}

	mu    sync.Mutex
	due   time.Time            // for added and all. Zero if there's nothing
	added map[string]time.Time // and when
	all   bool
	busy  map[string]wait // files that were still changing
	taken map[string]wait // what's being looked at now
}

type wait struct {
	since, due time.Time
	last       time.Duration
}

func newQueue(quiet, longest time.Duration) *queue {
	return &queue{
		quiet:   quiet,
		longest: longest,
		wake:    make(chan struct{}, 1),
		added:   map[string]time.Time{},
		busy:    map[string]wait{},
	}
}

// add says that something happened at path. The first one decides when it's looked
// at, so that events that never stop can't hold it up.
func (q *queue) add(path string, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, waits := q.busy[path]; waits || q.all {
		return
	}
	if _, waits := q.added[path]; waits {
		return
	}
	q.added[path] = now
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

func (q *queue) limit() {
	if len(q.added)+len(q.busy) > maxPaths {
		q.all = true
		clear(q.added)
		clear(q.busy)
	}
}

// take returns what's due. Call finish afterwards.
func (q *queue) take(now time.Time) (paths []string, all bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	due := !q.due.IsZero() && !q.due.After(now)
	all = due && q.all
	q.taken = map[string]wait{}
	for path, w := range q.busy {
		if all || !w.due.After(now) {
			q.taken[path] = w
			delete(q.busy, path)
		}
	}
	if due {
		for path, since := range q.added {
			q.taken[path] = wait{since: since, last: q.quiet}
		}
		clear(q.added)
		q.all, q.due = false, time.Time{}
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
// as long as before.
func (q *queue) finish(again []string, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, path := range again {
		w, ok := q.taken[path]
		if ok {
			w.last *= 2
		} else {
			w = wait{since: now, last: q.quiet}
		}
		w.due = now.Add(w.last)
		if end := w.since.Add(q.longest); w.due.After(end) {
			w.due = end
		}
		q.busy[path] = w
		delete(q.added, path) // or it would be looked at too early
	}
	q.taken = nil
	if q.limit(); q.all {
		q.soon(now.Add(5 * q.quiet))
	}
}

// tired says whether a path that was taken has been changing for too long to wait.
func (q *queue) tired(path string, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	w, ok := q.taken[path]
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
