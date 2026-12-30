package main

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"daemon/internal/api/daemonv1"
	"daemon/internal/config"
	"daemon/internal/folders"
	"daemon/internal/session"
	"daemon/internal/socket"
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

	for _, starts := range []string{"first", "second"} {
		ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
		stopped := make(chan error, 1)
		go func() { stopped <- run(ctx, testConfig(dir), emptyStore{}, path) }()

		if starts == "first" {
			if _, err := client.SetFolders(ctx, &daemonv1.SetFoldersRequest{Paths: []string{folder}}, grpc.WaitForReady(true)); err != nil {
				t.Fatal(err)
			}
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
	var log lockedBuffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })

	a, b := realDir(t), realDir(t)
	chosen := make(chan folders.Status)
	go syncFolders(t.Context(), chosen)
	// changed writes a file until the engine for its folder notices.
	changed := func(folder string) bool {
		file := filepath.Join(folder, rand.Text())
		for range 20 {
			if err := os.WriteFile(file, []byte(rand.Text()), 0o600); err != nil {
				t.Fatal(err)
			}
			time.Sleep(50 * time.Millisecond)
			if strings.Contains(log.String(), "msg=changed path="+file) {
				return true
			}
		}
		return false
	}

	chosen <- folders.Status{Folders: []folders.Folder{{Path: a}}}
	if !changed(a) {
		t.Error("the first folder isn't syncing")
	}
	chosen <- folders.Status{Folders: []folders.Folder{{Path: b}}}
	if !changed(b) {
		t.Error("the new folder isn't syncing")
	}
	if changed(a) {
		t.Error("the old folder still is")
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// realDir is t.TempDir without links, as it shows up in the log.
func realDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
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
