package syncengine

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Every chunk of a large file moves it on, both ways, and at the end there's nothing on its way.
func TestTransfers(t *testing.T) {
	t.Parallel()
	const size = 20 << 20
	server := newMemoryServer(t)
	a, b := newComputer(t, server), newComputer(t, server)
	a.write("d/large", string(randomBytes(1, size)))
	next := make(chan struct{})
	step := func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-next:
			return nil
		}
	}
	server.sending = func(ctx context.Context, _ []byte) error { return step(ctx) }
	server.onFetch(func(ctx context.Context, _ int) error { return step(ctx) })
	watch := func(c *computer, download bool) {
		t.Helper()
		last := int64(0)
		see := func() (o Overview, ok bool) {
			o = c.overview()
			if len(o.Transfers) == 0 {
				return o, false
			}
			one := o.Transfers[0]
			if len(o.Transfers) != 1 || one.Path != "d/large" || one.Folder != c.folder.Path || one.Download != download || one.Total != size {
				t.Fatalf("got %+v", o.Transfers)
			}
			if one.Done < last || one.Done > size {
				t.Fatalf("%d bytes are done after %d", one.Done, last)
			}
			if left := o.Folders[0].ToUploadBytes; !download && one.Done < size && left != size-one.Done {
				t.Errorf("%d bytes are left, but %d are done", left, one.Done)
			}
			return o, true
		}
		eventually(t, "it begins", func() bool { _, ok := see(); return ok })
		if download {
			eventually(t, "the time is known", func() bool { o, _ := see(); return o.Folders[0].ToDownloadBytes == size })
		} else {
			eventually(t, "what's left is known", func() bool { o, _ := see(); return o.Folders[0].ToUploadBytes == size })
		}
		for range 6 {
			next <- struct{}{}
			eventually(t, "it moves on", func() bool {
				o, ok := see()
				if !ok || o.Transfers[0].Done == last {
					return false
				}
				last = o.Transfers[0].Done
				return true
			})
		}
		time.Sleep(tooSoon)
		next <- struct{}{}
		eventually(t, "its speed is known", func() bool {
			o, _ := see()
			up, down := o.UploadSpeed, o.DownloadSpeed
			if download {
				up, down = down, up
			}
			return up > 0 && down == 0
		})
		stop := make(chan struct{})
		go func() {
			for {
				select {
				case next <- struct{}{}:
				case <-stop:
					return
				}
			}
		}()
		eventually(t, "it's done", func() bool {
			o := c.overview()
			return len(o.Transfers) == 0 && o.UploadSpeed == 0 && o.DownloadSpeed == 0 && o.Folders[0].ToUploadBytes == 0 &&
				o.Folders[0].ToDownload == 0 && o.Folders[0].Changes == 0
		})
		close(stop)
	}
	a.start()
	watch(a, false)
	b.start()
	watch(b, true)
}

// A file has the same chunk many times, and another file has it too.
func TestTransferOfCopies(t *testing.T) {
	t.Parallel()
	db, server := newDatabase(t), newMemoryServer(t)
	folder := newFolder(t, db)
	same := make([]byte, 5<<20)
	writeBytes(t, folder, "a", same)
	writeBytes(t, folder, "b", append(slices.Clone(same[:1<<20]), "end"...))
	s := newSending(t, db, folder, server)
	server.sending = func(context.Context, []byte) error {
		s.traffic.mu.Lock()
		defer s.traffic.mu.Unlock()
		for _, f := range s.traffic.underWay[s.uploader] {
			if f.Done < 0 || f.Done > f.Total || f.Total == 0 {
				t.Errorf("got %+v", f)
			}
		}
		return nil
	}
	s.finish(t)
	expectSame(t, server, folder)
}

func TestTrafficReports(t *testing.T) {
	traffic, told := newTraffic(), 0
	traffic.tell = func() { told++ }
	var files []Transfer
	for i := range 30 {
		files = append(files, Transfer{Folder: "/a", Path: fmt.Sprintf("%02d", i), Total: int64(100 + i%3)})
	}
	traffic.begin("small", files)
	traffic.begin("large", []Transfer{{Folder: "/b", Path: "x", Total: 1000, Done: 10}})
	traffic.add("large", 0, 5000)
	traffic.add("nobody", 0, 5)
	o := Overview{Folders: []State{{Folder: Folder{Path: "/a"}, ToUploadBytes: 50}, {Folder: Folder{Path: "/b"}, ToUploadBytes: 3000}}}
	traffic.report(&o)
	if len(o.Transfers) != maxTransfers || o.Transfers[0] != (Transfer{Folder: "/b", Path: "x", Total: 1000, Done: 1000}) ||
		o.Transfers[1].Path != "02" || o.Transfers[2].Path != "05" {
		t.Errorf("got %+v", o.Transfers)
	}
	if o.Folders[0].ToUploadBytes != 50 || o.Folders[1].ToUploadBytes != 2000 || told != 4 {
		t.Errorf("got %+v, told %d times", o.Folders, told)
	}
	traffic.rest("small")
	traffic.rest("large")
	traffic.rest("large")
	o = Overview{}
	traffic.report(&o)
	if !reflect.DeepEqual(o, Overview{}) || told != 6 {
		t.Errorf("got %+v, told %d times", o, told)
	}
}

func TestSpeed(t *testing.T) {
	began := time.Now()
	m := meter{began: began}
	at := func(seconds float64) time.Time { return began.Add(time.Duration(seconds * float64(time.Second))) }
	expect := func(what string, seconds float64, want int64) {
		t.Helper()
		if got := m.speed(at(seconds)); got < want*9/10 || got > want*11/10 {
			t.Errorf("%s: got %d, want about %d", what, got, want)
		}
	}
	for i := range 200 { // 1,000 bytes a second
		m.add(100, at(float64(i+1)/10))
		if i == 5 {
			expect("too soon", 0.6, 0)
		}
		if i == 20 {
			expect("after 2 seconds", 2.1, 1000)
		}
	}
	expect("after 20 seconds", 20, 1000)
	for i := range 200 {
		m.add(1000, at(20+float64(i+1)/10))
	}
	expect("it got faster", 40, 10_000)
}

// Once is a short break. Twice, and nothing gets through.
func TestOffline(t *testing.T) {
	t.Parallel()
	for what, test := range map[string]struct {
		err  error
		want bool // whether it's offline
	}{"no network": {errOffline, true}, "it doesn't like it": {ErrInvalid, false}} {
		var broken atomic.Bool
		breaks := make(chan struct{})
		server := &newsServer{listen: func(ctx context.Context, nth int, news func(string, int64)) error {
			if broken.Load() {
				return test.err
			}
			news("x", int64(nth))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-breaks:
				return errOffline
			}
		}}
		var said atomic.Value
		l := newListener(server)
		var all []string
		l.online = func(online bool) { said.Store(online); all = append(all, fmt.Sprint(online)) }
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); l.run(ctx, fast) }()
		l.add("x", func(int64) {})
		eventually(t, "it hears", func() bool { asked, open := server.connections(); return len(asked) == 1 && open == 1 })
		breaks <- struct{}{}
		eventually(t, "it's back", func() bool { asked, open := server.connections(); return len(asked) == 2 && open == 1 })
		broken.Store(true)
		breaks <- struct{}{}
		eventually(t, "it tried often", func() bool { asked, _ := server.connections(); return len(asked) > 5 })
		if online := said.Load() == true; online == test.want {
			t.Errorf("%s: it's online: %t", what, online)
		}
		broken.Store(false)
		eventually(t, "it's online", func() bool { _, open := server.connections(); return open == 1 && said.Load() == true })
		stop()
		<-done
		if n := strings.Count(strings.Join(all, " "), "true false"); test.want && n != 1 || !test.want && n != 0 {
			t.Errorf("%s: it said %q", what, all)
		}
	}
}
