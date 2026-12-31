package syncengine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// newsServer only has Listen, and a test decides how it goes.
type newsServer struct {
	Server
	mu     sync.Mutex
	asked  []string // the libraries of each connection
	open   int      // connections right now
	listen func(ctx context.Context, nth int, news func(library string, change int64)) error
}

func (s *newsServer) Listen(ctx context.Context, libraries []string, news func(library string, change int64)) error {
	s.mu.Lock()
	s.asked = append(s.asked, strings.Join(libraries, " "))
	nth := len(s.asked)
	s.open++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.open--
	}()
	return s.listen(ctx, nth, news)
}

func (s *newsServer) connections() (asked []string, open int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked), s.open
}

func startListener(t *testing.T, server Server) *listener {
	t.Helper()
	l := newListener(server)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.run(ctx, fast)
	}()
	t.Cleanup(func() { stop(); <-done })
	return l
}

// heardOf remembers news in order.
type heardOf struct {
	mu   sync.Mutex
	list []string
}

func (h *heardOf) by(who string) func(change int64) {
	return func(change int64) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.list = append(h.list, fmt.Sprint(who, " ", change))
	}
}

func (h *heardOf) has(line string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.list, line)
}

func TestListen(t *testing.T) {
	t.Parallel()
	server := &newsServer{listen: func(ctx context.Context, nth int, news func(library string, change int64)) error {
		news("x", int64(10*nth))
		news("y", int64(10*nth+1))
		news("nobody asked", 5)
		<-ctx.Done()
		return ctx.Err()
	}}
	l := startListener(t, server)
	time.Sleep(50 * time.Millisecond)
	if asked, _ := server.connections(); len(asked) > 0 {
		t.Errorf("it asked for %q, but there's no library", asked)
	}
	expect := func(asked string) {
		t.Helper()
		eventually(t, "one connection for "+asked, func() bool {
			all, open := server.connections()
			return open == 1 && all[len(all)-1] == asked
		})
	}
	var heard heardOf
	forgetX := l.add("x", heard.by("first"))
	expect("x")
	eventually(t, "news", func() bool { return heard.has("first 10") })
	before, _ := server.connections()
	forgetSecond := l.add("x", heard.by("second")) // the same library in another folder
	time.Sleep(50 * time.Millisecond)
	if now, _ := server.connections(); len(now) != len(before) {
		t.Errorf("it connected again: %q", now)
	}
	l.add("y", heard.by("third"))
	expect("x y")
	eventually(t, "news for all", func() bool { return heard.has("first 20") && heard.has("second 20") && heard.has("third 21") })
	forgetX()
	forgetSecond()
	expect("y")
}

func TestListenAgain(t *testing.T) {
	t.Parallel()
	var times []time.Time
	server := &newsServer{}
	server.listen = func(ctx context.Context, nth int, news func(library string, change int64)) error {
		times = append(times, time.Now())
		if nth < 8 {
			return errOffline
		}
		news("x", 1)
		<-ctx.Done()
		return ctx.Err()
	}
	l := startListener(t, server)
	var heard heardOf
	l.add("x", heard.by("x"))
	eventually(t, "it's back", func() bool { return heard.has("x 1") })
	if asked, _ := server.connections(); len(asked) != 8 {
		t.Errorf("it connected %d times, want 8", len(asked))
	}
	if first, last := times[1].Sub(times[0]), times[7].Sub(times[6]); first < fast.retry || last < fast.longestRetry {
		t.Errorf("it waited %s first and %s last", first, last)
	}
}
