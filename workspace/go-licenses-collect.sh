#!/usr/bin/env bash
# Collects the licence notices of the Go modules linked into one binary, for shipping next to it
# (/usr/local/share/doc/<tool>/licenses/). BSD, MIT and Apache-2.0 ask for the notice to travel
# with binary copies, and a Go binary carries every linked module (docs/log/35 §35.4.1, #6419).
#
#   go-licenses-collect.sh <outdir> <package>...
#
# Run it in the build stage, after `go build`, with the same GOOS / GOARCH / CGO_ENABLED and the
# same build tags (GOFLAGS=-tags=...) as the build: the module graph go-licenses walks depends on
# them. Writes:
#
#   <outdir>/modules.tsv      one row per module: module, version, licence, copyright, text, notice
#   <outdir>/texts/<file>     each distinct licence text (without its opening copyright notices,
#                             which stay in the row, per module) or NOTICE file, stored once
#
# Env: GO_LICENSES (default go-licenses), the pinned github.com/google/go-licenses/v2 binary;
# GO_LICENSES_IGNORE, space-separated package-path prefixes to leave out (our own module, whose
# licence is the product's own and is not a third-party notice).
#
# An unidentified licence is listed as "Unknown" and does not fail the build: deciding which
# licences are acceptable is the CI licence check's job, not the image build's.
set -euo pipefail

usage() { echo "usage: $0 <outdir> <package>..." >&2; exit 2; }
[ "$#" -ge 2 ] || usage
out="$1"; shift
GO_LICENSES="${GO_LICENSES:-go-licenses}"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$out/texts"

# One line per (library, licence) pair. go-licenses already groups packages by the directory of
# the licence file that covers them, so a "library" is a module or a sub-tree with its own licence.
printf '{{range .}}{{.Name}}\t{{.Version}}\t{{.LicenseName}}\t{{.LicensePath}}\n{{end}}' >"$work/report.tpl"
ignore=()
for p in ${GO_LICENSES_IGNORE:-}; do ignore+=(--ignore "$p"); done
if ! "$GO_LICENSES" report "${ignore[@]}" --template "$work/report.tpl" "$@" >"$work/report.tsv" 2>"$work/report.log"; then
  cat "$work/report.log" >&2
  echo "go-licenses-collect: go-licenses report failed for: $*" >&2
  exit 1
fi
[ -s "$work/report.tsv" ] || { cat "$work/report.log" >&2; echo "go-licenses-collect: go-licenses reported no modules for: $*" >&2; exit 1; }

# Stores a text under texts/, named <label>-<first 12 hex of its sha256>.txt, and prints that
# name. The same bytes always land in the same file, so a text shared by many modules is kept once.
# The content is copied (cp), never moved: the caller reuses its scratch file.
store() {
  local src="$1" label="$2" sum name
  sum="$(sha256sum "$src" | cut -c1-12)"
  name="$(printf '%s' "$label" | tr -c 'A-Za-z0-9.+-' '_')-$sum.txt"
  [ -e "$out/texts/$name" ] || cp "$src" "$out/texts/$name"
  printf '%s' "$name"
}

# Splits a licence file into its copyright notices and the licence text proper, so that the same
# licence under different copyright holders is stored once (the issue's ask, #6679) while each
# module keeps its own notice in modules.tsv. Writes the text to <body> and prints the notices,
# joined with " | ".
#
# Only the opening of the file is taken apart: up to the first paragraph that is neither a
# one-line title ("MIT License") nor a copyright paragraph (one to four lines, the first a
# copyright line, e.g. "Copyright (c) 2013, Foo" + "All rights reserved."). The rest is kept
# verbatim, so a licence that interleaves notices and terms (gopkg.in/yaml.v3) loses nothing;
# copyright lines found there are listed in the row too but stay in the text. A copyright line
# starts with "Copyright" (capitalised: lower case is running prose) or with "(c)" or "©" and a
# year, and is not boilerplate that only talks about copyright ("Copyright notice", "copyright
# holders", Apache-2.0's "(c) You must retain", its appendix template).
split_licence() {
  awk -v body="$2" '
    function trim(s) { gsub(/[\t\r]/, " ", s); gsub(/  +/, " ", s); sub(/^ /, "", s); sub(/ $/, "", s); return s }
    function iscopy(s,   low) {
      s = trim(s); low = tolower(s)
      if (s !~ /^(Copyright|COPYRIGHT)/ && low !~ /^(\(c\)|©) *[0-9]/) return 0
      if (low ~ /^copyright[ :,]*(notice|holder|and |law|license|licence|owner|statement|$)/) return 0
      if (s ~ /\[yyyy\]|\{yyyy\}|<year>|\[year\]|<owner>|\[name of copyright owner\]/) return 0
      return 1
    }
    function note(s) { s = trim(s); if (s != "" && !(s in seen)) { seen[s] = 1; got[n++] = s } }
    { line[NR] = $0 }
    END {
      lead = 1; i = 1
      while (i <= NR) {
        if (trim(line[i]) == "") { i++; continue }
        j = i; while (j + 1 <= NR && trim(line[j + 1]) != "") j++
        len = j - i + 1
        if (lead && iscopy(line[i]) && len <= 4) {
          s = ""; for (k = i; k <= j; k++) s = s (k > i ? " " : "") trim(line[k])
          note(s); for (k = i; k <= j; k++) moved[k] = 1
        } else {
          if (len > 1) lead = 0
          for (k = i; k <= j; k++) if (iscopy(line[k])) note(line[k])
        }
        i = j + 1
      }
      # The text without the moved notices: leading blank lines dropped, blank runs folded to one.
      started = 0; blank = 0
      for (k = 1; k <= NR; k++) {
        if (moved[k]) continue
        if (trim(line[k]) == "") { if (started) blank = 1; continue }
        if (blank) print "" > body
        print line[k] > body; started = 1; blank = 0
      }
      if (!started) printf "" > body
      for (k = 0; k < n; k++) printf "%s%s", (k ? " | " : ""), got[k]
    }
  ' "$1"
}

# When go-licenses cannot classify a licence file it reports no file at all (measured: the
# Apache-2.0 short-form headers of in-toto-golang and json-canonicalization). The text still has
# to travel, so look for it from the package directory up to its module root: the module cache
# directory (<path>@<version>) or the first directory holding a go.mod.
find_licence() {
  local dir f
  dir="$(go list -f '{{.Dir}}' "$1" 2>/dev/null)" || return 0
  while [ -n "$dir" ] && [ "$dir" != / ]; do
    f="$(find "$dir" -maxdepth 1 -type f \( -iname 'licen[cs]e*' -o -iname 'copying*' \) 2>/dev/null | LC_ALL=C sort | head -n 1)"
    if [ -n "$f" ]; then printf '%s' "$f"; return 0; fi
    case "$(basename "$dir")" in *@*) return 0 ;; esac
    [ ! -f "$dir/go.mod" ] || return 0
    dir="$(dirname "$dir")"
  done
  return 0
}

# A NOTICE file beside the licence (Apache-2.0 §4(d) asks for it to travel too).
notice_of() {
  local dir f
  dir="$(dirname "$1")"
  for f in "$dir"/NOTICE "$dir"/NOTICE.txt "$dir"/NOTICE.md "$dir"/notice "$dir"/notice.txt; do
    if [ -f "$f" ]; then printf '%s' "$f"; return 0; fi
  done
  return 0
}

# Fold the per-licence lines into one row per library: a file that go-licenses classifies as
# two licences (a dual-licence LICENSE) yields "A, B".
awk -F'\t' '
  {
    key = $1 "\t" $2
    if (!(key in lic)) { order[n++] = key; lic[key] = $3; path[key] = $4 }
    else if (index(", " lic[key] ", ", ", " $3 ", ") == 0) lic[key] = lic[key] ", " $3
  }
  END { for (i = 0; i < n; i++) print order[i] "\t" lic[order[i]] "\t" path[order[i]] }
' "$work/report.tsv" | LC_ALL=C sort >"$work/libs.tsv"

unknown=0
{
  printf '# Go modules linked into this binary and the licences they ship under, collected at build\n'
  printf '# time with go-licenses. The copyright column holds each module'"'"'s own notice; the licence\n'
  printf '# texts are under texts/, each stored once. Not legal advice.\n'
  printf 'module\tversion\tlicence\tcopyright\ttext\tnotice\n'
  while IFS=$'\t' read -r name version licence path; do
    [ -n "$version" ] && [ "$version" != Unknown ] || version=-
    text=- notice=- copyright=
    if [ -z "$path" ] || [ "$path" = Unknown ]; then
      path="$(find_licence "$name")"
      [ -z "$path" ] || licence=Unknown
    fi
    if [ -n "$path" ] && [ "$path" != Unknown ] && [ -f "$path" ]; then
      copyright="$(split_licence "$path" "$work/body")"
      text="$(store "$work/body" "${licence//, /+}")"
      nf="$(notice_of "$path")"
      if [ -n "$nf" ]; then
        # A NOTICE is a notice as a whole: stored as it is, its copyright lines only listed.
        notice="$(store "$nf" NOTICE)"
        [ -n "$copyright" ] || copyright="$(split_licence "$nf" /dev/null)"
      fi
    else
      licence=Unknown
    fi
    [ "$licence" != Unknown ] || unknown=$((unknown + 1))
    printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$name" "$version" "$licence" "${copyright:--}" "$text" "$notice"
  done <"$work/libs.tsv"
} >"$out/modules.tsv"

rows="$(wc -l <"$work/libs.tsv")"
echo "go-licenses-collect: $rows modules, $(find "$out/texts" -type f | wc -l) distinct texts -> $out" >&2
if [ "$unknown" -gt 0 ]; then
  echo "go-licenses-collect: $unknown module(s) with an unidentified licence (listed as Unknown):" >&2
  awk -F'\t' '$1 !~ /^#/ && $3 == "Unknown" { print "  " $1 " " $2 }' "$out/modules.tsv" >&2
fi
