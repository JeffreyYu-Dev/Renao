package chunks

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"uuid"

	"github.com/klauspost/compress/zstd"
)

var library = uuid.MustParse("7f3a9c52-2f0b-4c8e-8a55-90d1e2c3b4a5")

func newSealer(t *testing.T) *Sealer {
	t.Helper()
	s, err := NewSealer()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSeal(t *testing.T) {
	t.Parallel()
	s, keys := newSealer(t), testKeys(t)
	for what, test := range map[string]struct {
		data        []byte
		compression byte
	}{
		"text":     {[]byte(strings.Repeat("Soil report. ", 10_000)), 1},
		"random":   {random(100_000), 0},
		"one byte": {[]byte("a"), 0},
		"largest":  {bytes.Repeat(random(1<<20), 8), 1},
	} {
		name := keys.Name(test.data)
		sealed := s.Seal(keys, library, name, test.data)
		if sealed[0] != 1 || sealed[1] != test.compression {
			t.Errorf("%s starts with %v", what, sealed[:2])
		}
		if small := len(sealed) < len(test.data); small != (test.compression == 1) {
			t.Errorf("%s: %d bytes became %d", what, len(test.data), len(sealed))
		}
		if test.compression == 0 && len(sealed) != len(test.data)+Overhead {
			t.Errorf("%s: %d bytes became %d", what, len(test.data), len(sealed))
		}
		if opened, err := s.Open(keys, library, name, sealed); err != nil || !bytes.Equal(opened, test.data) {
			t.Errorf("%s: opened %d bytes, %v", what, len(opened), err)
		}
		if bytes.Equal(sealed, s.Seal(keys, library, name, test.data)) {
			t.Errorf("%s is the same when it's sealed twice", what)
		}
	}
}

func TestDamaged(t *testing.T) {
	t.Parallel()
	s, keys := newSealer(t), testKeys(t)
	data := []byte(strings.Repeat("a", 100))
	name := keys.Name(data)
	sealed := s.Seal(keys, library, name, data)
	refused := func(what string, keys Keys, library uuid.UUID, name Name, sealed []byte) {
		t.Helper()
		if opened, err := s.Open(keys, library, name, sealed); !errors.Is(err, ErrDamaged) || opened != nil {
			t.Errorf("%s: got %d bytes, %v", what, len(opened), err)
		}
	}
	for i := range sealed {
		changed := bytes.Clone(sealed)
		changed[i] ^= 1
		refused("another byte", keys, library, name, changed)
	}
	refused("nothing", keys, library, name, nil)
	refused("one byte less", keys, library, name, sealed[:len(sealed)-1])
	refused("another library", keys, uuid.New(), name, sealed)
	refused("another name", keys, library, keys.Name([]byte("b")), sealed)
	refused("another key", Keys{Naming: keys.Naming}, library, name, sealed)

	// These are sealed well, but nobody should make them.
	refused("format 2", keys, library, name, encrypt(keys, library, name, 2, plain, data))
	refused("compression 2", keys, library, name, encrypt(keys, library, name, format, 2, data))
	refused("other contents", keys, library, name, encrypt(keys, library, name, format, plain, []byte("b")))
	refused("bad zstd", keys, library, name, encrypt(keys, library, name, format, compressed, data))
	huge := make([]byte, MaxSealable+1)
	writer, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	refused("too large", keys, library, keys.Name(huge), encrypt(keys, library, keys.Name(huge), format, compressed, writer.EncodeAll(huge, nil)))
}

// Opening one after another uses the same memory, and none of one is left in the next.
func TestOpenAgain(t *testing.T) {
	s, keys := newSealer(t), testKeys(t)
	for _, data := range [][]byte{random(100_000), []byte(strings.Repeat("text ", 10_000)), []byte("a"), random(50_000), []byte(strings.Repeat("b", 500))} {
		name := keys.Name(data)
		if opened, err := s.Open(keys, library, name, s.Seal(keys, library, name, data)); err != nil || !bytes.Equal(opened, data) {
			t.Errorf("%d bytes: opened %d, %v", len(data), len(opened), err)
		}
	}
	data := random(1 << 20)
	name := keys.Name(data)
	sealed := s.Seal(keys, library, name, data)
	if n := testing.AllocsPerRun(10, func() { s.Open(keys, library, name, sealed) }); n > 15 {
		t.Errorf("opening allocates %v times", n)
	}
}
