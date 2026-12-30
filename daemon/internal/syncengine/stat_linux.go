package syncengine

import (
	"path/filepath"
	"syscall"
	"time"
)

// changedAt is when anything about the file last changed, a rename included.
func changedAt(s *syscall.Stat_t) time.Time { return time.Unix(s.Ctim.Unix()) }

// realPath returns the folder's path without links.
func realPath(dir string) (string, error) { return filepath.EvalSymlinks(dir) }
