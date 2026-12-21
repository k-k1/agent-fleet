#!/usr/bin/env bash
# Merges the notices go-licenses-collect.sh collected for one program into a single text file, for a
# release that ships a bare binary and has no directory to put texts/ in (#6679). The file lists every
# module with its version, licence and copyright notice, then each distinct licence or NOTICE text
# once, whole, with the modules it belongs to.
#
#   go-licenses-notices.sh <output file> <title> <collected directory>...
#
# Each <collected directory> holds the modules.tsv and texts/ of one build (one per platform: a
# platform can link modules another does not). A module of the same path and version in several of them
# is listed once. A text is stored under a name that carries the hash of its content, so one name is
# one text wherever it comes from. The output is written only when complete.
#
# Fails when a directory has no module rows, or a text a row names is not in texts/.
set -euo pipefail
shopt -s inherit_errexit

die() { echo "go-licenses-notices: $*" >&2; exit 1; }
[ "$#" -ge 3 ] || { echo "usage: $0 <output file> <title> <collected directory>..." >&2; exit 2; }
out="$1" title="$2"; shift 2

declare -A licence=() copyright=() texts=() text_src=() text_users=()
keys=()
for dir in "$@"; do
  tsv="$dir/modules.tsv"
  [ -f "$tsv" ] || die "no modules.tsv in $dir"
  rows=0
  # `|| [ -n "$module" ]` keeps a last row with no newline.
  while IFS=$'\t' read -r module version lic copy text notice || [ -n "$module" ]; do
    case "$module" in '' | '#'* | module) continue ;; esac
    rows=$((rows + 1))
    key="$module"$'\t'"$version"
    if [ -z "${licence[$key]+x}" ]; then
      keys+=("$key")
      licence[$key]=""
      copyright[$key]=""
    fi
    # What one platform's build found in the module's files can differ from another's: show all of it.
    for id in ${lic//, / }; do
      case ", ${licence[$key]}, " in *", $id, "*) ;; *) licence[$key]="${licence[$key]:+${licence[$key]}, }$id" ;; esac
    done
    if [ "$copy" != - ]; then
      while IFS= read -r c; do
        case " | ${copyright[$key]} | " in *" | $c | "*) ;; *) copyright[$key]="${copyright[$key]:+${copyright[$key]} | }$c" ;; esac
      done <<<"${copy// | /$'\n'}"
    fi
    for f in $text $notice; do
      [ "$f" != - ] || continue
      case "$f" in */* | .*) die "$tsv: $f is not a plain file name" ;; esac
      [ -f "$dir/texts/$f" ] || die "$tsv names the text $f, which is not in $dir/texts"
      text_src[$f]="$dir/texts/$f"
      case " ${texts[$key]:-} " in *" $f "*) ;; *) texts[$key]="${texts[$key]:+${texts[$key]} }$f" ;; esac
      case ", ${text_users[$f]:-}, " in *", $module $version, "*) ;; *) text_users[$f]="${text_users[$f]:+${text_users[$f]}, }$module $version" ;; esac
    done
  done <"$tsv"
  [ "$rows" -gt 0 ] || die "$tsv has no module rows"
done

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
printf '%s\n' "${keys[@]}" | LC_ALL=C sort >"$work/keys"
printf '%s\n' "${!text_src[@]}" | LC_ALL=C sort >"$work/names"
{
  printf '%s\n\n' "$title"
  printf 'Third-party notices for the Go modules linked into this program. Each module is listed with the\n'
  printf 'licence it is under and the copyright notices found in its files; the licence and NOTICE texts\n'
  printf 'follow, each once, whole. Not legal advice.\n\n'
  printf '== Modules (%d)\n\n' "${#keys[@]}"
  while IFS=$'\t' read -r module version; do
    key="$module"$'\t'"$version"
    printf '%s %s\n  licence:   %s\n  copyright: %s\n  texts:     %s\n\n' "$module" "$version" \
      "${licence[$key]}" "${copyright[$key]:--}" "${texts[$key]:--}"
  done <"$work/keys"
  printf '== Texts (%d)\n' "${#text_src[@]}"
  while IFS= read -r f; do
    printf '\n--------------------------------------------------------------------------------\n'
    printf '%s\nUsed by: %s\n' "$f" "${text_users[$f]}"
    printf -- '--------------------------------------------------------------------------------\n'
    cat "${text_src[$f]}"
  done <"$work/names"
} >"$work/notices.txt"
cp "$work/notices.txt" "$out.tmp.$$" && mv -f "$out.tmp.$$" "$out" || { rm -f "$out.tmp.$$"; die "cannot write $out"; }
chmod 0644 "$out"
echo "go-licenses-notices: ${#keys[@]} modules, ${#text_src[@]} texts -> $out" >&2
