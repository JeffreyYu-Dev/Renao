package syncengine

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// rootWatcher notices when a folder goes away: it's moved or deleted, or its drive is
// ejected. The events of its files don't say so.
type rootWatcher struct {
	gone   chan struct{} // closed when it goes away
	done   chan struct{}
	kq, fd int
}

func newRootWatcher(root string) (*rootWatcher, error) {
	// For events only, so that the drive can still be ejected.
	fd, err := unix.Open(root, unix.O_EVTONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: root, Err: err}
	}
	kq, err := unix.Kqueue()
	if err != nil {
		unix.Close(fd)
		return nil, os.NewSyscallError("kqueue", err)
	}
	unix.CloseOnExec(kq)
	w := &rootWatcher{gone: make(chan struct{}), done: make(chan struct{}), kq: kq, fd: fd}
	folder := unix.Kevent_t{Fflags: unix.NOTE_RENAME | unix.NOTE_DELETE | unix.NOTE_REVOKE}
	unix.SetKevent(&folder, fd, unix.EVFILT_VNODE, unix.EV_ADD|unix.EV_CLEAR)
	if _, err := unix.Kevent(kq, []unix.Kevent_t{folder, stopEvent(unix.EV_ADD, 0)}, nil, nil); err != nil {
		w.release()
		return nil, os.NewSyscallError("kevent", err)
	}
	go w.run()
	return w, nil
}

// run waits for the folder to go away, or for close.
func (w *rootWatcher) run() {
	defer w.release()
	events := make([]unix.Kevent_t, 1)
	n, err := unix.Kevent(w.kq, nil, events, nil)
	for errors.Is(err, unix.EINTR) {
		n, err = unix.Kevent(w.kq, nil, events, nil)
	}
	if n == 1 && events[0].Filter == unix.EVFILT_VNODE {
		close(w.gone)
	}
	<-w.done // kq has to stay open for close
}

func (w *rootWatcher) close() {
	unix.Kevent(w.kq, []unix.Kevent_t{stopEvent(0, unix.NOTE_TRIGGER)}, nil, nil)
	close(w.done)
}

func (w *rootWatcher) release() {
	unix.Close(w.kq)
	unix.Close(w.fd)
}

// stopEvent is the event that close uses to end run.
func stopEvent(flags int, fflags uint32) unix.Kevent_t {
	event := unix.Kevent_t{Fflags: fflags}
	unix.SetKevent(&event, 0, unix.EVFILT_USER, flags)
	return event
}
