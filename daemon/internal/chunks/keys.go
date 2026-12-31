// Package chunks turns files into what's stored in the bucket. It uses no disk and no
// network.
package chunks

import (
	"fmt"

	"github.com/zeebo/blake3"
)

// What the keys are for. Never change these, or nobody can read their files again.
const (
	forNaming     = "renao 2026-12-30 chunk names"
	forEncryption = "renao 2026-12-30 chunk encryption"
)

// Keys are made from a library's key. Keep them in memory only, and never log them.
type Keys struct {
	Naming     [32]byte // gives the same contents the same name
	Encryption [32]byte
}

// DeriveKeys returns the keys for a library. They're the same on every computer.
func DeriveKeys(library []byte) (Keys, error) {
	var keys Keys
	if len(library) != 32 {
		return keys, fmt.Errorf("a library's key has 32 bytes, not %d", len(library))
	}
	blake3.DeriveKey(forNaming, library, keys.Naming[:])
	blake3.DeriveKey(forEncryption, library, keys.Encryption[:])
	return keys, nil
}
