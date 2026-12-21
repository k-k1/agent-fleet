#!/usr/bin/env bash
# The licence check over the modules.tsv files go-licenses-collect.sh writes (#6679). It fails when a
# linked Go module is under a licence the allowlist does not name, so a dependency bump or a new
# import cannot bring a licence into a shipped binary without somebody deciding on it.
#
#   go-licenses-check.sh <allowlist> <modules.tsv>...
#
# The allowlist (workspace/go-licenses-allowlist.txt) has two kinds of line, each with its reason
# after a `#`:
#
#   allow <licence id>      an id as go-licenses names it (the `licence` column), accepted as it is
#   unknown <module path>   a module whose licence go-licenses cannot classify, established by
#                           hand from the module's own files and its upstream
#
# Never accepted, even if a line asks for it: GPL and AGPL ids (the allowlist itself is refused),
# and `Unknown` as an id. A module with an unidentified licence file is `Unknown` in modules.tsv;
# it passes only through an `unknown` line naming its path, so "nobody has looked at it" and "looked
# at it and it is fine" never read the same. LGPL, EPL and every other id that is not on an `allow`
# line fail until somebody has decided on them.
#
# Exit: 0 every row passes, 1 a row does not (each is printed), 2 a usage or input error. An empty
# or unreadable modules.tsv, or an unknown allowlist line, is an error: a check that read nothing
# must not look like a pass.
set -euo pipefail

die() { echo "go-licenses-check: $*" >&2; exit 2; }
[ "$#" -ge 2 ] || { echo "usage: $0 <allowlist> <modules.tsv>..." >&2; exit 2; }
allowlist="$1"; shift
[ -f "$allowlist" ] || die "cannot read the allowlist $allowlist"

# GPL and AGPL, in any version and with any suffix (GPL-2.0, GPL-3.0-only, AGPL-3.0, ...).
forbidden() { case "$(printf '%s' "$1" | tr 'a-z' 'A-Z')" in GPL | GPL-* | AGPL | AGPL-*) return 0 ;; esac; return 1; }

declare -A allowed=() unknown_ok=()
n=0
while IFS= read -r line || [ -n "$line" ]; do
  n=$((n + 1))
  line="${line%%#*}"
  read -r kind value extra <<<"$line" || true
  [ -n "$kind" ] || continue
  [ -n "${value:-}" ] && [ -z "${extra:-}" ] || die "$allowlist:$n: expected '<allow|unknown> <value>'"
  case "$kind" in
    allow)
      [ "$value" != Unknown ] || die "$allowlist:$n: 'Unknown' cannot be allowed; name the module with an 'unknown' line"
      ! forbidden "$value" || die "$allowlist:$n: $value is forbidden and cannot be allowed"
      allowed[$value]=1 ;;
    unknown) unknown_ok[$value]=1 ;;
    *) die "$allowlist:$n: unknown directive '$kind'" ;;
  esac
done <"$allowlist"
[ "${#allowed[@]}" -gt 0 ] || die "$allowlist allows no licence at all"

bad=0
for tsv in "$@"; do
  [ -f "$tsv" ] || die "cannot read $tsv"
  rows=0
  # `|| [ -n "$module" ]` keeps a last row with no newline: read fails on it but has filled the variables.
  while IFS=$'\t' read -r module version licence _ || [ -n "$module" ]; do
    case "$module" in '' | '#'* | module) continue ;; esac
    [ -n "$licence" ] || die "$tsv: no licence column in the row of $module"
    rows=$((rows + 1))
    ids="${licence//, /$'\n'}"
    while IFS= read -r id; do
      if forbidden "$id"; then
        echo "FORBIDDEN  $tsv: $module $version: $id" >&2; bad=1
      elif [ "$id" = Unknown ]; then
        [ -n "${unknown_ok[$module]:-}" ] || { echo "UNKNOWN    $tsv: $module $version: no established licence; check its files and add an 'unknown' line, or an 'allow' line for the id it turns out to be" >&2; bad=1; }
      elif [ -z "${allowed[$id]:-}" ]; then
        echo "NOT ALLOWED $tsv: $module $version: $id" >&2; bad=1
      fi
    done <<<"$ids"
  done <"$tsv"
  [ "$rows" -gt 0 ] || die "$tsv has no module rows"
  echo "go-licenses-check: $tsv: $rows modules checked" >&2
done
if [ "$bad" -ne 0 ]; then
  echo "go-licenses-check: FAILED. Decide on each licence above (workspace/go-licenses-allowlist.txt) before shipping it." >&2
  exit 1
fi
echo "go-licenses-check: ok" >&2
