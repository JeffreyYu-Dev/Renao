package mincdchash4

import "io"

const (
	readBufferSize = 1 << 20
	maxEmptyReads  = 100
)

// A Chunk is a piece of a stream.
type Chunk struct {
	Offset int64  // position of Data in the stream
	Data   []byte // valid until the next call to Reader.Next or Reader.Reset
}

// A Reader splits a stream into chunks. The boundaries are the same as those
// of [Chunker.Chunks] over the whole stream, however the underlying reader
// splits its reads. A Reader is not safe for concurrent use.
type Reader struct {
	c          *Chunker
	r          io.Reader
	buf        []byte
	start, end int // unconsumed bytes are buf[start:end]
	off        int64
	err        error // sticky error from r
}

// NewReader returns a Reader that chunks r. It allocates a buffer of
// MaxSize + 1 MiB and does no further buffering allocations.
func (c *Chunker) NewReader(r io.Reader) *Reader {
	return &Reader{c: c, r: r, buf: make([]byte, c.max+readBufferSize)}
}

// Reset makes the Reader chunk a new stream from its start, reusing its buffer.
func (r *Reader) Reset(src io.Reader) {
	*r = Reader{c: r.c, r: src, buf: r.buf}
}

// Next returns the next chunk. At the end of the stream it returns [io.EOF].
//
// If the underlying reader fails, Next returns that error once no more chunk
// boundaries can be determined. Bytes read after the last chunk are dropped,
// because their boundary would depend on where the failure happened.
func (r *Reader) Next() (Chunk, error) {
	r.fill()
	if r.err != nil && r.err != io.EOF && r.end-r.start < r.c.max {
		return Chunk{}, r.err
	}
	if r.start == r.end {
		return Chunk{}, io.EOF
	}
	n := r.c.Next(r.buf[r.start:r.end])
	chunk := Chunk{Offset: r.off, Data: r.buf[r.start : r.start+n : r.start+n]}
	r.start += n
	r.off += int64(n)
	return chunk, nil
}

// fill reads until a full search range is buffered or the stream ends.
func (r *Reader) fill() {
	empty := 0
	for r.err == nil && r.end-r.start < r.c.max {
		if len(r.buf)-r.start < r.c.max {
			r.end = copy(r.buf, r.buf[r.start:r.end])
			r.start = 0
		}
		n, err := r.r.Read(r.buf[r.end:])
		r.end += n
		r.err = err
		if n > 0 {
			empty = 0
		} else if empty++; err == nil && empty >= maxEmptyReads {
			r.err = io.ErrNoProgress
		}
	}
}
