package files

import (
	"context"
	"fmt"
	"testing"
	"time"
	"uuid"
)

// listen runs the service's connection for news until the test ends, or stop.
func listen(t *testing.T, s *Service) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Listen(ctx)
	}()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

func (w *world) watch(t *testing.T, libraries ...uuid.UUID) <-chan News {
	t.Helper()
	news, err := w.Watch(t.Context(), w.ada, libraries)
	if err != nil {
		t.Fatal(err)
	}
	return news
}

func next(t *testing.T, news <-chan News) News {
	t.Helper()
	select {
	case one, ok := <-news:
		if !ok {
			t.Fatal("the news ended")
		}
		return one
	case <-time.After(10 * time.Second):
		t.Fatal("no news")
	}
	return News{}
}

func expectNews(t *testing.T, what string, news <-chan News, want News) {
	t.Helper()
	if got := next(t, news); got != want {
		t.Errorf("%s: got %+v, want %+v", what, got, want)
	}
}

func expectNoNews(t *testing.T, what string, news <-chan News) {
	t.Helper()
	select {
	case got, ok := <-news:
		t.Errorf("%s: got %+v, %t", what, got, ok)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestWatch(t *testing.T) {
	w := newWorld(t)
	listen(t, w.Service)
	a := w.add(t, "a", "a")
	second := w.newLibrary(t, w.ada)
	news := w.watch(t, w.library, w.others, uuid.New(), second)
	first := map[News]bool{next(t, news): true, next(t, news): true}
	if !first[News{w.library, 1}] || !first[News{second, 0}] {
		t.Errorf("at first: got %v", first)
	}
	// It may be before the server listens, and then these come once more.
	for quiet := false; !quiet; {
		select {
		case one := <-news:
			if !first[one] {
				t.Errorf("then: got %+v", one)
			}
		case <-time.After(300 * time.Millisecond):
			quiet = true
		}
	}

	edit := w.commit(t, edited(a, "b"))[0]
	expectNews(t, "an edit", news, News{w.library, 2})
	w.commit(t, edited(a, "c"))
	expectNoNews(t, "a refused edit", news)
	w.apply(t, moveTo(edit, "b"))
	expectNews(t, "a move", news, News{w.library, 3})
	w.apply(t, deleteIt(edit))
	expectNews(t, "a delete", news, News{w.library, 4})
	if _, err := w.db.Exec(t.Context(), `SELECT pg_notify('library_changes', $1)`, w.others.String()+" 5"); err != nil {
		t.Fatal(err)
	}
	expectNoNews(t, "Bo's library", news)
}

func TestWatchTwoServers(t *testing.T) {
	w := newWorld(t)
	other := NewService(w.db, w.bucket, 1<<40)
	listen(t, other)
	news, err := other.Watch(t.Context(), w.ada, []uuid.UUID{w.library})
	if err != nil {
		t.Fatal(err)
	}
	expectNews(t, "at first", news, News{w.library, 0})
	w.add(t, "a", "a")
	for next(t, news).Change != 1 {
	}
}

// listens returns the process in Postgres that service listens to, once it does.
func (w *world) listens(t *testing.T, service *Service) uint32 {
	t.Helper()
	for range 200 {
		if pid := service.news.pid.Load(); pid != 0 {
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("nobody listens")
	return 0
}

func TestListenAgain(t *testing.T) {
	w := newWorld(t)
	w.news.retry = 10 * time.Millisecond
	listen(t, w.Service)
	news := w.watch(t, w.library)
	expectNews(t, "at first", news, News{w.library, 0})
	for i := range 3 {
		// Without a notice, so nobody hears of this one until there's a new connection.
		w.exec(t, `UPDATE libraries SET last_change = last_change + 1 WHERE id = $1`, w.library)
		w.exec(t, `SELECT pg_terminate_backend($1)`, int32(w.listens(t, w.Service)))
		for next(t, news).Change != int64(i+1) {
		}
	}
}

func TestSlowWatcher(t *testing.T) {
	w := newWorld(t)
	slow, quick := w.watch(t, w.library), w.watch(t, w.library)
	expectNews(t, "at first", quick, News{w.library, 0})
	time.Sleep(50 * time.Millisecond) // the slow one's first number is on its way, and stays there
	began := time.Now()
	for i := range int64(10_000) {
		w.news.tell(News{w.library, i + 1})
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("it took %v", took)
	}
	for next(t, quick).Change != 10_000 {
	}
	got := []int64{next(t, slow).Change, next(t, slow).Change}
	if fmt.Sprint(got) != "[0 10000]" {
		t.Errorf("the slow one got %v", got)
	}
}

func TestWatchEnds(t *testing.T) {
	w := newWorld(t)
	stop := listen(t, w.Service)
	ctx, cancel := context.WithCancel(t.Context())
	one, err := w.Watch(ctx, w.ada, []uuid.UUID{w.library})
	if err != nil {
		t.Fatal(err)
	}
	two := w.watch(t, w.library)
	ends := func(what string, news <-chan News) {
		t.Helper()
		late := time.After(5 * time.Second)
		for {
			select {
			case _, ok := <-news:
				if !ok {
					return
				}
			case <-late:
				t.Errorf("%s doesn't end", what)
				return
			}
		}
	}
	cancel()
	ends("one that was left", one)
	stop()
	ends("the other", two)
	ends("one that comes too late", w.watch(t, w.library))
	if n := w.news.count(); n != 0 {
		t.Errorf("%d are remembered", n)
	}
}
