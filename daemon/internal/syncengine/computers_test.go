package syncengine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"
)

// randomComputer is one of two in TestRandomComputers.
type randomComputer struct {
	*world
	name    string
	x       index
	folder  Folder
	noSwaps bool

	disk      sync.Mutex // held while the test changes files, and during its looks
	engine    *engine
	senders   [2]*sender
	receivers [2]*receiver
	crashed   bool

	seen    map[string]bool // all contents that were on this disk
	removed map[string]bool // and those that the test took away
	open    *os.File        // a program has it open, and may write to it later
}

// world is what the computers in TestRandomComputers share.
type world struct {
	t         *testing.T
	server    *memoryServer
	computers []*randomComputer

	mu      sync.Mutex // for what's below
	r       *rand.Rand
	changed int
	written map[string]bool // all contents that the test wrote. Each is another one
	calm    bool
	stop    func()
}

// crash is what a step panics with. The daemon is gone right there.
type crash struct{ c *randomComputer }

func (w *world) chance(of int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.calm && w.r.IntN(of) == 0
}

func (w *world) any() *randomComputer {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.computers[w.r.IntN(len(w.computers))]
}

// scan returns what's on a disk, even if that's changing right now.
func scan(root string) map[string]string {
	files := map[string]string{}
	fs.WalkDir(os.DirFS(root), ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == hidden {
			return fs.SkipDir
		}
		if err == nil && !d.IsDir() {
			if content, err := os.ReadFile(filepath.Join(root, p)); err == nil {
				files[p] = string(content)
			}
		}
		return nil
	})
	return files
}

// change does something to the files, unless a look is going on. held means that the caller has
// the table's lock.
func (c *randomComputer) change(held bool) {
	if !c.disk.TryLock() {
		return
	}
	defer c.disk.Unlock()
	if c.noSwaps && !held { // without swaps there's an instant when an edit gets lost
		if !c.engine.table.TryLock() {
			return
		}
		defer c.engine.table.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	before := scan(c.folder.Path)
	c.changed++
	if c.r.IntN(2) == 0 || !c.edit(before, held) {
		randomChange(c.r, c.folder.Path, c.changed)
	}
	after := scan(c.folder.Path)
	left := map[string]bool{}
	for _, content := range after {
		if n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(content), "new")); err == nil && n == c.changed {
			c.written[content] = true
		}
		c.seen[content], left[content] = true, true
	}
	for _, content := range before {
		c.seen[content] = true
		if !left[content] {
			c.removed[content] = true
		}
	}
}

// edit changes a file that's there, by its name or because it's still open. It says whether it did.
func (c *randomComputer) edit(files map[string]string, held bool) bool {
	content := fmt.Appendf(nil, "%*d", 1+c.r.IntN(20), c.changed)
	if held && c.editAside(content) {
		return true
	}
	// Mostly in the middle of a download, because that's when it matters.
	if c.open != nil && (held && c.r.IntN(2) == 0 || c.r.IntN(10) == 0) {
		// Not while something is compared or removed, because in that very instant it would be lost.
		if !held {
			if !c.engine.table.TryLock() {
				return false
			}
			defer c.engine.table.Unlock()
		}
		defer func() { c.open = nil }()
		defer c.open.Close()
		info, err := c.open.Stat()
		if err != nil || system(info).Nlink == 0 {
			return false // it was deleted, so nobody expects to see that again
		}
		old := make([]byte, info.Size())
		_, err = c.open.ReadAt(old, 0)
		if _, more := c.open.WriteAt(content, 0); errors.Join(more, c.open.Truncate(int64(len(content)))) != nil {
			c.t.Error("can't write to an open file")
		}
		if err == nil {
			c.removed[string(old)] = true
		}
		c.written[string(content)], c.seen[string(content)] = true, true
		return true
	}
	names := slices.Sorted(maps.Keys(files))
	if len(names) == 0 {
		return false
	}
	name := filepath.Join(c.folder.Path, names[c.r.IntN(len(names))])
	if c.open == nil && c.r.IntN(3) > 0 {
		if file, err := os.OpenFile(name, os.O_RDWR, 0); err == nil {
			c.open = file
		}
		return false
	}
	if _, err := os.Lstat(name); err != nil {
		return false
	}
	return os.WriteFile(name, content, 0o600) == nil
}

// editAside writes to a file that a download has just taken from its place, as a program does that
// has had it open since before.
func (c *randomComputer) editAside(content []byte) bool {
	dir := filepath.Join(c.folder.Path, hidden, unfinished)
	underWay, err := c.x.incoming(c.t.Context(), c.x.db, selectDoing)
	if err != nil {
		c.t.Error(err)
	}
	for _, in := range underWay {
		name := filepath.Join(dir, in.Put.Version)
		if in.Doing == movingFile || in.Doing == deleting {
			name += aside
		}
		was, err := os.ReadFile(name)
		if err != nil || !c.seen[string(was)] || in.Doing == puttingNew && c.server.has(in.Put.Version, string(was)) {
			continue // it's the new one, before its swap or after it was undone
		}
		if os.WriteFile(name, content, 0o600) != nil {
			continue
		}
		c.removed[string(was)] = true
		c.written[string(content)], c.seen[string(content)] = true, true
		return true
	}
	return false
}

func (c *randomComputer) look() {
	c.disk.Lock()
	defer c.disk.Unlock()
	if again, err := c.engine.look(c.t.Context(), nil, true); err != nil || len(again) > 0 {
		c.t.Errorf("%s: again %q, %v", c.name, again, err)
	}
}

// step is what can happen between any two steps of an upload or a download.
func (c *randomComputer) step(name string) {
	if name == "sent" || name == "arrived" { // several at once
		return
	}
	free := slices.Contains([]string{"split", "started", "linked", "stored", "finished", "settled", "begun", "complete"}, name)
	switch {
	case c.chance(40):
		c.mu.Lock()
		c.crashed = true
		c.stop()
		c.mu.Unlock()
		panic(crash{c})
	case c.chance(10):
		c.change(!free)
		if free && c.chance(2) {
			c.look()
		}
	}
}

// survives says whether do ended without a crash.
func survives(do func()) (ok bool) {
	defer func() {
		if what := recover(); what != nil {
			if _, is := what.(crash); !is {
				panic(what)
			}
			ok = false
		}
	}()
	do()
	return true
}

// start is the daemon after it was off.
func (c *randomComputer) start() {
	for {
		times := fast
		times.quiet = 0
		c.engine = newEngine(c.x.db, c.folder, times, func(State) {})
		c.mu.Lock()
		c.engine.batch = 1 + c.r.IntN(5)
		limits := Limits{AtOnce: 1 + c.r.IntN(4)}
		c.crashed = false
		c.mu.Unlock()
		if c.noSwaps {
			c.engine.swapFiles = func(from, to *os.File, old, new string) error { return errNoSwap }
		}
		c.engine.step = c.step
		ups, downs := newLanes(limits), newLanes(limits)
		library, keys := uuid.MustParse(testLibrary), testKeys(c.t)
		for i := range 2 {
			ups[i].limit, downs[i].limit = 10, 10
			c.senders[i] = &sender{uploader: newUploader(c.engine, c.server, library, keys, ups[i]), wake: c.engine.workers.add()}
			c.senders[i].more = c.engine.workers.tell
			c.receivers[i] = &receiver{downloader: newDownloader(c.engine, c.server, library, keys, downs[i]), wake: c.engine.workers.add(),
				news: make(chan struct{}, 1)}
		}
		if survives(c.look) {
			return
		}
	}
}

// run lets both computers upload and download until they've nothing to do, or something breaks.
func (w *world) run() (err error) {
	ctx, stop := context.WithCancel(w.t.Context())
	defer stop()
	w.mu.Lock()
	w.stop = stop
	w.mu.Unlock()
	var all sync.WaitGroup
	var mu sync.Mutex
	try := func(everything func(context.Context) error) {
		all.Go(func() {
			survives(func() {
				if why := everything(ctx); why != nil {
					mu.Lock()
					defer mu.Unlock()
					err = errors.Join(err, why)
				}
			})
		})
	}
	w.server.mu.Lock()
	latest := w.server.change
	w.server.mu.Unlock()
	for _, c := range w.computers {
		late := w.chance(4)
		for i := range 2 {
			if !late {
				c.receivers[i].latest.Store(latest)
			}
			c.receivers[i].progress = false
			try(c.senders[i].everything)
			try(c.receivers[i].everything)
		}
	}
	all.Wait()
	for _, c := range w.computers {
		if c.crashed || w.chance(20) {
			c.start()
		}
		c.check()
	}
	return err
}

// check looks for contents that nobody wrote, and for those that got lost.
func (c *randomComputer) check() {
	now := map[string]bool{}
	c.mu.Lock()
	defer c.mu.Unlock()
	for p, content := range scan(c.folder.Path) {
		now[content], c.seen[content] = true, true
		if !c.written[content] {
			c.t.Errorf("%s has %q at %s, which nobody wrote", c.name, content, p)
		}
	}
	c.server.mu.Lock()
	defer c.server.mu.Unlock()
	safe := map[string]bool{}
	for _, f := range c.server.files {
		for _, version := range f.history {
			safe[string(version.content)] = true
		}
	}
	for content := range c.seen {
		if !now[content] && !c.removed[content] && !safe[content] {
			c.t.Errorf("%s lost %q", c.name, content)
			c.removed[content] = true // it's enough to say so once
		}
	}
}

func (c *randomComputer) later() {
	for _, table := range []string{"files", "incoming"} {
		if _, err := c.x.db.Exec(`UPDATE `+table+` SET retry_at = ? WHERE retry_at > 0`, time.Now().Unix()-1); err != nil {
			c.t.Fatal(err)
		}
	}
}

// settleOne does what a person would about the first file that waits: it keeps the one that's
// here under a new name.
func (c *randomComputer) settleOne(nth int) bool {
	c.t.Helper()
	rows, err := c.x.rows(c.t.Context(), `waiting IN ('outdated', 'name_taken') ORDER BY id`)
	if err != nil {
		c.t.Fatal(err)
	}
	var stuck []string
	for _, r := range rows {
		stuck = append(stuck, r.Path)
	}
	for _, in := range arrivals(c.t, c.x) {
		if in.Waiting == NameTaken || in.Waiting == Outdated {
			stuck = append(stuck, in.Path)
		}
	}
	for _, p := range stuck {
		for at := p; at != ""; at = parent(at) { // it, or a file where it needs a folder
			full := filepath.Join(c.folder.Path, at)
			info, err := os.Lstat(full)
			if err != nil || info.IsDir() && at != p {
				continue
			}
			kept := filepath.Join(c.folder.Path, fmt.Sprintf("kept %s %d", c.name, nth))
			if info.IsDir() {
				err = os.Rename(full, kept)
			} else {
				content, readErr := os.ReadFile(full)
				err = errors.Join(readErr, os.WriteFile(kept, content, 0o600), os.Remove(full))
			}
			if err != nil {
				c.t.Fatal(err)
			}
			return true
		}
	}
	return c.choose()
}

// choose settles the first file with two edits: one of them wins, or all become files of their own.
func (c *randomComputer) choose() bool {
	c.t.Helper()
	files, err := readEdits(c.t.Context(), c.x)
	if err != nil {
		c.t.Fatal(err)
	}
	if len(files) == 0 {
		return false
	}
	one := files[0]
	c.mu.Lock()
	if keep := c.r.IntN(len(one.Seen) + 1); keep < len(one.Seen) {
		one.Keep = one.Seen[keep]
	} else {
		one.Separate = true
	}
	c.mu.Unlock()
	if got, err := c.server.settleFrom(c.t.Context(), c.name, testLibrary, []Settling{one}); err != nil || got[0].Result != committed {
		c.t.Fatalf("%s: %+v can't be settled: %+v, %v", c.name, one, got, err)
	}
	return true
}

// readEdits returns the files with two edits, and what there is to choose from.
func readEdits(ctx context.Context, x index) (files []Settling, err error) {
	rows, err := x.db.QueryContext(ctx, `SELECT server_file, version FROM edits WHERE folder_id = ? ORDER BY server_file, branch`, x.folder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var file, version string
		if err := rows.Scan(&file, &version); err != nil {
			return nil, err
		}
		if len(files) == 0 || files[len(files)-1].FileID != file {
			files = append(files, Settling{FileID: file})
		}
		last := &files[len(files)-1]
		last.Seen = append(last.Seen, version)
	}
	return files, rows.Err()
}

func (w *world) isDone() bool {
	for _, c := range w.computers {
		if heard, err := c.x.heard(w.t.Context()); err != nil || heard != w.server.change {
			return false
		}
		if len(changes(w.t, c.x)) > 0 || len(arrivals(w.t, c.x)) > 0 || edits(w.t, c.x) != "" {
			return false
		}
	}
	return true
}

// calmRound is a while in which nobody does anything. An hour later, what waits tries again.
func (w *world) calmRound(hourLater bool) {
	w.t.Helper()
	for _, c := range w.computers {
		if hourLater {
			c.later()
		}
		// Only where somebody asked for a look, as the daemon does.
		paths, all := c.engine.queue.take(time.Now().Add(time.Minute))
		if again, err := c.engine.look(w.t.Context(), paths, all); err != nil || len(again) > 0 {
			w.t.Errorf("%s: again %q, %v", c.name, again, err)
		}
	}
	if err := w.run(); err != nil {
		w.t.Fatal(err)
	}
}

// Whatever happens to the files on two computers, to their daemons and to the network, and
// whenever: in the end both have the same, and nothing that a person made was lost.
func TestRandomComputers(t *testing.T) {
	seeds := uint64(60) // it takes a while. SEEDS and SEED are for more of them
	switch {
	case os.Getenv("SEEDS") != "":
		seeds, _ = strconv.ParseUint(os.Getenv("SEEDS"), 10, 64)
	case raceEnabled:
		seeds = 10 // it makes the database very slow
	}
	from, _ := strconv.ParseUint(os.Getenv("SEED"), 10, 64)
	for seed := from; seed < from+seeds; seed++ {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			testRandomComputers(t, rand.New(rand.NewPCG(seed, 3)))
		})
	}
}

func testRandomComputers(t *testing.T, r *rand.Rand) {
	server := newMemoryServer(t)
	w := &world{t: t, server: server, r: r, written: map[string]bool{}, stop: func() {}}
	for i := range 2 {
		db := newDatabase(t)
		folder := newFolder(t, db)
		folder.Library = testLibrary
		w.computers = append(w.computers, &randomComputer{world: w, name: string(rune('A' + i)), x: index{db, folder.ID}, folder: folder,
			noSwaps: r.IntN(4) == 0, seen: map[string]bool{}, removed: map[string]bool{}})
	}
	for _, c := range w.computers {
		c.start()
	}
	trouble := func(call string) error {
		switch {
		case w.chance(20):
			return errors.New("no answer")
		case w.chance(40): // it ran out
			server.mu.Lock()
			clear(server.uploads)
			server.mu.Unlock()
		case w.chance(12): // while the server is being asked
			c := w.any()
			c.change(false)
			if call != "send" && call != "fetch" && w.chance(2) { // several of those run at once
				c.look()
			}
		}
		return nil
	}
	server.before, server.after = trouble, trouble

	for range 30 {
		for _, c := range w.computers {
			for !w.chance(3) {
				c.change(false)
			}
			if !w.chance(3) && !survives(c.look) {
				c.start()
			}
			if w.chance(5) {
				c.later()
			}
		}
		w.run()
	}

	w.mu.Lock()
	w.calm = true
	w.mu.Unlock()
	for nth := 0; ; nth++ {
		for _, c := range w.computers {
			c.look()
		}
		for i := range 9 {
			if w.calmRound(i%3 == 0); w.isDone() {
				break
			}
		}
		if w.isDone() {
			break
		}
		for _, c := range w.computers {
			for _, in := range arrivals(t, c.x) {
				if in.Waiting == Queued && in.RetryAt == 0 {
					rows, _ := c.x.rows(t.Context(), `change <> 'none'`)
					t.Fatalf("%s: nothing is under way, but this still waits for something: %+v\nrows: %+v", c.name, in, rows)
				}
			}
		}
		if nth > 200 || !w.computers[0].settleOne(nth) && !w.computers[1].settleOne(nth) {
			for _, c := range w.computers {
				rows, _ := c.x.rows(t.Context(), `change <> 'none'`)
				t.Errorf("%s doesn't settle: %+v\nnews: %+v\ndisk: %q", c.name, rows, arrivals(t, c.x), scan(c.folder.Path))
			}
			t.Fatalf("the server has %q", server.contents())
		}
	}

	for _, c := range w.computers {
		if got, want := disk(t, c.folder.Path), server.contents(); !maps.Equal(got, want) {
			t.Errorf("%s has %q\nthe server has %q", c.name, got, want)
		}
		rows, err := c.x.rows(t.Context(), `true`)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range rows {
			if there := server.files[f.ServerFile]; there == nil || there.deleted || there.path != f.Path || there.newest().id != f.ServerVersion || f.Sending || f.Asked != "" {
				t.Errorf("%s: %+v isn't what the server has: %+v", c.name, f, there)
			}
		}
		if left, err := os.ReadDir(filepath.Join(c.folder.Path, hidden, unfinished)); err != nil || len(left) > 0 {
			t.Errorf("%s: left over: %v, %v", c.name, left, err)
		}
	}
	versions, change := server.versionCount(), server.change
	for i := range 10 {
		for _, c := range w.computers {
			c.look()
		}
		w.calmRound(i%3 == 0)
	}
	if server.versionCount() != versions || server.change != change || !w.isDone() {
		t.Errorf("it doesn't come to rest: %d versions and change %d, then %d and %d", versions, change, server.versionCount(), server.change)
	}
	server.expectValid(t)
}
