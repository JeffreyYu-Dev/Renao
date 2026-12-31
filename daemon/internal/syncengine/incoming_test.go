package syncengine

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"testing"

	"daemon/internal/chunks"
)

func remote(change int64, file, version, path string) Remote {
	return Remote{Change: change, FileID: file, VersionID: version, Path: path, Size: 3, ModifiedNS: 5, ContentID: chunks.Name{byte(change)}, Executable: true}
}

func arrivals(t *testing.T, x index) []incoming {
	t.Helper()
	list, err := x.incoming(t.Context(), x.db, `true ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func heard(t *testing.T, x index) int64 {
	t.Helper()
	change, err := x.heard(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return change
}

func TestHear(t *testing.T) {
	db := newDatabase(t)
	x, other := newIndex(t, db, "/a"), newIndex(t, db, "/b")
	hear := func(list ...Remote) {
		t.Helper()
		if err := x.hear(t.Context(), list, nil); err != nil {
			t.Fatal(err)
		}
	}
	first := []Remote{remote(3, "f", "v1", "d/a"), remote(4, "g", "w1", "b")}
	hear(first...)
	before := arrivals(t, x)
	if len(before) != 2 || !reflect.DeepEqual(before[0].Remote, first[0]) || !reflect.DeepEqual(before[1].Remote, first[1]) || heard(t, x) != 4 {
		t.Fatalf("got %+v, heard %d", before, heard(t, x))
	}
	if len(arrivals(t, other)) != 0 || heard(t, other) != 0 {
		t.Error("another folder heard it too")
	}
	if _, err := db.Exec(`UPDATE incoming SET waiting = 'failing', retry_at = 7, doing = 'put', put_version = 'v0'`); err != nil {
		t.Fatal(err)
	}
	waiting := arrivals(t, x)
	hear(first...)
	if got := arrivals(t, x); !reflect.DeepEqual(got, waiting) {
		t.Errorf("the same list again changed something: %+v", got)
	}
	// What's being done on disk is still about the version before.
	hear(remote(6, "f", "v2", "e"))
	want := incoming{ID: before[0].ID, Remote: remote(6, "f", "v2", "e"), Doing: "put", Put: putting{Version: "v0"}}
	if got := arrivals(t, x); len(got) != 2 || !reflect.DeepEqual(got[0], want) || !reflect.DeepEqual(got[1], waiting[1]) {
		t.Errorf("got %+v, want %+v and %+v", got, want, waiting[1])
	}
	hear(remote(5, "f", "v1", "old"))
	if got := arrivals(t, x); !reflect.DeepEqual(got[0], want) || heard(t, x) != 6 {
		t.Errorf("older news replaced it: %+v, heard %d", got[0], heard(t, x))
	}
}

// Our own uploads come back as news, and there's nothing to do for those.
func TestHearOwn(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/a")
	mine := remote(3, "f", "v1", "a")
	apply(t, x, update{save: []File{{Path: "a", Stat: Stat{Size: 3}, Change: Added}}})
	if err := x.setRow(t.Context(), x.db, row{File: File{ID: rowAt(t, x, "a").ID, Change: None}, ServerFile: "f", ServerVersion: "v1",
		ServerExecutable: true, ContentID: mine.ContentID}); err != nil {
		t.Fatal(err)
	}
	gone := remote(4, "g", "w1", "b")
	gone.Deleted = true
	for range 2 {
		if err := x.hear(t.Context(), []Remote{mine, gone}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got := arrivals(t, x); len(got) != 0 || heard(t, x) != 4 {
		t.Errorf("got %+v, heard %d", got, heard(t, x))
	}
	// It was edited elsewhere, and then all of it was undone.
	if err := x.hear(t.Context(), []Remote{remote(5, "f", "v2", "a")}, nil); err != nil {
		t.Fatal(err)
	}
	mine.Change = 6
	if err := x.hear(t.Context(), []Remote{mine}, nil); err != nil {
		t.Fatal(err)
	}
	if got := arrivals(t, x); len(got) != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestHearIsAllOrNothing(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/a")
	if _, err := x.db.Exec(`CREATE TRIGGER fails BEFORE UPDATE OF heard ON folders BEGIN SELECT RAISE(ABORT, 'no'); END`); err != nil {
		t.Fatal(err)
	}
	if err := x.hear(t.Context(), []Remote{remote(3, "f", "v1", "a")}, nil); err == nil {
		t.Fatal("it didn't fail")
	}
	if got := arrivals(t, x); len(got) != 0 || heard(t, x) != 0 {
		t.Errorf("got %+v, heard %d", got, heard(t, x))
	}
}

func TestRelease(t *testing.T) {
	x := newIndex(t, newDatabase(t), "/a")
	names := []string{"file", "behind", "neither", "failing"}
	for i, name := range names {
		if err := x.hear(t.Context(), []Remote{remote(int64(i+1), name, "v", name)}, nil); err != nil {
			t.Fatal(err)
		}
	}
	list := arrivals(t, x)
	ready := func() (names []string) {
		for _, in := range arrivals(t, x) {
			if in.Waiting == "" && in.RetryAt == 0 {
				names = append(names, in.FileID)
			}
		}
		return names
	}
	for i, wait := range []struct {
		why    Reason
		behind int64
	}{{Queued, 0}, {NameTaken, 5}, {Outdated, 6}, {Failing, 5}} {
		if err := x.hold(t.Context(), x.db, list[i].ID, wait.why, wait.behind, 99); err != nil {
			t.Fatal(err)
		}
	}
	if got := ready(); len(got) != 0 {
		t.Errorf("%q don't wait", got)
	}
	if err := x.atOnce(t.Context(), func(tx *sql.Tx) error { return x.release(t.Context(), tx, "file", 5) }); err != nil {
		t.Fatal(err)
	}
	if got := ready(); !slices.Equal(got, names[:2]) {
		t.Errorf("%q can go on, want %q", got, names[:2])
	}
	if err := x.releaseAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := ready(); !slices.Equal(got, names[:3]) {
		t.Errorf("%q can go on, want %q", got, names[:3])
	}
}

// A look that found a change to a known file lets others try again.
func TestLooksRelease(t *testing.T) {
	db := newDatabase(t)
	folder := newFolder(t, db)
	writeBytes(t, folder, "a", []byte("a"))
	s := newSending(t, db, folder, newMemoryServer(t))
	s.finish(t)
	hold := func() {
		t.Helper()
		if err := s.index.hear(t.Context(), []Remote{remote(heard(t, s.index)+100, "x", "v", "a")}, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.index.hold(t.Context(), db, arrivals(t, s.index)[0].ID, NameTaken, 0, 99); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		what   string
		change func()
		paths  []string
		all    bool
		want   Reason
	}{
		{"nothing happened", func() {}, []string{"a"}, false, NameTaken},
		{"a new file", func() { writeBytes(t, folder, "new", nil) }, []string{"new"}, false, NameTaken},
		{"everything", func() {}, nil, true, ""},
		{"an edit", func() { writeBytes(t, folder, "a", []byte("edited")) }, []string{"a"}, false, ""},
		{"a move", func() { rename(t, folder.Path, "a", "b") }, []string{"a", "b"}, false, ""},
		{"a delete", func() { remove(t, folder.Path, "b") }, []string{"b"}, false, ""},
	} {
		hold()
		test.change()
		if _, err := s.look(t.Context(), test.paths, test.all); err != nil {
			t.Fatal(err)
		}
		if got := arrivals(t, s.index)[0].Waiting; got != test.want {
			t.Errorf("%s: it waits as %q, want %q", test.what, got, test.want)
		}
	}
}

// oldNews is a folder with a in it, and a server that has it too, as its first change.
func oldNews(t *testing.T) (s *sending, server *memoryServer, up *sender) {
	db := newDatabase(t)
	server = newMemoryServer(t)
	folder := newFolder(t, db)
	folder.Library = testLibrary
	writeBytes(t, folder, "a", []byte("a"))
	s = newSending(t, db, folder, server)
	s.finish(t)
	if _, err := s.hear(t.Context(), server, testLibrary); err != nil {
		t.Fatal(err)
	}
	if got := arrivals(t, s.index); len(got) != 0 {
		t.Fatalf("got %+v", got)
	}
	return s, server, &sender{uploader: s.uploader}
}

// send looks, and tells the server about moves and deletes.
func (s *sending) send(t *testing.T, up *sender) {
	t.Helper()
	if _, err := s.look(t.Context(), nil, true); err != nil {
		t.Fatal(err)
	}
	if did, err := up.change(t.Context()); err != nil || !did {
		t.Fatalf("sent %v, %v", did, err)
	}
}

func TestOldNews(t *testing.T) {
	t.Run("deleted while an older list is on its way", func(t *testing.T) {
		s, server, up := oldNews(t)
		server.edit(t, "a", "elsewhere")
		// The server deletes only the newest version, so this one is known already.
		if _, err := s.hear(t.Context(), server, testLibrary); err != nil {
			t.Fatal(err)
		}
		relabel(t, s.index)
		server.touch(t, "a")
		server.after = func(call string) error {
			if call == "list" {
				server.after = func(string) error { return nil }
				remove(t, s.folder.Path, "a")
				s.send(t, up)
			}
			return nil
		}
		if _, err := s.hear(t.Context(), server, testLibrary); err != nil {
			t.Fatal(err)
		}
		if got := arrivals(t, s.index); len(got) != 0 {
			t.Errorf("a deleted file would come back: %+v", got)
		}
		if _, err := s.hear(t.Context(), server, testLibrary); err != nil {
			t.Fatal(err)
		}
		if got := arrivals(t, s.index); len(got) != 0 {
			t.Errorf("a deleted file would come back: %+v", got)
		}
	})
	t.Run("moved while an edit waits", func(t *testing.T) {
		s, server, up := oldNews(t)
		server.edit(t, "a", "elsewhere")
		if _, err := s.hear(t.Context(), server, testLibrary); err != nil {
			t.Fatal(err)
		}
		rename(t, s.folder.Path, "a", "b")
		s.send(t, up)
		if got := arrivals(t, s.index); len(got) != 0 {
			t.Errorf("old news is still there: %+v", got)
		}
		if _, err := s.hear(t.Context(), server, testLibrary); err != nil {
			t.Fatal(err)
		}
		got := arrivals(t, s.index)
		if len(got) != 1 || got[0].Path != "b" || string(server.newestOf(got[0].FileID)) != "elsewhere" {
			t.Fatalf("the edit is lost: %+v", got)
		}
		mine := rowAt(t, s.index, "b")
		if do, _, _ := decide(got[0], &mine, nil); do != toDownload {
			t.Errorf("it's %v, want a download", do)
		}
	})
	t.Run("an answer that's older than what was heard", func(t *testing.T) {
		s, server, _ := oldNews(t)
		server.edit(t, "a", "elsewhere")
		if _, err := s.hear(t.Context(), server, testLibrary); err != nil {
			t.Fatal(err)
		}
		in := arrivals(t, s.index)[0]
		for _, change := range []int64{0, in.Change - 1, in.Change} {
			if err := s.index.atOnce(t.Context(), func(tx *sql.Tx) error { return s.index.outdate(t.Context(), tx, in.FileID, change) }); err != nil {
				t.Fatal(err)
			}
			if got := arrivals(t, s.index); len(got) != 1 {
				t.Errorf("after an answer with %d it's gone", change)
			}
		}
	})
}

// Whoever waits for a file that's being sent goes on once that's answered.
func TestAnswersRelease(t *testing.T) {
	for what, refuse := range map[string]bool{"sent": false, "not sent": true} {
		t.Run(what, func(t *testing.T) {
			s, server, _ := oldNews(t)
			writeBytes(t, s.folder, "a", []byte("edited"))
			writeBytes(t, s.folder, "b", []byte("new"))
			if _, err := s.look(t.Context(), nil, true); err != nil {
				t.Fatal(err)
			}
			a, b := rowAt(t, s.index, "a"), rowAt(t, s.index, "b")
			if err := s.index.hear(t.Context(), []Remote{remote(100, a.ServerFile, "v", "a"), remote(101, "x", "w", "b")}, nil); err != nil {
				t.Fatal(err)
			}
			for i, behind := range []int64{0, b.ID} {
				if err := s.index.hold(t.Context(), s.index.db, arrivals(t, s.index)[i].ID, Queued, behind, 0); err != nil {
					t.Fatal(err)
				}
			}
			if refuse {
				server.before = func(call string) error {
					if call == "start" {
						return ErrInvalid
					}
					return nil
				}
			}
			if err := s.uploader.start(t.Context(), []row{a, b}); err != nil {
				t.Fatal(err)
			}
			for _, in := range arrivals(t, s.index) {
				if in.Waiting != "" {
					t.Errorf("%s still waits", in.Path)
				}
			}
		})
	}
}

func TestHearFails(t *testing.T) {
	s, server, _ := oldNews(t)
	before := heard(t, s.index)
	server.edit(t, "a", "elsewhere")
	lost := errors.New("lost")
	server.after = func(string) error { return lost }
	if _, err := s.hear(t.Context(), server, testLibrary); !errors.Is(err, lost) {
		t.Errorf("got %v", err)
	}
	if got := arrivals(t, s.index); len(got) != 0 || heard(t, s.index) != before || s.answered != nil {
		t.Errorf("got %+v, heard %d, answers %v", got, heard(t, s.index), s.answered)
	}
}

// relabel does for the test what a download would: the row has what the server has.
func relabel(t *testing.T, x index) {
	t.Helper()
	for _, in := range arrivals(t, x) {
		if _, err := x.db.Exec(`UPDATE files SET server_version = ?, content_id = ? WHERE server_file = ?`, in.VersionID, in.ContentID[:], in.FileID); err != nil {
			t.Fatal(err)
		}
		if _, err := x.db.ExecContext(context.Background(), `DELETE FROM incoming WHERE id = ?`, in.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// A new file here can turn out to be one that the server has already.
func TestSameFileOnBoth(t *testing.T) {
	s, server, _ := oldNews(t)
	db := newDatabase(t)
	elsewhere := newFolder(t, db)
	writeBytes(t, elsewhere, "c", []byte("same"))
	newSending(t, db, elsewhere, server).finish(t)
	writeBytes(t, s.folder, "c", []byte("same"))
	if _, err := s.look(t.Context(), nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.hear(t.Context(), server, testLibrary); err != nil {
		t.Fatal(err)
	}
	if err := s.index.hold(t.Context(), s.index.db, arrivals(t, s.index)[0].ID, Queued, 999, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.uploader.start(t.Context(), []row{rowAt(t, s.index, "c")}); err != nil {
		t.Fatal(err)
	}
	in, mine := arrivals(t, s.index)[0], rowAt(t, s.index, "c")
	if do, _, _ := decide(in, &mine, &mine); in.Waiting != "" || do != toForget {
		t.Errorf("it waits as %q, and then it's %v", in.Waiting, do)
	}
}
