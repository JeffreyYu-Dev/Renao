package files

import (
	"strings"
	"testing"
)

func (w *world) apply(t *testing.T, changes ...Change) []Result {
	t.Helper()
	outcomes, err := w.Apply(t.Context(), w.by(), w.library, changes)
	if err != nil {
		t.Fatal(err)
	}
	var results []Result
	for i, outcome := range outcomes {
		if outcome.Result == Committed && outcome.FileID != changes[i].FileID {
			t.Errorf("answer %d is for another file", i)
		}
		results = append(results, outcome.Result)
	}
	return results
}

func expectResults(t *testing.T, what string, got []Result, want ...Result) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s: got %v, want %v", what, got, want)
			return
		}
	}
}

func moveTo(file Outcome, path string) Change {
	return Change{FileID: file.FileID, BasedOn: file.VersionID, Path: path}
}

func deleteIt(file Outcome) Change {
	return Change{FileID: file.FileID, BasedOn: file.VersionID, Deleted: true}
}

func TestApply(t *testing.T) {
	w := newWorld(t)
	a, b := w.add(t, "a", "a"), w.add(t, "b", "b")
	for range 2 { // the first answer may get lost
		expectResults(t, "apply", w.apply(t, moveTo(a, "x/a"), deleteIt(b)), Committed, Committed)
		w.expectFiles(t, "apply", map[string]string{"x/a": "a"})
		if n := w.lastChange(t); n != 4 {
			t.Errorf("the library is at %d", n)
		}
	}
	expectResults(t, "a deleted one moves", w.apply(t, moveTo(b, "c")), Outdated)
	newer := w.commit(t, edited(a, "c"))[0]
	expectResults(t, "deleted, but edited elsewhere", w.apply(t, deleteIt(a)), Outdated)
	expectResults(t, "moved, and edited elsewhere", w.apply(t, moveTo(a, "a")), Committed)
	w.expectFiles(t, "both", map[string]string{"a": "c"})
	expectResults(t, "only capitals", w.apply(t, moveTo(newer, "A")), Committed)
	w.expectFiles(t, "only capitals", map[string]string{"A": "c"})
	expectResults(t, "deletes come first", w.apply(t, moveTo(w.add(t, "d", "d"), "a"), deleteIt(newer)), Committed, Committed)
	w.expectFiles(t, "deletes come first", map[string]string{"a": "d"})
}

func TestApplyInvalid(t *testing.T) {
	w := newWorld(t)
	a := w.add(t, "a", "a")
	for what, changes := range map[string][]Change{
		"none":              {},
		"1,001":             make([]Change, 1001),
		"twice":             {moveTo(a, "b"), deleteIt(a)},
		"no file":           {{BasedOn: a.VersionID, Path: "b"}},
		"no version":        {{FileID: a.FileID, Deleted: true}},
		"nothing":           {{FileID: a.FileID, BasedOn: a.VersionID}},
		"both":              {{FileID: a.FileID, BasedOn: a.VersionID, Path: "b", Deleted: true}},
		"out of the folder": {moveTo(a, "../b")},
	} {
		_, err := w.Apply(t.Context(), w.by(), w.library, changes)
		expectError(t, what, err, ErrInvalid)
	}
	_, err := w.Apply(t.Context(), Author{User: w.bo}, w.library, []Change{deleteIt(a)})
	expectError(t, "Bo", err, ErrNotFound)
	outcomes, err := w.Apply(t.Context(), Author{User: w.bo}, w.others, []Change{deleteIt(a)})
	if err != nil || outcomes[0].Result != Outdated {
		t.Errorf("Ada's file in Bo's library: got %v, %v", outcomes, err)
	}
	w.expectFiles(t, "none of these", map[string]string{"a": "a"})
}

func TestSwapNames(t *testing.T) {
	w := newWorld(t)
	a, b, c, d := w.add(t, "a", "a"), w.add(t, "b", "b"), w.add(t, "c", "c"), w.add(t, "d", "d")
	expectResults(t, "two", w.apply(t, moveTo(a, "b"), moveTo(b, "a")), Committed, Committed)
	w.expectFiles(t, "two", map[string]string{"b": "a", "a": "b", "c": "c", "d": "d"})
	expectResults(t, "three", w.apply(t, moveTo(a, "c"), moveTo(c, "a"), moveTo(b, "b")), Committed, Committed, Committed)
	w.expectFiles(t, "three", map[string]string{"c": "a", "a": "c", "b": "b", "d": "d"})

	expectResults(t, "one that stays", w.apply(t, moveTo(a, "D")), NameTaken)
	expectResults(t, "a chain that ends at one that stays", w.apply(t, moveTo(a, "b"), moveTo(b, "d")), NameTaken, NameTaken)
	expectResults(t, "two to one name", w.apply(t, moveTo(a, "e"), moveTo(b, "E")), Committed, NameTaken)
	expectResults(t, "a chain", w.apply(t, moveTo(b, "d"), moveTo(d, "f")), Committed, Committed)
	w.expectFiles(t, "in the end", map[string]string{"e": "a", "d": "b", "a": "c", "f": "d"})
}

func TestPathKey(t *testing.T) {
	for _, same := range [][2]string{
		{"\u00e9", "e\u0301"}, {"Photo.jpg", "photo.JPG"}, {"Straße", "STRASSE"}, {"\u00c9", "e\u0301"}, {"a/B", "A/b"},
	} {
		if string(pathKey(same[0])) != string(pathKey(same[1])) {
			t.Errorf("%q and %q are different", same[0], same[1])
		}
	}
	for _, different := range [][2]string{{"a/b", "ab"}, {"a", "a "}, {"e", "\u00e9"}} {
		if string(pathKey(different[0])) == string(pathKey(different[1])) {
			t.Errorf("%q and %q are the same", different[0], different[1])
		}
	}
	w := newWorld(t)
	long := strings.Repeat("ab/", 1365) + "c"
	expectResult(t, "4,096 bytes", w.add(t, long, "a"), Committed)
	if got := len(w.files(t)); got != 1 || len(long) != 4096 {
		t.Errorf("%d files with a path of %d bytes", got, len(long))
	}
}
