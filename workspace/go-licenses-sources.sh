#!/usr/bin/env bash
# The licence check over this repository's own Go binaries (#6679): collects the modules each one
# links, for every platform it ships to, with the build's tags, and runs go-licenses-check.sh over
# the result. The CI job `go-licenses` runs it (make go-licenses).
#
#   workspace/go-licenses-sources.sh [<output directory>]
#
# Covered: af-cp as the CP image builds it (tag disable_grpc_modules) and as the native package
# builds it (no tag), workspace-agent, and af-ssh-helper for the six platforms of its release. They
# are the binaries the licence notices ship with (go-licenses-collect.sh); the CLIs the Workspace
# image builds from source are checked on the image itself (e2e.yml), because their module sets
# depend on the Dockerfile's version bumps.
#
# Env: GO_LICENSES, the go-licenses binary (default go-licenses on PATH); the version the images use
# is GO_LICENSES_VERSION in workspace/Dockerfile. An output directory that is given is kept (one
# directory per binary and platform, each with modules.tsv and texts/); without one a temporary
# directory is used and removed.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
export GO_LICENSES="${GO_LICENSES:-go-licenses}"
command -v "$GO_LICENSES" >/dev/null || { echo "go-licenses-sources: $GO_LICENSES not found (go install github.com/google/go-licenses/v2@v\$(sed -n 's/^ARG GO_LICENSES_VERSION=//p' workspace/Dockerfile))" >&2; exit 2; }

if [ "$#" -ge 1 ]; then
  out="$1"
  mkdir -p "$out"
else
  out="$(mktemp -d)"
  trap 'rm -rf "$out"' EXIT
fi

tsvs=()
# collect <name> <directory> <goos> <goarch> [<go build tags>]
collect() {
  local name="$1" dir="$2" goos="$3" goarch="$4" tags="${5:-}" flags="${GOFLAGS:-}"
  [ -z "$tags" ] || flags="${flags:+$flags }-tags=$tags"
  echo "== $name"
  # Our own modules are left out, as in the images: their licence is the product's.
  (cd "$ROOT/$dir" && CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" GOFLAGS="$flags" \
    GO_LICENSES_IGNORE=github.com/k-k1/agent-fleet "$HERE/go-licenses-collect.sh" "$out/$name" .)
  tsvs+=("$out/$name/modules.tsv")
}

for arch in amd64 arm64; do
  collect "af-cp-image-$arch" control-plane linux "$arch" disable_grpc_modules
  collect "af-cp-native-$arch" control-plane linux "$arch"
  collect "workspace-agent-$arch" workspace/agent linux "$arch"
done
for os in linux darwin windows; do
  for arch in amd64 arm64; do
    collect "af-ssh-helper-$os-$arch" ssh-helper "$os" "$arch"
  done
done

"$HERE/go-licenses-check.sh" "$HERE/go-licenses-allowlist.txt" "${tsvs[@]}"
