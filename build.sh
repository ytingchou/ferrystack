#!/usr/bin/env bash
# Cross-compile FerryStack.exe for Windows 11 x86-64 from Linux/macOS.
set -euo pipefail
cd "$(dirname "$0")"
if ! command -v go >/dev/null 2>&1; then
  export PATH="$HOME/workspace/tools/go/bin:$PATH"
fi
export GOOS=windows GOARCH=amd64 CGO_ENABLED=0
go vet ./...
mkdir -p dist
go build -trimpath -ldflags="-H windowsgui -s -w" -o dist/FerryStack.exe .
file dist/FerryStack.exe || true
ls -lh dist/FerryStack.exe
sha256sum dist/FerryStack.exe || shasum -a 256 dist/FerryStack.exe
