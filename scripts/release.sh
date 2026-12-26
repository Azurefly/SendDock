#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
export DEFAULT_SERVER="${DEFAULT_SERVER:-}"
test "$#" -eq 1
test ! -e "$1"
mkdir -p .build/swift-cache
(cd web && npm ci && npm run build)
go mod verify
go vet ./...
go test -race ./...
node --test web/src/model.test.js
xcrun swiftc -module-cache-path "$PWD/.build/swift-cache" scripts/macos/Icon.swift -o .build/drawicon
.build/drawicon .build/AppIcon.iconset
iconutil -c icns "$PWD/.build/AppIcon.iconset" -o "$PWD/.build/AppIcon.icns"
bash scripts/build.sh darwin-arm64 darwin-amd64 windows-amd64 windows-arm64 linux-amd64 linux-arm64
python3 scripts/package.py "$1"
(cd "$1" && shasum -a 256 -c SHA256SUMS)
