package syncengine

import (
	"bytes"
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
	light    bool     // forgets what's in the chunks, for very large files
	accents  bool     // e' is another way to write e
	invalid  int      // answers that mean the engine did something wrong
	calls    []string // that were answered, in order, without those about chunks
	refused  int      // files that were outdated or had no room

	// before is called before each call, with its name. An error is the answer. after is
	// the same, once it's done, so the answer gets lost.
	before, after func(call string) error
	// sending is called before each chunk is taken.
	sending func(ctx context.Context, sealed []byte) error
}

type memoryFile struct {
	path    string
	deleted bool
	history []memoryVersion
}

type memoryVersion struct {
	id         string
	content    []byte
	executable bool
}

type memoryUpload struct {
	Upload
	result []Outcome
}

func newMemoryServer(t testing.TB) *memoryServer {
	nothing := func(string) error { return nil }
	return &memoryServer{t: t, files: map[string]*memoryFile{}, uploads: map[string]*memoryUpload{},
		bucket: map[chunks.Name][]byte{}, sent: map[chunks.Name]int{}, before: nothing, after: nothing,
		sending: func(context.Context, []byte) error { return nil }}
}

// call runs do as one request.
func (s *memoryServer) call(ctx context.Context, name string, do func() error) error {
	if err := errors.Join(ctx.Err(), s.before(name)); err != nil {
		return err
	}
	s.mu.Lock()
	if slices.Contains([]string{"start", "finish", "changes"}, name) {
		s.calls = append(s.calls, name)
	}
	err := do()
	if errors.Is(err, ErrInvalid) {
		s.invalid++
	}
	s.mu.Unlock()
	return errors.Join(err, s.after(name), ctx.Err())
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
			if size != f.Size || (f.FileID == "") != (f.Path != "") || (f.FileID == "") != (f.BasedOn == "") {
				return ErrInvalid
			}
		}
		if s.uploads[u.ID] == nil {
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

func (f *memoryFile) newest() memoryVersion { return f.history[len(f.history)-1] }

func (f *memoryFile) outcome(id string) Outcome {
	return Outcome{Result: committed, FileID: id, VersionID: f.newest().id, Number: len(f.history)}
}

func (s *memoryServer) FinishUpload(ctx context.Context, upload string) (files []Outcome, missing []int, err error) {
	return files, missing, s.withUpload(ctx, "finish", upload, func(u *memoryUpload) error {
		if missing = s.missing(u); len(missing) > 0 || u.result != nil {
			files = u.result
			return nil
		}
		for _, file := range u.Files {
			u.result = append(u.result, s.commit(u, file))
		}
		files = u.result
		s.count(files)
		return nil
	})
}

func (s *memoryServer) count(outcomes []Outcome) {
	for _, o := range outcomes {
		if o.Result != committed {
			s.refused++
		}
	}
}

func (s *memoryServer) commit(u *memoryUpload, file NewVersion) Outcome {
	sealer, err := chunks.NewSealer()
	if err != nil {
		s.t.Fatal(err)
	}
	next := memoryVersion{id: uuid.New().String(), content: []byte{}, executable: file.Executable}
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
	same := old != nil && bytes.Equal(old.newest().content, next.content) && old.newest().executable == next.executable
	switch {
	case file.FileID == "" && old != nil:
		if same && s.spell(old.path) == s.spell(file.Path) {
			return old.outcome(id)
		}
		return Outcome{Result: nameTaken}
	case file.FileID == "":
		id, old = uuid.New().String(), &memoryFile{path: file.Path}
		s.files[id] = old
	case old == nil:
		return Outcome{Result: outdated}
	case same && !old.deleted:
		return old.outcome(id)
	case !same && old.newest().id != file.BasedOn:
		return Outcome{Result: outdated}
	case old.deleted:
		if _, other := s.at(old.path); other != nil {
			return Outcome{Result: nameTaken}
		}
		if old.deleted = false; same {
			return old.outcome(id)
		}
	}
	old.history = append(old.history, next)
	s.versions++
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
			case file == nil, change.Deleted && !file.deleted && file.newest().id != change.BasedOn, !change.Deleted && file.deleted:
				outcomes[i].Result = outdated
				continue
			case change.Deleted:
				file.deleted = true
			case file.path != change.Path:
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
		for i := range moving {
			s.files[changes[i].FileID].path = changes[i].Path
		}
		s.count(outcomes)
		return nil
	})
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
