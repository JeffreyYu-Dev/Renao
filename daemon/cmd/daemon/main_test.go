package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
	"daemon/internal/config"
	"daemon/internal/database"
	"daemon/internal/folders"
	"daemon/internal/session"
	"daemon/internal/socket"
	"daemon/internal/syncengine"
)

// emptyStore is a keychain without a token.
type emptyStore struct{}

func (emptyStore) Load() (string, error) { return "", session.ErrSignedOut }
func (emptyStore) Save(string) error     { return nil }
func (emptyStore) Delete() error         { return nil }

// startDaemon runs a daemon whose sync folder doesn't exist.
func startDaemon(t *testing.T) (path string, stop context.CancelFunc, stopped <-chan error) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "renao") // t.TempDir is too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path = filepath.Join(dir, "daemon.sock")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- run(ctx, testConfig(dir), emptyStore{}, path) }()
	return path, cancel, done
}

// tokenStore is a keychain with one token.
type tokenStore struct {
	mu    sync.Mutex
	token string
}

func (s *tokenStore) Load() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token == "" {
		return "", session.ErrSignedOut
	}
	return s.token, nil
}

func (s *tokenStore) Save(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = token
	return nil
}

func (s *tokenStore) Delete() error { return s.Save("") }

// newServer returns a server where a token's text is also the user's id.
func newServer(t *testing.T) *url.URL {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /auth/refresh", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Token string `json:"refresh_token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		json.NewEncoder(w).Encode(map[string]any{"access_token": body.Token, "refresh_token": body.Token, "expires_in": 900})
	})
	mux.HandleFunc("GET /me", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		json.NewEncoder(w).Encode(session.User{ID: id, Name: id, Email: id + "@example.com"})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return address
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never happened: ", what)
		}
	}
}

func testConfig(dir string) config.Config {
	return config.Config{
		ServerURL:  &url.URL{Scheme: "http", Host: "127.0.0.1:1"},
		SyncFolder: filepath.Join(dir, "missing"),
		Database:   filepath.Join(dir, "renao.db"),
	}
}

// watch waits until the daemon says who is signed in.
func watch(t *testing.T, path string) {
	t.Helper()
	conn, err := grpc.NewClient("unix:"+path, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	stream, err := daemonv1.NewSessionServiceClient(conn).WatchSession(ctx, &daemonv1.WatchSessionRequest{}, grpc.WaitForReady(true))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetSession().GetSignedOut() == nil {
		t.Errorf("got %v, want signed out", resp.GetSession())
	}
}

func TestMissingFolder(t *testing.T) {
	path, _, _ := startDaemon(t)
	watch(t, path)
}

func TestRemembersChosenFolders(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "renao") // t.TempDir is too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path, folder := filepath.Join(dir, "daemon.sock"), t.TempDir()
	conn, err := grpc.NewClient("unix:"+path, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := daemonv1.NewFolderServiceClient(conn)
	cfg, store := testConfig(dir), &tokenStore{token: "ada"}
	cfg.ServerURL = newServer(t)

	for _, starts := range []string{"first", "second"} {
		ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
		stopped := make(chan error, 1)
		go func() { stopped <- run(ctx, cfg, store, path) }()

		if starts == "first" {
			eventually(t, "Ada can choose", func() bool {
				_, err := client.SetFolders(ctx, &daemonv1.SetFoldersRequest{Paths: []string{folder}}, grpc.WaitForReady(true))
				if err != nil && status.Code(err) != codes.FailedPrecondition {
					t.Fatal(err)
				}
				return err == nil
			})
		}
		stream, err := client.WatchFolders(ctx, &daemonv1.WatchFoldersRequest{}, grpc.WaitForReady(true))
		if err != nil {
			t.Fatal(err)
		}
		got, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if !got.GetChosen() || !slices.Equal(got.GetPaths(), []string{folder}) {
			t.Errorf("the %s time: got %v, want %s", starts, got, folder)
		}
		stop()
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
	}
}

func TestSyncsChosenFolders(t *testing.T) {
	db, err := database.Open(t.Context(), filepath.Join(t.TempDir(), "renao.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	chosen, err := folders.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	group := syncengine.NewGroup(db)
	var syncing sync.WaitGroup
	defer syncing.Wait()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	syncing.Go(func() { group.Run(ctx, roots(chosen.Watch(ctx))) })

	a, b := t.TempDir(), t.TempDir()
	inner := filepath.Join(a, "inner") // syncs as part of a
	for _, dir := range []string{a, b, inner} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		user      string
		set, want []string
	}{
		{"ada", []string{a, inner}, []string{a + "/file", inner + "/file"}},
		{"ada", []string{b}, []string{b + "/file"}},
		{user: "bo"},
		{user: "ada", want: []string{b + "/file"}},
		{user: ""},
		{"ada", []string{}, nil},
	} {
		if err := chosen.SetUser(step.user); err != nil {
			t.Fatal(err)
		}
		if step.set != nil {
			if err := chosen.Set(step.set); err != nil {
				t.Fatal(err)
			}
		}
		var got []string
		for range 200 {
			got = nil
			if err := group.Changes(ctx, func(folder string, files []syncengine.File) error {
				for _, file := range files {
					got = append(got, filepath.Join(folder, file.Path))
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if slices.Equal(got, step.want) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !slices.Equal(got, step.want) {
			t.Errorf("%q chose %q: got %q, want %q", step.user, step.set, got, step.want)
		}
	}
}

func TestStopsWhileWatched(t *testing.T) {
	path, stop, stopped := startDaemon(t)
	watch(t, path)
	stop()
	select {
	case err := <-stopped:
		if err != nil {
			t.Errorf("run: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("still running after a second")
	}
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the socket is still there: %v", err)
	}
}

func TestAlreadyRunning(t *testing.T) {
	path, _, _ := startDaemon(t)
	watch(t, path)
	err := run(t.Context(), testConfig(t.TempDir()), emptyStore{}, path)
	if !errors.Is(err, socket.ErrInUse) {
		t.Errorf("a second daemon: got %v, want ErrInUse", err)
	}
}

func TestFollow(t *testing.T) {
	ada := session.User{ID: "ada"}
	statuses := make(chan session.Status, 20)
	for _, status := range []session.Status{
		{State: session.Unavailable},
		{State: session.SignedIn, User: ada},
		{State: session.Unavailable, User: ada},
		{State: session.SigningIn},
		{State: session.SignedIn, User: session.User{ID: "bo"}},
		{State: session.SignedOut},
		{State: session.SigningIn},
	} {
		statuses <- status
	}
	close(statuses)
	var got []string
	follow(statuses, func(id string) error {
		got = append(got, id)
		return errors.New("a failure doesn't stop it")
	})
	if want := []string{"ada", "bo", ""}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
