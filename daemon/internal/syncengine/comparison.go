package syncengine

import (
	"context"
	"path"
	"slices"
)

// comparison compares the table with one listed folder after another, and saves what
// changed. Between folders it only remembers what's missing or busy.
//
// It saves a new file as added at once. In the end, a missing file that looks like one
// that was added has moved there. If a look stops before that, the next one still finds
// the same.
type comparison struct {
	index index
	check func() error // whether what was listed can be trusted. Asked before each save

	gone  []int64
	again []string       // paths to look at again once they're quiet
	busy  map[int64]bool // the inodes of new files that are busy
}

// add compares one folder. A folder that never comes says nothing about its files.
func (c *comparison) add(ctx context.Context, l listing) error {
	files, err := c.index.in(ctx, l.dir)
	if err != nil {
		return err
	}
	d := compare(files, l)
	c.gone = append(c.gone, d.gone...)
	c.again = append(c.again, d.busy...)
	for _, inode := range d.new {
		if c.busy == nil {
			c.busy = map[int64]bool{}
		}
		c.busy[inode] = true
	}

	folders, err := c.index.folders(ctx, l.dir)
	if err != nil {
		return err
	}
	for _, name := range slices.Compact(slices.Sorted(slices.Values(folders))) {
		if !l.entries[name].dir {
			ids, err := c.index.present(ctx, path.Join(l.dir, name))
			if err != nil {
				return err
			}
			c.gone = append(c.gone, ids...)
		}
	}
	return c.save(ctx, update{save: d.save})
}

// finish works out where the missing files went. Call it once all folders were added.
func (c *comparison) finish(ctx context.Context) error {
	slices.Sort(c.gone)
	c.gone = slices.Compact(c.gone)
	for _, id := range c.gone {
		f, err := c.index.file(ctx, id)
		if err != nil {
			return err
		}
		if c.busy[f.Stat.Inode] { // a rename also makes a file busy
			c.again = append(c.again, f.Path)
			continue
		}
		added, err := c.index.added(ctx, f.Stat)
		if err != nil {
			return err
		}
		// Not one that's missing too.
		added = slices.DeleteFunc(added, func(a File) bool {
			_, gone := slices.BinarySearch(c.gone, a.ID)
			return gone
		})
		var u update
		switch {
		case len(added) > 0:
			u = update{save: []File{move(f, added[0].Path)}, remove: []int64{added[0].ID}}
		case f.Change == Added:
			u.remove = []int64{f.ID}
		default:
			f.Change = Deleted
			u.save = []File{f}
		}
		if err := c.save(ctx, u); err != nil {
			return err
		}
	}
	return nil
}

func (c *comparison) save(ctx context.Context, u update) error {
	if len(u.save) == 0 && len(u.remove) == 0 {
		return nil
	}
	if err := c.check(); err != nil {
		return err
	}
	return c.index.apply(ctx, u)
}
