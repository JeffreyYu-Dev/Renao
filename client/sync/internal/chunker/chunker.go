package chunker

import (
	"io"
	"math"
)

// slightly modified version of this fastcdc chunker
// https://github.com/jotfs/fastcdc-go

type Options struct {
	MinSize      int
	AverageSize  int
	MaxSize      int
	Normalzation int
	Seed         uint64
	BufferSize   int
}

type Chunker struct {
	reader io.Reader
	opts   Options
	maskS  uint64
	maskL  uint64

	buffer []byte
	offset int
	cursor int
	eof    bool
}

type Chunk struct {
	Offset int
	Length int
	Data   []byte

	Fingerprint uint64
}

func New(reader io.Reader, opts Options) *Chunker {
	bits := math.Floor(math.Log(float64(opts.AverageSize)))
	maskSBits := int(bits + 1)
	maskLBits := int(bits - 1)

	// seed the gear table
	for i, val := range GEAR_TABLE {
		GEAR_TABLE[i] = val ^ opts.Seed
	}

	return &Chunker{
		reader: reader,
		opts:   opts,
		// why minus one here?
		maskS:  (1 << maskSBits) - 1,
		maskL:  (1 << maskLBits) - 1,
		buffer: make([]byte, opts.BufferSize),
		cursor: opts.BufferSize,
	}
}

func (c *Chunker) fillBuffer() error {
	n := len(c.buffer) - c.cursor
	if n >= c.opts.MaxSize {
		return nil
	}

	// Move all data after the cursor to the start of the buffer
	copy(c.buffer[:n], c.buffer[c.cursor:])
	c.cursor = 0

	if c.eof {
		c.buffer = c.buffer[:n]
		return nil
	}

	// Fill the rest of the buffer
	m, err := io.ReadFull(c.reader, c.buffer[n:])
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		c.buffer = c.buffer[:n+m]
		c.eof = true
	} else if err != nil {
		return err
	}
	return nil
}

func (c *Chunker) Next() (Chunk, error) {
	if err := c.fillBuffer(); err != nil {
		return Chunk{}, err
	}
	if len(c.buffer) == 0 {
		return Chunk{}, io.EOF
	}

	length, fp := c.nextChunk(c.buffer[c.cursor:])

	chunk := Chunk{
		Offset:      c.offset,
		Length:      length,
		Data:        c.buffer[c.cursor : c.cursor+length],
		Fingerprint: fp,
	}

	c.cursor += length
	c.offset += chunk.Length

	return chunk, nil
}

func (c *Chunker) nextChunk(data []byte) (int, uint64) {
	fp := uint64(0)
	i := c.opts.MinSize

	if len(data) <= c.opts.MinSize {
		return len(data), fp
	}

	n := min(len(data), c.opts.MaxSize)

	for ; i < min(n, c.opts.AverageSize); i++ {
		fp = (fp << 1) + GEAR_TABLE[data[i]]
		if (fp & c.maskS) == 0 {
			return i + 1, fp
		}
	}

	for ; i < n; i++ {
		fp = (fp << 1) + GEAR_TABLE[data[i]]
		if (fp & c.maskL) == 0 {
			return i + 1, fp
		}
	}

	return i, fp
}
