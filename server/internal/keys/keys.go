// Package keys makes the keys that files are encrypted with, and protects them with
// a master key, so that a stolen database doesn't have them.
package keys

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"uuid"
)

const (
	// Size is how many bytes a key has, the master key included.
	Size = 32
	// format is the first byte of what Local wraps, so that it can change later.
	format = 1
)

// ErrCantOpen means a wrapped key was changed, belongs to another library, or was
// wrapped with another master key.
var ErrCantOpen = errors.New("the key can't be opened")

// New returns a random key for a library.
func New() []byte {
	key := make([]byte, Size)
	rand.Read(key) // never fails
	return key
}

// Wrapper protects library keys with the master key. What's wrapped only opens for
// the same library.
type Wrapper interface {
	Wrap(ctx context.Context, library uuid.UUID, key []byte) ([]byte, error)
	Unwrap(ctx context.Context, library uuid.UUID, wrapped []byte) ([]byte, error)
}

// Local is a Wrapper with the master key in memory, for development. In production
// a key service should have it.
type Local struct {
	aead cipher.AEAD
}

// NewLocal returns a Local for a master key of 32 bytes.
func NewLocal(master []byte) (*Local, error) {
	if len(master) != Size {
		return nil, fmt.Errorf("a master key has %d bytes, not %d", Size, len(master))
	}
	block, err := aes.NewCipher(master)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Local{aead: aead}, nil
}

// Wrap encrypts a library's key.
func (l *Local) Wrap(_ context.Context, library uuid.UUID, key []byte) ([]byte, error) {
	return l.aead.Seal([]byte{format}, nil, key, library[:]), nil
}

// Unwrap returns the key that was wrapped for library, or ErrCantOpen.
func (l *Local) Unwrap(_ context.Context, library uuid.UUID, wrapped []byte) ([]byte, error) {
	if len(wrapped) == 0 || wrapped[0] != format {
		return nil, ErrCantOpen
	}
	key, err := l.aead.Open(nil, nil, wrapped[1:], library[:])
	if err != nil {
		return nil, ErrCantOpen
	}
	return key, nil
}
