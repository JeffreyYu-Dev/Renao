package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"daemon/internal/api/daemonv1"
	"daemon/internal/chunks"
)

// signature is in every link, and must never be anywhere else.
const signature = "secret-signature"

// uploads is what fakeServer has of files. Its lock is the server's.
type uploads struct {
	open     map[string]*upload
	bucket   map[string][]byte
	received map[string]int    // how often each chunk was sent
	files    map[string]string // contents by library and path
	news     map[string]*news  // by library
	fetched  map[string]int    // how often each chunk was fetched
	batches  atomic.Int32      // how often links to fetch chunks were asked for
	refused  int               // requests for somebody else's library or upload
	accepted map[string]string // whose token was accepted, by library
	send     func(w http.ResponseWriter, r *http.Request) (done bool)
	fetch    func(w http.ResponseWriter, r *http.Request) (done bool)
}

type upload struct {
	library string
	Chunks  []struct {
		Name []byte
		Size int
	}
	Files []struct {
		FileID     string `json:"file_id"`
		BasedOn    string `json:"based_on"`
		Side       bool
		Path       string
		Size       int64
		ContentID  []byte `json:"content_id"`
		ModifiedNS int64  `json:"modified_ns"`
		Chunks     []int
	}
}

func (u *upload) name(position int) string { return fmt.Sprintf("%x", u.Chunks[position].Name) }

func (f *fakeServer) missing(u *upload) []int {
	missing := []int{}
	for i := range u.Chunks {
		if f.bucket[u.name(i)] == nil {
			missing = append(missing, i)
		}
	}
	return missing
}

// uploadRoutes adds the routes to upload files.
func (f *fakeServer) uploadRoutes(mux *http.ServeMux, user func(r *http.Request) string) {
	f.open, f.bucket, f.received, f.files = map[string]*upload{}, map[string][]byte{}, map[string]int{}, map[string]string{}
	f.news, f.fetched, f.accepted = map[string]*news{}, map[string]int{}, map[string]string{}
	f.send = func(http.ResponseWriter, *http.Request) bool { return false }
	f.fetch = f.send
	reply := func(w http.ResponseWriter, body any) { json.NewEncoder(w).Encode(body) }
	// mayUse is called with the lock.
	mayUse := func(w http.ResponseWriter, r *http.Request, library string) bool {
		if f.libraries[library].owner != user(r) {
			f.refused++
			w.WriteHeader(http.StatusNotFound)
			return false
		}
		f.accepted[library] = user(r)
		return true
	}
	mux.HandleFunc("POST /libraries/{id}/uploads", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		library := r.PathValue("id")
		if !mayUse(w, r, library) {
			return
		}
		var body struct {
			ID string
			upload
		}
		json.NewDecoder(r.Body).Decode(&body)
		body.library = library
		if f.open[body.ID] == nil {
			f.open[body.ID] = &body.upload
		}
		reply(w, map[string]any{"missing": f.missing(f.open[body.ID])})
	})
	with := func(route string, do func(w http.ResponseWriter, r *http.Request, u *upload)) {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			u := f.open[r.PathValue("id")]
			if u == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if mayUse(w, r, u.library) {
				do(w, r, u)
			}
		})
	}
	with("GET /uploads/{id}", func(w http.ResponseWriter, _ *http.Request, u *upload) {
		reply(w, map[string]any{"missing": f.missing(u)})
	})
	with("POST /uploads/{id}/links", func(w http.ResponseWriter, r *http.Request, u *upload) {
		var body struct {
			Chunks []struct {
				Chunk  int
				SHA256 []byte
			}
		}
		json.NewDecoder(r.Body).Decode(&body)
		links := []any{}
		for _, c := range body.Chunks {
			links = append(links, map[string]any{
				"url":     f.url.JoinPath("bucket", u.name(c.Chunk)).String() + "?X-Amz-Signature=" + signature,
				"headers": map[string]string{"X-Sum": base64.StdEncoding.EncodeToString(c.SHA256)},
			})
		}
		reply(w, map[string]any{"links": links})
	})
	with("POST /uploads/{id}/stored", func(w http.ResponseWriter, r *http.Request, u *upload) {
		var body struct{ Chunks []int }
		json.NewDecoder(r.Body).Decode(&body)
		reply(w, map[string]any{"missing": slices.DeleteFunc(body.Chunks, func(i int) bool { return f.bucket[u.name(i)] != nil })})
	})
	with("POST /uploads/{id}/finish", func(w http.ResponseWriter, _ *http.Request, u *upload) {
		if missing := f.missing(u); len(missing) > 0 {
			reply(w, map[string]any{"missing": missing})
			return
		}
		results := []any{}
		for i, file := range u.Files {
			content, err := f.read(u, file.Chunks)
			if err != nil {
				slog.Error("a chunk can't be opened", "err", err)
			}
			if file.FileID != "" {
				results = append(results, f.newsOf(u.library).edit(u, i))
				continue
			}
			f.files[u.library+"/"+file.Path] = content
			added := f.newsOf(u.library).add(u, i)
			results = append(results, map[string]any{"result": "committed", "file_id": added["id"], "version_id": added["version_id"], "number": 1,
				"change": added["change"]})
		}
		reply(w, map[string]any{"files": results})
	})
	f.downloadRoutes(mux, mayUse)
	f.settleRoute(mux, mayUse)
	f.historyRoutes(mux, mayUse)
	mux.HandleFunc("PUT /bucket/{chunk}", func(w http.ResponseWriter, r *http.Request) {
		if f.send(w, r) {
			return
		}
		body, err := io.ReadAll(r.Body)
		sum := sha256.Sum256(body)
		if err != nil || r.URL.Query().Get("X-Amz-Signature") != signature || r.Header.Get("X-Sum") != base64.StdEncoding.EncodeToString(sum[:]) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.bucket[r.PathValue("chunk")] = body
		f.received[r.PathValue("chunk")]++
	})
}

// read opens what was stored with the library's key.
func (f *fakeServer) read(u *upload, positions []int) (string, error) {
	keys, err := chunks.DeriveKeys(f.libraries[u.library].key)
	if err != nil {
		return "", err
	}
	sealer, err := chunks.NewSealer()
	if err != nil {
		return "", err
	}
	var content strings.Builder
	for _, i := range positions {
		data, err := sealer.Open(keys, uuid.MustParse(u.library), chunks.Name(u.Chunks[i].Name), f.bucket[u.name(i)])
		if err != nil {
			return "", err
		}
		content.Write(data)
	}
	return content.String(), nil
}

// has says whether somebody's only library has exactly these files.
func (f *fakeServer) has(user string, files map[string]string) bool {
	libraries := f.of(user)
	f.mu.Lock()
	defer f.mu.Unlock()
	found := 0
	for library := range libraries {
		for path, content := range files {
			if got, ok := f.files[library+"/"+path]; ok && got == content {
				found++
			}
		}
	}
	return found == len(files) && len(libraries) == 1
}

func noise(seed uint64, n int) string {
	data := make([]byte, n)
	rand.NewChaCha8([32]byte{byte(seed)}).Read(data)
	return string(data)
}

func write(t *testing.T, folder string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// From choosing a folder to files on the server, through the whole daemon.
func TestUploads(t *testing.T) {
	t.Parallel()
	server := newServer(t)
	mac := startComputer(t, server, "ada", shortDir(t))
	folder, files := t.TempDir(), map[string]string{"small": "small", "empty": "", "large": noise(1, 9<<20)}
	write(t, folder, files)
	mac.set(t, folder)
	eventually(t, "the files are there", func() bool { return server.has("ada", files) })
	eventually(t, "nothing is left to upload", func() bool {
		f := mac.folder(t, folder)
		return f.GetPhase() == daemonv1.FolderPhase_FOLDER_PHASE_WATCHING && f.GetChanges() == 0
	})
	// Later changes arrive too.
	write(t, folder, map[string]string{"later": "later"})
	eventually(t, "a new file is there", func() bool { return server.has("ada", map[string]string{"later": "later"}) })
}

// Somebody else signs in while a large file is on its way. Nothing is done in their name,
// and it goes on where it was once its owner is back.
func TestSwitchWhileSending(t *testing.T) {
	t.Parallel()
	server := newServer(t)
	mac := newComputer(t, server, "ada")
	folder, large := t.TempDir(), map[string]string{"large": noise(2, 20<<20)}
	write(t, folder, large)
	sending, goOn := make(chan struct{}, 100), make(chan struct{})
	server.send = func(_ http.ResponseWriter, r *http.Request) bool {
		sending <- struct{}{}
		if len(sending) > 4 { // some arrive
			select {
			case <-goOn:
			case <-r.Context().Done():
				return true
			}
		}
		return false
	}
	mac.choose(t, folder)
	eventually(t, "it's sending", func() bool { return len(sending) > 4 })
	library := mac.Current().Folders[0].Library

	mac.Save(tokenOf("bo")) // Bo's token is here before the daemon knows that it's Bo
	time.Sleep(50 * time.Millisecond)
	mac.switchTo(t, "bo")
	other := t.TempDir()
	write(t, other, map[string]string{"bo's": "Bo's"})
	mac.choose(t, other)
	close(goOn)
	eventually(t, "Bo's file is there", func() bool { return server.has("bo", map[string]string{"bo's": "Bo's"}) })
	if server.has("ada", large) {
		t.Error("Ada's file arrived while Bo was signed in")
	}

	mac.switchTo(t, "ada")
	eventually(t, "Ada's file is there", func() bool { return server.has("ada", large) })
	server.mu.Lock()
	defer server.mu.Unlock()
	if whose := server.accepted[library]; whose != "ada" {
		t.Errorf("%s used Ada's library", whose)
	}
	for chunk, n := range server.received {
		if n > 1 {
			t.Errorf("chunk %s was sent %d times", chunk[:8], n)
		}
	}
}

// Whoever has a link can use it, so it's as secret as a key.
func TestLinksStayOutOfTheLog(t *testing.T) {
	var log lockedBuffer
	old := slog.Default()
	defer slog.SetDefault(old)
	server := newServer(t)
	server.send, server.fetch = failFirst(t), failFirst(t)
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	mac := startComputer(t, server, "ada", shortDir(t))
	folder, files := t.TempDir(), map[string]string{"a": "a", "b": "b", "c": "c", "d": "d"}
	write(t, folder, files)
	mac.set(t, folder)
	eventually(t, "it's there in the end", func() bool { return server.has("ada", files) })
	linux := startComputer(t, server, "ada", shortDir(t))
	b := linux.connect(t, server, "ada")
	eventually(t, "it's on the other computer in the end", func() bool { return holds(b, files) })
	mac.stop()
	linux.stop()
	got := log.String()
	for _, failure := range []string{"can't upload for now", "can't download for now"} {
		if !strings.Contains(got, failure) {
			t.Errorf("%q isn't in the log: %s", failure, got)
		}
	}
	for _, secret := range []string{signature, "X-Amz", tokenOf("")} {
		if strings.Contains(got, secret) {
			t.Errorf("%s is in the log", secret)
		}
	}
}
