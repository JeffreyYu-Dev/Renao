package main

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"daemon/internal/api/daemonv1"
	"daemon/internal/config"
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
