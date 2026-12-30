package syncengine

import (
	"slices"
	"strings"
	"time"
)

const (
	// lostEvents say that others were lost.
	lostEvents = mustScanSubDirs | userDropped | kernelDropped
	// fileChanged and folderChanged say that there's something to look at.
	fileChanged   = folderChanged | itemModified | itemInodeMetaMod
	folderChanged = itemCreated | itemRemoved | itemRenamed | itemChangeOwner
)

// watcher tells a queue about whatever changes in a folder.
type watcher struct {
	*rootWatcher
	events *eventStream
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
	events, err := newEventStream(root, func(path string, flags uint32) {
		note(q, spelling(root), spelling(path), flags, time.Now())
	})
	if err != nil {
		folder.close()
		return nil, err
	}
	return &watcher{folder, events}, nil
}

func (w *watcher) close() {
	w.events.close()
	w.rootWatcher.close()
}

// note puts what an event says in the queue.
func note(q *queue, root, path string, flags uint32, now time.Time) {
	p, inside := within(root, path)
	// macOS joins events, so one can be about a file and the folder that took its place.
	file := flags&itemIsFile != 0 && flags&itemIsDir == 0
	switch {
	case flags&lostEvents != 0 || !inside:
		q.addAll(now)
	case slices.Contains(strings.Split(p, "/"), hidden):
	case file && flags&fileChanged != 0:
		q.addFile(p, now)
	case !file && flags&folderChanged != 0:
		q.add(p, now)
	}
}

// add does nothing, because macOS watches everything in a folder at once.
func (w *watcher) add(string) {}

// complete says whether all of the folder is being watched.
func (w *watcher) complete() bool { return true }
