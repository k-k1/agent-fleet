#!/usr/bin/env bash
# Collects the licence notices of the Go modules linked into one binary, for shipping next to it
# (share/doc/<binary>/licenses/). BSD, MIT and Apache-2.0 ask for the notice to travel with binary
# copies, and a Go binary carries every module it links (#6419).
#
#   go-licenses-collect.sh <outdir> <package>...
#
# Run it in the build stage, after `go build`, with the same GOOS / GOARCH / CGO_ENABLED and the
# same build tags (GOFLAGS=-tags=...) as the build: they pick the packages that are linked. Writes:
#
#   <outdir>/modules.tsv   one row per linked module: module path, version, licence ids, copyright
#                          notices, licence texts, NOTICE texts (several files space-separated)
#   <outdir>/texts/        each distinct licence text (without its opening copyright lines, which
#                          stay in the module's row) or NOTICE file, stored once
#
# Which files: every licence-named file (LICENSE, LICENSE.txt, LICENSE-MIT, COPYING, ...; never
# *.go) and NOTICE file from each linked package's directory up to its module root, plus whatever
# file go-licenses settled on. go-licenses names one file per package tree and drops one it cannot
# classify, so taken alone it would lose a sub-package's own licence and a root NOTICE.
# Which licence: the ids go-licenses gives those files. A module with a licence file go-licenses
# did not classify gets "Unknown" too, as does one with no licence file at all.
#
# Env: GO_LICENSES (default go-licenses), the pinned github.com/google/go-licenses/v2 binary;
# GO_LICENSES_IGNORE, space-separated module-path prefixes to leave out (our own module, whose
# licence is the product's own and not a third-party notice); GO_LICENSES_MAIN_VERSION, the version
# to show for the main module (a source build of a tagged release has none of its own).
#
# An unidentified licence does not fail the build: deciding which licences are acceptable is the CI
# licence check's job. Any tool failing does, so a partial list never ships as a complete one.
set -euo pipefail
# Without this a failing command inside $(...) is ignored and its partial output used.
shopt -s inherit_errexit

usage() { echo "usage: $0 <outdir> <package>..." >&2; exit 2; }
[ "$#" -ge 2 ] || usage
out="$1"; shift
GO_LICENSES="${GO_LICENSES:-go-licenses}"
die() { echo "go-licenses-collect: $*" >&2; exit 1; }

# The collector owns modules.tsv and texts/ in <outdir> and nothing else there. They are assembled
# in a staging directory inside <outdir> (the same file system, so the final moves are renames) and
# moved into place only once complete, so a failure at any step leaves the previous pair as it
# was, never a list without its texts.
[ ! -e "$out" ] || [ -d "$out" ] || die "$out exists and is not a directory"
mkdir -p "$out"
work="$(mktemp -d)"
stage="$(mktemp -d "$out/.go-licenses-stage.XXXXXX")"
trap 'rm -rf "$work" "$stage"' EXIT
mkdir "$stage/texts" "$stage/old"

ignored() {  # ignored <module path>: true when it falls under GO_LICENSES_IGNORE
  local p
  for p in ${GO_LICENSES_IGNORE:-}; do
    case "$1" in "$p" | "$p"/*) return 0 ;; esac
  done
  return 1
}

# 1. The licence ids, keyed by the file go-licenses classified.
# Fields are split on \x1f, not on tabs: read folds runs of tabs, so an empty field (the main
# module's version) would shift the ones after it.
printf '{{range .}}{{.Name}}\x1f{{.Version}}\x1f{{.LicenseName}}\x1f{{.LicensePath}}\n{{end}}' >"$work/report.tpl"
ignore=()
for p in ${GO_LICENSES_IGNORE:-}; do ignore+=(--ignore "$p"); done
if ! "$GO_LICENSES" report "${ignore[@]}" --template "$work/report.tpl" "$@" >"$work/report.tsv" 2>"$work/report.log"; then
  cat "$work/report.log" >&2
  die "go-licenses report failed for: $*"
fi
# A report without a single row means go-licenses saw nothing, not that nothing has a licence.
grep -q . "$work/report.tsv" || { cat "$work/report.log" >&2; die "go-licenses reported no packages for: $*"; }
declare -A ids_of=()
while IFS=$'\x1f' read -r _ _ id path; do
  [ -n "$path" ] && [ "$path" != Unknown ] && [ -n "$id" ] && [ "$id" != Unknown ] || continue
  case ", ${ids_of[$path]:-}, " in *", $id, "*) ;; *) ids_of[$path]="${ids_of[$path]:+${ids_of[$path]}, }$id" ;; esac
done <"$work/report.tsv"

# 2. The linked modules and the directories of their linked packages, from the same build env.
tpl='{{if .Module}}{{.Dir}}{{"\x1f"}}{{.Module.Path}}{{"\x1f"}}{{.Module.Version}}{{"\x1f"}}{{if .Module.Replace}}{{.Module.Replace.Dir}}{{else}}{{.Module.Dir}}{{end}}{{end}}'
go list -deps -f "$tpl" "$@" >"$work/deps.tsv" 2>"$work/list.log" || { cat "$work/list.log" >&2; die "go list -deps failed for: $*"; }

declare -A mod_ver=() mod_dir=() mod_files=() scanned=()
add_file() {  # add_file <module> <file>
  case $'\n'"${mod_files[$1]:-}" in *$'\n'"$2"$'\n'*) ;; *) mod_files[$1]+="$2"$'\n' ;; esac
}
scan_dir() {  # scan_dir <module> <dir>: the licence and NOTICE files directly in dir
  local f
  [ -z "${scanned[$1$'\t'$2]:-}" ] || return 0
  scanned[$1$'\t'$2]=1
  find "$2" -maxdepth 1 -type f \( -iname 'licen[cs]e' -o -iname 'licen[cs]e[._-]*' -o -iname 'copying' \
    -o -iname 'copying[._-]*' -o -iname 'notice' -o -iname 'notice.txt' -o -iname 'notice.md' \) \
    ! -iname '*.go' -print >"$work/found" \
    || die "cannot list $2"
  while IFS= read -r f; do add_file "$1" "$f"; done <"$work/found"
}
while IFS=$'\x1f' read -r pkgdir mpath mver mdir; do
  [ -n "$mpath" ] || continue
  ! ignored "$mpath" || continue
  [ -n "$mdir" ] || die "no module directory for $mpath (is it downloaded?)"
  mod_ver[$mpath]="$mver"
  mod_dir[$mpath]="$mdir"
  d="$pkgdir"
  case "$d/" in "$mdir"/*) ;; *) d="$mdir" ;; esac
  while :; do
    scan_dir "$mpath" "$d"
    [ "$d" != "$mdir" ] || break
    d="$(dirname "$d")"
  done
done <"$work/deps.tsv"
[ "${#mod_dir[@]}" -gt 0 ] || die "no third-party module is linked by: $* (wrong package, or everything ignored?)"

# go-licenses may settle on a file the name patterns above do not catch: keep it with its module.
# A file under nested module roots belongs to the deepest one.
for path in "${!ids_of[@]}"; do
  best='' bestlen=0
  for m in "${!mod_dir[@]}"; do
    case "$path" in "${mod_dir[$m]}"/*) [ "${#mod_dir[$m]}" -le "$bestlen" ] || { best="$m"; bestlen="${#mod_dir[$m]}"; } ;; esac
  done
  [ -z "$best" ] || add_file "$best" "$path"
done

# Stores a text under texts/ as <label>-<first 12 hex of its sha256>.txt and prints the name. The
# same bytes always land in the same file, so a text shared by many modules is kept once.
store() {
  local src="$1" label="$2" sum name
  sum="$(sha256sum "$src" | cut -c1-12)"
  name="$(printf '%s' "$label" | tr -c 'A-Za-z0-9.+-' '_')-$sum.txt"
  [ -e "$stage/texts/$name" ] || cp "$src" "$stage/texts/$name"
  printf '%s' "$name"
}

# Splits a licence file into its opening copyright lines and the licence text proper, so the same
# licence under different holders is stored once while each module keeps its own notice in its row.
# Writes the text to <body> and prints the notices, joined with " | ". Used to cut only files
# go-licenses classified as a known licence; any other file is stored whole.
#
# Only lines that are plainly notices move: an opening paragraph moves when every line of it is a
# bare copyright line or "All rights reserved."; one-line titles that name a licence ("MIT License")
# may come before it. A bare copyright line carries nothing after the holder but "All rights
# reserved.": a further sentence ("Copyright 2024 Foo. Use is permitted for ..."), a clause after a
# dash ("Foo — use is free ...") or a word of terms keeps the line, and the paragraph, in the text. The first paragraph of any other kind ends the opening, and from there on the file
# is kept verbatim; copyright lines found there are listed in the row too but stay in the text.
# A copyright line starts with "Copyright" (capitalised: lower case is running prose) or with "(c)"
# or "©" and a year, and is not boilerplate that only talks about copyright ("Copyright notice",
# "COPYRIGHT HOLDERS", Apache-2.0's "(c) You must retain", its appendix template).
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
    function reserved(s) { return tolower(trim(s)) ~ /^all rights reserved\.?$/ }
    function bare(s,   low) {
      low = tolower(trim(s)); sub(/[ .,;]*all rights reserved\.?$/, "", low)
      # A dash between years is a range; any other one may start a clause. Alternations, not a
      # bracket, so a byte-oriented awk matches the whole character.
      gsub(/[0-9] *(—|–|-) *[0-9]/, "0-0", low)
      return iscopy(s) && low !~ /\. +[a-z]|—|–| - [a-z]/ && low !~ /permi|licen[cs]|redistribut|warrant|provided|condition|[:;]/
    }
    function istitle(s) { s = trim(s); return length(s) <= 80 && tolower(s) ~ /licen[cs]e/ && s !~ /[:.]$/ }
    function note(s) { s = trim(s); if (s != "" && !(s in seen)) { seen[s] = 1; got[n++] = s } }
    { line[NR] = $0 }
    END {
      lead = 1; i = 1
      while (i <= NR) {
        if (trim(line[i]) == "") { i++; continue }
        j = i; while (j + 1 <= NR && trim(line[j + 1]) != "") j++
        notice = bare(line[i])
        for (k = i + 1; k <= j && notice; k++) notice = bare(line[k]) || reserved(line[k])
        if (lead && notice) {
          s = ""; for (k = i; k <= j; k++) s = s (k > i ? " " : "") trim(line[k])
          note(s); for (k = i; k <= j; k++) moved[k] = 1
        } else {
          if (!(lead && i == j && istitle(line[i]))) lead = 0
          for (k = i; k <= j; k++) if (iscopy(line[k])) note(line[k])
        }
        i = j + 1
      }
      # The text without the moved notices: leading blank lines dropped, blank runs folded to one.
      printf "" > body
      started = 0; blank = 0
      for (k = 1; k <= NR; k++) {
        if (moved[k]) continue
        if (trim(line[k]) == "") { if (started) blank = 1; continue }
        if (blank) print "" > body
        print line[k] > body; started = 1; blank = 0
      }
      for (k = 0; k < n; k++) printf "%s%s", (k ? " | " : ""), got[k]
    }
  ' "$1"
}

isnotice() { case "$(basename "$1" | tr 'A-Z' 'a-z')" in notice | notice.txt | notice.md) return 0 ;; esac; return 1; }

# 3. One row per module, sorted by module path.
# Sorted into files, not through <(...): a failure inside a process substitution is not seen.
printf '%s\n' "${!mod_dir[@]}" | LC_ALL=C sort >"$work/modules.list"
mapfile -t modules <"$work/modules.list"
unknown=0
{
  printf '# Go modules linked into this binary and the licences they ship under, collected at build\n'
  printf '# time. The copyright column holds each module'"'"'s own notices; the licence texts are under\n'
  printf '# texts/, each stored once. Not legal advice.\n'
  printf 'module\tversion\tlicence\tcopyright\ttext\tnotice\n'
  for m in "${modules[@]}"; do
    version="${mod_ver[$m]}"
    [ -n "$version" ] || version="${GO_LICENSES_MAIN_VERSION:--}"
    licence='' copyright='' texts='' notices='' unclassified=0
    files=()
    if [ -n "${mod_files[$m]:-}" ]; then
      printf '%s' "${mod_files[$m]}" | LC_ALL=C sort >"$work/files.list"
      mapfile -t files <"$work/files.list"
    fi
    for f in "${files[@]}"; do
      ids="${ids_of[$f]:-}"
      if isnotice "$f"; then
        notices+="${notices:+ }$(store "$f" NOTICE)"
        # A NOTICE go-licenses recognised as a licence is the module's licence text as well.
        [ -n "$ids" ] || continue
      fi
      if [ -n "$ids" ]; then
        c="$(split_licence "$f" "$work/body")"
        body="$work/body"
      else
        # Not a licence go-licenses recognised: nothing says which lines are only notices, so the
        # file is kept whole and its copyright lines are only listed.
        ids=Unknown; unclassified=1
        c="$(split_licence "$f" /dev/null)"
        body="$f"
      fi
      for id in ${ids//, / }; do
        case ", $licence, " in *", $id, "*) ;; *) licence="${licence:+$licence, }$id" ;; esac
      done
      [ -z "$c" ] || copyright="${copyright:+$copyright | }$c"
      texts+="${texts:+ }$(store "$body" "${ids//, /+}")"
    done
    if [ -z "$texts" ]; then licence=Unknown; unclassified=1; fi
    if [ -z "$copyright" ]; then
      for f in "${files[@]}"; do
        isnotice "$f" || continue
        c="$(split_licence "$f" /dev/null)"
        [ -z "$c" ] || copyright="${copyright:+$copyright | }$c"
      done
    fi
    unknown=$((unknown + unclassified))
    printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$m" "$version" "$licence" "${copyright:--}" "${texts:--}" "${notices:--}"
  done
} >"$stage/modules.tsv"

# The image's users must be able to read the notices, whatever the umask of the build.
chmod -R u=rwX,go=rX "$stage/texts" "$stage/modules.tsv"

# Swap the finished pair in; on failure put the previous pair back. The previous pair is left in the
# staging directory, which the exit trap removes.
for x in modules.tsv texts; do [ ! -e "$out/$x" ] || mv "$out/$x" "$stage/old/$x"; done
if ! { mv "$stage/texts" "$out/texts" && mv "$stage/modules.tsv" "$out/modules.tsv"; }; then
  rm -rf "${out:?}/texts" "${out:?}/modules.tsv"
  for x in modules.tsv texts; do [ ! -e "$stage/old/$x" ] || mv "$stage/old/$x" "$out/$x"; done
  die "cannot move the result into $out"
fi

echo "go-licenses-collect: ${#modules[@]} modules, $(find "$out/texts" -type f | wc -l) distinct texts -> $out" >&2
if [ "$unknown" -gt 0 ]; then
  echo "go-licenses-collect: $unknown module(s) with a licence go-licenses could not identify (Unknown):" >&2
  awk -F'\t' '$1 !~ /^#/ && $1 != "module" && $3 ~ /Unknown/ { print "  " $1 " " $2 }' "$out/modules.tsv" >&2
fi
