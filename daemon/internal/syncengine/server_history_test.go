package syncengine

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"testing"
	"time"
	"uuid"
)

// day is when everything was deleted that the server in memory has.
var day = time.Date(2026, 12, 1, 10, 4, 0, 0, time.UTC)

func (s *memoryServer) History(ctx context.Context, file string, before int) (list []FileVersion, err error) {
	return list, s.call(ctx, "history", func() error {
		f := s.files[file]
		if f == nil || f.gone {
			return ErrNotThere
		}
		for i, v := range slices.Backward(f.history) {
			if before > 0 && i+1 >= before {
				continue
			}
			at := slices.IndexFunc(f.branches, func(b memoryBranch) bool { return b.version == v.id })
			next := FileVersion{ID: v.id, Number: i + 1, Size: int64(len(v.content)), CreatedAt: day, Device: v.device, Newest: v.id == f.newest().id,
				Title: v.title, Tag: v.tag, Parent: v.parent, Merged: v.merged}
			if at >= 0 {
				next.Branch = f.branches[at].id
			}
			list = append(list, next)
		}
		list = list[:min(len(list), maxListed)]
		return nil
	})
}

func (s *memoryServer) Label(ctx context.Context, version string, title, tag *string) error {
	return s.call(ctx, "label", func() error {
		for _, f := range s.files {
			for i := range f.history {
				if v := &f.history[i]; v.id == version && !f.gone {
					for text, to := range map[*string]*string{title: &v.title, tag: &v.tag} {
						if text != nil && len(*text) > 100 {
							return ErrInvalid
						}
						if text != nil {
							*to = *text
						}
					}
					return nil
				}
			}
		}
		return ErrNotThere
	})
}

func (s *memoryServer) DeletedFiles(ctx context.Context, library string, before int64) (list []DeletedFile, err error) {
	return list, s.call(ctx, "deleted", func() error {
		if library != testLibrary || before < 0 {
			return ErrInvalid
		}
		for id, f := range s.files {
			if f.deleted && !f.gone && (before == 0 || f.change < before) {
				list = append(list, DeletedFile{ID: id, Path: f.path, Size: int64(len(f.newest().content)), DeletedAt: day, GoneAt: day.AddDate(0, 0, 30), Change: f.change})
			}
		}
		slices.SortFunc(list, func(a, b DeletedFile) int { return cmp.Compare(b.Change, a.Change) })
		list = list[:min(len(list), maxListed)]
		return nil
	})
}

func (s *memoryServer) Restore(ctx context.Context, file, version string) (Outcome, error) {
	return s.restoreFrom(ctx, "here", file, version)
}

func (d memoryDevice) Restore(ctx context.Context, file, version string) (Outcome, error) {
	return d.restoreFrom(ctx, d.name, file, version)
}

func (s *memoryServer) restoreFrom(ctx context.Context, device, file, version string) (o Outcome, err error) {
	return o, s.call(ctx, "restore", func() error {
		f := s.files[file]
		if f == nil || f.gone {
			return ErrNotThere
		}
		if version == "" {
			version = f.newest().id
		}
		next, known := f.version(version)
		if known == 0 {
			return ErrNotThere
		}
		if f.deleted {
			if _, other := s.at(f.path); other != nil {
				o = Outcome{Result: nameTaken}
				return nil
			}
		}
		switch {
		case !f.newest().same(next):
			for at := f.like(next); at >= 0; at = f.like(next) {
				f.end(f.branches[at].id)
			}
			next.id, next.merged, next.device = uuid.New().String(), "", device
			s.advance(f, next)
			s.changed(f)
		case f.deleted:
			s.changed(f)
		}
		f.deleted = false
		o = f.outcome(file)
		return nil
	})
}

// clean is the cleanup, 30 days after the last delete. Nobody hears of it.
func (s *memoryServer) clean() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.files {
		if f.deleted {
			f.gone = true
		}
	}
}

func TestMemoryServerRestores(t *testing.T) {
	s, ctx := newMemoryServer(t), t.Context()
	first := s.upload(t, "here", NewVersion{Path: "a"}, "a")
	second := s.upload(t, "here", side(first), "b")
	restore := func(what, version, result string, number int, tree string) {
		t.Helper()
		got, err := s.from("Mini").Restore(ctx, first.FileID, version)
		if err != nil || got.Result != result || got.Number != number {
			t.Errorf("%s: got %+v, %v", what, got, err)
		}
		s.expectTree(t, what, first, tree)
	}
	restore("what it is already", "", committed, 2, "1a 2b<1 | 2")
	restore("an old one", first.VersionID, committed, 3, "1a 2b<1 3a<2 | 3")
	restore("and back", second.VersionID, committed, 4, "1a 2b<1 3a<2 4b<3 | 4")

	s.delete(t, "a")
	if list, err := s.DeletedFiles(ctx, testLibrary, 0); err != nil || len(list) != 1 || list[0].Path != "a" || list[0].ID != first.FileID {
		t.Errorf("got %+v, %v", list, err)
	}
	other := s.upload(t, "here", NewVersion{Path: "A"}, "c")
	restore("the name is taken", "", nameTaken, 0, "1a 2b<1 3a<2 4b<3 | 4")
	s.apply(t, FileChange{FileID: other.FileID, BasedOn: other.VersionID, Deleted: true})
	restore("deleted", "", committed, 4, "1a 2b<1 3a<2 4b<3 | 4")
	if list, err := s.History(ctx, first.FileID, 4); err != nil || len(list) != 3 || list[0].Number != 3 || list[0].Device != "Mini" || list[0].Newest {
		t.Errorf("got %+v, %v", list, err)
	}

	s.delete(t, "a")
	s.clean()
	if _, err := s.Restore(ctx, first.FileID, ""); !errors.Is(err, ErrNotThere) {
		t.Errorf("got %v", err)
	}
	if got := s.upload(t, "here", side(first), "d"); got != (Outcome{Result: gone}) {
		t.Errorf("an edit: got %+v", got)
	}
	if got := s.apply(t, FileChange{FileID: first.FileID, BasedOn: first.VersionID, Path: "b"}); got.Result != outdated {
		t.Errorf("a move: got %+v", got)
	}
	if got := s.apply(t, FileChange{FileID: first.FileID, BasedOn: first.VersionID, Deleted: true}); got.Result != committed || got.FileID == "" {
		t.Errorf("a delete: got %+v", got)
	}
	s.expectValid(t)
}
