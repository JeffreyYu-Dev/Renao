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
//
// With instead, the library's folder isn't where it was, and path is where it is now. If
// it has the same marker it goes on with what's known about its files. One without it is
// another folder with the same library, which starts anew.
func (f *Folders) Connect(library, name, path string, instead bool) (string, error) {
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
	var old Folder
	others := next.Folders
	if at := slices.IndexFunc(next.Folders, func(folder Folder) bool { return folder.Library == library }); at >= 0 {
		old = next.Folders[at]
		if !instead || syncengine.HasMarker(old.Path, old.Marker) {
			if isNew || old.Path != path {
				return "", &AlreadyHereError{Folder: old.Path}
			}
			return path, nil
		}
		// Those inside it went with it.
		others = slices.DeleteFunc(slices.Clone(others), func(folder Folder) bool {
			return folder == old || inside(old.Path, folder.Path)
		})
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
	for _, folder := range others {
		// The one at path may leave its library, but not for a folder that was looked for.
		if (folder.Path != path || old.ID != 0) && overlap(folder.Path, path) {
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
	if old.ID != 0 {
		if marker == old.Marker {
			connected.ID = old.ID
		}
		next.Folders = moved(next.Folders, old, connected)
	} else if at := slices.Index(next.Paths(), path); at >= 0 {
		next.Folders = slices.Clone(next.Folders)
		next.Folders[at] = connected
	} else {
		next.Folders = append(slices.Clone(next.Folders), connected)
	}
	if next, err = save(f.db, next); err != nil {
		return "", fmt.Errorf("save the folders: %w", err)
	}
	f.change(next)
	return path, nil
}

// moved returns list with now in the place of old. The folders inside old are inside now,
// or would each get a library of their own. Those that aren't there leave the list.
func moved(list []Folder, old, now Folder) []Folder {
	var after []Folder
	for _, folder := range list {
		if folder == old {
			folder = now
		} else if rel, err := filepath.Rel(old.Path, folder.Path); err == nil && inside(old.Path, folder.Path) {
			if folder.Path = filepath.Join(now.Path, rel); check(folder.Path) != nil {
				continue
			}
		}
		after = append(after, folder)
	}
	return after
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
