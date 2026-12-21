#!/usr/bin/env bash
# Behaviour of workspace/go-licenses-collect.sh against a stub go-licenses (answers a fixed report)
# and a stub `go` (answers `go list -deps` from a fixed table), over fixture module trees.
#
#   workspace/go-licenses-collect-test.sh
#
# What matters: one row per linked module under its real module path and version, with its own
# copyright notice; every licence and NOTICE file between a linked package and its module root
# shipped whole, identical files stored once, so no term on a notice line is ever lost;
# unidentified licences listed rather than dropped; any failing tool failing the collection.
set -u
# The caller's settings must not reach the script under test (a real go-licenses in GO_LICENSES
# would bypass the stub).
unset GO_LICENSES GO_LICENSES_IGNORE GO_LICENSES_MAIN_VERSION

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
# sort fails on demand. mv fails when its source matches one of the glob patterns in mvfail (one
# per line), so a test can fail any single move of the swap, or a move and the one undoing another.
# When the source matches a pattern in mvkill, mv sends SIGTERM to the collector and then moves:
# the signal lands while the move runs.
printf '#!/bin/sh\n[ ! -f "$STUB_DIR/sortfail" ] || exit 1\nexec %s "$@"\n' "$(command -v sort)" >"$T/bin/sort"
cat >"$T/bin/mv" <<STUB
#!/bin/sh
src=; dst=
for a; do src=\$dst; dst=\$a; done
if [ -f "\$STUB_DIR/mvfail" ]; then
  while IFS= read -r pat; do
    case "\$src" in \$pat) exit 1 ;; esac
  done <"\$STUB_DIR/mvfail"
fi
if [ -f "\$STUB_DIR/mvkill" ]; then
  while IFS= read -r pat; do
    case "\$src" in \$pat) kill -TERM "\$PPID" ;; esac
  done <"\$STUB_DIR/mvkill"
fi
exec $(command -v mv) "\$@"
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
cp "$M/a@v1.0.0/LICENSE" "$M/a@v1.0.0/COPYING"
printf '\nCopyright (c) 2023 \342\200\223 2025 Zed. All rights reserved.\n\n\n%s\n' "$mit_terms" >"$M/a2@v1.2.0/LICENSE"
printf 'MIT License\n\nCopyright (c) 2020 Bob\nAll rights reserved.\n\n%s\n' "$mit_terms" >"$M/b@v2.0.0/LICENSE"
printf 'package x\n// license.go is source, not a licence\n' >"$M/b@v2.0.0/inner/license.go"
deps "$M/a@v1.0.0" x/a v1.0.0 "$M/a@v1.0.0"
deps "$M/a2@v1.2.0" x/a2 v1.2.0 "$M/a2@v1.2.0"
deps "$M/b@v2.0.0/inner" x/b v2.0.0 "$M/b@v2.0.0"
lib x/a v1.0.0 MIT "$M/a@v1.0.0/COPYING"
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
# e: the same Apache text, unreported in this module, no NOTICE or holder.
mkdir -p "$M/e@v0.1.0"
cp "$M/d@v0.3.0/LICENSE" "$M/e@v0.1.0/LICENSE"
deps "$M/e@v0.1.0" x/e v0.1.0 "$M/e@v0.1.0"
# f: one file classified as two licences, with an unreported copy sorted before it.
mkdir -p "$M/f@v1.0.0"
printf 'Copyright 2022 Fay\n\nMIT or Apache-2.0, at your option.\n' >"$M/f@v1.0.0/LICENSE"
cp "$M/f@v1.0.0/LICENSE" "$M/f@v1.0.0/COPYING"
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
# c3, c4: the terms on the notice's own line stay in the text.
mkdir -p "$M/c3@v1.0.0" "$M/c4@v1.0.0"
printf 'Copyright 2024 Holder. Redistribution is permitted for any purpose.\n\nNO WARRANTY.\n' >"$M/c3@v1.0.0/LICENSE"
printf 'Copyright 2024 Holder. Redistribution is permitted for research only.\n\nNO WARRANTY.\n' >"$M/c4@v1.0.0/LICENSE"
deps "$M/c3@v1.0.0" x/c3 v1.0.0 "$M/c3@v1.0.0"
deps "$M/c4@v1.0.0" x/c4 v1.0.0 "$M/c4@v1.0.0"
lib x/c3 v1.0.0 Unknown Unknown
lib x/c4 v1.0.0 Unknown Unknown
# u1, u2: unclassified files with the terms after a dash on the notice line: kept whole.
mkdir -p "$M/u1@v1.0.0" "$M/u2@v1.0.0"
printf 'Copyright 2024 Holder \342\200\224 use is free for any purpose.\n\nNO WARRANTY.\n' >"$M/u1@v1.0.0/LICENSE"
printf 'Copyright 2024 Holder \342\200\224 use is free for research only.\n\nNO WARRANTY.\n' >"$M/u2@v1.0.0/LICENSE"
deps "$M/u1@v1.0.0" x/u1 v1.0.0 "$M/u1@v1.0.0"
deps "$M/u2@v1.0.0" x/u2 v1.0.0 "$M/u2@v1.0.0"
# c5, c6: recognised MIT texts whose notice lines carry terms of their own, after a dash or in
# parentheses: the notice line stays in each text, so the two differ.
mkdir -p "$M/c5@v1.0.0" "$M/c6@v1.0.0"
printf 'Copyright 2024 Holder \342\200\224 use is free for research only.\n\n%s\n' "$mit_terms" >"$M/c5@v1.0.0/LICENSE"
printf 'Copyright 2024 Holder (use is free solely in schools)\n\n%s\n' "$mit_terms" >"$M/c6@v1.0.0/LICENSE"
deps "$M/c5@v1.0.0" x/c5 v1.0.0 "$M/c5@v1.0.0"
deps "$M/c6@v1.0.0" x/c6 v1.0.0 "$M/c6@v1.0.0"
lib x/c5 v1.0.0 MIT "$M/c5@v1.0.0/LICENSE"
lib x/c6 v1.0.0 MIT "$M/c6@v1.0.0/LICENSE"
# k: two licences in two COPYING files; go-licenses named only one.
mkdir -p "$M/k@v1.0.0"
printf 'Copyright 2020 Kay\n\nApache terms.\n' >"$M/k@v1.0.0/COPYING-APACHE"
printf 'Copyright 2020 Kay\n\nMIT terms.\n' >"$M/k@v1.0.0/COPYING-MIT"
deps "$M/k@v1.0.0" x/k v1.0.0 "$M/k@v1.0.0"
lib x/k v1.0.0 Apache-2.0 "$M/k@v1.0.0/COPYING-APACHE"
# n: the licence is in the NOTICE file alone, and go-licenses recognised it.
mkdir -p "$M/n@v1.0.0"
printf 'Copyright 2019 Enn\n\n%s\n' "$mit_terms" >"$M/n@v1.0.0/NOTICE"
deps "$M/n@v1.0.0" x/n v1.0.0 "$M/n@v1.0.0"
lib x/n v1.0.0 MIT "$M/n@v1.0.0/NOTICE"
# p, p/child: a module root inside another (a local replacement); the file go-licenses chose in
# the child belongs to the child.
mkdir -p "$T/nest/child"
printf 'Copyright 2010 Parent\n\nMIT terms.\n' >"$T/nest/LICENSE"
printf 'Copyright 2011 Child\n\nBSD terms.\n' >"$T/nest/child/README"
deps "$T/nest" x/p v1.0.0 "$T/nest"
deps "$T/nest/child" x/p/child v1.0.0 "$T/nest/child"
lib x/p v1.0.0 MIT "$T/nest/LICENSE"
lib x/p/child v1.0.0 BSD-3-Clause "$T/nest/child/README"
# Our own module, and a standard-library package (no module): both left out.
mkdir -p "$T/own/sub"
deps "$T/own/sub" example.com/own/sub '' "$T/own"
printf '\n' >>"$T/deps"

out="$T/out"
mkdir -p "$out/texts"
echo stale >"$out/texts/stale.txt"
echo mine >"$out/notes.txt"
# Under a strict umask, which the result must not inherit.
(umask 077; GO_LICENSES_IGNORE="example.com/own other.org/x" GO_LICENSES_MAIN_VERSION=v9.9.9 \
  "$SCRIPT" "$out" ./cmd/tool >"$T/stdout" 2>"$T/stderr")
check "exit status" "$?" 0
row() { awk -F'\t' -v m="$1" -v c="$2" '$1 == m { print $c }' "$out/modules.tsv"; }
txt() { cat "$out/texts/$1"; }

check "header" "$(grep -c '^module	version	licence	copyright	text	notice$' "$out/modules.tsv")" 1
check "one row per module, by module path" "$(awk -F'\t' '!/^#/ && $1 != "module" { print $1 }' "$out/modules.tsv" | tr '\n' ' ')" \
  "x/a x/a2 x/b x/c x/c1 x/c2 x/c3 x/c4 x/c5 x/c6 x/d x/e x/f x/g x/h x/k x/l x/main x/n x/p x/p/child x/s x/u1 x/u2 "
check "own module ignored, flags passed" "$(grep -c -- '^--ignore$' "$T/args") $(grep -c '^example.com/own$' "$T/args")" "2 1"
check "package passed" "$(tail -1 "$T/args")" ./cmd/tool
check "stale result replaced" "$(test -e "$out/texts/stale.txt" && echo left || echo gone)" gone

check "a: notice" "$(row x/a 4)" "Copyright (c) 2019 Alice"
check "a: unreported LICENSE inherits COPYING's classification" "$(row x/a 3)" MIT
check "a: identical COPYING and LICENSE share one reference" "$(row x/a 5 | wc -w)" 1
check "a2: own notice, a year range, same line" "$(row x/a2 4)" "Copyright (c) 2023 – 2025 Zed. All rights reserved."
# Every text is a file shipped byte for byte.
check "a: text is the file, whole" "$(cmp -s "$out/texts/$(row x/a 5)" "$M/a@v1.0.0/LICENSE" && echo whole)" whole
if [ "$(row x/a 5)" != "$(row x/a2 5)" ]; then ok "a, a2: other holders, other texts"; else ng "a, a2 share a text"; fi
check "a: name is the full content hash" "$(row x/a 5)" "$(sha256sum <"$M/a@v1.0.0/LICENSE" | cut -c1-64).txt"
check "b: two-line notice" "$(row x/b 4)" "Copyright (c) 2020 Bob All rights reserved."
check "b: text whole" "$(cmp -s "$out/texts/$(row x/b 5)" "$M/b@v2.0.0/LICENSE" && echo whole)" whole
check "b: a source file named license.go is not a licence" "$(row x/b 5 | wc -w)" 1

check "c: every notice listed" "$(row x/c 4)" "Copyright (c) 2006 Carol | Copyright (c) 2011 Dave Ltd"
check "c: text whole" "$(cmp -s "$out/texts/$(row x/c 5)" "$M/c@v1.1.0/LICENSE" && echo whole)" whole
check "c1: a term under the notice stays in the text" "$(txt "$(row x/c1 5)" | grep -c '^Use is permitted for any purpose.$')" 1
check "c2: its own term stays in its own text" "$(txt "$(row x/c2 5)" | grep -c '^Use is permitted for research only.$')" 1
if [ "$(row x/c1 5)" != "$(row x/c2 5)" ]; then ok "c1, c2: different terms, different texts"; else ng "c1, c2 share a text"; fi
check "c1: the notice is still listed" "$(row x/c1 4)" "Copyright 2001 Cee"

check "d: classified root and unclassified sub-package licence" "$(row x/d 3)" "Apache-2.0, Unknown"
check "d: both texts shipped" "$(row x/d 5 | wc -w)" 2
check "d: the sub-package's own text" "$(for f in $(row x/d 5); do txt "$f"; done | grep -c 'short form')" 1
check "d: boilerplate is not a notice; the root NOTICE supplies it" "$(row x/d 4)" "Copyright 2021 Dee Authors"
check "d: NOTICE kept whole" "$(txt "$(row x/d 6)")" "$(cat "$M/d@v0.3.0/NOTICE")"
check "e: no notice anywhere" "$(row x/e 4) $(row x/e 6)" "- -"
check "e: unreported licence inherits classification across modules" "$(row x/e 3)" Apache-2.0
check "d, e: identical Apache text stored once" "$(row x/d 5 | tr ' ' '\n' | grep -c "^$(row x/e 5)$")" 1
check "e: Apache text kept whole" "$(txt "$(row x/e 5)")" "$(cat "$M/e@v0.1.0/LICENSE")"

check "f: two licences on one row" "$(row x/f 3)" "MIT, Apache-2.0"
check "f: the earlier copy inherits both ids and shares one reference" "$(row x/f 5 | wc -w)" 1
check "g: unclassified is Unknown" "$(row x/g 3)" Unknown
check "g: unrecognised licence at the module root, kept whole" "$(txt "$(row x/g 5)")" "$(cat "$M/g@v0.9.0/LICENSE.txt")"
check "g: notice from the found file" "$(row x/g 4)" "Copyright 2018 Gee University"
check "h: nothing found" "$(row x/h 3) $(row x/h 4) $(row x/h 5)" "Unknown - -"
check "s: packages of one module make one row" "$(row x/s 2) $(row x/s 3)" "v0.5.0 BSD-3-Clause"
check "l: the file go-licenses chose is kept" "$(row x/l 3) $(txt "$(row x/l 5)" | tail -1)" "ISC Permission to use is granted."
check "main: version from GO_LICENSES_MAIN_VERSION" "$(row x/main 2) $(row x/main 3)" "v9.9.9 MIT"
check "c3: a term on the notice line stays in the text" "$(txt "$(row x/c3 5)" | grep -c 'for any purpose')" 1
if [ "$(row x/c3 5)" != "$(row x/c4 5)" ]; then ok "c3, c4: different terms, different texts"; else ng "c3, c4 share a text"; fi
check "c3: the line is still listed" "$(row x/c3 4)" "Copyright 2024 Holder. Redistribution is permitted for any purpose."
check "u1, u2: unrecognised files stored whole" "$(cmp -s "$out/texts/$(row x/u1 5)" "$M/u1@v1.0.0/LICENSE" && cmp -s "$out/texts/$(row x/u2 5)" "$M/u2@v1.0.0/LICENSE" && echo whole)" whole
if [ "$(row x/u1 5)" != "$(row x/u2 5)" ]; then ok "u1, u2: different terms, different texts"; else ng "u1, u2 share a text"; fi
check "u1: the notice line listed" "$(row x/u1 4)" "Copyright 2024 Holder — use is free for any purpose."
check "c5: a clause after a dash stays in a recognised licence" "$(txt "$(row x/c5 5)" | grep -c 'research only')" 1
check "c6: a clause in parentheses stays in a recognised licence" "$(txt "$(row x/c6 5)" | grep -c 'solely in schools')" 1
if [ "$(row x/c5 5)" != "$(row x/c6 5)" ]; then ok "c5, c6: different terms, different texts"; else ng "c5, c6 share a text"; fi
check "c6: the notice line listed" "$(row x/c6 4)" "Copyright 2024 Holder (use is free solely in schools)"
check "k: both COPYING files" "$(row x/k 3) $(for f in $(row x/k 5); do txt "$f"; done | grep -c 'terms')" "Apache-2.0, Unknown 2"
check "n: a NOTICE that is the licence" "$(row x/n 3)" MIT
check "n: text and notice columns share one reference" "$(row x/n 6)" "$(row x/n 5)"
check "n: the shared reference contains the whole NOTICE" "$(cmp -s "$out/texts/$(row x/n 5)" "$M/n@v1.0.0/NOTICE" && echo whole)" whole
check "no duplicate stored contents" "$(sha256sum "$out"/texts/* | cut -c1-64 | sort | uniq -d)" ""
check "p/child: its file stays with it" "$(row x/p/child 3) $(txt "$(row x/p/child 5)" | tail -1)" "BSD-3-Clause BSD terms."
check "p: not given the child's file" "$(row x/p 3) $(row x/p 4)" "MIT Copyright 2010 Parent"

check "unknowns reported" "$(grep -c '^  x/c1 v1.0.0$\|^  x/d v0.3.0$\|^  x/g v0.9.0$\|^  x/h v0.0.1$\|^  x/k v1.0.0$' "$T/stderr")" 5
check "summary line" "$(grep -c '^go-licenses-collect: 24 modules, ' "$T/stderr")" 1
check "result readable by others" "$(stat -c %a "$out/texts") $(stat -c %a "$out/modules.tsv") $(find "$out/texts" -type f ! -perm -444 | wc -l)" "755 644 0"
check "a file of the user's own beside the result kept" "$(cat "$out/notes.txt")" mine
check "no staging left" "$(find "$out" -name '.go-licenses-stage.*' | wc -l)" 0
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
touch "$T/sortfail"
GO_LICENSES_IGNORE=example.com/own "$SCRIPT" "$T/out-sort" ./cmd/tool >/dev/null 2>&1
rc=$?; rm -f "$T/sortfail"
check "sort failure: exit 1" "$rc" 1
check "sort failure: no list left" "$(test -e "$T/out-sort/modules.tsv" && echo left || echo none)" none
touch "$T/cpfail"
GO_LICENSES_IGNORE=example.com/own "$SCRIPT" "$T/out-cp" ./cmd/tool >/dev/null 2>&1
rc=$?; rm -f "$T/cpfail"
check "cp failure while storing a text: exit 1" "$rc" 1
check "cp failure: no list left" "$(test -e "$T/out-cp/modules.tsv" && echo left || echo none)" none

# Any single move of the swap failing leaves the previous result as it was: setting aside the
# second of the pair (after the first was set aside), or publishing the second (after the first
# was published).
cp -R "$out" "$T/before"
swapfail() {  # swapfail <what> <mvfail|mvkill> <source pattern>...
  printf '%s\n' "${@:3}" >"$T/$2"
  GO_LICENSES_IGNORE=example.com/own GO_LICENSES_MAIN_VERSION=v9.9.9 "$SCRIPT" "$out" ./cmd/tool >/dev/null 2>"$T/err-mv"
  local rc=$?
  rm -f "$T/$2"
  check "$1: exit 1" "$rc" 1
  check "$1: previous result intact" "$(diff -r "$T/before" "$out" >/dev/null && echo intact)" intact
  check "$1: nothing left over" "$(find "$out" -name '.go-licenses-*' | wc -l)" 0
}
swapfail "setting the old texts aside fails" mvfail "$out/texts"
swapfail "publishing the new list fails" mvfail '*/.go-licenses-stage.??????/modules.tsv'
swapfail "SIGTERM while setting the old texts aside" mvkill "$out/texts"
swapfail "SIGTERM while publishing the new texts" mvkill '*/.go-licenses-stage.??????/texts'
swapfail "SIGTERM while publishing the new list" mvkill '*/.go-licenses-stage.??????/modules.tsv'
# The first run failing at the end leaves no list and no texts, not one without the other.
printf '%s\n' '*/.go-licenses-stage.??????/modules.tsv' >"$T/mvfail"
"$SCRIPT" "$T/out-mv1" ./cmd/tool >/dev/null 2>&1
rc=$?; rm -f "$T/mvfail"
check "first run, final move failure: exit 1, nothing left" "$rc $(ls -A "$T/out-mv1" | wc -l)" "1 0"
# Undoing failing as well: the set-aside list is kept, and the message says where.
printf '%s\n' "$out/texts" '*/.go-licenses-old.??????/modules.tsv' >"$T/mvfail"
GO_LICENSES_IGNORE=example.com/own GO_LICENSES_MAIN_VERSION=v9.9.9 "$SCRIPT" "$out" ./cmd/tool >/dev/null 2>"$T/err-undo"
rc=$?; rm -f "$T/mvfail"
kept="$(sed -n 's/.*previous result is kept in \(.*\)$/\1/p' "$T/err-undo")"
check "undo failure: exit 1, said where" "$rc $(test -n "$kept" && echo said)" "1 said"
check "undo failure: the set-aside list kept there" "$(cmp -s "$kept/modules.tsv" "$T/before/modules.tsv" && echo kept)" kept

# A new output directory is readable by others under a strict umask (its new parents too); an
# existing one keeps its mode.
(umask 077; "$SCRIPT" "$T/new/sub/out" ./cmd/tool >/dev/null 2>&1)
check "new output directories 0755" "$(stat -c %a "$T/new" "$T/new/sub" "$T/new/sub/out" | tr '\n' ' ')" "755 755 755 "
mkdir -m 750 "$T/own750"
(umask 077; "$SCRIPT" "$T/own750" ./cmd/tool >/dev/null 2>&1)
check "existing output directory keeps its mode" "$(stat -c %a "$T/own750")" 750

# An output path that is a file is refused and left alone.
echo precious >"$T/out-file"
"$SCRIPT" "$T/out-file" ./cmd/tool >/dev/null 2>"$T/err-file"
check "output is a file: exit 1" "$?" 1
check "output is a file: kept" "$(cat "$T/out-file") $(grep -c 'is not a directory' "$T/err-file")" "precious 1"

# go-licenses answering nothing at all is an error, not a list of Unknowns.
cp "$T/report" "$T/report.full"; : >"$T/report"
GO_LICENSES_IGNORE=example.com/own "$SCRIPT" "$T/out-norep" ./cmd/tool >/dev/null 2>"$T/err-norep"
check "empty report: exit 1" "$?" 1
check "empty report: said so" "$(grep -c 'go-licenses reported no packages' "$T/err-norep")" 1
cp "$T/report.full" "$T/report"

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
