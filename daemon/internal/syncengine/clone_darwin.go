package syncengine

import (
	"os"

	"golang.org/x/sys/unix"
)

// cloneFile makes a copy that shares its contents with the old file until one of them changes. So it's done
// at once, and takes no room. Not every drive can do that, and never with another one.
func cloneFile(from, to *os.File, old, new string) error {
	return unix.Clonefileat(int(from.Fd()), old, int(to.Fd()), new, unix.CLONE_NOFOLLOW)
}
