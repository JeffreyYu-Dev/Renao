package syncengine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"uuid"

	"golang.org/x/sys/unix"

	"daemon/internal/chunks"
)

const (
	// openedFor is how long a version stays that somebody opened.
	openedFor = 24 * time.Hour
	unopened  = ".part-" // how a file's name begins until it's complete
)

var (
	// ErrNoSpace means that this computer is too full for a version.
	ErrNoSpace = errors.New("this computer is too full to open it")
	// ErrDamaged means that a version on the server can't be put together.
	ErrDamaged = errors.New("the version can't be read")
)

// OpenIn says where versions go that somebody opens, and empties that folder.
func (g *Group) OpenIn(folder string) error {
	if err := os.RemoveAll(folder); err != nil {
		return err
	}
	g.opened = folder
	return nil
}

// Open puts a version of the file at path in a folder of its own, where it can only be read, and returns the
// full path. It stays there for a day.
func (g *Group) Open(ctx context.Context, path string, number int) (file string, err error) {
	if g.opened == "" {
		return "", errors.New("there's no folder for versions that are opened")
	}
	h, inside, err := g.historian(path)
	if err != nil {
		return "", err
	}
	id, _, err := h.find(ctx, inside)
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", ErrNotSent
	}
	version, err := h.version(ctx, id, number)
	if err != nil {
		return "", err
	}
	g.forgetOpened(time.Now())
	folder := filepath.Join(g.opened, version.ID)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return "", err
	}
	file = filepath.Join(folder, versionName(filepath.Base(inside), number))
	if _, err := os.Lstat(file); err == nil {
		return file, nil
	}
	part, err := os.CreateTemp(folder, unopened)
	if err != nil {
		return "", err
	}
	defer func() {
		part.Close()
		if err != nil {
			os.Remove(part.Name())
		}
	}()
	if err := g.fetchVersion(ctx, h.folder.Library, version, part); err != nil {
		if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
			err = ErrNoSpace
		}
		return "", err
	}
	// Nobody should think that an edit of it would sync.
	if err := errors.Join(part.Chmod(0o400), os.Rename(part.Name(), file)); err != nil {
		return "", err
	}
	return file, nil
}

// forgetOpened removes the versions that somebody opened long ago.
func (g *Group) forgetOpened(now time.Time) {
	folders, err := os.ReadDir(g.opened)
	if err != nil {
		return // there's none yet
	}
	for _, folder := range folders {
		if info, err := folder.Info(); err == nil && now.Sub(info.ModTime()) > openedFor {
			if err := os.RemoveAll(filepath.Join(g.opened, folder.Name())); err != nil {
				slog.Warn("can't remove an old version", "err", err)
			}
		}
	}
}

// fetchVersion writes a version to a file. A few chunks are fetched at once, as many as for any download.
func (g *Group) fetchVersion(ctx context.Context, library string, version FileVersion, to *os.File) error {
	lane := g.downloads.lanes[0]
	id, err := uuid.Parse(library)
	if err != nil {
		return err
	}
	if room, err := g.freeSpace(to); err != nil {
		return err
	} else if room-version.Size < keepFree {
		return ErrNoSpace
	}
	keys, err := g.downloads.keys(ctx, library)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
	lists, err := g.server.Versions(ctx, library, []string{version.ID})
	if err != nil {
		return notAnswered(err, ErrNoVersion)
	}
	one := &download{wanted: wanted{in: incoming{Remote: Remote{VersionID: version.ID}}}, missing: map[chunks.Name][]int{}}
	if len(lists) == 1 {
		one.chunks = lists[0]
	}
	size := int64(0)
	for nth, chunk := range one.chunks {
		one.offsets = append(one.offsets, size)
		one.missing[chunk.Name] = append(one.missing[chunk.Name], nth)
		size += int64(chunk.Size)
	}
	if size != version.Size {
		return fmt.Errorf("%w: its chunks have %d bytes, and not %d", ErrDamaged, size, version.Size)
	}
	sealer, err := chunks.NewSealer()
	if err != nil {
		return err
	}
	defer debug.FreeOSMemory() // Go would keep it for minutes
	for tries := map[chunks.Name]int{}; len(one.missing) > 0; {
		names, sizes := batchOf([]*download{one})
		links, err := g.server.Downloads(ctx, library, names)
		if err != nil {
			return notAnswered(err, ErrNoVersion)
		}
		if len(links) != len(names) {
			return fmt.Errorf("%w: %d links for %d chunks", ErrNoAnswer, len(links), len(names))
		}
		var (
			running sync.WaitGroup
			mu      sync.Mutex // for what's below, and for sealer and one
			bad     error
		)
		for i, name := range names {
			if err := lane.enter(ctx); err != nil {
				running.Wait()
				return err
			}
			running.Go(func() {
				sealed, err := g.server.Fetch(ctx, links[i], sizes[name]+chunks.Overhead)
				lane.leave()
				mu.Lock()
				defer mu.Unlock()
				var data []byte
				if err == nil {
					data, err = sealer.Open(keys, id, name, sealed)
				}
				switch {
				case err == nil:
				case errors.Is(err, ErrLinkEnded), errors.Is(err, ErrRefused), errors.Is(err, chunks.ErrDamaged):
					if tries[name]++; tries[name] == maxTries { // or once more with a new link
						bad = cmp.Or(bad, fmt.Errorf("%w: %w", ErrDamaged, err))
					}
					return
				default:
					bad = cmp.Or(bad, fmt.Errorf("%w: %w", ErrNoAnswer, err))
					return
				}
				for _, nth := range one.missing[name] {
					if one.chunks[nth].Size != len(data) {
						bad = cmp.Or(bad, fmt.Errorf("%w: a chunk has %d bytes, and not %d", ErrDamaged, len(data), one.chunks[nth].Size))
						return
					}
					if _, err := to.WriteAt(data, one.offsets[nth]); err != nil {
						bad = cmp.Or(bad, err)
						return
					}
				}
				delete(one.missing, name)
			})
		}
		running.Wait()
		if bad != nil {
			return bad
		}
	}
	return nil
}

// versionName is what a file is called when an old version of it is opened, such as "plan (version 7).txt".
func versionName(name string, number int) string {
	return nameWith(name, fmt.Sprintf(" (version %d)", number))
}

// nameWith puts something between a file's name and its ending, and cuts the name if that's too long.
func nameWith(name, added string) string {
	ending := path.Ext(name)
	stem := strings.TrimSuffix(name, ending)
	if stem == "" {
		stem, ending = name, ""
	}
	return joinName(stem, added, ending)
}

// joinName puts a name together, and cuts its stem if that's too long.
func joinName(stem, added, ending string) string {
	for len(stem)+len(added)+len(ending) > maxNameLength && stem != "" {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	return stem + added + ending
}
