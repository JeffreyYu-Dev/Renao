package files

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"
)

// cleaner returns one whose clock is some days ahead.
func (w *world) cleaner(days float64) *Cleaner {
	c := NewCleaner(w.db, w.bucket)
	c.ahead = time.Duration(days * 24 * float64(time.Hour))
	return c
}

// cleanUp cleans up as if some days had passed, and checks that nothing's wrong afterwards.
func (w *world) cleanUp(t *testing.T, days float64) {
	t.Helper()
	if err := w.cleaner(days).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.check(t)
	var unused int
	w.scan(t, []any{&unused}, `SELECT count(*) FROM chunks WHERE `+isUnused)
	if unused > 0 {
		t.Errorf("day %v: %d chunks are still there, and nothing uses them", days, unused)
	}
}

// check checks what has to be true at any moment.
func (w *world) check(t *testing.T) {
	t.Helper()
	count := func(what, query string) {
		t.Helper()
		var n int
		if w.scan(t, []any{&n}, `SELECT count(*) FROM (`+query+`) wrong`); n > 0 {
			t.Errorf("%d %s", n, what)
		}
	}
	count("libraries have a wrong stored_bytes", `
		SELECT 1 FROM libraries l WHERE stored_bytes <> (SELECT coalesce(sum(stored_size), 0) FROM chunks WHERE library_id = l.id AND stored_at IS NOT NULL)`)
	count("versions miss a chunk", `
		SELECT 1 FROM versions v WHERE size <> (SELECT coalesce(sum(c.size), 0) FROM version_chunks vc
			JOIN chunks c ON c.library_id = vc.library_id AND c.name = vc.chunk WHERE vc.version_id = v.id AND c.stored_at IS NOT NULL)`)
	count("files that aren't gone have no newest version", `
		SELECT 1 FROM files f WHERE path IS NOT NULL AND NOT EXISTS (SELECT 1 FROM versions WHERE id = f.version_id AND file_id = f.id)`)
	count("versions come from another file's", `
		SELECT 1 FROM versions v JOIN versions o ON o.id IN (v.parent_id, v.merged_id) WHERE o.file_id <> v.file_id OR o.number >= v.number`)
	count("objects are in use and in the trash", `SELECT 1 FROM bucket_trash JOIN chunks USING (object_key)`)
	w.checkBucket(t, true)
}

// checkBucket checks that all chunks can be downloaded, and that the database knows every object, if it should.
func (w *world) checkBucket(t *testing.T, all bool) {
	t.Helper()
	known := map[uuid.UUID]bool{}
	rows, err := w.db.Query(t.Context(), `SELECT object_key, stored_at IS NOT NULL FROM chunks UNION ALL SELECT object_key, false FROM bucket_trash`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	w.bucket.mu.Lock()
	defer w.bucket.mu.Unlock()
	for rows.Next() {
		var object uuid.UUID
		var stored bool
		if err := rows.Scan(&object, &stored); err != nil {
			t.Fatal(err)
		}
		known[object] = true
		if _, there := w.bucket.objects[object]; stored && !there {
			t.Errorf("chunk %v isn't in the bucket anymore", object)
		}
	}
	for object := range w.bucket.objects {
		if all && !known[object] {
			t.Errorf("nobody knows object %v", object)
		}
	}
}

// sameDay makes all versions from the same day, whenever the test runs.
func (w *world) sameDay(t *testing.T) {
	t.Helper()
	w.exec(t, `UPDATE versions SET created_at = date_trunc('day', now(), 'UTC') + number * interval '1 second'`)
}

// many makes a file whose versions have these contents, one after another.
func (w *world) many(t *testing.T, path string, contents ...string) (all []Outcome) {
	t.Helper()
	all = []Outcome{w.add(t, path, contents[0])}
	for _, c := range contents[1:] {
		all = append(all, w.commit(t, edited(all[len(all)-1], c))[0])
	}
	return all
}

func (w *world) number(t *testing.T, query string) (n int) {
	t.Helper()
	w.scan(t, []any{&n}, query)
	return n
}

// Each row of the table in the spec, on day 29 and on day 31.
func TestWhatIsKept(t *testing.T) {
	w := newWorld(t)
	edits := w.many(t, "edited", "a", "b", "c", "d")
	named, tagged := w.many(t, "named", "a", "b", "c"), w.many(t, "tagged", "a", "b", "c")
	title := "Sent to Bo"
	if err := errors.Join(w.Label(t.Context(), w.ada, named[1].VersionID, &title, nil), w.Label(t.Context(), w.ada, tagged[0].VersionID, nil, &title)); err != nil {
		t.Fatal(err)
	}
	days := w.many(t, "two days", "a", "b", "c", "d")
	branched := w.many(t, "branched", "a", "b")
	branch := w.commitFrom(t, "Mini", side(branched[0], "c"))
	branch = w.commitFrom(t, "Mini", side(branch, "d"))
	deleted := w.many(t, "deleted", "a", "e", "f")
	unfinished := upload("unfinished 1", "unfinished 2")
	w.start(t, unfinished)
	w.send(t, unfinished.ID, 1042, 0)
	expect(t, "one chunk", w.stored(t, unfinished.ID, 0))
	w.sameDay(t)
	w.exec(t, `UPDATE versions SET created_at = created_at - interval '1 day' WHERE file_id = $1 AND number <= 2`, days[0].FileID)
	w.apply(t, deleteIt(deleted[2]))

	trees := func(what string, want map[string]Outcome) {
		t.Helper()
		for tree, file := range want {
			w.expectTree(t, what, file, tree)
		}
	}
	all := map[string]Outcome{
		"1a 2b<1 3c<2 4d<3 | 4": edits[0], "1a 2b<1 3c<2 | 3": named[0], "1a 2b<1 3c<1 4d<3 | 2 | 4@Mini": branched[0], "1a 2e<1 3?<2 | 3": deleted[0],
	}
	w.cleanUp(t, 29)
	trees("day 29", all)
	w.expectTree(t, "day 29", days[0], "1a 2b<1 3c<2 4d<3 | 4")
	if list, err := w.Deleted(t.Context(), w.ada, w.library, 0); err != nil || len(list) != 1 {
		t.Errorf("day 29: got %+v, %v", list, err)
	}
	if left, err := w.Missing(t.Context(), w.ada, unfinished.ID); err != nil || !slices.Equal(left, []int{1}) {
		t.Errorf("day 29: missing %v, %v", left, err)
	}
	if n := w.number(t, `SELECT count(*) FROM bucket_trash`); n > 0 {
		t.Errorf("day 29: %d objects are in the trash", n)
	}

	w.cleanUp(t, 31)
	trees("day 31", map[string]Outcome{
		"4d | 4": edits[0], "2b 3c<2 | 3": named[0], "1a 3c<1 | 3": tagged[0], "2b 4d<2 | 4": days[0],
		// Without the first one, they'd have nothing in common.
		"1a 2b<1 4d<1 | 2 | 4@Mini": branched[0],
	})
	if n := w.number(t, `SELECT count(*) FROM uploads WHERE result IS NULL`); n > 0 {
		t.Errorf("day 31: %d uploads are still open", n)
	}
	// Those of the deleted file that nothing else has, e and f, and both of the unfinished upload. Only one of
	// those was sent.
	if n := w.number(t, `SELECT count(*) FROM bucket_trash`); n != 4 {
		t.Errorf("day 31: %d objects are in the trash", n)
	}
	if len(w.bucket.objects) != 7 {
		t.Errorf("day 31: %d objects are in the bucket", len(w.bucket.objects))
	}
	w.expectGone(t, deleted[2])

	// It's settled, and becomes an older version then.
	w.settle(t, w.seen(t, branched[0].FileID, branched[1].VersionID))
	w.sameDay(t)
	w.cleanUp(t, 29)
	w.expectTree(t, "settled, day 29", branched[0], "1a 2b<1 4d<1 5b<2+4 | 5")
	w.cleanUp(t, 31)
	w.expectTree(t, "settled, day 31", branched[0], "5b | 5")

	w.cleanUp(t, 37.9)
	if len(w.bucket.objects) != 7 {
		t.Errorf("before 7 days: %d objects are in the bucket", len(w.bucket.objects))
	}
	w.cleanUp(t, 38.1)
	if len(w.bucket.objects) != 4 || w.number(t, `SELECT count(*) FROM bucket_trash`) != 0 {
		t.Errorf("after 7 days: %d objects are in the bucket", len(w.bucket.objects))
	}
}

// expectGone checks what's left of a file that was deleted long ago. last is its last version.
func (w *world) expectGone(t *testing.T, last Outcome) {
	t.Helper()
	list := w.changes(t, 0)
	at := slices.IndexFunc(list, func(f File) bool { return f.ID == last.FileID })
	if at < 0 {
		t.Fatal("a computer that was off for months can't learn that it's deleted")
	}
	if f := list[at]; !f.Deleted || f.Path != "" || f.VersionID != last.VersionID || len(f.ContentID) != 32 || f.Size != 0 {
		t.Errorf("got %+v", f)
	}
	before := w.lastChange(t)
	for what, u := range map[string]Upload{"an edit": edited(last, "a"), "a second edit": side(last, "b"), "an unknown edit": joined(last, "c")} {
		if got := w.commit(t, u)[0]; got != (Outcome{Result: Gone}) {
			t.Errorf("%s: got %+v", what, got)
		}
	}
	expectResults(t, "a move", w.apply(t, moveTo(last, "elsewhere")), Outdated)
	expectResults(t, "a delete", w.apply(t, deleteIt(last)), Committed)
	if w.lastChange(t) != before {
		t.Error("something changed about a file that's gone")
	}
	_, err := w.History(t.Context(), w.ada, last.FileID, 0)
	expectError(t, "history", err, ErrNotFound)
	_, err = w.Restore(t.Context(), w.by(), last.FileID, uuid.Nil())
	expectError(t, "restore", err, ErrNotFound)
	if deleted, err := w.Deleted(t.Context(), w.ada, w.library, 0); err != nil || slices.ContainsFunc(deleted, func(f DeletedFile) bool { return f.ID == last.FileID }) {
		t.Errorf("it's still listed: %+v, %v", deleted, err)
	}
	// The refused edits have chunks, which aren't needed.
	w.exec(t, `DELETE FROM uploads`)
}

// A computer that was off for months edits a version that nobody has anymore.
func TestEditOfRemovedVersion(t *testing.T) {
	w := newWorld(t)
	all := w.many(t, "a", "a", "b", "c")
	w.sameDay(t)
	w.cleanUp(t, 31)
	w.expectTree(t, "cleaned up", all[0], "3c | 3")
	got := w.commitFrom(t, "Mini", side(all[0], "d"))
	expectAnswer(t, "an edit", got, Branched, 4, uuid.Nil(), got.Branch)
	w.expectTree(t, "an edit", all[0], "3c 4d | 3 | 4@Mini")
	expectAnswer(t, "without side", w.commit(t, edited(all[1], "e"))[0], Outdated, 0, uuid.Nil(), uuid.Nil())
	expectResults(t, "a delete", w.apply(t, deleteIt(all[1])), Outdated)
	w.check(t)
}

// What was deleted and came back is a file like any other.
func TestCleanUpAfterRestore(t *testing.T) {
	w := newWorld(t)
	all := w.many(t, "a", "a", "b", "c")
	w.sameDay(t)
	w.apply(t, deleteIt(all[2]))
	w.exec(t, `UPDATE files SET deleted_at = deleted_at - interval '29 days'`)
	w.restore(t, all[0].FileID, all[0].VersionID)
	w.sameDay(t)
	w.cleanUp(t, 29)
	w.expectTree(t, "day 29", all[0], "1a 2b<1 3c<2 4a<3 | 4")
	w.cleanUp(t, 31)
	w.expectTree(t, "day 31", all[0], "4a | 4")
	w.cleanUp(t, 400)
	w.expectFiles(t, "a year later", map[string]string{"a": "a"})
}

// busy makes a library in which there's something to do for each step, and returns how it is.
func (w *world) busy(t *testing.T) (state func() string) {
	t.Helper()
	edits := w.many(t, "edited", "a", "b", "c")
	w.apply(t, deleteIt(w.many(t, "deleted", "d", "e")[1]))
	u := upload("unfinished")
	w.send(t, u.ID, 1042, w.start(t, u)...)
	expect(t, "stored", w.stored(t, u.ID, 0))
	w.sameDay(t)
	return func() string {
		return fmt.Sprintf("%s; %d versions, %d chunks, %d in the trash, %d in the bucket, %d bytes, %d uploads", w.tree(t, edits[0].FileID),
			w.number(t, `SELECT count(*) FROM versions`), w.number(t, `SELECT count(*) FROM chunks`),
			w.number(t, `SELECT count(*) FROM bucket_trash`), len(w.bucket.objects), w.storedBytes(t), w.number(t, `SELECT count(*) FROM uploads`))
	}
}

func TestCleanUpStopped(t *testing.T) {
	stopped := errors.New("stopped")
	const day31 = "3c | 3; 1 versions, 1 chunks, 5 in the trash, 6 in the bucket, 1042 bytes, 0 uploads"
	const day39 = "3c | 3; 1 versions, 1 chunks, 0 in the trash, 1 in the bucket, 1042 bytes, 0 uploads"
	for day, want := range map[float64]string{31: day31, 39: day39} {
		var all []string
		for after := 1; ; after++ {
			w := newWorld(t)
			state := w.busy(t)
			if day == 39 {
				w.cleanUp(t, 31)
			}
			c, steps, last := w.cleaner(day), 0, ""
			c.step = func(what string) error {
				if steps++; steps == after {
					last = what
					return stopped
				}
				return nil
			}
			err := c.Run(t.Context())
			w.check(t)
			w.cleanUp(t, day)
			if got := state(); got != want {
				t.Errorf("day %v, stopped after %d steps, %s: got %s, want %s", day, after, last, got, want)
			}
			if err == nil {
				break
			}
			if !errors.Is(err, stopped) {
				t.Fatal(err)
			}
			if !slices.Contains(all, last) {
				all = append(all, last)
			}
		}
		if want := map[float64]int{31: 4, 39: 5}[day]; len(all) != want {
			t.Errorf("day %v: it only stopped after %v", day, all)
		}
	}
}

// Each table, those that others refer to first.
var tables = []string{"users", "libraries", "files", "chunks", "versions", "version_chunks", "uploads", "upload_chunks", "bucket_trash", "side_branches"}

func TestBackup(t *testing.T) {
	w := newWorld(t)
	w.busy(t)
	w.cleanUp(t, 26)
	for _, table := range tables {
		w.exec(t, `CREATE TABLE backup_`+table+` AS TABLE `+table)
	}
	restoreBackup := func() {
		w.exec(t, `TRUNCATE `+strings.Join(tables, ", ")+` CASCADE`)
		for _, table := range tables {
			w.exec(t, `INSERT INTO `+table+` SELECT * FROM backup_`+table)
		}
	}
	versions := w.number(t, `SELECT count(*) FROM versions`)
	for day := 27; day <= 36; day++ {
		w.cleanUp(t, float64(day))
	}
	if left := w.number(t, `SELECT count(*) FROM versions`); left != 1 || versions != 5 {
		t.Fatalf("there were %d versions, and then %d", versions, left)
	}
	restoreBackup() // everything went on day 31, so it's from 6 days before the last run
	w.check(t)
	if n := w.number(t, `SELECT count(*) FROM versions`); n != versions {
		t.Errorf("there are %d versions, want %d", n, versions)
	}
	w.expectFiles(t, "the backup", map[string]string{"edited": "c"})
}

// large puts a file with n chunks in the library, without going through an upload.
func (w *world) large(t *testing.T, path string, n int) (file, version uuid.UUID) {
	t.Helper()
	file, version = uuid.New(), uuid.New()
	w.exec(t, `INSERT INTO files (id, library_id, path, path_key, version_id, last_change) VALUES ($1, $2, $3, $4, $5, 0)`, file, w.library, path, pathKey(path), version)
	w.exec(t, `INSERT INTO versions (id, file_id, size, content_id, modified_at, executable, user_id, device_name, number)
		VALUES ($1, $2, $3, $4, now(), false, $5, 'Mac', 1)`, version, file, n*1000, nameOf("a"), w.ada)
	w.exec(t, `INSERT INTO chunks (library_id, name, size, stored_size, object_key, stored_at)
		SELECT $1, sha256(($2 || n)::bytea), 1000, 1042, gen_random_uuid(), now() FROM generate_series(1, $3) n`, w.library, path, n)
	w.exec(t, `INSERT INTO version_chunks SELECT $1, n - 1, $2, sha256(($3 || n)::bytea) FROM generate_series(1, $4) n`, version, w.library, path, n)
	w.exec(t, `UPDATE libraries SET stored_bytes = stored_bytes + $2 WHERE id = $1`, w.library, n*1042)
	rows, err := w.db.Query(t.Context(), `SELECT object_key FROM version_chunks JOIN chunks ON name = chunk WHERE version_id = $1`, version)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var object uuid.UUID
		if err := rows.Scan(&object); err != nil {
			t.Fatal(err)
		}
		w.bucket.put(object, 1042)
	}
	return file, version
}

func TestCleanUpTooMuch(t *testing.T) {
	for _, test := range []struct {
		stay, goes int
		waits      bool
	}{{0, 1000, false}, {0, 1001, true}, {4000, 1001, true}, {4100, 1001, false}} {
		t.Run(fmt.Sprintf("%d of %d", test.goes, test.stay+test.goes), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			if test.stay > 0 {
				w.large(t, "stays", test.stay)
			}
			file, version := w.large(t, "goes", test.goes)
			w.apply(t, deleteIt(Outcome{FileID: file, VersionID: version}))
			// Another person's library has nothing to do with it.
			var theirs int
			w.exec(t, `INSERT INTO chunks (library_id, name, size, object_key) VALUES ($1, 'unused', 1, gen_random_uuid())`, w.others)
			left := func() int {
				w.scan(t, []any{&theirs}, `SELECT count(*) FROM chunks WHERE library_id = $1`, w.others)
				return w.number(t, `SELECT count(*) FROM chunks`) - theirs
			}
			if err := w.cleaner(31).Run(t.Context()); err != nil {
				t.Fatal(err)
			}
			w.check(t)
			if test.waits {
				if n := left(); n != test.stay+test.goes || w.number(t, `SELECT count(*) FROM files WHERE path = 'goes'`) != 1 {
					t.Errorf("%d chunks are left, or the file is gone", n)
				}
				if _, err := w.Versions(t.Context(), w.ada, w.library, []uuid.UUID{version}); err != nil {
					t.Error(err)
				}
				w.exec(t, `UPDATE libraries SET cleanup_confirmed = true WHERE id = $1`, w.library)
				w.cleanUp(t, 31)
			}
			if n := left(); n != test.stay || theirs != 0 {
				t.Errorf("%d chunks are left, and %d of somebody else", n, theirs)
			}
			if w.number(t, `SELECT count(*) FROM libraries WHERE cleanup_confirmed`) != 0 {
				t.Error("it's confirmed for the next time too")
			}
		})
	}
}

func TestOnlyOneCleansUp(t *testing.T) {
	w := newWorld(t)
	state := w.busy(t)
	before := state()
	first, second := w.cleaner(31), w.cleaner(31)
	first.step = func(string) error {
		first.step = func(string) error { return nil }
		if err := second.Run(t.Context()); err != nil {
			t.Error(err)
		}
		if n := w.number(t, `SELECT count(*) FROM versions`); n != 5 {
			t.Errorf("a second one worked at the same time: %d versions are left", n)
		}
		return nil
	}
	if err := first.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if state() == before {
		t.Error("nothing was cleaned up")
	}
	// The lock is free again.
	w.cleanUp(t, 39)
	if len(w.bucket.objects) != 1 {
		t.Errorf("%d objects are in the bucket", len(w.bucket.objects))
	}
}

type brokenRemover struct {
	*fakeBucket
	left int // how many work before the others fail
}

func (b *brokenRemover) Delete(ctx context.Context, object uuid.UUID) error {
	b.mu.Lock()
	b.left--
	broken := b.left < 0
	b.mu.Unlock()
	if broken {
		return errors.New("the bucket is away")
	}
	return b.fakeBucket.Delete(ctx, object)
}

func TestBucketAway(t *testing.T) {
	w := newWorld(t)
	w.busy(t)
	w.cleanUp(t, 31)
	c := w.cleaner(39)
	c.bucket = &brokenRemover{w.bucket, 2}
	if err := c.Run(t.Context()); err == nil {
		t.Error("nobody hears of it")
	}
	w.check(t)
	if trash := w.number(t, `SELECT count(*) FROM bucket_trash`); trash != 3 || len(w.bucket.objects) != 4 {
		t.Errorf("%d are in the trash and %d in the bucket", trash, len(w.bucket.objects))
	}
	c.bucket = nil // no credentials to delete
	if err := c.Run(t.Context()); err != nil || w.number(t, `SELECT count(*) FROM bucket_trash`) != 3 {
		t.Errorf("without a bucket: %v", err)
	}
	w.cleanUp(t, 39)
	if len(w.bucket.objects) != 1 {
		t.Errorf("%d objects are in the bucket", len(w.bucket.objects))
	}
}

// Computers upload, edit, delete and restore files with the same few contents, while the job removes whatever it
// can. Time is made to fly: what was replaced, deleted or trashed is old at once, and some uploads run out.
func TestCleanUpWhileUploading(t *testing.T) {
	w := newWorld(t)
	contents := []string{"a", "b", "c", "d", "e", "f"}
	ctx, stop := context.WithTimeout(t.Context(), 6*time.Second)
	defer stop()
	var running sync.WaitGroup
	var finished, ranOut [4]int
	for i := range finished {
		running.Go(func() {
			r := rand.New(rand.NewPCG(uint64(i), 0))
			var mine []Outcome
			for ctx.Err() == nil {
				var err error
				switch at := r.IntN(max(len(mine), 1)); {
				case len(mine) < 3 || r.IntN(3) > 0:
					u := upload(uuid.New().String())
					u.Chunks = []Chunk{chunk(contents[r.IntN(len(contents))]), chunk(fmt.Sprint("only ", i, r.IntN(3)))}
					u.Files[0].Size, u.Files[0].Chunks = 2000, []int{0, 1}
					if len(mine) > 3 {
						u.Files[0].FileID, u.Files[0].BasedOn, u.Files[0].Path, u.Files[0].Side = mine[at].FileID, mine[at].VersionID, "", true
						u.Files[0].ContentID = nameOf(uuid.New().String())
					}
					var o *Outcome
					if o, err = w.sendWhole(t.Context(), u); errors.Is(err, ErrNotFound) {
						ranOut[i]++
						continue
					}
					if err == nil && o.Result != Gone && o.Result != Outdated {
						finished[i]++
						if len(mine) > 3 {
							mine[at] = *o
						} else {
							mine = append(mine, *o)
						}
					}
				case r.IntN(2) == 0:
					_, err = w.Apply(t.Context(), w.by(), w.library, []Change{deleteIt(mine[at])})
					mine = slices.Delete(mine, at, at+1)
				default:
					if _, err = w.Restore(t.Context(), w.by(), mine[at].FileID, mine[at].VersionID); errors.Is(err, ErrNotFound) {
						err = nil // the job was faster
					}
				}
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	runs := 0
	for ; ctx.Err() == nil; runs++ {
		for _, query := range []string{
			`UPDATE versions SET replaced_at = replaced_at - interval '31 days' WHERE replaced_at > now() - interval '30 days'`,
			`UPDATE files SET deleted_at = deleted_at - interval '31 days' WHERE deleted_at > now() - interval '30 days'`,
			`UPDATE bucket_trash SET trashed_at = trashed_at - interval '8 days'`,
			`UPDATE uploads SET expires_at = now() WHERE random() < 0.5`,
		} {
			w.exec(t, query)
		}
		if err := w.cleaner(0).Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	running.Wait()
	total, out := 0, 0
	for i := range finished {
		total, out = total+finished[i], out+ranOut[i]
	}
	t.Logf("%d uploads finished and %d ran out during %d runs", total, out, runs)
	if total < 50 || out == 0 || runs < 10 {
		t.Error("that's too few to say anything")
	}
	w.exec(t, `UPDATE uploads SET expires_at = now()`)
	if err := w.cleaner(0).Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	var wrong int
	w.scan(t, []any{&wrong}, `
		SELECT count(*) FROM versions v WHERE 2 <> (SELECT count(*) FROM version_chunks vc
			JOIN chunks c ON c.library_id = vc.library_id AND c.name = vc.chunk WHERE vc.version_id = v.id AND c.stored_at IS NOT NULL)`)
	if wrong > 0 {
		t.Errorf("%d versions miss a chunk", wrong)
	}
	// Here the trash is emptied at once, so an object can arrive after that. Really there are 7 days between.
	w.checkBucket(t, false)
	var bytes int64
	w.scan(t, []any{&bytes}, `SELECT coalesce(sum(stored_size), 0) FROM chunks WHERE stored_at IS NOT NULL AND library_id = $1`, w.library)
	if now := w.storedBytes(t); now != bytes {
		t.Errorf("stored_bytes is %d, and there are %d", now, bytes)
	}
}

// sendWhole uploads one file as a daemon does, or returns why it can't.
func (w *world) sendWhole(ctx context.Context, u Upload) (*Outcome, error) {
	missing, err := w.Start(ctx, w.ada, w.library, u)
	if err != nil {
		return nil, err
	}
	for {
		if len(missing) > 0 {
			chunks, _, err := w.chunks(ctx, w.ada, u.ID, missing)
			if err != nil {
				return nil, err
			}
			for _, chunk := range chunks {
				w.bucket.put(chunk.object, 1042)
			}
			if _, err := w.Stored(ctx, w.ada, u.ID, missing); err != nil {
				return nil, err
			}
		}
		finished, err := w.Finish(ctx, w.by(), u.ID)
		if err != nil {
			return nil, err
		}
		if len(finished.Files) > 0 {
			return &finished.Files[0], nil
		}
		missing = finished.Missing
	}
}

// The job removes a chunk just after an upload saw that it's there.
func TestStartWhileChunkGoes(t *testing.T) {
	w := newWorld(t)
	first := upload("a")
	w.ready(t, first)
	w.exec(t, `DELETE FROM uploads`)
	// A sequence doesn't go back with the transaction, so this happens once.
	w.exec(t, `CREATE SEQUENCE tries`)
	w.exec(t, `CREATE FUNCTION remove_chunk() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF nextval('tries') = 1 THEN DELETE FROM chunks; END IF;
		RETURN NEW;
	END $$`)
	w.exec(t, `CREATE TRIGGER remove_chunk BEFORE INSERT ON upload_chunks FOR EACH ROW EXECUTE FUNCTION remove_chunk()`)
	expect(t, "missing", w.start(t, upload("a")))
	if n := w.number(t, `SELECT nextval('tries')`); n != 3 {
		t.Errorf("it took %d tries", n-1)
	}
}
