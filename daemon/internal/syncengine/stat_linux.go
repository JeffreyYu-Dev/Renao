package syncengine

import (
	"path/filepath"
	"syscall"
	"time"
)

// changedAt is when anything about the file last changed, a rename included.
func changedAt(s *syscall.Stat_t) time.Time { return time.Unix(s.Ctim.Unix()) }

// spelling returns the one way to write a name that's compared. On Linux, names that are
// written in another way are other files.
func spelling(name string) string { return name }

func spellings(string) bool { return false }

// realPath returns the folder's path without links.
func realPath(dir string) (string, error) { return filepath.EvalSymlinks(dir) }
