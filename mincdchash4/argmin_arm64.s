//go:build !purego

#include "textflag.h"

// The Go assembler has no mnemonics for these. All operate on 4S vectors.
#define MLA4S(m, n, d) WORD $(0x4ea09400 | (m)<<16 | (n)<<5 | (d))  // d += n * m
#define UMIN4S(m, n, d) WORD $(0x6ea06c00 | (m)<<16 | (n)<<5 | (d)) // d = min(n, m)
#define CMHI4S(m, n, d) WORD $(0x6ea03400 | (m)<<16 | (n)<<5 | (d)) // d = n > m

// R4-R7 point at the block plus 0, 1, 2 and 3 bytes.
// V0-V3 input, V4-V7 hashes, V16 multiplier, V17 addend, V18 lane minimum,
// V19 lane offset, V20 offset vector, V21 step vector.
#define BLOCK \
	VLD1.P 16(R4), [V0.B16] \
	VLD1.P 16(R5), [V1.B16] \
	VLD1.P 16(R6), [V2.B16] \
	VLD1.P 16(R7), [V3.B16] \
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
	UMIN4S(6, 4, 4) \
	CMHI4S(4, 18, 5) \
	UMIN4S(4, 18, 18) \
	VBIT V5.B16, V20.B16, V19.B16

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
	ADD $1, R0, R5
	ADD $2, R0, R6
	ADD $3, R0, R7
	CMP R10, R4
	BHS tail

loop:
	BLOCK
	VADD V21.S4, V20.S4, V20.S4
	CMP R10, R4
	BLO loop

tail:
	MOVD R10, R4
	ADD $1, R10, R5
	ADD $2, R10, R6
	ADD $3, R10, R7
	VDUP R1, V20.S4
	BLOCK
	VST1 [V18.B16], (R8)
	ADD $64, R8
	VST1 [V19.B16], (R8)
	RET
