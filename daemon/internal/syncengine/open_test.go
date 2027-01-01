package syncengine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// edits returns what somebody can choose from, such as "3 B here".
func (c *computer) edits(name string) (list []string) {
	c.t.Helper()
	versions, err := c.group.Edits(c.t.Context(), filepath.Join(c.folder.Path, name))
	if err != nil {
		c.t.Fatal(err)
	}
	for _, v := range versions {
		text := fmt.Sprint(v.Number, " ", v.Device, " ", v.Size)
		if v.Newest {
			text += " newest"
		}
		if v.Here {
			text += " here"
		}
		list = append(list, text)
	}
	return list
}

func TestEditsToChooseFrom(t *testing.T) {
	t.Parallel()
	server, all := twoEdits(t, 3)
	a, b, c := all[0], all[1], all[2]
	expect := func(who *computer, want ...string) {
		t.Helper()
		if got := who.edits("report.txt"); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", who.device, got, want)
		}
	}
	expect(a, "2 A 1 newest here", "4 C 1", "3 B 1")
	expect(b, "3 B 1 here", "4 C 1", "2 A 1 newest")
	expect(c, "4 C 1 here", "3 B 1", "2 A 1 newest")

	// The one here isn't on the server yet, so the one before isn't worth a choice.
	server.setFull(true)
	b.write("report.txt", "b, and more")
	eventually(t, "it waits", func() bool {
		r := rowAt(t, b.index(), "report.txt")
		return r.Change == Edited && r.Waiting == StorageFull
	})
	expect(b, "0  11 here", "4 C 1", "2 A 1 newest")
	if got := a.edits("other"); !slices.Equal(got, []string{"1 A 4 newest here"}) {
		t.Errorf("one edit: got %q", got)
	}
	for name, want := range map[string]error{"nothing": ErrNoFile, "../x": ErrNoFolder} {
		if _, err := a.group.Edits(t.Context(), filepath.Join(a.folder.Path, name)); err != want {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestVersionsHaveParents(t *testing.T) {
	t.Parallel()
	server, all := twoEdits(t, 2)
	a := all[0]
	read := func() (list []string) {
		numbers := map[string]int{"": 0}
		var versions []FileVersion
		if err := a.group.History(t.Context(), filepath.Join(a.folder.Path, "report.txt"), func(some []FileVersion) error {
			versions = append(versions, some...)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, v := range versions {
			numbers[v.ID] = v.Number
		}
		for _, v := range versions {
			text := fmt.Sprintf("%d<%d", v.Number, numbers[v.Parent])
			if v.Merged != "" {
				text += fmt.Sprintf("+%d", numbers[v.Merged])
			}
			if v.Here {
				text += " here"
			}
			list = append(list, text)
		}
		return list
	}
	if got := read(); !slices.Equal(got, []string{"3<1", "2<1 here", "1<0"}) {
		t.Errorf("got %q", got)
	}
	eventually(t, "it can choose", func() bool { return strings.Count(edits(t, a.index()), "@") == 2 })
	a.expectSettled("report.txt", Mine, "")
	expectAgreed(t, server, map[string]string{"report.txt": "a", "other": "same"}, all...)
	if got := read(); !slices.Equal(got, []string{"4<2+3 here", "3<1", "2<1", "1<0"}) {
		t.Errorf("after a choice: got %q", got)
	}
}

func TestOpen(t *testing.T) {
	t.Parallel()
	large := string(randomBytes(4, 20<<20))
	same := strings.Repeat("0", 5<<20)
	server, a, _ := twoComputers(t, map[string]string{"d/report.txt": "one", "large": large, "same": same, "empty": "", "gone": "it was here"})
	folder := filepath.Join(t.TempDir(), "opened")
	if err := os.MkdirAll(filepath.Join(folder, "from before"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.group.OpenIn(folder); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(folder); err == nil {
		t.Error("what was opened before is still there")
	}
	a.write("d/report.txt", "two")
	a.remove("gone")
	eventually(t, "they're sent", func() bool {
		got := server.contents()
		_, there := got["gone"]
		return got["d/report.txt"] == "two" && !there
	})
	open := func(ctx context.Context, name string, number int) (string, error) {
		return a.group.Open(ctx, filepath.Join(a.folder.Path, name), number)
	}
	expect := func(name string, number int, called, content string) (file string) {
		t.Helper()
		file, err := open(t.Context(), name, number)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := os.ReadFile(file)
		if err != nil || string(got) != content || filepath.Base(file) != called || !strings.HasPrefix(file, folder+"/") {
			t.Errorf("%s: got %d bytes in %s, %v", name, len(got), file, err)
		}
		if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o400 {
			t.Errorf("%s: got %v, %v", name, info.Mode(), err)
		}
		return file
	}
	first := expect("d/report.txt", 1, "report (version 1).txt", "one")
	expect("d/report.txt", 2, "report (version 2).txt", "two")
	expect("large", 1, "large (version 1)", large)
	expect("same", 1, "same (version 1)", same)
	expect("empty", 1, "empty (version 1)", "")
	expect("gone", 1, "gone (version 1)", "it was here")
	if a.disk()["d/report.txt"] != "two" {
		t.Error("the file here changed")
	}
	asked, _ := server.fetches()
	if again := expect("d/report.txt", 1, "report (version 1).txt", "one"); again != first {
		t.Errorf("it's another file: %s", again)
	}
	if now, _ := server.fetches(); now != asked {
		t.Errorf("%d chunks were fetched again", now-asked)
	}

	leftovers := func() (names []string) {
		filepath.WalkDir(folder, func(p string, _ os.DirEntry, _ error) error {
			if strings.HasPrefix(filepath.Base(p), unopened) {
				names = append(names, p)
			}
			return nil
		})
		return names
	}
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	a.group.freeSpace = func(*os.File) (int64, error) { return keepFree + 19<<20, nil }
	if _, err := open(t.Context(), "large", 1); err != ErrNoSpace {
		t.Errorf("too full: got %v", err)
	}
	a.group.freeSpace = free
	ctx, stop := context.WithCancel(t.Context())
	var fetched atomic.Int64
	server.onFetch(func(ctx context.Context, _ int) error {
		if fetched.Add(1) == 5 {
			stop()
		}
		return ctx.Err()
	})
	if _, err := open(ctx, "large", 1); !errors.Is(err, context.Canceled) {
		t.Errorf("stopped: got %v", err)
	}
	server.onFetch(func(context.Context, int) error { return errOffline })
	if _, err := open(t.Context(), "large", 1); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("offline: got %v", err)
	}
	server.onFetch(func(context.Context, int) error { return nil })
	server.damageAll()
	if _, err := open(t.Context(), "large", 1); !errors.Is(err, ErrDamaged) {
		t.Errorf("damaged: got %v", err)
	}
	if left := leftovers(); len(left) > 0 {
		t.Errorf("there's still %q", left)
	}
	for name, want := range map[string]error{"d/report.txt": ErrNoVersion, "nothing": ErrNoFile} {
		if _, err := open(t.Context(), name, 9); !errors.Is(err, want) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestOpenedForADay(t *testing.T) {
	g, folder := &Group{}, t.TempDir()
	g.opened = folder
	for name, age := range map[string]time.Duration{"old": 25 * time.Hour, "new": 23 * time.Hour} {
		dir := filepath.Join(folder, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o400); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dir, time.Time{}, time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	g.forgetOpened(time.Now())
	if left, err := os.ReadDir(folder); err != nil || len(left) != 1 || left[0].Name() != "new" {
		t.Errorf("got %v, %v", left, err)
	}
}

func TestVersionName(t *testing.T) {
	for name, want := range map[string]string{
		"plan.txt": "plan (version 7).txt", "plan": "plan (version 7)", ".env": ".env (version 7)", "a.tar.gz": "a.tar (version 7).gz",
	} {
		if got := versionName(name, 7); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if got := versionName(strings.Repeat("é", 125)+".jpg", 7); len(got) > 255 || !strings.HasSuffix(got, "é (version 7).jpg") {
		t.Errorf("got %q", got)
	}
}

func TestLabel(t *testing.T) {
	t.Parallel()
	server, a, _ := twoComputers(t, map[string]string{"a": "one"})
	a.write("a", "two")
	eventually(t, "it's sent", func() bool { return server.contents()["a"] == "two" })
	label := func(number int, title, tag *string) error {
		return a.group.Label(t.Context(), filepath.Join(a.folder.Path, "a"), number, title, tag)
	}
	text := func(s string) *string { return &s }
	for _, test := range []struct {
		title, tag *string
		want       string
	}{{text("Final"), nil, "Final|"}, {nil, text("sent"), "Final|sent"}, {text(""), nil, "|sent"}} {
		if err := label(1, test.title, test.tag); err != nil {
			t.Fatal(err)
		}
		var got []string
		if err := a.group.History(t.Context(), filepath.Join(a.folder.Path, "a"), func(versions []FileVersion) error {
			for _, v := range versions {
				got = append(got, v.Title+"|"+v.Tag)
			}
			return nil
		}); err != nil || !slices.Equal(got, []string{"|", test.want}) {
			t.Errorf("got %q, %v, want %q", got, err, test.want)
		}
	}
	if err := label(1, text(strings.Repeat("a", 101)), nil); err != ErrBadLabel {
		t.Errorf("too long: got %v", err)
	}
	if err := label(3, text("x"), nil); err != ErrNoVersion {
		t.Errorf("no such version: got %v", err)
	}
}
