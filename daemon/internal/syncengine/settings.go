package syncengine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
)

// The names of what somebody chose for all folders. It's about this computer, whoever is signed in.
const (
	pausedSetting = "paused"
	limitSetting  = "upload_limit"
)

// pause stops uploads and downloads for as long as somebody wants.
type pause struct {
	mu      sync.Mutex
	on      bool
	changed chan struct{} // closed and replaced at every change
}

func newPause() *pause { return &pause{changed: make(chan struct{})} }

func (p *pause) set(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.on != on {
		p.on = on
		close(p.changed)
		p.changed = make(chan struct{})
	}
}

func (p *pause) now() (on bool, changed <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.on, p.changed
}

// over waits until it's over. It returns false if ctx ends first.
func (p *pause) over(ctx context.Context) bool {
	for {
		on, changed := p.now()
		if !on {
			return ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-changed:
		}
	}
}

// until returns a context that ends when it begins.
func (p *pause) until(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, stop := context.WithCancel(ctx)
	on, changed := p.now()
	if on {
		stop()
		return ctx, stop
	}
	go func() {
		select {
		case <-ctx.Done():
		case <-changed:
			stop()
		}
	}()
	return ctx, stop
}

// SetPaused stops all uploads and downloads, or lets them go on. It stays like that over a restart.
// What changes here is still noticed.
func (g *Group) SetPaused(ctx context.Context, paused bool) error {
	return g.choose(ctx, pausedSetting, paused, func() {
		g.pause.set(paused)
		g.paused = paused
	})
}

// SetUploadLimit lets all uploads together send up to that many bytes a second, or as many as they can
// if it's 0. It stays like that over a restart.
func (g *Group) SetUploadLimit(ctx context.Context, bytes int64) error {
	return g.choose(ctx, limitSetting, bytes, func() {
		if g.server != nil {
			g.server.LimitUploads(bytes)
		}
		g.uploadLimit = bytes
	})
}

// choose saves a setting, and then uses it.
func (g *Group) choose(ctx context.Context, name string, value any, use func()) error {
	g.choosing.Lock() // or what's saved could be another one than what's used
	defer g.choosing.Unlock()
	if _, err := g.db.ExecContext(ctx, `
		INSERT INTO settings (name, value) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET value = excluded.value`, name, value); err != nil {
		return fmt.Errorf("save a setting: %w", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	use()
	g.tell()
	return nil
}

// recall uses what was chosen before a restart.
func (g *Group) recall(limits Limits) {
	read := func(name string, unset int64) int64 {
		value := unset
		err := g.db.QueryRow(`SELECT value FROM settings WHERE name = ?`, name).Scan(&value)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			slog.Error("can't read a setting", "setting", name, "err", err)
		}
		return value
	}
	g.paused = read(pausedSetting, 0) != 0
	g.pause.set(g.paused)
	g.uploadLimit = read(limitSetting, limits.Upload)
	if g.server != nil && g.uploadLimit > 0 {
		g.server.LimitUploads(g.uploadLimit)
	}
}
