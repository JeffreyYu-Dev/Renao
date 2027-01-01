package syncengine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// settle settles what's at full, and returns what's left as "path: why computers".
func settle(t *testing.T, g *Group, full string, choice Choice, computer string) (settled int, left []string, parts int, err error) {
	t.Helper()
	err = g.Settle(t.Context(), full, choice, computer, func(n int, files []Unsettled) error {
		settled, parts = settled+n, parts+1
		for _, f := range files {
			left = append(left, strings.TrimSpace(fmt.Sprint(f.Path, ": ", f.Why, " ", strings.Join(f.Computers, ", "))))
		}
		return nil
	})
	return settled, left, parts, err
}

func (c *computer) expectSettled(path string, choice Choice, computer string, want ...string) {
	c.t.Helper()
	n, left, _, err := settle(c.t, c.group, filepath.Join(c.folder.Path, path), choice, computer)
	settled := 1
	if len(want) > 0 {
		settled = 0
	}
	if err != nil || n != settled || !slices.Equal(left, want) {
		c.t.Fatalf("%s: got %d, %q, %v, want %d, %q", c.device, n, left, err, settled, want)
	}
}

func TestSettleChoices(t *testing.T) {
	const both = "" // in place of the contents that win
	for name, test := range map[string]struct {
		computers, who int // who is the position of the one that settles. The first one has the main line
		choice         Choice
		computer       string
		wins           string
	}{
		"mine, from the side branch":       {2, 1, Mine, "", "b"},
		"theirs, from the side branch":     {2, 1, Theirs, "", "a"},
		"both, from the side branch":       {2, 1, Both, "", both},
		"mine, from the main line":         {2, 0, Mine, "", "a"},
		"theirs, from the main line":       {2, 0, Theirs, "", "b"},
		"both, from the main line":         {2, 0, Both, "", both},
		"mine, from another":               {2, 2, Mine, "", "a"},
		"theirs, from another":             {2, 2, Theirs, "", "b"},
		"both, from another":               {2, 2, Both, "", both},
		"mine of three":                    {3, 1, Mine, "", "b"},
		"both of three":                    {3, 1, Both, "", both},
		"theirs of three, by name":         {3, 1, Theirs, "C", "c"},
		"theirs of three, in small":        {3, 2, Theirs, "a", "a"},
		"theirs of three, from the others": {3, 0, Theirs, "b", "b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, all := twoEdits(t, test.computers)
			if test.who == len(all) {
				c := newComputer(t, server).start()
				eventually(t, "it has the main line", func() bool { return c.disk()["report.txt"] == "a" && len(c.unsent()) == 1 })
				all = append(all, c)
			}
			who := all[test.who]
			// It knows of all versions once the last news is here.
			eventually(t, "it can choose", func() bool { return strings.Count(edits(t, who.index()), "@") == test.computers })
			versions := server.versionCount()
			who.expectSettled("report.txt", test.choice, test.computer)
			want, made := map[string]string{"other": "same", "report.txt": test.wins}, 1
			if test.wins == both {
				want["report.txt"], want["report (B).txt"] = "a", "b"
				if test.computers == 3 {
					want["report (C).txt"] = "c"
				}
			}
			made = test.computers - 1 // for each side branch: a version that merges it, or a file of its own
			expectAgreed(t, server, want, all...)
			if n := server.versionCount() - versions; n != made {
				t.Errorf("%d versions were made, want %d", n, made)
			}
			server.expectEver(t, "o", "a", "b")
		})
	}
	t.Run("which one", func(t *testing.T) {
		t.Parallel()
		_, all := twoEdits(t, 3)
		b := all[1]
		eventually(t, "it can choose", func() bool { return strings.Count(edits(t, b.index()), "@") == 3 })
		path := filepath.Join(b.folder.Path, "report.txt")
		for _, computer := range []string{"", "iMac", "B"} { // B is this one
			b.expectSettled("report.txt", Theirs, computer, path+": which A, C")
		}
	})
}

// settlingServer settles everything, unless answer says something else.
type settlingServer struct {
	Server
	asked  [][]Settling
	answer func(Settling) Outcome
	err    error
}

func (s *settlingServer) Settle(_ context.Context, library string, files []Settling) (outcomes []Outcome, err error) {
	s.asked = append(s.asked, files)
	for _, f := range files {
		o := Outcome{Result: committed, FileID: f.FileID}
		if s.answer != nil {
			o = s.answer(f)
		}
		outcomes = append(outcomes, o)
	}
	if s.err != nil || library != testLibrary {
		return nil, errors.Join(s.err)
	}
	return outcomes, nil
}

// table is a folder whose files are only in the table.
type table struct {
	index
	t      *testing.T
	folder Folder
	server *settlingServer
	group  *Group
	n      int
}

func newTable(t *testing.T) *table {
	t.Helper()
	db := newDatabase(t)
	folder := newFolder(t, db)
	folder.Library = testLibrary
	tab := &table{index: index{db, folder.ID}, t: t, folder: folder, server: &settlingServer{}}
	tab.group = NewGroup(db, tab.server, nil, Limits{AtOnce: 1})
	tab.group.arrange([]Folder{folder})
	return tab
}

// add adds a file with versions "main", "side 1" and so on, made on these computers. The one here is
// what change makes of a row that has the main line. Its id on the server is "f-" and its path.
func (tab *table) add(path string, change func(r *row), computers ...string) {
	tab.t.Helper()
	tab.n++
	r := row{File: File{Path: path, Stat: Stat{Size: 1, Inode: int64(tab.n)}, Change: None}, ServerFile: "f-" + path, ServerVersion: "main"}
	if change != nil {
		change(&r)
	}
	news := Remote{FileID: r.ServerFile, VersionID: "main", Path: path}
	for i, computer := range computers {
		if i == 0 {
			news.Device = computer
			continue
		}
		news.Branches = append(news.Branches, Branch{ID: fmt.Sprint("branch ", i), Version: fmt.Sprint("side ", i), Device: computer})
	}
	if err := tab.atOnce(tab.t.Context(), func(tx *sql.Tx) error {
		_, err := tab.placeRow(tab.t.Context(), tx, r)
		return errors.Join(err, tab.setEdits(tab.t.Context(), tx, news))
	}); err != nil {
		tab.t.Fatal(err)
	}
}

func onSide(r *row) { r.ServerVersion, r.Branch = "side 1", "branch 1" }

func TestSettleAsks(t *testing.T) {
	tab := newTable(t)
	tab.add("mine", onSide, "iMac", "MacBook", "Mini")
	seen := []string{"main", "side 1", "side 2"}
	for _, test := range []struct {
		choice   Choice
		computer string
		want     Settling
	}{
		{Mine, "", Settling{FileID: "f-mine", Keep: "side 1", Seen: seen}},
		{Theirs, "imac", Settling{FileID: "f-mine", Keep: "main", Seen: seen}},
		{Theirs, "Mini", Settling{FileID: "f-mine", Keep: "side 2", Seen: seen}},
		{Both, "", Settling{FileID: "f-mine", Separate: true, Seen: seen}},
	} {
		tab.server.asked = nil
		if n, left, _, err := settle(t, tab.group, tab.folder.Path+"/mine", test.choice, test.computer); n != 1 || len(left) > 0 || err != nil {
			t.Errorf("%s: got %d, %q, %v", test.choice, n, left, err)
		}
		if want := [][]Settling{{test.want}}; !reflect.DeepEqual(tab.server.asked, want) {
			t.Errorf("%s: asked %+v, want %+v", test.choice, tab.server.asked, want)
		}
	}
}

// With two computers of the same name there's no telling which one is meant.
func TestSettleSameName(t *testing.T) {
	tab := newTable(t)
	tab.add("file", nil, "Mini", "iMac", "IMAC")
	for _, computer := range []string{"", "iMac"} {
		_, left, _, err := settle(t, tab.group, tab.folder.Path+"/file", Theirs, computer)
		if want := []string{tab.folder.Path + "/file: which iMac, IMAC"}; err != nil || !slices.Equal(left, want) {
			t.Errorf("%q: got %q, %v, want %q", computer, left, err, want)
		}
	}
	if len(tab.server.asked) > 0 {
		t.Errorf("the server was asked %+v", tab.server.asked)
	}
}

// Only a version that's on the server can be chosen, and only if this computer has the newest on its line.
func TestSettleSyncing(t *testing.T) {
	for name, change := range map[string]func(r *row){
		"edited":                 func(r *row) { r.Change = Edited },
		"edited, and it waits":   func(r *row) { r.Change, r.Waiting = Edited, Failing },
		"deleted":                func(r *row) { r.Change = Deleted },
		"sending":                func(r *row) { r.Sending = true },
		"behind the main line":   func(r *row) { r.ServerVersion = "before" },
		"behind its own":         func(r *row) { r.ServerVersion, r.Branch = "side 0", "branch 1" },
		"new, on a taken path":   func(r *row) { r.Change, r.ServerVersion = Added, "" },
		"on a branch that ended": func(r *row) { r.ServerVersion, r.Branch = "gone", "branch 9" },
	} {
		t.Run(name, func(t *testing.T) {
			tab := newTable(t)
			tab.add("file", change, "iMac", "Mini")
			tab.add("fine", nil, "iMac", "Mini")
			for _, choice := range []Choice{Mine, Theirs, Both} {
				n, left, _, err := settle(t, tab.group, tab.folder.Path, choice, "")
				if want := []string{tab.folder.Path + "/file: syncing"}; err != nil || n != 1 || !slices.Equal(left, want) {
					t.Errorf("%s: got %d, %q, %v, want %q", choice, n, left, err, want)
				}
			}
		})
	}
	tab := newTable(t)
	tab.add("moved", func(r *row) { r.Change, r.MovedFrom = Moved, "from" }, "iMac", "Mini")
	if n, left, _, err := settle(t, tab.group, tab.folder.Path+"/moved", Mine, ""); n != 1 || err != nil {
		t.Errorf("moved: got %d, %q, %v", n, left, err)
	}
}

func TestSettleChanged(t *testing.T) {
	tab := newTable(t)
	tab.add("file", nil, "iMac", "Mini")
	tab.server.answer = func(Settling) Outcome { return Outcome{Result: outdated} }
	n, left, _, err := settle(t, tab.group, tab.folder.Path+"/file", Mine, "")
	if want := []string{tab.folder.Path + "/file: changed"}; err != nil || n != 0 || !slices.Equal(left, want) {
		t.Errorf("got %d, %q, %v, want %q", n, left, err, want)
	}

	tab.server.err = errors.New("no answer")
	if _, _, parts, err := settle(t, tab.group, tab.folder.Path+"/file", Mine, ""); !errors.Is(err, ErrNoAnswer) || !errors.Is(err, tab.server.err) || parts != 0 {
		t.Errorf("without an answer: got %v after %d parts", err, parts)
	}
}

func TestSettleFolder(t *testing.T) {
	tab := newTable(t)
	var want []string
	for i := range 2500 {
		path := fmt.Sprintf("Documents/%d/%04d", i%7, i)
		switch i % 500 {
		case 1:
			tab.add(path, func(r *row) { r.Change = Edited }, "iMac", "Mini")
			want = append(want, tab.folder.Path+"/"+path+": syncing")
		case 2:
			tab.add(path, nil, "iMac", "Mini", "MacBook")
			want = append(want, tab.folder.Path+"/"+path+": which Mini, MacBook")
		case 3:
			tab.add(path, onSide, "changed", "Mini")
			want = append(want, tab.folder.Path+"/"+path+": changed")
		default:
			tab.add(path, nil, "iMac", "Mini")
		}
	}
	beside := []string{"Doc", "Documents 2/a", "Documents.txt", "a/Documents/b"}
	for _, path := range beside {
		tab.add(path, nil, "iMac", "Mini")
	}
	tab.add("Documents/settled", nil)
	changed := map[string]bool{}
	for _, line := range want {
		if path, ok := strings.CutSuffix(line, ": changed"); ok {
			changed["f-"+strings.TrimPrefix(path, tab.folder.Path+"/")] = true
		}
	}
	tab.server.answer = func(s Settling) Outcome {
		if changed[s.FileID] {
			return Outcome{Result: outdated}
		}
		return Outcome{Result: committed}
	}

	n, left, parts, err := settle(t, tab.group, tab.folder.Path+"/Documents", Theirs, "")
	slices.Sort(left)
	slices.Sort(want)
	if err != nil || n != 2500-len(want) || !slices.Equal(left, want) || parts != 3 {
		t.Errorf("got %d in %d parts, %v, and %d are left: %q\nwant %q", n, parts, err, len(left), left, want)
	}
	for _, files := range tab.server.asked {
		if len(files) > maxSettled {
			t.Errorf("%d were settled at once", len(files))
		}
		for _, f := range files {
			if !strings.HasPrefix(f.FileID, "f-Documents/") {
				t.Errorf("%s was settled too", f.FileID)
			}
		}
	}
	if n, _, _, err := settle(t, tab.group, tab.folder.Path, Mine, ""); err != nil || n < len(beside)+2000 {
		t.Errorf("the whole folder: got %d, %v", n, err)
	}
}

func TestSettleWhere(t *testing.T) {
	tab := newTable(t)
	tab.add("Reports/Soil.txt", nil, "iMac", "Mini")
	write(t, tab.folder.Path, "Reports/Soil.txt")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(tab.folder.Path, link); err != nil {
		t.Fatal(err)
	}
	full := func(p string) string { return filepath.Join(tab.folder.Path, p) }
	for path, want := range map[string]int{
		tab.folder.Path:                 1,
		tab.folder.Path + "/":           1,
		full("Reports"):                 1,
		full("Reports/Soil.txt"):        1,
		full("nothing/../Reports"):      1,
		link:                            1,
		filepath.Join(link, "Reports"):  1,
		full("Reports/Soil"):            0,
		full("Reports/Soil.txt/deeper"): 0,
		full("other"):                   0,
		filepath.Dir(tab.folder.Path):   -1,
		tab.folder.Path + " 2":          -1,
		t.TempDir():                     -1,
		"Reports":                       -1,
		"":                              -1,
	} {
		n, _, _, err := settle(t, tab.group, path, Mine, "")
		if want < 0 {
			if !errors.Is(err, ErrNoFolder) {
				t.Errorf("%q: got %d, %v, want no folder", path, n, err)
			}
		} else if err != nil || n != want {
			t.Errorf("%q: got %d, %v, want %d", path, n, err, want)
		}
	}

	// Most Macs open a file by a name with other capitals too, and Linux doesn't.
	want := 0
	if _, err := os.Lstat(full("reports/SOIL.txt")); err == nil {
		want = 1
	}
	if n, _, _, err := settle(t, tab.group, full("reports/SOIL.txt"), Mine, ""); err != nil || n != want {
		t.Errorf("other capitals: got %d, %v, want %d", n, err, want)
	}
}

// A file with two edits is in the list once, whatever else there is about it.
func TestTwoEditsInTheList(t *testing.T) {
	tab := newTable(t)
	tab.add("a/first", nil, "iMac", "Mini")
	tab.add("a/on the side", onSide, "iMac", "Mini")
	tab.add("b/moved", func(r *row) { r.Change, r.MovedFrom = Moved, "from" }, "iMac", "Mini", "MacBook")
	tab.add("c/edited again", func(r *row) { onSide(r); r.Change = Edited }, "iMac", "Mini", "MacBook")
	tab.add("d/can't be read", func(r *row) { r.Change, r.Waiting = Edited, Unreadable }, "iMac", "Mini")
	tab.add("e/deleted", func(r *row) { r.Change = Deleted }, "iMac", "Mini")
	tab.add("f/only edited", func(r *row) { r.Change = Edited })
	tab.add("g/can't be read either", func(r *row) { r.Change, r.Waiting = Added, Unreadable })
	tab.add("h/nothing", nil)
	two := func(path, from string, computers ...string) Unsent {
		return Unsent{File: File{Path: path, Change: Edited, MovedFrom: from}, Waiting: Outdated, Computers: computers}
	}
	one := func(path string, change Change, why Reason) Unsent {
		return Unsent{File: File{Path: path, Change: change}, Waiting: why}
	}
	want := []Unsent{two("a/first", "", "Mini"), two("a/on the side", "", "iMac"), two("b/moved", "from", "Mini", "MacBook"),
		two("c/edited again", "", "iMac", "MacBook"), two("d/can't be read", "", "Mini"), one("e/deleted", Deleted, ""),
		one("f/only edited", Edited, ""), one("g/can't be read either", Added, Unreadable)}
	for i := range 1300 { // so that it takes a few parts
		if path := fmt.Sprintf("z/%04d", i); i%2 == 0 {
			tab.add(path, nil, "iMac", "Mini")
			want = append(want, two(path, "", "Mini"))
		} else {
			tab.add(path, func(r *row) { r.Change = Edited })
			want = append(want, one(path, Edited, ""))
		}
	}
	var got []Unsent
	if err := tab.group.Changes(t.Context(), false, func(_ string, files []Unsent) error {
		if len(files) > changesAtOnce {
			t.Errorf("%d at once", len(files))
		}
		for _, f := range files {
			f.ID, f.Stat = 0, Stat{}
			got = append(got, f)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %d, want %d: %+v", len(got), len(want), got[:min(len(got), 9)])
	}

	var state State
	e := newEngine(tab.db, tab.folder, fast, func(s State) { state = s })
	if err := e.update(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := (State{Folder: tab.folder, Phase: Watching, Changes: len(want), Outdated: 5 + 650, Failing: 1, ToUploadBytes: 1 + 650 + 1}); state != want {
		t.Errorf("got %+v, want %+v", state, want)
	}
}

// With 10,000 files with two edits, a list of them for each file took a minute.
func TestListsEditsOnce(t *testing.T) {
	tab := newTable(t)
	rows, err := tab.db.Query(`EXPLAIN QUERY PLAN SELECT * FROM files WHERE folder_id = ? AND `+isApart, tab.index.folder, "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "edits") && !strings.Contains(detail, "server_file=?") {
			t.Errorf("all edits are read for each file: %q", detail)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// Counting is done each second while there's work, so it can't go through all files.
func TestCountsFewRows(t *testing.T) {
	tab := newTable(t)
	for what, query := range map[string]string{"counting": selectTwoEdits, "a page of settling": selectEdited} {
		args := []any{tab.index.folder}
		if query == selectEdited {
			args = append(args, "", 10)
		}
		rows, err := tab.db.Query(`EXPLAIN QUERY PLAN `+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		for _, line := range plan {
			if strings.HasPrefix(line, "SCAN") || strings.Contains(line, "files") && !strings.Contains(line, "server_file=?") {
				t.Errorf("%s reads too much: %q", what, plan)
			}
		}
	}
}
