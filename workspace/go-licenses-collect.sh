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
#   <outdir>/texts/        each licence and NOTICE file, whole, stored once per distinct content
#
# Nothing else in <outdir> is touched.
#
# Which files: every licence-named file (LICENSE, LICENSE.txt, LICENSE-MIT, COPYING, ...; never
# *.go) and NOTICE file from each linked package's directory up to its module root, plus whatever
# file go-licenses settled on. go-licenses names one file per package tree and drops one it cannot
# classify, so taken alone it would lose a sub-package's own licence and a root NOTICE.
# Which licence: the ids go-licenses gives those files, or gives a file with identical content.
# A module with a licence file that has no classification gets "Unknown" too, as does one with no
# licence file at all.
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
# Directories created here are readable by the image's users whatever the build's umask; an
# existing one keeps its mode.
(umask 022 && mkdir -p "$out")
work="$(mktemp -d)"
stage="$(mktemp -d "$out/.go-licenses-stage.XXXXXX")"
# The previous pair, once set aside (below), is removed only after the new one is in place; if the
# run ends any other way and it could not be put back, it stays and the message says where.
old=''
trap 'rm -rf "$work" "$stage"; [ -z "$old" ] || rmdir "$old" 2>/dev/null || echo "go-licenses-collect: the previous result is kept in $old" >&2' EXIT
mkdir "$stage/texts"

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

# Use the whole digest as the name so identical bytes share one text across labels and builds.
text_name() {
  local sum
  sum="$(sha256sum <"$1")"
  printf '%s.txt' "${sum%% *}"
}

# go-licenses may settle on a file the name patterns above do not catch: keep it with its module.
# A file under nested module roots belongs to the deepest one. Index only those linked files so
# unreported copies can inherit their ids regardless of the order in which modules are written.
declare -A name_of=() ids_by_text=()
printf '%s\n' "${!ids_of[@]}" | LC_ALL=C sort >"$work/classified.list"
while IFS= read -r path; do
  [ -n "$path" ] || continue
  best='' bestlen=0
  for m in "${!mod_dir[@]}"; do
    case "$path" in "${mod_dir[$m]}"/*) [ "${#mod_dir[$m]}" -le "$bestlen" ] || { best="$m"; bestlen="${#mod_dir[$m]}"; } ;; esac
  done
  [ -n "$best" ] || continue
  add_file "$best" "$path"
  name="$(text_name "$path")"
  name_of[$path]="$name"
  ids="${ids_of[$path]}"
  for id in ${ids//, / }; do
    case ", ${ids_by_text[$name]:-}, " in *", $id, "*) ;; *) ids_by_text[$name]="${ids_by_text[$name]:+${ids_by_text[$name]}, }$id" ;; esac
  done
done <"$work/classified.list"

# Prints the copyright notices of a licence or NOTICE file, joined with " | ", for the row's
# copyright column. The texts themselves are always stored whole: a notice line can carry terms of
# its own ("Copyright 2024 Foo (use is free solely in schools)"), and nothing in its format says
# where a holder's name ends and a term begins, so no line is ever cut out of a text.
#
# A copyright line starts with "Copyright" (capitalised: lower case is running prose) or with "(c)"
# or "©" and a year, and is not boilerplate that only talks about copyright ("Copyright notice",
# "COPYRIGHT HOLDERS", Apache-2.0's "(c) You must retain", its appendix template). An "All rights
# reserved." line right under one is joined to it.
copyright_lines() {
  awk '
    function trim(s) { gsub(/[\t\r]/, " ", s); gsub(/  +/, " ", s); sub(/^ /, "", s); sub(/ $/, "", s); return s }
    function iscopy(s,   low) {
      s = trim(s); low = tolower(s)
      if (s !~ /^(Copyright|COPYRIGHT)/ && low !~ /^(\(c\)|©) *[0-9]/) return 0
      if (low ~ /^copyright[ :,]*(notice|holder|and |law|license|licence|owner|statement|$)/) return 0
      if (s ~ /\[yyyy\]|\{yyyy\}|<year>|\[year\]|<owner>|\[name of copyright owner\]/) return 0
      return 1
    }
    function note(s) { if (s != "" && !(s in seen)) { seen[s] = 1; got[n++] = s } }
    { line[NR] = $0 }
    END {
      for (k = 1; k <= NR; k++) {
        if (!iscopy(line[k])) continue
        s = trim(line[k])
        if (k < NR && tolower(trim(line[k + 1])) ~ /^all rights reserved\.?$/) s = s " " trim(line[k + 1])
        note(s)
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
  printf '# time. The copyright column lists the notices found in each module'"'"'s files; the files\n'
  printf '# themselves are under texts/, whole. Not legal advice.\n'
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
      name="${name_of[$f]:-}"
      [ -n "$name" ] || name="$(text_name "$f")"
      [ -e "$stage/texts/$name" ] || cp "$f" "$stage/texts/$name"
      ids="${ids_of[$f]:-${ids_by_text[$name]:-}}"
      if isnotice "$f"; then
        case " $notices " in *" $name "*) ;; *) notices+="${notices:+ }$name" ;; esac
        # A classified NOTICE is also the module's licence text.
        [ -n "$ids" ] || continue
      fi
      if [ -z "$ids" ]; then ids=Unknown; unclassified=1; fi
      for id in ${ids//, / }; do
        case ", $licence, " in *", $id, "*) ;; *) licence="${licence:+$licence, }$id" ;; esac
      done
      case " $texts " in *" $name "*) continue ;; esac
      c="$(copyright_lines "$f")"
      [ -z "$c" ] || copyright="${copyright:+$copyright | }$c"
      texts+="${texts:+ }$name"
    done
    if [ -z "$texts" ]; then licence=Unknown; unclassified=1; fi
    if [ -z "$copyright" ]; then
      for name in $notices; do
        c="$(copyright_lines "$stage/texts/$name")"
        [ -z "$c" ] || copyright="${copyright:+$copyright | }$c"
      done
    fi
    unknown=$((unknown + unclassified))
    printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$m" "$version" "$licence" "${copyright:--}" "${texts:--}" "${notices:--}"
  done
} >"$stage/modules.tsv"

# The image's users must be able to read the notices, whatever the umask of the build.
chmod -R u=rwX,go=rX "$stage/texts" "$stage/modules.tsv"

# Swap the finished pair in: set the previous pair aside, then move the new one in. A failed move or
# a signal puts the previous pair back. What to undo is read off the file system, not off a record
# of the moves, so a signal between a move and any bookkeeping cannot mislead it: a file missing
# from the staging directory was published, a file in $old was set aside.
restore() {
  local x ok=0
  for x in texts modules.tsv; do
    if [ ! -e "$stage/$x" ] && [ -e "$out/$x" ]; then rm -rf "${out:?}/$x" || ok=1; fi
    if [ -e "$old/$x" ]; then
      if [ -e "$out/$x" ]; then ok=1; else mv -T "$old/$x" "$out/$x" || ok=1; fi
    fi
  done
  return "$ok"
}
undo() {  # undo <message>
  trap '' INT TERM HUP
  restore || die "$1; restoring the previous result failed too"
  die "$1"
}
old="$(mktemp -d "$out/.go-licenses-old.XXXXXX")"
trap 'undo "interrupted"' INT TERM HUP
for x in modules.tsv texts; do
  [ ! -e "$out/$x" ] || mv -T "$out/$x" "$old/$x" || undo "cannot set $out/$x aside"
done
for x in texts modules.tsv; do
  mv -T "$stage/$x" "$out/$x" || undo "cannot move the result into $out"
done
trap - INT TERM HUP
rm -rf "$old"
old=''

echo "go-licenses-collect: ${#modules[@]} modules, $(find "$out/texts" -type f | wc -l) distinct texts -> $out" >&2
if [ "$unknown" -gt 0 ]; then
  echo "go-licenses-collect: $unknown module(s) with a licence go-licenses could not identify (Unknown):" >&2
  awk -F'\t' '$1 !~ /^#/ && $1 != "module" && $3 ~ /Unknown/ { print "  " $1 " " $2 }' "$out/modules.tsv" >&2
fi
