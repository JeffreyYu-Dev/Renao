// Package mincdchash4 implements MinCDCHash4, a fast content-defined chunking
// algorithm designed by Orson Peters (https://github.com/orlp/mincdc).
//
// Given a minimum and maximum chunk size, the end of each chunk is the first
// position i in [min, max] that minimizes
//
//	hash(littleEndianUint32(data[i-4:i])), where hash(x) = x*multiplier + addend
//
// with 32-bit wrapping arithmetic. Boundaries therefore depend on content, not
// on absolute position, so identical regions tend to be split identically.
//
// Results are the same on every platform and match the Rust mincdc crate
// (MinCdcHash4). The search uses SIMD where a kernel exists for the CPU, and
// portable Go everywhere else. Build with -tags purego to disable SIMD.
//
// The hash is not cryptographic: someone who controls the input can choose
// where the boundaries fall.
package mincdchash4

import (
	"encoding/binary"
	"errors"
	"fmt"
	"iter"
)

// Hash parameters used by [New]. They match the defaults of the Rust crate.
const (
	DefaultMultiplier uint32 = 0x915f77f5
	DefaultAddend     uint32 = 0x34636463
)

// windowSize is the number of bytes hashed at each candidate boundary.
const windowSize = 4

var (
	errSizes      = errors.New("mincdchash4: sizes must satisfy 0 <= min <= max and max > 0")
	errMultiplier = errors.New("mincdchash4: multiplier must be odd")
)

// A Chunker holds chunking parameters. It is immutable, and safe for
// concurrent use. Create one with [New] or [NewWithParams].
type Chunker struct {
	min, max int
	mul, add uint32
}

// New returns a Chunker that produces chunks of min to max bytes, using the
// default hash parameters. Only the last chunk of an input may be shorter than
// min. For typical data the mean chunk size is close to (min+max)/2.
func New(min, max int) (*Chunker, error) {
	return NewWithParams(min, max, DefaultMultiplier, DefaultAddend)
}

// NewWithParams is like [New] with custom hash parameters. The multiplier must
// be odd. Data chunked with different parameters does not deduplicate.
func NewWithParams(min, max int, multiplier, addend uint32) (*Chunker, error) {
	if min < 0 || max <= 0 || min > max {
		return nil, fmt.Errorf("%w (min=%d, max=%d)", errSizes, min, max)
	}
	if multiplier%2 == 0 {
		return nil, fmt.Errorf("%w (got %#x)", errMultiplier, multiplier)
	}
	return &Chunker{min: min, max: max, mul: multiplier, add: addend}, nil
}

// MinSize returns the minimum chunk size.
func (c *Chunker) MinSize() int { return c.min }

// MaxSize returns the maximum chunk size.
func (c *Chunker) MaxSize() int { return c.max }

// Next returns the length of the first chunk of data. It returns 0 only if
// data is empty.
//
// Next treats the end of data as the end of the input. When data is a prefix
// of a longer stream, the result is final only if len(data) >= MaxSize.
func (c *Chunker) Next(data []byte) int {
	if len(data) <= c.min {
		return len(data)
	}
	start := max(c.min-windowSize, 0)
	search := data[start:min(c.max, len(data))]
	if len(search) < windowSize {
		return start + len(search)
	}
	return start + windowSize + argmin(search, c.mul, c.add)
}

// Chunks returns an iterator over the chunks of data, as pairs of the chunk's
// offset and contents. Chunks alias data.
func (c *Chunker) Chunks(data []byte) iter.Seq2[int, []byte] {
	return func(yield func(int, []byte) bool) {
		for off := 0; off < len(data); {
			end := off + c.Next(data[off:])
			if !yield(off, data[off:end:end]) {
				return
			}
			off = end
		}
	}
}

// Implementation names the search implementation selected for this CPU, for
// example "avx2", "neon" or "generic".
func Implementation() string { return active.String() }

func hash4(b []byte, mul, add uint32) uint32 {
	return binary.LittleEndian.Uint32(b)*mul + add
}

// maxSegment bounds how much one kernel call scans, because kernels track
// positions in 32-bit lanes.
const maxSegment = 1 << 30

// argmin returns the first i that minimizes hash4(b[i:]), or 0 if len(b) < 4.
func argmin(b []byte, mul, add uint32) int {
	if len(b) <= maxSegment {
		return argminLevel(active, b, mul, add)
	}
	return argminSegmented(active, b, mul, add, maxSegment)
}

func argminSegmented(l level, b []byte, mul, add uint32, segment int) int {
	best, bestHash := 0, ^uint32(0)
	for rest := b; len(rest) >= windowSize; {
		// Segments overlap by three bytes so that no window is missed.
		n := min(len(rest), segment+windowSize-1)
		i := argminLevel(l, rest[:n], mul, add)
		if h := hash4(rest[i:], mul, add); h < bestHash {
			best, bestHash = len(b)-len(rest)+i, h
		}
		rest = rest[min(len(rest), segment):]
	}
	return best
}

// argminGeneric is the portable implementation of argmin.
func argminGeneric(b []byte, mul, add uint32) int {
	best, bestHash := 0, ^uint32(0)
	i := 0
	for ; len(b)-i >= 8; i += 4 {
		x := binary.LittleEndian.Uint64(b[i:])
		h0 := uint32(x)*mul + add
		h1 := uint32(x>>8)*mul + add
		h2 := uint32(x>>16)*mul + add
		h3 := uint32(x>>24)*mul + add
		if h := min(h0, h1, h2, h3); h < bestHash {
			bestHash = h
			switch h {
			case h0:
				best = i
			case h1:
				best = i + 1
			case h2:
				best = i + 2
			default:
				best = i + 3
			}
		}
	}
	for ; len(b)-i >= windowSize; i++ {
		if h := hash4(b[i:], mul, add); h < bestHash {
			best, bestHash = i, h
		}
	}
	return best
}
