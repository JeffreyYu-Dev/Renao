package syncengine

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// keepAttributes gives to the permissions of from, and what else is attached to it, such as
// Finder tags. Those don't sync, so they'd be lost with the old file.
func keepAttributes(from, to *os.File) error {
	info, err := from.Stat()
	if err != nil {
		return err
	}
	if err := to.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	size, err := unix.Flistxattr(int(from.Fd()), nil)
	if err != nil || size == 0 {
		return nil // not every drive has them
	}
	names := make([]byte, size)
	if size, err = unix.Flistxattr(int(from.Fd()), names); err != nil {
		return nil
	}
	for name := range strings.SplitSeq(strings.TrimSuffix(string(names[:size]), "\x00"), "\x00") {
		size, err := unix.Fgetxattr(int(from.Fd()), name, nil)
		if err != nil {
			continue
		}
		value := make([]byte, size)
		if size, err = unix.Fgetxattr(int(from.Fd()), name, value); err != nil {
			continue
		}
		unix.Fsetxattr(int(to.Fd()), name, value[:size], 0) // some belong to the system alone
	}
	return nil
}

// free returns how many bytes this user can still write to the drive that dir is on.
func free(dir *os.File) (int64, error) {
	var s unix.Statfs_t
	if err := unix.Fstatfs(int(dir.Fd()), &s); err != nil {
		return 0, os.NewSyscallError("fstatfs", err)
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}
