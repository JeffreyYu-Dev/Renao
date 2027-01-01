package syncengine

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// expectApart waits until the server has these files and each computer has its own, and nobody has
// anything left to do.
func expectApart(t *testing.T, server *memoryServer, want map[string]string, disks map[*computer]map[string]string) {
	t.Helper()
	wrong := ""
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if wrong = apart(t, server, want, disks); wrong == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("it never gets there: ", wrong)
		}
	}
	server.expectValid(t)
}

func apart(t *testing.T, server *memoryServer, want map[string]string, disks map[*computer]map[string]string) string {
	t.Helper()
	if got := server.contents(); !maps.Equal(got, want) {
		return "the server has " + short(got) + ", and not " + short(want)
	}
	for c, want := range disks {
		if got, err := readDisk(c.folder.Path); err != nil || !maps.Equal(got, want) {
			return fmt.Sprint(c.device, " has ", short(got), ", and not ", short(want), " ", err)
		}
		if n, err := c.index().count(t.Context()); err != nil || n > 0 {
			return fmt.Sprint(c.device, " has changes: ", changes(t, c.index()), err)
		}
		if news := arrivals(t, c.index()); len(news) > 0 {
			return fmt.Sprintf("%s has news: %+v", c.device, news)
		}
	}
	return ""
}

// treeAt is what tree says about the file at path.
func (s *memoryServer) treeAt(t testing.TB, path string) string {
	t.Helper()
	s.mu.Lock()
	id, _ := s.mustHave(t, path)
	s.mu.Unlock()
	return s.tree(id)
}

func (s *memoryServer) expectTreeAt(t *testing.T, path, want string) {
	t.Helper()
	if got := s.treeAt(t, path); got != want {
		t.Errorf("%s: got %q, want %q", path, got, want)
	}
}

// settleAt settles the file at path: the version with this content wins, or they become separate files if
// it's empty.
func (s *memoryServer) settleAt(t testing.TB, path, content string) {
	t.Helper()
	s.mu.Lock()
	id, f := s.mustHave(t, path)
	keep := ""
	if newest := f.newest(); string(newest.content) == content {
		keep = newest.id
	}
	for _, b := range f.branches {
		if got, _ := f.version(b.version); string(got.content) == content {
			keep = b.version
		}
	}
	s.mu.Unlock()
	if (keep == "") != (content == "") {
		t.Fatalf("nobody has %q", content)
	}
	if got := s.settle(t, s.seen(t, id, keep)); got.Result != committed {
		t.Fatalf("got %+v", got)
	}
}

// expectEver checks that these contents are in some file's history.
func (s *memoryServer) expectEver(t *testing.T, contents ...string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	ever := map[string]bool{}
	for _, f := range s.files {
		for _, v := range f.history {
			ever[string(v.content)] = true
		}
	}
	for _, content := range contents {
		if !ever[content] {
			t.Errorf("%q is lost", content)
		}
	}
}

// twoEdits returns computers that edited the file "report.txt" before it synced: the first one is on
// the main line, and the others on side branches. It began with "o", and they wrote "a", "b" and so on.
func twoEdits(t *testing.T, n int) (server *memoryServer, all []*computer) {
	t.Helper()
	server = newMemoryServer(t)
	start := map[string]string{"report.txt": "o", "other": "same"}
	for i := range n {
		c := newComputer(t, server)
		if i == 0 {
			for name, content := range start {
				c.write(name, content)
			}
		}
		all = append(all, c.start())
		expectAgreed(t, server, start, all...)
	}
	for i, c := range all {
		c.stop()
		c.write("report.txt", string(rune('a'+i)))
	}
	disks := map[*computer]map[string]string{}
	for i, c := range all {
		c.start()
		eventually(t, "its edit arrives", func() bool { return len(strings.Fields(server.treeAt(t, "report.txt"))) >= 4+2*i })
		disks[c] = map[string]string{"report.txt": string(rune('a' + i)), "other": "same"}
		expectApart(t, server, map[string]string{"report.txt": "a", "other": "same"}, disks)
	}
	return server, all
}

func TestBothChanged(t *testing.T) {
	t.Parallel()
	server, all := twoEdits(t, 2)
	a, b := all[0], all[1]
	server.expectTreeAt(t, "report.txt", "1o 2a<1 3b<1 | 2 | 3@B")
	expectQuiet(t, server)
	for _, c := range all { // everybody is told, once
		eventually(t, "it's counted", func() bool { s := c.state(); return s.Outdated == 1 && s.Changes == 1 && s.Failing == 0 })
		if got := c.unsent(); !slices.Equal(got, []string{"report.txt: outdated"}) {
			t.Errorf("%s lists %q", c.device, got)
		}
	}

	// More edits stay on their own lines.
	a.write("report.txt", "c")
	disks := map[*computer]map[string]string{a: {"report.txt": "c", "other": "same"}, b: {"report.txt": "b", "other": "same"}}
	expectApart(t, server, disks[a], disks)
	b.write("report.txt", "d")
	disks[b]["report.txt"] = "d"
	eventually(t, "b's edit arrives", func() bool { return strings.HasSuffix(server.treeAt(t, "report.txt"), "5@B") })
	expectApart(t, server, disks[a], disks)
	server.expectTreeAt(t, "report.txt", "1o 2a<1 3b<1 4c<2 5d<3 | 4 | 5@B")
	// And everything else goes on syncing.
	b.write("other", "edited")
	b.write("new", "new")
	disks[a]["other"], disks[b]["other"], disks[a]["new"], disks[b]["new"] = "edited", "edited", "new", "new"
	expectApart(t, server, disks[a], disks)

	b.write("report.txt", "c") // so they agree
	eventually(t, "the side branch ends", func() bool { return server.treeAt(t, "report.txt") == "1o 2a<1 3b<1 4c<2 5d<3 | 4" })
	expectAgreed(t, server, disks[a], a, b)
	for _, c := range all {
		eventually(t, "nothing is counted", func() bool { s := c.state(); return s.Outdated == 0 && s.Changes == 0 })
	}
	b.write("report.txt", "e")
	disks[a]["report.txt"] = "e"
	expectAgreed(t, server, disks[a], a, b)
	server.expectTreeAt(t, "report.txt", "1o 2a<1 3b<1 4c<2 5d<3 6e<4 | 6")

	// The same edit on both.
	a.stop()
	b.stop()
	a.write("report.txt", "f")
	b.write("report.txt", "f")
	a.start()
	b.start()
	disks[a]["report.txt"] = "f"
	expectAgreed(t, server, disks[a], a, b)
	server.expectTreeAt(t, "report.txt", "1o 2a<1 3b<1 4c<2 5d<3 6e<4 7f<6 | 7")
	expectQuiet(t, server)
}

// An upload from before side branches is refused, and by then its chunks may be gone.
func TestOutdatedBefore(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	writeBytes(t, folder, "file", []byte("o"))
	s := newSending(t, db, folder, server)
	s.finish(t)
	server.edit(t, "file", "a")
	writeBytes(t, folder, "file", []byte("b"))
	server.after = func(call string) error {
		if call != "start" {
			return nil
		}
		for _, u := range server.uploads {
			for i := range u.Files {
				u.Files[i].Side = false // as an older daemon sent it
			}
		}
		return nil
	}
	if err := s.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	server.after = func(string) error { return nil }
	if got := rowAt(t, s.index, "file"); got.Waiting != Outdated || got.RetryAt == 0 {
		t.Fatalf("got %+v", got)
	}
	server.expectTreeAt(t, "file", "1o 2a<1 | 2")

	name := testKeys(t).Name([]byte("b"))
	delete(server.bucket, name)
	if _, err := db.Exec(`UPDATE files SET waiting = '', retry_at = 0`); err != nil { // as the migration does
		t.Fatal(err)
	}
	if err := s.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	server.expectTreeAt(t, "file", "1o 2a<1 3b<1 | 2 | 3@here")
	if server.sent[name] != 2 {
		t.Errorf("it was sent %d times, want 2", server.sent[name])
	}
	if got := rowAt(t, s.index, "file"); got.Branch == "" || got.Change != None {
		t.Errorf("got %+v", got)
	}
}

func TestSettled(t *testing.T) {
	for what, test := range map[string]struct {
		computers int
		content   string // of the version that wins. Empty for separate files
		want      map[string]string
	}{
		"the main line of two":   {2, "a", map[string]string{"report.txt": "a"}},
		"the side branch of two": {2, "b", map[string]string{"report.txt": "b"}},
		"both of two":            {2, "", map[string]string{"report.txt": "a", "report (B).txt": "b"}},
		"the main line of three": {3, "a", map[string]string{"report.txt": "a"}},
		"the last of three":      {3, "c", map[string]string{"report.txt": "c"}},
		"all three":              {3, "", map[string]string{"report.txt": "a", "report (B).txt": "b", "report (C).txt": "c"}},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			server, all := twoEdits(t, test.computers)
			server.settleAt(t, "report.txt", test.content)
			versions := server.versionCount()
			test.want["other"] = "same"
			expectAgreed(t, server, test.want, all...)
			if n := server.versionCount(); n != versions {
				t.Errorf("the computers made %d versions", n-versions)
			}
			server.expectEver(t, "o", "a", "b")
			for _, c := range all {
				if got := rowAt(t, c.index(), "report.txt"); got.Branch != "" || edits(t, c.index()) != "" {
					t.Errorf("%s is still on a side branch: %+v, %q", c.device, got, edits(t, c.index()))
				}
			}
			// And everybody goes on from there.
			all[1].write("report.txt", "z")
			test.want["report.txt"] = "z"
			expectAgreed(t, server, test.want, all...)
			expectQuiet(t, server)
		})
	}
}

// Somebody goes on editing on the computer with the side branch, while another one settles it.
func TestEditedWhileSettled(t *testing.T) {
	for _, theirs := range []bool{true, false} {
		// Before anything of it is heard, at each step of putting the winner in place, and after it.
		// From swapped on, the edit is one of the winner.
		whens := []string{"before", "sent before", "begun", "complete", "compared", "noted", "swapped", "checked", "saved", "removed", "after"}
		if !theirs {
			whens = []string{"before", "sent before", "after"} // there's nothing to put in place
		}
		for i, when := range whens {
			t.Run(fmt.Sprintf("theirs %v, %s", theirs, when), func(t *testing.T) {
				t.Parallel()
				r := newReceiving(t)
				up := r.sender()
				r.server.create(t, "file", "o")
				r.pass()
				r.see()
				r.server.edit(t, "file", "a")
				writeBytes(t, r.folder, "file", []byte("b"))
				r.agreeApart(up)
				r.server.expectTreeAt(t, "file", "1o 2a<1 3b<1 | 2 | 3@here")
				content, settled := "a", "1o 2a<1 3b<1 4a<2+3"
				if !theirs {
					content, settled = "b", "1o 2a<1 3b<1 4b<2+3"
				}
				r.server.settleAt(t, "file", content)

				edited := false
				edit := func() {
					edited = true
					writeBytes(t, r.folder, "file", []byte("edited"))
				}
				switch when {
				case "before", "sent before":
					edit()
					r.see()
					if when == "sent before" {
						if err := up.everything(t.Context()); err != nil {
							t.Fatal(err)
						}
					}
				}
				r.step = func(step string) {
					if step == when && !edited {
						edit()
					}
				}
				r.pass()
				r.step = func(string) {}
				if when == "after" {
					edit()
				}
				if !edited {
					t.Fatal("that step never came")
				}
				r.agreeApart(up)
				r.expect(map[string]string{"file": "edited"})
				want := settled + " 5edited<4 | 5"
				if theirs && i < slices.Index(whens, "swapped") {
					want = settled + " 5edited<3 | 4 | 5@here"
				}
				r.server.expectTreeAt(t, "file", want)
			})
		}
	}
}

// agreeApart goes on until there's nothing left to do, but to settle files.
func (r *receiving) agreeApart(up *sender) {
	r.t.Helper()
	for range 4 {
		r.see()
		if err := up.everything(r.t.Context()); err != nil {
			r.t.Fatal(err)
		}
		if _, err := r.index.db.Exec(`UPDATE incoming SET retry_at = 1 WHERE retry_at > 0`); err != nil {
			r.t.Fatal(err)
		}
		r.pass()
	}
	expectChanges(r.t, r.index)
	if news := arrivals(r.t, r.index); len(news) > 0 {
		r.t.Errorf("there's still news: %+v", news)
	}
}

func TestConnectFull(t *testing.T) {
	t.Parallel()
	server := newMemoryServer(t)
	a, b := newComputer(t, server), newComputer(t, server)
	a.write("same", "the same")
	a.write("older", "first")
	a.write("different", "a")
	a.write("deep/different", "deep a")
	a.write("only on a", "1")
	a.start()
	arrives(t, server, a.db, a.folder)
	a.write("older", "second")
	a.write("different", "a again")
	arrives(t, server, a.db, a.folder)
	versions := server.versionCount()

	b.write("same", "the same")
	b.write("older", "first")
	b.write("different", "b")
	b.write("deep/different", "deep b")
	b.write("only on b", "2")
	b.start()
	common := map[string]string{"same": "the same", "older": "second", "only on a": "1", "only on b": "2"}
	disks := map[*computer]map[string]string{a: maps.Clone(common), b: maps.Clone(common)}
	disks[a]["different"], disks[a]["deep/different"] = "a again", "deep a"
	disks[b]["different"], disks[b]["deep/different"] = "b", "deep b"
	expectApart(t, server, disks[a], disks)
	server.expectTreeAt(t, "different", "1a 2a again<1 3b | 2 | 3@B")
	server.expectTreeAt(t, "older", "1first 2second<1 | 2")
	if n := server.versionCount() - versions; n != 3 { // two that differ, and the one that's only here
		t.Errorf("there are %d new versions, want 3", n)
	}
	expectQuiet(t, server)

	server.settleAt(t, "different", "b")
	server.settleAt(t, "deep/different", "")
	maps.Copy(common, map[string]string{"different": "b", "deep/different": "deep a", "deep/different (B)": "deep b"})
	expectAgreed(t, server, common, a, b)
}

// A daemon that lost its database finds out what it had, and doesn't ask about anything.
func TestLostWithTwoEdits(t *testing.T) {
	t.Parallel()
	server, all := twoEdits(t, 2)
	a, b := all[0], all[1]
	a.write("behind", "first")
	a.write("current", "current")
	disks := map[*computer]map[string]string{}
	for c, report := range map[*computer]string{a: "a", b: "b"} {
		disks[c] = map[string]string{"report.txt": report, "other": "same", "behind": "first", "current": "current"}
	}
	expectApart(t, server, disks[a], disks)
	b.stop()
	a.write("behind", "second")
	arrives(t, server, a.db, a.folder)
	versions, tree := server.versionCount(), server.treeAt(t, "report.txt")

	b.db = newDatabase(t)
	b.folder.ID = newIndex(t, b.db, b.folder.Path).folder
	b.start()
	disks[a]["behind"], disks[b]["behind"] = "second", "second"
	expectApart(t, server, disks[a], disks)
	if n := server.versionCount(); n != versions {
		t.Errorf("%d versions were made", n-versions)
	}
	server.expectTreeAt(t, "report.txt", tree)
	if got := rowAt(t, b.index(), "report.txt"); got.Branch == "" || !got.Open {
		t.Errorf("it doesn't know its side branch: %+v", got)
	}
	b.write("report.txt", "c")
	disks[b]["report.txt"] = "c"
	eventually(t, "it goes on with it", func() bool { return server.treeAt(t, "report.txt") == "1o 2a<1 3b<1 4c<3 | 2 | 4@B" })
	expectApart(t, server, disks[a], disks)
}

func TestDeleteTwoEdits(t *testing.T) {
	for what, test := range map[string]struct {
		change func(a, b *computer)
		want   map[string]string
	}{
		"where the side branch is": {func(a, b *computer) { b.remove("report.txt") }, map[string]string{"other": "same", "report.txt": "a"}},
		"where the main line is":   {func(a, b *computer) { a.remove("report.txt") }, map[string]string{"other": "same", "report.txt": "b"}},
		"on both": {func(a, b *computer) {
			a.stop()
			b.stop()
			a.remove("report.txt")
			b.remove("report.txt")
			a.start()
			b.start()
		}, map[string]string{"other": "same"}},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			server, all := twoEdits(t, 2)
			test.change(all[0], all[1])
			expectAgreed(t, server, test.want, all...)
			server.expectEver(t, "o", "a", "b")
			expectQuiet(t, server)
		})
	}
}

// It was edited here and deleted elsewhere. If it's also moved before the edit is sent, it's still the edit
// that wins.
func TestMovedAfterItWasDeletedElsewhere(t *testing.T) {
	t.Parallel()
	r := newReceiving(t)
	up := r.sender()
	r.server.create(t, "file", "o")
	r.pass()
	r.see()
	was := rowAt(t, r.index, "file")
	if got := r.server.apply(t, FileChange{FileID: was.ServerFile, BasedOn: was.ServerVersion, Deleted: true}); got.Result != committed {
		t.Fatalf("got %+v", got)
	}
	writeBytes(t, r.folder, "file", []byte("edited"))
	r.see()
	r.pass() // so it knows
	rename(t, r.folder.Path, "file", "moved")
	r.agreeApart(up)
	r.expect(map[string]string{"moved": "edited"})
	if got := r.server.contents(); !maps.Equal(got, map[string]string{"moved": "edited"}) {
		t.Errorf("the server has %q", got)
	}
}

func TestMoveOnSideBranch(t *testing.T) {
	for i, where := range []string{"the main line", "the side branch"} {
		t.Run(where, func(t *testing.T) {
			t.Parallel()
			server, all := twoEdits(t, 2)
			all[i].rename("report.txt", "reports/final.txt")
			disks := map[*computer]map[string]string{
				all[0]: {"other": "same", "reports/final.txt": "a"}, all[1]: {"other": "same", "reports/final.txt": "b"}}
			expectApart(t, server, disks[all[0]], disks)
			server.expectTreeAt(t, "reports/final.txt", "1o 2a<1 3b<1 | 2 | 3@B")
			server.settleAt(t, "reports/final.txt", "b")
			expectAgreed(t, server, disks[all[1]], all...)
		})
	}
}

// unsent returns what's in the list of changes, as "path: reason".
func (c *computer) unsent() (list []string) {
	c.t.Helper()
	if err := c.group.Changes(c.t.Context(), false, func(_ string, files []Unsent) error {
		for _, f := range files {
			list = append(list, fmt.Sprint(f.Path, ": ", f.Waiting))
		}
		return nil
	}); err != nil {
		c.t.Fatal(err)
	}
	return list
}

// Names that can't exist together wait until one of them has another.
func TestClashes(t *testing.T) {
	probe := t.TempDir()
	writeBytes(t, Folder{Path: probe}, "a", nil)
	if _, err := os.Stat(probe + "/A"); err != nil {
		t.Skip("this disk sees a difference")
	}
	t.Run("other capitals", func(t *testing.T) {
		t.Parallel()
		server := newMemoryServer(t)
		server.create(t, "photo.jpg", "theirs")
		c := newComputer(t, server)
		c.write("Photo.jpg", "mine")
		c.start()
		eventually(t, "both wait", func() bool {
			return slices.Equal(c.unsent(), []string{"Photo.jpg: name_taken", "photo.jpg: name_taken"})
		})
		if got := c.disk(); !maps.Equal(got, map[string]string{"Photo.jpg": "mine"}) || server.contents()["photo.jpg"] != "theirs" {
			t.Errorf("there's %q, and the server has %q", got, server.contents())
		}
		c.rename("Photo.jpg", "mine.jpg")
		expectAgreed(t, server, map[string]string{"photo.jpg": "theirs", "mine.jpg": "mine"}, c)
	})
	t.Run("an accent in two ways", func(t *testing.T) {
		t.Parallel()
		server := newMemoryServer(t)
		server.create(t, "caf\u00e9", "theirs")
		c := newComputer(t, server)
		c.write("cafe\u0301", "mine") // on a Mac that's the same name, so these are two edits
		c.start()
		eventually(t, "it's a side branch", func() bool {
			return server.treeAt(t, "caf\u00e9") == "1theirs 2mine | 1 | 2@A" && slices.Equal(c.unsent(), []string{"cafe\u0301: outdated"})
		})
		if got := slices.Collect(maps.Values(c.disk())); !slices.Equal(got, []string{"mine"}) {
			t.Errorf("there's %q", got)
		}
	})
	t.Run("a file and a folder", func(t *testing.T) {
		t.Parallel()
		server := newMemoryServer(t)
		server.create(t, "Photo", "a file")
		server.create(t, "photo/x.jpg", "in a folder")
		c := newComputer(t, server).start()
		eventually(t, "one of them waits", func() bool {
			list := c.unsent()
			return len(list) == 1 && len(c.disk()) == 1 && strings.HasSuffix(list[0], ": name_taken")
		})
		want := map[string]string{"Photo": "a file", "pictures/x.jpg": "in a folder"}
		if c.disk()["Photo"] != "" {
			c.rename("Photo", "One")
			want = map[string]string{"One": "a file", "photo/x.jpg": "in a folder"}
		} else {
			c.rename("photo", "pictures")
		}
		expectAgreed(t, server, want, c)
	})
}
