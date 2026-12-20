#!/usr/bin/env bash
# Rewrite the agent-CLI pins in workspace/Dockerfile for every kind whose latest release
# has passed its contract, and write the evidence for the bump PR.
#
#   deploy/local/cli-pin-bump.sh
#
# cli-pin-bump.yml calls this and does nothing else to the tree; the decision lives here
# so that deploy/local/cli-pin-bump-stub-test.sh can walk it (there is no `act`).
#
# ## Which kinds
#
# A kind is bumped only when its pin differs from the public latest AND the release-state
# issue records `tested=<latest>`. Every contract writes `tested` only after a passing
# `latest` run (never for a pinned-version run), so `tested == latest` means "a contract
# ran this exact version and passed". Anything short of that stays at its pin and is
# listed in the PR body with the reason. For claude, `tested` comes from
# claude-tui-contract.yml, which drives the real TUI against internal/tmuxx's footer and
# spinner detection, which internal/tmuxx/testdata/footers/SOURCE.txt documents.
#
# The gate is deliberately equality, never a version comparison (cursor's dates and
# muse's build ids do not order like semver). The cost: when a kind publishes again
# before its bump is merged, it drops out of the PR until its contract passes on the new
# latest, which the watcher dispatches the same day. With nothing left to bump the
# workflow closes an open bump PR rather than leave versions that are no longer latest.
#
# A watch-only row (no contract: rtk, gh, the image tools) has no `tested` to gate on, so
# it is listed as drifting and bumped by hand. The exception is a row flagged `pr-gated`
# in the manifest: its pin moves to latest with no contract, and the gate is the bump PR's
# own CI (e2e.yml's L1 checks the installed version against the pin) before a person
# merges it. For a tool with checksum pins, the bump must resolve those too.
#
# ## Upstream message fragments
#
# For every kind whose pin is behind (tested or not, bumped or not), cli-fragment-check.sh
# looks for the text Agent Fleet matches on (cli-message-fragments.txt) in the pinned and
# the latest package. A fragment that was there and is gone is written into the kind's
# update issue (cli-contract-report.sh fragments; cleared when none is gone) and into the
# PR body, by name. It never holds a bump back: it is a place to look, not a verdict.
# A checker that could not run (no download, no unpack, nothing matched even in the pinned
# version) is not an empty result: it is written to the PR body and stderr, sets
# `fragment_error=true` and leaves the issue as it was, and the workflow fails its last
# step on it after the PR has been opened, so the other steps still run.
#
# ## Checksums
#
# The binary kinds pin a sha256 per architecture, taken from the same sources the
# Dockerfile's comments name:
#   agy     per-arch manifest (version, versioned URL, sha512); both archives are
#           downloaded, checked against the sha512, and hashed to sha256. The release
#           build id comes out of the URL, which must be the one the Dockerfile builds.
#   kiro    the stable manifest's sha256 for the two zips the Dockerfile fetches; the
#           x86_64 zip is downloaded and must hash to the manifest's value.
#   muse    the versioned release manifest's `artifacts.*.checksum`; the x86 artifact is
#           downloaded and must hash to it.
#   cursor  upstream publishes no checksum, so both tarballs are downloaded and hashed
#           (trust on first use, exactly as the manual procedure was).
#   gcloud both versioned archives are downloaded and hashed. The x86_64 completion
#          tree also supplies the command table used by cloudruns.
#   bkt     built from source in the image, so it pins the tag's commit (`git ls-remote`,
#           the peeled one for an annotated tag) instead of a download's checksum.
# A mismatch, a manifest for another version, or a value that is not a sha256 leaves that
# kind out; it never aborts the others. A source that could not be READ is different: it
# says nothing about the release, so the run reports `incomplete=true` and the workflow
# leaves the branch and PR alone rather than dropping a kind over a network blip.
#
# ## Guarantees
#
# - Only the `ARG` lines of the bumped kinds change in the Dockerfile. The edit is
#   checked line by line, and the generated files are prepared before replacing it.
# - A second run changes nothing (the pins then equal latest).
# - A generation failure leaves the files untouched. The Dockerfile is published last
#   so its new pin cannot take effect before the files that depend on it are in place.
#
# ## Environment
#
#   BUMP_ROOT      tree to update (default: this repository)
#   DOCKERFILE     file to rewrite (default: $BUMP_ROOT/workspace/Dockerfile)
#   DRIFT_CHECK    the latest-version source (default: cli-drift-check.sh)
#   RELEASE_STATE  the `tested` source (default: cli-release-state.sh)
#   BODY_FILE      where the PR body is written (default: none)
#   FRAGMENT_CHECK the message-fragment checker (default: cli-fragment-check.sh)
#   REPORT         the red-contracts section owner (default: cli-contract-report.sh)
#   GITHUB_OUTPUT  count=, bumped=, title=, edit_id=, incomplete=, fragment_error=
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
BUMP_ROOT="${BUMP_ROOT:-$ROOT}"
DOCKERFILE="${DOCKERFILE:-$BUMP_ROOT/workspace/Dockerfile}"
DRIFT_CHECK="${DRIFT_CHECK:-$HERE/cli-drift-check.sh}"
RELEASE_STATE="${RELEASE_STATE:-$HERE/cli-release-state.sh}"
BODY_FILE="${BODY_FILE:-}"
FRAGMENT_CHECK="${FRAGMENT_CHECK:-$HERE/cli-fragment-check.sh}"
REPORT="${REPORT:-$HERE/cli-contract-report.sh}"
OUT="${GITHUB_OUTPUT:-/dev/null}"

# shellcheck source=cli-manifest.sh
. "$HERE/cli-manifest.sh"
manifest_load || exit 1
# kind|version ARG|contract workflow: every manifest row with a contract, and every
# pr-gated row (contract `-`).
KINDS=()
# Drift rows that are not automated at all (no contract gates them), and why.
UNAUTOMATED=()
for _n in "${M_NAMES[@]}"; do
  if [ "${M_contract[$_n]}" = - ] && manifest_has_flag "$_n" pr-gated; then
    KINDS+=("$_n|${M_arg[$_n]}|-")
  elif [ "${M_contract[$_n]}" = - ]; then
    UNAUTOMATED+=("$_n|no contract gates it; bump \`${M_arg[$_n]}\` by hand")
  else
    KINDS+=("$_n|${M_arg[$_n]}|${M_contract[$_n]}")
  fi
done

CURL=(curl -fsSL --retry 3 --retry-delay 2 --retry-all-errors --max-time 600)
VALUE_RE='^[0-9A-Za-z._+-]+$'
SHA256_RE='^[0-9a-f]{64}$'
COMMIT_RE='^[0-9a-f]{40}$'

WORK="$(mktemp -d)"
staged_files=() targets=()
trap 'rm -rf "$WORK"; rm -f -- "${staged_files[@]}"' EXIT

GCLOUD_COMMANDS=workspace/agent/internal/cloudruns/gcloud_commands.txt.gz
IMAGE_PAGES=(guide/ref/workspace-image.md guide/ref/workspace-image.ja.md)

die() { echo "cli-pin-bump: $*" >&2; exit 1; }


# The single value of `ARG <name>=`, or failure when it is absent or appears twice: a
# second definition would make "the pin" ambiguous and the rewrite would miss one.
arg_value() {
  local n
  n="$(awk -v k="ARG $1=" 'index($0, k) == 1 { c++ } END { print c + 0 }' "$DOCKERFILE")"
  [ "$n" = 1 ] || return 1
  awk -v k="ARG $1=" 'index($0, k) == 1 { print substr($0, length(k) + 1) }' "$DOCKERFILE"
}

[ -f "$DOCKERFILE" ] || die "no Dockerfile at $DOCKERFILE"

# --- latest and tested ---------------------------------------------------------------

set +e
GITHUB_OUTPUT="$WORK/latest" GITHUB_STEP_SUMMARY=/dev/null "$DRIFT_CHECK" > "$WORK/drift.txt" 2>&1
drift_rc=$?
set -e
case "$drift_rc" in
  0|1) ;;
  *) cat "$WORK/drift.txt" >&2; die "the drift check could not read any release source (exit $drift_rc)" ;;
esac
out_value() { sed -n "s/^$1=//p" "$WORK/latest" | tail -1; }
FAILED="$(out_value failed)"

# --- per-kind resolution -------------------------------------------------------------
#
# Each resolver fills NEW (ARG -> value) for one kind, or prints a reason and fails. They
# only read and download; nothing touches the Dockerfile until every kind is decided.
declare -A NEW=()

fetch() { "${CURL[@]}" "$1" -o "$2" 2>/dev/null; }
sha256_of() { sha256sum "$1" | awk '{ print $1 }'; }

resolve_npm() { NEW[$1]="$2"; }

# assets_ready <pr-gated kind> <version>: every per-architecture download the Dockerfile
# makes for that version answers, using the Dockerfile's own URLs. A release is often
# published before all its assets are uploaded, and the PR's CI never fetches arm64. A
# flagged tool with no recipe here is refused, so flagging one means writing its URLs.
# probe <url> [file] [max seconds]: 0 = answers (the body goes to file, else a HEAD request), 1 = the
# release lacks it (404 / 410), 2 = could not tell (timeout, 5xx, network). No retry inside
# curl and an outer timeout: a slow or rate-limiting host (Retry-After waits outside
# --max-time) must cost this row its bump, not the 30-minute job; the next run retries.
probe() {
  local code rc=0 max_time="${3:-30}"
  local args=(-sSL --proto '=https' --proto-redir '=https' --connect-timeout 10 -w '%{http_code}')
  # `|| rc=$?`, not set +e/-e: the caller may be running with errexit off on purpose.
  if [ -n "${2:-}" ]; then
    code="$(timeout "$((max_time + 10))" curl "${args[@]}" --max-time "$max_time" -o "$2" "$1" 2>/dev/null)" || rc=$?
  else
    code="$(timeout 40 curl "${args[@]}" --max-time 30 -I -o /dev/null "$1" 2>/dev/null)" || rc=$?
  fi
  [ "$rc" = 0 ] || return 2
  case "$code" in 2??) return 0 ;; 404|410) return 1 ;; *) return 2 ;; esac
}

# assets_ready <kind> <version>: 0 ready, 1 refused (printed why), 2 could not tell.
assets_ready() {
  local kind="$1" v="$2" url urls=() a base
  case "$kind" in
    awscli)      urls=("https://awscli.amazonaws.com/awscli-exe-linux-x86_64-$v.zip"
                       "https://awscli.amazonaws.com/awscli-exe-linux-aarch64-$v.zip") ;;
    gcloud)      base="https://dl.google.com/dl/cloudsdk/channels/rapid/downloads"
                 urls=("$base/google-cloud-cli-$v-linux-x86_64.tar.gz"
                       "$base/google-cloud-cli-$v-linux-arm.tar.gz") ;;
    gh)          urls=("https://github.com/cli/cli/releases/download/v$v/gh_${v}_linux_amd64.tar.gz"
                       "https://github.com/cli/cli/releases/download/v$v/gh_${v}_linux_arm64.tar.gz") ;;
    bkt)         return 0 ;;  # built from source: it downloads no asset, and resolve_bkt reads the tag
    glab)        base="https://gitlab.com/api/v4/projects/gitlab-org%2Fcli/packages/generic/glab/$v"
                 urls=("$base/glab_${v}_linux_amd64.tar.gz"
                       "$base/glab_${v}_linux_arm64.tar.gz") ;;
    mcp_grafana) urls=("https://github.com/grafana/mcp-grafana/releases/download/v$v/mcp-grafana_Linux_x86_64.tar.gz"
                       "https://github.com/grafana/mcp-grafana/releases/download/v$v/mcp-grafana_Linux_arm64.tar.gz") ;;
    confluence)  return 0 ;;  # an npm package: one tarball for every architecture
    *) echo "no per-architecture asset check for $kind in cli-pin-bump.sh"; return 1 ;;
  esac
  local prc
  for url in "${urls[@]}"; do
    if [ "$kind" = gcloud ]; then
      # Use the same downloads for readiness, pinning and command generation.
      probe "$url" "$WORK/${url##*/}" 180 && prc=0 || prc=$?
    else
      probe "$url" && prc=0 || prc=$?
    fi
    case "$prc" in
      0) ;;
      1) echo "a release asset is not there yet: $url"; return 1 ;;
      *) echo "could not check a release asset: $url"; return 2 ;;
    esac
  done
  # The glab build checks its tarball against the release's checksums.txt and needs exactly
  # one line per asset name; count them the way it does, then check that line's hash.
  if [ "$kind" = glab ]; then
    url="$base/checksums.txt"
    probe "$url" "$WORK/glab-sums" && prc=0 || prc=$?
    case "$prc" in
      0) ;;
      1) echo "a release asset is not there yet: $url"; return 1 ;;
      *) echo "could not check a release asset: $url"; return 2 ;;
    esac
    for a in "glab_${v}_linux_amd64.tar.gz" "glab_${v}_linux_arm64.tar.gz"; do
      awk -v a="$a" '$2 == a { n++; h = $1 } END { exit !(n == 1 && h ~ /^[0-9a-f]{64}$/) }' "$WORK/glab-sums" ||
        { echo "checksums.txt has no single sha256 line for $a"; return 1; }
    done
  fi
}

# resolve_bkt <version>: the commit of tag v<version>, which the image's bktbuild stage compares.
# 0 resolved, 1 refused (printed why), 2 could not tell.
resolve_bkt() {
  local v="$1" refs commit
  refs="$(timeout 60 git ls-remote https://github.com/avivsinai/bitbucket-cli.git "refs/tags/v$v" "refs/tags/v$v^{}" 2>/dev/null)" ||
    { echo "could not read the tag v$v"; return 2; }
  # An annotated tag lists its own object and, under `^{}`, the commit a clone checks out.
  commit="$(awk -v r="refs/tags/v$v" '$2 == r { c = $1 } $2 == r "^{}" { p = $1 } END { print p == "" ? c : p }' <<< "$refs")"
  [[ "$commit" =~ $COMMIT_RE ]] || { echo "there is no tag v$v"; return 1; }
  NEW[BKT_COMMIT]="$commit"
}

resolve_gcloud() {
  local v="$1" sdk=google-cloud-sdk member x64 arm64 archive version x64_sha arm64_sha
  member="$sdk/data/cli/gcloud_completions.py"
  x64="$WORK/google-cloud-cli-$v-linux-x86_64.tar.gz"
  arm64="$WORK/google-cloud-cli-$v-linux-arm.tar.gz"
  for archive in "$x64" "$arm64"; do
    version="$(tar -xOzf "$archive" "$sdk/VERSION")" ||
      { echo "could not read VERSION from ${archive##*/}"; return 1; }
    [ "$version" = "$v" ] ||
      { echo "${archive##*/} does not contain gcloud $v"; return 1; }
  done
  mkdir -p "$WORK/$(dirname "$member")" "$WORK/$(dirname "$GCLOUD_COMMANDS")" ||
    { echo "could not prepare the gcloud command table directory"; return 1; }
  tar -xOzf "$x64" "$member" > "$WORK/$member" ||
    { echo "could not extract the gcloud completion tree"; return 1; }
  python3 -I "$ROOT/$(dirname "$GCLOUD_COMMANDS")/gen_gcloud_commands.py" \
    "$WORK/$sdk" "$v" "$WORK/$GCLOUD_COMMANDS" > /dev/null ||
    { echo "could not generate the gcloud command table"; return 1; }
  if ! x64_sha="$(sha256_of "$x64")" || ! arm64_sha="$(sha256_of "$arm64")" ||
     ! [[ "$x64_sha" =~ $SHA256_RE && "$arm64_sha" =~ $SHA256_RE ]]; then
    echo "could not compute both gcloud archive checksums"
    return 1
  fi
  NEW[GCLOUD_SHA256_X64]="$x64_sha"
  NEW[GCLOUD_SHA256_ARM64]="$arm64_sha"
}

resolve_agy() { # resolve_agy <version>
  local v="$1" arch dir key url sha512 got build="" b
  for arch in amd64 arm64; do
    case "$arch" in
      amd64) dir="linux-x64/cli_linux_x64.tar.gz";   key=AGY_SHA256_X64 ;;
      arm64) dir="linux-arm/cli_linux_arm64.tar.gz"; key=AGY_SHA256_ARM64 ;;
    esac
    fetch "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_$arch.json" "$WORK/agy-$arch.json" ||
      { echo "the $arch manifest could not be read"; return 2; }
    [ "$(jq -r '.version // empty' "$WORK/agy-$arch.json")" = "$v" ] ||
      { echo "the $arch manifest no longer names $v"; return 1; }
    url="$(jq -r '.url // empty' "$WORK/agy-$arch.json")"
    sha512="$(jq -r '.sha512 // empty' "$WORK/agy-$arch.json")"
    b="$(sed -n "s|^https://storage.googleapis.com/antigravity-public/antigravity-cli/$v-\([0-9][0-9]*\)/$dir\$|\1|p" <<< "$url")"
    [ -n "$b" ] || { echo "the $arch manifest URL is not the one the Dockerfile builds: $url"; return 1; }
    [ -z "$build" ] || [ "$build" = "$b" ] || { echo "the two manifests name different builds ($build, $b)"; return 1; }
    build="$b"
    fetch "$url" "$WORK/agy-$arch.tgz" || { echo "the $arch archive could not be downloaded"; return 2; }
    got="$(sha512sum "$WORK/agy-$arch.tgz" | awk '{ print $1 }')"
    [ -n "$sha512" ] && [ "$got" = "$sha512" ] ||
      { echo "the $arch archive does not match the manifest's sha512"; return 1; }
    NEW[$key]="$(sha256_of "$WORK/agy-$arch.tgz")"
  done
  NEW[AGY_VERSION]="$v"
  NEW[AGY_RELEASE_BUILD]="$build"
}

resolve_cursor() {
  local v="$1" arch key
  for arch in x64 arm64; do
    case "$arch" in x64) key=CURSOR_SHA256_X64 ;; arm64) key=CURSOR_SHA256_ARM64 ;; esac
    fetch "https://downloads.cursor.com/lab/$v/linux/$arch/agent-cli-package.tar.gz" "$WORK/cursor-$arch.tgz" ||
      { echo "the $arch tarball could not be downloaded"; return 2; }
    NEW[$key]="$(sha256_of "$WORK/cursor-$arch.tgz")"
  done
  NEW[CURSOR_VERSION]="$v"
}

resolve_grok() {
  local v="$1" arch key url sum
  for arch in x86_64 aarch64; do
    case "$arch" in x86_64) key=GROK_SHA256_X64 ;; aarch64) key=GROK_SHA256_ARM64 ;; esac
    url="https://x.ai/cli/unified/agent-host-$v-linux-$arch"
    fetch "$url.sha256" "$WORK/grok-$arch.sha256" ||
      { echo "the Grok $arch checksum could not be downloaded"; return 2; }
    sum="$(awk 'NR==1 {print $1}' "$WORK/grok-$arch.sha256")"
    [[ "$sum" =~ ^[a-f0-9]{64}$ ]] ||
      { echo "the Grok $arch checksum has an unexpected format"; return 1; }
    fetch "$url" "$WORK/grok-$arch" ||
      { echo "the Grok $arch binary could not be downloaded"; return 2; }
    [ "$(sha256_of "$WORK/grok-$arch")" = "$sum" ] ||
      { echo "the Grok $arch binary did not match its published checksum"; return 1; }
    NEW[$key]="$sum"
  done
  NEW[GROK_VERSION]="$v"
}

resolve_kiro() {
  local v="$1" x64 arm64 got
  fetch "https://prod.download.cli.kiro.dev/stable/latest/manifest.json" "$WORK/kiro.json" ||
    { echo "the manifest could not be read"; return 2; }
  [ "$(jq -r '.version // empty' "$WORK/kiro.json")" = "$v" ] ||
    { echo "the manifest no longer names $v"; return 1; }
  x64="$(jq -r --arg d "$v/kirocli-x86_64-linux.zip" '[.packages[]? | select(.download == $d) | .sha256] | first // empty' "$WORK/kiro.json")"
  arm64="$(jq -r --arg d "$v/kirocli-aarch64-linux-musl.zip" '[.packages[]? | select(.download == $d) | .sha256] | first // empty' "$WORK/kiro.json")"
  [ -n "$x64" ] && [ -n "$arm64" ] || { echo "the manifest lacks one of the two zips the Dockerfile fetches"; return 1; }
  fetch "https://prod.download.cli.kiro.dev/stable/$v/kirocli-x86_64-linux.zip" "$WORK/kiro-x64.zip" ||
    { echo "the x86_64 zip could not be downloaded"; return 2; }
  got="$(sha256_of "$WORK/kiro-x64.zip")"
  [ "$got" = "$x64" ] || { echo "the x86_64 zip hashes to $got, the manifest says $x64"; return 1; }
  NEW[KIRO_VERSION]="$v"; NEW[KIRO_SHA256_X64]="$x64"; NEW[KIRO_SHA256_ARM64]="$arm64"
}

resolve_muse() {
  local v="$1" base x64 arm64 got
  base="https://lookaside.facebook.com/lookaside/muse/download/?channel=muse&version=$v"
  fetch "$base&file=manifest.json" "$WORK/muse.json" || { echo "the release manifest could not be read"; return 2; }
  x64="$(jq -r '.artifacts.x86_linux.checksum // empty' "$WORK/muse.json")"
  arm64="$(jq -r '.artifacts.aarch64_linux.checksum // empty' "$WORK/muse.json")"
  [ -n "$x64" ] && [ -n "$arm64" ] || { echo "the release manifest lacks a linux checksum"; return 1; }
  fetch "$base&file=muse-x86-linux" "$WORK/muse-x86" || { echo "the x86 artifact could not be downloaded"; return 2; }
  got="$(sha256_of "$WORK/muse-x86")"
  [ "$got" = "$x64" ] || { echo "the x86 artifact hashes to $got, the manifest says $x64"; return 1; }
  NEW[MUSE_VERSION]="$v"; NEW[MUSE_SHA256_X64]="$x64"; NEW[MUSE_SHA256_ARM64]="$arm64"
}

# check_fragments <kind> <pin> <latest>: look, report to the kind's issue, and queue the PR
# body lines. Never aborts the run: every failure here ends up in fragment_notes and
# fragment_error instead.
fragment_error=false
fragment_notes=()   # PR body list lines
check_fragments() {
  local kind="$1" pin="$2" latest="$3" rc i status frag why gone=() gone_why=() unver=()
  set +e
  "$FRAGMENT_CHECK" has "$kind"
  rc=$?
  set -e
  case "$rc" in
    0) ;;
    1) return 0 ;;   # nothing registered for this kind
    *) fragment_error=true
       echo "::error::cli-pin-bump: could not read the message-fragment registry (exit $rc)" >&2
       fragment_notes+=("- \`$kind\`: the fragment registry could not be read (exit $rc); nothing was checked")
       return 0 ;;
  esac
  set +e
  "$FRAGMENT_CHECK" check "$kind" "$pin" "$latest" > "$WORK/frag.out" 2> "$WORK/frag.err"
  rc=$?
  set -e
  case "$rc" in
    0|1) ;;
    3) fragment_notes+=("- \`$kind\`: not checked ($(tr '\n' ' ' < "$WORK/frag.err" | sed 's/ *$//'))")
       return 0 ;;
    *) fragment_error=true
       echo "::error::cli-pin-bump: the message-fragment check for $kind $pin -> $latest could not run (exit $rc)" >&2
       cat "$WORK/frag.err" >&2
       fragment_notes+=("- \`$kind\`: **the fragment check could not run** (exit $rc): $(tr '\n' ' ' < "$WORK/frag.err" | sed 's/ *$//')")
       return 0 ;;
  esac
  while IFS=$'\t' read -r status frag why; do
    case "$status" in
      missing) gone+=("$frag"); gone_why+=("$why") ;;
      unverifiable) unver+=("$frag") ;;
    esac
  done < "$WORK/frag.out"
  if [ "${#gone[@]}" -gt 0 ]; then
    for i in "${!gone[@]}"; do
      fragment_notes+=("- \`$kind\` \`$latest\`: **\`${gone[$i]}\` is gone** (was in \`$pin\`; used in ${gone_why[$i]})")
    done
    if ! "$REPORT" fragments "$kind" "$latest" "${gone[@]}"; then
      fragment_error=true
      echo "::error::cli-pin-bump: could not write the $kind fragment report to its issue" >&2
      fragment_notes+=("- \`$kind\`: **the report to its update issue failed**; the list above is the only copy")
    fi
  elif ! "$REPORT" fragments-clear "$kind"; then
    fragment_error=true
    echo "::error::cli-pin-bump: could not clear the $kind fragment report" >&2
    fragment_notes+=("- \`$kind\`: **clearing the fragment report in its update issue failed**")
  fi
  for frag in ${unver[@]+"${unver[@]}"}; do
    fragment_notes+=("- \`$kind\`: \`$frag\` is unverifiable (absent from \`$pin\` too: split, escaped or encoded in the package), so it was not judged")
  done
}

incomplete=false
unreadable=()  # pr-gated kinds whose release source could not be read
bumped=()    # kind
evidence=()  # table rows
left=()      # "kind|pin|latest|reason"

for row in "${KINDS[@]}"; do
  IFS='|' read -r kind arg workflow <<< "$row"
  pin="$(arg_value "$arg")" || die "ARG $arg must appear exactly once in $DOCKERFILE"
  latest="$(out_value "latest_$kind")"
  if [ -z "$latest" ] || case ",$FAILED," in *",$kind,"*) true ;; *) false ;; esac; then
    left+=("$kind|$pin|?|its release source could not be read")
    # A pr-gated tool's source (often a rate-limited GitHub API) must not hold the contract
    # kinds' bump: it only stays at its pin this run. `unreadable` lets the workflow keep an
    # open PR that carries it instead of closing it over the blip.
    if manifest_has_flag "$kind" pr-gated; then unreadable+=("$kind"); else incomplete=true; fi
    continue
  fi
  [ "$pin" != "$latest" ] || continue
  # Before the generic shape check, so a pr-gated tag like `v2.106.0/preview` gets the same
  # hand-bump steps its update issue gives.
  if [ "$workflow" = - ] && ! manifest_plain_version "$latest"; then
    reason="not a plain x.y.z, which is all a pr-gated bump takes; check the tag, the asset names and what the binary prints, and adjust the Dockerfile install and the L1 version check with \`$arg\` by hand"
    # A tool built from source pins its tag's commit beside the version.
    if arg_value "${arg%VERSION}COMMIT" > /dev/null; then
      reason="$reason, moving \`${arg%VERSION}COMMIT\` to that tag's commit (the image build fails otherwise)"
    fi
    left+=("$kind|$pin|$latest|$reason")
    continue
  fi
  [[ "$latest" =~ $VALUE_RE ]] || { left+=("$kind|$pin|$latest|the published version has an unexpected shape"); continue; }

  check_fragments "$kind" "$pin" "$latest"

  # A new major of a major-manual kind is never carried, whatever a contract (or, for a
  # pr-gated row, the PR's CI) says: a new opencode major changes the server API, the plugin
  # API and the TUI flags at once, and a pr-gated tool's major can rename what we call.
  if manifest_has_flag "$kind" major-manual && [ "$(manifest_line_of "$pin")" != "$(manifest_line_of "$latest")" ]; then
    left+=("$kind|$pin|$latest|a new major ($(manifest_line_of "$pin") -> $(manifest_line_of "$latest")): the cut-over is manual, never an automatic bump")
    continue
  fi

  if [ "$workflow" = - ]; then
    # The bump PR builds amd64 only, so check all the architectures the pin covers.
    set +e
    assets_ready "$kind" "$latest" > "$WORK/reason" 2>&1
    rrc=$?
    set -e
    if [ "$rrc" != 0 ]; then
      left+=("$kind|$pin|$latest|$(tr '\n' ' ' < "$WORK/reason" | sed 's/ *$//')")
      # Could not tell is not "refused": keep an open PR that carries it (the close step).
      [ "$rrc" != 2 ] || unreadable+=("$kind")
      continue
    fi
    note="version only"
    if [ "$kind" = gcloud ]; then
      if ! resolve_gcloud "$latest" > "$WORK/reason"; then
        left+=("$kind|$pin|$latest|$(cat "$WORK/reason")")
        continue
      fi
      note="sha256 computed from both downloads; command table from x86_64"
    elif [ "$kind" = bkt ]; then
      resolve_bkt "$latest" > "$WORK/reason" && rrc=0 || rrc=$?
      if [ "$rrc" != 0 ]; then
        left+=("$kind|$pin|$latest|$(cat "$WORK/reason")")
        [ "$rrc" != 2 ] || unreadable+=("$kind")
        continue
      fi
      note="built from source; \`BKT_COMMIT\` is the tag's commit"
    fi
    NEW[$arg]="$latest"
    bumped+=("$kind")
    evidence+=("| $kind | \`$pin\` → \`$latest\` | no contract; \`pr-gated\`: this PR's CI is the gate | $note |")
    continue
  fi

  tested="$("$RELEASE_STATE" get tested "$kind")" || die "could not read the release state for $kind"
  if [ "$tested" != "$latest" ]; then
    reason="no passing \`latest\` contract on $latest yet (tested: ${tested:-none})"
    # A manual kind's credential rotates: the watcher never runs its contract.
    if [ "${M_dispatch[$kind]}" = manual ]; then
      reason="$reason; its credential rotates, so dispatch \`$workflow\` by hand with \`${M_input[$kind]}=latest\`"
    fi
    left+=("$kind|$pin|$latest|$reason")
    continue
  fi

  # Not in `$( )`: the resolvers fill NEW, which a subshell would throw away.
  if [ "${M_install[$kind]}" = npm ]; then
    resolve_npm "$arg" "$latest"
  else
    set +e
    "resolve_$kind" "$latest" > "$WORK/reason" 2>&1
    rrc=$?
    set -e
    # Every value is checked here, per kind, so one malformed manifest entry costs only
    # its own kind; the global check before the edit is a backstop that aborts the run.
    prefix="${arg%VERSION}"
    if [ "$rrc" = 0 ]; then
      for k in "${!NEW[@]}"; do
        case "$k" in "$prefix"*) ;; *) continue ;; esac
        if ! [[ "${NEW[$k]}" =~ $VALUE_RE ]] ||
           { [[ "$k" = *_SHA256_* ]] && ! [[ "${NEW[$k]}" =~ $SHA256_RE ]]; }; then
          echo "$k would be \`${NEW[$k]}\`, not a sha256" > "$WORK/reason"
          rrc=1
        fi
      done
    fi
    if [ "$rrc" != 0 ]; then
      # A kind that failed half way (x64 resolved, arm64 refused) must leave nothing behind.
      for k in "${!NEW[@]}"; do
        case "$k" in "$prefix"*) unset "NEW[$k]" ;; esac
      done
      [ "$rrc" != 2 ] || incomplete=true
      left+=("$kind|$pin|$latest|checksum refused: $(tr '\n' ' ' < "$WORK/reason" | sed 's/ *$//')")
      continue
    fi
  fi
  run="$("$RELEASE_STATE" evidence tested "$kind" "$latest" || true)"
  case "$kind" in
    agy)    note="sha256 of both archives, each checked against the manifest's sha512" ;;
    cursor) note="sha256 computed from both downloads (upstream publishes none)" ;;
    kiro)   note="sha256 from the manifest; x86_64 download re-checked" ;;
    muse)   note="sha256 from the release manifest; x86 download re-checked" ;;
    *)      note="npm; no checksum pin" ;;
  esac
  bumped+=("$kind")
  if [ -n "$run" ]; then
    proof="[\`$workflow\` passed on $latest]($run)"
  else
    proof="\`$workflow\` passed on $latest (run not recorded)"
  fi
  evidence+=("| $kind | \`$pin\` → \`$latest\` | $proof | $note |")
done

# --- the edit ------------------------------------------------------------------------

for k in "${!NEW[@]}"; do
  arg_value "$k" > /dev/null || die "ARG $k must appear exactly once in $DOCKERFILE"
  [[ "${NEW[$k]}" =~ $VALUE_RE ]] || die "refusing to write ARG $k=${NEW[$k]}"
  case "$k" in
    *_SHA256_*) [[ "${NEW[$k]}" =~ $SHA256_RE ]] || die "refusing to write a non-sha256 into ARG $k" ;;
    *_COMMIT) [[ "${NEW[$k]}" =~ $COMMIT_RE ]] || die "refusing to write a non-commit into ARG $k" ;;
  esac
done

edits="$WORK/edits"
: > "$edits"
for k in "${!NEW[@]}"; do
  [ "$(arg_value "$k")" = "${NEW[$k]}" ] || printf '%s=%s\n' "$k" "${NEW[$k]}" >> "$edits"
done
changes="$(wc -l < "$edits")"

stage_file() {
  local source="$1" target="$2" staged
  staged="$(mktemp "$(dirname "$target")/.cli-pin-bump.XXXXXX")"
  staged_files+=("$staged")
  targets+=("$target")
  cat "$source" > "$staged"
  chmod --reference="$target" "$staged"
}

if [ "$changes" -gt 0 ]; then
  mkdir -p "$WORK/workspace" "$WORK/scripts" "$WORK/guide/ref"
  tmp="$WORK/workspace/Dockerfile"
  awk -v edits="$edits" '
    BEGIN { while ((getline l < edits) > 0) { i = index(l, "="); v[substr(l, 1, i - 1)] = substr(l, i + 1) } }
    /^ARG [A-Za-z0-9_]+=/ {
      i = index($0, "="); k = substr($0, 5, i - 5)
      if (k in v) { print "ARG " k "=" v[k]; next }
    }
    { print }
  ' "$DOCKERFILE" > "$tmp"
  # The rewrite must have changed exactly the lines in $edits and nothing else — same
  # line count, and every differing line is one of the planned `ARG k=v`.
  [ "$(wc -l < "$tmp")" = "$(wc -l < "$DOCKERFILE")" ] || die "the rewrite changed the line count"
  # `diff` exits 1 on any difference, which `pipefail` would turn into a silent abort.
  diffs="$({ diff "$DOCKERFILE" "$tmp" || true; } | sed -n 's/^> //p' | sort)"
  want="$(sed 's/^/ARG /' "$edits" | sort)"
  [ "$diffs" = "$want" ] || die "the rewrite does not match the planned edit"
  if [ "$(tail -c 1 "$DOCKERFILE" | od -An -c | tr -d ' ')" != '\n' ]; then
    die "the Dockerfile does not end in a newline; refusing to rewrite it"
  fi
  ln -s "$ROOT/scripts/workspace-image" "$WORK/scripts/workspace-image"
  python3 "$ROOT/scripts/workspace_image.py" --root "$WORK"
  if [ -n "${NEW[GCLOUD_VERSION]:-}" ]; then
    stage_file "$WORK/$GCLOUD_COMMANDS" "$BUMP_ROOT/$GCLOUD_COMMANDS"
  fi
  for page in "${IMAGE_PAGES[@]}"; do
    cmp -s "$WORK/$page" "$BUMP_ROOT/$page" || stage_file "$WORK/$page" "$BUMP_ROOT/$page"
  done
  stage_file "$tmp" "$DOCKERFILE"
  for i in "${!targets[@]}"; do
    mv -T "${staged_files[$i]}" "${targets[$i]}"
  done
fi

# --- report --------------------------------------------------------------------------

for row in "${UNAUTOMATED[@]}"; do
  IFS='|' read -r kind reason <<< "$row"
  pin="$(sed -n "s/^pin_$kind=//p" "$WORK/latest" | tail -1)"
  latest="$(out_value "latest_$kind")"
  [ -n "$latest" ] && [ "$pin" != "$latest" ] || continue
  left+=("$kind|$pin|$latest|$reason")
done

# "claude, codex and kiro"
join_and() {
  local n=$# out="" i=0 x
  for x in "$@"; do
    i=$((i + 1))
    if [ "$i" = 1 ]; then out="$x"; elif [ "$i" = "$n" ]; then out="$out and $x"; else out="$out, $x"; fi
  done
  printf '%s' "$out"
}

title=""
[ "${#bumped[@]}" -eq 0 ] || title="build(workspace): bump $(join_and "${bumped[@]}") CLI pins"
# Names the edit itself (which ARGs get which values), independent of the branch and of
# the rest of the Dockerfile, so a PR a human closed can be recognised when the same
# edit comes round again.
edit_id=""
[ "$changes" = 0 ] || edit_id="$(sort "$edits" | sha256sum | cut -c1-16)"
{
  printf 'count=%s\n' "${#bumped[@]}"
  printf 'edit_id=%s\n' "$edit_id"
  printf 'incomplete=%s\n' "$incomplete"
  printf 'unreadable=%s\n' "$(IFS=,; printf '%s' "${unreadable[*]-}")"
  printf 'fragment_error=%s\n' "$fragment_error"
  printf 'bumped=%s\n' "$(IFS=,; printf '%s' "${bumped[*]-}")"
  printf 'title=%s\n' "$title"
} >> "$OUT"

if [ -n "$BODY_FILE" ]; then
  {
    echo "Bumps the baked CLI pins in \`workspace/Dockerfile\` for every kind whose latest release"
    echo "passed its contract (\`tested == latest\` in the \`CLI release watcher state\` issue),"
    echo "and for every \`pr-gated\` tool, which no contract covers: this PR's CI is its gate."
    echo
    echo "| CLI | Pin | Evidence | Checksums |"
    echo "|---|---|---|---|"
    printf '%s\n' "${evidence[@]-}"
    if [ "${#left[@]}" -gt 0 ]; then
      echo
      echo "**Left at their pin:**"
      echo
      echo "| CLI | Pin | Latest | Why |"
      echo "|---|---|---|---|"
      for row in "${left[@]}"; do
        IFS='|' read -r kind pin latest reason <<< "$row"
        echo "| $kind | \`$pin\` | \`$latest\` | $reason |"
      done
    fi
    if [ "${#fragment_notes[@]}" -gt 0 ]; then
      echo
      echo "**Upstream message fragments** (\`deploy/local/cli-message-fragments.txt\`; a place to look, not a verdict):"
      echo
      printf '%s\n' "${fragment_notes[@]}"
    fi
    echo
    echo "Opened by \`cli-pin-bump.yml\` (\`deploy/local/cli-pin-bump.sh\`). Nothing merges it"
    echo "automatically. Merging it closes the update issue of each bumped CLI that has one"
    echo "(the \`Closes\` lines below). Closing it without merging declines this exact edit;"
    echo "it is proposed again only when a version changes."
    echo
    echo "<!-- cli-pin-bump edit=$edit_id -->"
  } > "$BODY_FILE"
fi

echo "bumped: ${bumped[*]-none}"
for row in "${left[@]-}"; do
  [ -n "$row" ] || continue
  IFS='|' read -r kind pin latest reason <<< "$row"
  echo "left:   $kind $pin -> $latest ($reason)"
done
