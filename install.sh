#!/bin/sh
# Installs the latest oopsguard release for this machine.
#   curl -fsSL https://raw.githubusercontent.com/saiarung27/oops-guard/main/install.sh | sh
# Options (environment): OOPS_VERSION=v0.1.0  OOPS_INSTALL_DIR=/usr/local/bin
set -eu

REPO="saiarung27/oops-guard"
BASE="${OOPS_DOWNLOAD_BASE:-https://github.com/$REPO/releases}"

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$os" in
  linux|darwin|freebsd) ;;
  *) echo "oopsguard: unsupported OS '$os'. On Windows use install.ps1." >&2; exit 1 ;;
esac
arch=$(uname -m)
case "$arch" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) echo "oopsguard: unsupported CPU '$arch'. Build from source: go install github.com/$REPO/cmd/oops@latest" >&2; exit 1 ;;
esac

if [ -n "${OOPS_VERSION:-}" ]; then
  url="$BASE/download/$OOPS_VERSION"
else
  url="$BASE/latest/download"
fi
file="oopsguard_${os}_${arch}.tar.gz"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM
fetch() {
  if command -v curl >/dev/null 2>&1; then curl -fsSL "$1" -o "$2"
  else wget -qO "$2" "$1"; fi
}
echo "Downloading $file..."
if ! fetch "$url/$file" "$tmp/$file" || ! fetch "$url/checksums.txt" "$tmp/checksums.txt"; then
  echo "oopsguard: couldn't download $url/$file. Check OOPS_VERSION, or see $BASE for releases." >&2
  exit 1
fi

want=$(grep " $file\$" "$tmp/checksums.txt" | cut -d' ' -f1)
if command -v sha256sum >/dev/null 2>&1; then got=$(sha256sum "$tmp/$file" | cut -d' ' -f1)
else got=$(shasum -a 256 "$tmp/$file" | cut -d' ' -f1); fi
if [ -z "$want" ] || [ "$want" != "$got" ]; then
  echo "oopsguard: checksum mismatch for $file; not installing." >&2
  exit 1
fi
tar -xzf "$tmp/$file" -C "$tmp" oops

dir="${OOPS_INSTALL_DIR:-}"
if [ -z "$dir" ]; then
  if [ -w /usr/local/bin ]; then dir=/usr/local/bin; else dir="$HOME/.local/bin"; fi
fi
mkdir -p "$dir"
mv "$tmp/oops" "$dir/oops"
chmod 755 "$dir/oops"
echo "Installed $("$dir/oops" version) to $dir/oops"
case ":$PATH:" in
  *":$dir:"*) ;;
  *)
    case "${SHELL:-}" in
      */bash) rc="~/.bashrc" ;;
      */fish) rc="" ;;
      *) rc="~/.zshrc" ;;
    esac
    if [ -n "$rc" ]; then echo "Add $dir to your PATH, for example: echo 'export PATH=\"$dir:\$PATH\"' >> $rc"
    else echo "Add $dir to your PATH: fish_add_path $dir"; fi ;;
esac
echo "Next: oops install   (adds the hook to Claude Code, Codex, Cursor and Gemini CLI)"
