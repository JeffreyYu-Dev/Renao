package syncengine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNewNeedsFolder(t *testing.T) {
	if _, err := New(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing folder was accepted")
	}
}

func TestProcess(t *testing.T) {
	folder := t.TempDir()
	engine, err := New(folder)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(folder, "file")
	if err := os.WriteFile(file, make([]byte, 3*maxChunkSize), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, folder, filepath.Join(folder, "deleted")} {
		if err := engine.process(path); err != nil {
			t.Errorf("process(%s): %v", path, err)
		}
	}
}
