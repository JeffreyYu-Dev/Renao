#!/bin/sh
# Makes the daemon's Go code from the .proto files. Run it after changing one.
# The app's Rust code is made by client/build.rs.
#
# Needs protoc, and these two in your PATH:
#   go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
#   go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
set -eu
cd "$(dirname "$0")"
protoc -I . \
  --go_out=../daemon --go_opt=module=daemon \
  --go-grpc_out=../daemon --go-grpc_opt=module=daemon \
  renao/daemon/v1/*.proto
