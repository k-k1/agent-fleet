#!/usr/bin/env bash
# Behaviour of workspace/go-licenses-collect.sh against a stub go-licenses (answers a fixed report)
# and a stub `go` (answers `go list -f {{.Dir}}` from a table), over fixture licence files.
#
#   workspace/go-licenses-collect-test.sh
#
# What matters: one row per module with its own copyright notice, each licence text stored once,
# nothing of a licence file lost, unidentified licences listed rather than dropped, and a failing
# go-licenses failing the collection.
set -u

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$HERE/go-licenses-collect.sh"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
mkdir -p "$T/bin" "$T/mod"
fail=0
ok() { echo "ok  $1"; }
ng() { echo "NG  $1"; fail=1; }
check() { if [ "$2" = "$3" ]; then ok "$1"; else ng "$1: got [$2], want [$3]"; fi; }

# go-licenses: records its argv and prints $STUB_DIR/report.tsv (the rows the template would give);
# when $STUB_DIR/fail exists it then exits 1, as a run that broke half-way would.
cat >"$T/bin/go-licenses" <<'STUB'
#!/bin/sh
printf '%s\n' "$@" >"$STUB_DIR/args"
echo "W stub warning" >&2
cat "$STUB_DIR/report.tsv"
[ ! -f "$STUB_DIR/fail" ] || { echo "E stub failure" >&2; exit 1; }
STUB
# go: only `go list -f {{.Dir}} <pkg>`, answered from $STUB_DIR/dirs.tsv (pkg<TAB>dir).
cat >"$T/bin/go" <<'STUB'
#!/bin/sh
[ "$1 $2" = "list -f" ] || exit 2
awk -F'\t' -v p="$4" '$1 == p { print $2; found = 1 } END { exit !found }' "$STUB_DIR/dirs.tsv"
STUB
chmod +x "$T/bin/go-licenses" "$T/bin/go"
export STUB_DIR="$T" PATH="$T/bin:$PATH"
: >"$T/dirs.tsv"

M="$T/mod"
mit_terms='Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM.'

# Two MIT modules: same terms, different holders; one with a title and a two-line notice.
mkdir -p "$M/a@v1.0.0" "$M/a2@v1.2.0" "$M/b@v2.0.0"
printf 'Copyright (c) 2019 Alice\n\n%s\n' "$mit_terms" >"$M/a@v1.0.0/LICENSE"
printf '\nCopyright (c) 2023 Zed\n\n\n%s\n' "$mit_terms" >"$M/a2@v1.2.0/LICENSE"
printf 'MIT License\n\nCopyright (c) 2020 Bob\nAll rights reserved.\n\n%s\n' "$mit_terms" >"$M/b@v2.0.0/LICENSE"
# Notices interleaved with terms after the opening: kept in the text, listed in the row.
mkdir -p "$M/c@v1.1.0"
printf 'Copyright (c) 2006 Carol\n\nThe files below are under the MIT licence:\n  one.go\n  two.go\n\nCopyright (c) 2011 Dave Ltd\n\n%s\n' "$mit_terms" >"$M/c@v1.1.0/LICENSE"
# Apache-2.0 boilerplate only (no holder) plus a NOTICE carrying the holder.
mkdir -p "$M/d@v0.3.0"
cat >"$M/d@v0.3.0/LICENSE" <<'EOF'
                                 Apache License
   (c) You must retain, in the Source form of any Derivative Works
      copyright notice that is included in or attached to the work
   Copyright [yyyy] [name of copyright owner]
   COPYRIGHT HOLDERS AND CONTRIBUTORS "AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES
EOF
printf 'Dee project\nCopyright 2021 Dee Authors\n' >"$M/d@v0.3.0/NOTICE"
# Apache-2.0 without a NOTICE: no copyright at all.
mkdir -p "$M/e@v0.1.0"
cp "$M/d@v0.3.0/LICENSE" "$M/e@v0.1.0/LICENSE"
# A dual-licence file.
mkdir -p "$M/f@v1.0.0"
printf 'Copyright 2022 Fay\n\nMIT or Apache-2.0, at your option.\n' >"$M/f@v1.0.0/LICENSE"
# Unclassified: go-licenses reports no file; the licence sits at the module root, two levels up.
mkdir -p "$M/g@v0.9.0/go/v1"
printf 'Copyright 2018 Gee University\n\nLicensed under the Apache License, Version 2.0 (short form).\n' >"$M/g@v0.9.0/LICENSE.txt"
printf 'x/g/go/v1\t%s\n' "$M/g@v0.9.0/go/v1" >>"$T/dirs.tsv"
# Unclassified with nothing to find.
mkdir -p "$M/h@v0.0.1/pkg"
printf 'x/h/pkg\t%s\n' "$M/h@v0.0.1/pkg" >>"$T/dirs.tsv"
# The main module (no version) beside an outer go.mod: the walk stops at the go.mod.
mkdir -p "$T/src/sub/cmd"
: >"$T/src/sub/go.mod"
printf 'Copyright 1999 Outer\n\nMIT\n' >"$T/src/LICENSE"
printf 'x/main/cmd\t%s\n' "$T/src/sub/cmd" >>"$T/dirs.tsv"

{
  printf 'x/b\tv2.0.0\tMIT\t%s\n' "$M/b@v2.0.0/LICENSE"
  printf 'x/a\tv1.0.0\tMIT\t%s\n' "$M/a@v1.0.0/LICENSE"
  printf 'x/a2\tv1.2.0\tMIT\t%s\n' "$M/a2@v1.2.0/LICENSE"
  printf 'x/c\tv1.1.0\tMIT\t%s\n' "$M/c@v1.1.0/LICENSE"
  printf 'x/d\tv0.3.0\tApache-2.0\t%s\n' "$M/d@v0.3.0/LICENSE"
  printf 'x/e\tv0.1.0\tApache-2.0\t%s\n' "$M/e@v0.1.0/LICENSE"
  printf 'x/f\tv1.0.0\tMIT\t%s\n' "$M/f@v1.0.0/LICENSE"
  printf 'x/f\tv1.0.0\tApache-2.0\t%s\n' "$M/f@v1.0.0/LICENSE"
  printf 'x/g/go/v1\tv0.9.0\tUnknown\tUnknown\n'
  printf 'x/h/pkg\tv0.0.1\tUnknown\tUnknown\n'
  printf 'x/main/cmd\tUnknown\tUnknown\tUnknown\n'
} >"$T/report.tsv"

out="$T/out"
GO_LICENSES_IGNORE="example.com/own other.org/x" "$SCRIPT" "$out" ./cmd/tool >"$T/stdout" 2>"$T/stderr"
check "exit status" "$?" 0
row() { awk -F'\t' -v m="$1" -v c="$2" '$1 == m { print $c }' "$out/modules.tsv"; }

check "header" "$(grep -c '^module	version	licence	copyright	text	notice$' "$out/modules.tsv")" 1
check "one row per module" "$(grep -vc '^#\|^module	' "$out/modules.tsv")" 10
check "rows sorted" "$(awk -F'\t' '!/^#/ && $1 != "module" { print $1 }' "$out/modules.tsv" | tr '\n' ' ')" \
  "x/a x/a2 x/b x/c x/d x/e x/f x/g/go/v1 x/h/pkg x/main/cmd "
check "own packages ignored" "$(grep -c -- '^--ignore$' "$T/args") $(grep -c '^example.com/own$' "$T/args") $(grep -c '^other.org/x$' "$T/args")" "2 1 1"
check "package passed" "$(tail -1 "$T/args")" ./cmd/tool

check "a: notice" "$(row x/a 4)" "Copyright (c) 2019 Alice"
check "b: two-line notice" "$(row x/b 4)" "Copyright (c) 2020 Bob All rights reserved."
check "a, b: version" "$(row x/a 2) $(row x/b 2)" "v1.0.0 v2.0.0"
check "a2: own notice" "$(row x/a2 4)" "Copyright (c) 2023 Zed"
check "a, a2: same terms under other holders stored once" "$(row x/a2 5)" "$(row x/a 5)"
ta="$(row x/a 5)"; tb="$(row x/b 5)"
case "$ta" in MIT-????????????.txt) ok "text named by licence and hash" ;; *) ng "text name: $ta" ;; esac
check "a: text has no notice" "$(grep -c 'Alice' "$out/texts/$ta")" 0
check "a: text has the terms" "$(grep -c '^Permission is hereby granted' "$out/texts/$ta")" 1
check "b: title kept, notice moved" "$(head -1 "$out/texts/$tb") $(grep -c 'Bob\|All rights' "$out/texts/$tb")" "MIT License 0"
if [ "$ta" != "$tb" ]; then ok "a, b: a title makes a different text"; else ng "a, b: title lost"; fi

tc="$(row x/c 5)"
check "c: opening notice moved, later ones listed" "$(row x/c 4)" "Copyright (c) 2006 Carol | Copyright (c) 2011 Dave Ltd"
check "c: later notice kept in the text" "$(grep -c '^Copyright (c) 2011 Dave Ltd$' "$out/texts/$tc") $(grep -c Carol "$out/texts/$tc")" "1 0"
check "c: nothing else lost" "$(grep -c 'one.go\|two.go\|The files below' "$out/texts/$tc")" 3

check "d: boilerplate is not a notice; NOTICE supplies it" "$(row x/d 4)" "Copyright 2021 Dee Authors"
td="$(row x/d 6)"
case "$td" in NOTICE-????????????.txt) ok "d: NOTICE stored" ;; *) ng "d: notice column: $td" ;; esac
check "d: NOTICE kept whole" "$(cat "$out/texts/$td")" "$(cat "$M/d@v0.3.0/NOTICE")"
check "d: Apache text kept whole" "$(cat "$out/texts/$(row x/d 5)")" "$(cat "$M/d@v0.3.0/LICENSE")"
check "e: no notice anywhere" "$(row x/e 4) $(row x/e 6)" "- -"
check "d, e: identical Apache text stored once" "$(row x/d 5)" "$(row x/e 5)"

check "f: dual licence on one row" "$(row x/f 3)" "MIT, Apache-2.0"
case "$(row x/f 5)" in MIT+Apache-2.0-????????????.txt) ok "f: dual label" ;; *) ng "f: text name $(row x/f 5)" ;; esac

check "g: unclassified still Unknown" "$(row x/g/go/v1 3)" Unknown
check "g: licence found at the module root" "$(cat "$out/texts/$(row x/g/go/v1 5)")" "Licensed under the Apache License, Version 2.0 (short form)."
check "g: notice from the found file" "$(row x/g/go/v1 4)" "Copyright 2018 Gee University"
check "h: nothing found" "$(row x/h/pkg 3) $(row x/h/pkg 4) $(row x/h/pkg 5)" "Unknown - -"
check "main: walk stops at go.mod" "$(row x/main/cmd 5) $(row x/main/cmd 2)" "- -"
check "unknowns reported" "$(grep -c '^  x/g/go/v1 v0.9.0$\|^  x/h/pkg v0.0.1$\|^  x/main/cmd -$' "$T/stderr")" 3
check "summary line" "$(grep -c '^go-licenses-collect: 10 modules, ' "$T/stderr")" 1
check "go-licenses noise kept off a good run" "$(grep -c 'stub warning' "$T/stderr")" 0
check "nothing on stdout" "$(wc -c <"$T/stdout")" 0
check "texts: one per distinct text" "$(find "$out/texts" -type f | wc -l)" 7

# A second run into the same directory reproduces it.
cp "$out/modules.tsv" "$T/first.tsv"
"$SCRIPT" "$out" ./cmd/tool >/dev/null 2>&1
check "re-run: same rows" "$(cmp -s "$T/first.tsv" "$out/modules.tsv" && echo same)" same

# go-licenses failing fails the collection and shows its log, even when it printed rows first.
touch "$T/fail"
"$SCRIPT" "$T/out2" ./cmd/tool >/dev/null 2>"$T/stderr2"
check "go-licenses failure: exit 1" "$?" 1
check "go-licenses failure: log shown" "$(grep -c 'E stub failure' "$T/stderr2")" 1
rm "$T/fail"

# An empty report (wrong package, nothing linked) is an error, not an empty list.
: >"$T/report.tsv"
"$SCRIPT" "$T/out3" ./cmd/tool >/dev/null 2>"$T/stderr3"
check "empty report: exit 1" "$?" 1
check "empty report: said so" "$(grep -c 'reported no modules' "$T/stderr3")" 1

"$SCRIPT" "$T/out4" >/dev/null 2>&1
check "no package: usage" "$?" 2

[ "$fail" = 0 ] && echo "PASS go-licenses-collect" || { echo "FAIL go-licenses-collect"; exit 1; }
