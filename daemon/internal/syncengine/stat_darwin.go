package syncengine

import (
	"bytes"
	"os"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

// changedAt is when anything about the file last changed, a rename included.
func changedAt(s *syscall.Stat_t) time.Time { return time.Unix(s.Ctimespec.Unix()) }

// spelling returns the one way to write a name that's compared. A Mac can write an accent
// in two ways that mean the same file, and events may use another one than the folder.
func spelling(name string) string { return norm.NFC.String(name) }

// spellings says whether there may be other ways to write name.
func spellings(name string) bool {
	return strings.ContainsFunc(name, func(r rune) bool { return r >= utf8.RuneSelf })
}

// realPath returns the folder's path without links, and with the capitals that it
// has on disk. Most Mac disks open "Photos" as "photos" too.
func realPath(dir string) (string, error) {
	f, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return pathOf(f)
}

func pathOf(f *os.File) (string, error) {
	var buf [unix.PathMax]byte
	_, _, errno := unix.Syscall(unix.SYS_FCNTL, f.Fd(), unix.F_GETPATH, uintptr(unsafe.Pointer(&buf[0])))
	if errno != 0 {
		return "", &os.PathError{Op: "getpath", Path: f.Name(), Err: errno}
	}
	name, _, _ := bytes.Cut(buf[:], []byte{0})
	return string(name), nil
}
