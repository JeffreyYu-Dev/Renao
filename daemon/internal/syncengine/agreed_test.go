package syncengine

import (
	"testing"
	"time"

	"daemon/internal/chunks"
)

func TestCommitted(t *testing.T) {
	stat, later := Stat{Size: 1, Inode: 2, Executable: true}, Stat{Size: 3, Inode: 2}
	id := chunks.Name{1}
	sent := sentFile{File: File{ID: 1, Path: "a", Stat: stat}, ContentID: id}
	for what, test := range map[string]struct {
		now, want File
	}{
		"nothing else happened": {File{Path: "a", Stat: stat, Change: Added}, File{Path: "a", Stat: stat, Change: None}},
		"an edit":               {File{Path: "a", Stat: stat, Change: Edited}, File{Path: "a", Stat: stat, Change: None}},
		"moved":                 {File{Path: "b", Stat: stat, Change: Added}, File{Path: "b", Stat: stat, Change: Moved, MovedFrom: "a"}},
		"moved, known":          {File{Path: "b", Stat: stat, Change: Edited, MovedFrom: "a"}, File{Path: "b", Stat: stat, Change: Moved, MovedFrom: "a"}},
		"edited again":          {File{Path: "a", Stat: later, Change: Added}, File{Path: "a", Stat: later, Change: Edited}},
		"moved and edited":      {File{Path: "b", Stat: later, Change: Added}, File{Path: "b", Stat: later, Change: Edited, MovedFrom: "a"}},
		"deleted":               {File{Path: "a", Stat: stat, Change: Deleted}, File{Path: "a", Stat: stat, Change: Deleted}},
		"moved, then deleted":   {File{Path: "b", Stat: stat, Change: Deleted}, File{Path: "b", Stat: stat, Change: Deleted, MovedFrom: "a"}},
	} {
		test.now.ID, test.want.ID, test.now.Sending = 1, 1, true
		for _, o := range []Outcome{{Result: committed, FileID: "f", VersionID: "v"}, {Result: branched, FileID: "f", VersionID: "v", Branch: "s"}} {
			got := accepted(sent, o, row{File: test.now, ServerFile: "f", Branch: "old", Waiting: "failing", RetryAt: 5})
			want := row{File: test.want, ServerFile: "f", ServerVersion: "v", ServerExecutable: true, ContentID: id, Branch: o.Branch}
			if got != want {
				t.Errorf("%s, %s:\ngot  %+v\nwant %+v", what, o.Result, got, want)
			}
		}
	}
}

func TestNotSent(t *testing.T) {
	stat, later := Stat{Size: 1}, Stat{Size: 3}
	sent := File{ID: 1, Path: "a", Stat: stat}
	for what, test := range map[string]struct {
		now  row
		want row // without an id, it goes
	}{
		"new":               {row{File: File{Path: "a", Stat: stat, Change: Added}}, row{File: File{ID: 1, Path: "a", Stat: stat, Change: Added}, Waiting: NameTaken, RetryAt: 60}},
		"new, edited since": {row{File: File{Path: "a", Stat: later, Change: Added}}, row{File: File{ID: 1, Path: "a", Stat: later, Change: Added}}},
		"new, deleted":      {row{File: File{Path: "a", Stat: stat, Change: Deleted}}, row{}},
		"new, gone and back, then moved": {row{File: File{Path: "b", Stat: stat, Change: Edited, MovedFrom: "a"}},
			row{File: File{ID: 1, Path: "b", Stat: stat, Change: Added}}},
		"known": {row{File: File{Path: "a", Stat: stat, Change: Edited}, ServerFile: "f", ServerVersion: "v", Branch: "s"},
			row{File: File{ID: 1, Path: "a", Stat: stat, Change: Edited}, ServerFile: "f", ServerVersion: "v", Branch: "s", Waiting: NameTaken, RetryAt: 60}},
		"known, deleted": {row{File: File{Path: "a", Stat: stat, Change: Deleted}, ServerFile: "f", ServerVersion: "v"},
			row{File: File{ID: 1, Path: "a", Stat: stat, Change: Deleted}, ServerFile: "f", ServerVersion: "v"}},
		// The server has its path, and it was sent as an edit of that file.
		"taken": {row{File: File{Path: "a", Stat: stat, Change: Added}, ServerFile: "f"},
			row{File: File{ID: 1, Path: "a", Stat: stat, Change: Added}, ServerFile: "f", Waiting: NameTaken, RetryAt: 60}},
		"taken, edited since": {row{File: File{Path: "a", Stat: later, Change: Added}, ServerFile: "f"},
			row{File: File{ID: 1, Path: "a", Stat: later, Change: Added}, ServerFile: "f"}},
		"taken, moved since":   {row{File: File{Path: "b", Stat: stat, Change: Added}, ServerFile: "f"}, row{File: File{ID: 1, Path: "b", Stat: stat, Change: Added}}},
		"taken, deleted since": {row{File: File{Path: "a", Stat: stat, Change: Deleted}, ServerFile: "f"}, row{}},
	} {
		test.now.ID, test.now.Sending = 1, true
		if got := notSent(sent, NameTaken, 60, test.now); got != test.want && !(test.want.ID == 0 && got.ID == 0) {
			t.Errorf("%s:\ngot  %+v\nwant %+v", what, got, test.want)
		}
	}
}

// The server has another file at the path of a new one. So it goes up again, as an edit of that.
func TestPathTaken(t *testing.T) {
	stat, later := Stat{Size: 1}, Stat{Size: 3}
	sent := File{ID: 1, Path: "a", Stat: stat}
	for what, test := range map[string]struct {
		now  File
		want row // without an id, it goes
	}{
		"nothing else happened": {File{Path: "a", Stat: stat, Change: Added}, row{File: File{ID: 1, Path: "a", Stat: stat, Change: Added}, ServerFile: "f"}},
		"edited since":          {File{Path: "a", Stat: later, Change: Added}, row{File: File{ID: 1, Path: "a", Stat: later, Change: Added}, ServerFile: "f"}},
		"gone and back":         {File{Path: "a", Stat: later, Change: Edited}, row{File: File{ID: 1, Path: "a", Stat: later, Change: Added}, ServerFile: "f"}},
		"moved since":           {File{Path: "b", Stat: stat, Change: Added}, row{File: File{ID: 1, Path: "b", Stat: stat, Change: Added}}},
		"deleted since":         {File{Path: "a", Stat: stat, Change: Deleted}, row{}},
	} {
		test.now.ID, test.now.Sending = 1, true
		if got := pathTaken(sent, "f", row{File: test.now}); got != test.want && !(test.want.ID == 0 && got.ID == 0) {
			t.Errorf("%s:\ngot  %+v\nwant %+v", what, got, test.want)
		}
	}
}

// It's only an edit of that file for as long as it has its path.
func TestApplyWithPathTaken(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/a")
	for _, sending := range []bool{false, true} {
		for what, test := range map[string]struct {
			to   File
			want string // server_file. If it's being sent, that stays
		}{
			"edited": {File{Path: "a", Stat: Stat{Size: 2, Inode: 1}, Change: Added}, "f"},
			"moved":  {File{Path: "b", Stat: Stat{Size: 1, Inode: 1}, Change: Added}, ""},
			"known":  {File{Path: "c", Stat: Stat{Size: 1, Inode: 1}, Change: Moved, MovedFrom: "a"}, "f"},
		} {
			apply(t, x, update{save: []File{{Path: "a", Stat: Stat{Size: 1, Inode: 1}, Change: Added}}})
			mine := rowAt(t, x, "a")
			mine.ServerFile, mine.Sending = "f", sending
			if what == "known" {
				mine.Change, mine.ServerVersion = None, "v"
			}
			if err := x.setRow(t.Context(), x.db, mine); err != nil {
				t.Fatal(err)
			}
			test.to.ID = mine.ID
			apply(t, x, update{save: []File{test.to}})
			if sending {
				test.want = "f"
			}
			if got := rowAt(t, x, test.to.Path); got.ServerFile != test.want {
				t.Errorf("%s, being sent %v: it's an edit of %q, want %q", what, sending, got.ServerFile, test.want)
			}
			if err := x.removeRow(t.Context(), x.db, mine.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestRetryAt(t *testing.T) {
	now := time.Unix(1000, 0)
	for why, want := range map[Reason]int64{Outdated: 4600, NameTaken: 4600, StorageFull: 4600, TooLarge: 0, "": 0, Queued: 0} {
		if got := retryAt(why, now); got != want {
			t.Errorf("%q: got %d, want %d", why, got, want)
		}
	}
}

// While a file is being sent, its row stays: the server may have it any moment.
func TestGoneWhileSending(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/a")
	apply(t, x, update{save: []File{{Path: "a", Stat: Stat{Size: 1, Inode: 1}, Change: Added}, {Path: "b", Stat: Stat{Size: 1, Inode: 2}, Change: Added}}})
	if _, err := x.db.Exec(`UPDATE files SET sending = 1 WHERE name = 'a'`); err != nil {
		t.Fatal(err)
	}
	c := comparison{index: x, check: func() error { return nil }, batch: 10}
	if err := c.add(t.Context(), listing{}); err != nil {
		t.Fatal(err)
	}
	if err := c.finish(t.Context()); err != nil {
		t.Fatal(err)
	}
	files, err := x.all(t.Context())
	expectFiles(t, files, err, File{Path: "a", Stat: Stat{Size: 1, Inode: 1}, Change: Deleted, Sending: true})
}

// Nor can it become where another file moved to.
func TestSendingIsNoTwin(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/a")
	stat := Stat{Size: 1, Inode: 1}
	apply(t, x, update{save: []File{{Path: "a", Stat: stat, Change: None}, {Path: "b", Stat: stat, Change: Added}}})
	if _, err := x.db.Exec(`UPDATE files SET sending = 1 WHERE name = 'b'`); err != nil {
		t.Fatal(err)
	}
	c := comparison{index: x, check: func() error { return nil }, batch: 10}
	if err := c.add(t.Context(), listing{entries: map[string]entry{"b": {stat: stat}}}); err != nil {
		t.Fatal(err)
	}
	if err := c.finish(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectChanges(t, x, "deleted a", "added b")
}

func TestApplied(t *testing.T) {
	stat, later := Stat{Size: 1}, Stat{Size: 3}
	id := chunks.Name{1}
	moved := File{Path: "b", Stat: stat, Change: Moved, MovedFrom: "a"}
	edited := File{Path: "b", Stat: stat, Change: Edited, MovedFrom: "a"}
	deleted := File{Path: "a", Stat: stat, Change: Deleted}
	for what, test := range map[string]struct {
		sent   File
		asked  Change // before, without an answer
		result string
		now    File
		want   row // without an id, it goes
	}{
		"moved":                 {moved, "", committed, moved, row{File: File{ID: 1, Path: "b", Stat: stat, Change: None}, ContentID: id}},
		"moved and edited":      {edited, "", committed, edited, row{File: File{ID: 1, Path: "b", Stat: stat, Change: Edited}, ContentID: id}},
		"moved, then edited":    {moved, "", committed, edited, row{File: File{ID: 1, Path: "b", Stat: stat, Change: Edited}, ContentID: id}},
		"moved on":              {moved, "", committed, File{Path: "c", Stat: stat, Change: Moved, MovedFrom: "a"}, row{File: File{ID: 1, Path: "c", Stat: stat, Change: Moved, MovedFrom: "b"}, ContentID: id}},
		"moved back":            {moved, "", committed, File{Path: "a", Stat: stat, Change: None}, row{File: File{ID: 1, Path: "a", Stat: stat, Change: Moved, MovedFrom: "b"}, ContentID: id}},
		"moved, then deleted":   {moved, "", committed, File{Path: "b", Stat: stat, Change: Deleted, MovedFrom: "a"}, row{File: File{ID: 1, Path: "b", Stat: stat, Change: Deleted}, ContentID: id}},
		"no room":               {moved, "", nameTaken, moved, row{File: File{ID: 1, Path: "b", Stat: stat, Change: Moved, MovedFrom: "a"}, ContentID: id, Waiting: NameTaken, RetryAt: 60}},
		"no room, but moved on": {moved, "", nameTaken, File{Path: "c", Stat: stat, Change: Moved, MovedFrom: "a"}, row{File: File{ID: 1, Path: "c", Stat: stat, Change: Moved, MovedFrom: "a"}, ContentID: id}},
		"deleted":               {deleted, "", committed, deleted, row{}},
		"deleted elsewhere":     {deleted, "", outdated, deleted, row{File: File{ID: 1, Path: "a", Stat: stat, Change: Deleted}, ContentID: id, Waiting: Outdated, RetryAt: 60}},
		// Then it's a new one, as it would be a moment later.
		"deleted, and back":           {deleted, "", committed, File{Path: "a", Stat: later, Change: Edited}, row{File: File{ID: 1, Path: "a", Stat: later, Change: Added}}},
		"deleted, and back elsewhere": {deleted, "", committed, File{Path: "c", Stat: stat, Change: Edited, MovedFrom: "a"}, row{File: File{ID: 1, Path: "c", Stat: stat, Change: Added}}},
		// Whether an earlier move or delete was done isn't known yet.
		"no room, asked before":             {moved, Moved, nameTaken, moved, row{File: File{ID: 1, Path: "b", Stat: stat, Change: Moved, MovedFrom: "a"}, ContentID: id, Asked: Moved, Waiting: NameTaken, RetryAt: 60}},
		"back, asked to move":               {File{Path: "a", Stat: stat, Change: None}, Moved, committed, File{Path: "a", Stat: stat, Change: None}, row{File: File{ID: 1, Path: "a", Stat: stat, Change: None}, ContentID: id}},
		"back, not deleted":                 {File{Path: "a", Stat: later, Change: Edited}, Deleted, committed, File{Path: "a", Stat: later, Change: Edited}, row{File: File{ID: 1, Path: "a", Stat: later, Change: Edited}, ContentID: id}},
		"back, but deleted":                 {File{Path: "a", Stat: later, Change: Edited}, Deleted, outdated, File{Path: "a", Stat: later, Change: Edited}, row{File: File{ID: 1, Path: "a", Stat: later, Change: Added}}},
		"moved, but deleted elsewhere":      {moved, "", outdated, moved, row{File: File{ID: 1, Path: "b", Stat: stat, Change: Added}}},
		"moved and edited, but deleted":     {edited, Moved, outdated, edited, row{File: File{ID: 1, Path: "b", Stat: stat, Change: Added}}},
		"moved, deleted on both sides":      {moved, "", outdated, File{Path: "b", Stat: stat, Change: Deleted, MovedFrom: "a"}, row{}},
		"back, but deleted, and gone again": {File{Path: "a", Stat: later, Change: Edited}, Deleted, outdated, File{Path: "a", Stat: later, Change: Deleted}, row{}},
	} {
		test.sent.ID, test.now.ID = 1, 1
		if test.want.ID != 0 && test.want.Change != Added {
			test.want.ServerFile, test.want.ServerVersion = "f", "v"
		}
		// The newest version may be one from elsewhere, that isn't here.
		now := row{File: test.now, ServerFile: "f", ServerVersion: "v", ContentID: id, Asked: Moved}
		if got := applied(row{File: test.sent, Asked: test.asked}, Outcome{Result: test.result, FileID: "f", VersionID: "newest"}, 60, now); got != test.want {
			t.Errorf("%s:\ngot  %+v\nwant %+v", what, got, test.want)
		}
	}
}

// The server has nothing left of the file, so it's a new one.
func TestStartsAgain(t *testing.T) {
	stat := Stat{Size: 1}
	for change, want := range map[Change]row{
		None:    {File: File{ID: 1, Path: "b", Stat: stat, Change: Added}},
		Edited:  {File: File{ID: 1, Path: "b", Stat: stat, Change: Added}},
		Moved:   {File: File{ID: 1, Path: "b", Stat: stat, Change: Added}},
		Deleted: {},
	} {
		now := row{File: File{ID: 1, Path: "b", Stat: stat, Change: change, MovedFrom: "a", Sending: true}, ServerFile: "f", ServerVersion: "v", Branch: "s",
			ServerExecutable: true, ContentID: chunks.Name{1}, Asked: Moved, Waiting: Failing, RetryAt: 5}
		if got := startAgain(now); got != want {
			t.Errorf("%s: got %+v, want %+v", change, got, want)
		}
	}
}
