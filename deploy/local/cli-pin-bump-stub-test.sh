#!/usr/bin/env bash
# cli-pin-bump.sh against a stubbed drift check, release-state issue and release sources.
#
#   deploy/local/cli-pin-bump-stub-test.sh
#
# What is pinned here is what makes an unattended bump PR safe to read and merge:
#   - only kinds with `tested == latest` move;
#   - a checksum that does not match its manifest leaves that kind out, and a kind that
#     fails half way (x64 resolved, arm64 refused) leaves none of its lines changed;
#   - a second run is a no-op;
#   - every line other than the bumped `ARG` lines is unchanged byte for byte;
#   - a failure after the decision leaves the Dockerfile untouched;
#   - the upstream message-fragment check (cases 13-15) names a gone fragment in the PR body
#     and the update issue without holding the bump back, and a checker that could not run
#     is loud (`fragment_error=true`, stderr, PR body), not an empty result.
#
# Case 3 is the positive control for case 1's checksum refusal: the same muse fixture with
# honest bytes must bump, or "muse was left out" could mean muse was never looked at.
#
# The release state goes through the real cli-release-state.sh with a `gh` stub that runs
# the real `--jq` filters over a JSON file, so the `evidence` lookup is tested as written.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
BUMP="$HERE/cli-pin-bump.sh"
STATE="$HERE/cli-release-state.sh"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
STUB="$WORK/bin"
WWW="$WORK/www"
mkdir -p "$STUB" "$WWW"

fail() {
  echo "NG: $1"
  for f in out err gh_out body.md frag.log report.log; do
    [ -s "$WORK/$f" ] || continue
    echo "--- $f ---"; cat "$WORK/$f"
  done
  exit 1
}

pin_of() { sed -n "s/^ARG $1=//p" "$ROOT/workspace/Dockerfile"; }
major_of_v() { printf '%s' "${1%%.*}"; }
P_CLAUDE="$(pin_of CLAUDE_CODE_VERSION)"
P_CODEX="$(pin_of CODEX_VERSION)"
P_OPENCODE="$(pin_of OPENCODE_VERSION)"
P_COPILOT="$(pin_of COPILOT_VERSION)"
P_AGY="$(pin_of AGY_VERSION)"
P_CURSOR="$(pin_of CURSOR_VERSION)"
P_GROK="$(pin_of GROK_VERSION)"
P_KIRO="$(pin_of KIRO_VERSION)"
P_MUSE="$(pin_of MUSE_VERSION)"
P_RTK="$(pin_of RTK_VERSION)"
P_GH="$(pin_of GH_VERSION)"
P_AWSCLI="$(pin_of AWSCLI_VERSION)"
P_GCLOUD="$(pin_of GCLOUD_VERSION)"
P_BKT="$(pin_of BKT_VERSION)"
P_GLAB="$(pin_of GLAB_VERSION)"
P_CONFLUENCE="$(pin_of CONFLUENCE_CLI_VERSION)"
P_MCP_GRAFANA="$(pin_of MCP_GRAFANA_VERSION)"
for v in P_CLAUDE P_CODEX P_OPENCODE P_COPILOT P_AGY P_CURSOR P_GROK P_KIRO P_MUSE P_RTK P_GH P_AWSCLI P_GCLOUD P_BKT P_GLAB P_CONFLUENCE P_MCP_GRAFANA; do
  [ -n "${!v}" ] || fail "$v: its ARG is missing from workspace/Dockerfile"
done

# --- the drift check -----------------------------------------------------------------
#
# Emits what cli-drift-check.sh emits on GITHUB_OUTPUT: pin_/latest_ per row and failed=.
# STUB_LATEST_<KIND> overrides a row's latest (default: its pin); STUB_FAIL names rows
# that could not be read; STUB_DRIFT_RC forces the exit code.
cat > "$STUB/drift-check" <<'FAKE'
#!/usr/bin/env bash
rc=0
for k in claude codex opencode copilot agy cursor grok kiro muse rtk gh awscli gcloud bkt glab confluence mcp_grafana; do
  up="$(printf '%s' "$k" | tr a-z A-Z)"
  pin_var="P_$up"; latest_var="STUB_LATEST_$up"
  case ",${STUB_FAIL:-}," in *",$k,"*) echo "latest_$k=" >> "$GITHUB_OUTPUT"; continue ;; esac
  latest="${!latest_var:-${!pin_var}}"
  printf 'pin_%s=%s\nlatest_%s=%s\n' "$k" "${!pin_var}" "$k" "$latest" >> "$GITHUB_OUTPUT"
  [ "$latest" = "${!pin_var}" ] || rc=1
done
echo "failed=${STUB_FAIL:-}" >> "$GITHUB_OUTPUT"
exit "${STUB_DRIFT_RC:-$rc}"
FAKE

# --- gh: the release-state issue -----------------------------------------------------
cat > "$STUB/gh" <<'FAKE'
#!/usr/bin/env bash
jqf=""; prev=""
for a in "$@"; do [ "$prev" = "--jq" ] && jqf="$a"; prev="$a"; done
case "$*" in
  *"issue list"*) jq -r "$jqf" "$STUB_ISSUES" ;;
  *"issue view 4 "*) jq -r "$jqf" "$STUB_ISSUE" ;;
  *"issue view"*) echo "read an issue other than the workflows' own: $*" >&2; exit 1 ;;
  *"issue comment"*)
    prev=""; for a in "$@"; do
      if [ "$prev" = "--body" ]; then
        jq --arg b "$a" --arg u "https://github.com/k-k1/agent-fleet/issues/4#c$RANDOM" \
          '.comments += [{body: $b, url: $u, author: {login: "github-actions"}, authorAssociation: "NONE"}]' \
          "$STUB_ISSUE" > "$STUB_ISSUE.new"
        mv "$STUB_ISSUE.new" "$STUB_ISSUE"
      fi
      prev="$a"
    done ;;
  *) echo "unexpected gh call: $*" >&2; exit 1 ;;
esac
FAKE

# --- git: `ls-remote` answers from $STUB_REFS; everything else is the real git --------
REAL_GIT="$(command -v git)"
export STUB_REFS="$WORK/refs" REAL_GIT
cat > "$STUB/git" <<'FAKE'
#!/usr/bin/env bash
[ "$1" = ls-remote ] || exec "$REAL_GIT" "$@"
[ -z "${STUB_GIT_FAIL:-}" ] || exit 128
cat "$STUB_REFS" 2>/dev/null || true
FAKE

# --- curl: every release source is a file under $WWW --------------------------------
cat > "$STUB/curl" <<'FAKE'
#!/usr/bin/env bash
out=""; url=""; prev=""; wcode=""
for a in "$@"; do
  case "$prev" in -o) out="$a" ;; esac
  case "$a" in http*) url="$a" ;; esac
  [ "$a" != "-w" ] || wcode=1
  prev="$a"
done
# STUB_CURL_HANG: a URL containing it times out (curl exit 28).
[ -z "${STUB_CURL_HANG:-}" ] || case "$url" in *"$STUB_CURL_HANG"*) exit 28 ;; esac
key="$(printf '%s' "$url" | sed 's|[^A-Za-z0-9._-]|_|g')"
if [ -n "$wcode" ]; then
  # `-w %{http_code}` without -f: a missing file is a 404 answer, exit 0.
  [ -f "$STUB_WWW/$key" ] || { printf 404; exit 0; }
  [ -z "$out" ] || cp "$STUB_WWW/$key" "$out"
  printf 200; exit 0
fi
[ -f "$STUB_WWW/$key" ] || exit 22
if [ -n "$out" ]; then cp "$STUB_WWW/$key" "$out"; else cat "$STUB_WWW/$key"; fi
FAKE
chmod +x "$STUB"/*
export PATH="$STUB:$PATH" STUB_WWW="$WWW" STUB_ISSUE="$WORK/issue.json" STUB_ISSUES="$WORK/issues.json"
# A same-title issue opened by someone else, listed first: it must never be read.
cat > "$STUB_ISSUES" <<'JSON'
[{"number": 9, "title": "CLI release watcher state", "author": {"login": "someone"}},
 {"number": 4, "title": "CLI release watcher state", "author": {"login": "app/github-actions"}}]
JSON
# cli-fragment-check.sh and cli-contract-report.sh are stubbed (their own tests walk them):
# STUB_FRAG says what the checker answers, and every report call lands in $WORK/report.log.
cat > "$STUB/fragment-check" <<'FAKE'
#!/usr/bin/env bash
echo "$*" >> "$STUB_FRAG_LOG"
t="$(printf '\t')"
case "$1:${STUB_FRAG:-ok}" in
  has:none) exit 1 ;;
  has:*) [ "$2" = claude ] || exit 1; exit 0 ;;
esac
case "${STUB_FRAG:-ok}" in
  ok)      printf 'ok%srun /login%serrors.go\n' "$t" "$t" ;;
  missing) printf 'missing%srun /login%serrors.go authMarkers\nok%sEsc to cancel%stmuxx.go\nunverifiable%sRe-authenticate%serrors.go\n' "$t" "$t" "$t" "$t" "$t" "$t"; exit 1 ;;
  error)   echo "could not fetch @anthropic-ai/claude-code@$3" >&2; exit 2 ;;
esac
FAKE
cat > "$STUB/report" <<'FAKE'
#!/usr/bin/env bash
echo "$*" >> "$STUB_REPORT_LOG"
[ -z "${STUB_REPORT_FAIL:-}" ] || exit 1
FAKE
chmod +x "$STUB/fragment-check" "$STUB/report"
export STUB_FRAG_LOG="$WORK/frag.log" STUB_REPORT_LOG="$WORK/report.log"
export P_CLAUDE P_CODEX P_OPENCODE P_COPILOT P_AGY P_CURSOR P_GROK P_KIRO P_MUSE P_RTK P_GH P_AWSCLI P_GCLOUD P_BKT P_GLAB P_CONFLUENCE P_MCP_GRAFANA

serve() { # serve <url> <file>
  cp "$2" "$WWW/$(printf '%s' "$1" | sed 's|[^A-Za-z0-9._-]|_|g')"
}
sha256() { sha256sum "$1" | awk '{ print $1 }'; }
sha512() { sha512sum "$1" | awk '{ print $1 }'; }

# New versions, in the shapes the real sources use.
L_CLAUDE=2.1.999 L_CODEX=0.999.0 L_AGY=1.9.9 L_CURSOR=2099.01.01-abcdef0 L_KIRO=9.9.9
L_MUSE=9.9.9-R9999.1 L_RTK=9.9.9 L_GH=9.9.9
AGY_BUILD=1234567890123456

mkdir -p "$WORK/art"
for a in agy-x64 agy-arm64 cursor-x64 cursor-arm64 kiro-x64 muse-x86 muse-x86-tampered; do
  printf 'artifact %s\n' "$a" > "$WORK/art/$a"
done

# agy: per-arch manifests with the versioned URL and a sha512.
gcs="https://storage.googleapis.com/antigravity-public/antigravity-cli/$L_AGY-$AGY_BUILD"
agy_manifests() { # agy_manifests <arm64 sha512>
  jq -n --arg v "$L_AGY" --arg u "$gcs/linux-x64/cli_linux_x64.tar.gz" --arg s "$(sha512 "$WORK/art/agy-x64")" \
    '{version: $v, url: $u, sha512: $s}' > "$WORK/agy-amd64.json"
  jq -n --arg v "$L_AGY" --arg u "$gcs/linux-arm/cli_linux_arm64.tar.gz" --arg s "$1" \
    '{version: $v, url: $u, sha512: $s}' > "$WORK/agy-arm64.json"
  serve "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json" "$WORK/agy-amd64.json"
  serve "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_arm64.json" "$WORK/agy-arm64.json"
}
agy_manifests "$(sha512 "$WORK/art/agy-arm64")"
serve "$gcs/linux-x64/cli_linux_x64.tar.gz" "$WORK/art/agy-x64"
serve "$gcs/linux-arm/cli_linux_arm64.tar.gz" "$WORK/art/agy-arm64"

# cursor: no manifest, just the two tarballs.
serve "https://downloads.cursor.com/lab/$L_CURSOR/linux/x64/agent-cli-package.tar.gz" "$WORK/art/cursor-x64"
serve "https://downloads.cursor.com/lab/$L_CURSOR/linux/arm64/agent-cli-package.tar.gz" "$WORK/art/cursor-arm64"

# kiro: the stable manifest lists many packages; only the two zips the Dockerfile fetches
# count. A decoy with the same arch but another file type must not be picked.
KIRO_ARM_SHA="$(printf 'b%.0s' $(seq 64))"
jq -n --arg v "$L_KIRO" --arg x "$(sha256 "$WORK/art/kiro-x64")" --arg a "$KIRO_ARM_SHA" '{version: $v, packages: [
  {download: ($v + "/kirocli-x86_64-linux.tar.gz"), sha256: ("c" * 64)},
  {download: ($v + "/kirocli-x86_64-linux.zip"), sha256: $x},
  {download: ($v + "/kirocli-aarch64-linux.zip"), sha256: ("d" * 64)},
  {download: ($v + "/kirocli-aarch64-linux-musl.zip"), sha256: $a}]}' > "$WORK/kiro.json"
serve "https://prod.download.cli.kiro.dev/stable/latest/manifest.json" "$WORK/kiro.json"
serve "https://prod.download.cli.kiro.dev/stable/$L_KIRO/kirocli-x86_64-linux.zip" "$WORK/art/kiro-x64"

# muse: the versioned release manifest; the served x86 artifact is swapped per case.
MUSE_ARM_SHA="$(printf 'e%.0s' $(seq 64))"
muse_base="https://lookaside.facebook.com/lookaside/muse/download/?channel=muse&version=$L_MUSE"
jq -n --arg x "$(sha256 "$WORK/art/muse-x86")" --arg a "$MUSE_ARM_SHA" \
  '{artifacts: {x86_linux: {checksum: $x}, aarch64_linux: {checksum: $a}}}' > "$WORK/muse.json"
serve "$muse_base&file=manifest.json" "$WORK/muse.json"
muse_serves() { serve "$muse_base&file=muse-x86-linux" "$WORK/art/$1"; }

# The state issue: tested == latest for claude, agy, cursor, kiro and muse; codex's
# contract passed only on its old pin. Two markers carry the run that recorded them.
issue_with() { # issue_with <muse tested>
  jq -n --arg c "$L_CLAUDE" --arg x "$P_CODEX" --arg a "$L_AGY" --arg u "$L_CURSOR" \
    --arg k "$L_KIRO" --arg m "$1" '{body: "state", comments: ([
    {body: ("<!-- cli-release-state tested claude=2.1.1 -->"), url: "https://github.com/k-k1/agent-fleet/issues/4#c1"},
    {body: ("<!-- cli-release-state tested claude=" + $c + " -->\n\nRecorded by https://github.com/k-k1/agent-fleet/actions/runs/111"), url: "https://github.com/k-k1/agent-fleet/issues/4#c2"},
    {body: ("<!-- cli-release-state tested codex=" + $x + " -->"), url: "https://github.com/k-k1/agent-fleet/issues/4#c3"},
    {body: ("<!-- cli-release-state tested agy=" + $a + " -->"), url: "https://github.com/k-k1/agent-fleet/issues/4#c4"},
    {body: ("<!-- cli-release-state tested cursor=" + $u + " -->"), url: "https://github.com/k-k1/agent-fleet/issues/4#c5"},
    {body: ("<!-- cli-release-state tested kiro=" + $k + " -->\n\nRecorded by https://github.com/k-k1/agent-fleet/actions/runs/222"), url: "https://github.com/k-k1/agent-fleet/issues/4#c6"},
    {body: ("<!-- cli-release-state tested muse=" + $m + " -->"), url: "https://github.com/k-k1/agent-fleet/issues/4#c7"}]
    | map(. + {author: {login: "github-actions"}, authorAssociation: "NONE"})
    # The issue is public. A stranger claiming codex passed, and re-claiming claude with an
    # invented run, must both be ignored.
    + [{body: ("<!-- cli-release-state tested codex=0.999.0 -->\n\nRecorded by https://evil.example/run"),
        url: "https://github.com/k-k1/agent-fleet/issues/4#c8", author: {login: "someone"}, authorAssociation: "NONE"},
       {body: ("<!-- cli-release-state tested claude=" + $c + " -->\n\nRecorded by https://evil.example/run"),
        url: "https://github.com/k-k1/agent-fleet/issues/4#c9", author: {login: "someone"}, authorAssociation: "CONTRIBUTOR"}])}' > "$STUB_ISSUE"
}

export STUB_LATEST_CLAUDE="$L_CLAUDE" STUB_LATEST_CODEX="$L_CODEX" STUB_LATEST_AGY="$L_AGY" \
  STUB_LATEST_CURSOR="$L_CURSOR" STUB_LATEST_KIRO="$L_KIRO" STUB_LATEST_MUSE="$L_MUSE" \
  STUB_LATEST_RTK="$L_RTK" STUB_LATEST_GH="$L_GH"

IMAGE_ROOT="$WORK/image"
DF="$IMAGE_ROOT/workspace/Dockerfile"
GCLOUD_COMMANDS=workspace/agent/internal/cloudruns/gcloud_commands.txt.gz
IMAGE_PAGES=(guide/ref/workspace-image.md guide/ref/workspace-image.ja.md)
mkdir -p "$IMAGE_ROOT/scripts" "$IMAGE_ROOT/guide/ref" "$IMAGE_ROOT/$(dirname "$GCLOUD_COMMANDS")"
ln -s "$ROOT/scripts/workspace-image" "$IMAGE_ROOT/scripts/workspace-image"
for f in "$GCLOUD_COMMANDS" "${IMAGE_PAGES[@]}"; do cp "$ROOT/$f" "$IMAGE_ROOT/$f"; done
rc=0
run_bump() {
  : > "$WORK/out"; : > "$WORK/err"; : > "$WORK/gh_out"; : > "$WORK/body.md"
  : > "$STUB_FRAG_LOG"; : > "$STUB_REPORT_LOG"
  set +e
  BUMP_ROOT="$IMAGE_ROOT" DRIFT_CHECK="$STUB/drift-check" RELEASE_STATE="$STATE" \
    FRAGMENT_CHECK="$STUB/fragment-check" REPORT="$STUB/report" \
    BODY_FILE="$WORK/body.md" GITHUB_OUTPUT="$WORK/gh_out" "$BUMP" > "$WORK/out" 2> "$WORK/err"
  rc=$?
  set -e
}
code_is()  { [ "$rc" = "$1" ] || fail "expected exit $1, got $rc"; }
out_has()  { grep -qxF -- "$1" "$WORK/gh_out" || fail "GITHUB_OUTPUT missing: $1"; }
out_hasnt() { if grep -qxF -- "$1" "$WORK/gh_out"; then fail "GITHUB_OUTPUT must not contain: $1"; fi; }
body_has() { grep -qF -- "$1" "$WORK/body.md" || fail "PR body missing: $1"; }
body_hasnt() { if grep -qF -- "$1" "$WORK/body.md"; then fail "PR body must not contain: $1"; fi; }
# The complete set of lines that differ, as `+ARG k=v`, sorted. Every assertion on the
# edit goes through this, so "untouched lines are byte-identical" is checked every time.
changed_lines() { diff "$ROOT/workspace/Dockerfile" "$DF" | sed -n 's/^> /+/p' | sort || true; }
expect_changed() { # expect_changed <line>...
  local want got
  want="$(printf '%s\n' "$@" | sed '/^$/d' | sort)"
  got="$(changed_lines)"
  [ "$got" = "$want" ] || fail "changed lines differ.
--- expected ---
$want
--- got ---
$got"
}

AGY_X64_SHA="$(sha256 "$WORK/art/agy-x64")"
AGY_ARM_SHA="$(sha256 "$WORK/art/agy-arm64")"
BUMP_OK=(
  "+ARG CLAUDE_CODE_VERSION=$L_CLAUDE"
  "+ARG AGY_VERSION=$L_AGY"
  "+ARG AGY_RELEASE_BUILD=$AGY_BUILD"
  "+ARG AGY_SHA256_X64=$AGY_X64_SHA"
  "+ARG AGY_SHA256_ARM64=$AGY_ARM_SHA"
  "+ARG CURSOR_VERSION=$L_CURSOR"
  "+ARG CURSOR_SHA256_X64=$(sha256 "$WORK/art/cursor-x64")"
  "+ARG CURSOR_SHA256_ARM64=$(sha256 "$WORK/art/cursor-arm64")"
  "+ARG KIRO_VERSION=$L_KIRO"
  "+ARG KIRO_SHA256_X64=$(sha256 "$WORK/art/kiro-x64")"
  "+ARG KIRO_SHA256_ARM64=$KIRO_ARM_SHA"
)
MUSE_OK=(
  "+ARG MUSE_VERSION=$L_MUSE"
  "+ARG MUSE_SHA256_X64=$(sha256 "$WORK/art/muse-x86")"
  "+ARG MUSE_SHA256_ARM64=$MUSE_ARM_SHA"
)

echo "== case 1: only tested == latest kinds move; a muse checksum mismatch leaves muse out =="
cp "$ROOT/workspace/Dockerfile" "$DF"
issue_with "$L_MUSE"
muse_serves muse-x86-tampered
run_bump
code_is 0
expect_changed "${BUMP_OK[@]}"
out_has "count=4"
out_has "bumped=claude,agy,cursor,kiro"
out_has "title=build(workspace): bump claude, agy, cursor and kiro CLI pins"
out_has "incomplete=false"
body_has "| claude | \`$P_CLAUDE\` → \`$L_CLAUDE\` | [\`claude-tui-contract.yml\` passed on $L_CLAUDE](https://github.com/k-k1/agent-fleet/actions/runs/111) | npm; no checksum pin |"
body_has "[\`kiro-contract.yml\` passed on $L_KIRO](https://github.com/k-k1/agent-fleet/actions/runs/222) | sha256 from"
# A marker recorded before runs were written down links its own comment instead.
body_has "[\`agy-contract.yml\` passed on $L_AGY](https://github.com/k-k1/agent-fleet/issues/4#c4) | sha256 of"
body_has "| codex | \`$P_CODEX\` | \`$L_CODEX\` | no passing \`latest\` contract on $L_CODEX yet (tested: $P_CODEX) |"
body_has "| muse | \`$P_MUSE\` | \`$L_MUSE\` | checksum refused: the x86 artifact hashes to"
body_has "| rtk | \`$P_RTK\` | \`$L_RTK\` | no contract gates it"
# gh is pr-gated, but this is a new major of a major-manual row: listed, never bumped.
body_has "| gh | \`$P_GH\` | \`$L_GH\` | a new major ($(major_of_v "$P_GH") -> $(major_of_v "$L_GH")): the cut-over is manual, never an automatic bump |"
body_hasnt "| opencode |"   # in sync: neither bumped nor listed
ID_1="$(sed -n 's/^edit_id=//p' "$WORK/gh_out")"
[ "${#ID_1}" = 16 ] || fail "edit_id is not set: '$ID_1'"
body_has "<!-- cli-pin-bump edit=$ID_1 -->"
AFTER_1="$WORK/Dockerfile.after1"
cp "$DF" "$AFTER_1"

echo "== case 2: a second run is a no-op =="
# The drift stub still reports the same latest; the pins now equal it for the bumped
# kinds, so nothing may move — including the muse and codex rows that are still behind.
export P_CLAUDE="$L_CLAUDE" P_AGY="$L_AGY" P_CURSOR="$L_CURSOR" P_KIRO="$L_KIRO"
run_bump
code_is 0
cmp -s "$AFTER_1" "$DF" || fail "the second run changed the Dockerfile"
out_has "count=0"
out_has "edit_id="
out_has "bumped="
out_has "title="
P_CLAUDE="$(pin_of CLAUDE_CODE_VERSION)"; P_AGY="$(pin_of AGY_VERSION)"
P_CURSOR="$(pin_of CURSOR_VERSION)"; P_KIRO="$(pin_of KIRO_VERSION)"

echo "== case 3: POSITIVE CONTROL -- the same muse with honest bytes is bumped =="
cp "$ROOT/workspace/Dockerfile" "$DF"
muse_serves muse-x86
run_bump
code_is 0
expect_changed "${BUMP_OK[@]}" "${MUSE_OK[@]}"
out_has "bumped=claude,agy,cursor,kiro,muse"
# A different edit is a different id: a declined case-1 PR must not swallow this one.
ID_3="$(sed -n 's/^edit_id=//p' "$WORK/gh_out")"
[ -n "$ID_3" ] && [ "$ID_3" != "$ID_1" ] || fail "edit_id did not change with the edit ($ID_1 / $ID_3)"
# The id names the edit alone: the same edit over a Dockerfile changed elsewhere keeps it.
{ echo "# unrelated line"; cat "$ROOT/workspace/Dockerfile"; } > "$DF"
run_bump
out_has "edit_id=$ID_3"

echo "== case 4: muse's contract passed on an older build -> muse stays =="
cp "$ROOT/workspace/Dockerfile" "$DF"
issue_with "9.9.9-R9998.1"
run_bump
code_is 0
expect_changed "${BUMP_OK[@]}"
body_has "| muse | \`$P_MUSE\` | \`$L_MUSE\` | no passing \`latest\` contract on $L_MUSE yet (tested: 9.9.9-R9998.1) |"
issue_with "$L_MUSE"

echo "== case 5: agy's arm64 archive fails its sha512 -> no agy line moves, x64 included =="
# x64 resolves first; a leftover AGY_SHA256_X64 would be a half-bumped kind.
cp "$ROOT/workspace/Dockerfile" "$DF"
agy_manifests "$(printf '0%.0s' $(seq 128))"
run_bump
code_is 0
expect_changed "${BUMP_OK[@]:0:1}" "${BUMP_OK[@]:5}" "${MUSE_OK[@]}"
body_has "| agy | \`$P_AGY\` | \`$L_AGY\` | checksum refused: the arm64 archive does not match the manifest's sha512 |"
agy_manifests "$(sha512 "$WORK/art/agy-arm64")"

echo "== case 6: a manifest that moved on to another version refuses, not guesses =="
cp "$ROOT/workspace/Dockerfile" "$DF"
jq '.version = "10.0.0"' "$WORK/kiro.json" > "$WORK/kiro-moved.json"
serve "https://prod.download.cli.kiro.dev/stable/latest/manifest.json" "$WORK/kiro-moved.json"
run_bump
code_is 0
expect_changed "${BUMP_OK[@]:0:8}" "${MUSE_OK[@]}"
body_has "| kiro | \`$P_KIRO\` | \`$L_KIRO\` | checksum refused: the manifest no longer names $L_KIRO"
serve "https://prod.download.cli.kiro.dev/stable/latest/manifest.json" "$WORK/kiro.json"

echo "== case 7: an unreadable release source leaves its kind out, the rest proceed =="
cp "$ROOT/workspace/Dockerfile" "$DF"
STUB_FAIL=claude run_bump
code_is 0
expect_changed "${BUMP_OK[@]:1}" "${MUSE_OK[@]}"
body_has "| claude | \`$P_CLAUDE\` | \`?\` | its release source could not be read |"
out_has "incomplete=true"

echo "== case 8: cursor and kiro without a passing run say how to get one =="
cp "$ROOT/workspace/Dockerfile" "$DF"
jq '.comments |= map(select(.body | test("tested (cursor|kiro)=") | not))' "$STUB_ISSUE" > "$WORK/i" && mv "$WORK/i" "$STUB_ISSUE"
run_bump
code_is 0
expect_changed "${BUMP_OK[@]:0:5}" "${MUSE_OK[@]}"
body_has "tested: none); its credential rotates, so dispatch \`cursor-contract.yml\` by hand with \`cli_version=latest\`"
body_has "dispatch \`kiro-contract.yml\` by hand"
issue_with "$L_MUSE"

echo "== case 8b: a malformed arm64 checksum costs muse alone =="
cp "$ROOT/workspace/Dockerfile" "$DF"
jq '.artifacts.aarch64_linux.checksum = "unavailable"' "$WORK/muse.json" > "$WORK/muse-bad.json"
serve "$muse_base&file=manifest.json" "$WORK/muse-bad.json"
run_bump
code_is 0
expect_changed "${BUMP_OK[@]}"
body_has "checksum refused: MUSE_SHA256_ARM64 would be \`unavailable\`, not a sha256"
out_has "incomplete=false"
serve "$muse_base&file=manifest.json" "$WORK/muse.json"

echo "== case 8c: a download that fails is incomplete, not a refusal =="
cp "$ROOT/workspace/Dockerfile" "$DF"
rm "$WWW/$(printf '%s' "https://prod.download.cli.kiro.dev/stable/$L_KIRO/kirocli-x86_64-linux.zip" | sed 's|[^A-Za-z0-9._-]|_|g')"
run_bump
code_is 0
out_has "incomplete=true"
body_has "checksum refused: the x86_64 zip could not be downloaded"
serve "https://prod.download.cli.kiro.dev/stable/$L_KIRO/kirocli-x86_64-linux.zip" "$WORK/art/kiro-x64"

echo "== case 9: failures after the decision leave the Dockerfile untouched =="
# A duplicated ARG makes "the pin" ambiguous: refuse the whole run.
{ cat "$ROOT/workspace/Dockerfile"; echo "ARG KIRO_VERSION=0.0.1"; } > "$DF"
cp "$DF" "$WORK/Dockerfile.dup"
run_bump
code_is 1
cmp -s "$DF" "$WORK/Dockerfile.dup" || fail "a refused run modified the Dockerfile"
grep -qF "ARG KIRO_VERSION must appear exactly once" "$WORK/err" || fail "the refusal did not say why"
# Not one release source answered: nothing is decided at all.
cp "$ROOT/workspace/Dockerfile" "$DF"
STUB_DRIFT_RC=2 run_bump
code_is 1
cmp -s "$DF" "$ROOT/workspace/Dockerfile" || fail "a run with no readable source modified the Dockerfile"
# A refusal after the rewrite was built must leave the original in place.
printf '%s' "$(cat "$ROOT/workspace/Dockerfile")" > "$DF"
cp "$DF" "$WORK/Dockerfile.nonl"
run_bump
code_is 1
cmp -s "$DF" "$WORK/Dockerfile.nonl" || fail "a refused rewrite modified the Dockerfile"

echo "== case 10: set records the run URL inside Actions; evidence reads it back =="
issue_with "$L_MUSE"
GITHUB_RUN_ID=333 GITHUB_REPOSITORY=k-k1/agent-fleet GITHUB_SERVER_URL=https://github.com \
  "$STATE" set tested codex "$L_CODEX"
got="$("$STATE" evidence tested codex "$L_CODEX")"
[ "$got" = "https://github.com/k-k1/agent-fleet/actions/runs/333" ] || fail "evidence: got '$got'"
[ "$("$STATE" get tested codex)" = "$L_CODEX" ] || fail "the run line broke the tested marker"
# A version that was never recorded has no evidence, even when a later one does.
got="$("$STATE" evidence tested codex 0.0.0)"
[ -z "$got" ] || fail "evidence for an unrecorded version: got '$got'"

echo "== case 11: POSITIVE CONTROL -- the stranger's codex marker is what the trust rule drops =="
# Trust the stranger (as the pre-fix reader did) and codex must bump: otherwise case 1's
# "codex stays" never depended on authorship at all.
cp "$ROOT/workspace/Dockerfile" "$DF"
issue_with "$L_MUSE"   # drop case 10's trusted codex marker: only the stranger's may remain
jq '.comments |= map(.authorAssociation = "COLLABORATOR")' "$STUB_ISSUE" > "$WORK/i" && mv "$WORK/i" "$STUB_ISSUE"
run_bump
code_is 0
out_has "bumped=claude,codex,agy,cursor,kiro,muse"
body_has "(https://evil.example/run)"

echo "== case 12: opencode never bumps across a major, however well the newer line tested =="
# The package, the server API, the plugin API and the TUI flags all change at 2.0, so the
# bump PR reports it and leaves the pin. Case 12b is the control: the same issue state with a
# latest inside the pin's major must bump, otherwise "opencode stayed" could mean it was never
# looked at.
cp "$ROOT/workspace/Dockerfile" "$DF"
issue_with "$L_MUSE"
add_tested() { # add_tested <kind> <version>
  jq --arg k "$1" --arg v "$2" '.comments += [{body: ("<!-- cli-release-state tested " + $k + "=" + $v + " -->"),
    url: "https://github.com/k-k1/agent-fleet/issues/4#c20", author: {login: "github-actions"}, authorAssociation: "NONE"}]' \
    "$STUB_ISSUE" > "$WORK/i" && mv "$WORK/i" "$STUB_ISSUE"
}
OC_NEXT="$(( ${P_OPENCODE%%.*} + 1 )).0.0"
add_tested opencode "$OC_NEXT"
STUB_LATEST_OPENCODE="$OC_NEXT" run_bump
code_is 0

! grep -qE "^bumped=.*opencode" "$WORK/gh_out" || fail "opencode was bumped across a major"
for l in $(changed_lines); do
  case "$l" in *OPENCODE_VERSION*) fail "OPENCODE_VERSION moved across a major: $l" ;; esac
done
body_has "| opencode | \`$P_OPENCODE\` | \`$OC_NEXT\` | a new major (${P_OPENCODE%%.*} -> ${OC_NEXT%%.*}): the cut-over is manual"
out_has "incomplete=false"

echo "== case 12b: CONTROL -- a newer release of the pin's own major is bumped =="
cp "$ROOT/workspace/Dockerfile" "$DF"
L_OC="${P_OPENCODE%%.*}.99.0"
add_tested opencode "$L_OC"
STUB_LATEST_OPENCODE="$L_OC" run_bump
code_is 0
grep -qE '^bumped=.*opencode' "$WORK/gh_out" || fail "opencode did not bump within its major"
expect_changed "${BUMP_OK[@]}" "${MUSE_OK[@]}" "+ARG OPENCODE_VERSION=$L_OC"

echo "== case 13: a gone fragment is named in the PR body and the issue report, and the bump still happens =="
cp "$ROOT/workspace/Dockerfile" "$DF"
issue_with "$L_MUSE"
muse_serves muse-x86-tampered
STUB_FRAG=missing run_bump
code_is 0
expect_changed "${BUMP_OK[@]}"
out_has "bumped=claude,agy,cursor,kiro"
out_has "fragment_error=false"
grep -qxF "check claude $P_CLAUDE $L_CLAUDE" "$STUB_FRAG_LOG" || fail "the checker was not asked about claude $P_CLAUDE -> $L_CLAUDE"
[ "$(grep -c '^check ' "$STUB_FRAG_LOG")" = 1 ] || fail "only a kind with registry rows is checked: $(cat "$STUB_FRAG_LOG")"
grep -qxF "fragments claude $L_CLAUDE run /login" "$STUB_REPORT_LOG" || fail "the gone fragment was not reported to the issue: $(cat "$STUB_REPORT_LOG")"
body_has "**Upstream message fragments**"
body_has "- \`claude\` \`$L_CLAUDE\`: **\`run /login\` is gone** (was in \`$P_CLAUDE\`; used in errors.go authMarkers)"
body_has "- \`claude\`: \`Re-authenticate\` is unverifiable"
body_hasnt "\`Esc to cancel\` is gone"

echo "== case 13b: CONTROL -- every fragment present: the row is cleared and the body says nothing =="
cp "$ROOT/workspace/Dockerfile" "$DF"
STUB_FRAG=ok run_bump
code_is 0
grep -qxF "fragments-clear claude" "$STUB_REPORT_LOG" || fail "a clean check must clear the issue's row: $(cat "$STUB_REPORT_LOG")"
if grep -q '^fragments ' "$STUB_REPORT_LOG"; then fail "nothing is gone, yet a fragment was reported"; fi
body_hasnt "Upstream message fragments"
out_has "fragment_error=false"

echo "== case 14: a checker that could not run is loud, leaves the issue alone and does not stop the bump =="
cp "$ROOT/workspace/Dockerfile" "$DF"
STUB_FRAG=error run_bump
code_is 0
expect_changed "${BUMP_OK[@]}"
out_has "fragment_error=true"
grep -q '^::error::.*claude' "$WORK/err" || fail "no ::error:: annotation on stderr"
[ ! -s "$STUB_REPORT_LOG" ] || fail "an unknown result must not touch the issue: $(cat "$STUB_REPORT_LOG")"
body_has "**the fragment check could not run** (exit 2): could not fetch @anthropic-ai/claude-code@$P_CLAUDE"

echo "== case 14b: a report that could not be written is loud too =="
cp "$ROOT/workspace/Dockerfile" "$DF"
STUB_FRAG=missing STUB_REPORT_FAIL=1 run_bump
code_is 0
out_has "fragment_error=true"
body_has "**the report to its update issue failed**"
body_has "**\`run /login\` is gone**"

echo "== case 15: a kind with no registry rows is never checked; a kind at its pin is not either =="
cp "$ROOT/workspace/Dockerfile" "$DF"
STUB_FRAG=none run_bump
code_is 0
[ "$(grep -c '^check ' "$STUB_FRAG_LOG")" = 0 ] || fail "checked a kind with no rows"
[ ! -s "$STUB_REPORT_LOG" ] || fail "reported for a kind with no rows"
cp "$ROOT/workspace/Dockerfile" "$DF"
STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_FRAG=missing run_bump
if grep -q '^check ' "$STUB_FRAG_LOG"; then fail "checked claude while it is at its latest"; fi

echo "== case 16: pr-gated watch-only rows (awscli, gh) are bumped with no contract; rtk is still by hand =="
cp "$ROOT/workspace/Dockerfile" "$DF"
# The other kinds are held at their pins, so only the rows under test can move.
L_AWSCLI="$(major_of_v "$P_AWSCLI").999.0"
G_MINOR="$(major_of_v "$P_GH").999.0"
echo asset > "$WORK/asset"
# serve_assets <kind> <version> <url part to leave out, or "">: the per-architecture
# downloads assets_ready asks for, at the URLs the Dockerfile fetches.
serve_assets() {
  local u skip="$3"
  case "$1" in
    awscli) set -- "$@" "https://awscli.amazonaws.com/awscli-exe-linux-x86_64-$2.zip" "https://awscli.amazonaws.com/awscli-exe-linux-aarch64-$2.zip" ;;
    gh)     set -- "$@" "https://github.com/cli/cli/releases/download/v$2/gh_$2_linux_amd64.tar.gz" "https://github.com/cli/cli/releases/download/v$2/gh_$2_linux_arm64.tar.gz" ;;
    glab)   set -- "$@" "https://gitlab.com/api/v4/projects/gitlab-org%2Fcli/packages/generic/glab/$2/glab_$2_linux_amd64.tar.gz" "https://gitlab.com/api/v4/projects/gitlab-org%2Fcli/packages/generic/glab/$2/glab_$2_linux_arm64.tar.gz" ;;
  esac
  shift 3
  for u in "$@"; do
    [ -n "$skip" ] && case "$u" in *"$skip"*) continue ;; esac
    serve "$u" "$WORK/asset"
  done
}
serve_assets awscli "$L_AWSCLI" ""
serve_assets gh "$G_MINOR" ""
STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
  STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
  STUB_LATEST_RTK="9.9.9" STUB_LATEST_AWSCLI="$L_AWSCLI" STUB_LATEST_GH="$G_MINOR" run_bump
code_is 0
expect_changed "+ARG AWSCLI_VERSION=$L_AWSCLI" "+ARG GH_VERSION=$G_MINOR"
out_has "count=2"
out_has "bumped=gh,awscli"
out_has "title=build(workspace): bump gh and awscli CLI pins"
out_has "incomplete=false"
body_has "| awscli | \`$P_AWSCLI\` → \`$L_AWSCLI\` | no contract; \`pr-gated\`: this PR's CI is the gate | version only |"
body_has "| rtk | \`$P_RTK\` | \`9.9.9\` | no contract gates it; bump \`RTK_VERSION\` by hand |"

echo "== case 16a: a new awscli major is left at its pin =="
cp "$ROOT/workspace/Dockerfile" "$DF"
STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
  STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
  STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$P_GH" STUB_LATEST_AWSCLI="3.0.0" run_bump
code_is 0
cmp -s "$ROOT/workspace/Dockerfile" "$DF" || fail "a new awscli major changed the Dockerfile"
out_has "count=0"
body_has "| awscli | \`$P_AWSCLI\` | \`3.0.0\` | a new major ($(major_of_v "$P_AWSCLI") -> 3): the cut-over is manual, never an automatic bump |"

echo "== case 16b: an unreadable pr-gated source leaves only that row; a tested contract kind still moves =="
cp "$ROOT/workspace/Dockerfile" "$DF"
STUB_LATEST_AGY="$P_AGY" STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" \
  STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_MUSE="$P_MUSE" STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$P_GH" \
  STUB_LATEST_AWSCLI="$L_AWSCLI" STUB_FAIL=awscli run_bump
code_is 0
expect_changed "+ARG CLAUDE_CODE_VERSION=$L_CLAUDE"
out_has "incomplete=false"
out_has "bumped=claude"
out_has "unreadable=awscli"
body_has "| awscli | \`$P_AWSCLI\` | \`?\` | its release source could not be read |"

echo "== case 16c: a release missing its arm64 asset is left at its pin =="
cp "$ROOT/workspace/Dockerfile" "$DF"
A_NOARM="$(major_of_v "$P_AWSCLI").998.0"
serve_assets awscli "$A_NOARM" aarch64
STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
  STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
  STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$P_GH" STUB_LATEST_AWSCLI="$A_NOARM" run_bump
code_is 0
cmp -s "$ROOT/workspace/Dockerfile" "$DF" || fail "a release without its arm64 asset was bumped"
out_has "count=0"
body_has "| awscli | \`$P_AWSCLI\` | \`$A_NOARM\` | a release asset is not there yet: https://awscli.amazonaws.com/awscli-exe-linux-aarch64-$A_NOARM.zip |"

echo "== case 16d: a 0.x minor of a pr-gated row is a new line; a 0.x patch is bumped =="
cp "$ROOT/workspace/Dockerfile" "$DF"
B_LINE="$(printf '%s' "$P_BKT" | cut -d. -f1-2)"
B_MINOR="0.$(( $(printf '%s' "$P_BKT" | cut -d. -f2) + 1 )).0"
STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
  STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
  STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$P_GH" STUB_LATEST_BKT="$B_MINOR" run_bump
code_is 0
out_has "count=0"
body_has "| bkt | \`$P_BKT\` | \`$B_MINOR\` | a new major ($B_LINE -> ${B_MINOR%.*}): the cut-over is manual, never an automatic bump |"
B_PATCH="$B_LINE.99"
B_TAG="$(printf '%040d' 1)"
B_COMMIT="$(printf '%040d' 2)"
# bkt is built from source, so the bump reads the tag's commit. An annotated tag lists the tag
# object and the peeled commit; the commit is what the build compares.
printf '%s\trefs/tags/v%s\n%s\trefs/tags/v%s^{}\n' "$B_TAG" "$B_PATCH" "$B_COMMIT" "$B_PATCH" > "$WORK/refs"
run_bkt() {
  STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
    STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
    STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$P_GH" STUB_LATEST_BKT="$1" run_bump
}
run_bkt "$B_PATCH"
code_is 0
expect_changed "+ARG BKT_COMMIT=$B_COMMIT" "+ARG BKT_VERSION=$B_PATCH"
body_has "| bkt | \`$P_BKT\` → \`$B_PATCH\` | no contract; \`pr-gated\`: this PR's CI is the gate | built from source; \`BKT_COMMIT\` is the tag's commit |"
# A lightweight tag lists the commit alone.
cp "$ROOT/workspace/Dockerfile" "$DF"
printf '%s\trefs/tags/v%s\n' "$B_COMMIT" "$B_PATCH" > "$WORK/refs"
run_bkt "$B_PATCH"
code_is 0
expect_changed "+ARG BKT_COMMIT=$B_COMMIT" "+ARG BKT_VERSION=$B_PATCH"

echo "== case 16f: a bkt release whose tag cannot be resolved leaves both pins =="
cp "$ROOT/workspace/Dockerfile" "$DF"
B_NOTAG="$B_LINE.98"
: > "$WORK/refs"
run_bkt "$B_NOTAG"
code_is 0
cmp -s "$ROOT/workspace/Dockerfile" "$DF" || fail "a bkt release without its tag was bumped"
body_has "| bkt | \`$P_BKT\` | \`$B_NOTAG\` | there is no tag v$B_NOTAG |"
STUB_GIT_FAIL=1 run_bkt "$B_NOTAG"
code_is 0
cmp -s "$ROOT/workspace/Dockerfile" "$DF" || fail "an unreadable bkt tag was bumped"
body_has "| bkt | \`$P_BKT\` | \`$B_NOTAG\` | could not read the tag v$B_NOTAG |"
out_has "unreadable=bkt"

echo "== case 16h: glab is bumped once both archives and their checksums.txt lines are published =="
cp "$ROOT/workspace/Dockerfile" "$DF"
GL_NEW="$(major_of_v "$P_GLAB").999.0"
serve_assets glab "$GL_NEW" ""
# glab_sums <version> [arch to leave out]: the checksums.txt the glab build reads.
glab_sums() {
  local a
  for a in amd64 arm64; do
    [ "$a" = "${2:-}" ] || printf '%064d  glab_%s_linux_%s.tar.gz\n' 0 "$1" "$a"
  done > "$WORK/sums"
  serve "https://gitlab.com/api/v4/projects/gitlab-org%2Fcli/packages/generic/glab/$1/checksums.txt" "$WORK/sums"
}
glab_sums "$GL_NEW"
STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
  STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
  STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$P_GH" STUB_LATEST_GLAB="$GL_NEW" run_bump
code_is 0
expect_changed "+ARG GLAB_VERSION=$GL_NEW"
out_has "bumped=glab"

echo "== case 16i: a glab release whose checksums.txt lacks the arm64 line is left at its pin =="
cp "$ROOT/workspace/Dockerfile" "$DF"
GL_NOSUM="$(major_of_v "$P_GLAB").998.0"
serve_assets glab "$GL_NOSUM" ""
glab_sums "$GL_NOSUM" arm64
STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
  STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
  STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$P_GH" STUB_LATEST_GLAB="$GL_NOSUM" run_bump
code_is 0
cmp -s "$ROOT/workspace/Dockerfile" "$DF" || fail "a glab release without its arm64 checksum was bumped"
body_has "| glab | \`$P_GLAB\` | \`$GL_NOSUM\` | checksums.txt has no single sha256 line for glab_${GL_NOSUM}_linux_arm64.tar.gz |"

echo "== case 16g: an asset probe that times out is 'could not tell': left, and reported as unreadable =="
cp "$ROOT/workspace/Dockerfile" "$DF"
STUB_CURL_HANG=aarch64 STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
  STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
  STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$P_GH" STUB_LATEST_AWSCLI="$L_AWSCLI" run_bump
code_is 0
cmp -s "$ROOT/workspace/Dockerfile" "$DF" || fail "a timed-out asset probe still bumped awscli"
out_has "incomplete=false"
out_has "unreadable=awscli"
body_has "| awscli | \`$P_AWSCLI\` | \`$L_AWSCLI\` | could not check a release asset: https://awscli.amazonaws.com/awscli-exe-linux-aarch64-$L_AWSCLI.zip |"

echo "== case 16e: a pr-gated release that is not a plain x.y.z is left, and says so =="
cp "$ROOT/workspace/Dockerfile" "$DF"
STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
  STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
  STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$G_MINOR-rc1" run_bump
code_is 0
out_has "count=0"
STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
  STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
  STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="v$G_MINOR/preview" run_bump
code_is 0
body_has "| gh | \`$P_GH\` | \`v$G_MINOR/preview\` | not a plain x.y.z"
STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
  STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
  STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$G_MINOR-rc1" run_bump
body_has "| gh | \`$P_GH\` | \`$G_MINOR-rc1\` | not a plain x.y.z, which is all a pr-gated bump takes; check the tag, the asset names and what the binary prints, and adjust the Dockerfile install and the L1 version check with \`GH_VERSION\` by hand |"

STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
  STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
  STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$P_GH" STUB_LATEST_BKT="$P_BKT-hotfix" run_bump
code_is 0
body_has "by hand, moving \`BKT_COMMIT\` to that tag's commit (the image build fails otherwise) |"

echo "== case 17: gcloud needs both archives and bumps the companion files with the pin =="
L_GCLOUD="$(( ${P_GCLOUD%%.*} + 1 )).0.0"
gcloud_base="https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/google-cloud-cli-$L_GCLOUD-linux"
sdk=google-cloud-sdk
mkdir -p "$WORK/sdk/$sdk/data/cli" "$WORK/sdk/$sdk/bin"
cat > "$WORK/sdk/$sdk/data/cli/gcloud_completions.py" <<'PY'
raise RuntimeError("The generator must read the tree without executing the module")
STATIC_COMPLETION_CLI_TREE = {}
STATIC_COMPLETION_CLI_TREE: dict = {"commands": {"test": {"commands": {"list": {}}}}}
PY
printf '%s\n' "$L_GCLOUD" > "$WORK/sdk/$sdk/VERSION"
printf 'arm64 fixture\n' > "$WORK/sdk/$sdk/bin/gcloud"
tar -czf "$WORK/gcloud-x86_64.tgz" -C "$WORK/sdk" "$sdk/VERSION" "$sdk/data/cli/gcloud_completions.py"
tar -czf "$WORK/gcloud-arm.tgz" -C "$WORK/sdk" "$sdk/VERSION" "$sdk/bin/gcloud"
printf 'STATIC_COMPLETION_CLI_TREE = {}\n' > "$WORK/sdk/$sdk/data/cli/gcloud_completions.py"
tar -czf "$WORK/gcloud-no-commands.tgz" -C "$WORK/sdk" "$sdk/VERSION" "$sdk/data/cli/gcloud_completions.py"
printf '%s\n' "$P_GCLOUD" > "$WORK/sdk/$sdk/VERSION"
tar -czf "$WORK/gcloud-old-arm.tgz" -C "$WORK/sdk" "$sdk/VERSION" "$sdk/bin/gcloud"
serve "$gcloud_base-x86_64.tar.gz" "$WORK/gcloud-x86_64.tgz"

run_gcloud_bump() {
  STUB_LATEST_CLAUDE="${1:-$P_CLAUDE}" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
    STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
    STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$P_GH" STUB_LATEST_GCLOUD="$L_GCLOUD" run_bump
}

cp "$ROOT/workspace/Dockerfile" "$DF"
for page in "${IMAGE_PAGES[@]}"; do cp "$ROOT/$page" "$IMAGE_ROOT/$page"; done
gcloud_files=(workspace/Dockerfile "$GCLOUD_COMMANDS" "${IMAGE_PAGES[@]}")
expect_gcloud_unchanged() {
  for f in "${gcloud_files[@]}"; do
    cmp -s "$ROOT/$f" "$IMAGE_ROOT/$f" || fail "a refused gcloud bump altered $f"
  done
}

run_gcloud_bump
code_is 0
out_has "count=0"
body_has "a release asset is not there yet: $gcloud_base-arm.tar.gz"
expect_gcloud_unchanged

serve "$gcloud_base-arm.tar.gz" "$WORK/gcloud-arm.tgz"
STUB_CURL_HANG=-linux-arm run_gcloud_bump
code_is 0
out_has "unreadable=gcloud"
expect_gcloud_unchanged

serve "$gcloud_base-x86_64.tar.gz" "$WORK/gcloud-arm.tgz"
run_gcloud_bump
code_is 0
out_has "count=0"
body_has "could not extract the gcloud completion tree"
expect_gcloud_unchanged

serve "$gcloud_base-x86_64.tar.gz" "$WORK/gcloud-no-commands.tgz"
issue_with "$L_MUSE"
run_gcloud_bump "$L_CLAUDE"
code_is 0
out_has "bumped=claude"
out_has "incomplete=false"
body_has "could not generate the gcloud command table"
expect_changed "+ARG CLAUDE_CODE_VERSION=$L_CLAUDE"
cmp -s "$ROOT/$GCLOUD_COMMANDS" "$IMAGE_ROOT/$GCLOUD_COMMANDS" || fail "a refused gcloud bump changed its table"
cp "$ROOT/workspace/Dockerfile" "$DF"
for page in "${IMAGE_PAGES[@]}"; do cp "$ROOT/$page" "$IMAGE_ROOT/$page"; done

serve "$gcloud_base-x86_64.tar.gz" "$WORK/gcloud-x86_64.tgz"
serve "$gcloud_base-arm.tar.gz" "$WORK/asset"
run_gcloud_bump
code_is 0
out_has "count=0"
body_has "could not read VERSION from google-cloud-cli-$L_GCLOUD-linux-arm.tar.gz"
expect_gcloud_unchanged

serve "$gcloud_base-arm.tar.gz" "$WORK/gcloud-old-arm.tgz"
run_gcloud_bump
code_is 0
out_has "count=0"
body_has "google-cloud-cli-$L_GCLOUD-linux-arm.tar.gz does not contain gcloud $L_GCLOUD"
expect_gcloud_unchanged

serve "$gcloud_base-arm.tar.gz" "$WORK/gcloud-arm.tgz"
# Fail staging the last reference after the command table and English page were staged.
ja_page="$IMAGE_ROOT/${IMAGE_PAGES[1]}"
mv "$ja_page" "$WORK/saved-ja.md"
run_gcloud_bump
code_is 1
mv "$WORK/saved-ja.md" "$ja_page"
expect_gcloud_unchanged
[ -z "$(find "$IMAGE_ROOT" -name '.cli-pin-bump.*' -print)" ] || fail "a staged file was left behind"

run_gcloud_bump
code_is 0
out_has "bumped=gcloud"
out_has "incomplete=false"
body_has "| gcloud | \`$P_GCLOUD\` → \`$L_GCLOUD\`"
expect_changed "+ARG GCLOUD_VERSION=$L_GCLOUD" \
  "+ARG GCLOUD_SHA256_X64=$(sha256 "$WORK/gcloud-x86_64.tgz")" \
  "+ARG GCLOUD_SHA256_ARM64=$(sha256 "$WORK/gcloud-arm.tgz")"
printf '# gcloud %s\ntest list\n' "$L_GCLOUD" > "$WORK/expected-commands"
gzip -dc "$IMAGE_ROOT/$GCLOUD_COMMANDS" > "$WORK/commands"
cmp -s "$WORK/expected-commands" "$WORK/commands" || fail "gcloud command table differs"
python3 "$ROOT/scripts/workspace_image.py" --check --root "$IMAGE_ROOT"
for page in "${IMAGE_PAGES[@]}"; do
  grep -F "Google Cloud CLI (\`gcloud\`)" "$IMAGE_ROOT/$page" > "$WORK/gcloud-row"
  grep -Fq "| \`$L_GCLOUD\` | [Apache-2.0]($gcloud_base-x86_64.tar.gz) |" "$WORK/gcloud-row" ||
    fail "gcloud version or license link is stale in $page"
done

for f in "${gcloud_files[@]}"; do sha256 "$IMAGE_ROOT/$f"; done > "$WORK/gcloud-before"
STUB_CURL_HANG=google-cloud-cli run_gcloud_bump
code_is 0
out_has "count=0"
out_has "unreadable="
for f in "${gcloud_files[@]}"; do sha256 "$IMAGE_ROOT/$f"; done > "$WORK/gcloud-after"
cmp -s "$WORK/gcloud-before" "$WORK/gcloud-after" || fail "the second gcloud run changed files"

echo "== Grok pins change only after both unified artifacts match their published digests =="
cp "$ROOT/workspace/Dockerfile" "$DF"
for page in "${IMAGE_PAGES[@]}"; do cp "$ROOT/$page" "$IMAGE_ROOT/$page"; done
L_GROK=2.99.1
grok_base="https://x.ai/cli/unified/agent-host-$L_GROK-linux"
for arch in x86_64 aarch64; do
  printf 'grok fixture %s\n' "$arch" > "$WORK/grok-$arch"
  sha256 "$WORK/grok-$arch" > "$WORK/grok-$arch.sha256"
  serve "$grok_base-$arch" "$WORK/grok-$arch"
  serve "$grok_base-$arch.sha256" "$WORK/grok-$arch.sha256"
done
jq --arg b "<!-- cli-release-state tested grok=$L_GROK -->" \
  '.comments += [{body: $b, author: {login: "github-actions"}, authorAssociation: "NONE"}]' \
  "$STUB_ISSUE" > "$WORK/grok-issue.json"
mv "$WORK/grok-issue.json" "$STUB_ISSUE"
run_grok_bump() {
  STUB_LATEST_CLAUDE="$P_CLAUDE" STUB_LATEST_CODEX="$P_CODEX" STUB_LATEST_AGY="$P_AGY" \
    STUB_LATEST_CURSOR="$P_CURSOR" STUB_LATEST_KIRO="$P_KIRO" STUB_LATEST_MUSE="$P_MUSE" \
    STUB_LATEST_RTK="$P_RTK" STUB_LATEST_GH="$P_GH" STUB_LATEST_GROK="$L_GROK" run_bump
}
serve "$grok_base-aarch64" "$WORK/grok-x86_64"
run_grok_bump
code_is 0
out_has "count=0"
body_has "the Grok aarch64 binary did not match its published checksum"
expect_changed
serve "$grok_base-aarch64" "$WORK/grok-aarch64"
run_grok_bump
code_is 0
out_has "bumped=grok"
expect_changed "+ARG GROK_VERSION=$L_GROK" \
  "+ARG GROK_SHA256_X64=$(sha256 "$WORK/grok-x86_64")" \
  "+ARG GROK_SHA256_ARM64=$(sha256 "$WORK/grok-aarch64")"

echo "OK: cli-pin-bump.sh bumps tested and eligible pr-gated kinds, refuses bad assets, and is idempotent"
