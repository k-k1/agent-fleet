#!/usr/bin/env bash
# Behaviour of workspace/go-licenses-notices.sh over fixture collected directories.
#
#   workspace/go-licenses-notices-test.sh
#
# What matters: every module of every platform's directory is listed once under its path and
# version, each text is in the output once and whole however many modules and platforms share it,
# a text that does not end in a newline cannot run into the next heading, and anything missing
# (a text a row names, a row-less modules.tsv) fails without leaving a partial output.
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$HERE/go-licenses-notices.sh"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
fail=0
ok() { echo "ok  $1"; }
ng() { echo "NG  $1"; fail=1; }
check() { if [ "$2" = "$3" ]; then ok "$1"; else ng "$1: got [$2], want [$3]"; fi; }

# collected <dir> <rows...>: a collected directory; each row is tab-separated, text files as "name=content".
mkcollected() {
  local d="$1"; shift
  mkdir -p "$d/texts"
  printf '# header\nmodule\tversion\tlicence\tcopyright\ttext\tnotice\n' >"$d/modules.tsv"
  local r
  for r in "$@"; do printf '%b\n' "$r" >>"$d/modules.tsv"; done
}
BSD=$'Redistribution and use in source and binary forms.\nBSD body\n'

mkcollected "$T/linux" \
  'golang.org/x/sys\tv0.51.0\tBSD-3-Clause\tCopyright 2009 The Go Authors.\tBSD-3-Clause-aaaaaaaaaaaa.txt\t-' \
  'github.com/gorilla/websocket\tv1.5.4\tBSD-2-Clause\tCopyright (c) 2013 The Gorilla WebSocket Authors.\tBSD-2-Clause-bbbbbbbbbbbb.txt\tNOTICE-cccccccccccc.txt'
printf '%s' "$BSD" >"$T/linux/texts/BSD-3-Clause-aaaaaaaaaaaa.txt"
printf 'two clause, no final newline' >"$T/linux/texts/BSD-2-Clause-bbbbbbbbbbbb.txt"
printf 'a NOTICE\n' >"$T/linux/texts/NOTICE-cccccccccccc.txt"
mkcollected "$T/windows" \
  'golang.org/x/sys\tv0.51.0\tBSD-3-Clause\tCopyright 2009 The Go Authors.\tBSD-3-Clause-aaaaaaaaaaaa.txt\t-' \
  'golang.org/x/text\tv0.44.0\tBSD-3-Clause\tCopyright 2009 The Go Authors.\tBSD-3-Clause-aaaaaaaaaaaa.txt\t-' \
  'github.com/example/winonly\tv1.0.0\tMIT\t-\tMIT-dddddddddddd.txt\t-'
printf '%s' "$BSD" >"$T/windows/texts/BSD-3-Clause-aaaaaaaaaaaa.txt"
printf 'MIT body\n' >"$T/windows/texts/MIT-dddddddddddd.txt"

"$SCRIPT" "$T/out.txt" "af-ssh-helper 1.2.3" "$T/linux" "$T/windows" 2>"$T/err"
check "the merge succeeds" "$?" 0
check "the title is the first line" "$(sed -n 1p "$T/out.txt")" "af-ssh-helper 1.2.3"
check "four distinct modules are counted" "$(grep -c '^== Modules (4)' "$T/out.txt")" 1
check "a module of both platforms is listed once" "$(grep -c '^golang.org/x/sys v0.51.0$' "$T/out.txt")" 1
check "a module of one platform only is listed" "$(grep -c '^github.com/example/winonly v1.0.0$' "$T/out.txt")" 1
check "the copyright notice is shown" "$(grep -c 'copyright: Copyright (c) 2013 The Gorilla WebSocket Authors.' "$T/out.txt")" 1
check "a text shared by three modules is in the output once" "$(grep -c '^BSD body$' "$T/out.txt")" 1
check "it names every module that uses it" "$(grep -c '^Used by: golang.org/x/sys v0.51.0, golang.org/x/text v0.44.0$' "$T/out.txt")" 1
check "the NOTICE text is included" "$(grep -c '^a NOTICE$' "$T/out.txt")" 1
check "four texts in all" "$(grep -c '^== Texts (4)' "$T/out.txt")" 1
check "a text without a final newline does not run into the next heading" \
  "$(grep -c '^two clause, no final newline$' "$T/out.txt")" 1
check "the output is world-readable" "$(stat -c %a "$T/out.txt")" 644
# Whole: the text as stored is a contiguous run of the output.
python3 -I -c "
import sys
o=open('$T/out.txt').read()
assert 'Redistribution and use in source and binary forms.\nBSD body\n' in o
" && ok "a text is reproduced whole" || ng "a text was altered"
"$SCRIPT" "$T/out2.txt" "af-ssh-helper 1.2.3" "$T/windows" "$T/linux" 2>/dev/null
check "the order of the directories does not change the output" "$(cmp -s "$T/out.txt" "$T/out2.txt"; echo $?)" 0

# One module, different findings per platform: every licence id and notice is shown, none twice.
mkcollected "$T/p1" 'example.com/dual\tv1\tMIT\tCopyright 2020 A\tMIT-dddddddddddd.txt\t-'
mkcollected "$T/p2" 'example.com/dual\tv1\tMIT, Apache-2.0\tCopyright 2020 A | Copyright 2021 B\tMIT-dddddddddddd.txt Apache-2.0-ffffffffffff.txt\t-'
printf 'MIT body\n' >"$T/p1/texts/MIT-dddddddddddd.txt"; cp "$T/p1/texts/MIT-dddddddddddd.txt" "$T/p2/texts/"
printf 'Apache body\n' >"$T/p2/texts/Apache-2.0-ffffffffffff.txt"
"$SCRIPT" "$T/o4.txt" t "$T/p1" "$T/p2" 2>/dev/null
check "a module's licence ids are merged across platforms" "$(grep -c '^  licence:   MIT, Apache-2.0$' "$T/o4.txt")" 1
check "and its copyright notices, each once" "$(grep -c '^  copyright: Copyright 2020 A | Copyright 2021 B$' "$T/o4.txt")" 1
"$SCRIPT" "$T/o4.txt" t "$T/p2" "$T/p1" 2>/dev/null
check "in either order" "$(grep -c '^  licence:   MIT, Apache-2.0$' "$T/o4.txt")" 1

# A last row without a newline is read, and a text name that leaves texts/ is refused.
mkcollected "$T/nonl"; printf 'example.com/last\tv1\tMIT\t-\tMIT-dddddddddddd.txt\t-' >>"$T/nonl/modules.tsv"
cp "$T/p1/texts/MIT-dddddddddddd.txt" "$T/nonl/texts/"
"$SCRIPT" "$T/o5.txt" t "$T/nonl" 2>/dev/null
check "a last row without a newline is listed" "$(grep -c '^example.com/last v1$' "$T/o5.txt")" 1
mkcollected "$T/escape" 'example.com/m\tv1\tMIT\t-\t../p1/texts/MIT-dddddddddddd.txt\t-'
"$SCRIPT" "$T/o6.txt" t "$T/escape" 2>"$T/err"
check "a text name with a slash is refused" "$?" 1
grep -q 'not a plain file name' "$T/err" && ok "and says why" || ng "no reason: $(cat "$T/err")"

# Failures leave no output behind.
rm -f "$T/o3.txt"
mkcollected "$T/missing" 'example.com/m\tv1\tMIT\t-\tMIT-eeeeeeeeeeee.txt\t-'
"$SCRIPT" "$T/o3.txt" t "$T/linux" "$T/missing" 2>"$T/err"
check "a named text that is absent fails" "$?" 1
grep -q 'names the text MIT-eeeeeeeeeeee.txt, which is not in' "$T/err" && ok "and is named" || ng "text not named: $(cat "$T/err")"
check "and no output file is left" "$(compgen -G "$T/o3*" | wc -l)" 0
mkcollected "$T/rowless"
"$SCRIPT" "$T/o3.txt" t "$T/rowless" 2>"$T/err"
check "a modules.tsv without rows fails" "$?" 1
grep -q 'has no module rows' "$T/err" && ok "and says why" || ng "no reason given: $(cat "$T/err")"
mkdir "$T/nodir"
"$SCRIPT" "$T/o3.txt" t "$T/nodir" 2>/dev/null
check "a directory without modules.tsv fails" "$?" 1
"$SCRIPT" "$T/o3.txt" t 2>/dev/null
check "too few arguments is a usage error" "$?" 2
check "no output was written by any failure" "$(compgen -G "$T/o3*" | wc -l)" 0

[ "$fail" = 0 ] || { echo "go-licenses-notices-test: FAILED"; exit 1; }
echo "go-licenses-notices-test: ok"
