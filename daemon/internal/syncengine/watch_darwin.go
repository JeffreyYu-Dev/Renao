package syncengine

import (
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/rjeczalik/notify"
)

// eventBuffer is how many events can wait. The library drops those that don't fit.
const eventBuffer = 1024

// lostEvents say that others were lost. The library keeps them to itself unless it's
// asked for them.
var lostEvents = []notify.Event{
	notify.FSEventsMustScanSubDirs, notify.FSEventsUserDropped, notify.FSEventsKernelDropped,
}

// watcher tells a queue about whatever changes in a folder.
type watcher struct {
	*rootWatcher
	events chan notify.EventInfo
	done   chan struct{}
}

func newWatcher(root string, q *queue) (*watcher, error) {
	// Events come with the real path.
	root, err := realPath(root)
	if err != nil {
		return nil, err
	}
	folder, err := newRootWatcher(root)
	if err != nil {
		return nil, err
	}
	w := &watcher{rootWatcher: folder, events: make(chan notify.EventInfo, eventBuffer), done: make(chan struct{})}
	kinds := append([]notify.Event{notify.All, notify.FSEventsChangeOwner}, lostEvents...)
	if err := notify.Watch(filepath.Join(root, "..."), w.events, kinds...); err != nil {
		folder.close()
		return nil, err
	}
	go w.run(root, q)
	return w, nil
}

// run does nothing but fill the queue, so that the buffer rarely fills up.
func (w *watcher) run(root string, q *queue) {
	for {
		select {
		case <-w.done:
			return
		case event := <-w.events:
			full := len(w.events) >= eventBuffer-1
			p, inside := within(root, event.Path())
			switch {
			case full || !inside || lost(event.Event()):
				q.addAll(time.Now())
			case slices.Contains(strings.Split(p, "/"), hidden):
			case isFile(event):
				q.addFile(p, time.Now())
			default:
				q.add(p, time.Now())
			}
		}
	}
}

func (w *watcher) close() {
	notify.Stop(w.events)
	close(w.done)
	w.rootWatcher.close()
}

// add does nothing, because macOS watches everything in a folder at once.
func (w *watcher) add(string) {}

// complete says whether all of the folder is being watched.
func (w *watcher) complete() bool { return true }

func lost(event notify.Event) bool { return slices.Contains(lostEvents, event) }

// isFile says whether an event is certainly about a file. macOS joins events, so one can
// be about a file and the folder that took its place.
func isFile(event notify.EventInfo) bool {
	e, ok := event.Sys().(*notify.FSEvent)
	return ok && e.Flags&uint32(notify.FSEventsIsFile) != 0 && e.Flags&uint32(notify.FSEventsIsDir) == 0
}
