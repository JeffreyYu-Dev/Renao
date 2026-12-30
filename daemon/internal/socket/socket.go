// Package socket is where programs on this computer reach the daemon: a Unix
// socket that only this user can open.
package socket

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// maxPath is the longest path macOS takes. Linux allows a few bytes more.
const maxPath = 103

// ErrInUse means another daemon is answering on the socket.
var ErrInUse = errors.New("another daemon is running")

var errTooLong = fmt.Errorf("a socket's path can't be longer than %d bytes", maxPath)

// Path returns where the socket is: RENAO_SOCKET, or this system's usual place.
// client/src/daemon.rs has to agree.
func Path() (string, error) {
	if path := os.Getenv("RENAO_SOCKET"); path != "" {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return defaultPath(runtime.GOOS, home, os.Getenv("XDG_RUNTIME_DIR")), nil
}

func defaultPath(goos, home, runtimeDir string) string {
	switch {
	case goos == "darwin":
		return filepath.Join(home, "Library", "Application Support", "Renao", "daemon.sock")
	case runtimeDir != "":
		return filepath.Join(runtimeDir, "renao", "daemon.sock")
	default:
		return filepath.Join(home, ".config", "renao", "daemon.sock")
	}
}

// Listen opens the socket at path, and makes its folder if there isn't one. It
// replaces a socket that an earlier daemon left behind, and returns ErrInUse if
// that daemon is still running.
func Listen(path string) (net.Listener, error) {
	if len(path) > maxPath {
		return nil, fmt.Errorf("listen on %s: %w", path, errTooLong)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := removeLeftover(path); err != nil {
		return nil, err
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// removeLeftover removes the socket at path if nothing answers on it.
func removeLeftover(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%s is in the way: it isn't a socket", path)
	}
	conn, err := net.Dial("unix", path)
	if err == nil {
		conn.Close()
		return ErrInUse
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return err
	}
	return os.Remove(path)
}
