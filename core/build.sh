#!/usr/bin/env bash
# Builds uniq-core and fakellama for Windows (the management laptop) and Linux (the nodes).
# Output: dist/   Run from anywhere: ./core/build.sh
set -euo pipefail
cd "$(dirname "$0")"
OUT=../dist
mkdir -p "$OUT"
VER=$(sed -n 's/^var Version = "\(.*\)"/\1/p' internal/cli/cli.go)
for target in windows/amd64 linux/amd64 linux/arm64; do
  os=${target%/*}; arch=${target#*/}; ext=""; [ "$os" = windows ] && ext=.exe
  for cmd in uniq-core fakellama; do
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w" -o "$OUT/$cmd-$os-$arch$ext" "./cmd/$cmd"
  done
done
# Uniq.exe: the Windows tray app with uniq-core inside (GUI program, no console window)
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -H windowsgui" -o "$OUT/uniq.exe" ./cmd/uniq
cp ../uniq-standalone.html "$OUT/" 2>/dev/null || true
ls -la "$OUT"
echo "uniq-core $VER built into dist/"
