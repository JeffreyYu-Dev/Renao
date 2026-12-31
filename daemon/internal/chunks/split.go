package chunks

import (
	"errors"
	"fmt"
	"io"

	"github.com/zeebo/blake3"

	"daemon/internal/mincdchash4"
)

// The sizes of chunks. They can be changed: a file is then sent whole the next time it
// changes. BenchmarkChunkSizes compares some.
const (
	MinSize = 512 << 10
	MaxSize = 2 << 20
)

// Name is what a chunk is called, and what a file's contents are known by. The same
// contents in the same library always have the same one.
type Name [32]byte

// Chunk is a piece of a file.
type Chunk struct {
	Name Name
	Size int
}

// Contents is what's in a file, as its chunks in order.
type Contents struct {
	ID     Name // of the whole file, however it was split
	Size   int64
	Chunks []Chunk // none if the file is empty
}

// Name returns the name of data.
func (k Keys) Name(data []byte) Name {
	h := k.hasher()
	h.Write(data) // never fails
	return sum(h)
}

// NameOf returns the name of all that's in r, as Contents.ID.
func (k Keys) NameOf(r io.Reader) (Name, error) {
	h := k.hasher()
	if _, err := io.Copy(h, r); err != nil {
		return Name{}, err
	}
	return sum(h), nil
}

func (k Keys) hasher() *blake3.Hasher {
	h, err := blake3.NewKeyed(k.Naming[:])
	if err != nil {
		panic(err) // only for a key of another size
	}
	return h
}

func sum(h *blake3.Hasher) (name Name) {
	h.Sum(name[:0])
	return name
}

// Splitter splits files. It keeps a buffer, and isn't safe for concurrent use.
type Splitter struct {
	reader *mincdchash4.Reader
}

// NewSplitter returns a Splitter for chunks of MinSize to MaxSize.
func NewSplitter() (*Splitter, error) { return newSplitter(MinSize, MaxSize) }

func newSplitter(low, high int) (*Splitter, error) {
	chunker, err := mincdchash4.New(low, high)
	if err != nil {
		return nil, err
	}
	return &Splitter{reader: chunker.NewReader(nil)}, nil
}

// Split reads r to its end.
func (s *Splitter) Split(r io.Reader, keys Keys) (Contents, error) {
	s.reader.Reset(r)
	defer s.reader.Reset(nil)
	whole := keys.hasher()
	var c Contents
	for {
		chunk, err := s.reader.Next()
		if errors.Is(err, io.EOF) {
			c.ID = sum(whole)
			return c, nil
		}
		if err != nil {
			return Contents{}, fmt.Errorf("split: %w", err)
		}
		whole.Write(chunk.Data)
		c.Chunks = append(c.Chunks, Chunk{Name: keys.Name(chunk.Data), Size: len(chunk.Data)})
		c.Size += int64(len(chunk.Data))
	}
}
