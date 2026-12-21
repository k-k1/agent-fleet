#!/usr/bin/env bash
# Behaviour of workspace/go-licenses-check.sh over fixture modules.tsv files, and the checked-in
# allowlist against the licences the repository has found so far.
#
#   workspace/go-licenses-check-test.sh
#
# What matters: a licence that is not on the allowlist, GPL and AGPL, and a module with an unclassified
# licence all fail the check, each named with its module; an `Unknown` passes only for a module the
# allowlist names; and input that could make a check read nothing (an empty list, a missing file, a
# malformed allowlist) is an error, never a pass.
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$HERE/go-licenses-check.sh"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
fail=0
ok() { echo "ok  $1"; }
ng() { echo "NG  $1"; fail=1; }
check() { if [ "$2" = "$3" ]; then ok "$1"; else ng "$1: got [$2], want [$3]"; fi; }

# tsv <file> <module>\t<version>\t<licence>...: a modules.tsv with the collector's header lines.
tsv() {
  local f="$1"; shift
  {
    printf '# Go modules linked into this binary and the licences they ship under.\n'
    printf 'module\tversion\tlicence\tcopyright\ttext\tnotice\n'
    local r
    for r in "$@"; do printf '%s\t-\t-\t-\n' "$r"; done
  } >"$f"
}
# run <allowlist> <tsv>...: prints "<exit code>"; the output is kept in $T/out.
run() { "$SCRIPT" "$@" >"$T/out" 2>&1; echo "$?"; }

cat >"$T/allow" <<'EOF'
# a comment, and a blank line below

allow MIT
allow Apache-2.0   # trailing comment
allow MPL-2.0
unknown example.com/hand/checked   # established by hand
EOF

tsv "$T/good.tsv" $'example.com/a\tv1.0.0\tMIT' $'example.com/b\tv2.0.0\tApache-2.0, MIT' $'example.com/hand/checked\tv0.1.0\tUnknown' \
  $'example.com/c\tv1.2.3\tMPL-2.0'
check "every licence allowed, and a hand-checked Unknown: exit 0" "$(run "$T/allow" "$T/good.tsv")" 0
grep -q '4 modules checked' "$T/out" && ok "the number of rows is reported" || ng "rows not reported: $(cat "$T/out")"

tsv "$T/lgpl.tsv" $'example.com/a\tv1.0.0\tMIT' $'example.com/lib\tv3.1.0\tLGPL-2.1'
check "an id that is not allowed (LGPL) fails" "$(run "$T/allow" "$T/lgpl.tsv")" 1
grep -q 'example.com/lib v3.1.0: LGPL-2.1' "$T/out" && ok "the module, version and id are named" || ng "violation not named: $(cat "$T/out")"

tsv "$T/mixed.tsv" $'example.com/dual\tv1.0.0\tMIT, EPL-2.0'
check "one disallowed id among allowed ones fails" "$(run "$T/allow" "$T/mixed.tsv")" 1

tsv "$T/gpl.tsv" $'example.com/g\tv1.0.0\tGPL-3.0' $'example.com/ag\tv1.0.0\tAGPL-3.0' $'example.com/g2\tv1.0.0\tGPL-2.0-only'
check "GPL and AGPL fail" "$(run "$T/allow" "$T/gpl.tsv")" 1
check "each GPL row is reported as forbidden" "$(grep -c '^FORBIDDEN' "$T/out")" 3

# Even a line that allows it does not.
printf 'allow MIT\nallow GPL-3.0\n' >"$T/allow-gpl"
check "an allowlist that allows GPL is refused" "$(run "$T/allow-gpl" "$T/good.tsv")" 2
printf 'allow MIT\nallow agpl-3.0\n' >"$T/allow-agpl"
check "an allowlist that allows AGPL (any case) is refused" "$(run "$T/allow-agpl" "$T/good.tsv")" 2
printf 'allow MIT\nallow Unknown\n' >"$T/allow-unk"
check "'allow Unknown' is refused" "$(run "$T/allow-unk" "$T/good.tsv")" 2

tsv "$T/unk.tsv" $'example.com/mystery\tv1.0.0\tUnknown'
check "an Unknown module the allowlist does not name fails" "$(run "$T/allow" "$T/unk.tsv")" 1
grep -q '^UNKNOWN' "$T/out" && ok "it is reported as unknown" || ng "not reported as unknown: $(cat "$T/out")"
tsv "$T/unk2.tsv" $'example.com/hand/checked\tv9.9.9\tMIT, Unknown' $'example.com/other\tv1.0.0\tMIT, Unknown'
check "the hand-checked module passes, another module beside it does not" "$(run "$T/allow" "$T/unk2.tsv")" 1
check "only the other module is reported" "$(grep -c 'example.com/other' "$T/out")" 1
check "and not the hand-checked one" "$(grep -c 'hand/checked' "$T/out")" 0

# One bad file among good ones fails the run, and every file is read.
check "a bad file among good ones fails" "$(run "$T/allow" "$T/good.tsv" "$T/lgpl.tsv" "$T/good.tsv")" 1
check "both good files are still read" "$(grep -c '4 modules checked' "$T/out")" 2

# A last row with no newline is still a row: read fails on it, and a check that dropped it would pass
# a licence it never looked at.
tsv "$T/nonl.tsv" $'example.com/a\tv1\tMIT'; printf 'example.com/evil\tv1\tGPL-3.0\t-\t-\t-' >>"$T/nonl.tsv"
check "a last row without a newline is checked" "$(run "$T/allow" "$T/nonl.tsv")" 1
grep -q 'example.com/evil v1: GPL-3.0' "$T/out" && ok "and reported" || ng "last row not reported: $(cat "$T/out")"
tsv "$T/nonl2.tsv" $'example.com/a\tv1\tMIT'; printf 'example.com/b\tv1\tMIT\t-\t-\t-' >>"$T/nonl2.tsv"
check "and the count includes it when it is fine" "$(run "$T/allow" "$T/nonl2.tsv") $(grep -c '2 modules checked' "$T/out")" "0 1"

# Input that would make a check read nothing.
tsv "$T/empty.tsv"
check "a modules.tsv without rows is an error" "$(run "$T/allow" "$T/empty.tsv")" 2
check "a missing modules.tsv is an error" "$(run "$T/allow" "$T/none.tsv")" 2
check "a missing allowlist is an error" "$(run "$T/none" "$T/good.tsv")" 2
: >"$T/allow-empty"
check "an allowlist that allows nothing is an error" "$(run "$T/allow-empty" "$T/good.tsv")" 2
printf 'allow MIT\nforbid GPL-3.0\n' >"$T/allow-bad"
check "an unknown directive is an error" "$(run "$T/allow-bad" "$T/good.tsv")" 2
printf 'allow MIT extra\n' >"$T/allow-bad2"
check "a line with a third word is an error" "$(run "$T/allow-bad2" "$T/good.tsv")" 2
printf 'allow\n' >"$T/allow-bad3"
check "a directive without a value is an error" "$(run "$T/allow-bad3" "$T/good.tsv")" 2
printf '# header\nmodule\tversion\tlicence\nexample.com/x\tv1\n' >"$T/short.tsv"
check "a row without a licence column is an error" "$(run "$T/allow" "$T/short.tsv")" 2
check "no arguments is a usage error" "$("$SCRIPT" >/dev/null 2>&1; echo "$?")" 2

# The checked-in allowlist: what is allowed and what is not.
LIST="$HERE/go-licenses-allowlist.txt"
tsv "$T/shipped.tsv" $'example.com/a\tv1\tMIT' $'example.com/b\tv1\tBSD-2-Clause' $'example.com/c\tv1\tBSD-3-Clause' \
  $'example.com/d\tv1\tApache-2.0' $'example.com/e\tv1\tBSD-0-Clause' $'example.com/f\tv1\tMPL-2.0' $'example.com/g\tv1\tMIT, OFL-1.1' \
  $'github.com/in-toto/in-toto-golang\tv0.11.0\tUnknown' $'modernc.org/memory\tv1.11.0\tBSD-3-Clause, Unknown'
check "the checked-in allowlist accepts what the repository ships" "$(run "$LIST" "$T/shipped.tsv")" 0
for id in GPL-3.0 AGPL-3.0 LGPL-2.1 LGPL-3.0 EPL-2.0 CC-BY-SA-4.0 SSPL-1.0 Unlicense; do
  tsv "$T/id.tsv" "example.com/x"$'\t'"v1"$'\t'"$id"
  check "the checked-in allowlist rejects $id" "$(run "$LIST" "$T/id.tsv")" 1
done
tsv "$T/newunk.tsv" $'example.com/new\tv1\tUnknown'
check "the checked-in allowlist rejects an Unknown module it does not name" "$(run "$LIST" "$T/newunk.tsv")" 1

[ "$fail" = 0 ] || { echo "go-licenses-check-test: FAILED"; exit 1; }
echo "go-licenses-check-test: ok"
