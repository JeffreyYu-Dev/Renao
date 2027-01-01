package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
	"daemon/internal/chunks"
	"daemon/internal/cloud"
	"daemon/internal/database"
	"daemon/internal/folders"
	"daemon/internal/session"
	"daemon/internal/syncengine"
)

// tokenOf returns a token for somebody. It's easy to find in a log.
func tokenOf(user string) string { return "secret-token-of-" + user }

type library struct {
	owner, name string
	key         []byte
}

// fakeServer has users, libraries and keys, like the real one.
type fakeServer struct {
	url *url.URL

	mu        sync.Mutex
	libraries map[string]library
	keysSent  map[string]int
	uploads
}

func newServer(t *testing.T) *fakeServer {
	t.Helper()
	f := &fakeServer{libraries: map[string]library{}, keysSent: map[string]int{}}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, body any) { json.NewEncoder(w).Encode(body) }
	user := func(r *http.Request) string {
		return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "+tokenOf(""))
	}
	mux.HandleFunc("POST /auth/refresh", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Token string `json:"refresh_token"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		reply(w, map[string]any{"access_token": body.Token, "refresh_token": body.Token, "expires_in": 900})
	})
	mux.HandleFunc("GET /me", func(w http.ResponseWriter, r *http.Request) {
		reply(w, session.User{ID: user(r), Name: user(r), Email: user(r) + "@example.com"})
	})
	mux.HandleFunc("GET /libraries", func(w http.ResponseWriter, r *http.Request) {
		list := []cloud.Library{}
		for id, name := range f.of(user(r)) {
			list = append(list, cloud.Library{ID: id, Name: name})
		}
		reply(w, map[string]any{"libraries": list})
	})
	mux.HandleFunc("POST /libraries", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID   string `json:"id"`
			User string `json:"user_id"`
			Name string `json:"name"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		if body.User != user(r) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if _, ok := f.libraries[body.ID]; !ok {
			key := make([]byte, 32)
			rand.Read(key)
			f.libraries[body.ID] = library{owner: body.User, name: body.Name, key: key}
		}
		reply(w, map[string]any{})
	})
	mux.HandleFunc("GET /libraries/{id}/key", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		found, ok := f.libraries[r.PathValue("id")]
		if !ok || found.owner != user(r) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f.keysSent[r.PathValue("id")]++
		reply(w, map[string][]byte{"key": found.key})
	})
	f.uploadRoutes(mux, user)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	var err error
	if f.url, err = url.Parse(server.URL); err != nil {
		t.Fatal(err)
	}
	return f
}

// of returns the names of somebody's libraries by id.
func (f *fakeServer) of(user string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	names := map[string]string{}
	for id, l := range f.libraries {
		if l.owner == user {
			names[id] = l.name
		}
	}
	return names
}

// sent returns how many times a library's key was asked for.
func (f *fakeServer) sent(library string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keysSent[library]
}

// wholeComputer is a daemon that's reached through its socket.
type wholeComputer struct {
	base      string
	folders   daemonv1.FolderServiceClient
	libraries daemonv1.LibraryServiceClient
	sync      daemonv1.SyncServiceClient
	stop      func()
}

// shortDir returns a folder for a socket. t.TempDir is too long for one.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "renao")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func startComputer(t *testing.T, server *fakeServer, user, dir string) *wholeComputer {
	t.Helper()
	cfg, path := testConfig(dir), filepath.Join(dir, "daemon.sock")
	cfg.ServerURL = server.url
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- run(ctx, cfg, &tokenStore{token: tokenOf(user)}, path) }()
	conn, err := grpc.NewClient("unix:"+path, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.WaitForReady(true)))
	if err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		conn.Close()
		cancel()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	return &wholeComputer{cfg.Base, daemonv1.NewFolderServiceClient(conn), daemonv1.NewLibraryServiceClient(conn), daemonv1.NewSyncServiceClient(conn), stop}
}

// set chooses a folder, once the daemon knows who is signed in.
func (c *wholeComputer) set(t *testing.T, folder string) {
	t.Helper()
	eventually(t, "somebody can choose", func() bool {
		_, err := c.folders.SetFolders(t.Context(), &daemonv1.SetFoldersRequest{Paths: []string{folder}})
		if err != nil && status.Code(err) != codes.FailedPrecondition {
			t.Fatal(err)
		}
		return err == nil
	})
}

// computer is a daemon without its socket.
type computer struct {
	*folders.Folders
	keeper *cloud.Keeper
	*tokenStore
}

// AccessToken stands in for the session.
func (c *computer) AccessToken(context.Context) (string, error) { return c.Load() }

func (c *computer) Forget(string) {}

func newComputer(t *testing.T, server *fakeServer, user string) *computer {
	t.Helper()
	db, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "renao.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c := &computer{tokenStore: &tokenStore{token: tokenOf(user)}}
	if c.Folders, err = folders.Open(t.Context(), db, filepath.Join(t.TempDir(), "Renao")); err != nil {
		t.Fatal(err)
	}
	c.switchTo(t, user)
	client := cloud.New(server.url, c)
	c.keeper = cloud.NewKeeper(client)
	group := syncengine.NewGroup(db, client, c.keeper.WaitForKeys, syncengine.Limits{AtOnce: 4})
	ctx, stop := context.WithCancel(t.Context())
	var running sync.WaitGroup
	running.Go(func() { c.keeper.Run(ctx, wanted(c.Watch(ctx)), c.MadeLibrary) })
	running.Go(func() { group.Run(ctx, roots(c.Watch(ctx))) })
	t.Cleanup(func() { stop(); running.Wait() })
	return c
}

func (c *computer) switchTo(t *testing.T, user string) {
	t.Helper()
	c.Save(tokenOf(user))
	if err := c.SetUser(user); err != nil {
		t.Fatal(err)
	}
}

func (c *computer) choose(t *testing.T, paths ...string) {
	t.Helper()
	if err := c.Set(paths); err != nil {
		t.Fatal(err)
	}
}

// keys waits for the keys of the folder at path.
func (c *computer) keys(t *testing.T, path string) (keys chunks.Keys) {
	t.Helper()
	eventually(t, "the keys of "+path, func() (ok bool) {
		for _, folder := range c.Current().Folders {
			if folder.Path == path && folder.OnServer {
				keys, ok = c.keeper.Keys(folder.Library)
			}
		}
		return ok
	})
	return keys
}

func TestMakesLibraries(t *testing.T) {
	server := newServer(t)
	mac := newComputer(t, server, "ada")
	outer := filepath.Join(t.TempDir(), "Documents")
	inner := filepath.Join(outer, "inner")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	mac.choose(t, outer, inner)
	mac.keys(t, outer)
	made := server.of("ada")
	if len(made) != 1 || made[mac.Current().Folders[0].Library] != "Documents" {
		t.Errorf("made %v", made)
	}
}

// Two whole daemons, and everything through their APIs.
func TestSecondComputer(t *testing.T) {
	server := newServer(t)
	mac, linux := startComputer(t, server, "ada", shortDir(t)), startComputer(t, server, "ada", shortDir(t))
	a := filepath.Join(t.TempDir(), "Projects")
	if err := os.Mkdir(a, 0o700); err != nil {
		t.Fatal(err)
	}
	mac.set(t, a)
	var library *daemonv1.Library
	eventually(t, "the library is there", func() bool {
		list, err := linux.libraries.ListLibraries(t.Context(), &daemonv1.ListLibrariesRequest{})
		if err != nil {
			t.Fatal(err)
		}
		for _, library = range list.GetLibraries() {
		}
		return library != nil
	})
	if library.GetName() != "Projects" || library.GetFolder() != "" {
		t.Errorf("Linux sees %v", library)
	}

	// The first time, Linux may not know yet who is signed in.
	var connected *daemonv1.ConnectLibraryResponse
	eventually(t, "Ada can connect", func() (ok bool) {
		var err error
		connected, err = linux.libraries.ConnectLibrary(t.Context(), &daemonv1.ConnectLibraryRequest{LibraryId: library.GetId()})
		if err != nil && status.Code(err) != codes.Unauthenticated {
			t.Fatal(err)
		}
		return err == nil
	})
	if connected.GetProblem() != 0 || connected.GetFolder() != filepath.Join(linux.base, "Projects") {
		t.Errorf("got %v", connected)
	}
	eventually(t, "both got the key", func() bool { return server.sent(library.GetId()) == 2 })
	if made := server.of("ada"); len(made) != 1 {
		t.Errorf("made %v", made)
	}
}

func TestSameKeysOnBothComputers(t *testing.T) {
	server := newServer(t)
	mac, linux := newComputer(t, server, "ada"), newComputer(t, server, "ada")
	a, b := t.TempDir(), t.TempDir()
	mac.choose(t, a)
	linux.choose(t, b)
	first := mac.keys(t, a)
	if linux.keys(t, b) == first {
		t.Error("two libraries have the same keys")
	}
	if _, err := linux.Connect(mac.Current().Folders[0].Library, "a", b, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the other keys", func() bool { return linux.keys(t, b) == first })
}

func TestSwitchingAccounts(t *testing.T) {
	server := newServer(t)
	mac := newComputer(t, server, "ada")
	a, late, b := t.TempDir(), t.TempDir(), t.TempDir()
	mac.choose(t, a)
	mac.keys(t, a)
	library := mac.Current().Folders[0].Library

	// Bo's token is here before the daemon knows that it's Bo.
	mac.Save(tokenOf("bo"))
	mac.choose(t, a, late)
	mac.switchTo(t, "bo")
	mac.choose(t, b)
	mac.keys(t, b)
	if _, ok := mac.keeper.Keys(library); ok {
		t.Error("Ada's key is still in memory")
	}
	if got := server.of("bo"); len(got) != 1 || got[mac.Current().Folders[0].Library] != filepath.Base(b) {
		t.Errorf("Bo has %v", got)
	}

	mac.switchTo(t, "ada")
	mac.keys(t, a)
	mac.keys(t, late)
	if got := server.of("ada"); len(got) != 2 || got[library] != filepath.Base(a) {
		t.Errorf("Ada has %v", got)
	}
}

func TestOddFolderNames(t *testing.T) {
	names := map[string]string{"a\nb": "a b", strings.Repeat("a", 255): strings.Repeat("a", 255)}
	if runtime.GOOS == "linux" {
		names["bad\xff"] = "bad\uFFFD"
	}
	server := newServer(t)
	mac := newComputer(t, server, "ada")
	for name, want := range names {
		path := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		mac.choose(t, path)
		mac.keys(t, path)
		if got := server.of("ada")[mac.Current().Folders[0].Library]; got != want {
			t.Errorf("%q is called %q, want %q", name, got, want)
		}
	}
}

// lockedBuffer is a log that many goroutines write to.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The whole daemon this time, with a library it can use and one that it can't.
func TestKeysStayOutOfTheLog(t *testing.T) {
	var log lockedBuffer
	old := slog.Default()
	defer slog.SetDefault(old)

	server, dir := newServer(t), shortDir(t)
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	mac := startComputer(t, server, "ada", dir)
	mac.set(t, t.TempDir())
	var id string
	eventually(t, "the library is ready", func() bool {
		for id = range server.of("ada") {
		}
		return id != "" && strings.Contains(log.String(), "library="+id)
	})
	server.mu.Lock()
	broken := server.libraries[id]
	secrets := [][]byte{broken.key, []byte(tokenOf(""))}
	server.mu.Unlock()
	keys, err := chunks.DeriveKeys(broken.key)
	if err != nil {
		t.Fatal(err)
	}
	secrets = append(secrets, keys.Naming[:], keys.Encryption[:])
	mac.stop()

	// A key that's too short can't be used.
	server.mu.Lock()
	server.libraries[id] = library{owner: "ada", key: broken.key[:31]}
	server.mu.Unlock()
	before := len(log.String())
	mac = startComputer(t, server, "ada", dir)
	eventually(t, "a warning", func() bool {
		return strings.Contains(log.String()[before:], "level=WARN msg=\"can't get a library ready")
	})
	mac.stop()
	secrets = append(secrets, broken.key[:31])

	got := log.String()
	for i, secret := range secrets {
		for _, form := range []string{
			string(secret), strings.Trim(strconv.Quote(string(secret)), `"`), strings.Trim(fmt.Sprint(secret), "[]"),
			hex.EncodeToString(secret), base64.StdEncoding.EncodeToString(secret),
		} {
			if strings.Contains(got, form) {
				t.Errorf("secret %d is in the log", i)
			}
		}
	}
}
