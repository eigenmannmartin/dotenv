#!/bin/sh
# Build dotenv-tools from this directory:  build.sh <out> [goos] [goarch]
#
# Uses the box's Go when it is new enough. Otherwise, on Linux, a toolchain from go.dev
# unpacked to a temp dir and deleted again — so no box has to have Go installed.
set -eu

out="$1"
case "$out" in /*) ;; *) out="$PWD/$out" ;; esac # build() runs in $src
src="$(cd "$(dirname "$0")" && pwd)"
[ -n "${2:-}" ] && export GOOS="$2"
[ -n "${3:-}" ] && export GOARCH="$3"
export CGO_ENABLED=0 GOTOOLCHAIN=local
ver="${DOTENV_TOOLS_VERSION:-$(git -C "$src" rev-parse --short HEAD 2>/dev/null || echo src)}"

build() { (cd "$src" && "$1" build -trimpath -ldflags "-s -w -X main.version=$ver" -o "$out" .); }

if command -v go >/dev/null 2>&1 && build go 2>/dev/null; then
  exit 0
fi

[ "$(uname -s)" = Linux ] || { echo "build.sh: needs Go >= 1.21 on this machine" >&2; exit 1; }
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) echo "build.sh: no Go toolchain for $(uname -m)" >&2; exit 1 ;;
esac

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
gover="$(curl -fsSL --retry 3 'https://go.dev/VERSION?m=text' | head -n 1)"
[ -n "$gover" ] || { echo "build.sh: could not reach go.dev for a Go toolchain" >&2; exit 1; }
echo "==> dotenv-tools: no usable Go here — building with a throwaway $gover"
curl -fsSL --retry 3 "https://go.dev/dl/$gover.linux-$arch.tar.gz" | tar -xz -C "$tmp"
export GOCACHE="$tmp/cache" GOPATH="$tmp/gopath"
build "$tmp/go/bin/go"
