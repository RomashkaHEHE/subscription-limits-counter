#!/bin/sh
# Build agent binaries: scripts/build-agents.sh VERSION OUTDIR [targets...]
# Targets default to all that build without cgo. macOS builds with a tray icon
# need cgo and are made on a Mac (see .github/workflows/release.yml); without
# cgo the macOS agent works the same, just without the tray icon.
set -e
VER="$1"; OUT="$2"; shift 2
[ -n "$VER" ] && [ -n "$OUT" ] || { echo "usage: $0 VERSION OUTDIR [os/arch...]"; exit 2; }
TARGETS="${*:-windows/amd64 windows/arm64 linux/amd64 linux/arm64 darwin/amd64 darwin/arm64}"
mkdir -p "$OUT"
for t in $TARGETS; do
  os="${t%/*}"; arch="${t#*/}"
  name="slc-agent_${os}_${arch}"
  ld="-s -w -X slc/agent.Version=$VER"
  [ "$os" = windows ] && { name="$name.exe"; ld="$ld -H windowsgui"; }
  echo "build $name"
  CGO_ENABLED="${CGO_ENABLED:-0}" GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "$ld" -o "$OUT/$name" ./cmd/slc-agent
done
(cd "$OUT" && sha256sum slc-agent_* > checksums.txt 2>/dev/null || shasum -a 256 slc-agent_* > checksums.txt)
