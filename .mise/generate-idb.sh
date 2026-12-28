#!/usr/bin/env bash
set -euo pipefail

# --- idb proto ---
mkdir -p cmd/internal/idb/proto
IDB_PROTO_URL="https://raw.githubusercontent.com/facebook/idb/e10a90af5372dbcd404eb2fbc38fa3c88630fbd7/proto/idb.proto"
curl -fsSL "$IDB_PROTO_URL" -o cmd/internal/idb/proto/idb.proto
# Inject go_package option for our module
sed -i '' '/^package idb;/a\
option go_package = "'"$GO_MODULE"'/internal/idb/idbproto";
' cmd/internal/idb/proto/idb.proto
protoc \
  --go_out=cmd --go_opt=module="$GO_MODULE" \
  --go-grpc_out=cmd --go-grpc_opt=module="$GO_MODULE" \
  --proto_path=cmd/internal/idb/proto \
  cmd/internal/idb/proto/*.proto
