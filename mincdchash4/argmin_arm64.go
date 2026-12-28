//go:build !purego

package mincdchash4

const (
	neon level = iota + 1
)

var levelNames = [...]string{"generic", "neon"}

func detect() level {
	return neon // part of the baseline Go requires
}

func blockSize(level) int { return 16 }

func runKernel(_ level, p *byte, last int, mul, add uint32, out *lanes) {
	argminNEON(p, last, mul, add, out)
}

//go:noescape
func argminNEON(p *byte, last int, mul, add uint32, out *lanes)
