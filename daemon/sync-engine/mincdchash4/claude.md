# mincdchash4

Go port of MinCDCHash4 from the Rust crate https://github.com/orlp/mincdc.
A package of the `sync-engine` module, imported as `sync-engine/mincdchash4`.
SIMD kernels are Go assembly for amd64 (AVX-512F, AVX2, SSE4.1) and arm64
(NEON). Everything else uses portable Go. No cgo.

## Layout

- `mincdchash4.go`: API, segmentation, portable search (`argminGeneric`)
- `reader.go`: stream chunker
- `simd.go`: kernel contract (read this before editing assembly), tail handling
  and final reduction
- `argmin_arm64.s`, `argmin_amd64.s`: kernels
- `testdata/golden.txt`: boundaries generated with the Rust crate. Never
  regenerate it from this code or edit it to make a test pass.

## Rules

- Boundaries must stay identical on every platform. Ties go to the first
  position.
- Kernels must not read outside p[0 : last+blockSize+3].
- Target Linux, Windows and macOS on amd64 and arm64.
- The Go assembler lacks some NEON integer mnemonics, so they are encoded with
  WORD macros. Check new encodings with a disassembler.

## Commands

Run these from this directory.

    go vet . && go test .                # correctness, all kernels on this CPU
    go test -tags purego .               # without SIMD
    ./test-all.sh                        # also other targets
    go test -run '^$' -bench . -count 5 .

TestBounds, which catches out-of-bounds reads, only runs on Linux.

## Current task: speed up the NEON kernel

Baseline on a MacBook Pro M5 (one core, typical of 5 runs):

| Benchmark             | GB/s |
| --------------------- | ---- |
| Chunks/6144-10240     | 20.4 |
| Chunks/4096-12288     | 11.7 |
| Chunks/16384-65536    | 10.5 |
| Chunks/262144-1048576 | 11.0 |
| Argmin/generic        | 2.2  |
| Argmin/neon           | 12.4 |

The Rust README reports 23.8 (6144-10240) and 15.7 (4096-12288) on an M2 Pro,
on different data. The cause of the gap is not known. Ideas, none measured:

1. Run the Rust crate on this Mac with the same data, for a fair target.
2. Unroll to two or four blocks per iteration. The Rust kernel does two.
3. Keep independent minimum and offset accumulators per unrolled block, to
   break the loop-carried dependency, and merge them at the end. Ties must
   still go to the first position.
4. Load with plain offsets instead of four post-incremented pointers.
5. Compare MLA plus register copy with separate MUL and ADD.

Change one thing at a time, benchmark each, and keep only what helps.
