package syncengine

import (
	"slices"
	"strings"
)

// finderFile is what the Finder leaves in most folders that somebody opens.
const finderFile = ".DS_Store"

// clutter is what macOS and Windows make by themselves, and make again if it's gone.
var clutter = []string{finderFile, "desktop.ini", "Thumbs.db"}

// isClutter says whether a file with this name is left out. Each computer keeps its own. A name that
// starts with ._ is what macOS puts beside a file on drives that can't keep its tags.
func isClutter(name string) bool {
	return strings.HasPrefix(name, "._") || slices.ContainsFunc(clutter, func(c string) bool { return strings.EqualFold(c, name) })
}
