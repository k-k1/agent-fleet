#!/bin/sh
# Builds af-ssh-helper for every platform into $DIST. Called by the release workflow.
# Needs: VERSION, PUBKEY (base64 raw ed25519 public key), UPDATE_URL, DIST, and go-licenses (the
# version workspace/Dockerfile pins; GO_LICENSES names the binary if it is not on PATH) and bash.
#
# Next to the binaries it writes af-ssh-helper_<VERSION>_NOTICES.txt: the licences and notices of
# the Go modules linked into them, for every platform (#6679). The binaries are downloaded bare,
# so the notice BSD, MIT and Apache-2.0 ask to travel with a copy travels as a sibling release
# asset (publish.sh uploads everything named af-ssh-helper_*). A module under a licence the
# allowlist does not name stops the build, so a release cannot ship one nobody has decided on.
set -eu
: "${VERSION:?}" "${PUBKEY:?}" "${UPDATE_URL:?}" "${DIST:?}"
mkdir -p "$DIST"
dist=$(cd "$DIST" && pwd)
cd "$(dirname "$0")/.."
GO_LICENSES=${GO_LICENSES:-go-licenses}
command -v "$GO_LICENSES" >/dev/null || { echo "build.sh: $GO_LICENSES not found; the release ships the module notices" >&2; exit 1; }
export GO_LICENSES
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
workspace=$(cd ../workspace && pwd)
collected=
for os in linux darwin windows; do
  for arch in amd64 arm64; do
    out="$dist/af-ssh-helper_${VERSION}_${os}_${arch}"
    if [ "$os" = windows ]; then out="$out.exe"; fi
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
      -ldflags "-s -w -X main.version=$VERSION -X main.releaseKey=$PUBKEY -X main.updateURL=$UPDATE_URL" \
      -o "$out" .
    # The modules this platform's build links, with its GOOS / GOARCH (they pick the module graph).
    # Our own module is left out: its licence is the product's.
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch GO_LICENSES_IGNORE=github.com/k-k1/agent-fleet \
      bash "$workspace/go-licenses-collect.sh" "$work/$os-$arch" .
    collected="$collected $work/$os-$arch"
  done
done
# shellcheck disable=SC2046,SC2086 # the directories are mktemp paths without spaces
bash "$workspace/go-licenses-check.sh" "$workspace/go-licenses-allowlist.txt" $(for d in $collected; do echo "$d/modules.tsv"; done)
# shellcheck disable=SC2086
bash "$workspace/go-licenses-notices.sh" "$dist/af-ssh-helper_${VERSION}_NOTICES.txt" "af-ssh-helper $VERSION" $collected
ls -l "$dist"
