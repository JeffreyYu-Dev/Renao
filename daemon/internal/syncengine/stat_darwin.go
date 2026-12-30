package syncengine

import (
	"bytes"
	"os"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// changedAt is when anything about the file last changed, a rename included.
func changedAt(s *syscall.Stat_t) time.Time { return time.Unix(s.Ctimespec.Unix()) }

// realPath returns the folder's path without links, and with the capitals that it
// has on disk. Most Mac disks open "Photos" as "photos" too.
func realPath(dir string) (string, error) {
	f, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var buf [unix.PathMax]byte
	_, _, errno := unix.Syscall(unix.SYS_FCNTL, f.Fd(), unix.F_GETPATH, uintptr(unsafe.Pointer(&buf[0])))
	if errno != 0 {
		return "", &os.PathError{Op: "getpath", Path: dir, Err: errno}
	}
	name, _, _ := bytes.Cut(buf[:], []byte{0})
	return string(name), nil
}
