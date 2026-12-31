package syncengine

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"sync/atomic"
	"testing"
	"time"
)

func (c *computer) pause(on bool) {
	c.t.Helper()
	if err := c.group.SetPaused(c.t.Context(), on); err != nil {
		c.t.Fatal(err)
	}
}

func (c *computer) overview() Overview {
	now, _ := c.group.overview()
	return now
}

// Somebody pauses in the middle of a large file, and the daemon stops and starts before they go on.
func TestPause(t *testing.T) {
	const large = 20 << 20
	stuck := func(chunks *atomic.Int64, reached chan struct{}) func(context.Context) error {
		return func(ctx context.Context) error {
			if chunks.Add(1) < 6 {
				return nil
			}
			select {
			case reached <- struct{}{}:
			default:
			}
			<-ctx.Done() // as if the network were slow
			return ctx.Err()
		}
	}
	for what, test := range map[string]func(t *testing.T, server *memoryServer, a, b *computer) (c *computer){
		"while uploading": func(t *testing.T, server *memoryServer, a, b *computer) *computer {
			reached := make(chan struct{}, 1)
			wait := stuck(&atomic.Int64{}, reached)
			server.sending = func(ctx context.Context, _ []byte) error { return wait(ctx) }
			a.start()
			<-reached
			return a
		},
		"while downloading": func(t *testing.T, server *memoryServer, a, b *computer) *computer {
			a.start()
			arrives(t, server, a.db, a.folder)
			reached := make(chan struct{}, 1)
			wait := stuck(&atomic.Int64{}, reached)
			server.onFetch(func(ctx context.Context, _ int) error { return wait(ctx) })
			b.start()
			<-reached
			return b
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			server := newMemoryServer(t)
			a, b := newComputer(t, server), newComputer(t, server)
			a.write("large", string(randomBytes(1, large)))
			c := test(t, server, a, b)
			quiet := func() {
				t.Helper()
				before := server.asked()
				time.Sleep(300 * time.Millisecond)
				if now := server.asked(); now != before || !c.overview().Paused {
					t.Errorf("%d calls while it's paused", now-before)
				}
			}
			c.pause(true)
			time.Sleep(100 * time.Millisecond) // what's under way ends
			quiet()
			c.write("small", "noticed")
			eventually(t, "it's noticed", func() bool {
				n, err := c.index().count(t.Context())
				return err == nil && n >= 1 && c.state().Changes == n
			})
			quiet()

			c.stop()
			server.mu.Lock()
			server.sending = func(context.Context, []byte) error { return nil }
			server.mu.Unlock()
			server.onFetch(func(context.Context, int) error { return nil })
			c.start()
			eventually(t, "it looked", func() bool { return c.state().Phase == Watching })
			time.Sleep(100 * time.Millisecond)
			quiet()
			c.pause(false)
			want := c.disk()
			want["large"] = string(randomBytes(1, large))
			if c == a {
				b.start()
			}
			expectAgreed(t, server, want, a, b)
			// What was on its way at that moment may go once more.
			if all, most := server.sends(); most > 2 {
				t.Errorf("one of %d chunks was sent %d times", all, most)
			}
			if all, most := server.fetches(); most > 2 {
				t.Errorf("one of %d chunks was fetched %d times", all, most)
			}
			if c.overview().Paused {
				t.Error("it's still paused")
			}
		})
	}
}

// Two computers are paused and go on at any moment while files change. In the end they're the same.
func TestPauseRandom(t *testing.T) {
	seeds := uint64(40)
	if raceEnabled {
		seeds = 8
	}
	for seed := range seeds {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(seed, 7))
			server := newMemoryServer(t)
			computers := []*computer{newComputer(t, server).start(), newComputer(t, server).start()}
			// Each has files of its own, so that nobody has to choose between two edits. And no file ever has
			// the name of a folder, because somebody would have to rename one.
			want := []map[string]string{{}, {}}
			for change := range 40 {
				i := r.IntN(2)
				c, files := computers[i], want[i]
				somewhere := func() string {
					return fmt.Sprint(i, []string{"", "/x", "/x/y"}[r.IntN(3)], "/file", r.IntN(4))
				}
				from, to := somewhere(), somewhere()
				_, there := files[from]
				switch n := r.IntN(6); {
				case n == 0 && there:
					c.remove(from)
					delete(files, from)
				case n < 3 && there && from != to:
					c.rename(from, to)
					files[to] = files[from]
					delete(files, from)
				default:
					files[to] = string(randomBytes(uint64(change), 1+r.IntN(2000)))
					c.write(to, files[to])
				}
				computers[r.IntN(2)].pause(r.IntN(2) == 0)
				time.Sleep(time.Duration(r.IntN(40)) * time.Millisecond)
			}
			for _, c := range computers {
				c.pause(false)
			}
			maps.Copy(want[0], want[1])
			expectAgreed(t, server, want[0], computers...)
		})
	}
}

func TestUploadLimitStays(t *testing.T) {
	db, server := newDatabase(t), newMemoryServer(t)
	start := func(unset int64) *Group { return NewGroup(db, server, nil, Limits{Upload: unset}) }
	expect := func(g *Group, want int64) {
		t.Helper()
		if now, _ := g.overview(); now.UploadLimit != want || server.limit != want {
			t.Errorf("got %d and %d, want %d", now.UploadLimit, server.limit, want)
		}
	}
	g := start(500)
	expect(g, 500)
	for _, limit := range []int64{2000, 0} {
		if err := g.SetUploadLimit(t.Context(), limit); err != nil {
			t.Fatal(err)
		}
		expect(g, limit)
		g = start(500) // what somebody chose counts more
		expect(g, limit)
	}
}

// Whoever watches hears of a pause at once, and nothing while nothing changes.
func TestWatchPause(t *testing.T) {
	c := newComputer(t, newMemoryServer(t)).start()
	eventually(t, "it looked", func() bool { return c.state().Phase == Watching })
	watching := c.group.Watch(t.Context())
	if first := <-watching; first.Paused || len(first.Folders) != 1 {
		t.Errorf("got %+v", first)
	}
	c.pause(true)
	if next := <-watching; !next.Paused {
		t.Errorf("got %+v", next)
	}
	c.pause(true)
	select {
	case again := <-watching:
		t.Errorf("got %+v again", again)
	case <-time.After(2 * reportEvery):
	}
}
