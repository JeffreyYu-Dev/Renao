// Package config reads the daemon's settings from the environment.
package config

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
)

// Config is the daemon's settings.
type Config struct {
	ServerURL *url.URL // RENAO_SERVER_URL
	// SyncFolder is what syncs until somebody chooses folders. Empty is nothing.
	SyncFolder string // RENAO_SYNC_FOLDER
	// Database is the file where the daemon keeps what it has to remember.
	Database string
	// Base is where folders are made for libraries from other computers: ~/Renao.
	Base string
}

// Load reads the settings.
func Load() (Config, error) {
	server, err := parseServerURL(cmp.Or(os.Getenv("RENAO_SERVER_URL"), "http://localhost:8080"))
	if err != nil {
		return Config{}, fmt.Errorf("RENAO_SERVER_URL: %w", err)
	}
	folder := os.Getenv("RENAO_SYNC_FOLDER")
	if folder != "" {
		if folder, err = filepath.Abs(folder); err != nil {
			return Config{}, fmt.Errorf("RENAO_SYNC_FOLDER: %w", err)
		}
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return Config{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Config{}, err
	}
	name := "renao"
	if runtime.GOOS == "darwin" {
		name = "Renao"
	}
	return Config{
		ServerURL:  server,
		SyncFolder: folder,
		Database:   filepath.Join(dir, name, "renao.db"),
		Base:       filepath.Join(home, "Renao"),
	}, nil
}

// parseServerURL refuses plain http, which would show tokens to the network,
// unless the server is on this computer.
func parseServerURL(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil {
		return nil, err
	}
	if u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("must be an http or https URL")
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if u.Scheme == "http" && u.Hostname() != "localhost" && !ip.IsLoopback() {
		return nil, errors.New("must use https unless the server is on this computer")
	}
	return u, nil
}
