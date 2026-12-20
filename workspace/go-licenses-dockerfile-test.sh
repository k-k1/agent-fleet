#!/usr/bin/env bash
# Every Go binary the images and the native package ship carries its linked modules' licence
# notices (#6419): each stage that runs `go build` must run go-licenses-collect after it, and the
# stage that ships the binary must copy the result to share/doc/<tool>/licenses/. Without this
# test a new build stage (the next CLI rebuilt from source) ships without notices and nothing says
# so. Also holds the go-licenses pin equal across the three Dockerfiles that install it.
#
#   workspace/go-licenses-dockerfile-test.sh [repo root]
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="${1:-$(dirname "$HERE")}"
WS="$ROOT/workspace/Dockerfile"
CP="$ROOT/control-plane/Dockerfile"
AFCP="$ROOT/deploy/release/native/Dockerfile.afcp"
fail=0
ok() { echo "ok  $1"; }
ng() { echo "NG  $1"; fail=1; }

# Prints "<stage> <builds> <collects>" for each named stage: builds = it runs `go build`,
# collects = it runs go-licenses-collect into /out/licenses.
stages() {
  awk '
    /^FROM / { if (name != "") print name, b, c; name = ($NF ~ /^[a-z0-9_-]+$/ && $(NF-1) == "AS") ? $NF : "-"; b = c = 0; next }
    name != "" && /go build/ { b = 1 }
    name != "" && /go-licenses-collect \/out\/licenses/ { c = 1 }
    END { if (name != "") print name, b, c }
  ' "$1"
}

check_dockerfile() {  # check_dockerfile <file> <dest prefix>
  local df="$1" dest="$2" name builds collects n=0
  while read -r name builds collects; do
    [ "$builds" = 1 ] || continue
    n=$((n + 1))
    if [ "$collects" = 1 ]; then ok "$(basename "$df"): $name collects"; else ng "$(basename "$df"): stage $name runs go build but not go-licenses-collect /out/licenses"; fi
    if grep -Eq "^COPY --from=${name}[[:space:]]+/out/licenses[[:space:]]+$dest" "$df"; then
      ok "$(basename "$df"): $name's notices are shipped"
    else
      ng "$(basename "$df"): no 'COPY --from=$name /out/licenses $dest...'"
    fi
  done < <(stages "$df")
  [ "$n" -gt 0 ] || ng "$(basename "$df"): found no go build stage (is the parser still right?)"
}

check_dockerfile "$WS" /usr/local/share/doc/
check_dockerfile "$CP" '/usr/local/share/doc/af-cp/licenses$'
check_dockerfile "$AFCP" '/licenses$'
if grep -q 'cp -R "$WORK/afcp/licenses" "$OUT/share/doc/af-cp/licenses"' "$ROOT/deploy/release/build.sh"; then
  ok "build.sh places af-cp's notices in the native package"
else
  ng "build.sh does not copy \$WORK/afcp/licenses to \$OUT/share/doc/af-cp/licenses"
fi
# The CP context (repo root) leaves workspace/ out; the collector must be let back in.
if grep -qx '!workspace/go-licenses-collect.sh' "$ROOT/.dockerignore"; then
  ok ".dockerignore lets the collector into the root context"
else
  ng ".dockerignore lacks !workspace/go-licenses-collect.sh"
fi

pins="$(grep -h '^ARG GO_LICENSES_VERSION=' "$WS" "$CP" "$AFCP" | sort -u)"
if [ "$(grep -c '^ARG GO_LICENSES_VERSION=' "$WS" "$CP" "$AFCP" | awk -F: '{ s += $2 } END { print s }')" = 3 ] \
  && [ "$(printf '%s\n' "$pins" | wc -l)" = 1 ]; then
  ok "go-licenses pinned once per Dockerfile, the same everywhere ($pins)"
else
  ng "GO_LICENSES_VERSION differs or is missing: $(grep -H '^ARG GO_LICENSES_VERSION=' "$WS" "$CP" "$AFCP" | tr '\n' ' ')"
fi

[ "$fail" = 0 ] && echo "PASS go-licenses-dockerfile" || { echo "FAIL go-licenses-dockerfile"; exit 1; }
