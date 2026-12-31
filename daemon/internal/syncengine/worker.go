package syncengine

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// workers are what uploads and downloads in one folder. Any of them can make room for another,
// so all are told when there may be more to do.
type workers struct {
	mu   sync.Mutex
	wake []chan struct{}
}

// add returns a channel that says so.
func (w *workers) add() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	wake := make(chan struct{}, 1)
	w.wake = append(w.wake, wake)
	return wake
}

func (w *workers) tell() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, wake := range w.wake {
		signal(wake)
	}
}

func signal(to chan struct{}) {
	select {
	case to <- struct{}{}:
	default:
	}
}

// job is what a worker does.
type job struct {
	what string // such as "upload"
	who  any    // the worker, for traffic
	lane *lane
	wake <-chan struct{} // there may be more to do
	news <-chan struct{} // the server is there, which ends a wait after trouble. Nil if it can't say

	// everything works until there's nothing left, or something fails. progress says whether
	// anything worked.
	everything func(ctx context.Context) (progress bool, err error)
	// retryAt returns when something is next worth another try, in seconds, or 0.
	retryAt func(ctx context.Context) (int64, error)
}

// work does whatever there is, whenever it's woken, until ctx ends. While
// it's paused it does nothing, and carries on afterwards where it stopped.
func (e *engine) work(ctx context.Context, j job) {
	trouble := time.Duration(0)
	for {
		if !e.pause.over(ctx) {
			return
		}
		running, stop := e.pause.until(ctx)
		progress, err := j.everything(running)
		paused := running.Err() != nil
		stop()
		e.traffic.rest(j.who)
		j.lane.rest()
		if ctx.Err() != nil {
			return
		}
		if paused {
			e.count(ctx)
			trouble = 0
			continue
		}
		var again <-chan time.Time
		wake := j.wake
		if err != nil {
			if trouble == 0 || progress {
				slog.Warn("can't "+j.what+" for now", "folder", e.folder.Path, "err", err)
				trouble = e.times.retry
			} else {
				trouble = min(2*trouble, e.times.longestRetry)
			}
			// More to do wouldn't help.
			wake, again = nil, time.After(trouble)
		} else {
			trouble = 0
			if at, err := j.retryAt(ctx); err == nil && at > 0 {
				// Not at once, because it may be for another worker.
				again = time.After(max(time.Until(time.Unix(at, 0)), e.times.retry))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-j.news:
		case <-again:
		}
	}
}

// count updates the state after a pause began, which may have cut that off.
func (e *engine) count(ctx context.Context) {
	e.table.Lock()
	defer e.table.Unlock()
	if err := e.tell(ctx, true); err != nil && ctx.Err() == nil {
		slog.Warn("can't count what's left", "folder", e.folder.Path, "err", err)
	}
}
