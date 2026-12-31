package files

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"uuid"
)

func (w *world) changes(t *testing.T, after int64) []File {
	t.Helper()
	files, err := w.Changes(t.Context(), w.ada, w.library, after)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// expectChanges compares what changed after a number with "number path", and - before the
// path of a deleted file.
func (w *world) expectChanges(t *testing.T, after int64, want ...string) {
	t.Helper()
	got := []string{}
	for _, file := range w.changes(t, after) {
		deleted := ""
		if file.Deleted {
			deleted = "-"
		}
		got = append(got, fmt.Sprintf("%d %s%s", file.Change, deleted, file.Path))
	}
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Errorf("after %d: got %q, want %q", after, got, want)
	}
}

func TestChanges(t *testing.T) {
	w := newWorld(t)
	first, second := w.add(t, "first", "a"), w.add(t, "second", "b")
	w.add(t, "third", "c")
	u := edited(first, "d")
	u.Files[0].Executable = true
	edit := w.commit(t, u)[0]
	expectResults(t, "delete", w.apply(t, deleteIt(second)), Committed)

	w.expectChanges(t, 0, "3 third", "4 first", "5 -second")
	w.expectChanges(t, 4, "5 -second")
	w.expectChanges(t, 5)
	want := File{ID: first.FileID, VersionID: edit.VersionID, Path: "first", Size: 1000, ContentID: nameOf("d"),
		ModifiedNS: 1_798_588_800_000_000_000, Executable: true, Change: 4,
		Device: "MacBook Pro", Branches: []Branch{}}
	if got := w.changes(t, 3)[0]; !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}

	// A path is blanked once a deleted file is gone for good.
	w.exec(t, `UPDATE files SET path = NULL, path_key = NULL WHERE id = $1`, second.FileID)
	w.expectChanges(t, 4, "5 -")
}

func TestChangesInParts(t *testing.T) {
	w := newWorld(t)
	file := w.add(t, "a", "a")
	w.exec(t, `INSERT INTO files (id, library_id, path, path_key, version_id, last_change)
		SELECT gen_random_uuid(), $1, n::text, n::text::bytea, $2, n FROM generate_series(2, 1001) AS n`, w.library, file.VersionID)
	first := w.changes(t, 0)
	if len(first) != 1000 || first[999].Change != 1000 {
		t.Fatalf("got %d files", len(first))
	}
	if rest := w.changes(t, first[999].Change); len(rest) != 1 || rest[0].Change != 1001 {
		t.Errorf("then got %+v", rest)
	}
}

// Somebody who follows the numbers while others commit gets every file.
func TestChangesWhileCommitting(t *testing.T) {
	w := newWorld(t)
	var uploads []uuid.UUID
	for i := range 8 {
		var paths []string
		for j := range 20 {
			paths = append(paths, fmt.Sprint(i, " ", j))
		}
		uploads = append(uploads, w.ready(t, upload(paths...)))
	}
	ctx, stop := context.WithCancel(t.Context())
	seen, last := map[string]bool{}, int64(0)
	follow := func() {
		files, err := w.Changes(t.Context(), w.ada, w.library, last)
		if err != nil {
			t.Error(err)
			return
		}
		for _, file := range files {
			seen[file.Path], last = true, file.Change
		}
	}
	var reading, writing sync.WaitGroup
	reading.Go(func() {
		for ctx.Err() == nil {
			follow()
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
	follow()
	if len(seen) != 160 {
		t.Errorf("got %d of 160 files", len(seen))
	}
}

func TestVersions(t *testing.T) {
	w := newWorld(t)
	old := w.add(t, "a", "a")
	u := edited(old, "b")
	u.Chunks = append(u.Chunks, chunk("c"))
	u.Files[0].Chunks, u.Files[0].Size = []int{1, 0, 1}, 3000
	newer := w.commit(t, u)[0]
	empty := newFile("empty", "", 0)
	empty.Size, empty.Chunks = 0, nil
	none := w.commit(t, Upload{ID: uuid.New(), Files: []NewVersion{empty}})[0]

	got, err := w.Versions(t.Context(), w.ada, w.library, []uuid.UUID{newer.VersionID, none.VersionID, old.VersionID, newer.VersionID})
	three := []Chunk{chunk("c"), chunk("b"), chunk("c")}
	if want := [][]Chunk{three, {}, {chunk("a")}, three}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, %v, want %v", got, err, want)
	}
	for what, list := range map[string][]uuid.UUID{"none": nil, "101": make([]uuid.UUID, 101)} {
		_, err := w.Versions(t.Context(), w.ada, w.library, list)
		expectError(t, what, err, ErrInvalid)
	}
	_, err = w.Versions(t.Context(), w.ada, w.library, []uuid.UUID{old.VersionID, uuid.New()})
	expectError(t, "an unknown one", err, ErrNotFound)
}

func TestDownloads(t *testing.T) {
	w := newWorld(t)
	u := upload("a", "b", "c")
	w.start(t, u)
	w.send(t, u.ID, 1042, 0, 1)
	w.stored(t, u.ID, 0, 1)
	links, err := w.Downloads(t.Context(), w.ada, w.library, [][]byte{nameOf("b"), nameOf("a")})
	if err != nil || len(links) != 2 {
		t.Fatalf("got %d links, %v", len(links), err)
	}
	for i, position := range []int{1, 0} {
		if want := "https://bucket/" + w.object(t, u.ID, position).String(); links[i].URL != want {
			t.Errorf("link %d: got %s, want %s", i, links[i].URL, want)
		}
	}
	for what, names := range map[string][][]byte{"not stored": {nameOf("a"), nameOf("c")}, "unknown": {nameOf("x")}} {
		_, err := w.Downloads(t.Context(), w.ada, w.library, names)
		expectError(t, what, err, ErrNotFound)
	}
	for what, names := range map[string][][]byte{"none": nil, "101": make([][]byte, 101)} {
		_, err := w.Downloads(t.Context(), w.ada, w.library, names)
		expectError(t, what, err, ErrInvalid)
	}
}

func TestSomebodyElsesLibrary(t *testing.T) {
	w := newWorld(t)
	file := w.add(t, "a", "a")
	for what, library := range map[string]uuid.UUID{"Ada's library": w.library, "his own": w.others} {
		if _, err := w.Changes(t.Context(), w.bo, library, 0); library == w.library {
			expectError(t, "changes in "+what, err, ErrNotFound)
		}
		_, err := w.Versions(t.Context(), w.bo, library, []uuid.UUID{file.VersionID})
		expectError(t, "versions in "+what, err, ErrNotFound)
		_, err = w.Downloads(t.Context(), w.bo, library, [][]byte{nameOf("a")})
		expectError(t, "downloads in "+what, err, ErrNotFound)
	}
}

// The number in an answer is the file's own, or a device couldn't tell old news from new.
func TestOutcomeHasChange(t *testing.T) {
	w := newWorld(t)
	expect := func(what string, outcome Outcome, want int64) {
		t.Helper()
		if outcome.Change != want {
			t.Errorf("%s: got %d, want %d", what, outcome.Change, want)
		}
		for _, file := range w.changes(t, 0) {
			if file.ID == outcome.FileID && file.Change != want {
				t.Errorf("%s: the file is at %d, want %d", what, file.Change, want)
			}
		}
	}
	apply := func(changes ...Change) []Outcome {
		t.Helper()
		outcomes, err := w.Apply(t.Context(), w.by(), w.library, changes)
		if err != nil {
			t.Fatal(err)
		}
		return outcomes
	}
	a, b, c := w.add(t, "a", "a"), w.add(t, "b", "b"), w.add(t, "c", "c")
	expect("new", c, 3)
	expect("the same file again", w.add(t, "a", "a"), 1)
	a = w.commit(t, edited(a, "d"))[0]
	expect("an edit", a, 4)
	expect("the same edit", w.commit(t, edited(a, "d"))[0], 4)
	for _, what := range []string{"at once", "at once, again"} {
		outcomes := apply(moveTo(a, "x"), deleteIt(b), moveTo(c, "y"))
		expect("a delete "+what, outcomes[1], 5)
		expect("a move "+what, outcomes[0], 6)
		expect("another move "+what, outcomes[2], 7)
	}
	expect("the same contents bring it back", w.commit(t, edited(b, "b"))[0], 8)
	expect("an edit of that", w.commit(t, edited(b, "e"))[0], 9)
	if got := w.commit(t, edited(b, "a"))[0]; got != (Outcome{Result: Outdated}) {
		t.Errorf("outdated: got %+v", got)
	}
}
