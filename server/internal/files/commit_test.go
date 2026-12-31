package files

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
	"uuid"
)

func (w *world) by() Author { return Author{User: w.ada, Device: "MacBook Pro"} }

// ready starts an upload and stores its chunks.
func (w *world) ready(t *testing.T, u Upload) uuid.UUID {
	t.Helper()
	if missing := w.start(t, u); len(missing) > 0 {
		w.send(t, u.ID, 1042, missing...)
		expect(t, "not stored", w.stored(t, u.ID, missing...))
	}
	return u.ID
}

func (w *world) finish(t *testing.T, upload uuid.UUID) Finished {
	t.Helper()
	finished, err := w.Finish(t.Context(), w.by(), upload)
	if err != nil {
		t.Fatal(err)
	}
	return finished
}

// commit uploads files and returns the answers.
func (w *world) commit(t *testing.T, u Upload) []Outcome {
	t.Helper()
	finished := w.finish(t, w.ready(t, u))
	if len(finished.Missing) != 0 || len(finished.Files) != len(u.Files) {
		t.Fatalf("got %+v", finished)
	}
	return finished.Files
}

// add makes a new file.
func (w *world) add(t *testing.T, path, contents string) Outcome {
	t.Helper()
	return w.commit(t, Upload{ID: uuid.New(), Chunks: []Chunk{chunk(contents)}, Files: []NewVersion{newFile(path, contents, 0)}})[0]
}

// edited returns an upload with new contents for a file.
func edited(old Outcome, contents string) Upload {
	file := newFile("", contents, 0)
	file.FileID, file.BasedOn = old.FileID, old.VersionID
	return Upload{ID: uuid.New(), Chunks: []Chunk{chunk(contents)}, Files: []NewVersion{file}}
}

// files returns the paths that are there, with their contents, by name.
func (w *world) files(t *testing.T) map[string]string {
	t.Helper()
	rows, err := w.db.Query(t.Context(), `
		SELECT path, content_id FROM files JOIN versions ON versions.id = version_id
		WHERE library_id = $1 AND deleted_at IS NULL`, w.library)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	files := map[string]string{}
	for rows.Next() {
		var path string
		var id []byte
		if err := rows.Scan(&path, &id); err != nil {
			t.Fatal(err)
		}
		files[path] = "?"
		for _, contents := range []string{"a", "b", "c", "d", "e"} {
			if bytes.Equal(id, nameOf(contents)) {
				files[path] = contents
			}
		}
	}
	return files
}

func (w *world) expectFiles(t *testing.T, what string, want map[string]string) {
	t.Helper()
	if got := w.files(t); !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func (w *world) lastChange(t *testing.T) (n int64) {
	t.Helper()
	w.scan(t, []any{&n}, `SELECT last_change FROM libraries WHERE id = $1`, w.library)
	return n
}

func expectResult(t *testing.T, what string, got Outcome, want Result) {
	t.Helper()
	if got.Result != want {
		t.Errorf("%s: got %q, want %q", what, got.Result, want)
	}
}

func TestCommit(t *testing.T) {
	w := newWorld(t)
	first := w.add(t, "Soil report.docx", "a")
	if first.Result != Committed || first.Number != 1 {
		t.Fatalf("got %+v", first)
	}
	u := edited(first, "b")
	u.Chunks = append(u.Chunks, chunk("c"))
	u.Files[0].Chunks, u.Files[0].Size, u.Files[0].Executable = []int{1, 0, 1}, 3000, true
	second := w.commit(t, u)[0]
	if second.Result != Committed || second.Number != 2 || second.FileID != first.FileID {
		t.Fatalf("got %+v", second)
	}
	var (
		parent, user    uuid.UUID
		device          string
		size            int64
		modified        time.Time
		executable, old bool
		names           [][]byte
	)
	w.scan(t, []any{&parent, &user, &device, &size, &modified, &executable, &old}, `
		SELECT v.parent_id, v.user_id, v.device_name, v.size, v.modified_at, v.executable, p.replaced_at IS NOT NULL AND p.parent_id IS NULL
		FROM versions v JOIN versions p ON p.id = v.parent_id WHERE v.id = $1 AND v.replaced_at IS NULL`, second.VersionID)
	if parent != first.VersionID || user != w.ada || device != "MacBook Pro" || size != 3000 || modified.UnixNano() != u.Files[0].ModifiedNS || !executable || !old {
		t.Errorf("got parent %v, user %v, %q, %d bytes, %v, %v, %v", parent, user, device, size, modified, executable, old)
	}
	w.scan(t, []any{&names}, `SELECT array_agg(chunk ORDER BY position) FROM version_chunks WHERE version_id = $1`, second.VersionID)
	if !slices.EqualFunc(names, [][]byte{nameOf("c"), nameOf("b"), nameOf("c")}, bytes.Equal) {
		t.Errorf("the chunks are %x", names)
	}
	if n := w.lastChange(t); n != 2 {
		t.Errorf("the library is at %d", n)
	}
	w.commit(t, upload("x", "y", "z"))
	if n := w.lastChange(t); n != 5 {
		t.Errorf("after three more files the library is at %d", n)
	}
}

func TestFinishTwice(t *testing.T) {
	w := newWorld(t)
	u := upload("a", "b")
	w.ready(t, u)
	first, second := w.finish(t, u.ID), w.finish(t, u.ID)
	one, _ := json.Marshal(first)
	two, _ := json.Marshal(second)
	if string(one) != string(two) || len(first.Files) != 2 {
		t.Errorf("got %s, then %s", one, two)
	}
	var versions, held int
	w.scan(t, []any{&versions, &held}, `SELECT (SELECT count(*) FROM versions), (SELECT count(*) FROM upload_chunks)`)
	if versions != 2 || held != 0 {
		t.Errorf("there are %d versions, and the upload still holds %d chunks", versions, held)
	}
}

func TestFinishTooEarly(t *testing.T) {
	w := newWorld(t)
	u := upload("a", "b")
	w.start(t, u)
	w.send(t, u.ID, 100, 0)
	w.stored(t, u.ID, 0)
	if got := w.finish(t, u.ID); len(got.Files) != 0 || !slices.Equal(got.Missing, []int{1}) {
		t.Errorf("got %+v", got)
	}
	w.expectFiles(t, "too early", map[string]string{})
	_, err := w.Finish(t.Context(), Author{User: w.bo}, u.ID)
	expectError(t, "Bo", err, ErrNotFound)
}

func TestAnswers(t *testing.T) {
	w := newWorld(t)
	file := w.add(t, "a", "a")
	newest := w.commit(t, edited(file, "b"))[0]
	before := w.lastChange(t)

	same := w.commit(t, edited(file, "b"))[0]
	if same != newest {
		t.Errorf("the same contents, based on an old version: got %+v, want %+v", same, newest)
	}
	if again := w.add(t, "a", "b"); again != newest {
		t.Errorf("the same file from another computer: got %+v, want %+v", again, newest)
	}
	expectResult(t, "an old version", w.commit(t, edited(file, "c"))[0], Outdated)
	expectResult(t, "a taken name", w.add(t, "A", "c"), NameTaken)
	expectResult(t, "the same contents with another name", w.add(t, "A", "b"), NameTaken)
	unknown := edited(file, "c")
	unknown.Files[0].FileID = uuid.New()
	expectResult(t, "a file that's gone for good", w.commit(t, unknown)[0], Outdated)
	run := edited(newest, "b")
	run.Files[0].Executable = true
	if n := w.lastChange(t); n != before {
		t.Errorf("these changed something: %d, then %d", before, n)
	}
	expectResult(t, "executable", w.commit(t, run)[0], Committed)

	var held int
	w.scan(t, []any{&held}, `SELECT count(*) FROM upload_chunks`)
	if held == 0 {
		t.Error("nothing holds the chunks of refused edits")
	}
	w.expectFiles(t, "in the end", map[string]string{"a": "b"})
}

func TestAccentsAgree(t *testing.T) {
	w := newWorld(t)
	first := w.add(t, "\u00e9", "a") // é
	if second := w.add(t, "e\u0301", "a"); second != first {
		t.Errorf("the other é: got %+v, want %+v", second, first)
	}
}

func TestDeletedComesBack(t *testing.T) {
	w := newWorld(t)
	for _, contents := range []string{"a", "b"} {
		file := w.add(t, "file "+contents, "a")
		w.exec(t, `UPDATE files SET deleted_at = now() WHERE id = $1`, file.FileID)
		back := w.commit(t, edited(file, contents))[0]
		if back.Result != Committed || back.FileID != file.FileID || (back.VersionID == file.VersionID) != (contents == "a") {
			t.Errorf("%s: got %+v after %+v", contents, back, file)
		}
	}
	w.expectFiles(t, "back", map[string]string{"file a": "a", "file b": "b"})

	file := w.add(t, "c", "c")
	w.exec(t, `UPDATE files SET deleted_at = now() WHERE id = $1`, file.FileID)
	w.add(t, "C", "d")
	expectResult(t, "somebody took its name", w.commit(t, edited(file, "e"))[0], NameTaken)
}

func TestOneOfManyRefused(t *testing.T) {
	w := newWorld(t)
	w.add(t, "50", "a")
	var paths []string
	for i := range 100 {
		paths = append(paths, fmt.Sprint(i))
	}
	for i, outcome := range w.commit(t, upload(paths...)) {
		want := Committed
		if i == 50 {
			want = NameTaken
		}
		expectResult(t, paths[i], outcome, want)
	}
	if n := len(w.files(t)); n != 100 {
		t.Errorf("there are %d files", n)
	}
}

func TestTwoAtOnce(t *testing.T) {
	w := newWorld(t)
	file := w.add(t, "a", "start")
	for i := range 50 {
		var results [2]Outcome
		var both sync.WaitGroup
		for device := range results {
			upload := w.ready(t, edited(file, fmt.Sprintf("%d from %d", i, device)))
			both.Go(func() {
				finished, err := w.Finish(t.Context(), w.by(), upload)
				if err != nil || len(finished.Files) != 1 {
					t.Errorf("got %+v, %v", finished, err)
					return
				}
				results[device] = finished.Files[0]
			})
		}
		both.Wait()
		if results[0].Result == Outdated {
			results[0], results[1] = results[1], results[0]
		}
		if results[0].Result != Committed || results[1].Result != Outdated {
			t.Fatalf("got %+v", results)
		}
		file = results[0]
	}
	if file.Number != 51 {
		t.Errorf("the last one is %d", file.Number)
	}
}

// Somebody who has seen change 41 must never miss a 40 that arrives late.
func TestChangeNumbers(t *testing.T) {
	w := newWorld(t)
	var uploads []uuid.UUID
	for i := range 20 {
		uploads = append(uploads, w.ready(t, upload(fmt.Sprint(i, " x"), fmt.Sprint(i, " y"))))
	}
	ctx, stop := context.WithCancel(t.Context())
	var reading, writing sync.WaitGroup
	reading.Go(func() {
		for ctx.Err() == nil {
			var n, last int64
			err := w.db.QueryRow(t.Context(), `SELECT count(*), coalesce(max(last_change), 0) FROM files`).Scan(&n, &last)
			if err != nil || n != last {
				t.Errorf("%d files, and the last number is %d, %v", n, last, err)
				return
			}
		}
	})
	for _, id := range uploads {
		writing.Go(func() {
			if _, err := w.Finish(t.Context(), w.by(), id); err != nil {
				t.Error(err)
			}
		})
	}
	writing.Wait()
	stop()
	reading.Wait()
	if n := w.lastChange(t); n != 40 {
		t.Errorf("the library is at %d", n)
	}
}

func TestCommitLargestFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	u, began := large(80_000), time.Now()
	w.start(t, u)
	w.exec(t, `UPDATE chunks SET stored_at = now(), stored_size = size`)
	expectResult(t, "large", w.finish(t, u.ID).Files[0], Committed)
	if took := time.Since(began); took > 60*time.Second {
		t.Errorf("it took %v", took)
	}
}
