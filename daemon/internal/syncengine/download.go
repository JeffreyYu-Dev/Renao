package syncengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"golang.org/x/sys/unix"

	"daemon/internal/chunks"
)

// keepFree is what always stays free on the disk.
const keepFree = 100 << 20

// errDoesntFit means that a file from the server isn't what the server said it is.
var errDoesntFit = errors.New("the file doesn't fit together")

// downloader puts versions together in .renao/incoming. What it needs to know to carry on is
// in the files themselves: what's there already is recognised by its chunks.
type downloader struct {
	*engine
	server  Server
	library uuid.UUID
	keys    chunks.Keys
	lane    *lane
	arrived atomic.Int64 // bytes of the files that are under way

	progress bool      // whether anything arrived, since somebody set it to false
	counted  time.Time // when what arrived was last told
}

func newDownloader(e *engine, server Server, library uuid.UUID, keys chunks.Keys, lane *lane) *downloader {
	return &downloader{engine: e, server: server, library: library, keys: keys, lane: lane}
}

// wanted is a version that isn't here. mine is the row of its file, if there is one.
type wanted struct {
	in   incoming
	mine *row
}

// download is one version that's being put together.
type download struct {
	wanted
	chunks  []chunks.Chunk
	offsets []int64
	missing map[chunks.Name][]int // which chunks have that name, for those that aren't there yet
	out     bool                  // it can't be had for now, and its row says why
	nth     int                   // which one of those that are fetched together
}

// replaces says whether the file is here already, in an older version.
func (d *download) replaces() bool { return d.mine != nil && d.mine.Change != Deleted }

// get puts versions together, and returns those that are finished. It takes one large file, or
// as many small ones as fit in a batch. One that can't be had waits, and its row says why. An
// error is about all of them, and what has arrived stays for the next time.
func (d *downloader) get(ctx context.Context, files []wanted) (done []finished, err error) {
	tools, err := d.lane.take(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if tools != nil {
			d.lane.pass(tools)
		}
	}()
	defer d.lane.room.forget(d)
	defer d.traffic.end(d)
	mode, err := d.prepare(files)
	if err != nil {
		return nil, err
	}
	all, err := d.list(ctx, files)
	if err != nil {
		return nil, err
	}
	transfers := make([]Transfer, len(all))
	for i, one := range all {
		one.nth, transfers[i] = i, Transfer{Folder: d.folder.Path, Path: one.in.Path, Download: true, Total: one.in.Size}
	}
	d.traffic.begin(d, transfers)
	if err := d.begin(ctx, tools, all); err != nil {
		return nil, err
	}
	d.step("begun")
	for {
		names, sizes := batchOf(all)
		if len(names) == 0 {
			break
		}
		if err := d.fetch(ctx, tools, all, names, sizes); err != nil {
			return nil, d.awayOr(err)
		}
		if !d.lane.large {
			continue
		}
		// Others may have a turn between two batches.
		d.lane.pass(tools)
		if tools, err = d.lane.take(ctx); err != nil {
			return nil, err
		}
	}
	return d.end(ctx, all, mode)
}

// prepare keeps what's in .renao/incoming of these files until the next call, and returns the
// permissions that new files get here.
func (d *downloader) prepare(files []wanted) (fs.FileMode, error) {
	d.table.Lock()
	defer d.table.Unlock()
	d.underWay[d] = nil
	for _, f := range files {
		d.underWay[d] = append(d.underWay[d], f.in.VersionID)
	}
	g, err := (&placer{d.engine}).open()
	if err != nil {
		return 0, err
	}
	g.close()
	return d.fileMode, nil
}

// list asks for the chunks of each file.
func (d *downloader) list(ctx context.Context, files []wanted) ([]*download, error) {
	ids := make([]string, len(files))
	for i, f := range files {
		ids[i] = f.in.VersionID
	}
	lists, err := d.server.Versions(ctx, d.library.String(), ids)
	switch {
	case (errors.Is(err, ErrNotThere) || errors.Is(err, ErrInvalid)) && len(files) > 1:
		// It's about one of them.
		var all []*download
		for _, f := range files {
			one, err := d.list(ctx, []wanted{f})
			if err != nil {
				return nil, err
			}
			all = append(all, one...)
		}
		return all, nil
	case errors.Is(err, ErrNotThere), errors.Is(err, ErrInvalid):
		return nil, d.fail(ctx, &download{wanted: files[0]}, nil, fmt.Errorf("%w: %w", errDoesntFit, err))
	case err != nil:
		return nil, d.awayOr(err)
	case len(lists) != len(files):
		return nil, fmt.Errorf("%w: %d lists for %d files", ErrInvalid, len(lists), len(files))
	}
	all := make([]*download, len(files))
	for i, f := range files {
		one := &download{wanted: f, chunks: lists[i], missing: map[chunks.Name][]int{}}
		var size int64
		for nth, chunk := range one.chunks {
			one.offsets = append(one.offsets, size)
			one.missing[chunk.Name] = append(one.missing[chunk.Name], nth)
			size += int64(chunk.Size)
		}
		if size != f.in.Size {
			if err := d.fail(ctx, one, nil, fmt.Errorf("%w: its chunks have %d bytes, and not %d", errDoesntFit, size, f.in.Size)); err != nil {
				return nil, err
			}
		}
		all[i] = one
	}
	return all, nil
}

// room is what files that are being downloaded still need on each drive. Folders take turns, so
// what one still needs isn't free for another.
type room struct {
	mu    sync.Mutex
	needs map[*downloader]need
}

type need struct {
	drive uint64
	bytes int64
}

func newRoom() *room { return &room{needs: map[*downloader]need{}} }

// ask says whether there's room for that many bytes more, and keeps it for d.
func (r *room) ask(d *downloader, drive uint64, bytes int64, free func() (int64, error)) (ok bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	left, err := free()
	if err != nil {
		return false, err
	}
	for _, other := range r.needs {
		if other.drive == drive {
			left -= other.bytes
		}
	}
	if left-bytes < keepFree {
		return false, nil
	}
	r.needs[d] = need{drive, r.needs[d].bytes + bytes}
	return true, nil
}

// wrote notes that d needs less now.
func (r *room) wrote(d *downloader, bytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n, any := r.needs[d]; any {
		n.bytes = max(n.bytes-bytes, 0)
		r.needs[d] = n
	}
}

func (r *room) forget(d *downloader) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.needs, d)
}

// begin finds out whether there's room, and what's here already, in an unfinished file or in the
// one that's replaced.
func (d *downloader) begin(ctx context.Context, tools *tools, all []*download) error {
	g, err := openGround(d.folder)
	if err != nil {
		return err
	}
	defer g.close()
	d.arrived.Store(0) // it's counted again
	for _, one := range all {
		if one.out {
			continue
		}
		if len(g.spots) > maxSpots {
			g.forget()
		}
		if err := d.findHere(ctx, tools, g, one); err != nil {
			if err := d.fail(ctx, one, g, err); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *downloader) findHere(ctx context.Context, tools *tools, g *ground, one *download) error {
	file, err := openUnfinished(g, one, true)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	// A file can have gaps, which need room as well.
	if need := one.in.Size - system(info).Blocks*512; need > 0 {
		if ok, err := d.lane.room.ask(d, uint64(system(g.info).Dev), need, func() (int64, error) { return d.freeSpace(g.incoming.dir) }); err != nil {
			return err
		} else if !ok {
			return unix.ENOSPC
		}
	}
	if info.Size() > 0 {
		var buffer []byte
		for nth, chunk := range one.chunks {
			if err := ctx.Err(); err != nil {
				return err
			}
			if one.offsets[nth]+int64(chunk.Size) > info.Size() {
				break
			}
			data := sized(&buffer, chunk.Size)
			if _, err := file.ReadAt(data, one.offsets[nth]); err != nil {
				return err
			}
			if d.keys.Name(data) == chunk.Name {
				d.has(one, nth)
			}
		}
	}
	// The only chunk of a small file is another one after any edit.
	if len(one.missing) == 0 || !one.replaces() || len(one.chunks) == 1 && one.in.ContentID != one.mine.ContentID {
		return nil
	}
	return d.copyOld(ctx, tools, g, one, file)
}

// copyOld copies what the old file has of the new one. If that can't be read, all of it is
// fetched.
func (d *downloader) copyOld(ctx context.Context, tools *tools, g *ground, one *download, to *os.File) error {
	old := d.openOld(g, one)
	if old == nil {
		return nil
	}
	defer old.Close()
	var err error
	if tools.splitter == nil {
		if tools.splitter, err = chunks.NewSplitter(); err != nil {
			return err
		}
	}
	contents, err := tools.splitter.Split(&untilDone{ctx, io.LimitReader(old, one.mine.Stat.Size)}, d.keys)
	if err != nil {
		return ctx.Err()
	}
	d.step("split")
	var offset int64
	var buffer []byte
	for _, chunk := range contents.Chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		at := offset
		offset += int64(chunk.Size)
		if len(one.missing[chunk.Name]) == 0 {
			continue
		}
		data := sized(&buffer, chunk.Size)
		if _, err := old.ReadAt(data, at); err != nil || d.keys.Name(data) != chunk.Name {
			continue // it's changing right now
		}
		if err := d.write(one, to, chunk.Name, data); err != nil {
			return err
		}
	}
	return nil
}

// openOld opens the file that's replaced, if it's still what its row says.
func (d *downloader) openOld(g *ground, one *download) *os.File {
	at, name, err := g.place(one.mine.Path, false)
	if err != nil {
		return nil
	}
	info, err := at.find(name)
	if err != nil || info == nil || !info.Mode().IsRegular() || info.Size() != one.mine.Stat.Size {
		return nil
	}
	old, err := at.root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	if opened, err := old.Stat(); err != nil || !os.SameFile(info, opened) {
		old.Close()
		return nil
	}
	return old
}

// openUnfinished opens the file that a version is put together in.
func openUnfinished(g *ground, one *download, create bool) (*os.File, error) {
	flags := os.O_RDWR | unix.O_NONBLOCK
	if create {
		flags |= os.O_CREATE
	}
	file, err := g.incoming.root.OpenFile(one.in.VersionID, flags, 0o600)
	if errors.Is(err, fs.ErrPermission) && g.incoming.root.Chmod(one.in.VersionID, 0o600) == nil {
		// It was finished already, and has the permissions of the file that it's for.
		file, err = g.incoming.root.OpenFile(one.in.VersionID, flags, 0o600)
	}
	if err != nil {
		return nil, err
	}
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.Join(err, errChanged)
	}
	return file, nil
}

// sized returns size bytes of buffer, which grows if it has to.
func sized(buffer *[]byte, size int) []byte {
	if cap(*buffer) < size {
		*buffer = make([]byte, max(size, chunks.MinSize))
	}
	return (*buffer)[:size]
}

// has notes that a chunk is in its place.
func (d *downloader) has(one *download, nth int) {
	name := one.chunks[nth].Name
	var left []int
	for _, other := range one.missing[name] {
		if other != nth {
			left = append(left, other)
		}
	}
	if one.missing[name] = left; len(left) == 0 {
		delete(one.missing, name)
	}
	d.arrived.Add(int64(one.chunks[nth].Size))
	d.traffic.add(d, one.nth, int64(one.chunks[nth].Size))
}

// write puts a chunk wherever the file has it.
func (d *downloader) write(one *download, to *os.File, name chunks.Name, data []byte) error {
	for _, nth := range one.missing[name] {
		if one.chunks[nth].Size != len(data) {
			return fmt.Errorf("%w: a chunk has %d bytes, and not %d", errDoesntFit, len(data), one.chunks[nth].Size)
		}
		if _, err := to.WriteAt(data, one.offsets[nth]); err != nil {
			return err
		}
		d.lane.room.wrote(d, int64(len(data)))
		d.has(one, nth)
	}
	return nil
}

// batchOf returns which chunks to fetch next, and how large each one is. Files share them.
func batchOf(all []*download) (names []chunks.Name, sizes map[chunks.Name]int) {
	sizes = map[chunks.Name]int{}
	total := 0
	for _, one := range all {
		if one.out || len(one.missing) == 0 {
			continue
		}
		for _, chunk := range one.chunks {
			if _, known := sizes[chunk.Name]; known || one.missing[chunk.Name] == nil {
				continue
			}
			if total += chunk.Size; len(names) > 0 && (len(names) == batchChunks || total > batchBytes) {
				return names, sizes
			}
			names, sizes[chunk.Name] = append(names, chunk.Name), chunk.Size
		}
	}
	return names, sizes
}

// fetch fetches chunks and writes them. Files that one can't be had for are left out. An
// error is about the network, or the folder.
func (d *downloader) fetch(ctx context.Context, tools *tools, all []*download, names []chunks.Name, sizes map[chunks.Name]int) (err error) {
	if tools.sealer == nil {
		if tools.sealer, err = chunks.NewSealer(); err != nil {
			return err
		}
	}
	g, err := openGround(d.folder)
	if err != nil {
		return err
	}
	defer g.close()
	files := map[*download]*os.File{}
	defer func() {
		for _, file := range files {
			file.Close()
		}
	}()
	for _, one := range all {
		if one.out || !one.needs(names) {
			continue
		}
		file, err := openUnfinished(g, one, false)
		if err != nil {
			return fmt.Errorf("open an unfinished file: %w", err) // it's gone, so all of it begins again
		}
		files[one] = file
	}
	giveUp := func(name chunks.Name, why error) error {
		for _, one := range all {
			if !one.out && one.missing[name] != nil {
				if err := d.fail(ctx, one, g, why); err != nil {
					return err
				}
			}
		}
		return nil
	}

	tries := map[chunks.Name]int{}
	for len(names) > 0 {
		links, err := d.server.Downloads(ctx, d.library.String(), names)
		if errors.Is(err, ErrNotThere) || errors.Is(err, ErrInvalid) {
			if len(names) == 1 {
				return giveUp(names[0], err)
			}
			for _, half := range [][]chunks.Name{names[:len(names)/2], names[len(names)/2:]} { // it's about one of them
				if err := d.fetch(ctx, tools, all, half, sizes); err != nil {
					return err
				}
			}
			return nil
		}
		if err != nil {
			return err
		}
		if len(links) != len(names) {
			return fmt.Errorf("%w: %d links for %d chunks", ErrInvalid, len(links), len(names))
		}
		d.step("linked")
		errs, err := d.fetchAll(ctx, g, tools.sealer, files, names, links, sizes)
		if err != nil {
			return err
		}
		var again []chunks.Name
		for i, name := range names {
			if errs[i] == nil {
				continue
			}
			if tries[name]++; tries[name] < maxTries { // with a new link
				again = append(again, name)
			} else if err := giveUp(name, errs[i]); err != nil {
				return err
			}
		}
		names = names[:0:0]
		for _, name := range again { // unless its files are out by now
			for _, one := range all {
				if !one.out && one.missing[name] != nil {
					names = append(names, name)
					break
				}
			}
		}
	}
	return nil
}

func (d *download) needs(names []chunks.Name) bool {
	for _, name := range names {
		if d.missing[name] != nil {
			return true
		}
	}
	return false
}

// fetchAll fetches each chunk from its link, a few at once. errs says for each what's wrong with
// it or its link, and err what's wrong with the network or the folder.
func (d *downloader) fetchAll(ctx context.Context, g *ground, sealer *chunks.Sealer, files map[*download]*os.File, names []chunks.Name,
	links []Link, sizes map[chunks.Name]int) (errs []error, err error) {
	errs = make([]error, len(names))
	var (
		running sync.WaitGroup
		mu      sync.Mutex // for sealer, for what's written, and for err
	)
	broken := func(why error) { // no more begin, but the others may still arrive
		if err == nil {
			err = why
		}
	}
	for i, name := range names {
		if d.lane.enter(ctx) != nil {
			break
		}
		mu.Lock()
		enough := err != nil
		mu.Unlock()
		if enough {
			d.lane.leave()
			break
		}
		running.Go(func() {
			sealed, why := d.server.Fetch(ctx, links[i], sizes[name]+chunks.Overhead)
			d.lane.leave()
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(why, ErrLinkEnded), errors.Is(why, ErrRefused):
				errs[i] = why
				return
			case why != nil:
				broken(why)
				return
			}
			d.traffic.moved(true, len(sealed))
			data, why := sealer.Open(d.keys, d.library, name, sealed)
			if why != nil {
				errs[i] = why
				return
			}
			for one, file := range files {
				if one.out || one.missing[name] == nil {
					continue
				}
				if why := d.write(one, file, name, data); why != nil {
					if why := d.fail(ctx, one, g, why); why != nil {
						broken(why)
						return
					}
				}
			}
			d.progress = true
			if time.Since(d.counted) > tellEvery && d.table.TryLock() { // it's not worth waiting for
				d.counted, d.stale = time.Now(), true
				why := d.tell(ctx, false)
				d.table.Unlock()
				if why != nil {
					broken(why)
					return
				}
			}
			d.step("arrived")
		})
	}
	running.Wait()
	if err == nil {
		err = ctx.Err()
	}
	return errs, err
}

// end checks the files that are complete, and gives them what else belongs to a file.
func (d *downloader) end(ctx context.Context, all []*download, mode fs.FileMode) (done []finished, err error) {
	g, err := openGround(d.folder)
	if err != nil {
		return nil, err
	}
	defer g.close()
	for i, one := range all {
		if one.out {
			continue
		}
		if len(g.spots) > maxSpots {
			g.forget()
		}
		stat, err := d.complete(ctx, g, one, mode)
		if err != nil {
			if err := d.fail(ctx, one, g, err); err != nil {
				return nil, err
			}
			continue
		}
		if i == len(all)-1 {
			d.step("complete")
		}
		done = append(done, finished{in: one.in, mine: one.mine, stat: stat})
	}
	return done, nil
}

func (d *downloader) complete(ctx context.Context, g *ground, one *download, mode fs.FileMode) (Stat, error) {
	file, err := openUnfinished(g, one, false)
	if err != nil {
		return Stat{}, err
	}
	defer file.Close()
	// Read from the disk again, so that this is what will be there. One byte more, to see
	// that there's no more.
	content, err := d.keys.NameOf(&untilDone{ctx, io.LimitReader(file, one.in.Size+1)})
	if err != nil {
		return Stat{}, err
	}
	if content != one.in.ContentID {
		return Stat{}, errDoesntFit
	}
	if one.replaces() {
		if old := d.openOld(g, one); old != nil {
			err := keepAttributes(old, file)
			info, more := old.Stat()
			old.Close()
			if err := errors.Join(err, more); err != nil {
				return Stat{}, err
			}
			mode = info.Mode().Perm()
		}
	}
	mode &^= 0o111
	if one.in.Executable {
		mode |= mode & 0o444 >> 2 // for whoever can read it
	}
	if err := file.Chmod(mode); err != nil {
		return Stat{}, err
	}
	// Not every drive can keep every time, and then it's the one from now.
	if err := g.incoming.root.Chtimes(one.in.VersionID, time.Time{}, time.Unix(0, one.in.ModifiedNS)); err != nil {
		slog.Debug("can't set the time of a file", "folder", d.folder.Path, "err", err)
	}
	// The disk's own memory is emptied once for all files, when they're put in place.
	if err := unix.Fsync(int(file.Fd())); err != nil {
		return Stat{}, os.NewSyscallError("fsync", err)
	}
	info, err := file.Stat()
	if err != nil {
		return Stat{}, err
	}
	return statOf(info), nil
}

// fail lets one file wait, and says why. It returns an error if err isn't about that file.
func (d *downloader) fail(ctx context.Context, one *download, g *ground, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !HasMarker(d.folder.Path, d.folder.Marker) {
		return errAway
	}
	one.out = true
	why := Unwritable
	switch {
	case errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		why = NoRoom
	case errors.Is(err, errDoesntFit), errors.Is(err, ErrNotThere), errors.Is(err, ErrInvalid), errors.Is(err, ErrRefused),
		errors.Is(err, ErrLinkEnded), errors.Is(err, chunks.ErrDamaged):
		why = Failing
	}
	slog.Warn("can't download a file", "folder", d.folder.Path, "file", one.in.Path, "why", why, "err", err)
	if g != nil && (why == NoRoom || errors.Is(err, errDoesntFit)) {
		// It would keep the disk full, or be the same the next time.
		if err := g.incoming.root.Remove(one.in.VersionID); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("can't remove an unfinished file", "folder", d.folder.Path, "err", err)
		}
	}
	d.table.Lock()
	defer d.table.Unlock()
	d.stale = true
	// Newer news doesn't have to wait for this.
	list, err := d.index.incoming(ctx, d.index.db, `id = ?`, one.in.ID)
	if err != nil || len(list) == 0 || list[0].Change != one.in.Change {
		return err
	}
	return d.index.hold(ctx, d.index.db, one.in.ID, why, 0, retryAt(why, time.Now()))
}
