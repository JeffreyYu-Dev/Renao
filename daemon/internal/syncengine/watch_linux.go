package syncengine

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const watched = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MODIFY | unix.IN_ATTRIB |
	unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_MOVE_SELF | unix.IN_DELETE_SELF |
	unix.IN_ONLYDIR | unix.IN_DONT_FOLLOW

// left are the events of a folder that isn't there anymore.
const left = unix.IN_MOVE_SELF | unix.IN_DELETE_SELF | unix.IN_UNMOUNT

// watcher tells a queue about whatever changes in a folder. Linux watches each folder
// inside it separately.
type watcher struct {
	root  string
	file  *os.File
	queue *queue
	gone  chan struct{} // closed when root is moved, deleted or unmounted

	mu    sync.Mutex
	dirs  map[int32]string // by the number that events have
	limit bool             // some folders aren't watched
	away  bool             // gone is closed
}

func newWatcher(root string, q *queue) (*watcher, error) {
	// It may be a link, and those aren't watched.
	root, err := realPath(root)
	if err != nil {
		return nil, err
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, os.NewSyscallError("inotify_init1", err)
	}
	w := &watcher{root: root, file: os.NewFile(uintptr(fd), "inotify"), queue: q, gone: make(chan struct{}), dirs: map[int32]string{}}
	if err := w.watch(""); err != nil {
		w.close()
		return nil, err
	}
	go w.run()
	return w, nil
}

func (w *watcher) close() { w.file.Close() }

// add watches dir. Call it before listing dir, so that nothing can happen in between.
// A folder that was renamed keeps its number, and gets its new path.
func (w *watcher) add(dir string) {
	err := w.watch(dir)
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case err == nil || errors.Is(err, os.ErrClosed) || w.limit:
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP):
		// Listing it fails too, and says why.
	case errors.Is(err, unix.ENOSPC):
		w.limit = true
		slog.Warn("too many folders to watch them all. Raise fs.inotify.max_user_watches", "folder", w.root)
	default:
		w.limit = true
		slog.Error("watch a folder", "folder", filepath.Join(w.root, dir), "err", err)
	}
}

func (w *watcher) watch(dir string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	raw, err := w.file.SyscallConn()
	if err != nil {
		return os.ErrClosed
	}
	var number int
	if ctrl := raw.Control(func(fd uintptr) {
		number, err = unix.InotifyAddWatch(int(fd), filepath.Join(w.root, dir), watched)
	}); ctrl != nil {
		return os.ErrClosed
	}
	if err == nil {
		w.dirs[int32(number)] = dir
	}
	return err
}

// complete says whether all of the folder is being watched.
func (w *watcher) complete() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.limit
}

func (w *watcher) run() {
	buf := make([]byte, 64<<10)
	for {
		n, err := w.file.Read(buf)
		if err != nil {
			if !errors.Is(err, os.ErrClosed) {
				slog.Error("read events", "folder", w.root, "err", err)
			}
			return
		}
		w.handle(buf[:n], time.Now())
	}
}

// handle puts what events say in the queue. See inotify(7) for how they look.
func (w *watcher) handle(events []byte, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for len(events) >= unix.SizeofInotifyEvent {
		number := int32(binary.NativeEndian.Uint32(events))
		mask := binary.NativeEndian.Uint32(events[4:])
		end := unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(events[12:]))
		name := strings.TrimRight(string(events[unix.SizeofInotifyEvent:end]), "\x00")
		events = events[end:]

		dir, known := w.dirs[number]
		if known && dir == "" && mask&left != 0 && !w.away {
			w.away = true
			close(w.gone)
		}
		switch {
		case mask&unix.IN_Q_OVERFLOW != 0:
			w.queue.addAll(now)
		case mask&unix.IN_IGNORED != 0:
			delete(w.dirs, number)
		case !known || name == "" || name == hidden:
		case mask&unix.IN_ISDIR != 0:
			w.queue.add(path.Join(dir, name), now)
		default:
			w.queue.addFile(path.Join(dir, name), now)
		}
	}
}
