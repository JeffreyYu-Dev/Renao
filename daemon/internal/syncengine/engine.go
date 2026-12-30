// Package syncengine watches a folder and splits the files that change in it
// into chunks.
package syncengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/rjeczalik/notify"

	"daemon/internal/mincdchash4"
)

const (
	minChunkSize = 16 << 10
	maxChunkSize = 64 << 10

	// eventBuffer is how many events can wait. More than that are dropped.
	eventBuffer = 1024
)

// Engine syncs one folder.
type Engine struct {
	folder  string
	chunker *mincdchash4.Chunker
}

// New returns an Engine for folder, which must exist.
func New(folder string) (*Engine, error) {
	folder, err := filepath.Abs(folder)
	if err != nil {
		return nil, fmt.Errorf("sync folder: %w", err)
	}
	// Events come with the real path, so links have to be followed first.
	if folder, err = filepath.EvalSymlinks(folder); err != nil {
		return nil, fmt.Errorf("sync folder: %w", err)
	}
	chunker, err := mincdchash4.New(minChunkSize, maxChunkSize)
	if err != nil {
		return nil, err
	}
	return &Engine{folder: folder, chunker: chunker}, nil
}

// Run watches the folder until ctx ends.
func (e *Engine) Run(ctx context.Context) error {
	events := make(chan notify.EventInfo, eventBuffer)
	if err := notify.Watch(filepath.Join(e.folder, "..."), events, notify.All); err != nil {
		return fmt.Errorf("watch %s: %w", e.folder, err)
	}
	defer notify.Stop(events)
	slog.Info("watching", "folder", e.folder)

	for {
		select {
		case <-ctx.Done():
			return nil
		case event := <-events:
			// TODO: skip files whose size and modified time haven't changed.
			if err := e.process(event.Path()); err != nil {
				slog.Error("process file", "path", event.Path(), "err", err)
			}
		}
	}
}

// process chunks the file at path. Anything that isn't a file is skipped.
func (e *Engine) process(path string) error {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // deletes and renames send events too
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}

	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	// TODO: hash, compress and encrypt each chunk, then write the manifest here
	// and on the server.
	chunks := 0
	for r := e.chunker.NewReader(file); ; chunks++ {
		chunk, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		slog.Debug("chunk", "path", path, "offset", chunk.Offset, "bytes", len(chunk.Data))
	}
	slog.Info("changed", "path", path, "bytes", info.Size(), "chunks", chunks)
	return nil
}
