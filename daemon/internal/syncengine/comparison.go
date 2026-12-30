package syncengine

import (
	"context"
	"path"
	"slices"
)

// batchSize is how many files are saved at once. A few at a time would be slow, and all of
// them would take a lot of memory and keep others from using the database.
const batchSize = 500

// maxBusy is how many busy files of one folder are remembered. With more, it's only the
// folder.
const maxBusy = 100

// comparison compares the table with one listed folder after another, and saves what
// changed, in batches. Between folders it only remembers what's missing or busy.
//
// It saves a new file as added at once. In the end, a missing file that looks like one
// that was added has moved there. If a look stops before that, the next one still finds
// the same.
type comparison struct {
	index index
	check func() error // whether what was listed can be trusted. Asked before each save
	batch int

	gone  []int64
	again []string       // paths to look at again once they're quiet
	busy  map[int64]bool // the inodes of new files that are busy

	waiting update         // what's still to be saved
	taken   map[int64]bool // the files in waiting.remove
}

// add compares one folder. A folder that never comes says nothing about its files.
func (c *comparison) add(ctx context.Context, l listing) error {
	files, err := c.index.in(ctx, l.dir)
	if err != nil {
		return err
	}
	d := compare(files, l)
	c.gone = append(c.gone, d.gone...)
	if len(d.busy) > maxBusy {
		d.busy = []string{l.dir + "/"}
	}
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
	c.waiting.save = append(c.waiting.save, d.save...)
	for len(c.waiting.save) >= c.batch {
		rest := c.waiting.save[c.batch:]
		c.waiting.save = c.waiting.save[:c.batch]
		if err := c.save(ctx); err != nil {
			return err
		}
		c.waiting.save = rest
	}
	return nil
}

// finish works out where the missing files went. Call it once all folders were added.
func (c *comparison) finish(ctx context.Context) error {
	// Moves are looked up in the table, so everything has to be in it.
	if err := c.save(ctx); err != nil {
		return err
	}
	slices.Sort(c.gone)
	c.gone = slices.Compact(c.gone)
	c.taken = map[int64]bool{}
	for _, id := range c.gone {
		if err := c.leave(ctx, id); err != nil {
			return err
		}
		if len(c.waiting.save)+len(c.waiting.remove) >= c.batch {
			if err := c.save(ctx); err != nil {
				return err
			}
		}
	}
	return c.save(ctx)
}

// leave works out where a missing file went.
func (c *comparison) leave(ctx context.Context, id int64) error {
	f, err := c.index.file(ctx, id)
	if err != nil {
		return err
	}
	if c.busy[f.Stat.Inode] { // a rename also makes a file busy
		c.again = append(c.again, f.Path)
		return nil
	}
	added, err := c.index.added(ctx, f.Stat)
	if err != nil {
		return err
	}
	for _, a := range added {
		if _, gone := slices.BinarySearch(c.gone, a.ID); !gone && !c.taken[a.ID] {
			c.taken[a.ID] = true
			c.waiting.remove = append(c.waiting.remove, a.ID)
			c.waiting.save = append(c.waiting.save, move(f, a.Path))
			return nil
		}
	}
	if f.Change == Added {
		c.waiting.remove = append(c.waiting.remove, f.ID)
		return nil
	}
	f.Change = Deleted
	c.waiting.save = append(c.waiting.save, f)
	return nil
}

// save saves what waits.
func (c *comparison) save(ctx context.Context) error {
	if len(c.waiting.save) == 0 && len(c.waiting.remove) == 0 {
		return nil
	}
	if err := c.check(); err != nil {
		return err
	}
	if err := c.index.apply(ctx, c.waiting); err != nil {
		return err
	}
	c.waiting = update{}
	clear(c.taken)
	return nil
}
