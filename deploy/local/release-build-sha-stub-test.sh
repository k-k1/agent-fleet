#!/usr/bin/env bash
# The commit stamped into the release Console build (#5812) and into the Workspace image, whose
# login banner shows it. No Docker, no network.
#
#   deploy/local/release-build-sha-stub-test.sh
#
# Pinned: every release path that builds the Console hands the Dockerfile an AF_BUILD_SHA
# build arg (the short commit of the checkout, or the caller's own value), and each of those
# Dockerfiles declares the ARG. Without either half vite stamps the build time alone and a
# release image reports no commit; the build still succeeds, so nothing else notices.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
STUB="$WORK/stub"; LOG="$WORK/docker.log"; mkdir -p "$STUB"
fail() { echo "NG: $1"; echo "--- docker calls ---"; cat "$LOG" 2>/dev/null; exit 1; }

# The Workspace Dockerfile writes the arg into the stamp its login banner reads.
awk '/^ARG AF_BUILD_SHA=/ {seen=1} /build-info$/ {if (!seen) bad=1; ran=1} END {exit !(ran && !bad)}' "$ROOT/workspace/Dockerfile" \
  || fail "workspace/Dockerfile does not declare ARG AF_BUILD_SHA before it writes build-info"

# Each Dockerfile that runs the Console build must take the arg before that build.
for df in control-plane/Dockerfile deploy/release/native/Dockerfile.console; do
  awk '/^ARG AF_BUILD_SHA=/ {seen=1} /npm run build/ {if (!seen) bad=1; ran=1} END {exit !(ran && !bad)}' "$ROOT/$df" \
    || fail "$df does not declare ARG AF_BUILD_SHA before 'npm run build'"
done

# A stub docker records its arguments and succeeds; nothing is built.
cat > "$STUB/docker" <<'FAKE'
#!/usr/bin/env bash
echo "docker $*" >> "$STUB_LOG"
FAKE
chmod +x "$STUB/docker"

# git's own answer: the one a real build run from this checkout would stamp.
HEAD_SHA="$(git -C "$ROOT" rev-parse --short HEAD 2>/dev/null || true)"

run_release() { # extra env as KEY=VAL args, then release.sh args
  : > "$LOG"
  # AF_BUILD_SHA / CP_PLATFORMS are cleared first: a caller's own values must not pick the path.
  env -u AF_BUILD_SHA -u CP_PLATFORMS PATH="$STUB:$PATH" STUB_LOG="$LOG" VERSION=0.0.0-test DIST_DIR="$WORK/dist" "$@" > "$WORK/out.txt" 2>&1 \
    || { cat "$WORK/out.txt"; fail "release.sh failed"; }
}
cp_build_line() { grep -E '^docker (build|buildx build) .*control-plane/Dockerfile' "$LOG" || true; }

# 1. Plain build, default: the short commit of this checkout.
if [ -n "$HEAD_SHA" ]; then
  run_release "$ROOT/deploy/compose/release.sh" --only cp
  cp_build_line | grep -qF -- "--build-arg AF_BUILD_SHA=$HEAD_SHA" \
    || fail "plain CP build did not pass AF_BUILD_SHA=$HEAD_SHA"
else
  echo "skip: not a git checkout, so no default commit to compare"
fi

# 2. The caller's own value wins (a pipeline that already knows the commit).
run_release AF_BUILD_SHA=abc1234 "$ROOT/deploy/compose/release.sh" --only cp
cp_build_line | grep -qF -- "--build-arg AF_BUILD_SHA=abc1234" \
  || fail "plain CP build ignored a caller-supplied AF_BUILD_SHA"

# 3. The multi-platform buildx path is a separate command line in release.sh.
run_release AF_BUILD_SHA=abc1234 CP_PLATFORMS=linux/amd64,linux/arm64 REGISTRY=example.invalid/af \
  "$ROOT/deploy/compose/release.sh" --only cp --push
cp_build_line | grep -qF -- "--build-arg AF_BUILD_SHA=abc1234" \
  || fail "buildx CP build did not pass AF_BUILD_SHA"

# The Workspace image's own build line, plain and multi-platform. Its context is the last word.
ws_build_line() { grep -E '^docker (build|buildx build) .*/workspace$' "$LOG" || true; }
run_release AF_BUILD_SHA=abc1234 "$ROOT/deploy/compose/release.sh" --only ws
ws_build_line | grep -qF -- "--build-arg AF_BUILD_SHA=abc1234" \
  || fail "plain Workspace build did not pass AF_BUILD_SHA"
run_release AF_BUILD_SHA=abc1234 WS_PLATFORMS=linux/amd64,linux/arm64 REGISTRY=example.invalid/af \
  "$ROOT/deploy/compose/release.sh" --only ws --push
ws_build_line | grep -qF -- "--build-arg AF_BUILD_SHA=abc1234" \
  || fail "buildx Workspace build did not pass AF_BUILD_SHA"

# 4. The native Console build is made by build.sh, which needs a real Docker and a full
#    toolchain to run, so its argument is pinned by form: the value must come from the
#    caller's AF_BUILD_SHA, else from git. A bare `AF_BUILD_SHA=` would build fine and
#    stamp nothing.
native_call="$(sed -n '/Dockerfile\.console" \\$/,/--output/p' "$ROOT/deploy/release/build.sh")"
printf '%s\n' "$native_call" | grep -qF -- '--build-arg "AF_BUILD_SHA=${AF_BUILD_SHA:-$(git -C "$ROOT" rev-parse --short HEAD' \
  || fail "deploy/release/build.sh does not pass AF_BUILD_SHA=<caller's value or the short commit> to the native Console build"

echo "OK: release builds stamp the commit into the Console and Workspace builds"
