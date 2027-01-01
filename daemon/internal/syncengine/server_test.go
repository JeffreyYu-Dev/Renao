package syncengine

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"uuid"

	"golang.org/x/text/unicode/norm"

	"daemon/internal/chunks"
)

const testLibrary = "7f3a9c52-2f0b-4c8e-8a55-90d1e2c3b4a5"

func testKeys(t testing.TB) chunks.Keys {
	t.Helper()
	keys, err := chunks.DeriveKeys(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// memoryServer is a server and a bucket in memory. It answers as the real one does.
type memoryServer struct {
	t testing.TB

	mu       sync.Mutex
	files    map[string]*memoryFile
	uploads  map[string]*memoryUpload
	bucket   map[chunks.Name][]byte
	sent     map[chunks.Name]int // how often each chunk was sent
	bytes    int64               // of all chunks that were sent
	versions int
	light    bool                   // forgets what's in the chunks, for very large files
	accents  bool                   // e' is another way to write e
	invalid  int                    // answers that mean the engine did something wrong
	calls    []string               // that were answered, in order, without those about chunks
	refused  int                    // files that were outdated or had no room
	change   int64                  // the library's number
	news     map[chan struct{}]bool // told whenever that changes
	fetched  map[chunks.Name]int    // how often each chunk was fetched
	damaged  map[chunks.Name]bool   // comes back with a byte changed
	bytesOut int64                  // of all chunks that were fetched
	all      int                    // calls of any kind

	full      bool  // the account has no room for any more chunks
	computers int   // that tests have made for it
	limit     int64 // of bytes a second for uploads

	// before is called before each call, with its name. An error is the answer. after is
	// the same, once it's done, so the answer gets lost. Setting them needs mu if there are calls.
	before, after func(call string) error
	// sending is called before each chunk is taken.
	sending func(ctx context.Context, sealed []byte) error
	// fetching is called before a chunk of up to most bytes is given out.
	fetching func(ctx context.Context, most int) error
}

type memoryFile struct {
	path    string
	paths   []string // all it ever had, if changed was told
	deleted bool
	gone    bool  // for good. The history stays here only for the tests
	change  int64 // the library's number when it last changed
	// main is the newest version on the main line. Without one, that's the last in history.
	main     string
	branches []memoryBranch  // the oldest first
	history  []memoryVersion // all there ever were. A version's number is its place here
}

type memoryVersion struct {
	id             string
	parent, merged string // or empty
	device         string
	title, tag     string
	content        []byte
	executable     bool
	modified       int64
	chunks         []chunks.Chunk
}

type memoryBranch struct{ id, version, device string }

type memoryUpload struct {
	Upload
	result []Outcome
}

func newMemoryServer(t testing.TB) *memoryServer {
	nothing := func(string) error { return nil }
	return &memoryServer{t: t, files: map[string]*memoryFile{}, uploads: map[string]*memoryUpload{},
		bucket: map[chunks.Name][]byte{}, sent: map[chunks.Name]int{}, before: nothing, after: nothing,
		news: map[chan struct{}]bool{}, fetched: map[chunks.Name]int{}, damaged: map[chunks.Name]bool{},
		sending:  func(context.Context, []byte) error { return nil },
		fetching: func(context.Context, int) error { return nil }}
}

// call runs do as one request.
func (s *memoryServer) call(ctx context.Context, name string, do func() error) error {
	s.mu.Lock()
	before := s.before
	s.mu.Unlock()
	if err := errors.Join(ctx.Err(), before(name)); err != nil {
		return err
	}
	s.mu.Lock()
	s.all++
	if slices.Contains([]string{"start", "finish", "changes", "settle", "restore"}, name) {
		s.calls = append(s.calls, name)
	}
	err := do()
	if errors.Is(err, ErrInvalid) {
		s.invalid++
	}
	after := s.after
	s.mu.Unlock()
	return errors.Join(err, after(name), ctx.Err())
}

func (s *memoryServer) LimitUploads(bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limit = bytes
}

func (s *memoryServer) missing(u *memoryUpload) []int {
	missing := []int{}
	for i, chunk := range u.Chunks {
		if s.bucket[chunk.Name] == nil {
			missing = append(missing, i)
		}
	}
	return missing
}

func (s *memoryServer) StartUpload(ctx context.Context, library string, u Upload) (missing []int, err error) {
	return missing, s.call(ctx, "start", func() error {
		if library != testLibrary || u.ID == "" || len(u.Files) == 0 || len(u.Files) > 100 {
			return ErrInvalid
		}
		names := map[chunks.Name]bool{}
		for _, chunk := range u.Chunks {
			names[chunk.Name] = true
		}
		if len(names) != len(u.Chunks) {
			return ErrInvalid
		}
		for _, f := range u.Files {
			var size int64
			for _, i := range f.Chunks {
				size += int64(u.Chunks[i].Size)
			}
			isNew := f.FileID == ""
			if size != f.Size || isNew != (f.Path != "") || isNew && f.BasedOn != "" || !isNew && !f.Side && f.BasedOn == "" {
				return ErrInvalid
			}
		}
		if s.uploads[u.ID] == nil {
			if s.full && len(s.missing(&memoryUpload{Upload: u})) > 0 {
				return ErrStorageFull
			}
			s.uploads[u.ID] = &memoryUpload{Upload: u}
		}
		missing = s.missing(s.uploads[u.ID])
		return nil
	})
}

func (s *memoryServer) withUpload(ctx context.Context, name, upload string, do func(u *memoryUpload) error) error {
	return s.call(ctx, name, func() error {
		if s.uploads[upload] == nil {
			return ErrNotThere
		}
		return do(s.uploads[upload])
	})
}

func (s *memoryServer) Missing(ctx context.Context, upload string) (missing []int, err error) {
	return missing, s.withUpload(ctx, "missing", upload, func(u *memoryUpload) error {
		missing = s.missing(u)
		return nil
	})
}

func (s *memoryServer) Links(ctx context.Context, upload string, sealed []Sealed) (links []Link, err error) {
	return links, s.withUpload(ctx, "links", upload, func(u *memoryUpload) error {
		if len(sealed) == 0 || len(sealed) > 100 {
			return ErrInvalid
		}
		for _, one := range sealed {
			if one.Size <= chunks.Overhead || one.Size > int64(u.Chunks[one.Chunk].Size+chunks.Overhead) {
				return ErrInvalid
			}
			links = append(links, Link{URL: fmt.Sprintf("%x %x %d", u.Chunks[one.Chunk].Name, one.SHA256, one.Size)})
		}
		return nil
	})
}

func (s *memoryServer) Send(ctx context.Context, link Link, sealed []byte) error {
	if err := s.sending(ctx, sealed); err != nil {
		return err
	}
	return s.call(ctx, "send", func() error {
		var name, sum []byte
		var size int
		if _, err := fmt.Sscanf(link.URL, "%x %x %d", &name, &sum, &size); err != nil {
			s.t.Error(err)
		}
		if got := sha256.Sum256(sealed); size != len(sealed) || !bytes.Equal(got[:], sum) {
			return ErrRefused
		}
		s.sent[chunks.Name(name)]++
		s.bytes += int64(len(sealed))
		if s.light {
			sealed = []byte{}
		}
		if s.bucket[chunks.Name(name)] == nil {
			s.bucket[chunks.Name(name)] = append([]byte{}, sealed...)
		}
		return nil
	})
}

func (s *memoryServer) Stored(ctx context.Context, upload string, positions []int) (missing []int, err error) {
	return missing, s.withUpload(ctx, "stored", upload, func(u *memoryUpload) error {
		if len(positions) == 0 || len(positions) > 100 {
			return ErrInvalid
		}
		for _, i := range positions {
			if s.bucket[u.Chunks[i].Name] == nil {
				missing = append(missing, i)
			}
		}
		return nil
	})
}

// spell returns a path with its accents written in one way.
func (s *memoryServer) spell(path string) string {
	path = norm.NFC.String(path)
	if s.accents {
		return strings.ReplaceAll(path, "e'", "e")
	}
	return path
}

// at returns the file that has this name. Capitals make no difference, as on the server.
func (s *memoryServer) at(path string) (id string, file *memoryFile) {
	for id, f := range s.files {
		if !f.deleted && strings.EqualFold(s.spell(f.path), s.spell(path)) {
			return id, f
		}
	}
	return "", nil
}

func (f *memoryFile) newest() memoryVersion {
	if f.main == "" {
		return f.history[len(f.history)-1]
	}
	v, _ := f.version(f.main)
	return v
}

// version returns the one with this id and its number, or 0 if there's none.
func (f *memoryFile) version(id string) (v memoryVersion, number int) {
	for i, v := range f.history {
		if v.id == id {
			return v, i + 1
		}
	}
	return memoryVersion{}, 0
}

func (f *memoryFile) outcome(id string) Outcome {
	newest := f.newest()
	_, number := f.version(newest.id)
	return Outcome{Result: committed, FileID: id, VersionID: newest.id, Number: number, Change: f.change}
}

// changed gives a file the library's next number.
func (s *memoryServer) changed(f *memoryFile) {
	if !slices.Contains(f.paths, f.path) {
		f.paths = append(f.paths, f.path)
	}
	s.change++
	f.change = s.change
	for wake := range s.news {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (s *memoryServer) FinishUpload(ctx context.Context, upload string) (files []Outcome, missing []int, err error) {
	return s.finish(ctx, "here", upload)
}

func (s *memoryServer) finish(ctx context.Context, device, upload string) (files []Outcome, missing []int, err error) {
	return files, missing, s.withUpload(ctx, "finish", upload, func(u *memoryUpload) error {
		if missing = s.missing(u); len(missing) > 0 || u.result != nil {
			files = u.result
			return nil
		}
		for _, file := range u.Files {
			u.result = append(u.result, s.commit(device, u, file))
		}
		files = u.result
		s.count(files)
		return nil
	})
}

func (s *memoryServer) count(outcomes []Outcome) {
	for _, o := range outcomes {
		if o.Result != committed && o.Result != branched {
			s.refused++
		}
	}
}

func (s *memoryServer) commit(device string, u *memoryUpload, file NewVersion) Outcome {
	sealer, err := chunks.NewSealer()
	if err != nil {
		s.t.Fatal(err)
	}
	next := memoryVersion{id: uuid.New().String(), device: device, content: []byte{}, executable: file.Executable, modified: file.ModifiedNS}
	for _, i := range file.Chunks {
		next.chunks = append(next.chunks, u.Chunks[i])
	}
	if s.light {
		file.Chunks, next.content = nil, file.ContentID[:]
	}
	for _, i := range file.Chunks {
		data, err := sealer.Open(testKeys(s.t), uuid.MustParse(testLibrary), u.Chunks[i].Name, s.bucket[u.Chunks[i].Name])
		if err != nil {
			s.t.Errorf("chunk %d of %q: %v", i, file.Path, err)
		}
		next.content = append(next.content, data...)
	}
	if !s.light && testKeys(s.t).Name(next.content) != file.ContentID {
		s.t.Errorf("%q has other contents than its id says", file.Path)
	}
	id, old := file.FileID, s.files[file.FileID]
	if id == "" {
		id, old = s.at(file.Path)
	}
	switch {
	case file.FileID == "" && old != nil:
		if s.spell(old.path) != s.spell(file.Path) {
			return Outcome{Result: nameTaken}
		}
		if old.newest().same(next) {
			return old.outcome(id)
		}
		if o, known := old.has(id, next); known {
			return o
		}
		return Outcome{Result: nameTaken, FileID: id, Change: old.change}
	case file.FileID == "":
		id, old = uuid.New().String(), &memoryFile{path: file.Path}
		s.files[id] = old
	case old == nil:
		return Outcome{Result: outdated}
	case old.gone:
		return Outcome{Result: gone}
	case old.deleted:
		same := old.newest().same(next)
		if !same && old.newest().id != file.BasedOn {
			return Outcome{Result: outdated}
		}
		if _, other := s.at(old.path); other != nil {
			return Outcome{Result: nameTaken}
		}
		if old.deleted = false; same {
			s.changed(old)
			return old.outcome(id)
		}
	default:
		if o, done := s.beside(device, id, old, file, next); done {
			return o
		}
	}
	s.advance(old, next)
	s.changed(old)
	return old.outcome(id)
}

func (s *memoryServer) SendChanges(ctx context.Context, library string, changes []FileChange) (outcomes []Outcome, err error) {
	return outcomes, s.call(ctx, "changes", func() error {
		if library != testLibrary || len(changes) == 0 || len(changes) > 1000 {
			return ErrInvalid
		}
		outcomes = make([]Outcome, len(changes))
		moving := map[int]bool{}
		for i, change := range changes {
			if change.Deleted != (change.Path == "") || change.FileID == "" || change.BasedOn == "" {
				return ErrInvalid
			}
			file := s.files[change.FileID]
			switch {
			case file == nil, !change.Deleted && file.deleted:
				outcomes[i].Result = outdated
				continue
			case change.Deleted && !file.deleted:
				if !s.giveUp(file, change) {
					outcomes[i].Result = outdated
					continue
				}
			case !change.Deleted && file.path != change.Path:
				moving[i] = true
			}
			outcomes[i] = file.outcome(change.FileID)
		}
		for again := true; again; {
			again = false
			for _, i := range slices.Sorted(maps.Keys(moving)) {
				holder, _ := s.at(changes[i].Path)
				free := holder == ""
				for j := range moving {
					free = free || changes[j].FileID == holder
				}
				for j := range moving {
					free = free && (j >= i || !strings.EqualFold(changes[j].Path, changes[i].Path))
				}
				if !free {
					outcomes[i], again = Outcome{Result: nameTaken}, true
					delete(moving, i)
				}
			}
		}
		for _, i := range slices.Sorted(maps.Keys(moving)) {
			file := s.files[changes[i].FileID]
			file.path = changes[i].Path
			s.changed(file)
			outcomes[i] = file.outcome(changes[i].FileID)
		}
		s.count(outcomes)
		return nil
	})
}

func (s *memoryServer) ChangesAfter(ctx context.Context, library string, change int64) (list []Remote, err error) {
	return list, s.call(ctx, "list", func() error {
		if library != testLibrary || change < 0 {
			return ErrInvalid
		}
		for id, f := range s.files {
			if f.change > change {
				newest := f.newest()
				list = append(list, Remote{Change: f.change, FileID: id, VersionID: newest.id, Path: f.path, Size: int64(len(newest.content)),
					ModifiedNS: newest.modified, ContentID: testKeys(s.t).Name(newest.content), Executable: newest.executable, Deleted: f.deleted, Device: newest.device})
				if f.gone {
					list[len(list)-1] = Remote{Change: f.change, FileID: id, VersionID: newest.id, Deleted: true}
				}
				for _, b := range f.branches {
					last := &list[len(list)-1]
					last.Branches = append(last.Branches, Branch{ID: b.id, Version: b.version, Device: b.device})
				}
			}
		}
		slices.SortFunc(list, func(a, b Remote) int { return cmp.Compare(a.Change, b.Change) })
		list = list[:min(len(list), maxListed)]
		return nil
	})
}

func (s *memoryServer) Versions(ctx context.Context, library string, versions []string) (lists [][]chunks.Chunk, err error) {
	return lists, s.call(ctx, "versions", func() error {
		if library != testLibrary || len(versions) == 0 || len(versions) > 100 {
			return ErrInvalid
		}
		known := map[string][]chunks.Chunk{}
		for _, f := range s.files {
			for _, version := range f.history {
				if f.gone {
					break
				}
				known[version.id] = append([]chunks.Chunk{}, version.chunks...)
			}
		}
		for _, id := range versions {
			if known[id] == nil {
				return ErrNotThere
			}
			lists = append(lists, known[id])
		}
		return nil
	})
}

func (s *memoryServer) Downloads(ctx context.Context, library string, names []chunks.Name) (links []Link, err error) {
	return links, s.call(ctx, "downloads", func() error {
		if library != testLibrary || len(names) == 0 || len(names) > 100 {
			return ErrInvalid
		}
		for _, name := range names {
			if s.bucket[name] == nil {
				return ErrNotThere
			}
			links = append(links, Link{URL: fmt.Sprintf("get %x", name)})
		}
		return nil
	})
}

func (s *memoryServer) Fetch(ctx context.Context, link Link, most int) (sealed []byte, err error) {
	s.mu.Lock()
	fetching := s.fetching
	s.mu.Unlock()
	if err := fetching(ctx, most); err != nil {
		return nil, err
	}
	var name chunks.Name
	if err := s.call(ctx, "fetch", func() error {
		var id []byte
		if _, err := fmt.Sscanf(link.URL, "get %x", &id); err != nil {
			s.t.Error(err)
		}
		name = chunks.Name(id)
		sealed = append([]byte{}, s.bucket[name]...)
		if len(sealed) == 0 || len(sealed) > most {
			return ErrRefused
		}
		if s.damaged[name] {
			sealed[len(sealed)-1]++
		}
		return nil
	}); err != nil {
		return nil, err // it got lost on its way, if it was sent at all
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetched[name]++
	s.bytesOut += int64(len(sealed))
	return sealed, nil
}

func (s *memoryServer) Listen(ctx context.Context, libraries []string, news func(library string, change int64)) error {
	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	if err := s.call(ctx, "listen", func() error { s.news[wake] = true; return nil }); err != nil {
		return err
	}
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.news, wake)
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
		}
		if err := s.before("news"); err != nil {
			return err
		}
		s.mu.Lock()
		change := s.change
		s.mu.Unlock()
		if slices.Contains(libraries, testLibrary) {
			news(testLibrary, change)
		}
	}
}

// onFetch sets fetching while others may be fetching.
func (s *memoryServer) onFetch(do func(ctx context.Context, most int) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetching = do
}

// mustHave returns the file that's at path now.
func (s *memoryServer) mustHave(t testing.TB, path string) (id string, f *memoryFile) {
	t.Helper()
	for id, f := range s.files {
		if f.path == path && !f.deleted {
			return id, f
		}
	}
	t.Fatalf("the server has no %s", path)
	return "", nil
}

// edit is an edit on another computer.
func (s *memoryServer) edit(t testing.TB, path, content string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, f := s.mustHave(t, path)
	s.write(t, f, content)
}

// delete is a delete on another computer.
func (s *memoryServer) delete(t testing.TB, path string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, f := s.mustHave(t, path)
	f.deleted = true
	s.changed(f)
}

// create is a new file on another computer.
func (s *memoryServer) create(t testing.TB, path, content string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	f := &memoryFile{path: path}
	s.files[uuid.New().String()] = f
	s.write(t, f, content)
}

func (s *memoryServer) write(t testing.TB, f *memoryFile, content string) {
	t.Helper()
	sealer, err := chunks.NewSealer()
	if err != nil {
		t.Fatal(err)
	}
	name := testKeys(t).Name([]byte(content))
	s.bucket[name] = sealer.Seal(testKeys(t), uuid.MustParse(testLibrary), name, []byte(content))
	s.advance(f, memoryVersion{id: fmt.Sprint("elsewhere-", s.versions+1), device: "elsewhere", content: []byte(content),
		chunks: []chunks.Chunk{{Name: name, Size: len(content)}}})
	s.changed(f)
}

// touch gives the file at path a new number, as moving it away and back would.
func (s *memoryServer) touch(t testing.TB, path string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, f := s.mustHave(t, path)
	s.changed(f)
}

// has says whether a version has this content.
func (s *memoryServer) has(version, content string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.files {
		for _, v := range f.history {
			if v.id == version {
				return string(v.content) == content
			}
		}
	}
	return false
}

func (s *memoryServer) newestOf(id string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.files[id].newest().content
}

// contents returns what's there now, by path.
func (s *memoryServer) contents() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := map[string]string{}
	for _, file := range s.files {
		if !file.deleted {
			all[file.path] = string(file.newest().content)
		}
	}
	return all
}

// history returns every content that a file at path had.
func (s *memoryServer) history(path string) (all []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, file := s.at(path); file != nil {
		for _, version := range file.history {
			all = append(all, string(version.content))
		}
	}
	return all
}

// answered returns the calls since the last time, and how many files were refused.
func (s *memoryServer) answered() (calls []string, refused int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls, refused = s.calls, s.refused
	s.calls, s.refused = nil, 0
	return calls, refused
}

// damageAll damages every chunk that's there.
func (s *memoryServer) damageAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name := range s.bucket {
		s.damaged[name] = true
	}
}

func (s *memoryServer) setFull(full bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.full = full
}

// asked returns how many calls there were, of any kind.
func (s *memoryServer) asked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.all
}

func (s *memoryServer) versionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.versions
}

// sends returns how often a chunk was sent, and the most for any single one.
func (s *memoryServer) sends() (all, most int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.sent {
		all, most = all+n, max(most, n)
	}
	return all, most
}

func (s *memoryServer) received() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bytes
}

func (s *memoryServer) expectValid(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.invalid > 0 {
		t.Errorf("%d requests were invalid", s.invalid)
	}
}

// The server in memory is what most tests rely on, so it's tested as well.
func TestMemoryServer(t *testing.T) {
	s, ctx := newMemoryServer(t), t.Context()
	keys := testKeys(t)
	sealer, err := chunks.NewSealer()
	if err != nil {
		t.Fatal(err)
	}
	add := func(file NewVersion, content string) Outcome {
		t.Helper()
		name := keys.Name([]byte(content))
		s.bucket[name] = sealer.Seal(keys, uuid.MustParse(testLibrary), name, []byte(content))
		file.Size, file.ContentID, file.Chunks = int64(len(content)), name, []int{0}
		id := uuid.New().String()
		if _, err := s.StartUpload(ctx, testLibrary, Upload{ID: id, Chunks: []chunks.Chunk{{Name: name, Size: len(content)}}, Files: []NewVersion{file}}); err != nil {
			t.Fatal(err)
		}
		files, _, err := s.FinishUpload(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return files[0]
	}
	var heard []int64
	listening, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	news := make(chan int64)
	go func() {
		defer close(ended)
		s.Listen(listening, []string{testLibrary}, func(_ string, change int64) { news <- change })
	}()
	heard = append(heard, <-news)
	a := add(NewVersion{Path: "a", ModifiedNS: 5}, "one")
	heard = append(heard, <-news)
	b := add(NewVersion{Path: "b"}, "two")
	heard = append(heard, <-news)
	if fmt.Sprint(heard) != "[0 1 2]" {
		t.Errorf("heard %v", heard)
	}
	stop()
	<-ended
	outcomes, err := s.SendChanges(ctx, testLibrary, []FileChange{{FileID: a.FileID, BasedOn: a.VersionID, Path: "c"}, {FileID: b.FileID, BasedOn: b.VersionID, Deleted: true}})
	if err != nil || outcomes[0].Change != 4 || outcomes[1].Change != 3 {
		t.Errorf("got %+v, %v", outcomes, err)
	}
	list, err := s.ChangesAfter(ctx, testLibrary, 2)
	if err != nil || len(list) != 2 || !list[0].Deleted || list[1].Path != "c" || list[1].ModifiedNS != 5 || list[1].Change != 4 {
		t.Errorf("got %+v, %v", list, err)
	}
	lists, err := s.Versions(ctx, testLibrary, []string{a.VersionID})
	if err != nil || len(lists[0]) != 1 {
		t.Fatalf("got %v, %v", lists, err)
	}
	links, err := s.Downloads(ctx, testLibrary, []chunks.Name{lists[0][0].Name})
	if err != nil {
		t.Fatal(err)
	}
	for _, damage := range []bool{false, true} {
		s.damaged[lists[0][0].Name] = damage
		sealed, err := s.Fetch(ctx, links[0], 100)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := sealer.Open(keys, uuid.MustParse(testLibrary), lists[0][0].Name, sealed); (err != nil) != damage || !damage && string(got) != "one" {
			t.Errorf("got %q, %v", got, err)
		}
	}
	s.expectValid(t)
}
