package files

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"uuid"
)

// seen returns what somebody who has just looked would settle for a file, with keep unless that's none.
func (w *world) seen(t *testing.T, file uuid.UUID, keep uuid.UUID) Settling {
	t.Helper()
	list := w.changes(t, 0)
	at := slices.IndexFunc(list, func(f File) bool { return f.ID == file })
	settling := Settling{FileID: file, Keep: keep, Separate: keep == uuid.Nil(), Seen: []uuid.UUID{list[at].VersionID}}
	for _, branch := range list[at].Branches {
		settling.Seen = append(settling.Seen, branch.VersionID)
	}
	return settling
}

func (w *world) settle(t *testing.T, files ...Settling) []Outcome {
	t.Helper()
	outcomes, err := w.Settle(t.Context(), w.from("iMac"), w.library, files)
	if err != nil || len(outcomes) != len(files) {
		t.Fatalf("got %+v, %v", outcomes, err)
	}
	return outcomes
}

// twoEdits returns the newest of the main line, b, and of these side branches, c, d and so on.
func (w *world) twoEdits(t *testing.T, path string, devices ...string) (main Outcome, sides []Outcome) {
	t.Helper()
	first := w.add(t, path, "a")
	main = w.commitFrom(t, "iMac", side(first, "b"))
	for i, device := range devices {
		sides = append(sides, w.commitFrom(t, device, side(first, string(rune('c'+i)))))
	}
	return main, sides
}

func TestSettle(t *testing.T) {
	one, three := []string{"MacBook Pro"}, []string{"MacBook Pro", "Mini", "Mini"}
	for _, test := range []struct {
		what    string
		devices []string
		keep    int // 0 for the main line, or which side branch. -1 for separate files
		tree    string
		files   map[string]string
	}{
		{"the main line", one, 0, "1a 2b<1 3c<1 4b<2+3 | 4", map[string]string{"d/report.docx": "b"}},
		{"the side branch", one, 1, "1a 2b<1 3c<1 4c<2+3 | 4", map[string]string{"d/report.docx": "c"}},
		{"separate", one, -1, "1a 2b<1 3c<1 | 2", map[string]string{"d/report.docx": "b", "d/report (MacBook Pro).docx": "c"}},
		{"the main line of four", three, 0, "1a 2b<1 3c<1 4d<1 5e<1 6b<2+3 7b<6+4 8b<7+5 | 8", map[string]string{"d/report.docx": "b"}},
		{"a side branch of four", three, 2, "1a 2b<1 3c<1 4d<1 5e<1 6d<2+3 7d<6+4 8d<7+5 | 8", map[string]string{"d/report.docx": "d"}},
		{"separate, all four", three, -1, "1a 2b<1 3c<1 4d<1 5e<1 | 2", map[string]string{
			"d/report.docx": "b", "d/report (MacBook Pro).docx": "c", "d/report (Mini).docx": "d", "d/report (Mini 2).docx": "e"}},
	} {
		t.Run(test.what, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			main, sides := w.twoEdits(t, "d/report.docx", test.devices...)
			keep := uuid.Nil()
			if test.keep >= 0 {
				keep = append([]Outcome{main}, sides...)[test.keep].VersionID
			}
			before := w.lastChange(t)
			settling := w.seen(t, main.FileID, keep)
			slices.Reverse(settling.Seen) // any order will do
			got := w.settle(t, settling)[0]
			if got.Result != Committed || got.FileID != main.FileID || got.Branch != uuid.Nil() {
				t.Errorf("got %+v", got)
			}
			w.expectTree(t, "after it", main, strings.Split(test.tree, " | ")[0]+" | "+strings.Split(test.tree, " | ")[1])
			w.expectFiles(t, "after it", test.files)
			listed := w.changes(t, before)
			if len(listed) != len(test.files) || int(w.lastChange(t)-before) != len(test.files) {
				t.Errorf("%d files changed, want %d", len(listed), len(test.files))
			}
			for _, file := range listed {
				if len(file.Branches) > 0 {
					t.Errorf("%s still has %+v", file.Path, file.Branches)
				}
				if file.ID == main.FileID && (file.VersionID != got.VersionID || file.Change != got.Change) {
					t.Errorf("got %+v, and the file is %+v", got, file)
				}
				// All of it can be downloaded.
				chunks, err := w.Versions(t.Context(), w.ada, w.library, []uuid.UUID{file.VersionID})
				if err != nil || len(chunks[0]) != 1 || string(chunks[0][0].Name) != string(file.ContentID) {
					t.Errorf("%s: got %v, %v", file.Path, chunks, err)
				}
				if made := map[string]string{"d/report (Mini).docx": "Mini", "d/report (Mini 2).docx": "Mini"}[file.Path]; made != "" && file.Device != made {
					t.Errorf("%s was made on %s", file.Path, file.Device)
				}
			}
		})
	}
}

// Somebody who chooses has to know what there is to choose from.
func TestSettleOutdated(t *testing.T) {
	w := newWorld(t)
	main, sides := w.twoEdits(t, "a", "MacBook Pro")
	expect := func(what string, settling Settling) {
		t.Helper()
		before, tree := w.lastChange(t), w.tree(t, main.FileID)
		if got := w.settle(t, settling)[0]; got != (Outcome{Result: Outdated}) {
			t.Errorf("%s: got %+v", what, got)
		}
		if now := w.tree(t, main.FileID); w.lastChange(t) != before || now != tree {
			t.Errorf("%s: it was %s, and now it's %s", what, tree, now)
		}
	}
	settling := w.seen(t, main.FileID, main.VersionID)
	main = w.commit(t, side(main, "d"))[0]
	expect("a newer main line", settling)
	settling = w.seen(t, main.FileID, sides[0].VersionID)
	w.commit(t, side(sides[0], "e"))
	expect("a newer side branch", settling)
	settling = w.seen(t, main.FileID, uuid.Nil())
	w.commit(t, joined(main, "f"))
	expect("one more side branch", settling)
	settling = w.seen(t, main.FileID, main.VersionID)
	more := settling
	more.Seen = append(slices.Clone(settling.Seen), sides[0].VersionID)
	expect("one that isn't there anymore", more)
	expectResult(t, "now", w.settle(t, settling)[0], Committed)
	expect("settled already", settling)
	expect("nothing to settle", w.seen(t, main.FileID, uuid.Nil()))
	other := w.add(t, "b", "b")
	settling.FileID = other.FileID
	expect("another file", settling)
}

func TestSettleMany(t *testing.T) {
	w := newWorld(t)
	var all []Settling
	for _, path := range []string{"a", "b", "c"} {
		main, sides := w.twoEdits(t, path, "Mini")
		all = append(all, w.seen(t, main.FileID, sides[0].VersionID))
	}
	all[1].Seen = all[0].Seen
	all[1].Keep = all[0].Keep
	got := w.settle(t, all...)
	if got[0].Result != Committed || got[1].Result != Outdated || got[2].Result != Committed {
		t.Errorf("got %+v", got)
	}
	w.expectFiles(t, "after it", map[string]string{"a": "c", "b": "b", "c": "c"})
}

func TestSeparateNames(t *testing.T) {
	long := strings.Repeat("ü", 125) + ".docx" // 255 bytes
	for _, test := range []struct{ path, device, want string }{
		{"report.docx", "Mini", "report (Mini).docx"},
		{"d.e/report", "Mini", "d.e/report (Mini)"},
		{".bashrc", "Mini", ".bashrc (Mini)"},
		{"a.tar.gz", "Mini", "a.tar (Mini).gz"},
		{"taken.txt", "Mini", "taken (Mini 3).txt"},
		{"a.txt", "a/b\x01c", "a (a-b-c).txt"},
		{"a.txt", "..", "a (..).txt"},
		{long, "Mini", strings.Repeat("ü", 121) + " (Mini).docx"},
		{"a." + strings.Repeat("e", 250), "Mini", "a." + strings.Repeat("e", 246) + " (Mini)"},
		{"b.txt", strings.Repeat("機", 100), "b (" + strings.Repeat("機", 33) + ").txt"},
	} {
		w := newWorld(t)
		w.add(t, "TAKEN (mini).txt", "d")
		w.add(t, "taken (Mini 2).txt", "d")
		main, _ := w.twoEdits(t, test.path, test.device)
		expectResult(t, test.path, w.settle(t, w.seen(t, main.FileID, uuid.Nil()))[0], Committed)
		if got := w.files(t); got[test.want] != "c" {
			t.Errorf("%s on %q: got %q, want %q", test.path, test.device, got, test.want)
		}
	}
	// Nothing is too long together, either.
	deep := strings.Repeat("ab/", 1360) + "cdefghijklm.txt"
	w := newWorld(t)
	main, _ := w.twoEdits(t, deep, "Mini")
	expectResult(t, "a long path", w.settle(t, w.seen(t, main.FileID, uuid.Nil()))[0], Committed)
	for path := range w.files(t) {
		if len(path) > maxPathLength {
			t.Errorf("a path has %d bytes", len(path))
		}
	}
}

func TestSettleInvalid(t *testing.T) {
	w := newWorld(t)
	main, _ := w.twoEdits(t, "a", "Mini")
	fine := w.seen(t, main.FileID, main.VersionID)
	with := func(change func(s *Settling)) []Settling {
		one := fine
		one.Seen = slices.Clone(fine.Seen)
		change(&one)
		return []Settling{one}
	}
	many := make([]Settling, 1001)
	for i := range many {
		many[i] = fine
		many[i].FileID = uuid.New()
	}
	for what, files := range map[string][]Settling{
		"none":         {},
		"1,001":        many,
		"twice":        {fine, fine},
		"no file":      with(func(s *Settling) { s.FileID = uuid.Nil() }),
		"unseen":       with(func(s *Settling) { s.Keep = uuid.New() }),
		"both":         with(func(s *Settling) { s.Separate = true }),
		"neither":      with(func(s *Settling) { s.Keep = uuid.Nil() }),
		"seen nothing": with(func(s *Settling) { s.Separate, s.Keep, s.Seen = true, uuid.Nil(), nil }),
	} {
		_, err := w.Settle(t.Context(), w.by(), w.library, files)
		expectError(t, what, err, ErrInvalid)
	}
	_, err := w.Settle(t.Context(), Author{User: w.bo}, w.library, []Settling{fine})
	expectError(t, "Bo", err, ErrNotFound)
	outcomes, err := w.Settle(t.Context(), Author{User: w.bo}, w.others, []Settling{fine})
	if err != nil || outcomes[0].Result != Outdated {
		t.Errorf("Ada's file in Bo's library: got %v, %v", outcomes, err)
	}
	w.expectTree(t, "none of these", main, "1a 2b<1 3c<1 | 2 | 3@Mini")
}

// Whoever is second finds out, and no edit ends up nowhere.
func TestSettleWhileCommitting(t *testing.T) {
	w := newWorld(t)
	for range 50 {
		main, sides := w.twoEdits(t, uuid.New().String(), "Mini")
		settling, upload := w.seen(t, main.FileID, main.VersionID), w.ready(t, side(sides[0], "d"))
		var both sync.WaitGroup
		var settled []Outcome
		var finished Finished
		var errs [2]error
		both.Go(func() { settled, errs[0] = w.Settle(t.Context(), w.by(), w.library, []Settling{settling}) })
		both.Go(func() { finished, errs[1] = w.Finish(t.Context(), w.from("Mini"), upload) })
		both.Wait()
		if errs != [2]error{} {
			t.Fatal(errs)
		}
		tree, edit := w.tree(t, main.FileID), finished.Files[0]
		switch {
		case settled[0].Result == Outdated && edit.Branch == sides[0].Branch && tree == "1a 2b<1 3c<1 4d<3 | 2 | 4@Mini":
		case settled[0].Result == Committed && edit.Result == Branched && edit.Branch != sides[0].Branch && tree == "1a 2b<1 3c<1 4b<2+3 5d<3 | 4 | 5@Mini":
		default:
			t.Fatalf("got %+v and %+v: %s", settled, edit, tree)
		}
	}
}
