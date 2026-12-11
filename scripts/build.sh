#!/usr/bin/env bash
# Cross-compile static binaries for linux/darwin/windows x amd64/arm64 into dist/.
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION="${VERSION:-$(date +%Y.%m.%d)}"
mkdir -p dist
for os in linux darwin windows; do
  for arch in amd64 arm64; do
    out="dist/pgadmin-cli-${os}-${arch}"
    if [ "$os" = windows ]; then out="${out}.exe"; fi
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" -o "$out" .
    echo "built $out"
  done
done
(cd dist && sha256sum pgadmin-cli-* > SHA256SUMS 2>/dev/null || shasum -a 256 pgadmin-cli-* > SHA256SUMS)
