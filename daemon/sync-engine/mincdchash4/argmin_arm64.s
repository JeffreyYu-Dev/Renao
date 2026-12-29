//go:build !purego

#include "textflag.h"

// The Go assembler has no mnemonics for these. All operate on 4S vectors.
#define MLA4S(m, n, d) WORD $(0x4ea09400 | (m)<<16 | (n)<<5 | (d))  // d += n * m
#define UMIN4S(m, n, d) WORD $(0x6ea06c00 | (m)<<16 | (n)<<5 | (d)) // d = min(n, m)
#define CMHI4S(m, n, d) WORD $(0x6ea03400 | (m)<<16 | (n)<<5 | (d)) // d = n > m
#define UMINV4S(n, d) WORD $(0x6eb1a800 | (n)<<5 | (d))             // d = min over lanes of n

// V0-V7 scratch, V16 multiplier, V17 addend, V18 lane minimum, V19 lane offset,
// V20 offset vector, V21 block step, V22-V23 segment minimum, V24 segment step.

// HASH sets Vd to the lane minimum of the block at R4+o0, where o1 to o3 are
// o0 plus 1, 2 and 3.
#define HASH(o0, o1, o2, o3, d) \
	FMOVQ o0(R4), F0 \
	FMOVQ o1(R4), F1 \
	FMOVQ o2(R4), F2 \
	FMOVQ o3(R4), F3 \
	VMOV V17.B16, V4.B16 \
	VMOV V17.B16, V5.B16 \
	VMOV V17.B16, V6.B16 \
	VMOV V17.B16, V7.B16 \
	MLA4S(16, 0, 4) \
	MLA4S(16, 1, 5) \
	MLA4S(16, 2, 6) \
	MLA4S(16, 3, 7) \
	UMIN4S(5, 4, 4) \
	UMIN4S(7, 6, 6) \
	UMIN4S(6, 4, d)

// UPDATE merges the lane minimum Vn, found at offset V20, into V18 and V19.
#define UPDATE(n) \
	CMHI4S(n, 18, 5) \
	UMIN4S(n, 18, 18) \
	VBIT V5.B16, V20.B16, V19.B16

// BLOCK handles the block at R4 and advances to the next one.
#define BLOCK \
	HASH(0, 1, 2, 3, 4) \
	UPDATE(4) \
	VADD V21.S4, V20.S4, V20.S4 \
	ADD $16, R4

// Updating the minimum and its offset for every block would cost 3 of 11 vector
// operations, and these limit the speed. The main loop therefore only does so
// for every segment of 8 blocks. Scanning the best segment again by block then
// gives the block offset.

// func argminNEON(p *byte, last int, mul, add uint32, out *lanes)
TEXT ·argminNEON(SB), NOSPLIT, $0-32
	MOVD p+0(FP), R0
	MOVD last+8(FP), R1
	MOVWU mul+16(FP), R2
	MOVWU add+20(FP), R3
	MOVD out+24(FP), R8
	VDUP R2, V16.S4
	VDUP R3, V17.S4
	VCMEQ V18.B16, V18.B16, V18.B16
	VEOR V19.B16, V19.B16, V19.B16
	VEOR V20.B16, V20.B16, V20.B16
	MOVD $16, R9
	VDUP R9, V21.S4
	ADD R0, R1, R10 // address of the last block
	MOVD R0, R4
	CMP $112, R1
	BLE blocks
	SUB $112, R10, R11 // segments start below this address
	MOVD $128, R9
	VDUP R9, V24.S4

segment:
	HASH(0, 1, 2, 3, 22)
	HASH(16, 17, 18, 19, 23)
	UMIN4S(23, 22, 22)
	HASH(32, 33, 34, 35, 23)
	UMIN4S(23, 22, 22)
	HASH(48, 49, 50, 51, 23)
	UMIN4S(23, 22, 22)
	HASH(64, 65, 66, 67, 23)
	UMIN4S(23, 22, 22)
	HASH(80, 81, 82, 83, 23)
	UMIN4S(23, 22, 22)
	HASH(96, 97, 98, 99, 23)
	UMIN4S(23, 22, 22)
	HASH(112, 113, 114, 115, 23)
	UMIN4S(23, 22, 22)
	UPDATE(22)
	VADD V24.S4, V20.S4, V20.S4
	ADD $128, R4
	CMP R11, R4
	BLO segment

	// R12 = offset of the first segment that attained the overall minimum.
	UMINV4S(18, 5)
	VDUP V5.S[0], V5.S4
	VCMEQ V5.S4, V18.S4, V5.S4
	VCMEQ V6.B16, V6.B16, V6.B16
	VBIT V5.B16, V19.B16, V6.B16
	UMINV4S(6, 6)
	VMOV V6.S[0], R12

	// Start over with only that segment, then go on after the last segment.
	MOVD R4, R13
	VMOV V20.B16, V22.B16
	VCMEQ V18.B16, V18.B16, V18.B16
	VEOR V19.B16, V19.B16, V19.B16
	VDUP R12, V20.S4
	ADD R0, R12, R4
	BLOCK
	BLOCK
	BLOCK
	BLOCK
	BLOCK
	BLOCK
	BLOCK
	BLOCK
	VMOV V22.B16, V20.B16
	MOVD R13, R4

blocks:
	CMP R10, R4
	BHS tail

block:
	BLOCK
	CMP R10, R4
	BLO block

tail:
	MOVD R10, R4
	VDUP R1, V20.S4
	BLOCK
	VST1 [V18.B16], (R8)
	ADD $64, R8
	VST1 [V19.B16], (R8)
	RET
