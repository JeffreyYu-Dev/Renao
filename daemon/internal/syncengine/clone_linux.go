package syncengine

import "os"

// cloneFile is for macOS. Here, copying the contents shares them by itself where the drive can do that.
func cloneFile(from, to *os.File, old, new string) error { return errNoSwap }
