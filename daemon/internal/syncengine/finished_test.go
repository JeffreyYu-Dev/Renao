package syncengine

import (
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"time"
)

func (c *computer) finished(since time.Time) (list []string) {
	c.t.Helper()
	files, err := c.group.Finished(c.t.Context(), since)
	if err != nil {
		c.t.Fatal(err)
	}
	for _, f := range files {
		way := "up"
		if f.Download {
			way = "down"
		}
		if f.Folder != c.folder.Path || time.Since(f.At) > time.Hour {
			c.t.Errorf("got %+v", f)
		}
		list = append(list, fmt.Sprint(way, " ", f.Path, " ", f.Size))
	}
	return list
}

// What was sent or fetched is in the list. Moves, deletes and files that are the same already aren't.
func TestFinished(t *testing.T) {
	t.Parallel()
	server, a, b := twoComputers(t, map[string]string{"d/a": "first"})
	if a.overview().SyncedAt.IsZero() || time.Since(a.overview().SyncedAt) > time.Minute {
		t.Errorf("it synced at %v", a.overview().SyncedAt)
	}
	revision := b.overview().Revision
	a.write("d/a", "second one")
	expectAgreed(t, server, map[string]string{"d/a": "second one"}, a, b)
	a.rename("d/a", "b")
	expectAgreed(t, server, map[string]string{"b": "second one"}, a, b)
	b.write("c", "")
	expectAgreed(t, server, map[string]string{"b": "second one", "c": ""}, a, b)
	b.remove("c")
	expectAgreed(t, server, map[string]string{"b": "second one"}, a, b)
	hour := time.Now().Add(-time.Hour)
	if got, want := a.finished(hour), []string{"down c 0", "up d/a 10", "up d/a 5"}; !slices.Equal(got, want) {
		t.Errorf("A: got %q, want %q", got, want)
	}
	if got, want := b.finished(hour), []string{"up c 0", "down d/a 10", "down d/a 5"}; !slices.Equal(got, want) {
		t.Errorf("B: got %q, want %q", got, want)
	}
	if got := a.finished(time.Now().Add(time.Hour)); len(got) > 0 {
		t.Errorf("got %q from later", got)
	}
	eventually(t, "whoever watches knows", func() bool { return b.overview().Revision > revision })
}

func TestFinishedStaysShort(t *testing.T) {
	c := newComputer(t, newMemoryServer(t))
	other := newFolder(t, c.db)
	if err := c.index().atOnce(t.Context(), func(tx *sql.Tx) error {
		for i := range 2 * keepFinished {
			x := c.index()
			if i%2 == 0 {
				x.folder = other.ID
			}
			if err := x.finished(t.Context(), tx, fmt.Sprint(i), 1, false); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c.group = NewGroup(c.db, nil, nil, Limits{})
	c.group.arrange([]Folder{c.folder})
	got := c.finished(time.Time{}.Add(time.Hour))
	if len(got) != keepFinished/2 || got[0] != "up 1999 1" || got[len(got)-1] != "up 1001 1" {
		t.Errorf("got %d: %q", len(got), got[:min(len(got), 3)])
	}
}

// Nothing is sent to whoever watches while nothing happens, even if the folder is looked at.
func TestQuietWhenIdle(t *testing.T) {
	t.Parallel()
	_, a, _ := twoComputers(t, map[string]string{"a": "first"})
	watching := a.group.Watch(t.Context())
	for last := time.Now(); time.Since(last) < time.Second; {
		select {
		case <-watching:
			last = time.Now()
		case <-time.After(time.Second):
		}
	}
	a.write(".DS_Store", "it doesn't sync")
	select {
	case now := <-watching:
		t.Errorf("got %+v", now)
	case <-time.After(2 * time.Second):
	}
}
