#!/bin/sh
# Builds the Windows binaries from Linux (Guido Cauli <guido.cauli@gmail.com>):
# needs gcc-mingw-w64-x86-64 for the GUI (Fyne uses cgo); the daemon is pure Go.
# Usage: packaging/build-windows.sh OUTDIR
set -e
out=${1:?usage: build-windows.sh OUTDIR}
mkdir -p "$out"
GOOS=windows GOARCH=amd64 go build -ldflags "-s -w" -o "$out/crosspointerd.exe" ./cmd/crosspointerd
CGO_ENABLED=1 CC=x86_64-w64-mingw32-gcc GOOS=windows GOARCH=amd64 \
	go build -ldflags "-s -w -H=windowsgui" -o "$out/crosspointer.exe" ./cmd/crosspointer
