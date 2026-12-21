#!/usr/bin/env bash
# Every Go binary the images and the native package ship carries its linked modules' licence
# notices (#6419): each stage that runs `go build` must run the collector after it, and the stage
# that ships the binary must copy the result to share/doc/<binary>/licenses/. Without this test a
# new build stage (the next CLI rebuilt from source) ships without notices and nothing says so.
# Also holds the go-licenses pin equal across the three Dockerfiles that install it.
#
#   workspace/go-licenses-dockerfile-test.sh [repo root]
#
# The Dockerfiles are read as Docker does: continuation lines joined, comment lines dropped,
# instruction names in any case, RUN in shell or exec (JSON) form; paths compared exactly, since a
# path in another case is another path. The test then checks itself on altered copies (a
# `go build` split across a continuation, a collector run before the build, an exec-form and a
# lower-case `run` stage, a destination in another case), so a parser that stops seeing a stage
# fails here instead of passing.
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="${1:-$(dirname "$HERE")}"
COLLECT='/opt/go-licenses/collect.sh /out/licenses'

# Prints "<stage> <builds> <collects after the last build>" for each stage of a Dockerfile.
stages() {
  awk -v collect="$COLLECT" '
    function flush() { if (name != "") print name, b, (b && c > lastb) ? 1 : 0 }
    /^[ \t]*#/ { next }
    {
      line = $0; sub(/[ \t]+$/, "", line)
      if (line ~ /\\$/) { cur = cur substr(line, 1, length(line) - 1) " "; next }
      cur = cur line; inst = cur; cur = ""
      gsub(/[ \t]+/, " ", inst); sub(/^ /, "", inst)
      n++
      k = split(inst, w, " "); kw = toupper(w[1])
      if (kw == "FROM") {
        flush()
        name = (k >= 3 && toupper(w[k - 1]) == "AS") ? tolower(w[k]) : "-"
        b = 0; c = 0; lastb = 0; next
      }
      if (kw != "RUN") next
      args = substr(inst, length(w[1]) + 2)
      # Exec form: ["go", "build", ...] read as the words it runs.
      if (args ~ /^(--[^ ]+ )*\[/) { gsub(/[][",]/, " ", args); gsub(/ +/, " ", args) }
      if (args ~ /(^|[^A-Za-z0-9_.\/-])go build( |$)/) { b = 1; lastb = n }
      if (index(args, collect)) c = n
    }
    END { flush() }
  ' "$1"
}

# Runs every check against <root>; prints ok/NG lines and returns the number of NGs.
checks() {
  local root="$1" ng=0 df dest name builds collects n spec
  local ws="$root/workspace/Dockerfile" cp="$root/control-plane/Dockerfile" afcp="$root/deploy/release/native/Dockerfile.afcp"
  ok() { echo "ok  $1"; }
  bad() { echo "NG  $1"; ng=$((ng + 1)); }
  for spec in "$ws|/usr/local/share/doc/[a-z0-9-]+/licenses$" "$cp|/usr/local/share/doc/af-cp/licenses$" "$afcp|/licenses$"; do
    df="${spec%%|*}"; dest="${spec#*|}"; n=0
    while read -r name builds collects; do
      [ "$builds" = 1 ] || continue
      n=$((n + 1))
      if [ "$collects" = 1 ]; then ok "${df#"$root"/}: $name collects after its build"
      else bad "${df#"$root"/}: stage $name runs go build but no '$COLLECT' after it"; fi
      if grep -Eq "^[Cc][Oo][Pp][Yy][[:space:]]+--from=${name}[[:space:]]+/out/licenses[[:space:]]+$dest" "$df"; then
        ok "${df#"$root"/}: $name's notices are shipped"
      else
        bad "${df#"$root"/}: no 'COPY --from=$name /out/licenses' to $dest"
      fi
    done < <(stages "$df")
    [ "$n" -gt 0 ] || bad "${df#"$root"/}: found no go build stage"
  done
  # shellcheck disable=SC2016 # the literal line of build.sh, variables unexpanded
  if grep -qF 'cp -R "$WORK/afcp/licenses" "$OUT/share/doc/af-cp/licenses"' "$root/deploy/release/build.sh"; then
    ok "build.sh places af-cp's notices in the native package"
  else
    bad "build.sh does not copy \$WORK/afcp/licenses to \$OUT/share/doc/af-cp/licenses"
  fi
  # The CP context (repo root) leaves workspace/ out; the collector must be let back in.
  if grep -qx '!workspace/go-licenses-collect.sh' "$root/.dockerignore"; then
    ok ".dockerignore lets the collector into the root context"
  else
    bad ".dockerignore lacks !workspace/go-licenses-collect.sh"
  fi
  local pins count
  pins="$(grep -h '^ARG GO_LICENSES_VERSION=' "$ws" "$cp" "$afcp" | sort -u)"
  count="$(cat "$ws" "$cp" "$afcp" | grep -c '^ARG GO_LICENSES_VERSION=')"
  if [ "$count" = 3 ] && [ "$(printf '%s\n' "$pins" | wc -l)" = 1 ]; then
    ok "go-licenses pinned once per Dockerfile, the same everywhere ($pins)"
  else
    bad "GO_LICENSES_VERSION differs or is missing ($count pins: $(printf '%s' "$pins" | tr '\n' ' '))"
  fi
  return "$ng"
}

fail=0
checks "$ROOT" || fail=1

# Self-check on altered copies: each alteration must be caught.
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
copy() {
  rm -rf "$T/r"; mkdir -p "$T/r/workspace" "$T/r/control-plane" "$T/r/deploy/release/native"
  cp "$ROOT/workspace/Dockerfile" "$T/r/workspace/"
  cp "$ROOT/control-plane/Dockerfile" "$T/r/control-plane/"
  cp "$ROOT/deploy/release/native/Dockerfile.afcp" "$T/r/deploy/release/native/"
  cp "$ROOT/deploy/release/build.sh" "$T/r/deploy/release/"
  cp "$ROOT/.dockerignore" "$T/r/"
}
caught() {  # caught <what> <python edit of the file> [file, default workspace/Dockerfile]
  copy
  python3 -c "$2" "$T/r/${3:-workspace/Dockerfile}" || { echo "NG  self-check '$1': the alteration did not apply"; fail=1; return; }
  if checks "$T/r" >"$T/out"; then echo "NG  self-check '$1' was not caught"; fail=1
  else echo "ok  self-check '$1' caught: $(grep -m1 '^NG' "$T/out")"; fi
}
# teabuild with `go` and `build` on two physical lines, its collector and COPY gone.
caught "go build split across a continuation" '
import re, sys
p = sys.argv[1]; s = open(p).read()
start = s.index(" AS teabuild"); end = s.index("\nFROM ", start)
st = s[start:end]
st2 = st.replace("    go build -trimpath", "    go \\\n      build -trimpath", 1)
st2 = re.sub(r"# Licence notices.*?/out/licenses \.\n", "", st2, flags=re.S)
assert st2 != st and "collect.sh" not in st2
s = s[:start] + st2 + s[end:]
s = s.replace("COPY --from=teabuild /out/licenses /usr/local/share/doc/tea/licenses\n", "")
open(p, "w").write(s)
'
# bktbuild collecting before it builds.
caught "collector run before the build" '
import re, sys
p = sys.argv[1]; s = open(p).read()
start = s.index(" AS bktbuild"); end = s.index("\nFROM ", start)
st = s[start:end]
m = re.search(r"(# Licence notices.*?/out/licenses \./cmd/bkt\n)", st, flags=re.S)
assert m
st2 = st.replace(m.group(1), "")
st2 = st2.replace("RUN set -eux;", m.group(1) + "RUN set -eux;", 1)
assert st2 != st
open(p, "w").write(s[:start] + st2 + s[end:])
'
# A stage in exec form, and one with a lower-case instruction, that build and ship without notices.
caught "exec-form RUN go build" '
import sys
p = sys.argv[1]; s = open(p).read()
extra = "FROM golang AS extrabuild\nRUN [\"go\", \"build\", \"-o\", \"/out/extra\", \".\"]\n\n"
assert "# --- runtime ---" in s
open(p, "w").write(s.replace("# --- runtime ---", extra + "# --- runtime ---", 1))
'
caught "lower-case run go build" '
import sys
p = sys.argv[1]; s = open(p).read()
extra = "from golang as extrabuild\nrun go build -o /out/extra .\n\n"
open(p, "w").write(s.replace("# --- runtime ---", extra + "# --- runtime ---", 1))
'
# The CP's notices copied to a path in another case: not where NOTICE says they are.
caught "destination in another case" '
import sys
p = sys.argv[1]; s = open(p).read()
a = "/usr/local/share/doc/af-cp/licenses"
assert s.count(a) == 1
open(p, "w").write(s.replace(a, "/usr/local/share/doc/AF-CP/licenses"))
' control-plane/Dockerfile

if [ "$fail" = 0 ]; then echo "PASS go-licenses-dockerfile"; else echo "FAIL go-licenses-dockerfile"; exit 1; fi
