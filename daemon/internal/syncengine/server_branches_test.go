package syncengine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
	"uuid"

	"daemon/internal/chunks"
)

// memoryDevice is the server in memory for one of several computers.
type memoryDevice struct {
	*memoryServer
	name string
}

func (s *memoryServer) from(device string) memoryDevice { return memoryDevice{s, device} }

func (d memoryDevice) FinishUpload(ctx context.Context, upload string) ([]Outcome, []int, error) {
	return d.finish(ctx, d.name, upload)
}

func (d memoryDevice) Settle(ctx context.Context, library string, files []Settling) ([]Outcome, error) {
	return d.settleFrom(ctx, d.name, library, files)
}

func (v memoryVersion) same(other memoryVersion) bool {
	return v.executable == other.executable && bytes.Equal(v.content, other.content)
}

// on is the answer for a file that's on this side branch.
func (f *memoryFile) on(id string, b memoryBranch) Outcome {
	_, number := f.version(b.version)
	return Outcome{Result: branched, FileID: id, VersionID: b.version, Number: number, Change: f.change, Branch: b.id}
}

// like returns the side branch that ends with these contents, or -1.
func (f *memoryFile) like(v memoryVersion) int {
	return slices.IndexFunc(f.branches, func(b memoryBranch) bool {
		newest, _ := f.version(b.version)
		return newest.same(v)
	})
}

// has returns the answer for somebody who doesn't know any version of the file, but has these contents.
func (f *memoryFile) has(id string, v memoryVersion) (o Outcome, known bool) {
	if at := f.like(v); at >= 0 {
		return f.on(id, f.branches[at]), true
	}
	for i, old := range slices.Backward(f.history) {
		if old.same(v) {
			return Outcome{Result: committed, FileID: id, VersionID: old.id, Number: i + 1, Change: f.change}, true
		}
	}
	return Outcome{}, false
}

func (f *memoryFile) end(branch string) {
	f.branches = slices.DeleteFunc(slices.Clone(f.branches), func(b memoryBranch) bool { return b.id == branch })
}

// advance makes next the newest version on the main line.
func (s *memoryServer) advance(f *memoryFile, next memoryVersion) {
	if len(f.history) > 0 {
		next.parent = f.newest().id
	}
	f.history, f.main = append(f.history, next), next.id
	s.versions++
}

// beside answers an edit that has nothing to do with the main line, or changes nothing there.
func (s *memoryServer) beside(device, id string, f *memoryFile, file NewVersion, next memoryVersion) (o Outcome, done bool) {
	same := f.newest().same(next)
	if at := slices.IndexFunc(f.branches, func(b memoryBranch) bool { return b.version == file.BasedOn }); at >= 0 {
		b := &f.branches[at]
		old, _ := f.version(b.version)
		switch {
		case same:
			f.end(b.id)
			s.changed(f)
			return f.outcome(id), true
		case old.same(next):
			return f.on(id, *b), true
		}
		next.parent = b.version
		f.history, b.version = append(f.history, next), next.id
		s.versions++
		s.changed(f)
		return f.on(id, *b), true
	}
	if same {
		return f.outcome(id), true
	}
	based, known := f.version(file.BasedOn)
	if known > 0 && f.newest().same(based) {
		for at := f.like(next); at >= 0; at = f.like(next) {
			f.end(f.branches[at].id)
		}
		return Outcome{}, false
	}
	if !file.Side {
		return Outcome{Result: outdated}, true
	}
	if at := f.like(next); at >= 0 {
		return f.on(id, f.branches[at]), true
	}
	if file.BasedOn == "" {
		if o, known := f.has(id, next); known {
			return o, true
		}
	}
	next.parent = based.id
	b := memoryBranch{uuid.New().String(), next.id, device}
	f.history, f.branches = append(f.history, next), append(f.branches, b)
	s.versions++
	s.changed(f)
	return f.on(id, b), true
}

// merge ends a side branch with a new version on the main line that has the contents of keep.
func (s *memoryServer) merge(f *memoryFile, device string, b memoryBranch, keep string) {
	next, _ := f.version(keep)
	next.id, next.merged, next.device = uuid.New().String(), b.version, device
	f.end(b.id)
	s.advance(f, next)
}

// giveUp deletes a file, or what the change is about. It returns false if that's outdated.
func (s *memoryServer) giveUp(f *memoryFile, change FileChange) bool {
	based, known := f.version(change.BasedOn)
	at := slices.IndexFunc(f.branches, func(b memoryBranch) bool { return b.id == change.Branch })
	switch {
	case known > 0 && f.newest().same(based) && len(f.branches) == 0:
		f.deleted = true
	case known > 0 && f.newest().same(based):
		s.merge(f, f.branches[0].device, f.branches[0], f.branches[0].version)
		s.changed(f)
		return false
	case change.Branch == "":
		return false
	case at < 0:
		return true
	case f.branches[at].version == change.BasedOn:
		f.end(change.Branch)
	}
	s.changed(f)
	return true
}

func (s *memoryServer) Settle(ctx context.Context, library string, files []Settling) ([]Outcome, error) {
	return s.settleFrom(ctx, "here", library, files)
}

func (s *memoryServer) settleFrom(ctx context.Context, device, library string, files []Settling) (outcomes []Outcome, err error) {
	return outcomes, s.call(ctx, "settle", func() error {
		if library != testLibrary || len(files) == 0 || len(files) > maxSettled {
			return ErrInvalid
		}
		known := map[string]bool{}
		for _, one := range files {
			if one.FileID == "" || known[one.FileID] || len(one.Seen) == 0 || one.Separate != (one.Keep == "") ||
				!one.Separate && !slices.Contains(one.Seen, one.Keep) {
				return ErrInvalid
			}
			known[one.FileID] = true
		}
		for _, one := range files {
			f := s.files[one.FileID]
			if f == nil || len(f.branches) == 0 {
				outcomes = append(outcomes, Outcome{Result: outdated})
				continue
			}
			now := []string{f.newest().id}
			for _, b := range f.branches {
				now = append(now, b.version)
			}
			if !slices.Equal(slices.Sorted(slices.Values(now)), slices.Sorted(slices.Values(one.Seen))) {
				outcomes = append(outcomes, Outcome{Result: outdated})
				continue
			}
			for _, b := range f.branches {
				if one.Separate {
					s.separate(f, b)
				} else {
					s.merge(f, device, b, one.Keep)
				}
			}
			s.changed(f)
			outcomes = append(outcomes, f.outcome(one.FileID))
		}
		s.count(outcomes)
		return nil
	})
}

// separate makes a new file of a side branch. It leaves out what the real server does about odd and long names.
func (s *memoryServer) separate(f *memoryFile, b memoryBranch) {
	ending := path.Ext(f.path)
	name := fmt.Sprintf("%s (%s)%s", strings.TrimSuffix(f.path, ending), b.device, ending)
	for nth := 2; ; nth++ {
		if _, taken := s.at(name); taken == nil {
			break
		}
		name = fmt.Sprintf("%s (%s %d)%s", strings.TrimSuffix(f.path, ending), b.device, nth, ending)
	}
	version, _ := f.version(b.version)
	version.id, version.parent, version.merged, version.device = uuid.New().String(), "", "", b.device
	next := &memoryFile{path: name}
	s.files[uuid.New().String()] = next
	s.advance(next, version)
	s.changed(next)
	f.end(b.id)
}

// upload uploads one file from a device, and returns the answer.
func (s *memoryServer) upload(t testing.TB, device string, file NewVersion, content string) Outcome {
	t.Helper()
	sealer, err := chunks.NewSealer()
	if err != nil {
		t.Fatal(err)
	}
	name := testKeys(t).Name([]byte(content))
	s.mu.Lock()
	s.bucket[name] = sealer.Seal(testKeys(t), uuid.MustParse(testLibrary), name, []byte(content))
	s.mu.Unlock()
	file.Size, file.ContentID, file.Chunks = int64(len(content)), name, []int{0}
	u := Upload{ID: uuid.New().String(), Chunks: []chunks.Chunk{{Name: name, Size: len(content)}}, Files: []NewVersion{file}}
	if _, err := s.StartUpload(t.Context(), testLibrary, u); err != nil {
		t.Fatal(err)
	}
	files, _, err := s.from(device).FinishUpload(t.Context(), u.ID)
	if err != nil || len(files) != 1 {
		t.Fatalf("got %+v, %v", files, err)
	}
	return files[0]
}

func (s *memoryServer) apply(t testing.TB, change FileChange) Outcome {
	t.Helper()
	outcomes, err := s.SendChanges(t.Context(), testLibrary, []FileChange{change})
	if err != nil {
		t.Fatal(err)
	}
	return outcomes[0]
}

// side is an edit of what an answer is about, that may become a side branch.
func side(old Outcome) NewVersion {
	return NewVersion{FileID: old.FileID, BasedOn: old.VersionID, Side: true}
}

// tree writes a file's versions as "1a 2b<1 3c<1 | 2 | 3@iMac": number, contents and what it was made
// from, then the main line's newest, and then those of the side branches. +3 is what it merged. The
// tests of the real server do the same.
func (s *memoryServer) tree(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.files[id]
	var all, sides []string
	for i, v := range f.history {
		one := fmt.Sprintf("%d%s", i+1, v.content)
		if _, n := f.version(v.parent); n > 0 {
			one += fmt.Sprintf("<%d", n)
		}
		if _, n := f.version(v.merged); n > 0 {
			one += fmt.Sprintf("+%d", n)
		}
		all = append(all, one)
	}
	_, main := f.version(f.main)
	text := fmt.Sprintf("%s | %d", strings.Join(all, " "), main)
	for _, b := range f.branches {
		_, n := f.version(b.version)
		sides = append(sides, fmt.Sprintf("%d@%s", n, b.device))
	}
	if len(sides) > 0 {
		text += " | " + strings.Join(sides, " ")
	}
	return text
}

func (s *memoryServer) expectTree(t *testing.T, what string, file Outcome, want string) {
	t.Helper()
	if got := s.tree(file.FileID); got != want {
		t.Errorf("%s: got %q, want %q", what, got, want)
	}
}

func (s *memoryServer) now(t testing.TB, id string) Remote {
	t.Helper()
	list, err := s.ChangesAfter(t.Context(), testLibrary, 0)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(list, func(r Remote) bool { return r.FileID == id })
	if at < 0 {
		t.Fatalf("%s isn't there", id)
	}
	return list[at]
}

// seen returns what somebody who has just looked would settle for a file, with keep unless that's empty.
func (s *memoryServer) seen(t testing.TB, id, keep string) Settling {
	t.Helper()
	now := s.now(t, id)
	settling := Settling{FileID: id, Keep: keep, Separate: keep == "", Seen: []string{now.VersionID}}
	for _, b := range now.Branches {
		settling.Seen = append(settling.Seen, b.Version)
	}
	return settling
}

func (s *memoryServer) settle(t testing.TB, settling Settling) Outcome {
	t.Helper()
	outcomes, err := s.from("iMac").Settle(t.Context(), testLibrary, []Settling{settling})
	if err != nil {
		t.Fatal(err)
	}
	return outcomes[0]
}

// These are the tables of the real server's tests, so that both are known to answer alike.
func TestMemoryServerBranches(t *testing.T) {
	s := newMemoryServer(t)
	expect := func(what string, got Outcome, result string, number int, version, branch string) {
		t.Helper()
		if got.Result != result || got.Number != number || version != "" && got.VersionID != version || got.Branch != branch {
			t.Errorf("%s: got %+v, want %s %d %s on %s", what, got, result, number, version, branch)
		}
	}
	first := s.upload(t, "here", NewVersion{Path: "report"}, "a")
	main := s.upload(t, "iMac", NewVersion{FileID: first.FileID, BasedOn: first.VersionID}, "b")
	expect("without side", s.upload(t, "here", NewVersion{FileID: first.FileID, BasedOn: first.VersionID}, "c"), outdated, 0, "", "")

	mine := s.upload(t, "MacBook Pro", side(first), "c")
	expect("a second edit", mine, branched, 3, "", mine.Branch)
	if mine.Branch == "" || mine.Change != main.Change+1 {
		t.Fatalf("got %+v", mine)
	}
	s.expectTree(t, "a second edit", first, "1a 2b<1 3c<1 | 2 | 3@MacBook Pro")
	if got := s.now(t, first.FileID); got.Device != "iMac" || got.VersionID != main.VersionID || got.Change != mine.Change ||
		!slices.Equal(got.Branches, []Branch{{mine.Branch, mine.VersionID, "MacBook Pro"}}) {
		t.Errorf("got %+v", got)
	}

	// None of these makes anything new.
	joined := side(Outcome{FileID: first.FileID})
	expect("the same edit from a third one", s.upload(t, "Mini", side(first), "c"), branched, 3, mine.VersionID, mine.Branch)
	expect("nothing new on the side branch", s.upload(t, "here", side(mine), "c"), branched, 3, mine.VersionID, mine.Branch)
	expect("a new file like the main line", s.upload(t, "here", NewVersion{Path: "report"}, "b"), committed, 2, main.VersionID, "")
	expect("a new file like the side branch", s.upload(t, "here", NewVersion{Path: "report"}, "c"), branched, 3, mine.VersionID, mine.Branch)
	expect("a new file like an old version", s.upload(t, "here", NewVersion{Path: "report"}, "a"), committed, 1, first.VersionID, "")
	expect("joined like the main line", s.upload(t, "here", joined, "b"), committed, 2, main.VersionID, "")
	expect("joined like the side branch", s.upload(t, "here", joined, "c"), branched, 3, mine.VersionID, mine.Branch)
	expect("joined like an old version", s.upload(t, "here", joined, "a"), committed, 1, first.VersionID, "")
	if got := s.upload(t, "here", NewVersion{Path: "report"}, "d"); got != (Outcome{Result: nameTaken, FileID: first.FileID, Change: mine.Change}) {
		t.Errorf("a new file, otherwise: got %+v", got)
	}
	if got := s.upload(t, "here", NewVersion{Path: "Report"}, "d"); got != (Outcome{Result: nameTaken}) {
		t.Errorf("other capitals: got %+v", got)
	}
	if s.change != mine.Change {
		t.Errorf("these changed something: %d, then %d", mine.Change, s.change)
	}

	more := s.upload(t, "MacBook Pro", side(mine), "d")
	expect("one more on it", more, branched, 4, "", mine.Branch)
	s.expectTree(t, "one more on it", first, "1a 2b<1 3c<1 4d<3 | 2 | 4@MacBook Pro")
	other := s.upload(t, "Mini", joined, "e")
	expect("joined, otherwise", other, branched, 5, "", other.Branch)
	s.expectTree(t, "joined, otherwise", first, "1a 2b<1 3c<1 4d<3 5e | 2 | 4@MacBook Pro 5@Mini")
	next := s.upload(t, "iMac", side(main), "a")
	expect("the main line goes on", next, committed, 6, "", "")
	s.expectTree(t, "the main line goes on", first, "1a 2b<1 3c<1 4d<3 5e 6a<2 | 6 | 4@MacBook Pro 5@Mini")
	expect("back to what the main line has", s.upload(t, "MacBook Pro", side(more), "a"), committed, 6, next.VersionID, "")
	s.expectTree(t, "back to what the main line has", first, "1a 2b<1 3c<1 4d<3 5e 6a<2 | 6 | 5@Mini")

	// The same contents, later.
	first = s.upload(t, "here", NewVersion{Path: "later"}, "a")
	second := s.upload(t, "here", side(s.upload(t, "here", side(first), "b")), "a")
	third := s.upload(t, "here", side(first), "c")
	expect("based on old contents that are back", third, committed, 4, "", "")
	s.expectTree(t, "based on old contents that are back", first, "1a 2b<1 3a<2 4c<3 | 4")
	s.upload(t, "here", side(second), "d")
	expect("the main line has the same now", s.upload(t, "here", side(third), "d"), committed, 6, "", "")
	s.expectTree(t, "the main line has the same now", first, "1a 2b<1 3a<2 4c<3 5d<3 6d<4 | 6")
	s.expectValid(t)
}

func TestMemoryServerDeletes(t *testing.T) {
	setUp := func(t *testing.T) (s *memoryServer, main, one, two Outcome) {
		s = newMemoryServer(t)
		first := s.upload(t, "here", NewVersion{Path: "a"}, "a")
		main = s.upload(t, "iMac", side(first), "b")
		one = s.upload(t, "MacBook Pro", side(first), "c")
		two = s.upload(t, "Mini", side(first), "d")
		return s, main, one, two
	}
	remove := func(o Outcome) FileChange {
		return FileChange{FileID: o.FileID, BasedOn: o.VersionID, Deleted: true, Branch: o.Branch}
	}
	expect := func(what string, got Outcome, result string) {
		t.Helper()
		if got.Result != result {
			t.Errorf("%s: got %+v, want %s", what, got, result)
		}
	}
	s, main, one, _ := setUp(t)
	for range 2 {
		expect("the main line", s.apply(t, remove(main)), outdated)
		s.expectTree(t, "the main line", main, "1a 2b<1 3c<1 4d<1 5c<2+3 | 5 | 4@Mini")
	}
	if got := s.now(t, main.FileID); got.Device != "MacBook Pro" || got.Change != 5 {
		t.Errorf("got %+v", got)
	}
	expect("the next", s.apply(t, remove(one)), outdated)
	s.expectTree(t, "the next", main, "1a 2b<1 3c<1 4d<1 5c<2+3 6d<5+4 | 6")
	for range 2 {
		expect("the last", s.apply(t, FileChange{FileID: main.FileID, BasedOn: s.now(t, main.FileID).VersionID, Deleted: true}), committed)
		if got := s.now(t, main.FileID); !got.Deleted || got.Path != "a" || got.Change != 7 {
			t.Errorf("got %+v", got)
		}
	}

	s, main, one, two := setUp(t)
	for range 2 {
		got := s.apply(t, remove(one))
		if expect("a side branch", got, committed); got.Change != 5 || got.VersionID != main.VersionID {
			t.Errorf("got %+v", got)
		}
		s.expectTree(t, "a side branch", main, "1a 2b<1 3c<1 4d<1 | 2 | 4@Mini")
	}
	s.upload(t, "Mini", side(two), "e")
	expect("an old one", s.apply(t, remove(two)), committed)
	s.expectTree(t, "an old one", main, "1a 2b<1 3c<1 4d<1 5e<4 | 2 | 5@Mini")
	if s.change != 7 {
		t.Errorf("the library is at %d", s.change)
	}

	s, main, one, _ = setUp(t)
	one.Branch = ""
	expect("neither", s.apply(t, remove(one)), outdated)
	s.expectTree(t, "neither", main, "1a 2b<1 3c<1 4d<1 | 2 | 3@MacBook Pro 4@Mini")

	s = newMemoryServer(t)
	first := s.upload(t, "here", NewVersion{Path: "a"}, "a")
	s.upload(t, "here", side(s.upload(t, "here", side(first), "b")), "a")
	expect("the same contents as an old version", s.apply(t, remove(first)), committed)
	s.expectValid(t)
}

func TestMemoryServerSettles(t *testing.T) {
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
		s := newMemoryServer(t)
		first := s.upload(t, "here", NewVersion{Path: "d/report.docx"}, "a")
		versions := []Outcome{s.upload(t, "iMac", side(first), "b")}
		for i, device := range test.devices {
			versions = append(versions, s.upload(t, device, side(first), string(rune('c'+i))))
		}
		keep := ""
		if test.keep >= 0 {
			keep = versions[test.keep].VersionID
		}
		before, settling := s.change, s.seen(t, first.FileID, keep)
		old := settling
		old.Seen = old.Seen[1:]
		if keep != versions[0].VersionID {
			if got := s.settle(t, old); got != (Outcome{Result: outdated}) || s.change != before {
				t.Errorf("%s, but it didn't see all: got %+v", test.what, got)
			}
		}
		slices.Reverse(settling.Seen) // any order will do
		if got := s.settle(t, settling); got.Result != committed || got.FileID != first.FileID || got.VersionID != s.now(t, first.FileID).VersionID ||
			got.Change != s.now(t, first.FileID).Change || got.Branch != "" {
			t.Errorf("%s: got %+v", test.what, got)
		}
		s.expectTree(t, test.what, first, test.tree)
		if got := s.contents(); !maps.Equal(got, test.files) || int(s.change-before) != len(test.files) {
			t.Errorf("%s: got %v after %d changes", test.what, got, s.change-before)
		}
		if got := s.settle(t, settling); got != (Outcome{Result: outdated}) {
			t.Errorf("%s, again: got %+v", test.what, got)
		}
		for _, bad := range []Settling{{FileID: first.FileID, Keep: "x", Seen: []string{"y"}}, {FileID: first.FileID, Seen: []string{"y"}},
			{FileID: first.FileID, Keep: "x", Separate: true, Seen: []string{"x"}}} {
			if _, err := s.Settle(t.Context(), testLibrary, []Settling{bad}); !errors.Is(err, ErrInvalid) {
				t.Errorf("%+v: got %v", bad, err)
			}
		}
	}
}
