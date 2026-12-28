package mincdchash4

import (
	"os"
	"syscall"
	"testing"
)

// TestBounds places inputs directly between two inaccessible pages, so a
// kernel that reads outside its input crashes.
func TestBounds(t *testing.T) {
	page := os.Getpagesize()
	mem, err := syscall.Mmap(-1, 0, 3*page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		t.Skip(err)
	}
	defer syscall.Munmap(mem)
	copy(mem[page:], generate("random", page))
	for _, guard := range [][]byte{mem[:page], mem[2*page:]} {
		if err := syscall.Mprotect(guard, syscall.PROT_NONE); err != nil {
			t.Skip(err)
		}
	}
	data := mem[page : 2*page : 2*page]
	forEachLevel(t, func(t *testing.T, l level) {
		for n := range 700 {
			for _, b := range [][]byte{data[:n:n], data[page-n:]} {
				want := argminReference(b, DefaultMultiplier, DefaultAddend)
				if got := argminLevel(l, b, DefaultMultiplier, DefaultAddend); got != want {
					t.Fatalf("n=%d: got %d, want %d", n, got, want)
				}
			}
		}
	})
}
