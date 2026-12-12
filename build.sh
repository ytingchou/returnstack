#!/usr/bin/env bash
# Cross-compile ReturnStack.exe for Windows 11 x86-64 from Linux/macOS.
set -euo pipefail
cd "$(dirname "$0")"
export GOOS=windows GOARCH=amd64 CGO_ENABLED=0
go vet ./...
mkdir -p dist
go build -trimpath -ldflags="-H windowsgui -s -w" -o dist/ReturnStack.exe .
file dist/ReturnStack.exe || true
sha256sum dist/ReturnStack.exe || shasum -a 256 dist/ReturnStack.exe
