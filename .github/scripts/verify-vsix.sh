#!/usr/bin/env bash
set -euo pipefail

[[ $# == 2 ]] || { echo "Expected a version and exactly one VSIX" >&2; exit 1; }
page="$(cd "$(dirname "$0")/../.." && pwd)/cmd/internal/preview/web/simulator.html"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
unzip -q "$2" -d "$tmp"
cd "$tmp/extension"

# In git it is a link to a file outside the extension, which would lead nowhere for users.
[[ ! -L media/simulator.html ]] && cmp "$page" media/simulator.html || { echo "The VSIX does not contain the page" >&2; exit 1; }

# The VS Code host supplies this module. Use injected callbacks for the UI.
mkdir -p node_modules/vscode
echo 'module.exports = {};' > node_modules/vscode/index.js
node - "$1" <<'JS'
const assert = require("node:assert/strict");
const { MIN_CLI_VERSION, checkCliVersion } = require("./out/versionCheck.js");
const expected = process.argv[2];
assert.notEqual(expected, "0.0.0");
assert.equal(require("./package.json").version, expected);
assert.equal(MIN_CLI_VERSION, expected);

async function verify() {
  for (const version of ["0.0.0", expected]) {
    const warnings = [];
    await checkCliVersion("axe", {
      queryCliVersion: async () => version,
      showWarning: async message => { warnings.push(message); },
    });
    assert.equal(warnings.length, version === expected ? 0 : 1);
  }
}
verify().catch(error => { console.error(error); process.exitCode = 1; });
JS
