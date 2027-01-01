package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"daemon/internal/api/daemonv1"
)

// news is what happened in a library: its files, the one that changed last at the end.
type news struct {
	files    []map[string]any
	change   int                       // the number of the last change
	chunks   map[string]any            // by version
	versions map[string]map[string]any // what else there is to know about those of edited files
	history  map[string][]string       // the ids of each file's versions on the main line, by its id
	changed  chan struct{}             // closed and replaced at every change
}

// newsOf is called with the lock.
func (f *fakeServer) newsOf(library string) *news {
	if f.news[library] == nil {
		f.news[library] = &news{chunks: map[string]any{}, versions: map[string]map[string]any{}, history: map[string][]string{}, changed: make(chan struct{})}
	}
	return f.news[library]
}

// add adds a new file from an upload.
func (n *news) add(u *upload, position int) map[string]any {
	added := n.version(u, position)
	added["id"], added["path"] = uuid.New().String(), u.Files[position].Path
	n.versions[added["version_id"].(string)] = maps.Clone(added)
	n.history[added["id"].(string)] = []string{added["version_id"].(string)}
	n.tell(added)
	return added
}

// version saves the chunks of a new version, and returns what else there is to know about it.
func (n *news) version(u *upload, position int) map[string]any {
	file, list := u.Files[position], []any{}
	for _, i := range file.Chunks {
		list = append(list, map[string]any{"name": u.Chunks[i].Name, "size": u.Chunks[i].Size})
	}
	id := uuid.New().String()
	n.chunks[id] = list
	return map[string]any{"version_id": id, "device": computerName, "size": file.Size, "content_id": file.ContentID, "modified_ns": file.ModifiedNS}
}

// tell gives a file the next number, and tells everybody who listens.
func (n *news) tell(file map[string]any) {
	n.change++
	file["change"] = n.change
	n.files = append(slices.DeleteFunc(n.files, func(f map[string]any) bool { return f["id"] == file["id"] }), file)
	close(n.changed)
	n.changed = make(chan struct{})
}

// downloadRoutes adds what's needed to download those files. mayUse is called with the lock.
func (f *fakeServer) downloadRoutes(mux *http.ServeMux, mayUse func(w http.ResponseWriter, r *http.Request, library string) bool) {
	with := func(route string, do func(r *http.Request, n *news) any) {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if mayUse(w, r, r.PathValue("id")) {
				json.NewEncoder(w).Encode(do(r, f.newsOf(r.PathValue("id"))))
			}
		})
	}
	with("GET /libraries/{id}/changes", func(r *http.Request, n *news) any {
		after, _ := strconv.Atoi(r.URL.Query().Get("after"))
		files := []map[string]any{}
		for _, file := range n.files {
			if file["change"].(int) > after {
				files = append(files, file)
			}
		}
		return map[string]any{"files": files}
	})
	with("POST /libraries/{id}/versions", func(r *http.Request, n *news) any {
		var body struct{ Versions []string }
		json.NewDecoder(r.Body).Decode(&body)
		lists := []any{}
		for _, version := range body.Versions {
			lists = append(lists, n.chunks[version])
		}
		return map[string]any{"versions": lists}
	})
	with("POST /libraries/{id}/links", func(r *http.Request, _ *news) any {
		f.batches.Add(1)
		var body struct{ Chunks [][]byte }
		json.NewDecoder(r.Body).Decode(&body)
		links := []any{}
		for _, name := range body.Chunks {
			links = append(links, map[string]any{"url": f.url.JoinPath("bucket", fmt.Sprintf("%x", name)).String() + "?X-Amz-Signature=" + signature})
		}
		return map[string]any{"links": links}
	})
	mux.HandleFunc("GET /bucket/{chunk}", func(w http.ResponseWriter, r *http.Request) {
		if f.fetch(w, r) {
			return
		}
		f.mu.Lock()
		sealed := f.bucket[r.PathValue("chunk")]
		if r.URL.Query().Get("X-Amz-Signature") != signature || r.Header.Get("Authorization") != "" {
			sealed = nil
		}
		if sealed != nil {
			f.fetched[r.PathValue("chunk")]++
		}
		f.mu.Unlock()
		if sealed == nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Write(sealed)
	})
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		library := r.URL.Query().Get("library") // these tests have one at a time
		for {
			f.mu.Lock()
			if !mayUse(w, r, library) {
				f.mu.Unlock()
				return
			}
			n := f.newsOf(library)
			line, changed := map[string]any{"library": library, "change": n.change}, n.changed
			f.mu.Unlock()
			json.NewEncoder(w).Encode(line)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-changed:
			}
		}
	})
}

// connect connects somebody's only library, and returns its folder.
func (c *wholeComputer) connect(t *testing.T, server *fakeServer, user string) (folder string) {
	t.Helper()
	eventually(t, "the library can be connected", func() bool {
		for id := range server.of(user) {
			got, err := c.libraries.ConnectLibrary(t.Context(), &daemonv1.ConnectLibraryRequest{LibraryId: id})
			folder = got.GetFolder()
			return err == nil && got.GetProblem() == 0
		}
		return false
	})
	return folder
}

// folder returns the state of the folder at path.
func (c *wholeComputer) folder(t *testing.T, path string) *daemonv1.FolderSync {
	t.Helper()
	stream, err := c.sync.WatchSync(t.Context(), &daemonv1.WatchSyncRequest{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range got.GetFolders() {
		if folder.GetPath() == path {
			return folder
		}
	}
	return nil
}

// holds says whether a folder has these files.
func holds(folder string, files map[string]string) bool {
	for name, content := range files {
		if got, err := os.ReadFile(filepath.Join(folder, name)); err != nil || string(got) != content {
			return false
		}
	}
	return true
}

// Two whole daemons of Ada, and files go both ways.
func TestDownloads(t *testing.T) {
	t.Parallel()
	server := newServer(t)
	mac, linux := startComputer(t, server, "ada", shortDir(t)), startComputer(t, server, "ada", shortDir(t))
	a, files := t.TempDir(), map[string]string{"small": "small", "empty": "", "large": noise(3, 9<<20)}
	write(t, a, files)
	mac.set(t, a)
	b := linux.connect(t, server, "ada")
	eventually(t, "the files are there", func() bool { return holds(b, files) })

	files["from linux"] = "hello"
	write(t, b, map[string]string{"from linux": "hello"})
	eventually(t, "it goes the other way too", func() bool { return holds(a, files) })
	for path, computer := range map[string]*wholeComputer{a: mac, b: linux} {
		eventually(t, "nothing is left to do", func() bool {
			f := computer.folder(t, path)
			return f.GetPhase() == daemonv1.FolderPhase_FOLDER_PHASE_WATCHING && f.GetChanges() == 0 && f.GetToDownload() == 0 && f.GetNotDownloaded() == 0
		})
	}
}

// A folder that somebody moved goes on where it is now. What changed meanwhile is synced, and nothing else.
func TestMovedFolder(t *testing.T) {
	t.Parallel()
	server := newServer(t)
	mac, linux := startComputer(t, server, "ada", shortDir(t)), startComputer(t, server, "ada", shortDir(t))
	a, files := t.TempDir(), map[string]string{"kept": "the same", "sub/edited": "one", "gone": "soon"}
	if err := os.Mkdir(filepath.Join(a, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, a, files)
	mac.set(t, a)
	eventually(t, "the files are on the server", func() bool { return server.has("ada", files) })
	b := linux.connect(t, server, "ada")
	eventually(t, "the files are there", func() bool { return holds(b, files) })

	moved := filepath.Join(t.TempDir(), "b")
	if err := os.Rename(b, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(moved, "gone")); err != nil {
		t.Fatal(err)
	}
	write(t, moved, map[string]string{"sub/edited": "two"})
	var library string
	for library = range server.of("ada") {
	}
	got, err := linux.libraries.ConnectLibrary(t.Context(), &daemonv1.ConnectLibraryRequest{LibraryId: library, Folder: moved, Instead: true})
	if err != nil || got.GetProblem() != 0 || got.GetFolder() != moved {
		t.Fatalf("got %v, %v", got, err)
	}
	eventually(t, "what changed is there too", func() bool { return holds(a, map[string]string{"kept": "the same", "sub/edited": "two"}) })
	eventually(t, "what was deleted is gone", func() bool {
		_, err := os.Stat(filepath.Join(a, "gone"))
		return errors.Is(err, fs.ErrNotExist)
	})
	if _, err := os.Stat(b); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the old place: got %v", err)
	}
}

// Bo signs in while a large file of Ada's is on its way. Nothing of hers is asked for in Bo's name or gets
// into Bo's folder, and it goes on where it was once she's back.
func TestSwitchWhileDownloading(t *testing.T) {
	t.Parallel()
	server := newServer(t)
	mac, linux := newComputer(t, server, "ada"), newComputer(t, server, "ada")
	a, b, large := t.TempDir(), t.TempDir(), map[string]string{"large": noise(4, 30<<20)}
	write(t, a, large)
	mac.choose(t, a)
	eventually(t, "it's on the server", func() bool { return server.has("ada", large) })

	var held atomic.Int32
	goOn := make(chan struct{})
	server.mu.Lock()
	server.fetch = func(_ http.ResponseWriter, r *http.Request) bool {
		if server.batches.Load() > 1 { // the first one is saved by then
			held.Add(1)
			defer held.Add(-1)
			select {
			case <-goOn:
			case <-r.Context().Done():
			}
		}
		return r.Context().Err() != nil
	}
	server.mu.Unlock()
	library := mac.Current().Folders[0].Library
	if _, err := linux.Connect(library, "a", b, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it's fetching", func() bool { return held.Load() > 0 })

	linux.Save(tokenOf("bo")) // Bo's token is here before the daemon knows that it's Bo
	time.Sleep(50 * time.Millisecond)
	linux.switchTo(t, "bo")
	other := t.TempDir()
	write(t, other, map[string]string{"bo's": "Bo's"})
	linux.choose(t, other)
	eventually(t, "it stops fetching", func() bool { return held.Load() == 0 })
	close(goOn)
	eventually(t, "Bo's file is there", func() bool { return server.has("bo", map[string]string{"bo's": "Bo's"}) })
	if holds(b, large) {
		t.Error("Ada's file arrived while Bo was signed in")
	}
	if list, err := os.ReadDir(other); err != nil || len(list) > 2 || holds(other, large) {
		t.Errorf("Bo's folder has %v, %v", list, err) // Bo's file, and .renao
	}

	linux.switchTo(t, "ada")
	eventually(t, "Ada's file is there", func() bool { return holds(b, large) })
	server.mu.Lock()
	defer server.mu.Unlock()
	if whose := server.accepted[library]; whose != "ada" {
		t.Errorf("%s used Ada's library", whose)
	}
	for chunk, n := range server.fetched {
		if n > 1 {
			t.Errorf("chunk %s was fetched %d times", chunk[:8], n)
		}
	}
}

// failFirst lets requests to the bucket fail in each way that has the link somewhere.
func failFirst(t *testing.T) func(w http.ResponseWriter, r *http.Request) bool {
	tries := make(chan int, 1)
	tries <- 0
	return func(w http.ResponseWriter, r *http.Request) bool {
		n := <-tries
		tries <- n + 1
		// Only one error of a round is in the log, so all of the first fail in the same way.
		switch {
		case n < 4: // Go's own error for this has the whole link
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return true
			}
			conn.Close()
		case n == 4:
			http.Error(w, "you sent "+r.URL.String(), http.StatusServiceUnavailable)
		case n == 5:
			http.Redirect(w, r, r.URL.String(), http.StatusTemporaryRedirect)
		case n == 6:
			http.Error(w, r.URL.String(), http.StatusForbidden)
		default:
			return false
		}
		return true
	}
}
