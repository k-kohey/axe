#!/usr/bin/env bash
set -euo pipefail
cd "$GITHUB_ACTION_PATH"
export INSTALL_DIR="$RUNNER_TEMP/axe-bin"
if [[ "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  exec sh install.sh
fi

# A branch or commit can contain CLI features that aren't released yet.
mkdir -p "$INSTALL_DIR"
if ! command -v idb_companion >/dev/null; then brew install facebook/fb/idb-companion; fi
if ! command -v protoc >/dev/null; then brew install protobuf; fi
export GOBIN="$INSTALL_DIR" PATH="$INSTALL_DIR:$PATH"
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.11
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.1
GO_MODULE=github.com/k-kohey/axe bash .mise/generate-idb.sh
go build -C cmd -o "$INSTALL_DIR/axe" ./axe
