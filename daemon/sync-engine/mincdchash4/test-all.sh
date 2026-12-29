#!/bin/sh
# Runs the tests natively, without SIMD, and on arm64 (needs qemu-user-static
# on other hosts), then builds and vets for every supported OS.
set -eu
cd "$(dirname "$0")"
go test -count=1 .
MINCDC_WANT_IMPL=generic go test -count=1 -tags purego .
MINCDC_WANT_IMPL=neon CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go test -count=1 -exec "${QEMU_ARM64-qemu-aarch64-static}" .
for os in linux windows darwin; do
	for arch in amd64 arm64; do
		CGO_ENABLED=0 GOOS=$os GOARCH=$arch go vet .
		CGO_ENABLED=0 GOOS=$os GOARCH=$arch go test -c -o /dev/null .
		echo "built $os/$arch"
	done
done
