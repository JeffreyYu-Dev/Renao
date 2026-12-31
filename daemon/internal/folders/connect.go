package folders

import (
	"errors"
	"fmt"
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
// because another library has that one.
var ErrNeedsFolder = errors.New("no folder can be made for the library")

// Connect syncs the folder at path with a library that the server has, and returns the
// folder. An empty path makes one with the library's name, beside the others that were
// made like that. If it fails, the list stays as it was.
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
	}
	for _, folder := range next.Folders {
		if inside(folder.Path, path) || inside(path, folder.Path) {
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
	if other, ok := sameFolder(next.Folders, path); ok {
		if isNew {
			return "", ErrNeedsFolder
		}
		return "", &OverlapError{Path: path, Other: other}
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

// sameFolder returns the folder that's the same one as path under another name, such as
// one with other capitals on a Mac. Two libraries in it would mix their files.
func sameFolder(folders []Folder, path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	for _, folder := range folders {
		if folder.Path == path {
			continue
		}
		if other, err := os.Stat(folder.Path); err == nil && os.SameFile(info, other) {
			return folder.Path, true
		}
	}
	return "", false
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
