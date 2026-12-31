package syncengine

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
	"uuid"

	"daemon/internal/chunks"
)

// maxChanges is how many moves and deletes are sent at once.
const maxChanges = 1000

// Keys returns a library's keys once they're here, or an error if ctx ends first.
type Keys func(ctx context.Context, library string) (chunks.Keys, error)

// Limits is how much the engine may do at once.
type Limits struct {
	AtOnce int // chunks that are being sent, and as many that are being fetched, in all folders
	// Upload is how many bytes a second all uploads may send, until somebody chooses that. 0 is no limit.
	Upload int64
}

// uploads is what all folders share to upload their files.
type uploads struct {
	server Server
	keys   Keys
	lanes  [2]*lane
}

func newUploads(server Server, keys Keys, limits Limits) *uploads {
	return &uploads{server: server, keys: keys, lanes: newLanes(limits)}
}

// newLanes makes two lanes, so that a large file never holds up small ones.
func newLanes(limits Limits) [2]*lane {
	atOnce := max(limits.AtOnce, 1)
	sending := make(chan struct{}, atOnce)
	small, large := newLane(sending), newLane(sending)
	large.large, large.room = true, small.room
	// One is left for small files, even if the network is slow or stuck.
	large.most = make(chan struct{}, max(atOnce-1, 1))
	return [2]*lane{small, large}
}

// lane is for large files or for small ones, of all folders. They take turns: one folder at
// a time splits files, or sends or fetches a batch.
type lane struct {
	large   bool
	limit   int64         // files over this size are large ones
	turn    chan *tools   // whoever has the tools has the turn
	most    chan struct{} // has room for the chunks that this lane may send or fetch at once
	sending chan struct{} // the same for all lanes together
	room    *room         // on the disks, for all lanes together
}

// tools need a lot of memory, so there's one of each in a lane, and none when it rests.
type tools struct {
	splitter *chunks.Splitter
	sealer   *chunks.Sealer
}

func newLane(sending chan struct{}) *lane {
	l := &lane{limit: batchBytes, turn: make(chan *tools, 1), most: make(chan struct{}, cap(sending)), sending: sending, room: newRoom()}
	l.turn <- &tools{}
	return l
}

// take waits for this folder's turn. Give it back with pass.
func (l *lane) take(ctx context.Context) (*tools, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case t := <-l.turn:
		return t, nil
	}
}

func (l *lane) pass(t *tools) { l.turn <- t }

// rest frees the tools, unless another folder is using them.
func (l *lane) rest() {
	select {
	case t := <-l.turn:
		used := *t != tools{}
		l.pass(&tools{})
		if used {
			debug.FreeOSMemory() // Go would keep it for minutes
		}
	default:
	}
}

// enter waits until one more chunk may be sent or fetched. Call leave afterwards, unless it fails.
func (l *lane) enter(ctx context.Context) error {
	for _, room := range []chan struct{}{l.most, l.sending} {
		select {
		case <-ctx.Done():
			if room == l.sending {
				<-l.most
			}
			return ctx.Err()
		case room <- struct{}{}:
		}
	}
	return nil
}

func (l *lane) leave() { <-l.sending; <-l.most }

// sender uploads what changes in one folder, large files or small ones.
type sender struct {
	*uploader
	wake <-chan struct{}
	seen int // the looks when it last claimed files
}

// start uploads what changes in a folder until ctx ends, and wait returns once that's done.
func (u *uploads) start(ctx context.Context, e *engine) (wait func()) {
	var running sync.WaitGroup
	library, badID := uuid.Parse(e.folder.Library)
	senders := [2]*sender{}
	for i, lane := range u.lanes {
		senders[i] = &sender{uploader: newUploader(e, u.server, library, chunks.Keys{}, lane), wake: e.workers.add()}
		senders[i].more = e.workers.tell
	}
	running.Go(func() {
		keys, err := u.keys(ctx, e.folder.Library)
		if err = errors.Join(badID, err); err != nil {
			if ctx.Err() == nil {
				slog.Error("can't upload", "folder", e.folder.Path, "err", err)
			}
			return
		}
		for _, s := range senders {
			s.uploader.keys = keys
			running.Go(func() { s.run(ctx) })
		}
	})
	return running.Wait
}

// run uploads whatever there is, whenever it's woken, until ctx ends.
func (s *sender) run(ctx context.Context) {
	s.work(ctx, job{what: "upload", who: s.uploader, lane: s.lane, wake: s.wake, retryAt: s.index.retryAt,
		everything: func(ctx context.Context) (bool, error) {
			s.progress = false
			err := s.everything(ctx)
			return s.progress, err
		}})
}

// everything uploads until there's nothing left, or something fails.
func (s *sender) everything(ctx context.Context) error {
	for {
		did, err := s.round(ctx)
		if err == nil && did {
			continue
		}
		s.table.Lock()
		defer s.table.Unlock()
		return errors.Join(err, s.tell(ctx, true))
	}
}

// round does the next thing there is to do, if any. What was begun comes first.
func (s *sender) round(ctx context.Context) (did bool, err error) {
	open, err := s.index.openUploads(ctx, s.lane.large)
	if err != nil {
		return false, err
	}
	for _, id := range open {
		if err := s.resume(ctx, id); err != nil {
			return true, err
		}
	}
	if len(open) > 0 {
		return true, nil
	}
	if !s.lane.large {
		if did, err := s.change(ctx); did || err != nil {
			return did, err
		}
	}
	files, err := s.claim(ctx)
	if err != nil || len(files) == 0 {
		return false, err
	}
	return true, s.uploader.start(ctx, files)
}

// claim returns the files to upload next. There are none while something has to be moved or
// deleted first, because a new file may take the name of an old one.
func (s *sender) claim(ctx context.Context) ([]row, error) {
	s.table.Lock()
	defer s.table.Unlock()
	if s.seen != s.looks {
		clear(s.changing)
		s.seen = s.looks
	}
	now := time.Now()
	first, err := s.index.toChange(ctx, now, 1)
	if err != nil || len(first) > 0 {
		return nil, err
	}
	return s.index.toUpload(ctx, now, s.lane, s.changing)
}

// change sends moves and deletes.
func (s *sender) change(ctx context.Context) (did bool, err error) {
	s.table.Lock()
	rows, err := s.index.toChange(ctx, time.Now(), maxChanges)
	if err == nil {
		err = s.index.ask(ctx, rows)
	}
	s.table.Unlock()
	if err != nil || len(rows) == 0 {
		return false, err
	}
	changes := make([]FileChange, len(rows))
	for i, r := range rows {
		changes[i] = FileChange{FileID: r.ServerFile, BasedOn: r.ServerVersion}
		if changes[i].Deleted = r.Change == Deleted; changes[i].Deleted {
			changes[i].Branch = r.Branch
		} else {
			changes[i].Path = r.Path
		}
	}
	if !hasMarker(s.folder.Path, s.folder.Marker) {
		return false, errAway
	}
	outcomes, err := s.server.SendChanges(ctx, s.folder.Library, changes)
	if errors.Is(err, ErrInvalid) {
		slog.Error("the server doesn't accept moves or deletes", "folder", s.folder.Path, "changes", len(changes), "err", err)
		outcomes = make([]Outcome, len(rows)) // no result is a failure
	} else if err != nil {
		return false, s.awayOr(err)
	}
	return true, s.changed(ctx, rows, outcomes)
}

// changed saves what became of moves and deletes.
func (s *sender) changed(ctx context.Context, rows []row, outcomes []Outcome) error {
	s.table.Lock()
	defer s.table.Unlock()
	err := s.index.atOnce(ctx, func(tx *sql.Tx) error {
		for _, o := range outcomes {
			if o.Result == committed {
				// Some name is free now.
				if err := s.index.forgetNameTaken(ctx, tx); err != nil {
					return err
				}
				break
			}
		}
		for i, sent := range rows {
			now, there, err := s.index.row(ctx, tx, sent.ID)
			if err != nil {
				return err
			}
			if err := s.answer(ctx, tx, sent, outcomes[i]); err != nil {
				return err
			}
			if !there {
				continue
			}
			if next := applied(sent, outcomes[i], retryAt(refusal(outcomes[i].Result), time.Now()), now); next.ID == 0 {
				err = s.index.removeRow(ctx, tx, now.ID)
			} else {
				err = s.index.setRow(ctx, tx, next)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.progress, s.stale = true, true
	s.more()
	return s.tell(ctx, false)
}
