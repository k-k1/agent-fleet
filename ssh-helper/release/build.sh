#!/bin/sh
# Builds af-ssh-helper for every platform into $DIST. Called by the release workflow.
# Needs: VERSION, PUBKEY (base64 raw ed25519 public key), UPDATE_URL, DIST.
set -eu
: "${VERSION:?}" "${PUBKEY:?}" "${UPDATE_URL:?}" "${DIST:?}"
mkdir -p "$DIST"
dist=$(cd "$DIST" && pwd)
cd "$(dirname "$0")/.."
for os in linux darwin windows; do
  for arch in amd64 arm64; do
    out="$dist/af-ssh-helper_${VERSION}_${os}_${arch}"
    if [ "$os" = windows ]; then out="$out.exe"; fi
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
      -ldflags "-s -w -X main.version=$VERSION -X main.releaseKey=$PUBKEY -X main.updateURL=$UPDATE_URL" \
      -o "$out" .
  done
done
ls -l "$dist"
