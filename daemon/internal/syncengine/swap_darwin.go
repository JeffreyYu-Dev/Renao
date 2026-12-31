package syncengine

import (
	"errors"
	"os"
	"path"

	"golang.org/x/sys/unix"
)

// swap lets two files change places in one step, so that there's always one at each place.
// It returns errNoSwap if the drive can't.
func swap(from, to *os.File, old, new string) error {
	return renameWith(from, to, old, new, unix.RENAME_SWAP)
}

// renameExclusive renames a file unless there's one with the new name already.
func renameExclusive(from, to *os.File, old, new string) error {
	return renameWith(from, to, old, new, unix.RENAME_EXCL)
}

func renameWith(from, to *os.File, old, new string, flag uint32) error {
	err := unix.RenameatxNp(int(from.Fd()), old, int(to.Fd()), new, flag)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) {
		return errNoSwap
	}
	return err
}

// nameOf returns the name of an opened folder as its disk spells the capitals. asked is what
// it was opened as.
func nameOf(dir *os.File, asked string) (string, error) {
	p, err := pathOf(dir)
	return path.Base(p), err
}
