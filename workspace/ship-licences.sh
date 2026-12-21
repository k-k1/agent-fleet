#!/usr/bin/env bash
# Ships the licence files a downloaded release archive carries, as they are, to
# /usr/local/share/doc/<tool>/ (#6680). BSD, MIT and Apache-2.0 ask for the copyright and licence
# notice to travel with binary copies, and the archive's own files are the upstream's statement of
# its terms: we copy them and never rewrite or merge them.
#
#   ship-licences.sh <tool> <directory the archive was unpacked to>
#
# Only the files directly in <directory> are taken, by name (LICENSE*, LICENCE*, COPYING*,
# NOTICE*, COPYRIGHT*, PATENTS*, THIRD_PARTY*, THIRD-PARTY*, UNLICENSE*, case-insensitive). The
# notices of the modules inside a tool stay the upstream's own business. Contents are copied byte
# for byte; the mode is set to 0644 (an archive can carry world-writable files).
#
# Exits non-zero when it finds none: an archive that stops carrying a licence file, or a new
# layout that moves it, must fail the build instead of shipping the tool without one.
# AF_LICENCE_ROOT replaces /usr/local/share/doc (tests only).
set -eu

[ "$#" -eq 2 ] || { echo "usage: ship-licences.sh <tool> <directory>" >&2; exit 2; }
tool="$1"
src="$2"
case "$tool" in
  '' | *[!a-z0-9-]* | -*) echo "ship-licences: tool name must be lower-case letters, digits and '-': $tool" >&2; exit 2 ;;
esac
[ -d "$src" ] || { echo "ship-licences: $tool: not a directory: $src" >&2; exit 1; }

dest="${AF_LICENCE_ROOT:-/usr/local/share/doc}/$tool"
found="$(find "$src" -maxdepth 1 -type f \( \
  -iname 'LICENSE*' -o -iname 'LICENCE*' -o -iname 'COPYING*' -o -iname 'NOTICE*' \
  -o -iname 'COPYRIGHT*' -o -iname 'PATENTS*' -o -iname 'THIRD_PARTY*' -o -iname 'THIRD-PARTY*' \
  -o -iname 'UNLICENSE*' \) -print | LC_ALL=C sort)"
[ -n "$found" ] || { echo "ship-licences: $tool: no licence file directly in $src" >&2; exit 1; }

mkdir -p "$dest"
while IFS= read -r f; do
  install -m 0644 "$f" "$dest/"
  echo "ship-licences: $tool: $(basename "$f")"
done <<< "$found"
