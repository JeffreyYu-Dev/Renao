# mincdchash4

A Go implementation of MinCDCHash4, the content-defined chunking algorithm
designed by Orson Peters in [mincdc](https://github.com/orlp/mincdc). It
produces the same boundaries as the Rust crate's `MinCdcHash4` on every
platform.

```go
c, err := mincdchash4.New(4096, 12288) // min and max chunk size

// Chunk a byte slice, without copying.
for offset, chunk := range c.Chunks(data) { ... }

// Chunk a stream. chunk.Data is valid until the next call to Next.
r := c.NewReader(file)
for {
	chunk, err := r.Next()
	if err == io.EOF {
		break
	}
	...
}
```

Before publishing, change the module path in `go.mod` and `example_test.go`.

## SIMD support

The best kernel is chosen at run time. `mincdchash4.Implementation()` reports it.

| GOARCH | Kernels                | Covers                             |
| ------ | ---------------------- | ---------------------------------- |
| amd64  | AVX-512F, AVX2, SSE4.1 | Linux, Windows, Intel Macs         |
| arm64  | NEON                   | Linux, Windows, Apple silicon Macs |

Every other architecture uses portable Go, with the same results.

`-tags purego` turns SIMD off. Go 1.26 or later is required. No cgo.

## Tests

`go test` checks every kernel the CPU supports against the definition, and
against 1,548 results generated with the Rust crate (`testdata/golden.txt`).
`./test-all.sh` also runs the tests without SIMD and on arm64 under QEMU, and
builds for Linux, Windows and macOS.

## Notes

- Do not change the sizes or hash parameters of an existing store. Data chunked
  with different settings does not deduplicate.
- The hash is not cryptographic. Whoever controls the input can influence where
  the boundaries fall.
