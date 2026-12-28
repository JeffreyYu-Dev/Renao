//go:build !purego

package mincdchash4

import "golang.org/x/sys/cpu"

const (
	sse41 level = iota + 1
	avx2
	avx512
)

var levelNames = [...]string{"generic", "sse4.1", "avx2", "avx512"}

func detect() level {
	switch {
	case cpu.X86.HasAVX512F && cpu.X86.HasAVX2 && cpu.X86.HasSSE41:
		return avx512
	case cpu.X86.HasAVX2 && cpu.X86.HasSSE41:
		return avx2
	case cpu.X86.HasSSE41:
		return sse41
	default:
		return generic
	}
}

func blockSize(l level) int {
	switch l {
	case avx512:
		return 64
	case avx2:
		return 32
	default:
		return 16
	}
}

func runKernel(l level, p *byte, last int, mul, add uint32, out *lanes) {
	switch l {
	case avx512:
		argminAVX512(p, last, mul, add, out)
	case avx2:
		argminAVX2(p, last, mul, add, out)
	default:
		argminSSE41(p, last, mul, add, out)
	}
}

//go:noescape
func argminSSE41(p *byte, last int, mul, add uint32, out *lanes)

//go:noescape
func argminAVX2(p *byte, last int, mul, add uint32, out *lanes)

//go:noescape
func argminAVX512(p *byte, last int, mul, add uint32, out *lanes)
