package syncengine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Choice says which version of a file wins.
type Choice string

const (
	Mine   Choice = "mine"   // the one on this computer
	Theirs Choice = "theirs" // the other one
	Both   Choice = "both"   // they become separate files
)

// Problem is why a file can't be settled for now.
type Problem string

const (
	Syncing Problem = "syncing" // the version here isn't one of those on the server yet
	Which   Problem = "which"   // there's more than one other version
	Changed Problem = "changed" // somebody was faster
)

// Unsettled is a file that still has two edits.
type Unsettled struct {
	Path      string // the full one
	Why       Problem
	Computers []string // where the other versions were made, for Which
}

var (
	ErrNoFolder = errors.New("it isn't in a folder that syncs")
	// ErrNoAnswer means that the server couldn't be asked. Files may have been settled anyway.
	ErrNoAnswer = errors.New("the server couldn't be asked")
)

// Settle settles a file, or everything in a folder. computer is only for Theirs, and says where that
// one was made. It calls each once for every 1,000 files with two edits, unless none of them is meant.
//
// Nothing here changes by that. The server ends the side branches, and that comes back as news.
func (g *Group) Settle(ctx context.Context, path string, choice Choice, computer string, each func(settled int, left []Unsettled) error) error {
	states, _ := g.current()
	for _, state := range states {
		if inside, ok := insideOf(state.Folder.Path, path); ok {
			s := settler{index: index{db: g.db, folder: state.Folder.ID}, server: g.server, folder: state.Folder, choice: choice, computer: computer}
			return s.settle(ctx, inside, each)
		}
	}
	return ErrNoFolder
}

// insideOf returns path as seen from the folder at root. It may lead there in another way, such as by a
// link or with other capitals.
func insideOf(root, path string) (inside string, ok bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	path = filepath.Clean(path)
	if inside, ok = within(root, path); ok {
		return inside, true
	}
	folder, err := os.Stat(root)
	if err != nil {
		return "", false
	}
	for at := path; ; at = filepath.Dir(at) {
		if info, err := os.Stat(at); err == nil && os.SameFile(info, folder) {
			return within(at, path)
		}
		if at == filepath.Dir(at) {
			return "", false
		}
	}
}

// settler settles files in one folder.
type settler struct {
	index    index
	server   Server
	folder   Folder
	choice   Choice
	computer string
}

func (s settler) settle(ctx context.Context, inside string, each func(settled int, left []Unsettled) error) error {
	for after := ""; ; {
		files, err := s.index.edited(ctx, after, maxSettled)
		if err != nil || len(files) == 0 {
			return err
		}
		after = files[len(files)-1]
		settled, left, err := s.some(ctx, inside, files)
		if err != nil {
			return err
		}
		if settled+len(left) > 0 {
			if err := each(settled, left); err != nil {
				return err
			}
		}
	}
}

// some settles those of files, which are ids on the server, that are inside.
func (s settler) some(ctx context.Context, inside string, files []string) (settled int, left []Unsettled, err error) {
	rows, err := s.index.rows(ctx, `server_file <> '' AND server_file IN (SELECT value FROM json_each(?))`, texts(files))
	if err != nil {
		return 0, nil, err
	}
	rows = slices.DeleteFunc(rows, func(r row) bool { return !s.means(inside, r.Path) })
	versions, err := s.index.versionsOf(ctx, rows)
	if err != nil {
		return 0, nil, err
	}
	var asked []Settling
	var paths []string
	leave := func(path string, why Problem, computers []string) {
		left = append(left, Unsettled{Path: filepath.Join(s.folder.Path, path), Why: why, Computers: computers})
	}
	for _, r := range rows {
		settling, why, computers := s.decide(r, versions[r.ServerFile])
		if why != "" {
			leave(r.Path, why, computers)
			continue
		}
		asked, paths = append(asked, settling), append(paths, r.Path)
	}
	if len(asked) == 0 {
		return 0, left, nil
	}
	outcomes, err := s.server.Settle(ctx, s.folder.Library, asked)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
	if len(outcomes) != len(asked) {
		return 0, nil, fmt.Errorf("%w: %d answers for %d files", ErrNoAnswer, len(outcomes), len(asked))
	}
	for i, o := range outcomes {
		if o.Result == committed {
			settled++
		} else {
			leave(paths[i], Changed, nil)
		}
	}
	return settled, left, nil
}

// decide returns what to ask the server about a file with these versions, or why that can't be asked.
func (s settler) decide(r row, versions []Branch) (settling Settling, why Problem, computers []string) {
	settling = Settling{FileID: r.ServerFile}
	for _, v := range versions {
		settling.Seen = append(settling.Seen, v.Version)
	}
	if r.Sending || r.Change != None && r.Change != Moved || !slices.Contains(settling.Seen, r.ServerVersion) {
		return settling, Syncing, nil
	}
	switch s.choice {
	case Mine:
		settling.Keep = r.ServerVersion
	case Theirs:
		others := others(r, versions)
		meant := others
		if s.computer != "" {
			meant = slices.DeleteFunc(slices.Clone(others), func(b Branch) bool { return !strings.EqualFold(b.Device, s.computer) })
		}
		if len(meant) != 1 {
			return settling, Which, devices(others)
		}
		settling.Keep = meant[0].Version
	default:
		settling.Separate = true
	}
	return settling, "", nil
}

// others returns the versions that aren't the one here.
func others(r row, versions []Branch) []Branch {
	return slices.DeleteFunc(slices.Clone(versions), func(b Branch) bool { return b.Version == r.ServerVersion })
}

func devices(versions []Branch) (names []string) {
	for _, v := range versions {
		names = append(names, v.Device)
	}
	return names
}

// means says whether path is what somebody called name, or in it. Both are inside the folder. On most Macs
// other capitals are the same file, so then the disk decides.
func (s settler) means(name, path string) bool {
	if name == "" {
		return true
	}
	parts, n := strings.Split(path, "/"), strings.Count(name, "/")+1
	if len(parts) < n {
		return false
	}
	start := strings.Join(parts[:n], "/")
	if spelling(start) == spelling(name) {
		return true
	}
	if !strings.EqualFold(spelling(start), spelling(name)) {
		return false
	}
	a, errA := os.Lstat(filepath.Join(s.folder.Path, start))
	b, errB := os.Lstat(filepath.Join(s.folder.Path, name))
	return errA == nil && errB == nil && os.SameFile(a, b)
}
