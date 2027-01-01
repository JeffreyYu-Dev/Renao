package syncengine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"slices"
	"strings"
	"time"
)

// Why nothing can be restored, or a file has no history. The texts are for whoever asked.
var (
	ErrNoFile       = errors.New("there's no such file, and no deleted one")
	ErrNoVersion    = errors.New("there's no such version. It may have been removed")
	ErrStillHere    = errors.New("the file isn't deleted. Say which version it should become")
	ErrNotSent      = errors.New("the file isn't on the server yet")
	ErrStillSyncing = errors.New("the file is still syncing. Try again in a moment")
	ErrTwoEdits     = errors.New("the file has two edits. Settle it first")
	ErrNameTaken    = errors.New("another file has that name now. Rename it first")
	ErrBadLabel     = errors.New("a title or a tag has up to 100 letters on one line")
)

// History calls each with the versions of a file, up to 1,000 at a time and the newest first. If there's no
// file at path, it's the last one that was deleted there.
func (g *Group) History(ctx context.Context, path string, each func([]FileVersion) error) error {
	h, inside, err := g.historian(path)
	if err != nil {
		return err
	}
	file, here, err := h.find(ctx, inside)
	if err != nil {
		return err
	}
	if here != nil && file == "" {
		return ErrNotSent
	}
	for before := 0; ; {
		versions, err := h.server.History(ctx, file, before)
		if err != nil {
			return notAnswered(err, ErrNoFile)
		}
		if here != nil {
			for i := range versions {
				versions[i].Here = versions[i].ID == here.ServerVersion
			}
		}
		if len(versions) > 0 {
			if err := each(versions); err != nil {
				return err
			}
		}
		if len(versions) < maxListed {
			return nil
		}
		before = versions[len(versions)-1].Number
	}
}

// Edits returns the versions that somebody can choose from if the file at path has two edits, and only the
// newest one if it hasn't. The one on this computer comes first. If that isn't on the server yet, it has no
// number.
func (g *Group) Edits(ctx context.Context, path string) (edits []FileVersion, err error) {
	h, inside, err := g.historian(path)
	if err != nil {
		return nil, err
	}
	mine, err := h.here(ctx, inside)
	if err != nil {
		return nil, err
	}
	if mine == nil || mine.Change == Deleted {
		return nil, ErrNoFile
	}
	if err := g.History(ctx, path, func(versions []FileVersion) error {
		for _, v := range versions {
			if v.Newest || v.Branch != "" {
				edits = append(edits, v)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	first := FileVersion{Size: mine.Stat.Size, CreatedAt: time.Unix(0, mine.Stat.ModifiedNS), Branch: mine.Branch, Here: true}
	at := slices.IndexFunc(edits, func(v FileVersion) bool { return v.Here })
	if at >= 0 {
		if mine.Change == None || mine.Change == Moved {
			first = edits[at]
		}
		edits = slices.Delete(edits, at, at+1)
	}
	return slices.Insert(edits, 0, first), nil
}

// Label gives a version of the file at path a title or a tag, and leaves what's nil as it is. An empty one
// takes it away.
func (g *Group) Label(ctx context.Context, path string, number int, title, tag *string) error {
	h, inside, err := g.historian(path)
	if err != nil {
		return err
	}
	file, _, err := h.find(ctx, inside)
	if err != nil {
		return err
	}
	if file == "" {
		return ErrNotSent
	}
	version, err := h.version(ctx, file, number)
	if err != nil {
		return err
	}
	if err = h.server.Label(ctx, version.ID, title, tag); errors.Is(err, ErrInvalid) {
		return ErrBadLabel
	}
	if err != nil {
		return notAnswered(err, ErrNoVersion)
	}
	return nil
}

// DeletedFiles calls each with files that can still be brought back, some of one folder at a time and the last
// deleted first.
func (g *Group) DeletedFiles(ctx context.Context, each func(folder string, files []DeletedFile) error) error {
	states, _ := g.current()
	for _, state := range states {
		h := g.historianOf(state.Folder)
		if err := h.deleted(ctx, func(files []DeletedFile) (bool, error) {
			return true, each(state.Folder.Path, files)
		}); err != nil {
			return err
		}
	}
	return nil
}

// Restore makes a version of the file at path the newest again. If there's no file, it's the last one that was
// deleted there, and 0 is its newest version. It returns the number of the version that's the newest then.
//
// Nothing here changes by that. It comes back as news.
func (g *Group) Restore(ctx context.Context, path string, number int) (newest int, err error) {
	h, inside, err := g.historian(path)
	if err != nil {
		return 0, err
	}
	return h.restore(ctx, inside, number)
}

func (h historian) restore(ctx context.Context, inside string, number int) (newest int, err error) {
	file, here, err := h.find(ctx, inside)
	if err != nil {
		return 0, err
	}
	if here != nil {
		if err := h.mayRestore(ctx, *here, number); err != nil {
			return 0, err
		}
	}
	version, missing := "", ErrNoFile
	if number != 0 {
		found, err := h.version(ctx, file, number)
		if err != nil {
			return 0, err
		}
		version, missing = found.ID, ErrNoVersion
	}
	o, err := h.server.Restore(ctx, file, version)
	switch {
	case err != nil:
		return 0, notAnswered(err, missing)
	case o.Result == nameTaken:
		return 0, ErrNameTaken
	case o.Result != committed:
		return 0, fmt.Errorf("%w: it says %q", ErrNoAnswer, o.Result)
	}
	return o.Number, nil
}

// notAnswered returns missing if the server doesn't have what it was asked for.
func notAnswered(err, missing error) error {
	if errors.Is(err, ErrNotThere) {
		return missing
	}
	return fmt.Errorf("%w: %w", ErrNoAnswer, err)
}

// historian finds what files in one folder were.
type historian struct {
	index  index
	server Server
	folder Folder
}

func (g *Group) historianOf(folder Folder) historian {
	return historian{index{db: g.db, folder: folder.ID}, g.server, folder}
}

// historian returns the one for the folder that path is in, and path as seen from there.
func (g *Group) historian(path string) (h historian, inside string, err error) {
	states, _ := g.current()
	for _, state := range states {
		if inside, ok := insideOf(state.Folder.Path, path); ok {
			return g.historianOf(state.Folder), inside, nil
		}
	}
	return historian{}, "", ErrNoFolder
}

// find returns the id on the server of the file at a path. If it's here, there's its row too, and the id is
// empty if the server doesn't have it. Otherwise it's the last one that was deleted at that path.
func (h historian) find(ctx context.Context, inside string) (file string, here *row, err error) {
	if here, err = h.here(ctx, inside); err != nil {
		return "", nil, err
	}
	if here != nil {
		return here.ServerFile, here, nil
	}
	exact := false
	err = h.deleted(ctx, func(files []DeletedFile) (more bool, err error) {
		for _, f := range files {
			if exact = spelling(f.Path) == spelling(inside); exact {
				file = f.ID
				return false, nil
			}
			if file == "" && strings.EqualFold(spelling(f.Path), spelling(inside)) {
				file = f.ID
			}
		}
		return true, nil
	})
	if err == nil && file == "" {
		err = ErrNoFile
	}
	return file, nil, err
}

// here returns the row of the file at a path, or nil. Somebody may have written the path in another way.
func (h historian) here(ctx context.Context, inside string) (*row, error) {
	dir, name := split(inside)
	if found, err := h.index.first(ctx, h.index.db, isAt, dir, name); found != nil || err != nil {
		return found, err
	}
	like, err := h.index.like(ctx, inside)
	if err != nil {
		return nil, err
	}
	for _, p := range like {
		if means(h.folder.Path, inside, p) {
			dir, name := split(p)
			return h.index.first(ctx, h.index.db, isAt, dir, name)
		}
	}
	return nil, nil
}

// like returns the paths that only differ from p in capitals, or in how accents are written.
func (x index) like(ctx context.Context, p string) (paths []string, err error) {
	rows, err := x.db.QueryContext(ctx, `SELECT dir, name FROM files WHERE folder_id = ?`, x.folder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var dir, name string
		if err := rows.Scan(&dir, &name); err != nil {
			return nil, err
		}
		if one := path.Join(dir, name); strings.EqualFold(spelling(one), spelling(p)) {
			paths = append(paths, one)
		}
	}
	return paths, rows.Err()
}

// mayRestore returns why a file that's here can't become an old version for now, or nil.
func (h historian) mayRestore(ctx context.Context, r row, number int) error {
	switch {
	case r.ServerFile == "":
		return ErrNotSent
	case r.Sending || r.Asked != "" || r.Change != None && r.Change != Moved:
		return ErrStillSyncing // or the server would have two edits then
	case number == 0:
		return ErrStillHere
	}
	versions, err := h.index.versionsOf(ctx, []row{r})
	if err == nil && len(versions) > 0 {
		err = ErrTwoEdits
	}
	return err
}

// version returns a file's version with this number.
func (h historian) version(ctx context.Context, file string, number int) (v FileVersion, err error) {
	if number < 1 || number >= math.MaxInt32 {
		return v, ErrNoVersion
	}
	versions, err := h.server.History(ctx, file, number+1)
	if err != nil {
		return v, notAnswered(err, ErrNoFile)
	}
	if len(versions) == 0 || versions[0].Number != number {
		return v, ErrNoVersion
	}
	return versions[0], nil
}

// deleted calls each with the folder's files that can still be brought back, until there are no more or it
// says so. Those that don't sync anymore are left out.
func (h historian) deleted(ctx context.Context, each func([]DeletedFile) (more bool, err error)) error {
	if h.folder.Library == "" {
		return nil
	}
	for before := int64(0); ; {
		files, err := h.server.DeletedFiles(ctx, h.folder.Library, before)
		if errors.Is(err, ErrNotThere) {
			return nil // the server doesn't have the library yet
		}
		if err != nil {
			return fmt.Errorf("%w: %w", ErrNoAnswer, err)
		}
		last := len(files) < maxListed
		if !last {
			before = files[len(files)-1].Change
		}
		files = slices.DeleteFunc(files, func(f DeletedFile) bool { return isClutter(path.Base(f.Path)) })
		if len(files) > 0 {
			if more, err := each(files); err != nil || !more {
				return err
			}
		}
		if last {
			return nil
		}
	}
}
