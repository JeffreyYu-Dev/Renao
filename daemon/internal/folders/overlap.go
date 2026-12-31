package folders

import (
	"os"
	"path/filepath"
	"slices"
)

// settle gives each folder in paths one name. Links can give it two, and so can capitals
// on a Mac, and then its files would be in two libraries. The same folder twice becomes
// one, if possible with a name that's known. One inside another is named by where it is
// in there, so that it syncs as part of it.
func settle(paths []string, known func(path string) bool) []string {
	var once []string
	for _, path := range paths {
		at := slices.IndexFunc(once, func(other string) bool {
			rel, ok := within(other, path)
			return ok && rel == "."
		})
		if at < 0 {
			once = append(once, path)
		} else if known(path) && !known(once[at]) {
			once[at] = path
		}
	}
	settled := slices.Clone(once)
	for _, outer := range once {
		if slices.ContainsFunc(once, func(other string) bool { return other != outer && isWithin(other, outer) }) {
			continue // only the outermost ones give names
		}
		for i, path := range once {
			if rel, ok := within(outer, path); ok && path != outer && !inside(outer, path) {
				settled[i] = filepath.Join(outer, rel)
			}
		}
	}
	return settled
}

// overlap returns whether a and b are the same folder, or one is inside the other.
// Two libraries would mix their files there.
func overlap(a, b string) bool { return isWithin(a, b) || isWithin(b, a) }

func isWithin(outer, path string) bool {
	_, ok := within(outer, path)
	return ok
}

// within returns where path is in outer, which is "." if they're the same folder, and
// false if it isn't in there. It compares the folders themselves and not only their
// names, except for those that aren't there.
func within(outer, path string) (string, bool) {
	outer, path = withoutLinks(outer), withoutLinks(path)
	if outer == path || inside(outer, path) {
		rel, err := filepath.Rel(outer, path)
		return rel, err == nil
	}
	want, err := os.Stat(outer)
	if err != nil {
		return "", false
	}
	for at := path; ; at = filepath.Dir(at) {
		if info, err := os.Stat(at); err == nil && os.SameFile(want, info) {
			rel, err := filepath.Rel(at, path)
			return rel, err == nil
		}
		if at == filepath.Dir(at) {
			return "", false
		}
	}
}

// withoutLinks returns path without links. What isn't there stays as it is.
func withoutLinks(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(withoutLinks(parent), filepath.Base(path))
}
