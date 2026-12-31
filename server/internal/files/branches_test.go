package files

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"uuid"
)

func (w *world) from(device string) Author { return Author{User: w.ada, Device: device} }

// side returns an upload with an edit that may become a side branch.
func side(old Outcome, contents string) Upload {
	u := edited(old, contents)
	u.Files[0].Side = true
	return u
}

// joined is a side edit by somebody who doesn't know any version of the file.
func joined(old Outcome, contents string) Upload {
	u := side(old, contents)
	u.Files[0].BasedOn = uuid.Nil()
	return u
}

// commitFrom uploads one file from another device.
func (w *world) commitFrom(t *testing.T, device string, u Upload) Outcome {
	t.Helper()
	finished, err := w.Finish(t.Context(), w.from(device), w.ready(t, u))
	if err != nil || len(finished.Files) != 1 {
		t.Fatalf("got %+v, %v", finished, err)
	}
	return finished.Files[0]
}

// tree writes a file's versions as "1a 2b<1 3c<1 | 2 | 3@iMac": number, contents and what it was made
// from, then the main line's newest, and then those of the side branches. +3 is what it merged.
func (w *world) tree(t *testing.T, file uuid.UUID) string {
	t.Helper()
	rows, err := w.db.Query(t.Context(), `
		SELECT v.number, v.content_id, p.number, m.number, v.replaced_at IS NULL,
			v.id = f.version_id, coalesce((SELECT device_name FROM side_branches s WHERE s.version_id = v.id), '')
		FROM files f JOIN versions v ON v.file_id = f.id LEFT JOIN versions p ON p.id = v.parent_id LEFT JOIN versions m ON m.id = v.merged_id
		WHERE f.id = $1 ORDER BY v.number`, file)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all, sides []string
	main := 0
	for rows.Next() {
		var number int
		var parent, merged *int
		var contents []byte
		var newest, isMain bool
		var device string
		if err := rows.Scan(&number, &contents, &parent, &merged, &newest, &isMain, &device); err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc([]string{"a", "b", "c", "d", "e"}, func(c string) bool { return bytes.Equal(contents, nameOf(c)) })
		one := fmt.Sprintf("%d%c", number, "?abcde"[at+1])
		if parent != nil {
			one += fmt.Sprintf("<%d", *parent)
		}
		if merged != nil {
			one += fmt.Sprintf("+%d", *merged)
		}
		all = append(all, one)
		if isMain {
			main = number
		}
		if device != "" {
			sides = append(sides, fmt.Sprintf("%d@%s", number, device))
		}
		if newest != (isMain || device != "") {
			t.Errorf("version %d is the newest: %v", number, newest)
		}
	}
	text := fmt.Sprintf("%s | %d", strings.Join(all, " "), main)
	if len(sides) > 0 {
		text += " | " + strings.Join(sides, " ")
	}
	return text
}

func (w *world) expectTree(t *testing.T, what string, file Outcome, want string) {
	t.Helper()
	if got := w.tree(t, file.FileID); got != want {
		t.Errorf("%s: got %q, want %q", what, got, want)
	}
}

// expectListed checks that what Changes says about a file belongs to an answer.
func (w *world) expectListed(t *testing.T, what string, answer Outcome) {
	t.Helper()
	list := w.changes(t, answer.Change-1)
	if len(list) != 1 || list[0].Change != answer.Change || list[0].ID != answer.FileID {
		t.Errorf("%s: got %+v for %+v", what, list, answer)
		return
	}
	if answer.Branch == uuid.Nil() {
		if list[0].VersionID != answer.VersionID {
			t.Errorf("%s: the main line is at %v, want %v", what, list[0].VersionID, answer.VersionID)
		}
		return
	}
	if !slices.ContainsFunc(list[0].Branches, func(b Branch) bool { return b.ID == answer.Branch && b.VersionID == answer.VersionID }) {
		t.Errorf("%s: got %+v for %+v", what, list[0].Branches, answer)
	}
}

// expectAnswer checks an answer, and that nothing changed if it has no new number.
func expectAnswer(t *testing.T, what string, got Outcome, result Result, number int, version, branch uuid.UUID) {
	t.Helper()
	if got.Result != result || got.Number != number || version != uuid.Nil() && got.VersionID != version || got.Branch != branch {
		t.Errorf("%s: got %+v, want %s %d %v on %v", what, got, result, number, version, branch)
	}
}

func TestSideBranch(t *testing.T) {
	w := newWorld(t)
	none := uuid.Nil()
	first := w.add(t, "Soil report.docx", "a")
	main := w.commitFrom(t, "iMac", edited(first, "b"))
	before := w.lastChange(t)
	expectAnswer(t, "without side", w.commit(t, edited(first, "c"))[0], Outdated, 0, none, none)
	if n := w.lastChange(t); n != before {
		t.Errorf("a refusal changed something: %d, then %d", before, n)
	}

	mine := w.commitFrom(t, "MacBook Pro", side(first, "c"))
	expectAnswer(t, "a second edit", mine, Branched, 3, none, mine.Branch)
	if mine.Branch == none || mine.Change != before+1 {
		t.Fatalf("got %+v", mine)
	}
	w.expectListed(t, "a second edit", mine)
	w.expectTree(t, "a second edit", first, "1a 2b<1 3c<1 | 2 | 3@MacBook Pro")
	if got := w.changes(t, 0)[0]; got.Device != "iMac" || len(got.Branches) != 1 || got.Branches[0].Device != "MacBook Pro" || got.VersionID != main.VersionID {
		t.Errorf("got %+v", got)
	}

	// None of these makes anything new.
	again := w.commitFrom(t, "Mini", side(first, "c"))
	expectAnswer(t, "the same edit from a third one", again, Branched, 3, mine.VersionID, mine.Branch)
	expectAnswer(t, "nothing new on the side branch", w.commit(t, side(mine, "c"))[0], Branched, 3, mine.VersionID, mine.Branch)
	expectAnswer(t, "a new file like the main line", w.add(t, "Soil report.docx", "b"), Committed, 2, main.VersionID, none)
	expectAnswer(t, "a new file like the side branch", w.add(t, "Soil report.docx", "c"), Branched, 3, mine.VersionID, mine.Branch)
	expectAnswer(t, "a new file like an old version", w.add(t, "Soil report.docx", "a"), Committed, 1, first.VersionID, none)
	expectAnswer(t, "joined like the main line", w.commit(t, joined(first, "b"))[0], Committed, 2, main.VersionID, none)
	expectAnswer(t, "joined like the side branch", w.commit(t, joined(first, "c"))[0], Branched, 3, mine.VersionID, mine.Branch)
	expectAnswer(t, "joined like an old version", w.commit(t, joined(first, "a"))[0], Committed, 1, first.VersionID, none)
	taken := w.add(t, "Soil report.docx", "d")
	expectAnswer(t, "a new file, otherwise", taken, NameTaken, 0, none, none)
	if taken.FileID != first.FileID || taken.Change != mine.Change {
		t.Errorf("a new file, otherwise: got %+v", taken)
	}
	if got := w.add(t, "soil report.docx", "d"); got != (Outcome{Result: NameTaken}) {
		t.Errorf("other capitals: got %+v", got)
	}
	if n := w.lastChange(t); n != mine.Change {
		t.Errorf("these changed something: %d, then %d", mine.Change, n)
	}

	more := w.commitFrom(t, "MacBook Pro", side(mine, "d"))
	expectAnswer(t, "one more on it", more, Branched, 4, none, mine.Branch)
	w.expectListed(t, "one more on it", more)
	w.expectTree(t, "one more on it", first, "1a 2b<1 3c<1 4d<3 | 2 | 4@MacBook Pro")
	other := w.commitFrom(t, "Mini", joined(first, "e"))
	expectAnswer(t, "joined, otherwise", other, Branched, 5, none, other.Branch)
	w.expectTree(t, "joined, otherwise", first, "1a 2b<1 3c<1 4d<3 5e | 2 | 4@MacBook Pro 5@Mini")
	if got := w.changes(t, 0)[0].Branches; len(got) != 2 || got[0].ID != mine.Branch || got[1].ID != other.Branch {
		t.Errorf("the oldest isn't first: %+v", got)
	}
	next := w.commitFrom(t, "iMac", side(main, "a"))
	expectAnswer(t, "the main line goes on", next, Committed, 6, none, none)
	w.expectTree(t, "the main line goes on", first, "1a 2b<1 3c<1 4d<3 5e 6a<2 | 6 | 4@MacBook Pro 5@Mini")

	agrees := w.commitFrom(t, "MacBook Pro", side(more, "a"))
	expectAnswer(t, "back to what the main line has", agrees, Committed, 6, next.VersionID, none)
	w.expectListed(t, "back to what the main line has", agrees)
	w.expectTree(t, "back to what the main line has", first, "1a 2b<1 3c<1 4d<3 5e 6a<2 | 6 | 5@Mini")
}

func TestSameContentsLater(t *testing.T) {
	w := newWorld(t)
	first := w.add(t, "a", "a")
	second := w.commit(t, side(w.commit(t, side(first, "b"))[0], "a"))[0]
	third := w.commit(t, side(first, "c"))[0]
	expectAnswer(t, "based on old contents that are back", third, Committed, 4, uuid.Nil(), uuid.Nil())
	w.expectTree(t, "based on old contents that are back", first, "1a 2b<1 3a<2 4c<3 | 4")

	mine := w.commit(t, side(second, "d"))[0]
	if mine.Result != Branched {
		t.Fatalf("got %+v", mine)
	}
	caughtUp := w.commit(t, side(third, "d"))[0]
	expectAnswer(t, "the main line has the same now", caughtUp, Committed, 6, uuid.Nil(), uuid.Nil())
	w.expectTree(t, "the main line has the same now", first, "1a 2b<1 3a<2 4c<3 5d<3 6d<4 | 6")
}

// A version can be cleaned up while somebody still has it.
func TestBasedOnUnknown(t *testing.T) {
	w := newWorld(t)
	first := w.add(t, "a", "a")
	other := w.add(t, "other", "e")
	u := side(first, "b")
	u.Files[0].BasedOn = uuid.New()
	expectResult(t, "gone", w.commit(t, u)[0], Branched)
	u = side(first, "c")
	u.Files[0].BasedOn = other.VersionID
	expectResult(t, "of another file", w.commit(t, u)[0], Branched)
	if got := w.tree(t, first.FileID); !strings.HasPrefix(got, "1a 2b 3c | 1 | ") {
		t.Errorf("got %q", got)
	}
}

func TestDeleteWithBranches(t *testing.T) {
	setUp := func(t *testing.T) (w *world, main, one, two Outcome) {
		w = newWorld(t)
		first := w.add(t, "a", "a")
		main = w.commitFrom(t, "iMac", side(first, "b"))
		one = w.commitFrom(t, "MacBook Pro", side(first, "c"))
		two = w.commitFrom(t, "Mini", side(first, "d"))
		return w, main, one, two
	}
	onBranch := func(file Outcome) Change {
		change := deleteIt(file)
		change.Branch = file.Branch
		return change
	}

	t.Run("the main line", func(t *testing.T) {
		w, main, one, _ := setUp(t)
		for range 2 {
			expectResults(t, "a delete", w.apply(t, deleteIt(main)), Outdated)
			w.expectTree(t, "a delete", main, "1a 2b<1 3c<1 4d<1 5c<2+3 | 5 | 4@Mini")
			w.expectFiles(t, "a delete", map[string]string{"a": "c"})
			if n := w.lastChange(t); n != 5 {
				t.Errorf("the library is at %d", n)
			}
		}
		if got := w.changes(t, 4)[0]; got.Device != "MacBook Pro" {
			t.Errorf("it was made on %s", got.Device)
		}
		// The one that made it deletes it too, before it hears of that.
		expectResults(t, "the next", w.apply(t, onBranch(one)), Outdated)
		w.expectTree(t, "the next", main, "1a 2b<1 3c<1 4d<1 5c<2+3 6d<5+4 | 6")
		last := w.changes(t, 0)[0]
		expectResults(t, "the last", w.apply(t, Change{FileID: last.ID, BasedOn: last.VersionID, Deleted: true}), Committed)
		w.expectFiles(t, "the last", map[string]string{})
	})
	t.Run("a side branch", func(t *testing.T) {
		w, main, one, two := setUp(t)
		for range 2 {
			outcomes, err := w.Apply(t.Context(), w.by(), w.library, []Change{onBranch(one)})
			if err != nil || outcomes[0].Result != Committed || outcomes[0].Change != 5 {
				t.Errorf("got %+v, %v", outcomes, err)
			}
			w.expectTree(t, "a delete", main, "1a 2b<1 3c<1 4d<1 | 2 | 4@Mini")
			w.expectChanges(t, 4, "5 a")
		}
		// Another computer has gone on with it meanwhile.
		newer := w.commitFrom(t, "Mini", side(two, "e"))
		expectResults(t, "an old one", w.apply(t, onBranch(two)), Committed)
		w.expectTree(t, "an old one", main, "1a 2b<1 3c<1 4d<1 5e<4 | 2 | 5@Mini")
		w.expectChanges(t, newer.Change, "7 a")
	})
	t.Run("neither", func(t *testing.T) {
		w, main, one, _ := setUp(t)
		expectResults(t, "a side branch, but it doesn't say so", w.apply(t, deleteIt(one)), Outdated)
		w.expectTree(t, "unchanged", main, "1a 2b<1 3c<1 4d<1 | 2 | 3@MacBook Pro 4@Mini")
	})
	t.Run("the same contents as an old version", func(t *testing.T) {
		w := newWorld(t)
		first := w.add(t, "a", "a")
		w.commit(t, side(w.commit(t, side(first, "b"))[0], "a"))
		expectResults(t, "a delete", w.apply(t, deleteIt(first)), Committed)
		w.expectFiles(t, "a delete", map[string]string{})
	})
}

func TestTwoEditsAtOnce(t *testing.T) {
	w := newWorld(t)
	for i := range 50 {
		devices := 2 + i%2
		file := w.add(t, fmt.Sprint("file ", i), "a")
		results := make([]Outcome, devices)
		var all sync.WaitGroup
		for device := range devices {
			upload := w.ready(t, side(file, fmt.Sprintf("%d from %d", i, device)))
			all.Go(func() {
				finished, err := w.Finish(t.Context(), w.from(fmt.Sprint(device)), upload)
				if err != nil || len(finished.Files) != 1 {
					t.Errorf("got %+v, %v", finished, err)
					return
				}
				results[device] = finished.Files[0]
			})
		}
		all.Wait()
		numbers, main, branches := map[int]bool{}, 0, map[uuid.UUID]bool{}
		for _, one := range results {
			numbers[one.Number] = true
			if one.Result == Committed {
				main++
			} else if one.Result == Branched {
				branches[one.Branch] = true
			}
		}
		if len(numbers) != devices || !numbers[devices+1] || main != 1 || len(branches) != devices-1 {
			t.Fatalf("got %+v", results)
		}
	}
}
