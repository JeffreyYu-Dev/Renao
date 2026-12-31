package files

import (
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"
)

func TestStart(t *testing.T) {
	w := newWorld(t)
	first := upload("a", "b", "c")
	expect(t, "all are new", w.start(t, first), 0, 1, 2)
	w.send(t, first.ID, 1042, 1)
	expect(t, "one of them is there", w.stored(t, first.ID, 0, 1), 0)
	expect(t, "the same id", w.start(t, first), 0, 2)
	missing, err := w.Missing(t.Context(), w.ada, first.ID)
	expect(t, "asked", missing, 0, 2)
	expectError(t, "asked", err, nil)
	expect(t, "another id", w.start(t, upload("b", "x")), 1)

	var uploads int
	w.scan(t, []any{&uploads}, `SELECT count(*) FROM uploads`)
	if uploads != 2 {
		t.Errorf("there are %d uploads", uploads)
	}
	missing, err = w.Start(t.Context(), w.bo, w.others, upload("b"))
	expect(t, "stored in Ada's library, not in Bo's", missing, 0)
	expectError(t, "Bo's own", err, nil)
}

func TestEmptyFile(t *testing.T) {
	w := newWorld(t)
	u := Upload{ID: uuid.New(), Files: []NewVersion{{Path: "empty", ContentID: nameOf("")}}}
	missing, err := w.Start(t.Context(), w.ada, w.library, u)
	if err != nil || missing == nil || len(missing) != 0 {
		t.Errorf("got %v, %v", missing, err)
	}
}

func TestStartInvalid(t *testing.T) {
	w := newWorld(t)
	for what, change := range map[string]func(u *Upload){
		"no id":              func(u *Upload) { u.ID = uuid.Nil() },
		"no files":           func(u *Upload) { u.Files = nil },
		"101 files":          func(u *Upload) { *u = upload(strings.Split(strings.Repeat("a,", 100)+"a", ",")...) },
		"empty chunk":        func(u *Upload) { u.Chunks[0].Size, u.Files[0].Size = 0, 0 },
		"chunk too large":    func(u *Upload) { u.Chunks[0].Size, u.Files[0].Size = 8<<20+1, 8<<20+1 },
		"short name":         func(u *Upload) { u.Chunks[0].Name = u.Chunks[0].Name[1:] },
		"the same twice":     func(u *Upload) { u.Chunks[1].Name = u.Chunks[0].Name },
		"position too high":  func(u *Upload) { u.Files[0].Chunks[0] = 2 },
		"position too low":   func(u *Upload) { u.Files[0].Chunks[0] = -1 },
		"other size":         func(u *Upload) { u.Files[0].Size++ },
		"short content id":   func(u *Upload) { u.Files[0].ContentID = nil },
		"no path":            func(u *Upload) { u.Files[0].Path = "" },
		"known, with a path": func(u *Upload) { u.Files[0].FileID, u.Files[0].BasedOn = uuid.New(), uuid.New() },
		"known, no version":  func(u *Upload) { u.Files[0].FileID, u.Files[0].Path = uuid.New(), "" },
		"new, with version":  func(u *Upload) { u.Files[0].BasedOn = uuid.New() },
		"file too large": func(u *Upload) {
			u.Chunks[0].Size = 8 << 20
			u.Files[0].Chunks = make([]int, 100<<30/(8<<20)+1)
			u.Files[0].Size = int64(len(u.Files[0].Chunks)) * 8 << 20
		},
	} {
		u := upload("a", "b")
		change(&u)
		_, err := w.Start(t.Context(), w.ada, w.library, u)
		expectError(t, what, err, ErrInvalid)
	}
	for _, path := range []string{"/a", "a/", "a//b", ".", "..", "../a", "a/../b", "a/./b", ".renao/id", "a/.renao/b", "a\x00b", "a\xff", strings.Repeat("a", 4097)} {
		_, err := w.Start(t.Context(), w.ada, w.library, upload(path))
		expectError(t, path, err, ErrInvalid)
	}
	for _, path := range []string{"Icon\r", "a\\b", "...", " a ", ".renao2", "é/ü", strings.Repeat("a", 4096)} {
		w.start(t, upload(path))
	}
	other := upload("a")
	other.Chunks[0].Size, other.Files[0].Size = 999, 999
	w.start(t, upload("a"))
	_, err := w.Start(t.Context(), w.ada, w.library, other)
	expectError(t, "a known name with another size", err, ErrInvalid)
}

func TestLinks(t *testing.T) {
	w := newWorld(t)
	u := upload("a", "b")
	w.start(t, u)
	sealed := func(chunk int, size int64) Sealed { return Sealed{Chunk: chunk, Size: size, SHA256: nameOf("x")} }
	links, err := w.Links(t.Context(), w.ada, u.ID, []Sealed{sealed(1, 43), sealed(0, 1042)})
	if err != nil || len(links) != 2 {
		t.Fatalf("got %d links, %v", len(links), err)
	}
	for i, position := range []int{1, 0} {
		if !strings.Contains(links[i].URL, w.object(t, u.ID, position).String()) {
			t.Errorf("link %d isn't for chunk %d", i, position)
		}
	}
	for what, bad := range map[string][]Sealed{
		"none":         nil,
		"101":          make([]Sealed, 101),
		"too small":    {sealed(0, 42)},
		"too large":    {sealed(0, 1043)},
		"no such":      {sealed(2, 100)},
		"bad checksum": {{Chunk: 0, Size: 100}},
	} {
		_, err := w.Links(t.Context(), w.ada, u.ID, bad)
		expectError(t, what, err, ErrInvalid)
	}
}

func TestStored(t *testing.T) {
	w := newWorld(t)
	u := upload("a", "b", "c")
	w.start(t, u)
	expect(t, "nothing was sent", w.stored(t, u.ID, 0, 1), 0, 1)
	w.send(t, u.ID, 500, 0, 1)
	var both sync.WaitGroup
	for range 2 {
		both.Go(func() {
			if missing, err := w.Stored(t.Context(), w.ada, u.ID, []int{0, 1, 2}); err != nil || len(missing) != 1 || missing[0] != 2 {
				t.Errorf("got %v, %v", missing, err)
			}
		})
	}
	both.Wait()
	if n := w.storedBytes(t); n != 1000 {
		t.Errorf("%d bytes are stored", n)
	}
	var size int
	w.scan(t, []any{&size}, `SELECT stored_size FROM chunks WHERE name = $1`, nameOf("a"))
	if size != 500 {
		t.Errorf("the chunk has %d bytes", size)
	}
	for what, bad := range map[string][]int{"none": nil, "no such": {3}, "101": make([]int, 101)} {
		_, err := w.Stored(t.Context(), w.ada, u.ID, bad)
		expectError(t, what, err, ErrInvalid)
	}
}

// A bucket that lets a link store something of another size mustn't block the chunk.
func TestImpossibleSize(t *testing.T) {
	w := newWorld(t)
	for i, size := range []int64{0, 42, 1043} {
		u := upload("a")
		w.start(t, u)
		old := w.object(t, u.ID, 0)
		w.send(t, u.ID, size, 0)
		expect(t, "impossible", w.stored(t, u.ID, 0), 0)
		if w.object(t, u.ID, 0) == old {
			t.Errorf("%d bytes: it still has the same object", size)
		}
		var trashed int
		w.scan(t, []any{&trashed}, `SELECT count(*) FROM bucket_trash WHERE object_key = $1`, old)
		if trashed != 1 {
			t.Errorf("test %d: the object is forgotten", i)
		}
	}
	if n := w.storedBytes(t); n != 0 {
		t.Errorf("%d bytes are stored", n)
	}
}

func TestExpires(t *testing.T) {
	w := newWorld(t)
	u := upload("a", "b")
	w.start(t, u)
	left := func() (left time.Duration) {
		var at time.Time
		w.scan(t, []any{&at}, `SELECT expires_at FROM uploads WHERE id = $1`, u.ID)
		return time.Until(at)
	}
	if got := left(); got < 719*time.Hour || got > 721*time.Hour {
		t.Errorf("it lasts %v", got)
	}
	w.exec(t, `UPDATE uploads SET expires_at = now() + interval '1 minute'`)
	w.send(t, u.ID, 100, 0)
	w.stored(t, u.ID, 0)
	if got := left(); got < 719*time.Hour {
		t.Errorf("after a chunk it lasts %v", got)
	}
	w.exec(t, `UPDATE uploads SET expires_at = now() - interval '1 second'`)
	_, err := w.Missing(t.Context(), w.ada, u.ID)
	expectError(t, "it ran out", err, ErrNotFound)
	_, err = w.Start(t.Context(), w.ada, w.library, u)
	expectError(t, "the id is used up", err, ErrNotFound)
	u.ID = uuid.New()
	expect(t, "the chunks are still there", w.start(t, u), 1)
}

func TestSomebodyElsesUpload(t *testing.T) {
	w := newWorld(t)
	u := upload("a")
	_, err := w.Start(t.Context(), w.bo, w.library, u)
	expectError(t, "start", err, ErrNotFound)
	w.start(t, u)
	_, err = w.Start(t.Context(), w.bo, w.others, u)
	expectError(t, "start with Ada's id", err, ErrNotFound)
	_, err = w.Missing(t.Context(), w.bo, u.ID)
	expectError(t, "missing", err, ErrNotFound)
	_, err = w.Links(t.Context(), w.bo, u.ID, []Sealed{{Size: 100, SHA256: nameOf("a")}})
	expectError(t, "links", err, ErrNotFound)
	_, err = w.Stored(t.Context(), w.bo, u.ID, []int{0})
	expectError(t, "stored", err, ErrNotFound)
	_, err = w.Missing(t.Context(), w.ada, uuid.New())
	expectError(t, "no such upload", err, ErrNotFound)
}

// large returns an upload of one file with n chunks.
func large(n int) Upload {
	u := Upload{ID: uuid.New(), Files: []NewVersion{{Path: "large", Size: int64(n) * 1_300_000, ContentID: nameOf("large")}}}
	for i := range n {
		name := make([]byte, 32)
		binary.BigEndian.PutUint64(name, uint64(i)*0x9e3779b97f4a7c15)
		u.Chunks = append(u.Chunks, Chunk{Name: name, Size: 1_300_000})
		u.Files[0].Chunks = append(u.Files[0].Chunks, i)
	}
	return u
}

// It has to be done well within the 2 minutes that a request may take. Most of the time
// goes to Postgres making sure that chunks in use can't be deleted.
func TestLargestFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	u, began := large(80_000), time.Now()
	if missing := w.start(t, u); len(missing) != 80_000 {
		t.Errorf("%d are missing", len(missing))
	}
	if took := time.Since(began); took > 30*time.Second {
		t.Errorf("it took %v", took)
	}
}

func TestStorageLimit(t *testing.T) {
	w := newWorld(t)
	w.limit = 3 * 1042
	full := func(what string, library uuid.UUID, u Upload, missing int64) {
		t.Helper()
		_, err := w.Start(t.Context(), w.ada, library, u)
		if e, ok := errors.AsType[*StorageFullError](err); !ok || e.Missing != missing {
			t.Errorf("%s: got %v, want %d bytes too many", what, err, missing)
		}
	}
	w.commit(t, upload("a", "b", "c")) // exactly full
	before := w.lastChange(t)
	full("one more", w.library, upload("d"), 1042)
	full("two more, and one that's there", w.library, upload("a", "d", "e"), 2*1042)
	if n := w.number(t, `SELECT count(*) FROM chunks`); n != 3 || w.lastChange(t) != before {
		t.Errorf("there are %d chunks after uploads that weren't started", n)
	}
	// What's there already takes no more room.
	copied := upload("a")
	copied.Files[0].Path = "copy"
	expectResult(t, "a copy", w.commit(t, copied)[0], Committed)

	// All libraries of a person count together, and nobody else's.
	second := w.newLibrary(t, w.ada)
	full("another library", second, upload("a"), 1042)
	if _, err := w.Start(t.Context(), w.bo, w.others, upload("a", "b", "c")); err != nil {
		t.Errorf("Bo: %v", err)
	}

	w.limit++
	full("a byte more room", w.library, upload("d"), 1041)
	w.limit += 1041
	open := upload("d")
	expect(t, "just enough", w.start(t, open), 0)
	w.limit = 0 // an upload that has begun may go on
	expect(t, "started again", w.start(t, open), 0)
	w.send(t, open.ID, 1042, 0)
	expect(t, "stored", w.stored(t, open.ID, 0))
	if got := w.finish(t, open.ID); len(got.Files) != 1 || got.Files[0].Result != Committed {
		t.Errorf("got %+v", got)
	}
	w.exec(t, `DELETE FROM uploads`)
	w.check(t)
}

func TestStorage(t *testing.T) {
	w := newWorld(t)
	w.limit = 5000
	expect := func(what string, who uuid.UUID, used int64) {
		t.Helper()
		if got, err := w.Storage(t.Context(), who); err != nil || got != (Storage{Used: used, Limit: 5000}) {
			t.Errorf("%s: got %+v, %v", what, got, err)
		}
	}
	expect("nothing yet", w.ada, 0)
	expect("nobody", uuid.New(), 0)
	w.commit(t, upload("a", "b"))
	w.exec(t, `UPDATE libraries SET stored_bytes = 100 WHERE id = $1`, w.newLibrary(t, w.ada))
	expect("two libraries", w.ada, 2*1042+100)
	expect("somebody else", w.bo, 0)
}
