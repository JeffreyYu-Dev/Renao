package syncengine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"golang.org/x/sys/unix"
)

// errCrash is what a step panics with when a test wants the daemon to be gone right there.
var errCrash = errors.New("crash")

// placing is a folder in which a test puts, moves and deletes files as downloads do.
type placing struct {
	*placer
	t       *testing.T
	db      *sql.DB
	changes int64
}

func newPlacing(t *testing.T, db *sql.DB, folder Folder) *placing {
	t.Helper()
	times := fast
	times.quiet = 0
	return &placing{placer: &placer{newEngine(db, folder, times, func(State) {})}, t: t, db: db, changes: 100}
}

// restart is the daemon after a crash.
func (p *placing) restart() *placing {
	next := newPlacing(p.t, p.db, p.folder)
	next.changes, next.swapFiles = p.changes, p.swapFiles
	return next
}

// see looks at everything, which first brings what was interrupted to an end.
func (p *placing) see() {
	p.t.Helper()
	if _, err := p.look(p.t.Context(), nil, true); err != nil {
		p.t.Fatal(err)
	}
}

// agree lets the server have all files that are here, each as its own file there.
func (p *placing) agree() {
	p.t.Helper()
	p.see()
	rows, err := p.index.rows(p.t.Context(), `change <> 'none'`)
	if err != nil {
		p.t.Fatal(err)
	}
	for _, r := range rows {
		content, err := os.ReadFile(filepath.Join(p.folder.Path, r.Path))
		if err != nil {
			p.t.Fatal(err)
		}
		r.Change, r.MovedFrom, r.ServerExecutable, r.ContentID = None, "", r.Stat.Executable, testKeys(p.t).Name(content)
		if r.ServerFile == "" {
			r.ServerFile = uuid.New().String()
		}
		r.ServerVersion = uuid.New().String()
		if err := p.index.setRow(p.t.Context(), p.db, r); err != nil {
			p.t.Fatal(err)
		}
	}
}

// news lets the folder hear that a file is at path now, with content, unless it's nil. file is
// its id, or empty for a new one.
func (p *placing) news(file, path string, content []byte, change func(r *Remote)) incoming {
	p.t.Helper()
	p.changes++
	r := Remote{Change: p.changes, FileID: file, VersionID: uuid.New().String(), Path: path, ModifiedNS: 1_700_000_000_000_000_000 + p.changes*20_000_000}
	if file == "" {
		r.FileID = uuid.New().String()
	}
	if mine, err := p.index.first(p.t.Context(), p.db, isOnServer, r.FileID); err != nil {
		p.t.Fatal(err)
	} else if mine != nil && content == nil {
		r.VersionID, r.ContentID, r.Executable, r.Size = mine.ServerVersion, mine.ContentID, mine.ServerExecutable, mine.Stat.Size
	}
	if content != nil {
		r.Size, r.ContentID = int64(len(content)), testKeys(p.t).Name(content)
	}
	if change != nil {
		change(&r)
	}
	if err := p.index.hear(p.t.Context(), []Remote{r}, nil); err != nil {
		p.t.Fatal(err)
	}
	return p.known(r.FileID)
}

// known returns the news about a file.
func (p *placing) known(file string) incoming {
	p.t.Helper()
	list, err := p.index.incoming(p.t.Context(), p.db, `server_file = ?`, file)
	if err != nil || len(list) != 1 {
		p.t.Fatalf("got %+v, %v", list, err)
	}
	return list[0]
}

// download does what a download does: the new version is in .renao/incoming, ready to be put.
func (p *placing) download(in incoming, content []byte) finished {
	p.t.Helper()
	mine, err := p.index.first(p.t.Context(), p.db, isOnServer, in.FileID)
	if err != nil {
		p.t.Fatal(err)
	}
	dir := filepath.Join(p.folder.Path, hidden, "incoming")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		p.t.Fatal(err)
	}
	name := filepath.Join(dir, in.VersionID)
	if err := os.WriteFile(name, content, 0o600); err != nil {
		p.t.Fatal(err)
	}
	file, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		p.t.Fatal(err)
	}
	defer file.Close()
	if mine != nil && mine.Change != Deleted {
		if old, err := os.Open(filepath.Join(p.folder.Path, mine.Path)); err == nil {
			defer old.Close()
			if err := keepAttributes(old, file); err != nil {
				p.t.Fatal(err)
			}
		}
	}
	info, err := file.Stat()
	if err != nil {
		p.t.Fatal(err)
	}
	mode := info.Mode().Perm() &^ 0o111
	if in.Executable {
		mode |= 0o100
	}
	if err := errors.Join(file.Chmod(mode), os.Chtimes(name, time.Time{}, time.Unix(0, in.ModifiedNS))); err != nil {
		p.t.Fatal(err)
	}
	if info, err = os.Lstat(name); err != nil {
		p.t.Fatal(err)
	}
	return finished{in: in, mine: mine, stat: statOf(info)}
}

// crashes runs do, and says whether it was stopped at the nth time that step came.
func (p *placing) crashes(step string, nth int, do func() error) (stopped bool) {
	p.t.Helper()
	p.step = func(name string) {
		if name == step {
			if nth--; nth == 0 {
				panic(errCrash)
			}
		}
	}
	defer func() {
		p.step = func(string) {}
		if e := recover(); e == errCrash {
			stopped = true
		} else if e != nil {
			panic(e)
		}
	}()
	if err := do(); err != nil {
		p.t.Fatal(err)
	}
	return false
}

// expectDone checks that the folder has these files and nothing is under way, and that a look
// finds nothing that somebody would have to send.
func (p *placing) expectDone(want map[string]string, sends ...string) {
	p.t.Helper()
	p.see()
	if got := p.disk(); !maps.Equal(got, want) {
		p.t.Errorf("the folder has %q, want %q", got, want)
	}
	p.expectSends(sends...)
	p.expectClean()
}

// disk is what's in the folder. macOS puts a ._ file beside each one on drives that can't keep
// tags, and those are left out.
func (p *placing) disk() map[string]string {
	p.t.Helper()
	files := disk(p.t, p.folder.Path)
	maps.DeleteFunc(files, func(name, _ string) bool { return isDouble(name) })
	return files
}

func isDouble(name string) bool { return strings.HasPrefix(filepath.Base(name), "._") }

func (p *placing) expectSends(want ...string) {
	p.t.Helper()
	rows, err := p.index.rows(p.t.Context(), `change <> 'none' ORDER BY dir, name`)
	if err != nil {
		p.t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		if !isDouble(r.Path) {
			got = append(got, string(r.Change)+" "+r.Path)
		}
	}
	if !slices.Equal(got, want) {
		p.t.Errorf("it would send %q, want %q", got, want)
	}
}

func (p *placing) expectClean() {
	p.t.Helper()
	if left, err := p.index.incoming(p.t.Context(), p.db, `doing <> ''`); err != nil || len(left) > 0 {
		p.t.Errorf("it's still doing %+v, %v", left, err)
	}
	names, err := os.ReadDir(filepath.Join(p.folder.Path, hidden, "incoming"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		p.t.Error(err)
	}
	for _, name := range names {
		if !isDouble(name.Name()) {
			p.t.Errorf("%s is left in .renao/incoming", name.Name())
		}
	}
}

func (p *placing) read(path string) string {
	p.t.Helper()
	content, err := os.ReadFile(filepath.Join(p.folder.Path, path))
	if err != nil {
		p.t.Fatal(err)
	}
	return string(content)
}

func TestPut(t *testing.T) {
	t.Parallel()
	db := newDatabase(t)
	testPut(t, newPlacing(t, db, newFolder(t, db)))
}

func testPut(t *testing.T, p *placing) {
	writeBytes(t, p.folder, "old", []byte("before"))
	writeBytes(t, p.folder, "script", []byte("before"))
	if err := errors.Join(os.Chmod(filepath.Join(p.folder.Path, "old"), 0o640), unix.Setxattr(filepath.Join(p.folder.Path, "old"), "user.tag", []byte("red"), 0)); err != nil {
		t.Fatal(err)
	}
	p.agree()
	want := map[string]string{"old": "after", "script": "before", "new/in/folders/file": "new", "empty": ""}
	files := []finished{
		p.download(p.news(rowAt(t, p.index, "old").ServerFile, "old", []byte("after"), nil), []byte("after")),
		p.download(p.news(rowAt(t, p.index, "script").ServerFile, "script", []byte("before"), func(r *Remote) { r.Executable = true }), []byte("before")),
		p.download(p.news("", "new/in/folders/file", []byte("new"), nil), []byte("new")),
		p.download(p.news("", "empty", []byte{}, nil), nil),
	}
	for i := range 100 {
		name := fmt.Sprint("many/", i)
		want[name] = name
		files = append(files, p.download(p.news("", name, []byte(name), nil), []byte(name)))
	}
	if err := p.put(t.Context(), files); err != nil {
		t.Fatal(err)
	}
	if left := arrivals(t, p.index); len(left) > 0 {
		t.Errorf("still to do: %+v", left)
	}
	p.expectDone(want)
	for path, mode := range map[string]fs.FileMode{"old": 0o640, "script": 0o700} {
		info, err := os.Stat(filepath.Join(p.folder.Path, path))
		if err != nil || info.Mode().Perm() != mode && !p.loose {
			t.Errorf("%s is %v, %v, want %v", path, info.Mode(), err, mode)
		}
	}
	tag := make([]byte, 10)
	if n, err := unix.Getxattr(filepath.Join(p.folder.Path, "old"), "user.tag", tag); err != nil || string(tag[:n]) != "red" {
		t.Errorf("the tag is %q, %v", tag[:n], err)
	}
	for _, f := range files {
		mine, err := p.index.first(t.Context(), p.db, isOnServer, f.in.FileID)
		if err != nil || mine == nil || mine.Change != None || mine.ServerVersion != f.in.VersionID || mine.ContentID != f.in.ContentID ||
			mine.ServerExecutable != f.in.Executable || mine.Stat.ModifiedNS != f.in.ModifiedNS {
			t.Errorf("the row is %+v, %v, want what %+v says", mine, err, f.in)
		}
	}
}

// A newer version may be known by the time that this one is put in place.
func TestPutBeforeNewer(t *testing.T) {
	for _, crash := range []string{"", "swapped", "saved"} {
		t.Run(crash, func(t *testing.T) {
			db := newDatabase(t)
			p := newPlacing(t, db, newFolder(t, db))
			writeBytes(t, p.folder, "a", []byte("one"))
			p.agree()
			file := rowAt(t, p.index, "a").ServerFile
			two := p.download(p.news(file, "a", []byte("two"), nil), []byte("two"))
			three := p.news(file, "a", []byte("three"), nil)
			put := func() error { return p.put(t.Context(), []finished{two}) }
			if crash == "" {
				if err := put(); err != nil {
					t.Fatal(err)
				}
			} else if !p.crashes(crash, 1, put) {
				t.Fatal("it didn't crash")
			}
			p = p.restart()
			p.expectDone(map[string]string{"a": "two"})
			if mine := rowAt(t, p.index, "a"); mine.ServerVersion != two.in.VersionID || mine.ContentID != two.in.ContentID {
				t.Errorf("the row says %+v, want version two", mine)
			}
			if in := p.known(file); in.VersionID != three.VersionID || in.Doing != "" || in.Waiting != "" {
				t.Errorf("the news is %+v, want version three", in)
			}
		})
	}
}

// contentsOf returns what's in the folder, without the names.
func contentsOf(files map[string]string) []string { return slices.Sorted(maps.Values(files)) }

// Whenever somebody saves the file, what they saved is in the folder afterwards.
func TestSavedMeanwhile(t *testing.T) {
	inPlace := func(t *testing.T, name string) {
		if err := os.WriteFile(name, []byte("saved meanwhile"), 0o600); err != nil {
			t.Error(err)
		}
	}
	replaced := func(t *testing.T, name string) {
		if err := errors.Join(os.WriteFile(name+".tmp", []byte("saved meanwhile"), 0o600), os.Rename(name+".tmp", name)); err != nil {
			t.Error(err)
		}
	}
	for how, save := range map[string]func(t *testing.T, name string){"in place": inPlace, "replaced": replaced, "still open": nil} {
		for _, step := range []string{"start", "compared", "noted", "swapped", "checked", "saved", "gave back"} {
			for _, crash := range []bool{false, true} {
				t.Run(fmt.Sprint(how, " ", step, " ", crash), func(t *testing.T) {
					t.Parallel()
					save := save
					db := newDatabase(t)
					p := newPlacing(t, db, newFolder(t, db))
					writeBytes(t, p.folder, "d.txt", []byte("before"))
					p.agree()
					name := filepath.Join(p.folder.Path, "d.txt")
					f := p.download(p.news(rowAt(t, p.index, "d.txt").ServerFile, "d.txt", []byte("downloaded"), nil), []byte("downloaded"))
					if save == nil { // a program keeps the old file open, and writes to that
						open, err := os.OpenFile(name, os.O_RDWR, 0)
						if err != nil {
							t.Fatal(err)
						}
						defer open.Close()
						save = func(t *testing.T, _ string) {
							if _, err := open.WriteAt([]byte("saved meanwhile"), 0); err != nil {
								t.Error(err)
							}
						}
					}
					put := func() error { return p.put(t.Context(), []finished{f}) }
					saved := 0
					p.step = func(at string) {
						if step == "gave back" && at == "noted" { // or it wouldn't have to
							if err := os.WriteFile(name, []byte("saved early"), 0o600); err != nil {
								t.Error(err)
							}
						}
						if at == step {
							saved++
							save(t, name)
							if crash {
								panic(errCrash)
							}
						}
					}
					if step == "start" {
						saved++
						save(t, name)
					}
					func() {
						defer func() {
							if e := recover(); e != nil && e != errCrash {
								panic(e)
							}
						}()
						if err := put(); err != nil {
							t.Fatal(err)
						}
					}()
					if saved != 1 {
						t.Fatalf("saved %d times", saved)
					}
					p.step = func(string) {}
					if crash {
						p = p.restart()
					}
					p.see()
					got := disk(t, p.folder.Path)
					if !slices.Contains(contentsOf(got), "saved meanwhile") {
						t.Errorf("it's lost: %q", got)
					}
					if step == "swapped" && how == "still open" && got["d.txt"] != "saved meanwhile" {
						t.Errorf("it isn't back in its place: %q", got)
					}
					if step == "gave back" && how == "replaced" && !slices.Contains(contentsOf(got), "saved early") && len(got) > 1 {
						t.Errorf("the first one is lost: %q", got)
					}
					p.see()
					if n := len(changes(t, p.index)); n == 0 {
						t.Error("nobody would send it")
					}
					mine, err := p.index.first(t.Context(), db, isOnServer, f.in.FileID)
					if err != nil || mine == nil {
						t.Fatalf("the row is gone, %v", err)
					}
					if mine.Change == None && got[mine.Path] != "downloaded" {
						t.Errorf("the row says that nothing changed, but it's %q", got[mine.Path])
					}
				})
			}
		}
	}
}

// If both were edited in the same instant, the older one is kept beside the other.
func TestTwoEdits(t *testing.T) {
	db := newDatabase(t)
	p := newPlacing(t, db, newFolder(t, db))
	writeBytes(t, p.folder, "report.docx", []byte("before"))
	p.agree()
	f := p.download(p.news(rowAt(t, p.index, "report.docx").ServerFile, "report.docx", []byte("downloaded"), nil), []byte("downloaded"))
	open, err := os.OpenFile(filepath.Join(p.folder.Path, "report.docx"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()
	p.step = func(at string) {
		if at == "swapped" {
			open.WriteAt([]byte("an edit of the old one"), 0)
			writeBytes(t, p.folder, "report.docx", []byte("an edit of the new one"))
		}
	}
	if err := p.put(t.Context(), []finished{f}); err != nil {
		t.Fatal(err)
	}
	p.see()
	got := disk(t, p.folder.Path)
	if !slices.Equal(contentsOf(got), []string{"an edit of the new one", "an edit of the old one"}) {
		t.Errorf("got %q", got)
	}
	for name := range got {
		if name != "report.docx" && !(strings.HasPrefix(name, "report (kept 20") && strings.HasSuffix(name, ").docx")) {
			t.Errorf("one is called %q", name)
		}
	}
	p.expectClean()
}

// Somebody saved the old file in the last instant, and now its folder is closed. The edit goes
// where there's room for it, or waits in .renao/incoming until there is.
func TestCantGiveBack(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write everywhere")
	}
	for _, all := range []bool{false, true} {
		t.Run(fmt.Sprint("the top is closed too: ", all), func(t *testing.T) {
			db := newDatabase(t)
			p := newPlacing(t, db, newFolder(t, db))
			if err := os.Mkdir(filepath.Join(p.folder.Path, "d"), 0o700); err != nil {
				t.Fatal(err)
			}
			writeBytes(t, p.folder, "d/file", []byte("before"))
			p.agree()
			f := p.download(p.news(rowAt(t, p.index, "d/file").ServerFile, "d/file", []byte("downloaded"), nil), []byte("downloaded"))
			open, err := os.OpenFile(filepath.Join(p.folder.Path, "d/file"), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer open.Close()
			chmod := func(mode os.FileMode) {
				err := os.Chmod(filepath.Join(p.folder.Path, "d"), mode)
				if all {
					err = errors.Join(err, os.Chmod(p.folder.Path, mode))
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { chmod(0o700) })
			p.step = func(at string) {
				if at == "swapped" {
					if _, err := open.WriteAt([]byte("my own edit"), 0); err != nil {
						t.Error(err)
					}
					chmod(0o500)
				}
			}
			if err := p.put(t.Context(), []finished{f}); (err != nil) != all {
				t.Errorf("got %v", err)
			}
			p.step = func(string) {}
			if all {
				if _, err := p.look(t.Context(), nil, true); err == nil {
					t.Error("it looks for changes while an edit isn't back")
				}
			}
			chmod(0o700)
			p = p.restart()
			p.see()
			if got := disk(t, p.folder.Path); !slices.Contains(contentsOf(got), "my own edit") {
				t.Errorf("it's lost: %q", got)
			}
			if left, err := p.index.incoming(t.Context(), db, selectDoing); err != nil || len(left) > 0 {
				t.Errorf("it's still doing %+v, %v", left, err)
			}
		})
	}
}

func TestKeptName(t *testing.T) {
	at := time.Date(2026, 12, 31, 14, 5, 59, 0, time.Local)
	for _, test := range []struct {
		name string
		nth  int
		want string
	}{
		{"report.docx", 1, "report (kept 2026-12-31 14.05).docx"},
		{"report.docx", 2, "report (kept 2026-12-31 14.05) 2.docx"},
		{"none", 1, "none (kept 2026-12-31 14.05)"},
		{".hidden", 1, ".hidden (kept 2026-12-31 14.05)"},
		{strings.Repeat("é", 120) + ".docx", 1, strings.Repeat("é", 113) + " (kept 2026-12-31 14.05).docx"},
	} {
		if got := keptName(test.name, at, test.nth); got != test.want || len(got) > 255 {
			t.Errorf("got %q, want %q", got, test.want)
		}
	}
}

// After a crash at any moment there's no half file, and nothing is sent that nobody changed.
func TestCrash(t *testing.T) {
	t.Parallel()
	testCrash(t, func(t *testing.T) *placing {
		db := newDatabase(t)
		return newPlacing(t, db, newFolder(t, db))
	})
}

func testCrash(t *testing.T, start func(t *testing.T) *placing) {
	type todo struct {
		do   func(p *placing) error
		want map[string]string
	}
	for what, prepare := range map[string]func(p *placing) todo{
		"put": func(p *placing) todo {
			a := p.download(p.news(rowAt(p.t, p.index, "a").ServerFile, "a", []byte("a2"), nil), []byte("a2"))
			n := p.download(p.news("", "x/new", []byte("new"), nil), []byte("new"))
			return todo{func(p *placing) error {
				var files []finished
				for _, f := range []finished{a, n} {
					if slices.ContainsFunc(arrivals(p.t, p.index), func(in incoming) bool { return in.FileID == f.in.FileID }) {
						files = append(files, f)
					}
				}
				return p.put(p.t.Context(), files)
			}, map[string]string{"a": "a2", "b": "b", "d/c": "c", "x/new": "new"}}
		},
		"move": func(p *placing) todo {
			c := rowAt(p.t, p.index, "d/c")
			in := p.news(c.ServerFile, "e/f/c", nil, nil)
			return todo{func(p *placing) error {
				return p.move(p.t.Context(), []moving{{p.known(in.FileID), rowAt(p.t, p.index, "d/c")}})
			}, map[string]string{"a": "a", "b": "b", "e/f/c": "c"}}
		},
		"swap": func(p *placing) todo {
			a, b := rowAt(p.t, p.index, "a"), rowAt(p.t, p.index, "b")
			p.news(a.ServerFile, "b", nil, nil)
			p.news(b.ServerFile, "a", nil, nil)
			return todo{func(p *placing) error {
				return p.move(p.t.Context(), []moving{{p.known(a.ServerFile), a}, {p.known(b.ServerFile), b}})
			}, map[string]string{"a": "b", "b": "a", "d/c": "c"}}
		},
		"circle": func(p *placing) todo {
			a, b, c := rowAt(p.t, p.index, "a"), rowAt(p.t, p.index, "b"), rowAt(p.t, p.index, "d/c")
			p.news(a.ServerFile, "b", nil, nil)
			p.news(b.ServerFile, "d/c", nil, nil)
			p.news(c.ServerFile, "a", nil, nil)
			return todo{func(p *placing) error {
				var moves []moving
				for _, file := range []string{a.ServerFile, b.ServerFile, c.ServerFile} {
					mine, err := p.index.first(p.t.Context(), p.db, isOnServer, file)
					if err != nil {
						return err
					}
					if in, _ := p.index.incoming(p.t.Context(), p.db, `server_file = ?`, file); len(in) > 0 && in[0].Path != mine.Path {
						moves = append(moves, moving{in[0], *mine})
					}
				}
				return p.move(p.t.Context(), moves)
			}, map[string]string{"a": "c", "b": "a", "d/c": "b"}}
		},
		"into a folder of its own name": func(p *placing) todo {
			a := rowAt(p.t, p.index, "a")
			p.news(a.ServerFile, "a/a", nil, nil)
			return todo{func(p *placing) error {
				return p.move(p.t.Context(), []moving{{p.known(a.ServerFile), rowAt(p.t, p.index, "a")}})
			}, map[string]string{"a/a": "a", "b": "b", "d/c": "c"}}
		},
		"remove": func(p *placing) todo {
			c := rowAt(p.t, p.index, "d/c")
			p.news(c.ServerFile, "d/c", nil, func(r *Remote) { r.Deleted = true })
			return todo{func(p *placing) error {
				return p.remove(p.t.Context(), []removing{{p.known(c.ServerFile), rowAt(p.t, p.index, "d/c")}})
			}, map[string]string{"a": "a", "b": "b"}}
		},
	} {
		before := map[string]string{"a": "a", "b": "b", "d/c": "c"}
		for _, step := range []string{"", "compared", "noted", "aside", "swapped", "checked", "saved", "removed", "emptied"} {
			for nth := 1; nth <= 3; nth++ {
				t.Run(fmt.Sprint(what, " ", step, " ", nth), func(t *testing.T) {
					t.Parallel()
					p := start(t)
					if err := os.Mkdir(filepath.Join(p.folder.Path, "d"), 0o700); err != nil {
						t.Fatal(err)
					}
					for name, content := range before {
						writeBytes(t, p.folder, name, []byte(content))
						// As if they came from an archive: nothing tells them apart but their contents.
						if err := os.Chtimes(filepath.Join(p.folder.Path, name), time.Time{}, time.Unix(1_700_000_000, 0)); err != nil {
							t.Fatal(err)
						}
					}
					p.agree()
					todo := prepare(p)
					if crashed := p.crashes(step, nth, func() error { return todo.do(p) }); !crashed {
						p.expectDone(todo.want)
						if left := arrivals(t, p.index); len(left) > 0 {
							t.Errorf("still to do: %+v", left)
						}
						return
					}
					for name, content := range p.disk() {
						if content != before[name] && content != todo.want[name] && what != "circle" {
							t.Errorf("after the crash, %s has %q", name, content)
						}
					}
					p = p.restart()
					p.see()
					// No matter how far it came, nobody has to send anything, but for a move that the server
					// has already.
					rows, err := p.index.rows(t.Context(), `change <> 'none'`)
					if err != nil {
						t.Fatal(err)
					}
					for _, r := range rows {
						if isDouble(r.Path) {
							continue
						}
						if r.Change != Moved || p.known(r.ServerFile).Path != r.Path {
							t.Errorf("it would send %+v", r)
						}
					}
					p.settleNews()
					if left := arrivals(t, p.index); len(left) > 0 {
						// Doing it again comes to the end.
						if err := todo.do(p); err != nil {
							t.Fatal(err)
						}
						p.settleNews()
					}
					p.expectDone(todo.want)
					if left := arrivals(t, p.index); len(left) > 0 {
						t.Errorf("still to do: %+v", left)
					}
				})
			}
		}
	}
}

// settleNews does what only changes rows, as a receiver would.
func (p *placing) settleNews() {
	p.t.Helper()
	for _, in := range arrivals(p.t, p.index) {
		mine, err := p.index.first(p.t.Context(), p.db, isOnServer, in.FileID)
		if err != nil {
			p.t.Fatal(err)
		}
		do, next, _ := decide(in, mine, nil)
		if do == toRelabel && next.ID != 0 {
			err = p.index.setRow(p.t.Context(), p.db, next)
		} else if do == toRelabel {
			err = p.index.removeRow(p.t.Context(), p.db, mine.ID)
		}
		if do == toForget || do == toRelabel {
			_, more := p.db.Exec(`DELETE FROM incoming WHERE id = ?`, in.ID)
			err = errors.Join(err, more)
		}
		if err != nil {
			p.t.Fatal(err)
		}
	}
}

func TestBadPaths(t *testing.T) {
	db := newDatabase(t)
	p := newPlacing(t, db, newFolder(t, db))
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(p.folder.Path, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, to := range map[string]string{"out": outside, "in": "real", "file": filepath.Join(outside, "x")} {
		if err := os.Symlink(to, filepath.Join(p.folder.Path, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeBytes(t, p.folder, "mine", []byte("mine"))
	p.agree()
	before := everything(t, p.folder.Path)
	for path, want := range map[string]Reason{
		"/a": Unwritable, "../a": Unwritable, "a/../../b": Unwritable, "a//b": Unwritable, "": Unwritable, ".": Unwritable, "a/": Unwritable,
		".renao/id": Unwritable, ".renao": Unwritable, ".RENAO/id": Unwritable, "a/.renao/b": Unwritable, "a\x00b": Unwritable, "a/\xff": Unwritable,
		strings.Repeat("n", 256): Unwritable,
		"out/a":                  NameTaken, "in/a": NameTaken, "file": NameTaken, "mine/a": NameTaken, "mine": NameTaken, "real": NameTaken,
	} {
		in := p.news("", "placeholder", []byte("bad"), nil)
		in.Path = path
		f := p.download(in, []byte("bad"))
		if err := p.put(t.Context(), []finished{f}); err != nil {
			t.Errorf("%q: %v", path, err)
		}
		if got := p.known(in.FileID); got.Waiting != want || got.RetryAt == 0 || got.Doing != "" {
			t.Errorf("%q waits as %q until %d, want %q", path, got.Waiting, got.RetryAt, want)
		}
		if err := os.Remove(filepath.Join(p.folder.Path, hidden, "incoming", in.VersionID)); err != nil {
			t.Error(err)
		}
		if got := everything(t, p.folder.Path); !slices.Equal(got, before) {
			t.Fatalf("%q: the folder has %q, want %q", path, got, before)
		}
		if got := everything(t, outside); len(got) != 0 {
			t.Fatalf("%q: outside there's %q", path, got)
		}
	}
}

// everything returns the names of all there is in dir, but for downloads.
func everything(t *testing.T, dir string) (names []string) {
	t.Helper()
	err := fs.WalkDir(os.DirFS(dir), ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && p == hidden+"/incoming" {
			return fs.SkipDir
		}
		if p != "." {
			names = append(names, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// When a drive is unplugged, an empty folder can be left in its place.
func TestUnpluggedWhilePutting(t *testing.T) {
	for _, step := range []string{"start", "compared", "noted", "swapped", "checked", "saved"} {
		t.Run(step, func(t *testing.T) {
			db := newDatabase(t)
			p := newPlacing(t, db, newFolder(t, db))
			writeBytes(t, p.folder, "a", []byte("a"))
			writeBytes(t, p.folder, "gone", []byte("gone"))
			p.agree()
			files := []finished{
				p.download(p.news(rowAt(t, p.index, "a").ServerFile, "a", []byte("a2"), nil), []byte("a2")),
				p.download(p.news("", "x/new", []byte("new"), nil), []byte("new")),
			}
			away := p.folder.Path + " away"
			unplug := func(at string) {
				if _, err := os.Stat(away); at == step && err != nil {
					if err := errors.Join(os.Rename(p.folder.Path, away), os.Mkdir(p.folder.Path, 0o700)); err != nil {
						t.Fatal(err)
					}
				}
			}
			p.step = unplug
			unplug("start")
			if err := p.put(t.Context(), files); err != nil && !errors.Is(err, errAway) {
				t.Error(err)
			}
			p.step = func(string) {}
			if got := everything(t, p.folder.Path); len(got) != 0 {
				t.Errorf("the empty folder has %q", got)
			}
			if _, err := p.look(t.Context(), nil, true); !errors.Is(err, errAway) {
				t.Errorf("the look says %v", err)
			}
			if err := errors.Join(os.Remove(p.folder.Path), os.Rename(away, p.folder.Path)); err != nil {
				t.Fatal(err)
			}
			p = p.restart()
			p.see()
			expectChanges(t, p.index)
			if got := disk(t, p.folder.Path); got["gone"] != "gone" || got["a"] != "a" && got["a"] != "a2" {
				t.Errorf("the folder has %q", got)
			}
		})
	}
}

func TestRemove(t *testing.T) {
	db := newDatabase(t)
	p := newPlacing(t, db, newFolder(t, db))
	write(t, p.folder.Path, "one/two/three", "keep/this", "keep/that", "edited", "top")
	p.agree()
	if err := os.WriteFile(filepath.Join(p.folder.Path, "edited"), []byte("since"), 0o600); err != nil {
		t.Fatal(err)
	}
	var files []removing
	for _, path := range []string{"one/two/three", "keep/this", "edited", "top"} {
		mine := rowAt(t, p.index, path)
		files = append(files, removing{p.news(mine.ServerFile, path, nil, func(r *Remote) { r.Deleted = true }), mine})
	}
	if err := p.remove(t.Context(), files); err != nil {
		t.Fatal(err)
	}
	if got := everything(t, p.folder.Path); !slices.Equal(got, []string{hidden, hidden + "/id", "edited", "keep", "keep/that"}) {
		t.Errorf("the folder has %q", got)
	}
	if left := arrivals(t, p.index); len(left) != 1 || left[0].Path != "edited" || left[0].Waiting != Queued || left[0].RetryAt == 0 {
		t.Errorf("still to do: %+v", left)
	}
	p.see()
	expectChanges(t, p.index, "edited edited")
	p.expectClean()
}

// An editor may save the file in the instant in which it's deleted.
func TestSavedWhileRemoving(t *testing.T) {
	for _, crash := range []bool{false, true} {
		for _, step := range []string{"compared", "noted", "aside"} {
			t.Run(fmt.Sprint(step, crash), func(t *testing.T) {
				db := newDatabase(t)
				p := newPlacing(t, db, newFolder(t, db))
				writeBytes(t, p.folder, "a", []byte("before"))
				p.agree()
				mine := rowAt(t, p.index, "a")
				in := p.news(mine.ServerFile, "a", nil, func(r *Remote) { r.Deleted = true })
				open, err := os.OpenFile(filepath.Join(p.folder.Path, "a"), os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer open.Close()
				p.step = func(at string) {
					if at == step {
						open.WriteAt([]byte("saved meanwhile"), 0)
						if crash {
							panic(errCrash)
						}
					}
				}
				func() {
					defer func() {
						if e := recover(); e != nil && e != errCrash {
							panic(e)
						}
					}()
					if err := p.remove(t.Context(), []removing{{in, mine}}); err != nil {
						t.Fatal(err)
					}
				}()
				p = p.restart()
				p.expectDone(map[string]string{"a": "saved meanwhile"}, "edited a")
			})
		}
	}
}

func TestMove(t *testing.T) {
	db := newDatabase(t)
	p := newPlacing(t, db, newFolder(t, db))
	write(t, p.folder.Path, "photo.jpg", "old/deep/file", "blocked", "taken", "edited")
	p.agree()
	content := func(path string) string { return p.read(path) }
	want := map[string]string{"Photo.jpg": content("photo.jpg"), "new/file": content("old/deep/file"), "blocked": content("blocked"),
		"taken": content("taken"), "edited": "since"}
	if err := os.WriteFile(filepath.Join(p.folder.Path, "edited"), []byte("since"), 0o600); err != nil {
		t.Fatal(err)
	}
	var moves []moving
	for from, to := range map[string]string{"photo.jpg": "Photo.jpg", "old/deep/file": "new/file", "blocked": "taken", "edited": "elsewhere"} {
		mine := rowAt(t, p.index, from)
		moves = append(moves, moving{p.news(mine.ServerFile, to, nil, nil), mine})
	}
	if err := p.move(t.Context(), moves); err != nil {
		t.Fatal(err)
	}
	if got := disk(t, p.folder.Path); !maps.Equal(got, want) {
		t.Errorf("the folder has %q, want %q", got, want)
	}
	waits := map[string]Reason{}
	for _, in := range arrivals(t, p.index) {
		waits[in.Path] = in.Waiting
	}
	if !maps.Equal(waits, map[string]Reason{"taken": NameTaken, "elsewhere": Queued}) {
		t.Errorf("these wait: %v", waits)
	}
	if _, err := os.Stat(filepath.Join(p.folder.Path, "old")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the empty folder is still there")
	}
	p.see()
	expectChanges(t, p.index, "edited edited")
	p.expectClean()
}

// Some moves have to come before others, whatever order they're in.
func TestMoveIntoPlaces(t *testing.T) {
	db := newDatabase(t)
	p := newPlacing(t, db, newFolder(t, db))
	write(t, p.folder.Path, "a", "b")
	p.agree()
	a, b := rowAt(t, p.index, "a"), rowAt(t, p.index, "b")
	want := map[string]string{"x": p.read("a"), "a/b": p.read("b")}
	if err := p.move(t.Context(), []moving{{p.news(b.ServerFile, "a/b", nil, nil), b}, {p.news(a.ServerFile, "x", nil, nil), a}}); err != nil {
		t.Fatal(err)
	}
	p.expectDone(want)
	if left := arrivals(t, p.index); len(left) > 0 {
		t.Errorf("still to do: %+v", left)
	}
}

// Folders here can have other capitals than on the server.
func TestPutInOtherCapitals(t *testing.T) {
	db := newDatabase(t)
	p := newPlacing(t, db, newFolder(t, db))
	write(t, p.folder.Path, "photos/a")
	if _, err := os.Lstat(filepath.Join(p.folder.Path, "PHOTOS")); err != nil {
		t.Skip("this disk sees a difference")
	}
	p.agree()
	f := p.download(p.news("", "Photos/New", []byte("new"), nil), []byte("new"))
	if err := p.put(t.Context(), []finished{f}); err != nil {
		t.Fatal(err)
	}
	rowAt(t, p.index, "photos/New")
	p.see()
	expectChanges(t, p.index)
}

// Drives that can't swap files have to do without.
func TestWithoutSwap(t *testing.T) {
	noSwap := func(*os.File, *os.File, string, string) error { return errNoSwap }
	start := func(t *testing.T) *placing {
		db := newDatabase(t)
		p := newPlacing(t, db, newFolder(t, db))
		p.swapFiles = noSwap
		return p
	}
	t.Run("put", func(t *testing.T) { testPut(t, start(t)) })
	t.Run("crash", func(t *testing.T) { testCrash(t, start) })
}

func TestRecoverLeavesOthers(t *testing.T) {
	db := newDatabase(t)
	p := newPlacing(t, db, newFolder(t, db))
	in := p.news("", "a", []byte("half"), nil)
	p.download(in, []byte("ha"))
	dir := filepath.Join(p.folder.Path, hidden, "incoming")
	unneeded := uuid.New().String()
	for _, name := range []string{unneeded, unneeded + ".old", "what is this"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p = p.restart()
	p.see()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	names, err := namesIn(root)
	want := []string{in.VersionID, unneeded + ".old", "what is this"}
	slices.Sort(want)
	if err != nil || !slices.Equal(names, want) {
		t.Errorf("%q are left, %v, want %q", names, err, want)
	}
}

func TestPutStops(t *testing.T) {
	db := newDatabase(t)
	p := newPlacing(t, db, newFolder(t, db))
	f := p.download(p.news("", "a", []byte("a"), nil), []byte("a"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.put(ctx, []finished{f}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	p.see()
	if got := disk(t, p.folder.Path); len(got) != 0 {
		t.Errorf("the folder has %q", got)
	}
}

// Another drive can be where this folder was, even with a copy of its files.
func TestAnotherFolderInItsPlace(t *testing.T) {
	db := newDatabase(t)
	p := newPlacing(t, db, newFolder(t, db))
	write(t, p.folder.Path, "a", "b")
	p.agree()
	a, b := rowAt(t, p.index, "a"), rowAt(t, p.index, "b")
	deleted := p.news(a.ServerFile, "a", nil, func(r *Remote) { r.Deleted = true })
	moved := p.news(b.ServerFile, "c", nil, nil)
	if err := os.WriteFile(filepath.Join(p.folder.Path, hidden, "id"), []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.remove(t.Context(), []removing{{deleted, a}}); !errors.Is(err, errAway) {
		t.Errorf("got %v", err)
	}
	if err := p.move(t.Context(), []moving{{moved, b}}); !errors.Is(err, errAway) {
		t.Errorf("got %v", err)
	}
	if got := everything(t, p.folder.Path); !slices.Equal(got, []string{hidden, hidden + "/id", "a", "b"}) {
		t.Errorf("the folder has %q", got)
	}
}

// Somebody may have made a file with that name just now.
func TestPutWhereANewFileIs(t *testing.T) {
	db := newDatabase(t)
	p := newPlacing(t, db, newFolder(t, db))
	in := p.news("", "a", []byte("theirs"), nil)
	writeBytes(t, p.folder, "a", []byte("mine"))
	if err := p.put(t.Context(), []finished{p.download(in, []byte("theirs"))}); err != nil {
		t.Fatal(err)
	}
	if got := p.known(in.FileID); got.Waiting != Queued || got.RetryAt == 0 || got.RetryAt > time.Now().Add(time.Minute).Unix() {
		t.Errorf("it waits as %q until %d, want a look first", got.Waiting, got.RetryAt)
	}
	if paths, _ := p.queue.take(time.Now().Add(time.Hour)); !slices.Equal(paths, []string{"a"}) {
		t.Errorf("it will look at %q", paths)
	}
	if got := p.read("a"); got != "mine" {
		t.Errorf("a has %q", got)
	}
}

// Files in a folder that can't be written to are still uploaded.
func TestLookInReadOnlyFolder(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write everywhere")
	}
	db := newDatabase(t)
	p := newPlacing(t, db, newFolder(t, db))
	write(t, p.folder.Path, "a")
	for _, dir := range []string{filepath.Join(p.folder.Path, hidden), p.folder.Path} {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0o700) })
	}
	p.see()
	expectChanges(t, p.index, "added a")
	in := p.news("", "b", []byte("b"), nil)
	if err := p.put(t.Context(), []finished{{in: in}}); err == nil || errors.Is(err, errAway) {
		t.Errorf("putting says %v", err)
	}
}

// After a crash, a person can do anything before the daemon is back. What was interrupted can't
// always be finished then, but that never keeps the rest of the folder from syncing.
func TestChangedAfterCrash(t *testing.T) {
	for what, do := range map[string]func(p *placing) error{
		"put": func(p *placing) error {
			return p.put(p.t.Context(), []finished{p.download(p.news("", "d/new", []byte("new"), nil), []byte("new"))})
		},
		"replace": func(p *placing) error {
			in := p.news(rowAt(p.t, p.index, "d/c").ServerFile, "d/c", []byte("c2"), nil)
			return p.put(p.t.Context(), []finished{p.download(in, []byte("c2"))})
		},
		"move": func(p *placing) error {
			c := rowAt(p.t, p.index, "d/c")
			return p.move(p.t.Context(), []moving{{p.news(c.ServerFile, "d/e", nil, nil), c}})
		},
		"swap": func(p *placing) error {
			b, c := rowAt(p.t, p.index, "d/b"), rowAt(p.t, p.index, "d/c")
			return p.move(p.t.Context(), []moving{{p.news(b.ServerFile, "d/c", nil, nil), b}, {p.news(c.ServerFile, "d/b", nil, nil), c}})
		},
		"remove": func(p *placing) error {
			c := rowAt(p.t, p.index, "d/c")
			return p.remove(p.t.Context(), []removing{{p.news(c.ServerFile, "d/c", nil, func(r *Remote) { r.Deleted = true }), c}})
		},
	} {
		for _, step := range []string{"noted", "aside", "swapped", "checked", "saved", "removed"} {
			for how, change := range map[string]func(t *testing.T, dir string){
				"a file has its place": func(t *testing.T, dir string) {
					if err := errors.Join(os.RemoveAll(dir), os.WriteFile(dir, []byte("mine"), 0o600)); err != nil {
						t.Fatal(err)
					}
				},
				"it's gone": func(t *testing.T, dir string) {
					if err := os.RemoveAll(dir); err != nil {
						t.Fatal(err)
					}
				},
				"it's closed": func(t *testing.T, dir string) {
					if err := os.Chmod(dir, 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { os.Chmod(dir, 0o700) })
				},
			} {
				for _, loose := range []bool{false, true} {
					t.Run(fmt.Sprint(what, ", ", step, ", ", how, ", without swaps: ", loose), func(t *testing.T) {
						t.Parallel()
						db := newDatabase(t)
						p := newPlacing(t, db, newFolder(t, db))
						if loose {
							p.swapFiles = func(from, to *os.File, old, new string) error { return errNoSwap }
						}
						write(t, p.folder.Path, "d/b", "d/c", "other")
						p.agree()
						if !p.crashes(step, 1, func() error { return do(p) }) {
							t.Skip("it doesn't come to that step")
						}
						dir := filepath.Join(p.folder.Path, "d")
						change(t, dir)
						p = p.restart()
						p.see()
						if how == "it's closed" {
							if err := os.Chmod(dir, 0o700); err != nil {
								t.Fatal(err)
							}
							p.see()
						}
						writeBytes(t, p.folder, "other", []byte("edited"))
						p.see()
						if got := rowAt(t, p.index, "other"); got.Change != Edited {
							t.Errorf("an edit isn't noticed: %+v", got)
						}
						if how == "a file has its place" && p.read("d") != "mine" {
							t.Errorf("d is %q", p.read("d"))
						}
						if left, err := p.index.incoming(t.Context(), db, `doing <> ''`); err != nil || len(left) > 0 {
							t.Errorf("it's still doing %+v, %v", left, err)
						}
						left, err := os.ReadDir(filepath.Join(p.folder.Path, hidden, unfinished))
						for _, file := range left {
							if strings.HasSuffix(file.Name(), aside) {
								t.Errorf("%s stays in .renao, %v", file.Name(), err)
							}
						}
					})
				}
			}
		}
	}
}
