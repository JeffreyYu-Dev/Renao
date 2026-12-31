package keys

import (
	"bytes"
	"errors"
	"testing"
	"uuid"
)

func newLocal(t *testing.T, fill byte) *Local {
	t.Helper()
	local, err := NewLocal(bytes.Repeat([]byte{fill}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return local
}

func wrap(t *testing.T, w Wrapper, library uuid.UUID, key []byte) []byte {
	t.Helper()
	wrapped, err := w.Wrap(t.Context(), library, key)
	if err != nil {
		t.Fatal(err)
	}
	return wrapped
}

func TestNew(t *testing.T) {
	a, b := New(), New()
	if len(a) != 32 || bytes.Equal(a, b) {
		t.Errorf("got %d bytes, the same twice: %t", len(a), bytes.Equal(a, b))
	}
}

func TestWrap(t *testing.T) {
	local, library, key := newLocal(t, 1), uuid.New(), New()
	first, second := wrap(t, local, library, key), wrap(t, local, library, key)
	if bytes.Equal(first, second) {
		t.Error("wrapping twice gives the same")
	}
	for _, wrapped := range [][]byte{first, second} {
		if bytes.Contains(wrapped, key) {
			t.Error("the key is in what's wrapped")
		}
		got, err := local.Unwrap(t.Context(), library, wrapped)
		if err != nil || !bytes.Equal(got, key) {
			t.Errorf("another key came back, or none: %v", err)
		}
	}
}

func TestDoesntOpen(t *testing.T) {
	local, library := newLocal(t, 1), uuid.New()
	wrapped := wrap(t, local, library, New())
	refuse := func(what string, w Wrapper, library uuid.UUID, wrapped []byte) {
		t.Helper()
		if key, err := w.Unwrap(t.Context(), library, wrapped); !errors.Is(err, ErrCantOpen) || key != nil {
			t.Errorf("%s: got %d bytes, %v", what, len(key), err)
		}
	}
	refuse("another library", local, uuid.New(), wrapped)
	refuse("another master key", newLocal(t, 2), library, wrapped)
	refuse("nothing", local, library, nil)
	refuse("only the format", local, library, wrapped[:1])
	refuse("cut short", local, library, wrapped[:len(wrapped)-1])
	for i := range wrapped {
		changed := bytes.Clone(wrapped)
		changed[i]++ // the first byte becomes format 2
		refuse("a changed byte", local, library, changed)
	}
}

func TestNewLocal(t *testing.T) {
	for _, size := range []int{0, 16, 31, 33} {
		if _, err := NewLocal(make([]byte, size)); err == nil {
			t.Errorf("%d bytes were accepted", size)
		}
	}
}
