package folders

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"daemon/internal/syncengine"
)

// OverlapError means a folder is inside or around another one that syncs, so it can't
// have a library of its own.
type OverlapError struct{ Path, Other string }

func (e *OverlapError) Error() string {
	return fmt.Sprintf("%s is inside or around %s, which syncs", e.Path, e.Other)
}

// AlreadyHereError means a library already has another folder on this computer.
type AlreadyHereError struct{ Folder string }

func (e *AlreadyHereError) Error() string { return "the library already syncs with " + e.Folder }

// ErrNeedsFolder means there's no folder to make for a library, because of its name or
// because there's already something in that one. It has to be named.
var ErrNeedsFolder = errors.New("no folder can be made for the library")

// Connect syncs the folder at path with a library that the server has, and returns the
// folder. An empty path makes one with the library's name, beside the others that were
// made like that. It never takes one with something in it, which could be another
// library's or somebody else's. If it fails, the list stays as it was.
//
// A folder that's in the list leaves the library it had. What's known about its files
// was about that one, so it's forgotten. The files aren't touched.
func (f *Folders) Connect(library, name, path string) (string, error) {
	f.setting.Lock()
	defer f.setting.Unlock()
	next, _ := f.current()
	if next.User == "" {
		return "", ErrNobody
	}
	isNew := path == ""
	if !isNew {
		path = filepath.Clean(path)
	}
	for _, folder := range next.Folders {
		if folder.Library != library {
			continue
		}
		if isNew || folder.Path != path {
			return "", &AlreadyHereError{Folder: folder.Path}
		}
		return path, nil
	}
	if isNew {
		name, ok := folderName(name)
		if path = filepath.Join(f.base, name); !ok || slices.Contains(next.Paths(), path) {
			return "", ErrNeedsFolder
		}
		there, err := os.ReadDir(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", &CantOpenError{Path: path, Err: err}
		}
		if len(there) > 0 {
			return "", ErrNeedsFolder
		}
	}
	for _, folder := range next.Folders {
		if folder.Path != path && overlap(folder.Path, path) {
			return "", &OverlapError{Path: path, Other: folder.Path}
		}
	}

	// Only now, so that nothing is made for something that's refused.
	if isNew {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return "", &CantOpenError{Path: path, Err: err}
		}
	}
	if err := f.Check(path); err != nil {
		return "", err
	}
	marker, err := syncengine.MakeMarker(path)
	if err != nil {
		return "", &CantOpenError{Path: path, Err: err}
	}
	connected := Folder{Path: path, Marker: marker, Library: library, OnServer: true}
	next.Chosen = true
	next.Folders = slices.Clone(next.Folders)
	if at := slices.Index(next.Paths(), path); at >= 0 {
		next.Folders[at] = connected
	} else {
		next.Folders = append(next.Folders, connected)
	}
	if next, err = save(f.db, next); err != nil {
		return "", fmt.Errorf("save the folders: %w", err)
	}
	f.change(next)
	return path, nil
}

// overlap returns whether a and b are the same folder, or one is inside the other.
// Two libraries would mix their files there. Links can hide it, and so can capitals on
// a Mac, so it compares the folders themselves and not only their names.
func overlap(a, b string) bool {
	a, b = withoutLinks(a), withoutLinks(b)
	return a == b || inside(a, b) || inside(b, a) || leadsTo(a, b) || leadsTo(b, a)
}

// leadsTo returns whether path, or a folder that it's in, is the same as outer.
func leadsTo(outer, path string) bool {
	want, err := os.Stat(outer)
	if err != nil {
		return false
	}
	for {
		if info, err := os.Stat(path); err == nil && os.SameFile(want, info) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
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

// folderName turns a library's name into one that a folder can have. The name comes
// from the server, so it mustn't lead anywhere else.
func folderName(name string) (string, bool) {
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == filepath.Separator || unicode.IsControl(r) {
			return '-'
		}
		return r
	}, name)
	return name, name != "" && name != "." && name != ".."
}
