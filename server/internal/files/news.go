package files

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"server/internal/libraries"
)

const (
	// newsChannel is where Postgres tells all servers which library is at which number.
	newsChannel = "library_changes"

	firstRetry = time.Second // after the connection for news broke. Then twice as long each time
	lastRetry  = 30 * time.Second
)

// News says which number a library is at. What changed is in Changes.
type News struct {
	Library uuid.UUID `json:"library"`
	Change  int64     `json:"change"`
}

// news is everybody who's told about changes.
type news struct {
	retry time.Duration // see firstRetry
	pid   atomic.Uint32 // of the connection to Postgres that listens, or 0

	mu       sync.Mutex
	watchers map[*watcher]bool
	ended    chan struct{} // closed when Listen ends
}

func newNews() *news {
	return &news{retry: firstRetry, watchers: map[*watcher]bool{}, ended: make(chan struct{})}
}

// watcher is one who's told. Only the latest number of each library waits for them, so a
// slow one needs little memory and holds up nobody.
type watcher struct {
	mu        sync.Mutex
	libraries map[uuid.UUID]int64 // the highest number each was told about, or -1
	waiting   map[uuid.UUID]int64
	wake      chan struct{}
}

func (w *watcher) add(one News) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if last, wanted := w.libraries[one.Library]; !wanted || one.Change <= last {
		return
	}
	w.libraries[one.Library], w.waiting[one.Library] = one.Change, one.Change
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// take returns what waits.
func (w *watcher) take() []News {
	w.mu.Lock()
	defer w.mu.Unlock()
	list := make([]News, 0, len(w.waiting))
	for library, change := range w.waiting {
		list = append(list, News{library, change})
	}
	clear(w.waiting)
	return list
}

func (n *news) tell(one News) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for w := range n.watchers {
		w.add(one)
	}
}

func (n *news) enter(w *watcher) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.watchers[w] = true
}

func (n *news) leave(w *watcher) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.watchers, w)
}

func (n *news) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.watchers)
}

// wanted returns the libraries that somebody wants to hear about.
func (n *news) wanted() []uuid.UUID {
	n.mu.Lock()
	defer n.mu.Unlock()
	all := map[uuid.UUID]bool{}
	for w := range n.watchers {
		w.mu.Lock()
		for library := range w.libraries {
			all[library] = true
		}
		w.mu.Unlock()
	}
	return slices.Collect(maps.Keys(all))
}

// Watch first sends the number that each library is at, then each new one, but not always
// all in between. Libraries that user may not use are left out. The channel closes when ctx
// or Listen ends.
func (s *Service) Watch(ctx context.Context, user uuid.UUID, wanted []uuid.UUID) (<-chan News, error) {
	rows, err := s.db.Query(ctx, `SELECT id FROM libraries WHERE `+libraries.MayUse+` AND id = ANY ($2)`, user, wanted)
	if err != nil {
		return nil, wrap("find libraries", err)
	}
	allowed, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, wrap("find libraries", err)
	}
	w := &watcher{libraries: map[uuid.UUID]int64{}, waiting: map[uuid.UUID]int64{}, wake: make(chan struct{}, 1)}
	for _, library := range allowed {
		w.libraries[library] = -1
	}
	// Before the numbers are read, so that none can come in between.
	s.news.enter(w)
	now, err := s.numbers(ctx, allowed)
	if err != nil {
		s.news.leave(w)
		return nil, err
	}
	for _, one := range now {
		w.add(one)
	}
	out := make(chan News)
	go func() {
		defer close(out)
		defer s.news.leave(w)
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.news.ended:
				return
			case <-w.wake:
			}
			for _, one := range w.take() {
				select {
				case <-ctx.Done():
					return
				case <-s.news.ended:
					return
				case out <- one:
				}
			}
		}
	}()
	return out, nil
}

func (s *Service) numbers(ctx context.Context, wanted []uuid.UUID) ([]News, error) {
	rows, err := s.db.Query(ctx, `SELECT id, last_change FROM libraries WHERE id = ANY ($1)`, wanted)
	if err != nil {
		return nil, wrap("read the numbers of libraries", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[News])
	return list, wrap("read the numbers of libraries", err)
}

// Listen hears from Postgres what changes, also through other servers, and tells everybody
// who watches, until ctx ends. Call it once.
func (s *Service) Listen(ctx context.Context) {
	defer close(s.news.ended)
	wait := s.news.retry
	for {
		began := time.Now()
		err := s.listen(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(began) > lastRetry {
			wait = s.news.retry
		}
		slog.Error("no news from the database", "err", err, "again in", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, lastRetry)
	}
}

// listen uses one connection until it breaks.
func (s *Service) listen(ctx context.Context) error {
	pooled, err := s.db.Acquire(ctx)
	if err != nil {
		return err
	}
	// It's only for this, so that others don't get one that listens.
	conn := pooled.Hijack()
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, `LISTEN `+newsChannel); err != nil {
		return err
	}
	// Something may have changed while nobody listened.
	now, err := s.numbers(ctx, s.news.wanted())
	if err != nil {
		return err
	}
	for _, one := range now {
		s.news.tell(one)
	}
	s.news.pid.Store(conn.PgConn().PID())
	defer s.news.pid.Store(0)
	for {
		notice, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		library, change, _ := strings.Cut(notice.Payload, " ")
		id, badID := uuid.Parse(library)
		n, badNumber := strconv.ParseInt(change, 10, 64)
		if badID == nil && badNumber == nil {
			s.news.tell(News{id, n})
		}
	}
}
