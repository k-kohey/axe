#!/usr/bin/env bash
set -euo pipefail
cd "$GITHUB_ACTION_PATH"
export INSTALL_DIR="$RUNNER_TEMP/axe-bin"
if [[ "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  exec sh install.sh
fi

# A branch or commit can contain CLI features that aren't released yet.
mkdir -p "$INSTALL_DIR"
go build -C cmd -o "$INSTALL_DIR/axe" ./axe
