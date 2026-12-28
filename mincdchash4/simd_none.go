//go:build purego || !(amd64 || arm64)

package mincdchash4

const active = generic

var levelNames = [...]string{"generic"}

func detect() level { return generic }

func argminLevel(_ level, b []byte, mul, add uint32) int {
	return argminGeneric(b, mul, add)
}
