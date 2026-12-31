package syncengine

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"
)

// longestSilence is the longest wait before listening again.
const longestSilence = time.Minute

// listener hears which libraries change, for all folders, over one connection.
type listener struct {
	server Server
	online func(bool) // is told whether the server can be reached

	mu      sync.Mutex
	folders map[string]map[*func(change int64)]bool // who wants to know, by library
	last    map[string]int64                        // what the server said last
	changed chan struct{}                           // closed and replaced when there are other libraries
}

func newListener(server Server) *listener {
	return &listener{server: server, online: func(bool) {}, folders: map[string]map[*func(int64)]bool{}, last: map[string]int64{}, changed: make(chan struct{})}
}

// add tells news the number of the library whenever that changes, and after each time that the
// connection was lost. news may not take long.
func (l *listener) add(library string, news func(change int64)) (remove func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.folders[library] == nil {
		l.folders[library] = map[*func(int64)]bool{}
		l.tell()
	}
	l.folders[library][&news] = true
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if delete(l.folders[library], &news); len(l.folders[library]) == 0 {
			delete(l.folders, library)
			l.tell()
		}
	}
}

func (l *listener) tell() {
	close(l.changed)
	l.changed = make(chan struct{})
}

// run listens until ctx ends.
func (l *listener) run(ctx context.Context, times timing) {
	longest := min(times.longestRetry, longestSilence)
	trouble := time.Duration(0)
	failed := false
	for ctx.Err() == nil {
		l.mu.Lock()
		libraries, changed := slices.Sorted(maps.Keys(l.folders)), l.changed
		l.mu.Unlock()
		if len(libraries) == 0 {
			failed = false
			l.online(true) // or there's no telling
			select {
			case <-ctx.Done():
			case <-changed:
			}
			continue
		}
		began := time.Now()
		answered, err := l.listen(ctx, libraries, changed)
		select {
		case <-ctx.Done():
			return
		case <-changed:
			trouble = 0
			continue
		default:
		}
		// Once is only a break, such as when the network changes.
		if failed && !answered {
			l.online(false)
		}
		failed = true
		if trouble == 0 || time.Since(began) > longest {
			slog.Warn("can't hear what changes for now", "err", err)
			trouble = times.retry
		} else {
			trouble = min(2*trouble, longest)
		}
		select {
		case <-ctx.Done():
		case <-changed:
		case <-time.After(trouble):
		}
	}
}

// listen has one connection, until it breaks, ctx ends or changed is closed. answered says whether
// the server said anything.
func (l *listener) listen(ctx context.Context, libraries []string, changed <-chan struct{}) (answered bool, err error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		select {
		case <-ctx.Done():
		case <-changed:
			stop()
		}
	}()
	err = l.server.Listen(ctx, libraries, func(library string, change int64) {
		if !answered {
			answered = true
			l.online(true)
		}
		l.hear(library, change)
	})
	return answered || errors.Is(err, ErrNotThere) || errors.Is(err, ErrInvalid), err
}

func (l *listener) hear(library string, change int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if change < l.last[library] {
		slog.Warn("the server is at an older change than before", "library", library, "change", change, "before", l.last[library])
	}
	l.last[library] = change
	for news := range l.folders[library] {
		(*news)(change)
	}
}
