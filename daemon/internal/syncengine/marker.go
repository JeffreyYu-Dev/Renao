package syncengine

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const longestMarker = 100

var errNoMarker = errors.New("no marker")

// MakeMarker puts a marker in folder, or keeps the one that's there, and returns what
// it says. A folder without its marker isn't the one that was chosen: when a drive is
// unplugged, an empty folder can be left in its place.
func MakeMarker(folder string) (string, error) {
	marker, err := readMarker(folder)
	if !errors.Is(err, errNoMarker) {
		return marker, err
	}
	if err := os.Mkdir(filepath.Join(folder, hidden), 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	marker = rand.Text()
	return marker, os.WriteFile(markerFile(folder), []byte(marker), 0o600)
}

// HasMarker returns whether folder is there, and still the one that got marker.
func HasMarker(folder, marker string) bool {
	found, err := readMarker(folder)
	return err == nil && found == marker
}

// readMarker returns errNoMarker if there's none, or an unusable one that can be
// replaced.
func readMarker(folder string) (string, error) {
	dir, err := os.Lstat(filepath.Join(folder, hidden))
	if errors.Is(err, fs.ErrNotExist) {
		return "", errNoMarker
	}
	if err != nil {
		return "", err
	}
	if !dir.IsDir() {
		return "", fmt.Errorf("%s in %s isn't a folder", hidden, folder)
	}
	file, err := os.Lstat(markerFile(folder))
	if errors.Is(err, fs.ErrNotExist) {
		return "", errNoMarker
	}
	if err != nil {
		return "", err
	}
	if !file.Mode().IsRegular() {
		return "", fmt.Errorf("%s isn't a file", markerFile(folder))
	}
	if file.Size() == 0 || file.Size() > longestMarker {
		return "", errNoMarker
	}
	marker, err := os.ReadFile(markerFile(folder))
	return string(marker), err
}

func markerFile(folder string) string { return filepath.Join(folder, hidden, "id") }
