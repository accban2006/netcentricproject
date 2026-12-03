#!/usr/bin/env sh
# Regenerate gen/catalogpb from proto/catalog.proto. Run from the module root.
# PROTOC defaults to "protoc" on PATH; plugins must be in $(go env GOPATH)/bin.
set -e
export PATH="$(go env GOPATH)/bin:$PATH"
${PROTOC:-protoc} -I proto \
  --go_out=gen/catalogpb --go_opt=paths=source_relative \
  --go-grpc_out=gen/catalogpb --go-grpc_opt=paths=source_relative \
  proto/catalog.proto
