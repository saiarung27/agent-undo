#!/usr/bin/env bash
# Times oops on a real repository, end to end through the CLI and hook.
# Usage: scripts/bench.sh [repo-url]   (default: microsoft/vscode)
set -euo pipefail
REPO="${1:-https://github.com/microsoft/vscode}"
OOPS="${OOPS_BIN:-$(command -v oops || echo ./oops)}"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
export OOPS_HOME="$WORK/data"

git clone --quiet --depth 1 "$REPO" "$WORK/repo"
cd "$WORK/repo"
files=$(find . -type f -not -path './node_modules/*' | wc -l | tr -d ' ')
size=$(du -sh . | cut -f1)
echo "repo: $REPO ($files files, $size)"

ms() { local s e; s=$(date +%s%N); "$@" >/dev/null 2>&1; e=$(date +%s%N); echo $(( (e - s) / 1000000 )); }
hook() { printf '{"cwd":"%s","tool_input":{"command":"%s"}}' "$PWD" "$1" | "$OOPS" hook claude; }

echo "first snapshot:            $(ms hook 'make build') ms"
sleep 3   # let timestamps settle so the stat cache can trust them
hook 'make build' >/dev/null
echo "snapshot, nothing changed: $(ms hook 'make build') ms"
echo "// edit" >> README.md
echo "snapshot, one file edited: $(ms hook 'make test') ms"
echo "read-only command:         $(ms hook 'git status') ms"
hook 'rm -rf src' >/dev/null
rm -rf src
echo "oops after rm -rf src:     $(ms "$OOPS") ms"
git status --porcelain | grep -v README.md && echo "MISMATCH after restore" || echo "restore verified: git status clean"
du -sh "$OOPS_HOME" | awk '{print "store size: " $1}'
