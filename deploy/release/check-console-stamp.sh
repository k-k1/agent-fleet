#!/usr/bin/env bash
# release-gate: assert that a BUILT Console carries the commit being released (#5830).
#
#   docker run --rm --entrypoint cat <cp image> /app/console/version.json \
#     | deploy/release/check-console-stamp.sh "compose CP image"
#   tar -xzOf <native tar.gz> <pkg>/console/version.json \
#     | deploy/release/check-console-stamp.sh "native package"
#
# Reads version.json on stdin; its `sha` must equal `git rev-parse --short HEAD` of this
# checkout, the value the release scripts hand the build as AF_BUILD_SHA. The expected value
# comes from git alone: an AF_BUILD_SHA in the environment would let a wrong stamp agree with
# itself. A lost build arg does not fail the build (vite stamps the time alone), so only the
# built file can show it. Anything that cannot be read or parsed fails.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LABEL="${1:?usage: check-console-stamp.sh <label> < version.json}"

fail() { echo "::error::Console stamp ($LABEL): $1"; exit 1; }

WANT="$(git -C "$HERE" rev-parse --short HEAD)" || fail "cannot read the commit of this checkout"
[ -n "$WANT" ] || fail "cannot read the commit of this checkout"

# stdin goes to jq byte for byte: a shell variable drops NUL bytes and trailing newlines, which
# turns a damaged stamp into a passing one.
IN="$(mktemp)"
trap 'rm -f "$IN"' EXIT
cat > "$IN"
[ -s "$IN" ] || fail "version.json is empty or was not read"
shown() { head -c 300 "$IN" | cat -v; }
SAME="$(jq -r --arg want "$WANT" '.sha == $want' "$IN")" || fail "version.json is not JSON: $(shown)"

# Anything but exactly one "true" fails, which also covers input jq reads as no document.
[ "$SAME" = true ] || fail "version.json sha is not '$WANT' (version.json: $(shown))"
echo "Console stamp ($LABEL): sha $WANT matches the release commit"
