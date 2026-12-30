package syncengine

import (
	"encoding/binary"
	"fmt"
	"testing"

	"golang.org/x/sys/unix"
)

func event(number int32, mask uint32, name string) []byte {
	b := binary.NativeEndian.AppendUint32(nil, uint32(number))
	b = binary.NativeEndian.AppendUint32(b, mask)
	b = binary.NativeEndian.AppendUint32(b, 0)
	if name == "" {
		return binary.NativeEndian.AppendUint32(b, 0)
	}
	b = binary.NativeEndian.AppendUint32(b, 32)
	return append(b, append([]byte(name), make([]byte, 32-len(name))...)...)
}

func TestHandleEvents(t *testing.T) {
	q := newTestQueue()
	w := &watcher{queue: q, dirs: map[int32]string{1: "", 2: "d/e"}, gone: make(chan struct{})}
	var events []byte
	for _, e := range [][]byte{
		event(1, unix.IN_CREATE, "a"), event(2, unix.IN_MODIFY, "b"), event(2, unix.IN_ATTRIB, ""),
		event(1, unix.IN_CREATE, hidden), event(3, unix.IN_MODIFY, "unknown"),
	} {
		events = append(events, e...)
	}
	w.handle(events, at(0))
	expectTake(t, q, at(2), "a", "d/e/b")

	w.handle(append(event(2, unix.IN_IGNORED, ""), event(2, unix.IN_MODIFY, "b")...), at(3))
	expectTake(t, q, at(5))
	w.handle(event(-1, unix.IN_Q_OVERFLOW, ""), at(6))
	if _, all := q.take(at(8)); !all {
		t.Error("events were lost, and not everything is looked at")
	}
}

func TestFoldersStayInACrowd(t *testing.T) {
	q := newTestQueue()
	w := &watcher{queue: q, dirs: map[int32]string{1: "", 2: "d"}, gone: make(chan struct{})}
	w.handle(event(1, unix.IN_MOVED_TO|unix.IN_ISDIR, "new"), at(0))
	for i := range maxFiles {
		w.handle(event(2, unix.IN_CREATE, fmt.Sprint(i)), at(0))
	}
	expectTake(t, q, at(2), "d/", "new")
}

func TestRootGone(t *testing.T) {
	for _, mask := range []uint32{unix.IN_UNMOUNT, unix.IN_MOVE_SELF, unix.IN_DELETE_SELF} {
		w := &watcher{queue: newTestQueue(), dirs: map[int32]string{1: "", 2: "d"}, gone: make(chan struct{})}
		w.handle(event(2, mask, ""), at(0))
		select {
		case <-w.gone:
			t.Errorf("%#x: gone after an event of another folder", mask)
		default:
		}
		w.handle(append(event(1, mask, ""), event(1, unix.IN_IGNORED, "")...), at(0))
		select {
		case <-w.gone:
		default:
			t.Errorf("%#x: not gone", mask)
		}
	}
}
