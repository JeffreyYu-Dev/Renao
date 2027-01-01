package syncengine

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"time"
)

// copiedAtOnce is how much is copied before it looks whether anybody still wants that.
const copiedAtOnce = 8 << 20

// copier copies files as they are, with their times and what's attached to them. It leaves out what doesn't sync.
type copier struct {
	ctx       context.Context
	freeSpace func(dir *os.File) (int64, error)
	device    uint64
	copied    map[string]Stat // what the files looked like, by their paths. Unless it's nil
}

func (c *copier) copy(from *spot, name string, to *spot, new string) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	info, err := from.find(name)
	if err != nil {
		return err
	}
	if info == nil {
		return fs.ErrNotExist
	}
	if info.IsDir() {
		return c.folder(from, name, info, to, new)
	}
	return c.file(from, name, info, to, new)
}

func (c *copier) folder(from *spot, name string, info fs.FileInfo, to *spot, new string) error {
	if err := to.root.Mkdir(new, 0o700); err != nil {
		return err
	}
	source, err := from.enter(name)
	if err != nil {
		return err
	}
	defer source.close()
	target, err := to.enter(new)
	if err != nil {
		return err
	}
	defer target.close()
	names, err := namesIn(source.root)
	if err != nil {
		return err
	}
	for _, name := range names {
		info, err := source.find(name)
		if err != nil {
			return err
		}
		switch {
		case info == nil, name == hidden, info.Mode().IsRegular() && isClutter(name), !info.IsDir() && !info.Mode().IsRegular(),
			uint64(system(info).Dev) != c.device:
			continue
		}
		if err := c.copy(source, name, target, name); err != nil {
			return err
		}
	}
	// Somebody has to be able to move it and to delete it again.
	if err := target.dir.Chmod(info.Mode().Perm() | 0o700); err != nil {
		return err
	}
	return flush(target)
}

func (c *copier) file(from *spot, name string, info fs.FileInfo, to *spot, new string) error {
	before := statOf(info)
	if err := cloneFile(from.dir, to.dir, name, new); err != nil {
		to.root.Remove(new) // in case there's a part of it
		if err := c.contents(from, name, before, to, new); err != nil {
			return err
		}
	}
	after, err := from.find(name)
	if err != nil {
		return err
	}
	if after == nil || !after.Mode().IsRegular() || statOf(after) != before {
		return errChanged // so the copy may be a mix of two versions
	}
	if c.copied != nil {
		c.copied[path.Join(from.path, name)] = before
	}
	return nil
}

func (c *copier) contents(from *spot, name string, want Stat, to *spot, new string) (err error) {
	if room, err := c.freeSpace(to.dir); err != nil {
		return err
	} else if room-want.Size < keepFree {
		return ErrNoSpace
	}
	in, err := from.root.Open(name)
	if err != nil {
		return err
	}
	defer in.Close()
	if info, err := in.Stat(); err != nil {
		return err
	} else if statOf(info) != want {
		return errChanged
	}
	out, err := to.root.OpenFile(new, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	for {
		n, err := io.CopyN(out, in, copiedAtOnce)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if err := c.ctx.Err(); err != nil {
			return err
		}
		if n < copiedAtOnce {
			break
		}
	}
	if err := keepAttributes(in, out); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	return to.root.Chtimes(new, time.Now(), time.Unix(0, want.ModifiedNS))
}
