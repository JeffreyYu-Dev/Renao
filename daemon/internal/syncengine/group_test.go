package syncengine

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestGroup(t *testing.T) {
	db := newDatabase(t)
	a, b := newFolder(t, db), newFolder(t, db)
	away := newFolder(t, db)
	if err := os.RemoveAll(away.Path); err != nil {
		t.Fatal(err)
	}
	g := NewGroup(db, nil, nil, Limits{})
	g.times = fast
	folders, done := make(chan []Folder), make(chan struct{})
	go func() {
		defer close(done)
		g.Run(t.Context(), folders)
	}()
	states := g.Watch(t.Context())
	// phases waits until the folders are in these phases, in this order.
	phases := func(want ...State) {
		t.Helper()
		var got []State
		for timeout := time.After(10 * time.Second); ; {
			select {
			case now := <-states:
				got = now.Folders
			case <-timeout:
				t.Fatalf("got %+v, want %+v", got, want)
			}
			if slices.Equal(got, want) {
				return
			}
		}
	}

	folders <- []Folder{a, away}
	phases(State{Folder: a, Phase: Watching}, State{Folder: away, Phase: Away})
	write(t, a.Path, "file")
	phases(State{Folder: a, Phase: Watching, Changes: 1, ToUploadBytes: 4}, State{Folder: away, Phase: Away})

	folders <- []Folder{b, a}
	phases(State{Folder: b, Phase: Watching}, State{Folder: a, Phase: Watching, Changes: 1, ToUploadBytes: 4})
	write(t, b.Path, "one", "two")
	phases(State{Folder: b, Phase: Watching, Changes: 2, ToUploadBytes: 6}, State{Folder: a, Phase: Watching, Changes: 1, ToUploadBytes: 4})

	var got []string
	if err := g.Changes(t.Context(), false, func(folder string, files []Unsent) error {
		for _, f := range files {
			got = append(got, filepath.Join(folder, f.Path))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(b.Path, "one"), filepath.Join(b.Path, "two"), filepath.Join(a.Path, "file")}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}

	folders <- nil
	phases()
	write(t, a.Path, "nobody looks")
	time.Sleep(3 * fast.quiet)
	if n, err := (index{db, a.ID}).count(t.Context()); err != nil || n != 1 {
		t.Errorf("it still syncs: %d, %v", n, err)
	}
	close(folders)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("it didn't stop")
	}
}

// What can't be downloaded comes after what isn't uploaded, in parts. What only waits for its
// turn, or for the file here, isn't in the list: that one is, if anybody has to do something.
func TestStuckDownloads(t *testing.T) {
	db := newDatabase(t)
	x := newIndex(t, db, "/a")
	apply(t, x, update{save: []File{{Path: "here", Change: Edited}}})
	reasons := []Reason{NameTaken, NoRoom, Unwritable, Failing, Queued, Outdated, ""}
	want := []Unsent{{File: File{Path: "here", Change: Edited}}}
	if err := x.atOnce(t.Context(), func(tx *sql.Tx) error {
		for i := range 2100 {
			r := Remote{Change: int64(i + 1), FileID: fmt.Sprint("f", i), VersionID: fmt.Sprint("v", i), Path: fmt.Sprint("d/", i)}
			why := reasons[i%len(reasons)]
			if err := errors.Join(x.keep(t.Context(), tx, r), x.hold(t.Context(), tx, int64(i+1), why, 0, 0)); err != nil {
				return err
			}
			if i%len(reasons) < 4 {
				want = append(want, Unsent{File: File{Path: r.Path, Change: Download}, Waiting: why})
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	g := NewGroup(db, nil, nil, Limits{})
	g.arrange([]Folder{{ID: x.folder, Path: "/a"}, {ID: x.folder + 1, Path: "/b"}})
	var got []Unsent
	if err := g.Changes(t.Context(), false, func(folder string, files []Unsent) error {
		if folder != "/a" || len(files) == 0 || len(files) > changesAtOnce {
			t.Errorf("%s: %d at once", folder, len(files))
		}
		for _, f := range files {
			f.ID = 0
			got = append(got, f)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %d, want %d: %+v", len(got), len(want), got[:min(len(got), 6)])
	}
}
