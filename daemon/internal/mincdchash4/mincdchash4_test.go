package mincdchash4

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"testing/iotest"
)

// splitmix64 generates the test inputs, so that other implementations can
// reproduce testdata/golden.txt.
func splitmix64(s *uint64) uint64 {
	*s += 0x9e3779b97f4a7c15
	z := *s
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return z ^ z>>31
}

func generate(kind string, n int) []byte {
	b := make([]byte, n)
	s := uint64(n)
	for i := range b {
		r := splitmix64(&s)
		switch kind {
		case "random":
			b[i] = byte(r)
		case "binary":
			b[i] = byte(r & 1)
		case "period":
			b[i] = byte(i % 251)
		case "zeros":
		default:
			panic(kind)
		}
	}
	return b
}

// forEachLevel runs f with every implementation this CPU supports.
func forEachLevel(t *testing.T, f func(t *testing.T, l level)) {
	for l := generic; l <= detect(); l++ {
		t.Run(l.String(), func(t *testing.T) { f(t, l) })
	}
}

// argminReference is a direct transcription of the definition.
func argminReference(b []byte, mul, add uint32) int {
	best, bestHash := 0, ^uint32(0)
	for i := 0; i+4 <= len(b); i++ {
		x := uint32(b[i]) | uint32(b[i+1])<<8 | uint32(b[i+2])<<16 | uint32(b[i+3])<<24
		if h := x*mul + add; h < bestHash {
			best, bestHash = i, h
		}
	}
	return best
}

func TestImplementation(t *testing.T) {
	t.Logf("using %s", Implementation())
	if want := os.Getenv("MINCDC_WANT_IMPL"); want != "" && want != Implementation() {
		t.Fatalf("Implementation() = %q, want %q", Implementation(), want)
	}
}

// TestGolden compares chunk boundaries with those of the Rust mincdc crate.
func TestGolden(t *testing.T) {
	f, err := os.Open("testdata/golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	inputs := map[string][]byte{}
	lines := 0
	for sc := bufio.NewScanner(f); sc.Scan(); lines++ {
		var kind string
		var n, lo, hi, wantCount int
		var mul, add uint32
		var wantHash uint64
		if _, err := fmt.Sscanf(sc.Text(), "%s %d %d %d %d %d %d %x", &kind, &n, &lo, &hi, &mul, &add, &wantCount, &wantHash); err != nil {
			t.Fatalf("%q: %v", sc.Text(), err)
		}
		key := fmt.Sprint(kind, n)
		if inputs[key] == nil {
			inputs[key] = generate(kind, n)
		}
		c, err := NewWithParams(lo, hi, mul, add)
		if err != nil {
			t.Fatal(err)
		}
		count, hash := 0, uint64(0xcbf29ce484222325)
		for off, chunk := range c.Chunks(inputs[key]) {
			hash = (hash ^ uint64(off+len(chunk))) * 0x100000001b3
			count++
		}
		if count != wantCount || hash != wantHash {
			t.Errorf("%s: got %d %016x", sc.Text(), count, hash)
		}
	}
	if lines == 0 {
		t.Fatal("no golden data")
	}
}

func TestArgmin(t *testing.T) {
	params := [][2]uint32{{DefaultMultiplier, DefaultAddend}, {1, 0}, {^uint32(0), ^uint32(0)}, {0x80000001, 0x7fffffff}}
	forEachLevel(t, func(t *testing.T, l level) {
		rng := rand.New(rand.NewPCG(1, 2))
		for n := range 700 {
			for _, mask := range []byte{0xff, 1, 0} {
				// An exact allocation at a varying alignment.
				a := n % 8
				b := make([]byte, a+n)[a:]
				for i := range b {
					b[i] = byte(rng.Uint32()) & mask
				}
				for _, p := range params {
					want := argminReference(b, p[0], p[1])
					if got := argminLevel(l, b, p[0], p[1]); got != want {
						t.Fatalf("n=%d mask=%#x params=%#x: got %d, want %d", n, mask, p, got, want)
					}
				}
			}
		}
	})
}

// TestArgminPlanted plants the minimum at every position, alone and with a
// later duplicate, so that every lane and the overlapping tail are covered.
func TestArgminPlanted(t *testing.T) {
	forEachLevel(t, func(t *testing.T, l level) {
		for _, n := range []int{19, 20, 35, 67, 68, 131, 135, 200, 259, 420} {
			for i := 0; i+4 <= n; i++ {
				for j := i; j+4 <= n; j++ {
					b := bytes.Repeat([]byte{0xff}, n)
					clear(b[j : j+4])
					clear(b[i : i+4])
					if got := argminLevel(l, b, 1, 0); got != i {
						t.Fatalf("n=%d i=%d j=%d: got %d", n, i, j, got)
					}
				}
			}
		}
	})
}

func TestArgminSegmented(t *testing.T) {
	forEachLevel(t, func(t *testing.T, l level) {
		for _, kind := range []string{"random", "binary", "zeros"} {
			for n := range 400 {
				b := generate(kind, n)
				want := argminReference(b, DefaultMultiplier, DefaultAddend)
				for _, seg := range []int{1, 7, 64, 100} {
					if got := argminSegmented(l, b, DefaultMultiplier, DefaultAddend, seg); got != want {
						t.Fatalf("%s n=%d seg=%d: got %d, want %d", kind, n, seg, got, want)
					}
				}
			}
		}
	})
}

func TestReader(t *testing.T) {
	data := generate("random", 3<<20+12345)
	wrap := map[string]func(io.Reader) io.Reader{
		"plain":   func(r io.Reader) io.Reader { return r },
		"half":    iotest.HalfReader,
		"dataErr": iotest.DataErrReader,
	}
	for _, sizes := range [][2]int{{0, 100}, {64, 64}, {4096, 12288}, {1 << 20, 2 << 20}, {4 << 20, 8 << 20}} {
		c, err := New(sizes[0], sizes[1])
		if err != nil {
			t.Fatal(err)
		}
		r := c.NewReader(strings.NewReader("a previous stream"))
		for name, w := range wrap {
			for _, n := range []int{0, 1, sizes[1], sizes[1] + 1, len(data)} {
				in := data[:min(n, len(data))]
				if _, err := r.Next(); err != nil && err != io.EOF {
					t.Fatal(err)
				}
				r.Reset(w(bytes.NewReader(in)))
				for off, want := range c.Chunks(in) {
					got, err := r.Next()
					if err != nil || got.Offset != int64(off) || !bytes.Equal(got.Data, want) {
						t.Fatalf("%v %s n=%d: chunk at %d differs (offset %d, err %v)", sizes, name, n, off, got.Offset, err)
					}
				}
				for range 2 {
					if _, err := r.Next(); err != io.EOF {
						t.Fatalf("got %v, want EOF", err)
					}
				}
			}
		}
	}
}

func TestReaderOneByte(t *testing.T) {
	data := generate("random", 5000)
	c, _ := New(8, 64)
	r := c.NewReader(iotest.OneByteReader(bytes.NewReader(data)))
	for off, want := range c.Chunks(data) {
		got, err := r.Next()
		if err != nil || got.Offset != int64(off) || !bytes.Equal(got.Data, want) {
			t.Fatalf("chunk at %d differs (err %v)", off, err)
		}
	}
}

type emptyReader struct{}

func (emptyReader) Read([]byte) (int, error) { return 0, nil }

func TestReaderErrors(t *testing.T) {
	data := generate("random", 10000)
	c, _ := New(100, 1000)
	boom := errors.New("boom")
	r := c.NewReader(io.MultiReader(bytes.NewReader(data), iotest.ErrReader(boom)))
	var got int
	for off, want := range c.Chunks(data) {
		chunk, err := r.Next()
		if err != nil {
			if err != boom || len(data)-off >= 1000 {
				t.Fatalf("at %d: %v", off, err)
			}
			break
		}
		if !bytes.Equal(chunk.Data, want) {
			t.Fatalf("chunk at %d differs", off)
		}
		got++
	}
	if got == 0 {
		t.Fatal("no chunks before the error")
	}
	if _, err := r.Next(); err != boom {
		t.Fatalf("error is not sticky: %v", err)
	}
	if _, err := c.NewReader(emptyReader{}).Next(); err != io.ErrNoProgress {
		t.Fatalf("got %v, want ErrNoProgress", err)
	}
}

func TestNewErrors(t *testing.T) {
	for _, s := range [][2]int{{-1, 5}, {0, 0}, {6, 5}, {0, -1}} {
		if _, err := New(s[0], s[1]); err == nil {
			t.Errorf("New(%d, %d) succeeded", s[0], s[1])
		}
	}
	if _, err := NewWithParams(1, 2, 4, 0); err == nil {
		t.Error("even multiplier accepted")
	}
}

func TestNoAllocs(t *testing.T) {
	data := generate("random", 1<<16)
	c, _ := New(100, 1000)
	if n := testing.AllocsPerRun(10, func() { c.Next(data) }); n != 0 {
		t.Errorf("Next allocates %v times", n)
	}
}

func FuzzArgmin(f *testing.F) {
	f.Add([]byte("Hello, world! This is an example of MinCDC chunking."), DefaultMultiplier, DefaultAddend)
	f.Fuzz(func(t *testing.T, b []byte, mul, add uint32) {
		want := argminReference(b, mul, add)
		for l := generic; l <= detect(); l++ {
			if got := argminLevel(l, b, mul, add); got != want {
				t.Fatalf("%v: got %d, want %d", l, got, want)
			}
		}
	})
}

func BenchmarkChunks(b *testing.B) {
	data := generate("random", 64<<20)
	for _, s := range [][2]int{{6144, 10240}, {4096, 12288}, {16384, 65536}, {256 << 10, 1 << 20}} {
		c, _ := New(s[0], s[1])
		b.Run(fmt.Sprintf("%d-%d", s[0], s[1]), func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				for range c.Chunks(data) {
				}
			}
		})
	}
}

func BenchmarkArgmin(b *testing.B) {
	data := generate("random", 8192)
	for l := generic; l <= detect(); l++ {
		b.Run(l.String(), func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				argminLevel(l, data, DefaultMultiplier, DefaultAddend)
			}
		})
	}
}
