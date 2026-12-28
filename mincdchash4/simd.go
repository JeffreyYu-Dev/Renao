//go:build !purego && (amd64 || arm64)

package mincdchash4

// Each architecture file defines:
//
//   - its levels, numbered from 1 in increasing order of preference, where a
//     CPU that supports a level also supports every lower one
//   - detect, which returns the best supported level
//   - blockSize, the number of bytes a level handles per iteration
//   - runKernel, which calls the kernel for a level
//
// A kernel scans blocks of blockSize bytes at offsets 0, B, 2B, ... below last
// and finally at last itself, which may overlap the block before it. In each
// block it hashes the windows at every byte position by loading the block at
// byte offsets +0, +1, +2 and +3. Lane k thus covers positions 4k to 4k+3 of
// the block. For each lane the kernel records the minimum hash, and the offset
// of the first block that attained it. Only lanes that attain the overall
// minimum need this. Others may hold a larger hash of the lane, with its offset.
//
// A kernel reads p[0 : last+blockSize+3]. The caller guarantees last >= 0.

const maxLanes = 16

type lanes struct {
	hash [maxLanes]uint32
	off  [maxLanes]uint32
}

var active = detect()

func argminLevel(l level, b []byte, mul, add uint32) int {
	for l != generic && len(b) < blockSize(l)+windowSize-1 {
		l--
	}
	if l == generic {
		return argminGeneric(b, mul, add)
	}
	size := blockSize(l)
	var out lanes
	runKernel(l, &b[0], len(b)-size-(windowSize-1), mul, add, &out)

	// Ties go to the smallest group offset. The first minimum lies in the
	// aligned group that contains it. An overlapping group from the last block
	// that starts earlier and has the same minimum must contain it as well.
	best := ^uint64(0)
	for k := range min(size/4, maxLanes) {
		best = min(best, uint64(out.hash[k])<<32|uint64(out.off[k]+uint32(4*k)))
	}
	group := int(uint32(best))
	return group + argminGeneric(b[group:group+2*windowSize-1], mul, add)
}
