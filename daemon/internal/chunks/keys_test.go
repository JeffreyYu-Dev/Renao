package chunks

import (
	"encoding/hex"
	"testing"
)

// If this fails, nobody can read the files they already have. The values are from
// b3sum --derive-key.
func TestDeriveKeys(t *testing.T) {
	library := make([]byte, 32)
	for i := range library {
		library[i] = byte(i)
	}
	keys, err := DeriveKeys(library)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(keys.Naming[:]); got != "5cd6dda11aa81d6901efa8bf39e1fbad65f3892d2ae849bdcc20698cbe98c05d" {
		t.Errorf("naming: got %s", got)
	}
	if got := hex.EncodeToString(keys.Encryption[:]); got != "fc7150e4c63de7d7ea89213fe60a12169a8d1f91f060c5385fb0c1dd47497b40" {
		t.Errorf("encryption: got %s", got)
	}
}

func TestBadLibraryKey(t *testing.T) {
	for _, size := range []int{0, 31, 33} {
		if keys, err := DeriveKeys(make([]byte, size)); err == nil || keys != (Keys{}) {
			t.Errorf("%d bytes were accepted", size)
		}
	}
}
