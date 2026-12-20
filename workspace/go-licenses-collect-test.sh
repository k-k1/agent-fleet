#!/usr/bin/env bash
# Behaviour of workspace/go-licenses-collect.sh against a stub go-licenses (answers a fixed report)
# and a stub `go` (answers `go list -deps` from a fixed table), over fixture module trees.
#
#   workspace/go-licenses-collect-test.sh
#
# What matters: one row per linked module under its real module path and version, with its own
# copyright notice; every licence and NOTICE file between a linked package and its module root
# shipped; each licence text stored once and no licence term lost to the notice column;
# unidentified licences listed rather than dropped; any failing tool failing the collection.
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

# go-licenses: records its argv and prints $STUB_DIR/report (the rows its template would give);
# when $STUB_DIR/fail exists it then exits 1, as a run that broke half-way would.
cat >"$T/bin/go-licenses" <<'STUB'
#!/bin/sh
printf '%s\n' "$@" >"$STUB_DIR/args"
echo "W stub warning" >&2
cat "$STUB_DIR/report"
[ ! -f "$STUB_DIR/fail" ] || { echo "E stub failure" >&2; exit 1; }
STUB
# go: only `go list -deps -f <template> <pkg>...`, answered from $STUB_DIR/deps.
cat >"$T/bin/go" <<'STUB'
#!/bin/sh
[ "$1 $2 $3" = "list -deps -f" ] || { echo "unexpected: go $*" >&2; exit 2; }
[ ! -f "$STUB_DIR/listfail" ] || { echo "go: stub list failure" >&2; exit 1; }
cat "$STUB_DIR/deps"
STUB
# find fails on demand; cp fails on demand only when storing a text (its last argument is under
# texts/), so the test reaches the store step and not the final copy.
printf '#!/bin/sh\n[ ! -f "$STUB_DIR/findfail" ] || exit 1\nexec %s "$@"\n' "$(command -v find)" >"$T/bin/find"
cat >"$T/bin/cp" <<STUB
#!/bin/sh
for last in "\$@"; do :; done
case "\$last" in */texts/*) [ ! -f "\$STUB_DIR/cpfail" ] || exit 1 ;; esac
exec $(command -v cp) "\$@"
STUB
chmod +x "$T/bin/"*
export STUB_DIR="$T" PATH="$T/bin:$PATH"

M="$T/mod"
S=$'\x1f'
deps() { printf '%s\n' "$1$S$2$S$3$S$4" >>"$T/deps"; }   # deps <pkg dir> <module> <version> <module dir>
lib() { printf '%s\n' "$1$S$2$S$3$S$4" >>"$T/report"; }  # lib <name> <version> <licence> <path>
: >"$T/deps"; : >"$T/report"

mit_terms='Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM.'

# a, a2: the same MIT terms under different holders. b: a title and a two-line notice.
mkdir -p "$M/a@v1.0.0" "$M/a2@v1.2.0" "$M/b@v2.0.0/inner"
printf 'Copyright (c) 2019 Alice\n\n%s\n' "$mit_terms" >"$M/a@v1.0.0/LICENSE"
printf '\nCopyright (c) 2023 Zed\n\n\n%s\n' "$mit_terms" >"$M/a2@v1.2.0/LICENSE"
printf 'MIT License\n\nCopyright (c) 2020 Bob\nAll rights reserved.\n\n%s\n' "$mit_terms" >"$M/b@v2.0.0/LICENSE"
printf 'package x\n// license.go is source, not a licence\n' >"$M/b@v2.0.0/inner/license.go"
deps "$M/a@v1.0.0" x/a v1.0.0 "$M/a@v1.0.0"
deps "$M/a2@v1.2.0" x/a2 v1.2.0 "$M/a2@v1.2.0"
deps "$M/b@v2.0.0/inner" x/b v2.0.0 "$M/b@v2.0.0"
lib x/a v1.0.0 MIT "$M/a@v1.0.0/LICENSE"
lib x/a2 v1.2.0 MIT "$M/a2@v1.2.0/LICENSE"
lib x/b/inner v2.0.0 MIT "$M/b@v2.0.0/LICENSE"

# c: notices interleaved with terms after the opening. c1, c2: a term right under the notice,
# with no blank line between (it must stay in the text, so the two texts differ).
mkdir -p "$M/c@v1.1.0" "$M/c1@v1.0.0" "$M/c2@v1.0.0"
printf 'Copyright (c) 2006 Carol\n\nThe files below are under the MIT licence:\n  one.go\n  two.go\n\nCopyright (c) 2011 Dave Ltd\n\n%s\n' "$mit_terms" >"$M/c@v1.1.0/LICENSE"
printf 'Copyright 2001 Cee\nUse is permitted for any purpose.\n\nNO WARRANTY.\n' >"$M/c1@v1.0.0/LICENSE"
printf 'Copyright 2001 Cee\nUse is permitted for research only.\n\nNO WARRANTY.\n' >"$M/c2@v1.0.0/LICENSE"
deps "$M/c@v1.1.0" x/c v1.1.0 "$M/c@v1.1.0"
deps "$M/c1@v1.0.0" x/c1 v1.0.0 "$M/c1@v1.0.0"
deps "$M/c2@v1.0.0" x/c2 v1.0.0 "$M/c2@v1.0.0"
lib x/c v1.1.0 MIT "$M/c@v1.1.0/LICENSE"
lib x/c1 v1.0.0 Unknown Unknown
lib x/c2 v1.0.0 Unknown Unknown

# d: Apache boilerplate at the root with a root NOTICE; the linked sub-package has its own licence
# that go-licenses did not classify, and go-licenses named only the root file.
mkdir -p "$M/d@v0.3.0/sub"
cat >"$M/d@v0.3.0/LICENSE" <<'EOF'
                                 Apache License
   (c) You must retain, in the Source form of any Derivative Works
      copyright notice that is included in or attached to the work
   Copyright [yyyy] [name of copyright owner]
   COPYRIGHT HOLDERS AND CONTRIBUTORS "AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES
EOF
printf 'Dee project\nCopyright 2021 Dee Authors\n' >"$M/d@v0.3.0/NOTICE"
printf 'Licensed under the Apache License, Version 2.0 (short form).\n' >"$M/d@v0.3.0/sub/LICENSE"
deps "$M/d@v0.3.0/sub" x/d v0.3.0 "$M/d@v0.3.0"
lib x/d/sub v0.3.0 Apache-2.0 "$M/d@v0.3.0/LICENSE"
# e: the same Apache text, no NOTICE, no holder.
mkdir -p "$M/e@v0.1.0"
cp "$M/d@v0.3.0/LICENSE" "$M/e@v0.1.0/LICENSE"
deps "$M/e@v0.1.0" x/e v0.1.0 "$M/e@v0.1.0"
lib x/e v0.1.0 Apache-2.0 "$M/e@v0.1.0/LICENSE"
# f: one file classified as two licences.
mkdir -p "$M/f@v1.0.0"
printf 'Copyright 2022 Fay\n\nMIT or Apache-2.0, at your option.\n' >"$M/f@v1.0.0/LICENSE"
deps "$M/f@v1.0.0" x/f v1.0.0 "$M/f@v1.0.0"
lib x/f v1.0.0 MIT "$M/f@v1.0.0/LICENSE"
lib x/f v1.0.0 Apache-2.0 "$M/f@v1.0.0/LICENSE"
# g: go-licenses classified nothing; the licence sits at the module root, two levels up.
mkdir -p "$M/g@v0.9.0/go/v1"
printf 'Copyright 2018 Gee University\n\nLicensed under the Apache License, Version 2.0 (short form).\n' >"$M/g@v0.9.0/LICENSE.txt"
deps "$M/g@v0.9.0/go/v1" x/g v0.9.0 "$M/g@v0.9.0"
lib x/g/go/v1 v0.9.0 Unknown Unknown
# h: no licence anywhere.
mkdir -p "$M/h@v0.0.1/pkg"
deps "$M/h@v0.0.1/pkg" x/h v0.0.1 "$M/h@v0.0.1"
lib x/h/pkg v0.0.1 Unknown Unknown
# s: two linked packages of one module, licence at the root (golang.org/x/sys and its unix).
mkdir -p "$M/s@v0.5.0/unix" "$M/s@v0.5.0/cpu"
printf 'Copyright 2009 The Go Authors.\n\nRedistribution is permitted.\n' >"$M/s@v0.5.0/LICENSE"
deps "$M/s@v0.5.0/unix" x/s v0.5.0 "$M/s@v0.5.0"
deps "$M/s@v0.5.0/cpu" x/s v0.5.0 "$M/s@v0.5.0"
lib x/s/unix v0.5.0 BSD-3-Clause "$M/s@v0.5.0/LICENSE"
lib x/s/cpu v0.5.0 BSD-3-Clause "$M/s@v0.5.0/LICENSE"
# l: go-licenses settled on a file the name patterns do not catch.
mkdir -p "$M/l@v1.0.0"
printf 'Copyright 2015 Elle\n\nPermission to use is granted.\n' >"$M/l@v1.0.0/LEGAL"
deps "$M/l@v1.0.0" x/l v1.0.0 "$M/l@v1.0.0"
lib x/l v1.0.0 ISC "$M/l@v1.0.0/LEGAL"
# The main module of a source build: no version of its own; its licence at its root.
mkdir -p "$T/src/cmd/tool"
printf 'Copyright 2024 Main\n\nPermission is granted.\n' >"$T/src/LICENSE"
deps "$T/src/cmd/tool" x/main '' "$T/src"
lib x/main Unknown MIT "$T/src/LICENSE"
# Our own module, and a standard-library package (no module): both left out.
mkdir -p "$T/own/sub"
deps "$T/own/sub" example.com/own/sub '' "$T/own"
printf '\n' >>"$T/deps"

out="$T/out"
mkdir -p "$out/texts"
echo stale >"$out/texts/stale.txt"
GO_LICENSES_IGNORE="example.com/own other.org/x" GO_LICENSES_MAIN_VERSION=v9.9.9 \
  "$SCRIPT" "$out" ./cmd/tool >"$T/stdout" 2>"$T/stderr"
check "exit status" "$?" 0
row() { awk -F'\t' -v m="$1" -v c="$2" '$1 == m { print $c }' "$out/modules.tsv"; }
txt() { cat "$out/texts/$1"; }

check "header" "$(grep -c '^module	version	licence	copyright	text	notice$' "$out/modules.tsv")" 1
check "one row per module, by module path" "$(awk -F'\t' '!/^#/ && $1 != "module" { print $1 }' "$out/modules.tsv" | tr '\n' ' ')" \
  "x/a x/a2 x/b x/c x/c1 x/c2 x/d x/e x/f x/g x/h x/l x/main x/s "
check "own module ignored, flags passed" "$(grep -c -- '^--ignore$' "$T/args") $(grep -c '^example.com/own$' "$T/args")" "2 1"
check "package passed" "$(tail -1 "$T/args")" ./cmd/tool
check "stale result replaced" "$(test -e "$out/texts/stale.txt" && echo left || echo gone)" gone

check "a: notice" "$(row x/a 4)" "Copyright (c) 2019 Alice"
check "a2: own notice" "$(row x/a2 4)" "Copyright (c) 2023 Zed"
check "a, a2: same terms under other holders stored once" "$(row x/a2 5)" "$(row x/a 5)"
case "$(row x/a 5)" in MIT-????????????.txt) ok "text named by licence and hash" ;; *) ng "text name: $(row x/a 5)" ;; esac
check "a: text has the terms, not the notice" "$(txt "$(row x/a 5)" | grep -c 'Alice\|^Permission is hereby granted')" 1
check "b: two-line notice" "$(row x/b 4)" "Copyright (c) 2020 Bob All rights reserved."
check "b: title kept, notice moved" "$(txt "$(row x/b 5)" | head -1) $(txt "$(row x/b 5)" | grep -c 'Bob\|All rights')" "MIT License 0"
check "b: a source file named license.go is not a licence" "$(row x/b 5 | wc -w)" 1

check "c: opening notice moved, later ones listed" "$(row x/c 4)" "Copyright (c) 2006 Carol | Copyright (c) 2011 Dave Ltd"
check "c: later notice and terms kept" "$(txt "$(row x/c 5)" | grep -c '^Copyright (c) 2011 Dave Ltd$\|one.go\|two.go\|The files below') $(txt "$(row x/c 5)" | grep -c Carol)" "4 0"
check "c1: a term under the notice stays in the text" "$(txt "$(row x/c1 5)" | grep -c '^Use is permitted for any purpose.$')" 1
check "c2: its own term stays in its own text" "$(txt "$(row x/c2 5)" | grep -c '^Use is permitted for research only.$')" 1
if [ "$(row x/c1 5)" != "$(row x/c2 5)" ]; then ok "c1, c2: different terms, different texts"; else ng "c1, c2 share a text"; fi
check "c1: the notice is still listed" "$(row x/c1 4)" "Copyright 2001 Cee"

check "d: classified root and unclassified sub-package licence" "$(row x/d 3)" "Apache-2.0, Unknown"
check "d: both texts shipped" "$(row x/d 5 | wc -w)" 2
check "d: the sub-package's own text" "$(for f in $(row x/d 5); do txt "$f"; done | grep -c 'short form')" 1
check "d: boilerplate is not a notice; the root NOTICE supplies it" "$(row x/d 4)" "Copyright 2021 Dee Authors"
case "$(row x/d 6)" in NOTICE-????????????.txt) ok "d: root NOTICE shipped" ;; *) ng "d: notice column: $(row x/d 6)" ;; esac
check "d: NOTICE kept whole" "$(txt "$(row x/d 6)")" "$(cat "$M/d@v0.3.0/NOTICE")"
check "e: no notice anywhere" "$(row x/e 4) $(row x/e 6)" "- -"
check "d, e: identical Apache text stored once" "$(row x/d 5 | tr ' ' '\n' | grep -c "^$(row x/e 5)$")" 1
check "e: Apache text kept whole" "$(txt "$(row x/e 5)")" "$(cat "$M/e@v0.1.0/LICENSE")"

check "f: two licences on one row" "$(row x/f 3)" "MIT, Apache-2.0"
case "$(row x/f 5)" in MIT+Apache-2.0-????????????.txt) ok "f: dual label" ;; *) ng "f: text name $(row x/f 5)" ;; esac
check "g: unclassified is Unknown" "$(row x/g 3)" Unknown
check "g: licence found at the module root" "$(txt "$(row x/g 5)")" "Licensed under the Apache License, Version 2.0 (short form)."
check "g: notice from the found file" "$(row x/g 4)" "Copyright 2018 Gee University"
check "h: nothing found" "$(row x/h 3) $(row x/h 4) $(row x/h 5)" "Unknown - -"
check "s: packages of one module make one row" "$(row x/s 2) $(row x/s 3)" "v0.5.0 BSD-3-Clause"
check "l: the file go-licenses chose is kept" "$(row x/l 3) $(txt "$(row x/l 5)")" "ISC Permission to use is granted."
check "main: version from GO_LICENSES_MAIN_VERSION" "$(row x/main 2) $(row x/main 3)" "v9.9.9 MIT"

check "unknowns reported" "$(grep -c '^  x/c1 v1.0.0$\|^  x/d v0.3.0$\|^  x/g v0.9.0$\|^  x/h v0.0.1$' "$T/stderr")" 4
check "summary line" "$(grep -c '^go-licenses-collect: 14 modules, ' "$T/stderr")" 1
check "go-licenses noise kept off a good run" "$(grep -c 'stub warning' "$T/stderr")" 0
check "nothing on stdout" "$(wc -c <"$T/stdout")" 0
check "every referenced text exists" "$(awk -F'\t' '!/^#/ && $1 != "module" { n = split($5 " " $6, f, " "); for (i = 1; i <= n; i++) if (f[i] != "-") print f[i] }' "$out/modules.tsv" | sort -u | while read -r f; do [ -f "$out/texts/$f" ] || echo "missing $f"; done)" ""

# A second run into the same directory reproduces it.
cp "$out/modules.tsv" "$T/first.tsv"
GO_LICENSES_IGNORE=example.com/own GO_LICENSES_MAIN_VERSION=v9.9.9 "$SCRIPT" "$out" ./cmd/tool >/dev/null 2>&1
check "re-run: same rows" "$(cmp -s "$T/first.tsv" "$out/modules.tsv" && echo same)" same

# Every tool failure fails the collection, and leaves no list behind.
failing() {  # failing <name> <flag file> <expected stderr text>
  touch "$T/$2"
  GO_LICENSES_IGNORE=example.com/own "$SCRIPT" "$T/out-$2" ./cmd/tool >/dev/null 2>"$T/err-$2"
  local rc=$?
  rm -f "$T/$2"
  check "$1: exit 1" "$rc" 1
  check "$1: said why" "$(grep -c "$3" "$T/err-$2")" 1
  check "$1: no list left" "$(test -e "$T/out-$2/modules.tsv" && echo left || echo none)" none
}
failing "go-licenses failure (after printing rows)" fail 'E stub failure'
failing "go list failure" listfail 'stub list failure'
failing "find failure" findfail 'cannot list'
touch "$T/cpfail"
GO_LICENSES_IGNORE=example.com/own "$SCRIPT" "$T/out-cp" ./cmd/tool >/dev/null 2>&1
rc=$?; rm -f "$T/cpfail"
check "cp failure while storing a text: exit 1" "$rc" 1
check "cp failure: no list left" "$(test -e "$T/out-cp/modules.tsv" && echo left || echo none)" none

# Only our own module (or nothing) linked: an error, not an empty list.
printf '%s\n' "$T/own/sub${S}example.com/own${S}${S}$T/own" >"$T/deps"
GO_LICENSES_IGNORE=example.com/own "$SCRIPT" "$T/out-empty" ./cmd/tool >/dev/null 2>"$T/err-empty"
check "nothing third-party: exit 1" "$?" 1
check "nothing third-party: said so" "$(grep -c 'no third-party module' "$T/err-empty")" 1
# A module with no directory (not downloaded) is an error, not a silent gap.
printf '%s\n' "$T/x${S}x/nodir${S}v1.0.0${S}" >"$T/deps"
"$SCRIPT" "$T/out-nodir" ./cmd/tool >/dev/null 2>"$T/err-nodir"
check "module without a directory: exit 1" "$?" 1
check "module without a directory: said so" "$(grep -c 'no module directory for x/nodir' "$T/err-nodir")" 1

"$SCRIPT" "$T/out4" >/dev/null 2>&1
check "no package: usage" "$?" 2

if [ "$fail" = 0 ]; then echo "PASS go-licenses-collect"; else echo "FAIL go-licenses-collect"; exit 1; fi
