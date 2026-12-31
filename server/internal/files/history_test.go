package files

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"
)

func (w *world) history(t *testing.T, file Outcome) History {
	t.Helper()
	h, err := w.History(t.Context(), w.ada, file.FileID, 0)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// restore returns the answer for a version, or for the newest one if that's none.
func (w *world) restore(t *testing.T, file, version uuid.UUID) Outcome {
	t.Helper()
	o, err := w.Restore(t.Context(), w.from("Mini"), file, version)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestHistory(t *testing.T) {
	w := newWorld(t)
	first := w.add(t, "d/a", "a")
	second := w.commitFrom(t, "iMac", edited(first, "b"))
	mine := w.commitFrom(t, "Mini", side(first, "c"))
	h := w.history(t, first)
	if h.FileID != first.FileID || h.LibraryID != w.library || h.Path != "d/a" || h.Deleted || len(h.Versions) != 3 {
		t.Fatalf("got %+v", h)
	}
	three, two, one := h.Versions[0], h.Versions[1], h.Versions[2]
	if three.ID != mine.VersionID || three.Number != 3 || three.Newest || three.Branch != mine.Branch || three.ParentID != first.VersionID || three.Device != "Mini" {
		t.Errorf("got %+v", three)
	}
	if two.ID != second.VersionID || !two.Newest || two.Branch != uuid.Nil() || two.Size != 1000 || !bytes.Equal(two.ContentID, nameOf("b")) || time.Since(two.CreatedAt) > time.Minute {
		t.Errorf("got %+v", two)
	}
	if one.Newest || one.ParentID != uuid.Nil() || one.MergedID != uuid.Nil() || one.ModifiedNS != 1_798_588_800_000_000_000 {
		t.Errorf("got %+v", one)
	}
	w.settle(t, w.seen(t, first.FileID, second.VersionID))
	if newest := w.history(t, first).Versions[0]; !newest.Newest || newest.ParentID != second.VersionID || newest.MergedID != mine.VersionID {
		t.Errorf("after settling: got %+v", newest)
	}
	some, err := w.History(t.Context(), w.ada, first.FileID, 3)
	if err != nil || len(some.Versions) != 2 || some.Versions[0].Number != 2 {
		t.Errorf("before 3: got %+v, %v", some, err)
	}
	w.apply(t, deleteIt(w.newest(t, first)))
	if h := w.history(t, first); !h.Deleted || h.Path != "d/a" || len(h.Versions) != 4 {
		t.Errorf("deleted: got %+v", h)
	}
	_, err = w.History(t.Context(), w.bo, first.FileID, 0)
	expectError(t, "Bo", err, ErrNotFound)
	_, err = w.History(t.Context(), w.ada, first.FileID, -1)
	expectError(t, "before -1", err, ErrInvalid)
}

// newest returns a file with its newest version, as if that was just answered.
func (w *world) newest(t *testing.T, file Outcome) Outcome {
	t.Helper()
	for _, v := range w.history(t, file).Versions {
		if v.Newest {
			return Outcome{FileID: file.FileID, VersionID: v.ID, Number: v.Number}
		}
	}
	t.Fatal("no version is the newest")
	return Outcome{}
}

func TestDeleted(t *testing.T) {
	w := newWorld(t)
	list := func(before int64) (paths []string, files []DeletedFile) {
		t.Helper()
		files, err := w.Deleted(t.Context(), w.ada, w.library, before)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			paths = append(paths, f.Path)
		}
		return paths, files
	}
	a, b, c := w.add(t, "a", "a"), w.add(t, "b", "b"), w.add(t, "c", "c")
	if got, _ := list(0); got != nil {
		t.Errorf("got %v", got)
	}
	w.apply(t, deleteIt(b))
	w.apply(t, deleteIt(a), deleteIt(c))
	got, files := list(0)
	if !slices.Equal(got, []string{"c", "a", "b"}) {
		t.Fatalf("got %v", got)
	}
	last := files[2]
	if last.ID != b.FileID || last.VersionID != b.VersionID || last.Size != 1000 || last.Device != "MacBook Pro" ||
		time.Since(last.DeletedAt) > time.Minute || last.GoneAt.Sub(last.DeletedAt) != 30*24*time.Hour {
		t.Errorf("got %+v", last)
	}
	if got, _ := list(files[0].Change); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("before the first: got %v", got)
	}
	w.restore(t, a.FileID, uuid.Nil())
	if got, _ := list(0); !slices.Equal(got, []string{"c", "b"}) {
		t.Errorf("after restoring: got %v", got)
	}
	_, err := w.Deleted(t.Context(), w.bo, w.library, 0)
	expectError(t, "Bo", err, ErrNotFound)
}

func TestRestoreVersion(t *testing.T) {
	w := newWorld(t)
	first := w.add(t, "a", "a")
	second := w.commit(t, edited(first, "b"))[0]
	before, bytes := w.lastChange(t), w.storedBytes(t)
	third := w.restore(t, first.FileID, first.VersionID)
	if third.Result != Committed || third.Number != 3 || third.Change != before+1 {
		t.Errorf("got %+v", third)
	}
	w.expectListed(t, "restored", third)
	w.expectTree(t, "restored", first, "1a 2b<1 3a<2 | 3")
	if now := w.storedBytes(t); now != bytes {
		t.Errorf("%d bytes are stored, and %d before", now, bytes)
	}
	if again := w.restore(t, first.FileID, first.VersionID); again != third {
		t.Errorf("again: got %+v, want %+v", again, third)
	}
	if v := w.history(t, first).Versions[0]; v.Device != "Mini" || v.ModifiedNS != 1_798_588_800_000_000_000 {
		t.Errorf("got %+v", v)
	}
	// It can be undone.
	w.restore(t, first.FileID, second.VersionID)
	w.expectTree(t, "undone", first, "1a 2b<1 3a<2 4b<3 | 4")

	other := w.add(t, "other", "a")
	for what, restore := range map[string]func() error{
		"another file's version": func() error { _, err := w.Restore(t.Context(), w.by(), first.FileID, other.VersionID); return err },
		"no such file":           func() error { _, err := w.Restore(t.Context(), w.by(), uuid.New(), uuid.Nil()); return err },
		"Bo": func() error {
			_, err := w.Restore(t.Context(), Author{User: w.bo}, first.FileID, first.VersionID)
			return err
		},
	} {
		expectError(t, what, restore(), ErrNotFound)
	}
	w.expectTree(t, "none of these", first, "1a 2b<1 3a<2 4b<3 | 4")
}

// A side branch has nothing to do with it, and stays.
func TestRestoreBesideSideBranch(t *testing.T) {
	w := newWorld(t)
	first := w.add(t, "a", "a")
	w.commit(t, edited(first, "b"))
	w.commitFrom(t, "iMac", side(first, "c"))
	w.restore(t, first.FileID, first.VersionID)
	w.expectTree(t, "restored", first, "1a 2b<1 3c<1 4a<2 | 4 | 3@iMac")
}

func TestRestoreDeleted(t *testing.T) {
	w := newWorld(t)
	first := w.add(t, "a", "a")
	second := w.commit(t, edited(first, "b"))[0]
	w.apply(t, deleteIt(second))
	before := w.lastChange(t)
	back := w.restore(t, first.FileID, uuid.Nil())
	if back.Result != Committed || back.VersionID != second.VersionID || back.Change != before+1 {
		t.Errorf("got %+v", back)
	}
	w.expectFiles(t, "restored", map[string]string{"a": "b"})
	w.expectChanges(t, before, fmt.Sprintf("%d a", before+1))
	w.expectTree(t, "restored", first, "1a 2b<1 | 2")

	w.apply(t, deleteIt(second))
	w.restore(t, first.FileID, first.VersionID)
	w.expectFiles(t, "an older version", map[string]string{"a": "a"})
	w.expectTree(t, "an older version", first, "1a 2b<1 3a<2 | 3")

	// Its name is taken by now, in other capitals.
	w.apply(t, deleteIt(w.newest(t, first)))
	other := w.add(t, "A", "c")
	before = w.lastChange(t)
	for _, version := range []uuid.UUID{uuid.Nil(), second.VersionID} {
		if got := w.restore(t, first.FileID, version); got != (Outcome{Result: NameTaken}) {
			t.Errorf("got %+v", got)
		}
	}
	w.expectFiles(t, "refused", map[string]string{"A": "c"})
	if w.lastChange(t) != before {
		t.Error("a refusal changed something")
	}
	w.apply(t, moveTo(other, "B"))
	expectResult(t, "once it's free", w.restore(t, first.FileID, uuid.Nil()), Committed)
	w.expectFiles(t, "once it's free", map[string]string{"B": "c", "a": "a"})
}

func TestRestoreWhileCommitting(t *testing.T) {
	w := newWorld(t)
	for range 30 {
		first := w.add(t, uuid.New().String(), "a")
		second := w.commit(t, edited(first, "b"))[0]
		upload := w.ready(t, side(second, "c"))
		var both sync.WaitGroup
		var errs [2]error
		both.Go(func() { _, errs[0] = w.Restore(t.Context(), w.by(), first.FileID, first.VersionID) })
		both.Go(func() { _, errs[1] = w.Finish(t.Context(), w.from("Mini"), upload) })
		both.Wait()
		if errs != [2]error{} {
			t.Fatal(errs)
		}
		if tree := w.tree(t, first.FileID); tree != "1a 2b<1 3a<2 4c<2 | 3 | 4@Mini" && tree != "1a 2b<1 3c<2 4a<3 | 4" {
			t.Fatalf("got %s", tree)
		}
	}
}

func TestLabel(t *testing.T) {
	w := newWorld(t)
	first := w.add(t, "a", "a")
	text := func(s string) *string { return &s }
	expect := func(what, title, tag string) {
		t.Helper()
		if v := w.history(t, first).Versions[0]; v.Title != title || v.Tag != tag {
			t.Errorf("%s: got %q and %q", what, v.Title, v.Tag)
		}
	}
	for _, test := range []struct {
		what       string
		title, tag *string
		want       [2]string
	}{
		{"a title", text(" Sent to Bo "), nil, [2]string{"Sent to Bo", ""}},
		{"a tag", nil, text("final"), [2]string{"Sent to Bo", "final"}},
		{"another title", text("Sent"), nil, [2]string{"Sent", "final"}},
		{"none", text(""), text(" "), [2]string{"", ""}},
	} {
		if err := w.Label(t.Context(), w.ada, first.VersionID, test.title, test.tag); err != nil {
			t.Fatal(err)
		}
		expect(test.what, test.want[0], test.want[1])
	}
	for what, title := range map[string]*string{"nothing": nil, "a line": text("a\nb"), "too long": text(strings.Repeat("ü", 101))} {
		expectError(t, what, w.Label(t.Context(), w.ada, first.VersionID, title, nil), ErrInvalid)
	}
	expectError(t, "Bo", w.Label(t.Context(), w.bo, first.VersionID, text("mine"), nil), ErrNotFound)
	expect("none of these", "", "")
}
