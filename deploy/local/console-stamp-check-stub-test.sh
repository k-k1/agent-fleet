#!/usr/bin/env bash
# deploy/release/check-console-stamp.sh against hand-written version.json inputs. No Docker,
# no network; needs git and jq.
#
#   deploy/local/console-stamp-check-stub-test.sh
#
# Pinned: only this checkout's short commit passes. An empty, missing, different,
# full-length or newline-terminated sha, a raw NUL byte, no or blank input and non-JSON all
# fail, and an AF_BUILD_SHA in the environment does not change what is expected.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHECK="${CHECK:-$HERE/../release/check-console-stamp.sh}"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
fail() { echo "NG: $1"; cat "$WORK/out" 2>/dev/null; exit 1; }

HEAD_SHA="$(git -C "$HERE" rev-parse --short HEAD 2>/dev/null || true)"
if [ -z "$HEAD_SHA" ]; then
  echo "skip: not a git checkout, so there is no commit to compare"
  exit 0
fi
FULL_SHA="$(git -C "$HERE" rev-parse HEAD)"

run() { # $1 = stdin, then extra env as KEY=VAL
  local input="$1"; shift
  printf '%s' "$input" | env "$@" "$CHECK" "stub" > "$WORK/out" 2>&1
}
rejects() { # $1 = what, $2 = stdin, then extra env
  local what="$1"; shift
  ! run "$@" || fail "accepted $what"
  grep -q '^::error::Console stamp (stub): ' "$WORK/out" || fail "no error annotation for $what"
}

run "{\"time\":\"2026-01-01T00:00:00.000Z\",\"sha\":\"$HEAD_SHA\"}" || fail "rejected this checkout's commit"

rejects "an empty sha"        '{"time":"2026-01-01T00:00:00.000Z","sha":""}'
rejects "a missing sha"       '{"time":"2026-01-01T00:00:00.000Z"}'
rejects "another commit"      '{"sha":"0000000"}'
rejects "the full-length sha" "{\"sha\":\"$FULL_SHA\"}"
rejects "a sha with a trailing newline" "{\"sha\":\"$HEAD_SHA\\n\"}"
rejects "blank input"         '   '
rejects "empty input"         ''
rejects "non-JSON input"      'No such file or directory'
rejects "a wrong sha that AF_BUILD_SHA agrees with" '{"sha":"abc1234"}' AF_BUILD_SHA=abc1234

# A shell variable cannot hold a NUL byte, so this input is piped straight from printf.
! printf '{"sha":"%s\0%s"}' "${HEAD_SHA:0:3}" "${HEAD_SHA:3}" | "$CHECK" "stub" > "$WORK/out" 2>&1 \
  || fail "accepted a sha with a raw NUL byte in it"
grep -q '^::error::Console stamp (stub): ' "$WORK/out" || fail "no error annotation for a raw NUL byte"

echo "OK: the release gate accepts only the released commit in the Console stamp"
