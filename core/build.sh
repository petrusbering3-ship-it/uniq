#!/usr/bin/env bash
# Builds uniq-core and fakellama for Windows (the management laptop) and Linux (the nodes).
# Output: dist/   Run from anywhere: ./core/build.sh
set -euo pipefail
cd "$(dirname "$0")"
OUT=../dist
mkdir -p "$OUT"
VER=$(sed -n 's/^var version = "\(.*\)"/\1/p' cmd/uniq-core/main.go)
for target in windows/amd64 linux/amd64 linux/arm64; do
  os=${target%/*}; arch=${target#*/}; ext=""; [ "$os" = windows ] && ext=.exe
  for cmd in uniq-core fakellama; do
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w" -o "$OUT/$cmd-$os-$arch$ext" "./cmd/$cmd"
  done
done
cp ../uniq-standalone.html "$OUT/" 2>/dev/null || true
ls -la "$OUT"
echo "uniq-core $VER built into dist/"
