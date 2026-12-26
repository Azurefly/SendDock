#!/bin/bash
# Builds contain no secrets. DEFAULT_SERVER only pre-fills the public address.
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p .build/cross .build/swift-cache
DEFAULT_SERVER="${DEFAULT_SERVER:-}"
flags="-s -w -buildid="
if [ -n "$DEFAULT_SERVER" ]; then
  case "$DEFAULT_SERVER" in
    *[!a-zA-Z0-9:/._-]*) printf 'Unsafe URL\n' >&2; exit 1 ;;
    https://*) flags="$flags -X senddock/internal/client.DefaultServer=$DEFAULT_SERVER" ;;
    *) printf 'HTTPS URL required\n' >&2; exit 1 ;;
  esac
fi
for version in "$@"; do
  os="$(printf '%s' "$version"|cut -d- -f1)"
  arch="$(printf '%s' "$version"|cut -d- -f2)"
  case "$arch" in arm64|amd64) ;; *) exit 2 ;; esac
  cgo=0
  printf 'Building %s\n' "$version"
  if [ "$os" = darwin ]; then
    test "$(uname -s)" = Darwin
    cgo=1
    target="$arch"
    if [ "$arch" = amd64 ]; then target=x86_64; fi
    xcrun swiftc -parse-as-library -swift-version 5 -O -module-cache-path "$PWD/.build/swift-cache" -target "$target-apple-macos13.0" scripts/macos/SendDock.swift -o ".build/Desktop-$arch"
  fi
  CGO_ENABLED="$cgo" GOOS="$os" GOARCH="$arch" go build -p 4 -trimpath -ldflags "$flags" -o ".build/cross/$version" ./cmd/senddock
  if [ "$os" = windows ]; then
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -p 4 -trimpath -ldflags "$flags -H=windowsgui" -o ".build/cross/$version-gui" ./cmd/senddock
  fi
done
