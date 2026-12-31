package syncengine

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"
)

// sending is an engine whose looks and uploads happen when a test wants them.
type sending struct {
	*engine
	uploader *uploader
}

func newSending(t *testing.T, db *sql.DB, folder Folder, server Server) *sending {
	t.Helper()
	times := fast
	times.quiet = 0
	e := newEngine(db, folder, times, func(State) {})
	return &sending{e, newUploader(e, server, uuid.MustParse(testLibrary), testKeys(t), newLane(make(chan struct{}, 4)))}
}

// pass looks at everything, carries on with open uploads, and sends what changed.
func (s *sending) pass(ctx context.Context) error {
	if _, err := s.look(ctx, nil, true); err != nil {
		return err
	}
	open, err := s.index.openUploads(ctx, false)
	if err != nil {
		return err
	}
	for _, id := range open {
		if err := s.uploader.resume(ctx, id); err != nil {
			return err
		}
	}
	rows, err := s.index.rows(ctx, `change IN ('added', 'edited') AND NOT sending AND moved_from = '' AND waiting = ''`)
	if err != nil || len(rows) == 0 {
		return err
	}
	return s.uploader.start(ctx, rows)
}

// finish passes until nothing is left to send.
func (s *sending) finish(t *testing.T) {
	t.Helper()
	for range 20 {
		if err := s.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		// It may have been edited at the very end.
		if _, err := s.look(t.Context(), nil, true); err != nil {
			t.Fatal(err)
		}
		if len(changes(t, s.index)) == 0 {
			return
		}
	}
	t.Fatalf("there's still %v", changes(t, s.index))
}

func randomBytes(seed uint64, n int) []byte {
	data := make([]byte, n)
	rand.NewChaCha8([32]byte{byte(seed), byte(seed >> 8)}).Read(data)
	return data
}

func writeBytes(t testing.TB, folder Folder, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(folder.Path, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func expectSame(t *testing.T, server *memoryServer, folder Folder) {
	t.Helper()
	got, want := server.contents(), disk(t, folder.Path)
	if !maps.Equal(got, want) {
		sizes := func(files map[string]string) (all []string) {
			for name, content := range files {
				all = append(all, fmt.Sprintf("%s %d", name, len(content)))
			}
			slices.Sort(all)
			return all
		}
		t.Errorf("the server has %v, or other contents\nthe folder has %v", sizes(got), sizes(want))
	}
	server.expectValid(t)
}

func TestUpload(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	writeBytes(t, folder, "large", randomBytes(1, 5<<20))
	writeBytes(t, folder, "small", []byte("small"))
	writeBytes(t, folder, "copy", []byte("small"))
	writeBytes(t, folder, "empty", nil)
	s := newSending(t, db, folder, server)
	s.finish(t)
	expectSame(t, server, folder)
	if _, most := server.sends(); most != 1 {
		t.Errorf("a chunk was sent %d times", most)
	}

	writeBytes(t, folder, "small", []byte("larger"))
	s.finish(t)
	if got := server.history("small"); !slices.Equal(got, []string{"small", "larger"}) {
		t.Errorf("the history is %q", got)
	}
	if open, err := s.index.openUploads(t.Context(), false); err != nil || len(open) != 0 {
		t.Errorf("%v are still open, %v", open, err)
	}
}

// Wherever it's stopped, it carries on, and nothing that arrived is sent again.
func TestKilled(t *testing.T) {
	for _, step := range []string{"split", "saved", "started", "linked", "sent", "stored", "finished", "settled"} {
		for _, nth := range []int{1, 2} {
			t.Run(fmt.Sprint(step, " ", nth), func(t *testing.T) {
				t.Parallel()
				db, server := newDatabase(t), newMemoryServer(t)
				folder := newFolder(t, db)
				writeBytes(t, folder, "large", randomBytes(1, 10<<20)) // two batches
				writeBytes(t, folder, "small", []byte("small"))
				ctx, kill := context.WithCancel(t.Context())
				defer kill()
				s := newSending(t, db, folder, server)
				var mu sync.Mutex
				s.step = func(name string) {
					mu.Lock()
					defer mu.Unlock()
					if name == step {
						if nth--; nth == 0 {
							kill()
						}
					}
				}
				if err := s.pass(ctx); err == nil && ctx.Err() != nil && step != "settled" {
					t.Error("it went on")
				}
				s = newSending(t, db, folder, server)
				s.finish(t)
				expectSame(t, server, folder)
				if _, most := server.sends(); most != 1 {
					t.Errorf("a chunk was sent %d times", most)
				}
				if n := server.versionCount(); n != 2 {
					t.Errorf("there are %d versions", n)
				}
			})
		}
	}
}

// Every version was once on disk, whenever the file is saved again.
func TestEditedWhileSending(t *testing.T) {
	for what, edit := range map[string]func(file string, data []byte) error{
		"in place": func(file string, data []byte) error { return os.WriteFile(file, data, 0o600) },
		"replaced": func(file string, data []byte) error {
			if err := os.WriteFile(file+".new", data, 0o600); err != nil {
				return err
			}
			return os.Rename(file+".new", file)
		},
		// Some programs put the old time back, so the file looks the same from outside.
		"unnoticed": func(file string, data []byte) error {
			info, err := os.Stat(file)
			if err != nil {
				return err
			}
			if err := os.WriteFile(file, data, 0o600); err != nil {
				return err
			}
			return os.Chtimes(file, info.ModTime(), info.ModTime())
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			db, server := newDatabase(t), newMemoryServer(t)
			folder := newFolder(t, db)
			file := filepath.Join(folder.Path, "file")
			states := []string{string(randomBytes(0, 3<<20))}
			writeBytes(t, folder, "file", []byte(states[0]))
			s := newSending(t, db, folder, server)
			done := map[string]bool{}
			var mu sync.Mutex
			s.step = func(name string) {
				mu.Lock()
				defer mu.Unlock()
				// After it's settled nobody could notice the last kind.
				if done[name] || name == "settled" || what == "unnoticed" && name != "saved" && name != "started" {
					return
				}
				done[name] = true
				next := randomBytes(uint64(len(states)), 3<<20)
				states = append(states, string(next))
				if err := edit(file, next); err != nil {
					t.Error(err)
				}
			}
			s.finish(t)
			for i, version := range server.history("file") {
				if !slices.Contains(states, version) {
					t.Errorf("version %d is a mix", i+1)
				}
			}
			if len(done) < 2 {
				t.Errorf("it was only edited after %v", done)
			}
			expectSame(t, server, folder)
		})
	}
}

func TestAlwaysAppending(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	writeBytes(t, folder, "log", randomBytes(1, 3<<20))
	writeBytes(t, folder, "other", []byte("other"))
	log, err := os.OpenFile(filepath.Join(folder.Path, "log"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	var writing sync.WaitGroup
	writing.Go(func() {
		for i := 0; ctx.Err() == nil; i++ {
			fmt.Fprintln(log, "line", i)
			time.Sleep(10 * time.Millisecond)
		}
	})
	s := newSending(t, db, folder, server)
	for ctx.Err() == nil {
		if err := s.pass(t.Context()); err != nil {
			t.Error(err)
			break
		}
	}
	if server.contents()["other"] != "other" {
		t.Error("the log held up the other file")
	}
	writing.Wait()
	s.finish(t)
	expectSame(t, server, folder)
	whole := disk(t, folder.Path)["log"]
	for i, version := range server.history("log") {
		if !strings.HasPrefix(whole, version) {
			t.Errorf("version %d is a mix", i+1)
		}
	}
}

// What's outside the folder is never read, even if something in it is replaced by a link.
func TestLinkInstead(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder, outside := newFolder(t, db), t.TempDir()
	write(t, outside, "secret")
	if err := os.Mkdir(filepath.Join(folder.Path, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Hard links, so that even the inode is the same.
	for _, name := range []string{"file", "dir/secret"} {
		if err := os.Link(filepath.Join(outside, "secret"), filepath.Join(folder.Path, name)); err != nil {
			t.Fatal(err)
		}
	}
	s := newSending(t, db, folder, server)
	if _, err := s.look(t.Context(), nil, true); err != nil {
		t.Fatal(err)
	}
	rows, err := s.index.rows(t.Context(), `change = 'added'`)
	if err != nil || len(rows) != 2 {
		t.Fatalf("got %v, %v", rows, err)
	}
	remove(t, folder.Path, "file")
	remove(t, folder.Path, "dir")
	for name, target := range map[string]string{"file": filepath.Join(outside, "secret"), "dir": outside} {
		if err := os.Symlink(target, filepath.Join(folder.Path, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.uploader.start(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	if all, _ := server.sends(); all != 0 || len(server.contents()) != 0 {
		t.Errorf("%d chunks were sent, and the server has %v", all, server.contents())
	}
}

func TestTouchedOnly(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	writeBytes(t, folder, "file", []byte("contents"))
	s := newSending(t, db, folder, server)
	s.finish(t)
	file := filepath.Join(folder.Path, "file")
	if err := os.Chtimes(file, time.Now(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	server.before = func(call string) error {
		t.Errorf("it called %s", call)
		return nil
	}
	s.finish(t)

	server.before = func(string) error { return nil }
	if err := os.Chmod(file, 0o700); err != nil {
		t.Fatal(err)
	}
	s.finish(t)
	if all, _ := server.sends(); all != 1 || server.versionCount() != 2 {
		t.Errorf("chmod made %d versions, and %d chunks were sent", server.versionCount(), all)
	}
}

func TestUploadRanOut(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"saved", "started", "linked", "stored"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			db, server := newDatabase(t), newMemoryServer(t)
			folder := newFolder(t, db)
			writeBytes(t, folder, "large", randomBytes(1, 10<<20))
			s := newSending(t, db, folder, server)
			gone := map[string]bool{}
			var once sync.Once
			s.step = func(name string) {
				if name == step {
					once.Do(func() {
						server.mu.Lock()
						defer server.mu.Unlock()
						for id := range server.uploads {
							gone[id] = true
						}
						clear(server.uploads)
					})
				}
			}
			server.before = func(string) error { // the id can't be used again either
				server.mu.Lock()
				defer server.mu.Unlock()
				for id := range server.uploads {
					if gone[id] {
						delete(server.uploads, id)
						return ErrNotThere
					}
				}
				return nil
			}
			s.finish(t)
			expectSame(t, server, folder)
			if _, most := server.sends(); most != 1 {
				t.Errorf("a chunk was sent %d times", most)
			}
		})
	}
}

func TestUnreadableFile(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	writeBytes(t, folder, "closed", []byte("closed"))
	writeBytes(t, folder, "open", []byte("open"))
	file := filepath.Join(folder.Path, "closed")
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(file); err == nil {
		t.Skip("this user can read everything")
	}
	s := newSending(t, db, folder, server)
	if err := s.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := s.index.rows(t.Context(), `change <> 'none'`)
	if err != nil || len(rows) != 1 || rows[0].Path != "closed" || rows[0].Waiting != unreadable {
		t.Errorf("got %+v, %v", rows, err)
	}
	if left := time.Until(time.Unix(rows[0].RetryAt, 0)); left < 59*time.Minute || left > time.Hour {
		t.Errorf("it's tried again in %v", left)
	}
	if got := server.contents(); got["open"] != "open" || len(got) != 1 {
		t.Errorf("the server has %v", got)
	}
}

// A large file whose first byte changed needs only its first chunk or two again.
func TestOneSmallEdit(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("it takes too long")
	}
	db, server := newDatabase(t), newMemoryServer(t)
	server.light = true
	folder := newFolder(t, db)
	writeBytes(t, folder, "large", randomBytes(1, 1<<30))
	s := newSending(t, db, folder, server)
	s.finish(t)
	before := server.received()
	if before < 1<<30 {
		t.Errorf("only %d bytes arrived", before)
	}
	file, err := os.OpenFile(filepath.Join(folder.Path, "large"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteAt([]byte("x"), 1<<29); err != nil {
		t.Fatal(err)
	}
	s.finish(t)
	if sent := server.received() - before; sent == 0 || sent > 5<<20 {
		t.Errorf("one byte sent %d bytes again", sent)
	}
}
