package syncengine

import (
	"os"
	"path/filepath"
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
			case got = <-states:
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
	phases(State{Folder: a, Phase: Watching, Changes: 1}, State{Folder: away, Phase: Away})

	folders <- []Folder{b, a}
	phases(State{Folder: b, Phase: Watching}, State{Folder: a, Phase: Watching, Changes: 1})
	write(t, b.Path, "one", "two")
	phases(State{Folder: b, Phase: Watching, Changes: 2}, State{Folder: a, Phase: Watching, Changes: 1})

	var got []string
	if err := g.Changes(t.Context(), func(folder string, files []Unsent) error {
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
