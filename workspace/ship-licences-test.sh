#!/usr/bin/env bash
# Pins ship-licences.sh (#6680): the licence files an archive carries are copied as they are, the
# build fails when there are none, and nothing else is taken.
#
#   workspace/ship-licences-test.sh
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$HERE/ship-licences.sh"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
fails=0
bad() { echo "NG  $1"; fails=$((fails + 1)); }
ok() { echo "ok  $1"; }

root="$T/doc"
run() { AF_LICENCE_ROOT="$root" "$SCRIPT" "$@" >"$T/out" 2>&1; }

# 1. Every name pattern is taken, in any case, byte for byte; mode 0644.
src="$T/a"; mkdir -p "$src/sub" "$src/bin"
for n in LICENSE LICENSE.txt License-MIT LICENCE COPYING COPYING.LESSER NOTICE notice.md COPYRIGHT PATENTS \
         THIRD_PARTY_LICENSES THIRD-PARTY UNLICENSE; do
  printf 'text of %s\n\0binary tail' "$n" >"$src/$n"
done
chmod 0666 "$src/LICENSE"
printf 'x' >"$src/README.md"; printf 'x' >"$src/CHANGELOG.md"; printf 'x' >"$src/sub/LICENSE"; printf 'x' >"$src/bin/tool"
ln -s LICENSE "$src/LICENSE-link"
if run tool-a "$src" LICENSE; then
  miss=""
  for n in LICENSE LICENSE.txt License-MIT LICENCE COPYING COPYING.LESSER NOTICE notice.md COPYRIGHT PATENTS \
           THIRD_PARTY_LICENSES THIRD-PARTY UNLICENSE; do
    cmp -s "$src/$n" "$root/tool-a/$n" || miss="$miss $n"
  done
  [ -z "$miss" ] && ok "every licence file is copied unchanged" || bad "not copied unchanged:$miss"
  extra=""
  for n in README.md CHANGELOG.md LICENSE-link tool sub; do [ -e "$root/tool-a/$n" ] && extra="$extra $n"; done
  [ -z "$extra" ] && ok "other files, subdirectories and symlinks are left" || bad "copied what it should not: $extra"
  [ "$(stat -c %a "$root/tool-a/LICENSE")" = 644 ] && ok "mode is 0644" || bad "mode is $(stat -c %a "$root/tool-a/LICENSE")"
else
  bad "a directory with licence files failed: $(cat "$T/out")"
fi

# 2. No licence file: fails, and creates nothing.
src="$T/b"; mkdir -p "$src/sub"; printf 'x' >"$src/README.md"; printf 'x' >"$src/sub/LICENSE"
if run tool-b "$src" LICENSE; then bad "a directory without a licence file passed"; else
  [ ! -e "$root/tool-b" ] && ok "no licence file: fails, creates nothing" || bad "created $root/tool-b on failure"
fi

# 3. Bad arguments and a missing directory fail.
run tool-c "$T/missing" LICENSE && bad "a missing directory passed" || ok "a missing directory fails"
run 'Bad Name' "$T/a" LICENSE && bad "an invalid tool name passed" || ok "an invalid tool name fails"
run '../x' "$T/a" LICENSE && bad "a path in the tool name passed" || ok "a path in the tool name fails"
run tool-d && bad "a missing argument passed" || ok "a missing argument fails"

# 3b. Only auxiliary notices present: the named primary file is missing, so it fails and creates
# nothing; naming the files that are there passes; a required name is exact (case matters).
src="$T/f"; mkdir -p "$src"; printf 'n' >"$src/NOTICE"; printf 'p' >"$src/PATENTS"
if run tool-f "$src" LICENSE; then bad "NOTICE and PATENTS alone satisfied a required LICENSE"; else
  [ ! -e "$root/tool-f" ] && ok "a missing primary licence fails even when notices exist" || bad "created $root/tool-f on failure"
fi
run tool-f "$src" NOTICE PATENTS && ok "named files that are present pass" || bad "present files failed: $(cat "$T/out")"
run tool-f2 "$src" notice && bad "a required name matched in another case" || ok "a required name is exact"
run tool-f3 "$src" NOTICE LICENSE && bad "one of two required files missing passed" || ok "every required file must be present"
run tool-f4 "$src" && bad "no required file named passed" || ok "naming no required file is a usage error"

# 3c. A trailing slash on the directory does not hide a file that is there.
run tool-g "$T/a/" LICENSE && ok "a trailing slash on the directory is fine" || bad "trailing slash failed: $(cat "$T/out")"
run tool-g2 "$T/a//" LICENSE && ok "several trailing slashes are fine" || bad "trailing slashes failed: $(cat "$T/out")"

# 4. A second run for the same tool adds to its directory (a tool with two sources).
src="$T/e"; mkdir -p "$src"; printf 'one' >"$src/NOTICE"
run tool-e "$src" NOTICE; src2="$T/e2"; mkdir -p "$src2"; printf 'two' >"$src2/LICENSE"; run tool-e "$src2" LICENSE
[ -f "$root/tool-e/NOTICE" ] && [ -f "$root/tool-e/LICENSE" ] && ok "a second run adds to the tool's directory" || bad "second run lost a file"

if [ "$fails" -gt 0 ]; then echo "ship-licences-test: $fails failure(s)" >&2; exit 1; fi
echo "ship-licences-test: ok"
