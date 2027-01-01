package syncengine

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"path"
	"strings"
)

const (
	maxNameLength = 255  // in bytes, on every kind of disk
	maxPathLength = 4096 // in bytes, on the server
)

var (
	ErrBadName = errors.New("a file can't have that name")
	// ErrCantRename means that the disk didn't allow it.
	ErrCantRename = errors.New("the file can't be renamed here")
)

// Rename gives a file here another name in the same folder. It never takes the name of another file, here or
// on the server.
func (g *Group) Rename(ctx context.Context, file, name string) error {
	h, inside, err := g.historian(file)
	if err != nil {
		return err
	}
	e := g.engine(h.folder)
	if e == nil {
		return ErrNoFolder
	}
	if err := e.lockTable(ctx); err != nil {
		return err
	}
	defer e.table.Unlock()
	mine, err := h.here(ctx, inside)
	if err != nil {
		return err
	}
	if mine == nil || mine.Change == Deleted {
		return ErrNoFile
	}
	to := path.Join(parent(mine.Path), name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") || len(name) > maxNameLength ||
		len(to) > maxPathLength || isClutter(name) {
		return ErrBadName
	}
	if err := e.nameIsFree(ctx, *mine, to); err != nil {
		return err
	}
	ground, err := openGround(e.folder)
	if err != nil {
		return errors.Join(ErrCantRename, err)
	}
	defer ground.close()
	if ground.ignores(parent(to), name) {
		return ErrBadName
	}
	at, old, err := ground.place(mine.Path, false)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNoFile
	}
	if err != nil {
		return errors.Join(ErrCantRename, err)
	}
	found, err := at.find(old)
	switch {
	case err != nil:
		return errors.Join(ErrCantRename, err)
	case found == nil || !found.Mode().IsRegular():
		return ErrNoFile
	}
	switch err := renameNew(at, at, old, name); {
	case errors.Is(err, fs.ErrExist):
		return ErrNameTaken
	case err != nil:
		return errors.Join(ErrCantRename, err)
	}
	e.asks.add(nil, []string{mine.Path, to}) // not every drive says so
	if err := flush(at); err != nil {
		slog.Warn("a new name may not survive a power failure", "folder", e.folder.Path, "err", err)
	}
	return nil
}

// nameIsFree returns ErrNameTaken if another file than mine has this path, here or on the server.
func (e *engine) nameIsFree(ctx context.Context, mine row, p string) error {
	here, err := e.index.like(ctx, p)
	if err != nil {
		return err
	}
	for _, other := range here {
		if other != mine.Path {
			return ErrNameTaken
		}
	}
	holders, err := e.index.findHolders(ctx, []string{p})
	if err != nil {
		return err
	}
	if h := holders[nameKey(p)]; h.path != "" && h.serverFile != mine.ServerFile {
		return ErrNameTaken
	}
	return nil
}
