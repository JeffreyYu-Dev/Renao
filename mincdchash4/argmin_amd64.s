//go:build !purego

#include "textflag.h"


// See simd.go for the contract of these kernels. Register use in the SSE4.1 and
// AVX2 kernels (AVX-512 adds 8 and 9 as scratch):
//
//   AX p    CX last    DX offset    BX out
//   0 block minimum, 1 scratch, 2 multiplier, 3 addend,
//   4 lane minimum, 5 lane offset, 6 offset vector, 7 step vector
//
// An offset vector entry is always larger than the lane offset it may replace,
// so "take the new offset where the minimum changed" is max(old, new & changed).

#define PREFETCH_DISTANCE 16384

#define SSE_HASH(disp, X) \
	MOVOU disp(AX)(DX*1), X \
	PMULLD X2, X \
	PADDL X3, X

#define SSE_BLOCK \
	SSE_HASH(0, X0) \
	SSE_HASH(1, X1) \
	PMINUD X1, X0 \
	SSE_HASH(2, X1) \
	PMINUD X1, X0 \
	SSE_HASH(3, X1) \
	PMINUD X1, X0 \
	MOVOA X4, X1 \
	PMINUD X0, X4 \
	PCMPEQL X4, X1 \
	PANDN X6, X1 \
	PMAXUD X1, X5

#define SSE_KERNEL \
	MOVL mul+16(FP), X2 \
	PSHUFD $0, X2, X2 \
	MOVL add+20(FP), X3 \
	PSHUFD $0, X3, X3 \
	PCMPEQL X4, X4 \
	PXOR X5, X5 \
	PXOR X6, X6 \
	MOVL $16, DX \
	MOVL DX, X7 \
	PSHUFD $0, X7, X7 \
	XORL DX, DX

#define SSE_FINISH \
	MOVOU X4, 0(BX) \
	MOVOU X5, 64(BX)

#define AVX2_HASH(disp, Y) \
	VPMULLD disp(AX)(DX*1), Y2, Y \
	VPADDD Y3, Y, Y

#define AVX2_BLOCK \
	AVX2_HASH(0, Y0) \
	AVX2_HASH(1, Y1) \
	VPMINUD Y1, Y0, Y0 \
	AVX2_HASH(2, Y1) \
	VPMINUD Y1, Y0, Y0 \
	AVX2_HASH(3, Y1) \
	VPMINUD Y1, Y0, Y0 \
	VPMINUD Y0, Y4, Y0 \
	VPCMPEQD Y0, Y4, Y1 \
	VMOVDQA Y0, Y4 \
	VPANDN Y6, Y1, Y1 \
	VPMAXUD Y1, Y5, Y5

#define AVX2_KERNEL \
	VPBROADCASTD mul+16(FP), Y2 \
	VPBROADCASTD add+20(FP), Y3 \
	VPCMPEQD Y4, Y4, Y4 \
	VPXOR Y5, Y5, Y5 \
	VPXOR Y6, Y6, Y6 \
	VPSRLD $31, Y4, Y7 \
	VPSLLD $5, Y7, Y7 \
	XORL DX, DX

// The low half of last is enough, as it fits in 32 bits.
#define AVX2_LAST_OFFSET \
	VPBROADCASTD last+8(FP), Y6

#define AVX2_FINISH \
	VMOVDQU Y4, 0(BX) \
	VMOVDQU Y5, 64(BX) \
	VZEROUPPER

// func argminSSE41(p *byte, last int, mul, add uint32, out *lanes)
TEXT ·argminSSE41(SB), NOSPLIT, $0-32
	MOVQ p+0(FP), AX
	MOVQ last+8(FP), CX
	MOVQ out+24(FP), BX
	SSE_KERNEL
	CMPQ DX, CX
	JGE tail

loop:
	PREFETCHT0 PREFETCH_DISTANCE(AX)(DX*1)
	SSE_BLOCK
	PADDL X7, X6
	ADDQ $16, DX
	CMPQ DX, CX
	JLT loop

tail:
	MOVQ CX, DX
	MOVL CX, X6
	PSHUFD $0, X6, X6
	SSE_BLOCK
	SSE_FINISH
	RET

// func argminAVX2(p *byte, last int, mul, add uint32, out *lanes)
TEXT ·argminAVX2(SB), NOSPLIT, $0-32
	MOVQ p+0(FP), AX
	MOVQ last+8(FP), CX
	MOVQ out+24(FP), BX
	AVX2_KERNEL
	CMPQ DX, CX
	JGE tail

loop:
	PREFETCHT0 PREFETCH_DISTANCE(AX)(DX*1)
	AVX2_BLOCK
	VPADDD Y7, Y6, Y6
	ADDQ $32, DX
	CMPQ DX, CX
	JLT loop

tail:
	MOVQ CX, DX
	AVX2_LAST_OFFSET
	AVX2_BLOCK
	AVX2_FINISH
	RET

#define AVX512_BLOCK \
	VPMULLD 0(AX)(DX*1), Z2, Z0 \
	VPADDD Z3, Z0, Z0 \
	VPMULLD 1(AX)(DX*1), Z2, Z1 \
	VPADDD Z3, Z1, Z1 \
	VPMULLD 2(AX)(DX*1), Z2, Z8 \
	VPADDD Z3, Z8, Z8 \
	VPMULLD 3(AX)(DX*1), Z2, Z9 \
	VPADDD Z3, Z9, Z9 \
	VPMINUD Z1, Z0, Z0 \
	VPMINUD Z9, Z8, Z8 \
	VPMINUD Z8, Z0, Z0 \
	VPCMPUD $1, Z4, Z0, K1 \
	VPMINUD Z0, Z4, Z4 \
	VMOVDQA32 Z6, K1, Z5

// func argminAVX512(p *byte, last int, mul, add uint32, out *lanes)
TEXT ·argminAVX512(SB), NOSPLIT, $0-32
	MOVQ p+0(FP), AX
	MOVQ last+8(FP), CX
	MOVQ out+24(FP), BX
	MOVL mul+16(FP), DX
	VPBROADCASTD DX, Z2
	MOVL add+20(FP), DX
	VPBROADCASTD DX, Z3
	VPTERNLOGD $0xff, Z4, Z4, Z4
	VPXORD Z5, Z5, Z5
	VPXORD Z6, Z6, Z6
	MOVL $64, DX
	VPBROADCASTD DX, Z7
	XORL DX, DX
	CMPQ DX, CX
	JGE tail

loop:
	PREFETCHT0 PREFETCH_DISTANCE(AX)(DX*1)
	AVX512_BLOCK
	VPADDD Z7, Z6, Z6
	ADDQ $64, DX
	CMPQ DX, CX
	JLT loop

tail:
	MOVQ CX, DX
	VPBROADCASTD CX, Z6
	AVX512_BLOCK
	VMOVDQU32 Z4, 0(BX)
	VMOVDQU32 Z5, 64(BX)
	VZEROUPPER
	RET
