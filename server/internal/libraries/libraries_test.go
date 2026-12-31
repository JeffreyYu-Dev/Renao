package libraries

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"

	"server/internal/database/databasetest"
	"server/internal/keys"
)

func newKeys(t *testing.T, fill byte) keys.Wrapper {
	t.Helper()
	wrapper, err := keys.NewLocal(bytes.Repeat([]byte{fill}, keys.Size))
	if err != nil {
		t.Fatal(err)
	}
	return wrapper
}

// newTestService returns a service with two users.
func newTestService(t *testing.T) (s *Service, db *pgxpool.Pool, ada, bo uuid.UUID) {
	t.Helper()
	db = databasetest.New(t)
	user := func(name string) (id uuid.UUID) {
		if err := db.QueryRow(t.Context(), `INSERT INTO users (name, email) VALUES ($1, $1) RETURNING id`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	return NewService(db, newKeys(t, 1)), db, user("ada"), user("bo")
}

func make1(t *testing.T, s *Service, user, id uuid.UUID, name string) Library {
	t.Helper()
	library, err := s.Make(t.Context(), user, id, name)
	if err != nil {
		t.Fatal(err)
	}
	return library
}

func key(t *testing.T, s *Service, user, id uuid.UUID) []byte {
	t.Helper()
	key, err := s.Key(t.Context(), user, id)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func names(t *testing.T, s *Service, user uuid.UUID) []string {
	t.Helper()
	list, err := s.List(t.Context(), user)
	if err != nil {
		t.Fatal(err)
	}
	all := make([]string, len(list))
	for i, library := range list {
		all[i] = library.Name
	}
	return all
}

func TestMakeTwice(t *testing.T) {
	s, _, ada, _ := newTestService(t)
	id := uuid.New()
	first := make1(t, s, ada, id, "Documents")
	if first.ID != id || first.Name != "Documents" || first.CreatedAt.IsZero() {
		t.Errorf("got %+v", first)
	}
	before := key(t, s, ada, id)
	if again := make1(t, s, ada, id, "Renamed since"); again.ID != id || again.Name != "Documents" || !again.CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("the second time: got %+v, want %+v", again, first)
	}
	if len(before) != keys.Size || !bytes.Equal(before, key(t, s, ada, id)) {
		t.Error("the key isn't the same, or too short")
	}
	if got := names(t, s, ada); !slices.Equal(got, []string{"Documents"}) {
		t.Errorf("got %q", got)
	}
}

func TestMakeAtOnce(t *testing.T) {
	s, _, ada, _ := newTestService(t)
	id := uuid.New()
	var all sync.WaitGroup
	for range 10 {
		all.Go(func() {
			if _, err := s.Make(t.Context(), ada, id, "Documents"); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if got := names(t, s, ada); len(got) != 1 {
		t.Errorf("made %d", len(got))
	}
	key(t, s, ada, id)
}

func TestList(t *testing.T) {
	s, _, ada, _ := newTestService(t)
	if list, err := s.List(t.Context(), ada); err != nil || list == nil || len(list) != 0 {
		t.Errorf("without any: got %v, %v", list, err)
	}
	for _, name := range []string{"projects", "Music", "Documents"} {
		make1(t, s, ada, uuid.New(), name)
	}
	if got := names(t, s, ada); !slices.Equal(got, []string{"Documents", "Music", "projects"}) {
		t.Errorf("got %q", got)
	}
}

func TestRename(t *testing.T) {
	s, _, ada, _ := newTestService(t)
	id := uuid.New()
	make1(t, s, ada, id, "Documents")
	if got, err := s.Rename(t.Context(), ada, id, " Papers "); err != nil || got.ID != id || got.Name != "Papers" {
		t.Errorf("got %+v, %v", got, err)
	}
	if got := names(t, s, ada); !slices.Equal(got, []string{"Papers"}) {
		t.Errorf("got %q", got)
	}
}

func TestSomebodyElses(t *testing.T) {
	s, _, ada, bo := newTestService(t)
	id := uuid.New()
	make1(t, s, ada, id, "Documents")

	_, makeErr := s.Make(t.Context(), bo, id, "Mine")
	_, renameErr := s.Rename(t.Context(), bo, id, "Mine")
	stolen, keyErr := s.Key(t.Context(), bo, id)
	for what, err := range map[string]error{"make": makeErr, "rename": renameErr, "key": keyErr} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: got %v", what, err)
		}
	}
	if stolen != nil {
		t.Error("Bo got the key")
	}
	if got := names(t, s, bo); len(got) != 0 {
		t.Errorf("Bo sees %q", got)
	}
	if got := names(t, s, ada); !slices.Equal(got, []string{"Documents"}) {
		t.Errorf("Ada has %q", got)
	}
	if _, err := s.Key(t.Context(), ada, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Errorf("one that doesn't exist: got %v", err)
	}
}

func TestMovedKey(t *testing.T) {
	s, db, ada, _ := newTestService(t)
	a, b := uuid.New(), uuid.New()
	make1(t, s, ada, a, "a")
	make1(t, s, ada, b, "b")
	if _, err := db.Exec(t.Context(), `
		UPDATE libraries SET wrapped_key = (SELECT wrapped_key FROM libraries WHERE id = $1) WHERE id = $2`, a, b); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Key(t.Context(), ada, b); !errors.Is(err, keys.ErrCantOpen) || got != nil {
		t.Errorf("got %d bytes, %v", len(got), err)
	}
	key(t, s, ada, a)
}

func TestNames(t *testing.T) {
	s, _, ada, _ := newTestService(t)
	for name, want := range map[string]string{
		" Documents ":            "Documents",
		"Work/2026":              "Work/2026",
		strings.Repeat("é", 255): strings.Repeat("é", 255),
	} {
		if got := make1(t, s, ada, uuid.New(), name); got.Name != want {
			t.Errorf("%q became %q", name, got.Name)
		}
	}
	id := uuid.New()
	make1(t, s, ada, id, "fine")
	for _, bad := range []string{"", "  ", "a\nb", "a\x00b", "bad\xff", strings.Repeat("a", 256)} {
		if _, err := s.Make(t.Context(), ada, uuid.New(), bad); !errors.Is(err, ErrInvalidName) {
			t.Errorf("make %q: got %v", bad, err)
		}
		if _, err := s.Rename(t.Context(), ada, id, bad); !errors.Is(err, ErrInvalidName) {
			t.Errorf("rename to %q: got %v", bad, err)
		}
	}
	if _, err := s.Make(t.Context(), ada, uuid.Nil(), "a"); !errors.Is(err, ErrInvalidID) {
		t.Errorf("no id: got %v", err)
	}
}

func TestCheckMasterKey(t *testing.T) {
	s, db, ada, _ := newTestService(t)
	other := NewService(db, newKeys(t, 2))
	for _, service := range []*Service{s, other} {
		if err := service.CheckMasterKey(t.Context()); err != nil {
			t.Errorf("without libraries: %v", err)
		}
	}
	make1(t, s, ada, uuid.New(), "Documents")
	if err := s.CheckMasterKey(t.Context()); err != nil {
		t.Errorf("the same key: %v", err)
	}
	if err := other.CheckMasterKey(t.Context()); !errors.Is(err, keys.ErrCantOpen) {
		t.Errorf("another key: got %v", err)
	}
}

// What a user has in the bucket has to be freed before they go.
func TestDeleteUser(t *testing.T) {
	s, db, ada, bo := newTestService(t)
	make1(t, s, ada, uuid.New(), "Documents")
	if _, err := db.Exec(t.Context(), `DELETE FROM users WHERE id = $1`, ada); err == nil {
		t.Error("a user with a library was deleted")
	}
	if _, err := db.Exec(t.Context(), `DELETE FROM users WHERE id = $1`, bo); err != nil {
		t.Error(err)
	}
}
