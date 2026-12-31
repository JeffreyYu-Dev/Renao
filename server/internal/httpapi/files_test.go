package httpapi

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"

	"server/internal/bucket"
	"server/internal/files"
)

const testBucketSecret = "renao-development"

// newTestBucket returns the one in TEST_BUCKET_URL, or else a stand-in that takes anything.
func newTestBucket(t *testing.T) files.Bucket {
	t.Helper()
	if address := os.Getenv("TEST_BUCKET_URL"); address != "" {
		return realBucket(t, address)
	}
	b := &fakeBucket{sizes: map[string]int64{}}
	server := httptest.NewServer(b)
	t.Cleanup(server.Close)
	b.url = server.URL
	return b
}

func realBucket(t *testing.T, address string) *bucket.Bucket {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	return bucket.New(bucket.Settings{URL: u, PublicURL: u, Region: "auto",
		Name: cmp.Or(os.Getenv("TEST_BUCKET_NAME"), "renao"), Key: cmp.Or(os.Getenv("TEST_BUCKET_KEY"), "renao"),
		Secret: cmp.Or(os.Getenv("TEST_BUCKET_SECRET"), testBucketSecret)})
}

type fakeBucket struct {
	url   string
	mu    sync.Mutex
	sizes map[string]int64
}

func (b *fakeBucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n, _ := io.Copy(io.Discard, r.Body)
	b.mu.Lock()
	defer b.mu.Unlock()
	if r.Method == http.MethodPut {
		b.sizes[r.URL.Path] = n
	} else if n, ok := b.sizes[r.URL.Path]; ok {
		w.Write(make([]byte, n))
	} else {
		w.WriteHeader(http.StatusNotFound)
	}
}

func (b *fakeBucket) Download(_ context.Context, object uuid.UUID) (bucket.Link, error) {
	return bucket.Link{URL: b.url + "/" + object.String()}, nil
}

func (b *fakeBucket) Link(_ context.Context, object uuid.UUID, _ int64, _ [32]byte) (bucket.Link, error) {
	return bucket.Link{URL: b.url + "/" + object.String()}, nil
}

func (b *fakeBucket) Size(_ context.Context, object uuid.UUID) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n, ok := b.sizes["/"+object.String()]; ok {
		return n, nil
	}
	return 0, bucket.ErrMissing
}

// newLibrary makes one for somebody.
func (ts *testServer) newLibrary(t *testing.T, p person) string {
	t.Helper()
	id := uuid.New().String()
	ts.want(t, http.DefaultClient, p.makes(id, "Documents"), http.StatusOK)
	return id
}

func post(p person, path string, body any) request {
	return request{method: "POST", path: path, bearer: p.token, body: body}
}

// one returns an upload of a file with these chunks, which are 3 bytes each.
func one(path string, chunks ...string) files.Upload {
	u := files.Upload{ID: uuid.New()}
	whole := sha256.Sum256([]byte(strings.Join(chunks, "")))
	file := files.NewVersion{Path: path, ContentID: whole[:], ModifiedNS: 1}
	for i, chunk := range chunks {
		name := sha256.Sum256([]byte(chunk))
		u.Chunks = append(u.Chunks, files.Chunk{Name: name[:], Size: len(chunk)})
		file.Chunks, file.Size = append(file.Chunks, i), file.Size+int64(len(chunk))
	}
	u.Files = []files.NewVersion{file}
	return u
}

type missing struct {
	Missing []int `json:"missing"`
}

func (ts *testServer) call(t *testing.T, r request, out any) {
	t.Helper()
	if status := ts.send(t, http.DefaultClient, r, out); status != http.StatusOK {
		t.Fatalf("%s %s: got %d", r.method, r.path, status)
	}
}

func TestUploadRoutes(t *testing.T) {
	ts := newTestServer(t)
	ada := ts.signInAs(t, "ada@example.com")
	library := ts.newLibrary(t, ada)
	u := one("Notes/a.txt", "one", "two")

	var left missing
	ts.call(t, post(ada, "/libraries/"+library+"/uploads", u), &left)
	if len(left.Missing) != 2 {
		t.Fatalf("missing %v", left.Missing)
	}
	path := "/uploads/" + u.ID.String()
	sealed := []byte(strings.Repeat("x", 45))
	sum := sha256.Sum256(sealed)
	var links struct {
		Links []bucket.Link `json:"links"`
	}
	ts.call(t, post(ada, path+"/links", map[string]any{"chunks": []files.Sealed{{Chunk: 1, Size: 45, SHA256: sum[:]}, {Chunk: 0, Size: 45, SHA256: sum[:]}}}), &links)
	if len(links.Links) != 2 {
		t.Fatalf("got %d links", len(links.Links))
	}
	send := func(link bucket.Link) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, link.URL, bytes.NewReader(sealed))
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range link.Headers {
			req.Header.Set(name, value)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("the bucket says %d", resp.StatusCode)
		}
	}
	send(links.Links[0])
	ts.call(t, post(ada, path+"/stored", map[string]any{"chunks": []int{0, 1}}), &left)
	if len(left.Missing) != 1 || left.Missing[0] != 0 {
		t.Errorf("after one chunk: missing %v", left.Missing)
	}
	ts.call(t, request{method: "GET", path: path, bearer: ada.token}, &left)
	if len(left.Missing) != 1 || left.Missing[0] != 0 {
		t.Errorf("asked: missing %v", left.Missing)
	}
	var finished files.Finished
	ts.call(t, post(ada, path+"/finish", nil), &finished)
	if len(finished.Missing) != 1 || len(finished.Files) != 0 {
		t.Errorf("too early: got %+v", finished)
	}
	send(links.Links[1])
	ts.call(t, post(ada, path+"/stored", map[string]any{"chunks": []int{0}}), &left)
	if left.Missing == nil || len(left.Missing) != 0 {
		t.Errorf("after both: missing %v", left.Missing)
	}
	finished = files.Finished{}
	ts.call(t, post(ada, path+"/finish", nil), &finished)
	if len(finished.Files) != 1 || finished.Files[0].Result != files.Committed {
		t.Fatalf("got %+v", finished)
	}
	var device string
	if err := ts.db.QueryRow(t.Context(), `SELECT device_name FROM versions`).Scan(&device); err != nil || device != "Mac" {
		t.Errorf("the device is %q, %v", device, err)
	}
	var results struct {
		Results []files.Outcome `json:"results"`
	}
	file := finished.Files[0]
	ts.expectDownload(t, ada, library, u, file, len(sealed))
	ts.call(t, post(ada, "/libraries/"+library+"/changes", map[string]any{"changes": []files.Change{{FileID: file.FileID, BasedOn: file.VersionID, Deleted: true}}}), &results)
	if file.Change = 2; len(results.Results) != 1 || results.Results[0] != file {
		t.Errorf("got %+v", results)
	}
	ts.call(t, post(ada, "/libraries/"+library+"/settle", nothingToSettle()), &results)
	if len(results.Results) != 1 || results.Results[0].Result != files.Outdated {
		t.Errorf("got %+v", results)
	}

	for _, bad := range []request{
		post(ada, "/libraries/"+library+"/uploads", files.Upload{}),
		post(ada, "/libraries/"+library+"/uploads", "text"),
		post(ada, path+"/links", map[string]any{"chunks": []files.Sealed{}}),
		post(ada, path+"/stored", map[string]any{"chunks": []int{7}}),
		post(ada, path+"/stored", "text"),
		post(ada, "/libraries/"+library+"/changes", map[string]any{}),
		post(ada, "/libraries/"+library+"/settle", map[string]any{}),
		{method: "GET", path: "/libraries/" + library + "/changes", bearer: ada.token},
		{method: "GET", path: "/libraries/" + library + "/changes?after=x", bearer: ada.token},
		{method: "GET", path: "/libraries/" + library + "/changes?after=-1", bearer: ada.token},
		post(ada, "/libraries/"+library+"/versions", map[string]any{"versions": []string{}}),
		post(ada, "/libraries/"+library+"/versions", map[string]any{"versions": []string{"x"}}),
		post(ada, "/libraries/"+library+"/links", map[string]any{"chunks": [][]byte{}}),
	} {
		ts.want(t, http.DefaultClient, bad, http.StatusBadRequest)
	}
}

// expectDownload gets the only file of a library back, as another computer does.
func (ts *testServer) expectDownload(t *testing.T, p person, library string, u files.Upload, file files.Outcome, size int) {
	t.Helper()
	var changes struct {
		Files []files.File `json:"files"`
	}
	ts.call(t, request{method: "GET", path: "/libraries/" + library + "/changes?after=0", bearer: p.token}, &changes)
	if len(changes.Files) != 1 || changes.Files[0].Path != u.Files[0].Path || changes.Files[0].VersionID != file.VersionID {
		t.Fatalf("got %+v", changes)
	}
	var versions struct {
		Versions [][]files.Chunk `json:"versions"`
	}
	ts.call(t, post(p, "/libraries/"+library+"/versions", map[string]any{"versions": []uuid.UUID{file.VersionID}}), &versions)
	if len(versions.Versions) != 1 || len(versions.Versions[0]) != 2 {
		t.Fatalf("got %+v", versions)
	}
	var links struct {
		Links []bucket.Link `json:"links"`
	}
	ts.call(t, post(p, "/libraries/"+library+"/links", map[string]any{"chunks": [][]byte{versions.Versions[0][0].Name}}), &links)
	if len(links.Links) != 1 {
		t.Fatalf("got %d links", len(links.Links))
	}
	resp, err := http.Get(links.Links[0].URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != http.StatusOK || len(body) != size {
		t.Errorf("got %d, %d bytes, %v", resp.StatusCode, len(body), err)
	}
}

func everyFileRoute(p person, library, upload string) []request {
	name := sha256.Sum256(nil)
	return []request{
		post(p, "/libraries/"+library+"/uploads", one("b", "one")),
		{method: "GET", path: "/uploads/" + upload, bearer: p.token},
		post(p, "/uploads/"+upload+"/links", map[string]any{"chunks": []files.Sealed{{Size: 45, SHA256: name[:]}}}),
		post(p, "/uploads/"+upload+"/stored", map[string]any{"chunks": []int{0}}),
		post(p, "/uploads/"+upload+"/finish", nil),
		post(p, "/libraries/"+library+"/changes", map[string]any{"changes": []files.Change{{FileID: uuid.New(), BasedOn: uuid.New(), Deleted: true}}}),
		{method: "GET", path: "/libraries/" + library + "/changes?after=0", bearer: p.token},
		post(p, "/libraries/"+library+"/versions", map[string]any{"versions": []uuid.UUID{uuid.New()}}),
		post(p, "/libraries/"+library+"/links", map[string]any{"chunks": [][]byte{name[:]}}),
		post(p, "/libraries/"+library+"/settle", nothingToSettle()),
	}
}

func nothingToSettle() map[string]any {
	seen := uuid.New()
	return map[string]any{"files": []files.Settling{{FileID: uuid.New(), Keep: seen, Seen: []uuid.UUID{seen}}}}
}

func TestSomebodyElsesFiles(t *testing.T) {
	ts := newTestServer(t)
	ada, bo := ts.signInAs(t, "ada@example.com"), ts.signInAs(t, "bo@example.com")
	library, u := ts.newLibrary(t, ada), one("a", "one")
	ts.want(t, http.DefaultClient, post(ada, "/libraries/"+library+"/uploads", u), http.StatusOK)
	for _, r := range append(everyFileRoute(bo, library, u.ID.String()), everyFileRoute(ada, "nope", "nope")...) {
		ts.want(t, http.DefaultClient, r, http.StatusNotFound)
	}
}

func TestStorageRoute(t *testing.T) {
	ts := newTestServer(t)
	ada, got := ts.signInAs(t, "ada@example.com"), map[string]int64{}
	ts.call(t, request{method: "GET", path: "/me/storage", bearer: ada.token}, &got)
	if used, there := got["used_bytes"]; !there || used != 0 || got["limit_bytes"] <= 0 {
		t.Errorf("got %v", got)
	}
}

func TestUploadsNeedSignIn(t *testing.T) {
	ts := newTestServer(t)
	ts.want(t, http.DefaultClient, request{method: "GET", path: "/me/storage"}, http.StatusUnauthorized)
	for _, r := range everyFileRoute(person{}, "x", "x") {
		ts.want(t, http.DefaultClient, r, http.StatusUnauthorized)
	}
}

// raw sends a body as it is, and returns the status.
func (ts *testServer) raw(t *testing.T, method, path, token string, body io.Reader) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, ts.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestLimits(t *testing.T) {
	ts := newTestServer(t)
	ada := ts.signInAs(t, "ada@example.com")
	path := "/libraries/" + ts.newLibrary(t, ada) + "/uploads"
	upload := func(size int) io.Reader {
		text, err := json.Marshal(one(uuid.New().String(), "one"))
		if err != nil {
			t.Fatal(err)
		}
		// The space is in the middle, so all of it has to be read.
		return io.MultiReader(bytes.NewReader(text[:len(text)-1]), strings.NewReader(strings.Repeat(" ", size-len(text))+"}"))
	}
	if got := ts.raw(t, "POST", path, ada.token, upload(8<<20)); got != http.StatusOK {
		t.Errorf("8 MB: got %d", got)
	}
	if got := ts.raw(t, "POST", path, ada.token, upload(8<<20+1)); got != http.StatusRequestEntityTooLarge {
		t.Errorf("one byte more: got %d", got)
	}
	if got := ts.raw(t, "PATCH", "/me", ada.token, strings.NewReader(strings.Repeat(" ", 17<<10)+`{"name": "Ada"}`)); got != http.StatusBadRequest {
		t.Errorf("17 KB to /me: got %d", got)
	}
}

// slowly gives its text in two halves, with a pause.
type slowly struct {
	halves []string
	pause  time.Duration
}

func (s *slowly) Read(p []byte) (int, error) {
	if len(s.halves) == 0 {
		return 0, io.EOF
	}
	if len(s.halves) == 1 {
		time.Sleep(s.pause)
	}
	n := copy(p, s.halves[0])
	s.halves = s.halves[1:]
	return n, nil
}

func TestSlowUploads(t *testing.T) {
	ts := newTestServer(t, func(config *http.Server) {
		config.ReadTimeout, config.WriteTimeout = 300*time.Millisecond, 300*time.Millisecond
	})
	ada := ts.signInAs(t, "ada@example.com")
	path := "/libraries/" + ts.newLibrary(t, ada) + "/uploads"
	text, err := json.Marshal(one("a", "one"))
	if err != nil {
		t.Fatal(err)
	}
	slow := func(text string) io.Reader {
		return &slowly{halves: []string{text[:len(text)/2], text[len(text)/2:]}, pause: time.Second}
	}
	if got := ts.raw(t, "POST", path, ada.token, slow(string(text))); got != http.StatusOK {
		t.Errorf("an upload: got %d", got)
	}
	if got := ts.raw(t, "PATCH", "/me", ada.token, slow(`{"name": "Ada L"}`)); got == http.StatusOK {
		t.Error("other routes wait as long")
	}
}

func TestLinksStayOutOfTheLog(t *testing.T) {
	var log lockedBuffer
	oldGin, oldGinErr, oldSlog := gin.DefaultWriter, gin.DefaultErrorWriter, slog.Default()
	gin.DefaultWriter, gin.DefaultErrorWriter = &log, &log
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer func() {
		gin.DefaultWriter, gin.DefaultErrorWriter = oldGin, oldGinErr
		slog.SetDefault(oldSlog)
	}()

	// A bucket that's away. Links are still signed, but nobody can look in it.
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	ts := newTestServer(t)
	ts.files.Bucket = realBucket(t, "http://"+closed.Addr().String())
	ada := ts.signInAs(t, "ada@example.com")
	library, u := ts.newLibrary(t, ada), one("a", "one")
	routes := everyFileRoute(ada, library, u.ID.String())
	ts.want(t, http.DefaultClient, post(ada, "/libraries/"+library+"/uploads", u), http.StatusOK)
	var links struct {
		Links []bucket.Link `json:"links"`
	}
	ts.call(t, routes[2], &links)
	if len(links.Links) != 1 || !strings.Contains(links.Links[0].URL, "X-Amz-Signature") {
		t.Fatalf("got %d links", len(links.Links))
	}
	ts.want(t, http.DefaultClient, routes[3], http.StatusInternalServerError)

	got := log.String()
	if !strings.Contains(got, "/uploads/"+u.ID.String()+"/links") || !strings.Contains(got, "look in the bucket") {
		t.Errorf("the log misses the requests, or that the bucket is away:\n%s", got)
	}
	for _, secret := range []string{"X-Amz", "Signature", testBucketSecret, ada.token} {
		if strings.Contains(got, secret) {
			t.Errorf("%q is in the log", secret)
		}
	}
}
