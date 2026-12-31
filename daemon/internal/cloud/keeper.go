package cloud

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"daemon/internal/chunks"
)

const (
	// Waits after something failed. Each one is twice as long as the last.
	firstRetry = 5 * time.Second
	maxRetry   = 5 * time.Minute
)

// Wanted is a library that syncs on this computer.
type Wanted struct {
	User     string // whose it is
	Library  Library
	OnServer bool // it doesn't have to be made any more
}

// Keeper makes the libraries that sync here on the server, and keeps their keys, in
// memory only. It is safe for concurrent use.
type Keeper struct {
	client     *Client
	firstRetry time.Duration

	mu   sync.Mutex
	keys map[string]chunks.Keys // by library
	more chan struct{}          // closed and replaced whenever there are more
}

// NewKeeper returns a Keeper that asks client.
func NewKeeper(client *Client) *Keeper {
	return &Keeper{client: client, firstRetry: firstRetry, keys: map[string]chunks.Keys{}, more: make(chan struct{})}
}

// Keys returns a library's keys, if they're here yet.
func (k *Keeper) Keys(library string) (chunks.Keys, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	keys, ok := k.keys[library]
	return keys, ok
}

// WaitForKeys returns a library's keys once they're here, or an error if ctx ends first.
func (k *Keeper) WaitForKeys(ctx context.Context, library string) (chunks.Keys, error) {
	for {
		k.mu.Lock()
		keys, ok := k.keys[library]
		more := k.more
		k.mu.Unlock()
		if ok {
			return keys, nil
		}
		select {
		case <-ctx.Done():
			return chunks.Keys{}, ctx.Err()
		case <-more:
		}
	}
}

// Run gets whichever libraries came last ready, until the channel closes. It tells made
// when the server has a new one. Those that aren't wanted any more are forgotten.
func (k *Keeper) Run(ctx context.Context, wanted <-chan []Wanted, made func(library string) error) {
	running := map[Wanted]func(){} // and how to stop them
	for list := range wanted {
		next := map[Wanted]Wanted{}
		for _, one := range list {
			// Being on the server now is no reason to start again.
			same := one
			same.OnServer = false
			next[same] = one
		}
		for one, stop := range running {
			if _, ok := next[one]; !ok {
				stop()
				delete(running, one)
			}
		}
		for same, one := range next {
			if running[same] == nil {
				running[same] = k.start(ctx, one, made)
			}
		}
	}
	for _, stop := range running {
		stop()
	}
}

// start gets one library ready in the background, so that it can't hold up others.
// stop returns once that has ended and its keys are forgotten.
func (k *Keeper) start(ctx context.Context, one Wanted, made func(library string) error) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		k.prepare(ctx, one, made)
	}()
	return func() {
		cancel()
		<-done
		k.mu.Lock()
		defer k.mu.Unlock()
		delete(k.keys, one.Library.ID)
	}
}

// prepare tries until the library is ready or ctx ends.
func (k *Keeper) prepare(ctx context.Context, one Wanted, made func(library string) error) {
	for wait := k.firstRetry; ; wait = min(2*wait, maxRetry) {
		err := k.try(ctx, &one, made)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			slog.Info("a library is ready", "library", one.Library.ID)
			return
		}
		slog.Warn("can't get a library ready", "library", one.Library.ID, "err", err, "again in", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (k *Keeper) try(ctx context.Context, one *Wanted, made func(library string) error) error {
	if !one.OnServer {
		if err := k.client.MakeLibrary(ctx, one.User, one.Library); err != nil {
			return err
		}
		if err := made(one.Library.ID); err != nil {
			return err
		}
		one.OnServer = true
	}
	key, err := k.client.LibraryKey(ctx, one.Library.ID)
	if err != nil {
		return err
	}
	keys, err := chunks.DeriveKeys(key)
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.keys[one.Library.ID] = keys
	close(k.more)
	k.more = make(chan struct{})
	return nil
}
