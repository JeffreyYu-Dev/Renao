package socket

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// tempPath returns a place for a socket. t.TempDir is too long for one on macOS.
func tempPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "renao")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "renao", "daemon.sock")
}

func listen(t *testing.T, path string) net.Listener {
	t.Helper()
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func TestPath(t *testing.T) {
	for _, test := range []struct{ goos, runtimeDir, want string }{
		{"darwin", "", "/home/ada/Library/Application Support/Renao/daemon.sock"},
		{"darwin", "/run/user/1", "/home/ada/Library/Application Support/Renao/daemon.sock"},
		{"linux", "/run/user/1", "/run/user/1/renao/daemon.sock"},
		{"linux", "", "/home/ada/.config/renao/daemon.sock"},
	} {
		if got := defaultPath(test.goos, "/home/ada", test.runtimeDir); got != test.want {
			t.Errorf("defaultPath(%q, %q) = %q, want %q", test.goos, test.runtimeDir, got, test.want)
		}
	}

	t.Setenv("RENAO_SOCKET", "/tmp/x.sock")
	if got, err := Path(); err != nil || got != "/tmp/x.sock" {
		t.Errorf("Path() = %q, %v, want RENAO_SOCKET", got, err)
	}
}

func TestListenIsPrivate(t *testing.T) {
	path := tempPath(t)
	listen(t, path)
	for name, want := range map[string]os.FileMode{filepath.Dir(path): 0o700, path: 0o600} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s is %o, want %o", name, got, want)
		}
	}
}

func TestListenReplacesLeftover(t *testing.T) {
	path := tempPath(t)
	l := listen(t, path)
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("there should be a leftover: %v", err)
	}
	listen(t, path)
}

func TestListenInUse(t *testing.T) {
	path := tempPath(t)
	listen(t, path)
	if _, err := Listen(path); !errors.Is(err, ErrInUse) {
		t.Errorf("second Listen: got %v, want ErrInUse", err)
	}
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("the first one should still answer: %v", err)
	}
	conn.Close()
}

func TestListenKeepsOtherFiles(t *testing.T) {
	path := tempPath(t)
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(path); err == nil {
		t.Error("Listen replaced a file that isn't a socket")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "notes" {
		t.Errorf("the file has %q, %v, want it unchanged", got, err)
	}
}

func TestListenPathTooLong(t *testing.T) {
	dir := filepath.Dir(tempPath(t))
	for range 3 {
		dir = filepath.Join(dir, "a-folder-with-a-name-that-is-rather-long")
	}
	if _, err := Listen(filepath.Join(dir, "daemon.sock")); !errors.Is(err, errTooLong) {
		t.Errorf("got %v, want errTooLong", err)
	}
}
