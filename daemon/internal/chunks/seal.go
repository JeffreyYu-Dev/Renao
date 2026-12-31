package chunks

import (
	"crypto/rand"
	"errors"
	"uuid"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	// Overhead is how much longer a chunk can get: two bytes, the nonce and the proof.
	Overhead = headerSize + chacha20poly1305.NonceSizeX + chacha20poly1305.Overhead
	// MaxSealable is the largest chunk anybody may make, so that sizes can be changed.
	MaxSealable = 8 << 20

	headerSize = 2 // the format and the compression

	format     = 1
	plain      = 0
	compressed = 1
)

// ErrDamaged means a sealed chunk isn't what was sealed, or belongs somewhere else.
var ErrDamaged = errors.New("the chunk is damaged")

// Sealer turns chunks into what's stored in the bucket, and back. It keeps some memory,
// and isn't safe for concurrent use.
type Sealer struct {
	encoder  *zstd.Encoder
	decoder  *zstd.Decoder
	packed   []byte
	unsealed []byte
	unpacked []byte
}

// NewSealer returns a Sealer.
func NewSealer() (*Sealer, error) {
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(MaxSize), zstd.WithLowerEncoderMem(true))
	if err != nil {
		return nil, err
	}
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(MaxSealable), zstd.WithDecoderLowmem(true))
	if err != nil {
		return nil, err
	}
	return &Sealer{encoder: encoder, decoder: decoder}, nil
}

// Seal compresses data if that helps, and encrypts it. It's different each time.
func (s *Sealer) Seal(keys Keys, library uuid.UUID, name Name, data []byte) []byte {
	s.packed = s.encoder.EncodeAll(data, s.packed[:0])
	if len(s.packed) < len(data) {
		return encrypt(keys, library, name, format, compressed, s.packed)
	}
	return encrypt(keys, library, name, format, plain, data)
}

// Open returns what was sealed, or ErrDamaged. It's only good until the next Open.
func (s *Sealer) Open(keys Keys, library uuid.UUID, name Name, sealed []byte) ([]byte, error) {
	if len(sealed) < Overhead || sealed[0] != format {
		return nil, ErrDamaged
	}
	head, nonce, rest := sealed[:headerSize], sealed[headerSize:headerSize+chacha20poly1305.NonceSizeX], sealed[headerSize+chacha20poly1305.NonceSizeX:]
	aead, _ := chacha20poly1305.NewX(keys.Encryption[:]) // the key always has the right size
	data, err := aead.Open(s.unsealed[:0], nonce, rest, proven(head, library, name))
	if err != nil {
		return nil, ErrDamaged
	}
	s.unsealed = data
	switch head[1] {
	case plain:
	case compressed:
		if data, err = s.decoder.DecodeAll(data, s.unpacked[:0]); err != nil {
			return nil, ErrDamaged
		}
		s.unpacked = data
	default:
		return nil, ErrDamaged
	}
	if len(data) > MaxSealable || keys.Name(data) != name {
		return nil, ErrDamaged
	}
	return data, nil
}

func encrypt(keys Keys, library uuid.UUID, name Name, format, compression byte, payload []byte) []byte {
	sealed := make([]byte, headerSize+chacha20poly1305.NonceSizeX, len(payload)+Overhead)
	sealed[0], sealed[1] = format, compression
	nonce := sealed[headerSize:]
	rand.Read(nonce) // never fails
	aead, _ := chacha20poly1305.NewX(keys.Encryption[:])
	return aead.Seal(sealed, nonce, payload, proven(sealed[:headerSize], library, name))
}

// proven is what the proof in a sealed chunk covers besides the contents. With it, a
// chunk can't be passed off as another.
func proven(head []byte, library uuid.UUID, name Name) []byte {
	all := make([]byte, 0, headerSize+len(library)+len(name))
	all = append(all, head...)
	all = append(all, library[:]...)
	return append(all, name[:]...)
}
