package chunks

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"
)

func testKeys(t testing.TB) Keys {
	t.Helper()
	keys, err := DeriveKeys(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// random returns the same n bytes each time.
func random(n int) []byte {
	data := make([]byte, n)
	rand.NewChaCha8([32]byte{1}).Read(data)
	return data
}

// The values are from test_vectors.json of BLAKE3 itself.
func TestOfficialValues(t *testing.T) {
	t.Parallel()
	keys := Keys{Naming: [32]byte([]byte("whats the Elvish word for friend"))}
	for size, want := range map[int]string{
		0:      "92b2b75604ed3c761f9d6f62392c8a9227ad0ea3f09573e783f1498a4ed60d26",
		1:      "6d7878dfff2f485635d39013278ae14f1454b8c0a3a2d34bc1ab38228a80c95b",
		1024:   "75c46f6f3d9eb4f55ecaaee480db732e6c2105546f1e675003687c31719c7ba4",
		1025:   "357dc55de0c7e382c900fd6e320acc04146be01db6a8ce7210b7189bd664ea69",
		102400: "1c35d1a5811083fd7119f5d5d1ba027b4d01c0c6c49fb6ff2cf75393ea5db4a7",
	} {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(i % 251)
		}
		if name := keys.Name(data); hex.EncodeToString(name[:]) != want {
			t.Errorf("%d bytes: got %x, want %s", size, name, want)
		}
	}
}

func split(t testing.TB, data []byte) Contents {
	t.Helper()
	s, err := NewSplitter()
	if err != nil {
		t.Fatal(err)
	}
	contents, err := s.Split(bytes.NewReader(data), testKeys(t))
	if err != nil {
		t.Fatal(err)
	}
	return contents
}

func TestSplit(t *testing.T) {
	t.Parallel()
	keys, data := testKeys(t), random(50<<20)
	whole := split(t, data)
	if whole.Size != int64(len(data)) || whole.ID != keys.Name(data) {
		t.Errorf("got %d bytes with the id %x", whole.Size, whole.ID)
	}
	at := 0
	names := map[Name]bool{}
	for i, chunk := range whole.Chunks {
		if chunk.Size > MaxSize || chunk.Size < MinSize && i < len(whole.Chunks)-1 {
			t.Errorf("chunk %d has %d bytes", i, chunk.Size)
		}
		if chunk.Name != keys.Name(data[at:at+chunk.Size]) {
			t.Errorf("chunk %d has another name than its contents", i)
		}
		at += chunk.Size
		names[chunk.Name] = true
	}
	if at != len(data) {
		t.Errorf("the chunks have %d bytes", at)
	}

	edited := bytes.Clone(data)
	edited[len(edited)/2]++
	inserted := append([]byte("x"), data...)
	for what, test := range map[string]struct {
		data []byte
		most int
	}{"a byte in the middle": {edited, 2}, "a byte at the start": {inserted, 3}} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			changed := 0
			for _, chunk := range split(t, test.data).Chunks {
				if !names[chunk.Name] {
					changed++
				}
			}
			if changed == 0 || changed > test.most {
				t.Errorf("changed %d chunks", changed)
			}
		})
	}
}

func TestSplitAgain(t *testing.T) {
	t.Parallel()
	s, err := NewSplitter()
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{random(5 << 20), nil, []byte("short")} {
		got, err := s.Split(bytes.NewReader(data), testKeys(t))
		if err != nil || got.ID != testKeys(t).Name(data) || got.Size != int64(len(data)) || (len(got.Chunks) == 0) != (len(data) == 0) {
			t.Errorf("%d bytes: got %d in %d chunks, %v", len(data), got.Size, len(got.Chunks), err)
		}
	}
	broken := errors.New("broken")
	if _, err := s.Split(io.MultiReader(bytes.NewReader(random(3<<20)), iotest.ErrReader(broken)), testKeys(t)); !errors.Is(err, broken) {
		t.Errorf("a broken reader gave %v", err)
	}
}

// CHUNK_CORPUS is a folder. It prints, for several sizes, how many chunks its files have,
// how much is saved because some are the same, and how much a small edit sends again.
func BenchmarkChunkSizes(b *testing.B) {
	corpus := os.Getenv("CHUNK_CORPUS")
	if corpus == "" {
		b.Skip("CHUNK_CORPUS is not set")
	}
	keys := testKeys(b)
	for _, kb := range []int{16, 64, 128, 256, 512, 1024, 2048} {
		low, high := kb<<10, 4*kb<<10
		b.Run(fmt.Sprintf("%d-%dKB", kb, 4*kb), func(b *testing.B) {
			s, err := newSplitter(low, high)
			if err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				var total, kept, count, again, edits int64
				seen := map[Name]bool{}
				err := filepath.WalkDir(corpus, func(path string, d fs.DirEntry, err error) error {
					if err != nil || !d.Type().IsRegular() {
						return nil // what can't be read doesn't count
					}
					file, err := os.Open(path)
					if err != nil {
						return nil
					}
					defer file.Close()
					contents, err := s.Split(file, keys)
					if err != nil || contents.Size == 0 {
						return nil
					}
					total += contents.Size
					own := map[Name]bool{}
					for _, chunk := range contents.Chunks {
						count++
						own[chunk.Name] = true
						if !seen[chunk.Name] {
							seen[chunk.Name] = true
							kept += int64(chunk.Size)
						}
					}
					for _, at := range []int64{0, contents.Size / 2, contents.Size} {
						edited := io.MultiReader(io.NewSectionReader(file, 0, at), bytes.NewReader([]byte("x")),
							io.NewSectionReader(file, at, contents.Size-at))
						after, err := s.Split(edited, keys)
						if err != nil {
							return nil
						}
						edits++
						for _, chunk := range after.Chunks {
							if !own[chunk.Name] {
								again += int64(chunk.Size)
							}
						}
					}
					return nil
				})
				if err != nil || edits == 0 {
					b.Fatal("nothing to read in CHUNK_CORPUS: ", err)
				}
				b.ReportMetric(float64(count), "chunks")
				b.ReportMetric(100*float64(total-kept)/float64(total), "%saved")
				b.ReportMetric(float64(again/edits)/1024, "KB/edit")
			}
		})
	}
}

func TestNameOf(t *testing.T) {
	keys := testKeys(t)
	data := random(3 << 20)
	if got, err := keys.NameOf(bytes.NewReader(data)); err != nil || got != keys.Name(data) {
		t.Errorf("got %x, %v", got, err)
	}
	if _, err := keys.NameOf(iotest.ErrReader(io.ErrUnexpectedEOF)); err == nil {
		t.Error("an error got lost")
	}
}
