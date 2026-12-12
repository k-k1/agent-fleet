#!/usr/bin/env bash
# Stub run test for publish-dist.sh / install.sh (docs/log/35 §35.7.4 gate i).
# Uses no real GitHub: a fake gh (prepended to PATH) pins publish's call sequence,
# and install.sh runs for real against a file:// fake dist layout, covering
# download → sha verification → extraction → symlink.
# Runs both in CI (release-gate.yml dist-gate) and locally (no docker / network).
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
PUBLISH="$ROOT/deploy/release/publish-dist.sh"
INSTALL="$ROOT/deploy/release/dist-repo/install.sh"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
STUB="$WORK/bin"; LOG="$WORK/calls.log"
mkdir -p "$STUB"

# fake gh: records calls (seed PUT body summarized; content= normalized) and
# switches responses via STUB_* env vars. The success/failure of read calls
# (view / api GET) drives publish's branching.
cat > "$STUB/gh" <<'FAKE'
#!/usr/bin/env bash
norm=()
input=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--input" ]; then input="$a"; prev=""; continue; fi
  case "$a" in
    --input) prev="--input"; continue ;;
    content=*) a="content=<b64>" ;;
  esac
  norm+=("$a")
done
if [ -n "$input" ]; then
  # seed PUT: path is repos/.../contents/<path>; summarize body fields
  path=""; msg=""; has_sha=0
  for a in "${norm[@]}"; do
    case "$a" in repos/*/contents/*) path="${a#repos/}" ;; esac
  done
  if [ -f "$input" ]; then
    msg="$(jq -r '.message // empty' "$input" 2>/dev/null || true)"
    jq -e '.sha != null' "$input" >/dev/null 2>&1 && has_sha=1
  fi
  line="gh api -X PUT repos/${path} --input - message=${msg}"
  [ "$has_sha" = 1 ] && line+=" sha=<sha>"
  echo "$line" >> "$STUB_LOG"
else
  echo "gh ${norm[*]}" >> "$STUB_LOG"
fi
case "$*" in
  "repo view "*)   [ "${STUB_REPO_MISSING:-0}" = 1 ] && exit 1 || exit 0 ;;
  "repo create "*) exit 0 ;;
  # --json assets -q ... is what publish asks of a release it reuses R from; answer
  # with the asset names that release holds.
  "release view rootfs-"*) [ "${STUB_ROOTFS_EXISTS:-0}" = 1 ] || exit 1
                           printf '%s\n' ${STUB_ROOTFS_ASSETS:-}; exit 0 ;;
  "release view v"*)       [ "${STUB_APP_EXISTS:-0}" = 1 ] || exit 1
                           case "$*" in *isDraft*) echo "${STUB_APP_DRAFT:-false}" ;; esac; exit 0 ;;
  "release create "*)
    # keep a copy of the SHA256SUMS that would be uploaded, for the asset-set check
    for a in "$@"; do case "$a" in */SHA256SUMS) cp "$a" "$STUB_SUMS_OUT" ;; esac; done
    exit 0 ;;
  "api -X PUT "*) echo "{}"; exit 0 ;;
  "api repos/"*)
    if [ "${STUB_SEED_EXISTS:-0}" = 1 ]; then
      f="${2#repos/*/contents/}"
      # resolve like publish does: dist-repo/, falling back to the repo root
      # (LICENSE / NOTICE / docs/img are seeded from there)
      src="$STUB_SEED_DIR/$f"; [ -f "$src" ] || src="$STUB_ROOT/$f"
      echo "fakesha $(base64 -w0 < "$src")"
      exit 0
    fi
    exit 1 ;;
esac
FAKE
chmod +x "$STUB/gh"
export PATH="$STUB:$PATH" STUB_LOG="$LOG" STUB_SUMS_OUT="$WORK/uploaded.sums" STUB_SEED_DIR="$ROOT/deploy/release/dist-repo" \
       STUB_ROOT="$ROOT"

fail() { echo "NG: $1"; echo "--- full log ---"; cat "$LOG" 2>/dev/null; exit 1; }
expect_set() { diff <(LC_ALL=C sort "$1") <(LC_ALL=C sort "$LOG") || fail "call set mismatch"; }
lineno() { grep -nF -- "$1" "$LOG" | head -1 | cut -d: -f1; }
expect_order() {
  local a b; a="$(lineno "$1")"; b="$(lineno "$2")"
  if [ -z "$a" ] || [ -z "$b" ] || [ "$a" -ge "$b" ]; then
    fail "order: '$1' must precede '$2'"
  fi
}

# the uploaded SHA256SUMS names exactly these files, in any order
expect_sums() {
  diff <(printf '%s\n' "$@" | LC_ALL=C sort) <(awk '{print $2}' "$WORK/uploaded.sums" | LC_ALL=C sort) \
    || fail "uploaded SHA256SUMS does not list exactly the attached assets"
}

# ---- fixture: fake dist artifacts (R, C (with rootfs.json), A, SHA256SUMS) --------
REPO="test-o/test-dist"
V=1.0.0
RV=0123456789ab
RV_ARM=ba9876543210
CN="agent-fleet-native-$V-linux-amd64"
RN="agent-fleet-rootfs-$RV-linux-amd64.tar.zst"
CN_ARM="agent-fleet-native-$V-linux-arm64"
RN_ARM="agent-fleet-rootfs-$RV_ARM-linux-arm64.tar.zst"
DISTD="$WORK/dist"
BASE="https://github.com/$REPO/releases/download"

# publish renders the release body from the notes dir and refuses to publish
# without one. Point it at a fixture so the fake version needs no checked-in notes.
export NOTES_DIR="$WORK/notes"
mkdir -p "$NOTES_DIR"
printf 'stub notes for %s.\n' "$V" > "$NOTES_DIR/$V.md"
printf '%s のスタブノート。\n' "$V" > "$NOTES_DIR/$V.ja.md"

# make_native <arch> <r> <rootfs-url>: one C whose rootfs.json names <rootfs-url>,
# and the R it names (R is written even when the URL points elsewhere; publish must
# then leave it alone).
make_native() {
  local arch="$1" r="$2" url="$3"
  local cn="agent-fleet-native-$V-linux-$arch" rn="agent-fleet-rootfs-$r-linux-$arch.tar.zst"
  head -c 1024 /dev/urandom > "$DISTD/$rn"
  local rsha; rsha="$(sha256sum "$DISTD/$rn" | awk '{print $1}')"
  mkdir -p "$WORK/c/$cn"
  printf '#!/usr/bin/env bash\necho fake-af "$@"\n' > "$WORK/c/$cn/af"
  chmod +x "$WORK/c/$cn/af"
  printf '%s\n' "$V" > "$WORK/c/$cn/VERSION"
  cat > "$WORK/c/$cn/rootfs.json" <<EOF
{
  "version": "$r",
  "url": "$url",
  "sha256": "$rsha",
  "size": 1024
}
EOF
  tar -czf "$DISTD/$cn.tar.gz" -C "$WORK/c" "$cn"
}
sums() { (cd "$DISTD" && rm -f SHA256SUMS && sha256sum -- * > SHA256SUMS); }
# make_dist [<amd64 rootfs url>]: amd64 only, R in this release by default
make_dist() {
  rm -rf "$DISTD" "$WORK/c"
  mkdir -p "$DISTD"
  make_native amd64 "$RV" "${1:-$BASE/v$V/$RN}"
  echo compose-bundle > "$DISTD/agent-fleet-$V.tar.gz"
  sums
}
make_dist_both() {
  make_dist
  make_native arm64 "$RV_ARM" "$BASE/v$V/$RN_ARM"
  sums
}

make_dist

echo "== case 1: fresh publish (one release carries A, C, R, SHA256SUMS) =="
: > "$LOG"
VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" > "$WORK/out1.txt"
cat > "$WORK/want1" <<EOF
gh release view v$V -R $REPO
gh release create v$V -R $REPO --title agent-fleet $V --notes-file $DISTD/RELEASE_NOTES-$V.md $DISTD/agent-fleet-$V.tar.gz $DISTD/$CN.tar.gz $DISTD/$RN $DISTD/.publish/SHA256SUMS
EOF
expect_set "$WORK/want1"
expect_sums "agent-fleet-$V.tar.gz" "$CN.tar.gz" "$RN"
grep -q "install.sh | bash" "$WORK/out1.txt" || fail "install one-liner not printed"
echo "ok"

echo "== case 1b: amd64 + arm64 → both C and both R in the same release =="
make_dist_both
: > "$LOG"
VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" > /dev/null
cat > "$WORK/want1b" <<EOF
gh release view v$V -R $REPO
gh release create v$V -R $REPO --title agent-fleet $V --notes-file $DISTD/RELEASE_NOTES-$V.md $DISTD/agent-fleet-$V.tar.gz $DISTD/$CN.tar.gz $DISTD/$CN_ARM.tar.gz $DISTD/$RN $DISTD/$RN_ARM $DISTD/.publish/SHA256SUMS
EOF
expect_set "$WORK/want1b"
expect_sums "agent-fleet-$V.tar.gz" "$CN.tar.gz" "$CN_ARM.tar.gz" "$RN" "$RN_ARM"
B="$DISTD/RELEASE_NOTES-$V.md"
grep -qF "$CN_ARM.tar.gz" "$B" || fail "arm64 native tar missing from body"
grep -qF "$RN_ARM" "$B" || fail "arm64 rootfs missing from body"
echo "ok"

echo "== case 1c: arm64 without amd64 → fail, no create =="
rm -f "$DISTD/$CN.tar.gz"
: > "$LOG"
rc=0
VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" > /dev/null 2> "$WORK/err1c.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1, got $rc"
grep -q "linux-amd64.tar.gz not found" "$WORK/err1c.txt" || { cat "$WORK/err1c.txt"; fail "no amd64-required guidance"; }
grep -q "release create" "$LOG" && fail "published without the amd64 package"
make_dist
echo "ok"

echo "== case 2: C reuses R from an older rootfs-<r> release → R not attached =="
make_dist "$BASE/rootfs-$RV/$RN"
: > "$LOG"
STUB_ROOTFS_EXISTS=1 STUB_ROOTFS_ASSETS="$RN" VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" > /dev/null
grep -q "release create rootfs-" "$LOG" && fail "created a rootfs release"
grep -q "release create v$V" "$LOG" || fail "app release was not created"
grep "release create v$V" "$LOG" | grep -qF "$DISTD/$RN" && fail "attached R although C points at another release"
expect_sums "agent-fleet-$V.tar.gz" "$CN.tar.gz"
echo "ok"

echo "== case 2b: reused release does not hold that R → fail, no create =="
: > "$LOG"
rc=0
STUB_ROOTFS_EXISTS=1 STUB_ROOTFS_ASSETS="something-else.tar.zst" VERSION=$V "$PUBLISH" \
  --repo "$REPO" --dist-dir "$DISTD" > /dev/null 2> "$WORK/err2b.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1, got $rc"
grep -q "does not hold it" "$WORK/err2b.txt" || { cat "$WORK/err2b.txt"; fail "no missing-reuse guidance"; }
grep -q "release create" "$LOG" && fail "published against a rootfs that is not there"
make_dist
echo "ok"

echo "== case 3: app tag collision → fail, no create =="
: > "$LOG"
rc=0
STUB_APP_EXISTS=1 VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" \
  > /dev/null 2> "$WORK/err3.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1, got $rc"
grep -q "already exists" "$WORK/err3.txt" || { cat "$WORK/err3.txt"; fail "no immutable-release guidance"; }
grep -q "release create v$V" "$LOG" && fail "created app release despite collision"
echo "ok"

echo "== case 3b: a leftover draft v<v> → says delete-and-rerun, not bump =="
: > "$LOG"
rc=0
STUB_APP_EXISTS=1 STUB_APP_DRAFT=true VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" \
  > /dev/null 2> "$WORK/err3b.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1, got $rc"
grep -q "exists only as a draft" "$WORK/err3b.txt" || { cat "$WORK/err3b.txt"; fail "no draft guidance"; }
grep -q "release create" "$LOG" && fail "created a release over a draft"
echo "ok"

echo "== case 4: rootfs URL disagrees with publish target → fail =="
make_dist "https://github.com/other/elsewhere/releases/download/v$V/$RN"
: > "$LOG"
rc=0
VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" > /dev/null 2> "$WORK/err4.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1, got $rc"
grep -q "does not match" "$WORK/err4.txt" || { cat "$WORK/err4.txt"; fail "no URL mismatch guidance"; }
grep -q "release create" "$LOG" && fail "published despite URL mismatch"
make_dist
echo "ok"

echo "== case 5: --seed (no repo → create; contents absent → PUT ×N) =="
: > "$LOG"
STUB_REPO_MISSING=1 VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" --seed > /dev/null
grep -q "repo create $REPO --public" "$LOG" || fail "repo create was not called"
for f in README.md README.ja.md CHANGELOG.md CHANGELOG.ja.md LICENSE NOTICE \
         install.sh install-compose.sh install-ecs.sh; do
  grep -qF "api -X PUT repos/$REPO/contents/$f --input - message=seed: $f" "$LOG" \
    || fail "seed PUT($f) missing"
done
# screenshots ride the same --input path (must not blow MAX_ARG_STRLEN)
grep -qE "api -X PUT repos/$REPO/contents/docs/img/[^ ]+\.webp --input -" "$LOG" \
  || fail "seed PUT(docs/img/*.webp) missing"
echo "ok"

echo "== case 6: --seed identical contents → no PUT (idempotent) =="
: > "$LOG"
STUB_SEED_EXISTS=1 VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" --seed > /dev/null
grep -q "api -X PUT" "$LOG" && fail "PUT despite identical contents"
grep -q "repo create" "$LOG" && fail "created repo although it exists"
echo "ok"

echo "== case 7: assets over 2GiB are skipped with a warning =="
# No released asset is that large since ADR 0037 dropped the images tar, but the
# guard stays: the bundle tar carries R and can outgrow the limit, and silently
# attaching something the API will reject is worse than skipping it loudly.
truncate -s 3G "$DISTD/$CN-bundle.tar.gz"   # sparse — no real disk use
sums
: > "$LOG"
VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" > /dev/null 2> "$WORK/err7.txt"
grep -q "over the 2GiB" "$WORK/err7.txt" || fail "no over-limit warning"
grep -q -- "$CN-bundle.tar.gz" <(grep "release create v$V" "$LOG") \
  && fail "attached the oversized asset"
expect_sums "agent-fleet-$V.tar.gz" "$CN.tar.gz" "$RN"
echo "ok"

echo "== case 7b: an oversized amd64 C fails instead of shipping without it =="
truncate -s 3G "$DISTD/$CN.tar.gz"
: > "$LOG"
rc=0
VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" > /dev/null 2> "$WORK/err7b.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1, got $rc"
grep -q "cannot go out without it" "$WORK/err7b.txt" || { cat "$WORK/err7b.txt"; fail "no amd64-oversize guidance"; }
grep -q "release create" "$LOG" && fail "published without the amd64 package"
make_dist
echo "ok"

echo "== case 8: install.sh real run via file:// (DL → sha → extract → symlink → run af) =="
LAYOUT="$WORK/layout/v$V"
mkdir -p "$LAYOUT"
cp "$DISTD/$CN.tar.gz" "$DISTD/SHA256SUMS" "$LAYOUT/"
AF_DIST_URL_BASE="file://$WORK/layout" AF_VERSION=$V AF_PREFIX="$WORK/prefix" \
  bash "$INSTALL" > "$WORK/out8.txt"
[ -L "$WORK/prefix/bin/af" ] || fail "symlink missing"
[ "$("$WORK/prefix/bin/af" hello)" = "fake-af hello" ] || fail "installed af does not run"
[ -f "$WORK/prefix/opt/agent-fleet/$V/VERSION" ] || fail "unexpected extraction destination"
# Re-run (the update path = version directory swap) must also succeed
AF_DIST_URL_BASE="file://$WORK/layout" AF_VERSION=$V AF_PREFIX="$WORK/prefix" \
  bash "$INSTALL" > /dev/null
[ "$("$WORK/prefix/bin/af" again)" = "fake-af again" ] || fail "af does not run after re-run"
echo "ok"

echo "== case 8b: install.sh picks the arm64 tar on arm64, says so when there is none, and refuses macOS =="
make_dist_both
LAYOUT_B="$WORK/layout-b/v$V"
mkdir -p "$LAYOUT_B"
cp "$DISTD/$CN.tar.gz" "$DISTD/$CN_ARM.tar.gz" "$DISTD/SHA256SUMS" "$LAYOUT_B/"
AF_ARCH=aarch64 AF_DIST_URL_BASE="file://$WORK/layout-b" AF_VERSION=$V AF_PREFIX="$WORK/prefix8b" \
  AF_NO_AUTOUPDATE=1 bash "$INSTALL" > "$WORK/out8b.txt"
grep -qF "$CN_ARM.tar.gz" "$WORK/out8b.txt" || fail "arm64 install did not fetch the arm64 tar"
[ "$("$WORK/prefix8b/bin/af" hi)" = "fake-af hi" ] || fail "arm64-installed af does not run"
rc=0
AF_ARCH=aarch64 AF_DIST_URL_BASE="file://$WORK/layout" AF_VERSION=$V AF_PREFIX="$WORK/prefix8c" \
  AF_NO_AUTOUPDATE=1 bash "$INSTALL" > /dev/null 2> "$WORK/err8c.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1 for a release without arm64, got $rc"
grep -q "publish a linux-arm64 package" "$WORK/err8c.txt" || { cat "$WORK/err8c.txt"; fail "no missing-arch guidance"; }
rc=0
AF_ARCH=riscv64 AF_DIST_URL_BASE="file://$WORK/layout" AF_VERSION=$V AF_PREFIX="$WORK/prefix8d" \
  bash "$INSTALL" > /dev/null 2> "$WORK/err8d.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1 for riscv64, got $rc"
grep -q "riscv64 is unsupported" "$WORK/err8d.txt" || { cat "$WORK/err8d.txt"; fail "no unsupported-arch guidance"; }
# A Mac reports arm64 too, which would otherwise select the linux-arm64 tar.
rc=0
AF_OS=Darwin AF_ARCH=arm64 AF_DIST_URL_BASE="file://$WORK/layout-b" AF_VERSION=$V AF_PREFIX="$WORK/prefix8e" \
  bash "$INSTALL" > /dev/null 2> "$WORK/err8e.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1 on Darwin, got $rc"
grep -q "Docker edition" "$WORK/err8e.txt" || { cat "$WORK/err8e.txt"; fail "no macOS guidance"; }
grep -qF "raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-compose.sh | bash" "$WORK/err8e.txt" \
  || { cat "$WORK/err8e.txt"; fail "macOS guidance lacks the install-compose one-liner"; }
[ ! -e "$WORK/prefix8e" ] || fail "Darwin install left files under the prefix"
# The real af, from a package dir as build.sh lays it out (dist.json beside it).
AFPKG="$WORK/afpkg"; mkdir -p "$AFPKG"
cp "$ROOT/deploy/native/af" "$AFPKG/af"
printf '{"repo": "k-k1/agent-fleet-dist"}\n' > "$AFPKG/dist.json"
rc=0
AF_OS=Darwin AF_VERSION=$V AF_DIST_URL_BASE="file://$WORK/layout-b" \
  bash "$AFPKG/af" update --yes > "$WORK/out8f.txt" 2> "$WORK/err8f.txt" || rc=$?
[ "$rc" = 1 ] || { cat "$WORK/err8f.txt"; fail "expected af update to exit 1 on Darwin, got $rc"; }
grep -q "linux packages only" "$WORK/err8f.txt" || { cat "$WORK/err8f.txt"; fail "af update gave no OS guidance"; }
! grep -q "downloading" "$WORK/out8f.txt" || fail "af update downloaded on Darwin"
make_dist
echo "ok"

echo "== case 9: install.sh tampered sha → fail, nothing installed =="
printf x >> "$LAYOUT/$CN.tar.gz"
rc=0
AF_DIST_URL_BASE="file://$WORK/layout" AF_VERSION=$V AF_PREFIX="$WORK/prefix9" \
  bash "$INSTALL" > /dev/null 2> "$WORK/err9.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1, got $rc"
grep -q "sha256 mismatch" "$WORK/err9.txt" || { cat "$WORK/err9.txt"; fail "no sha mismatch guidance"; }
[ -e "$WORK/prefix9/bin/af" ] && fail "installed despite failed verification"
echo "ok"

echo "== case 10: missing release notes → fail, no create =="
: > "$LOG"
rc=0
NOTES_DIR="$WORK/notes-empty" VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" \
  > /dev/null 2> "$WORK/err10.txt" || rc=$?
[ "$rc" = 0 ] && fail "published without release notes"
grep -q "release notes not found" "$WORK/err10.txt" \
  || { cat "$WORK/err10.txt"; fail "no missing-notes guidance"; }
grep -q "release create v$V" "$LOG" && fail "created app release despite missing notes"
echo "ok"

echo "== case 11: rendered body carries both languages and the rootfs file =="
: > "$LOG"
VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" > /dev/null
B="$DISTD/RELEASE_NOTES-$V.md"
[ -f "$B" ] || fail "rendered body not written to the dist dir"
grep -q "stub notes for $V" "$B" || fail "English notes missing from body"
grep -q "## 日本語" "$B" || fail "Japanese section missing from body"
grep -qF "$RN" "$B" || fail "rootfs file missing from body"
grep -q "agent-fleet-$V.tar.gz" "$B" || fail "asset footer missing from body"
echo "ok"

echo "== case 11b: notes-body.sh reads a bare <r> as amd64 =="
VERSION=$V ROOTFS=$RV "$ROOT/deploy/release/notes-body.sh" > "$WORK/body11b.md"
grep -qF "agent-fleet-rootfs-$RV-linux-amd64.tar.zst" "$WORK/body11b.md" || fail "bare <r> not read as amd64"
grep -qF "$CN.tar.gz" "$WORK/body11b.md" || fail "amd64 native tar missing for a bare <r>"
echo "ok"

echo "== case 11c: notes-body.sh joins hard-wrapped lines (a release body shows each newline) =="
NW="$WORK/notes-wrap"; mkdir -p "$NW"
printf '%s\n' 'Intro wraps' 'here.' '' '- **Item** one' '  continues ([#1](u),' '  [#2](u))' '1. First' '```' 'keep' 'lines' '```' '| a |' '| b |' '' 'Tracked at' '<https://x>' '' '<details>' 'body' > "$NW/$V.md"
printf '%s\n' '設定に置き、' 'ログインは' 'Console で' '済ませます。' '([#1](u))' > "$NW/$V.ja.md"
NOTES_DIR="$NW" VERSION=$V ROOTFS=$RV "$ROOT/deploy/release/notes-body.sh" > "$WORK/body11c.md"
for want in 'Intro wraps here.' '- **Item** one continues ([#1](u), [#2](u))' '1. First' 'keep' 'lines' '| a |' '| b |' \
            'Tracked at <https://x>' '<details>' 'body' \
            '設定に置き、ログインは Console で済ませます。([#1](u))'; do
  grep -qxF -- "$want" "$WORK/body11c.md" || { cat "$WORK/body11c.md"; fail "unwrap: missing line: $want"; }
done
echo "ok"

echo "== case 13: an attached asset with no SHA256SUMS line → fail, no create =="
sed -i "/  $RN\$/d" "$DISTD/SHA256SUMS"
: > "$LOG"
rc=0
VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" > /dev/null 2> "$WORK/err13.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1, got $rc"
grep -q "has no line for $RN" "$WORK/err13.txt" || { cat "$WORK/err13.txt"; fail "no missing-line guidance"; }
grep -q "release create" "$LOG" && fail "published with an unsummed asset"
make_dist
echo "ok"

echo "== case 14: an asset changed after SHA256SUMS → fail, no create =="
printf x >> "$DISTD/agent-fleet-$V.tar.gz"
: > "$LOG"
rc=0
VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" > /dev/null 2> "$WORK/err14.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1, got $rc"
grep -q "no longer matches" "$WORK/err14.txt" || { cat "$WORK/err14.txt"; fail "no changed-asset guidance"; }
grep -q "release create" "$LOG" && fail "published a changed asset"
make_dist
echo "ok"

echo "== case 15: a stale R of another <r> left in dist is neither attached nor summed =="
STALE="agent-fleet-rootfs-deadbeef0000-linux-amd64.tar.zst"
head -c 10 /dev/urandom > "$DISTD/$STALE"
sums
: > "$LOG"
VERSION=$V "$PUBLISH" --repo "$REPO" --dist-dir "$DISTD" > /dev/null
grep "release create v$V" "$LOG" | grep -qF "$STALE" && fail "attached a stale rootfs"
expect_sums "agent-fleet-$V.tar.gz" "$CN.tar.gz" "$RN"
make_dist
echo "ok"

echo "== case 12: seeded NOTICE keeps the primary-distribution URL =="
# Apache-2.0 4(d) makes redistributors carry NOTICE forward, so the URL in it is
# what points them back here — guard it against an edit that drops it.
grep -q "github.com/k-k1/agent-fleet-dist" "$ROOT/NOTICE" \
  || fail "NOTICE lost the primary distribution URL"
grep -q "Apache License" "$ROOT/NOTICE" || fail "NOTICE lost the license statement"
echo "ok"

echo "== case 16: install-compose.sh on macOS: allowed with a note, verified without sha256sum =="
ICOMPOSE="$ROOT/deploy/release/dist-repo/install-compose.sh"
CL="$WORK/compose-layout/v$V"; mkdir -p "$CL" "$WORK/cb/agent-fleet-$V"
echo "services: {}" > "$WORK/cb/agent-fleet-$V/docker-compose.yml"
tar czf "$CL/agent-fleet-$V.tar.gz" -C "$WORK/cb" "agent-fleet-$V"
( cd "$CL" && sha256sum "agent-fleet-$V.tar.gz" > SHA256SUMS )
# A PATH holding only what the script uses, minus sha256sum: the shasum branch a Mac takes.
MACBIN="$WORK/macbin"; mkdir -p "$MACBIN"
for t in bash env uname curl mktemp rm mv mkdir tar gzip grep sed awk cut shasum perl cat dirname; do
  ln -s "$(command -v "$t")" "$MACBIN/$t"
done
printf '#!/bin/sh\nexit 0\n' > "$MACBIN/docker"; chmod +x "$MACBIN/docker"
PATH="$MACBIN" AF_OS=Darwin AF_SKIP_PULL=1 AF_VERSION=$V AF_DIST_URL_BASE="file://$WORK/compose-layout" \
  AF_DEST="$WORK/dest16" "$MACBIN/bash" "$ICOMPOSE" > "$WORK/out16.txt" 2> "$WORK/err16.txt" \
  || { cat "$WORK/err16.txt"; fail "install-compose.sh failed on Darwin"; }
grep -q "on macOS, follow" "$WORK/err16.txt" || fail "no macOS note"
grep -qF "docker-compose.macos.yml" "$WORK/out16.txt" || fail "no macOS overlay hint in the next steps"
[ -f "$WORK/dest16/agent-fleet-$V/docker-compose.yml" ] || fail "bundle not extracted"
printf x >> "$CL/agent-fleet-$V.tar.gz"
rc=0
PATH="$MACBIN" AF_OS=Darwin AF_SKIP_PULL=1 AF_VERSION=$V AF_DIST_URL_BASE="file://$WORK/compose-layout" \
  AF_DEST="$WORK/dest16b" "$MACBIN/bash" "$ICOMPOSE" > /dev/null 2> "$WORK/err16b.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1 for a tampered bundle via shasum, got $rc"
grep -q "sha256 mismatch" "$WORK/err16b.txt" || { cat "$WORK/err16b.txt"; fail "no mismatch message"; }
[ ! -e "$WORK/dest16b" ] || fail "tampered bundle was extracted"
rc=0
PATH="$MACBIN" AF_OS=FreeBSD AF_SKIP_PULL=1 AF_VERSION=$V AF_DIST_URL_BASE="file://$WORK/compose-layout" \
  "$MACBIN/bash" "$ICOMPOSE" > /dev/null 2>&1 || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1 on FreeBSD, got $rc"
echo "ok"

# ---- cases 17-23: install-compose.sh writes .env ----------------------------
# A bundle that carries the real .env.example, so the keys the helper fills are the
# keys the template has. docker and chown are stubs: nothing starts, and the data
# directory is not handed to a uid the runner may not be allowed to chown to.
# DATA_DIR may not sit under /tmp (the helper refuses it), and mktemp -d does.
DATA_BASE="$(mktemp -d /var/tmp/af-dist-test.XXXXXX)"
trap 'rm -rf "$WORK" "$DATA_BASE"' EXIT
CB2="$WORK/cb2/agent-fleet-$V"; mkdir -p "$CB2"
echo "services: {}" > "$CB2/docker-compose.yml"
cp "$ROOT/deploy/compose/.env.example" "$CB2/.env.example"
CL2="$WORK/compose2/v$V"; mkdir -p "$CL2"
tar czf "$CL2/agent-fleet-$V.tar.gz" -C "$WORK/cb2" "agent-fleet-$V"
( cd "$CL2" && sha256sum "agent-fleet-$V.tar.gz" > SHA256SUMS )
CBIN="$WORK/cbin"; mkdir -p "$CBIN"; DOCKER_LOG="$WORK/docker.log"
cat > "$CBIN/docker" <<'FAKE'
#!/bin/sh
echo "docker $*" >> "$DOCKER_LOG"
echo "${COMPOSE_PROFILES-unset} $*" >> "$DOCKER_LOG.profiles"
exit 0
FAKE
cat > "$CBIN/chown" <<'FAKE'
#!/bin/sh
echo "chown $*" >> "$DOCKER_LOG"
exit 0
FAKE
cat > "$CBIN/getent" <<'FAKE'
#!/bin/sh
[ "$1 $2" = "group docker" ] && echo "docker:x:4242:"
exit 0
FAKE
chmod +x "$CBIN/docker" "$CBIN/chown" "$CBIN/getent"
# docker as a program that reads stdin when told to: under `curl | bash` that would eat the script
# shellcheck disable=SC2016 # the stub's own variables, expanded when it runs
sed -i 's|^echo "docker \$\*" >> "\$DOCKER_LOG"|[ -z "${DOCKER_READ_STDIN:-}" ] \|\| cat > /dev/null\n&|' "$CBIN/docker"
# a network that must not be touched (curl/wget logging, failing)
NETBIN="$WORK/netbin"; mkdir -p "$NETBIN"
for t in curl wget; do
  # shellcheck disable=SC2016 # the stub's own variables, expanded when it runs
  printf '#!/bin/sh\necho "%s $*" >> "$NET_LOG"\nexit 7\n' "$t" > "$NETBIN/$t"; chmod +x "$NETBIN/$t"
done
echo ok > "$WORK/healthz"
run_compose() { # run_compose <dest> [VAR=value ...]; output in $WORK/c.out and c.err
  local dest="$1"; shift
  env PATH="$CBIN:$PATH" DOCKER_LOG="$DOCKER_LOG" AF_SKIP_PULL=1 AF_VERSION="$V" \
    AF_DIST_URL_BASE="file://$WORK/compose2" AF_DEST="$dest" AF_TTY=/nonexistent \
    AF_HEALTH_URL="file://$WORK/healthz" AF_INSTALL_HEALTH_TIMEOUT=3 "$@" \
    bash "$ICOMPOSE" > "$WORK/c.out" 2> "$WORK/c.err" < /dev/null
}
envval() { sed -n "s/^$2=//p" "$1" | head -1; }

echo "== case 17: install-compose.sh, answers from variables: .env written, secrets generated, data dir made =="
: > "$DOCKER_LOG"
D17="$WORK/dest17"
run_compose "$D17" AF_INSTALL_DOMAIN=af.example.org AF_INSTALL_IDP=google \
  AF_INSTALL_GOOGLE_CLIENT_ID=gid AF_INSTALL_GOOGLE_CLIENT_SECRET='g&s/e=c' \
  AF_INSTALL_ADMIN=root@example.org AF_INSTALL_DATA_DIR="$DATA_BASE/data17" \
  || { cat "$WORK/c.err"; fail "install-compose.sh failed with answers"; }
E17="$D17/agent-fleet-$V/.env"
[ -f "$E17" ] || fail ".env not written"
[ "$(envval "$E17" PUBLIC_DOMAIN)" = af.example.org ] || fail "PUBLIC_DOMAIN"
[ "$(envval "$E17" PUBLIC_BASE_URL)" = https://af.example.org ] || fail "PUBLIC_BASE_URL"
grep -qxF 'COMPOSE_PROFILES=caddy' "$E17" || fail "Caddy was not enabled by default"
[ "$(envval "$E17" GOOGLE_OAUTH_CLIENT_ID)" = gid ] || fail "Google client ID"
[ "$(envval "$E17" GOOGLE_OAUTH_CLIENT_SECRET)" = 'g&s/e=c' ] || fail "Google secret (& / = survive)"
for f in "$D17/agent-fleet-$V"/.env.*; do
  case "$f" in */.env.example) ;; *) [ ! -e "$f" ] || fail "a temporary .env file or directory was left behind: $f" ;; esac
done
[ "$(envval "$E17" SUPER_ADMIN_EMAILS)" = root@example.org ] || fail "SUPER_ADMIN_EMAILS"
[ "$(envval "$E17" AF_OAUTH_ALLOWED_EMAILS)" = root@example.org ] || fail "allowed defaults to the administrator"
[ -z "$(envval "$E17" AF_OAUTH_ALLOWED_DOMAINS)" ] || fail "the template's example.com domain was left allowed"
[ "$(envval "$E17" DOCKER_GID)" = 4242 ] || fail "DOCKER_GID not taken from the docker group"
[ "$(envval "$E17" DATA_DIR)" = "$DATA_BASE/data17" ] || fail "DATA_DIR"
[ "$(envval "$E17" AF_PROVISION)" = invite ] || fail "AF_PROVISION default"
mk="$(envval "$E17" AF_MASTER_KEY)"; ck="$(envval "$E17" AF_COOKIE_SECRET)"
{ [ "${#mk}" -ge 40 ] && [ "${#ck}" -ge 40 ] && [ "$mk" != "$ck" ]; } || fail "secrets not generated"
[ "$(cat "$WORK/c.err" "$WORK/c.out" | grep -cF "$mk")" = 1 ] || fail "generated AF_MASTER_KEY was not shown exactly once"
if grep -qF "$ck" "$WORK/c.err" "$WORK/c.out"; then fail "AF_COOKIE_SECRET was printed"; fi
[ "$(stat -c %a "$E17")" = 600 ] || fail ".env is not mode 600"
[ -d "$DATA_BASE/data17" ] || fail "DATA_DIR not created"
grep -qF "chown 1000:1000 $DATA_BASE/data17" "$DOCKER_LOG" || fail "DATA_DIR not handed to 1000:1000"
if grep -q "compose up" "$DOCKER_LOG"; then fail "started without being asked"; fi
# only the keys the answers cover differ from the template
[ "$(diff "$ROOT/deploy/compose/.env.example" "$E17" | grep -c '^>')" -le 14 ] || fail ".env differs from the template in too many lines"
echo "ok"

echo "== case 18: re-running on a configured directory changes nothing =="
cp -p "$E17" "$WORK/env17.before"; : > "$DOCKER_LOG"
run_compose "$D17" AF_INSTALL_DOMAIN=other.example.org AF_INSTALL_IDP=none AF_INSTALL_ADMIN=x@example.org \
  || { cat "$WORK/c.err"; fail "re-run failed"; }
cmp -s "$E17" "$WORK/env17.before" || fail "an existing .env was modified"
grep -q "not touched" "$WORK/c.out" || fail "no note that .env was kept"
echo "ok"

echo "== case 19: answers file + AF_INSTALL_UP=1 starts and waits for healthz; OIDC keys =="
: > "$DOCKER_LOG"
MK19="$(head -c 32 /dev/urandom | base64 | tr -d '\n')" # built at run time: no credential-shaped literal
cat > "$WORK/answers19" <<ANS
# comments and blank lines are fine

AF_INSTALL_DOMAIN=console.example.net
AF_INSTALL_TLS=external
AF_INSTALL_IDP=oidc
AF_INSTALL_OIDC_ID=entra
AF_INSTALL_OIDC_ISSUER=https://login.example.net/tenant/v2.0
AF_INSTALL_OIDC_CLIENT_ID="cid"
AF_INSTALL_OIDC_CLIENT_SECRET=csecret
AF_INSTALL_OIDC_TRUST=issuer
AF_INSTALL_ADMIN=a@example.net,b@example.net
AF_INSTALL_ALLOWED=@example.net,partner@example.com
AF_INSTALL_PROVISION=auto
AF_INSTALL_MASTER_KEY=$MK19
AF_INSTALL_UP=1
AF_INSTALL_HEALTH_TIMEOUT=3
ANS
sed -i 's/$/\r/' "$WORK/answers19" # a file saved on Windows
D19="$WORK/dest19"
run_compose "$D19" AF_INSTALL_ANSWERS="$WORK/answers19" AF_INSTALL_DATA_DIR="$DATA_BASE/data19" AF_INSTALL_DOCKER_GID=1 \
  AF_SKIP_PULL= COMPOSE_PROFILES=caddy \
  || { cat "$WORK/c.err"; fail "install-compose.sh failed with an answers file"; }
E19="$D19/agent-fleet-$V/.env"
[ "$(envval "$E19" AF_OIDC_PROVIDERS)" = entra ] || fail "AF_OIDC_PROVIDERS"
grep -qxF 'COMPOSE_PROFILES=' "$E19" || fail "external TLS did not disable Caddy"
grep -qxF ' compose --env-file .env.example pull' "$DOCKER_LOG.profiles" || fail "external TLS pull enabled Caddy"
grep -qxF ' compose up -d' "$DOCKER_LOG.profiles" || fail "external TLS startup enabled Caddy"
[ "$(envval "$E19" AF_OIDC_ENTRA_ISSUER)" = https://login.example.net/tenant/v2.0 ] || fail "issuer"
[ "$(envval "$E19" AF_OIDC_ENTRA_CLIENT_ID)" = cid ] || fail "quotes in the answers file were kept"
[ "$(envval "$E19" AF_OIDC_ENTRA_TRUST)" = issuer ] || fail "trust"
[ "$(envval "$E19" AF_OAUTH_ALLOWED_DOMAINS)" = example.net ] || fail "allowed domain"
[ "$(envval "$E19" AF_OAUTH_ALLOWED_EMAILS)" = partner@example.com ] || fail "allowed address"
[ "$(envval "$E19" AF_PROVISION)" = auto ] || fail "AF_PROVISION"
[ "$(envval "$E19" AF_MASTER_KEY)" = "$MK19" ] || fail "supplied master key was replaced"
if grep -qF "$MK19" "$WORK/c.err"; then fail "a master key the caller supplied was printed"; fi
grep -q "^docker compose up -d" "$DOCKER_LOG" || fail "compose up not run"
grep -q "is running" "$WORK/c.out" || fail "no running message"
echo notok > "$WORK/healthz"; rc=0
run_compose "$WORK/dest19b" AF_INSTALL_ANSWERS="$WORK/answers19" AF_INSTALL_DATA_DIR="$DATA_BASE/data19" || rc=$?
echo ok > "$WORK/healthz"
[ "$rc" = 1 ] || fail "expected exit 1 when healthz never says ok, got $rc"
echo "== case 19a: external TLS rejects a bundle without the Caddy profile =="
LEGACY="$WORK/legacy/agent-fleet-$V"
mkdir -p "$LEGACY" "$WORK/legacy-release/v$V"
cp "$CB2/docker-compose.yml" "$LEGACY/docker-compose.yml"
sed '/^COMPOSE_PROFILES=/d' "$CB2/.env.example" > "$LEGACY/.env.example"
(
  cd "$WORK/legacy-release/v$V"
  tar czf "agent-fleet-$V.tar.gz" -C "$WORK/legacy" "agent-fleet-$V"
  sha256sum "agent-fleet-$V.tar.gz" > SHA256SUMS
)
rc=0
run_compose "$WORK/dest19legacy" AF_INSTALL_ANSWERS="$WORK/answers19" \
  AF_DIST_URL_BASE="file://$WORK/legacy-release" || rc=$?
[ "$rc" = 1 ] || fail "legacy bundle accepted external TLS"
grep -q 'does not support disabling Caddy' "$WORK/c.err" || fail "missing legacy bundle explanation"
[ ! -e "$WORK/dest19legacy/agent-fleet-$V/.env" ] || fail "legacy bundle wrote .env for external TLS"
echo "ok"

echo "== case 19b: each /healthz probe and sleep is cut to the time left =="
SLOWBIN="$WORK/slowbin"; mkdir -p "$SLOWBIN"; WAIT_LOG="$WORK/wait.log"
# downloads go to the real curl; a probe (-m) hangs for as long as it was allowed to
cat > "$SLOWBIN/curl" <<FAKE
#!/bin/sh
if [ "\$1 \$2" = "-fsS -m" ]; then echo "probe \$3" >> "$WAIT_LOG"; "$(command -v sleep)" "\$3"; exit 28; fi
exec "$(command -v curl)" "\$@"
FAKE
cat > "$SLOWBIN/sleep" <<FAKE
#!/bin/sh
echo "sleep \$1" >> "$WAIT_LOG"
exec "$(command -v sleep)" "\$1"
FAKE
chmod +x "$SLOWBIN/curl" "$SLOWBIN/sleep"
for limit in 2 4; do # 2: shorter than one probe; 4: one probe leaves less than one sleep
  : > "$WAIT_LOG"; rc=0
  run_compose "$WORK/dest19c$limit" PATH="$SLOWBIN:$CBIN:$PATH" AF_INSTALL_ANSWERS="$WORK/answers19" \
    AF_INSTALL_DATA_DIR="$DATA_BASE/data19" AF_INSTALL_HEALTH_TIMEOUT="$limit" || rc=$?
  [ "$rc" = 1 ] || { cat "$WORK/c.err"; fail "expected exit 1 from a hanging healthz, got $rc"; }
  grep -q '^probe ' "$WAIT_LOG" || fail "healthz was never probed"
  waited="$(awk '{ s += $2 } END { print s + 0 }' "$WAIT_LOG")"
  [ "$waited" -le "$limit" ] || { cat "$WAIT_LOG"; fail "probes and sleeps add up to ${waited}s for a ${limit}s limit"; }
done
echo "ok"

echo "== case 20: answers are validated before anything is downloaded =="
rc=0
run_compose "$WORK/dest20" AF_INSTALL_DOMAIN=af.example.org || rc=$?
[ "$rc" = 2 ] || fail "expected exit 2 for a missing answer, got $rc"
grep -q "AF_INSTALL_IDP is required" "$WORK/c.err" || { cat "$WORK/c.err"; fail "no message naming the missing answer"; }
[ ! -e "$WORK/dest20" ] || fail "downloaded before validating"
rc=0
run_compose "$WORK/dest20" AF_INSTALL_DOMAIN=af.example.org AF_INSTALL_IDP=google AF_INSTALL_GOOGLE_CLIENT_ID=g \
  AF_INSTALL_GOOGLE_CLIENT_SECRET='has space' AF_INSTALL_ADMIN=a@example.org || rc=$?
{ [ "$rc" = 2 ] && grep -q "must not contain" "$WORK/c.err"; } || fail "an unsafe secret was accepted"
rc=0
run_compose "$WORK/dest20" AF_INSTALL_DOMAIN=af.example.org AF_INSTALL_IDP=none AF_INSTALL_ADMIN=a@example.org \
  AF_INSTALL_DATA_DIR=/tmp/af || rc=$?
{ [ "$rc" = 2 ] && grep -q "under /tmp" "$WORK/c.err"; } || fail "DATA_DIR under /tmp was accepted"
echo "ok"

echo "== case 20b: more answers refused before any network or download =="
BASE20=(AF_INSTALL_DOMAIN=af.example.org AF_INSTALL_IDP=none AF_INSTALL_ADMIN=a@example.org)
refused() { # refused <message-fragment> <extra VAR=value ...>
  local frag="$1" rc=0; shift
  NET_LOG="$WORK/net.log" run_compose "$WORK/dest20b" PATH="$NETBIN:$CBIN:$PATH" AF_VERSION= AF_DIST_URL_BASE= "${BASE20[@]}" "$@" || rc=$?
  [ "$rc" = 2 ] || { cat "$WORK/c.err"; fail "expected exit 2 for: $*, got $rc"; }
  grep -qF -- "$frag" "$WORK/c.err" || { cat "$WORK/c.err"; fail "no '$frag' for: $*"; }
}
: > "$WORK/net.log"
refused "choose caddy or external" AF_INSTALL_TLS=invalid
refused "at least 32 bytes" AF_INSTALL_MASTER_KEY=tooshort
# 44 hex digits are 22 bytes to the Control Plane (built at run time: no credential-shaped literal)
refused "at least 32 bytes" AF_INSTALL_MASTER_KEY="$(printf '%s' 01234567 89abcdef 01234567 89abcdef 01234567 89ab)"
refused "repeated pattern" AF_INSTALL_COOKIE_SECRET=gggggggggggggggggggggggggggggggggggggggggggggggggggg
# shellcheck disable=SC2016 # a literal $ is the point
refused "is not an email address" 'AF_INSTALL_ADMIN=admin$UNSET@example.org'
refused "not covered" AF_INSTALL_ALLOWED=partner.example.net
refused "not a domain" AF_INSTALL_ALLOWED=@a@example.org
refused "plain absolute path" AF_INSTALL_DATA_DIR=/var/../tmp/af
refused "plain absolute path" AF_INSTALL_DATA_DIR=/srv/af:data
refused "number of seconds" AF_INSTALL_HEALTH_TIMEOUT=soon
refused "number of seconds" AF_INSTALL_HEALTH_TIMEOUT=0
refused "number of seconds" AF_INSTALL_HEALTH_TIMEOUT=99999
refused "root directory" AF_INSTALL_DATA_DIR=/
mkdir -p "$DATA_BASE/links"; ln -sfn /tmp "$DATA_BASE/links/t"
refused "not a place for data" AF_INSTALL_DATA_DIR="$DATA_BASE/links/t/af-data"
refused "not a place for data" AF_INSTALL_DATA_DIR="$DATA_BASE/links/t/not/yet/there"
[ ! -s "$WORK/net.log" ] || { cat "$WORK/net.log"; fail "the network was touched before the answers were validated"; }
# keys the Control Plane would refuse after decoding them (built at run time)
refused "repeated pattern" AF_INSTALL_MASTER_KEY="$(printf 'ABCD%.0s' 1 2 3 4 5 6 7 8 | base64 | tr -d '\n')"
refused "repeated pattern" AF_INSTALL_MASTER_KEY="$(printf '01234567%.0s' 1 2 3 4 5 6 7 8)"
refused "at least 32 bytes" AF_INSTALL_COOKIE_SECRET="$(head -c 31 /dev/urandom | base64 | tr -d '\n')"
[ ! -s "$WORK/net.log" ] || fail "the network was touched before the keys were checked"
# and every form it accepts passes: hex, URL-safe unpadded base64, a long passphrase
for key in "$(head -c 32 /dev/urandom | od -An -v -tx1 | tr -d ' \n')" \
  "$(head -c 32 /dev/urandom | base64 | tr -d '=\n' | tr '+/' '-_')" \
  "$(printf '%s.' correct horse battery staple and a few more words)"; do
  rm -rf "$WORK/dest20key"
  run_compose "$WORK/dest20key" "${BASE20[@]}" AF_INSTALL_MASTER_KEY="$key" AF_INSTALL_DATA_DIR="$DATA_BASE/data20key" \
    || { cat "$WORK/c.err"; fail "a ${#key}-character key the Control Plane accepts was refused"; }
done
# no version given and an answer missing: still no network
rc=0
NET_LOG="$WORK/net.log" run_compose "$WORK/dest20b" PATH="$NETBIN:$CBIN:$PATH" AF_VERSION= AF_DIST_URL_BASE= AF_INSTALL_DOMAIN=af.example.org || rc=$?
[ "$rc" = 2 ] && [ ! -s "$WORK/net.log" ] || fail "a missing answer was reported only after going to the network"
# the wait time is checked on a terminal run too, before anything is asked
printf 'x\n' > "$WORK/tty20"; rc=0
run_compose "$WORK/dest20g" AF_TTY="$WORK/tty20" AF_INSTALL_HEALTH_TIMEOUT=soon || rc=$?
{ [ "$rc" = 2 ] && grep -q "number of seconds" "$WORK/c.err"; } || fail "a bad AF_INSTALL_HEALTH_TIMEOUT passed on a terminal run"
# addresses compare the way the Control Plane does: case-insensitively; and 08 is eight, not octal
run_compose "$WORK/dest20f" AF_INSTALL_DOMAIN=af.example.org AF_INSTALL_IDP=none AF_INSTALL_ADMIN=A@EXAMPLE.ORG \
  AF_INSTALL_ALLOWED=@example.org AF_INSTALL_DATA_DIR="$DATA_BASE/data20f" AF_INSTALL_HEALTH_TIMEOUT=08 \
  || { cat "$WORK/c.err"; fail "a mixed-case administrator was refused"; }
# ... non-ASCII letters included
run_compose "$WORK/dest20u" LC_ALL=C.UTF-8 AF_INSTALL_DOMAIN=af.example.org AF_INSTALL_IDP=none \
  AF_INSTALL_ADMIN=Éric@example.org AF_INSTALL_ALLOWED=éric@example.org AF_INSTALL_DATA_DIR="$DATA_BASE/data20u" \
  || { cat "$WORK/c.err"; fail "a non-ASCII administrator differing only in case was refused"; }
# a stray wait time does not stop a fetch-only run; on a configuring run 08 is eight seconds
run_compose "$WORK/dest20i" AF_INSTALL_HEALTH_TIMEOUT=soon || { cat "$WORK/c.err"; fail "a stray AF_INSTALL_HEALTH_TIMEOUT stopped a fetch-only run"; }
run_compose "$WORK/dest20j" AF_INSTALL_DOMAIN=af.example.org AF_INSTALL_IDP=google AF_INSTALL_GOOGLE_CLIENT_ID=g \
  AF_INSTALL_GOOGLE_CLIENT_SECRET=s AF_INSTALL_ADMIN=a@example.org AF_INSTALL_DATA_DIR="$DATA_BASE/data20j" \
  AF_INSTALL_UP=1 AF_INSTALL_HEALTH_TIMEOUT=08 || { cat "$WORK/c.err"; fail "start with a 08 second wait failed"; }
grep -q "up to 8s" "$WORK/c.err" || fail "08 was not read as eight seconds"
# an unreadable answers file does not stop a fetch-only run
run_compose "$WORK/dest20c" AF_SKIP_CONFIG=1 AF_INSTALL_ANSWERS=/nonexistent || { cat "$WORK/c.err"; fail "AF_SKIP_CONFIG=1 still read the answers file"; }
echo "ok"

echo "== case 20f: an empty answer is an answer: exit 2, no prompt, no fetch-only fallback =="
printf 'x\n' > "$WORK/tty20f"
printf '%s\n' AF_INSTALL_DOMAIN=af.example.org AF_INSTALL_IDP=none AF_INSTALL_ADMIN=a@example.org > "$WORK/answers20f"
for tty in /nonexistent "$WORK/tty20f"; do
  for given in "" "$WORK/answers20f"; do # alone, and overriding a value of the answers file
    rc=0
    run_compose "$WORK/dest20f2" AF_TTY="$tty" AF_INSTALL_ANSWERS="$given" AF_INSTALL_DOMAIN= || rc=$?
    { [ "$rc" = 2 ] && grep -q "AF_INSTALL_DOMAIN is required" "$WORK/c.err"; } \
      || { cat "$WORK/c.err"; fail "an empty AF_INSTALL_DOMAIN gave rc=$rc (tty=$tty answers=$given)"; }
    [ ! -e "$WORK/dest20f2" ] || fail "downloaded before rejecting an empty answer"
  done
done
echo "ok"

echo "== case 20g: .env turning into a directory just before the publish fails the run =="
LNBIN="$WORK/lnbin"; mkdir -p "$LNBIN"
cat > "$LNBIN/ln" <<FAKE
#!/bin/sh
for last in "\$@"; do :; done
case "\$last" in
  */.env)
    if [ "\$RACE" = dir ]; then mkdir "\$last"; else "$(command -v ln)" -s "$WORK/elsewhere" "\$last"; fi
    echo raced >> "$WORK/race.log" ;;
esac
exec "$(command -v ln)" "\$@"
FAKE
chmod +x "$LNBIN/ln"
for race in dir link; do
  rm -rf "$WORK/elsewhere"; mkdir "$WORK/elsewhere"; : > "$WORK/race.log"; rc=0
  run_compose "$WORK/dest20r$race" PATH="$LNBIN:$CBIN:$PATH" RACE="$race" "${BASE20[@]}" \
    AF_INSTALL_DATA_DIR="$DATA_BASE/data20r" || rc=$?
  grep -q raced "$WORK/race.log" || fail "the destination was not created before the publish"
  { [ "$rc" = 1 ] && grep -q "could not create" "$WORK/c.err"; } \
    || { cat "$WORK/c.err"; fail ".env as a $race at publish time gave rc=$rc"; }
  T20R="$WORK/dest20r$race/agent-fleet-$V"
  [ -z "$(find "$T20R/.env/" "$WORK/elsewhere" -type f)" ] || fail "the secrets were linked inside the $race"
  for f in "$T20R"/.env.*; do
    case "$f" in */.env.example) ;; *) [ ! -e "$f" ] || fail "work files were left behind: $f" ;; esac
  done
done
echo "ok"

# a template default that leads into /tmp is refused too, with nothing published
CB3="$WORK/cb3/agent-fleet-$V"; mkdir -p "$CB3" "$WORK/compose3/v$V"
cp "$CB2/docker-compose.yml" "$CB3/"
sed "s|^DATA_DIR=.*|DATA_DIR=$DATA_BASE/links/t/default|" "$CB2/.env.example" > "$CB3/.env.example"
tar czf "$WORK/compose3/v$V/agent-fleet-$V.tar.gz" -C "$WORK/cb3" "agent-fleet-$V"
( cd "$WORK/compose3/v$V" && sha256sum "agent-fleet-$V.tar.gz" > SHA256SUMS )
rc=0
run_compose "$WORK/dest20k" AF_DIST_URL_BASE="file://$WORK/compose3" "${BASE20[@]}" || rc=$?
{ [ "$rc" = 1 ] && grep -q "not a place for data" "$WORK/c.err"; } || { cat "$WORK/c.err"; fail "a template default leading into /tmp was accepted (rc=$rc)"; }
[ ! -e "$WORK/dest20k/agent-fleet-$V/.env" ] || fail "a .env was published with an unsafe default DATA_DIR"
echo "ok"

echo "== case 20c: a failing secret generator stops the run with no .env =="
FAILBIN="$WORK/failbin"; mkdir -p "$FAILBIN"
printf '#!/bin/sh\nexit 1\n' > "$FAILBIN/head"; chmod +x "$FAILBIN/head"
rc=0
run_compose "$WORK/dest20d" PATH="$FAILBIN:$CBIN:$PATH" "${BASE20[@]}" AF_INSTALL_DATA_DIR="$DATA_BASE/data20d" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1 when the secret cannot be generated, got $rc"
[ ! -e "$WORK/dest20d/agent-fleet-$V/.env" ] || fail "a .env with an empty secret was written"
echo "ok"

echo "== case 20e: a failure after the secrets are written leaves no .env and no work files =="
MVBIN="$WORK/mvbin"; mkdir -p "$MVBIN"
# fails only once the work file holds the master key (the secrets are already written)
cat > "$MVBIN/mv" <<'FAKE'
#!/bin/sh
if grep -q '^AF_MASTER_KEY=.' "$1" 2>/dev/null; then echo "injected" >> "$DOCKER_LOG"; exit 1; fi
exec /bin/mv "$@"
FAKE
chmod +x "$MVBIN/mv"
: > "$DOCKER_LOG"
rc=0
run_compose "$WORK/dest20h" PATH="$MVBIN:$CBIN:$PATH" "${BASE20[@]}" AF_INSTALL_DATA_DIR="$DATA_BASE/data20h" || rc=$?
[ "$rc" != 0 ] || fail "a failing rewrite was reported as success"
grep -q injected "$DOCKER_LOG" || fail "the failure was not injected after the secrets were written"
[ ! -e "$WORK/dest20h/agent-fleet-$V/.env" ] || fail "a .env was published after a failed rewrite"
for f in "$WORK/dest20h/agent-fleet-$V"/.env.*; do
  case "$f" in */.env.example) ;; *) [ ! -e "$f" ] || fail "work files were left behind: $f" ;; esac
done
echo "ok"

echo "== case 20d: docker may not read the script from stdin under curl | bash =="
: > "$DOCKER_LOG"
rc=0
cat "$ICOMPOSE" | env PATH="$CBIN:$PATH" DOCKER_LOG="$DOCKER_LOG" DOCKER_READ_STDIN=1 AF_VERSION="$V" \
  AF_DIST_URL_BASE="file://$WORK/compose2" AF_DEST="$WORK/dest20e" AF_TTY=/nonexistent \
  AF_HEALTH_URL="file://$WORK/healthz" AF_INSTALL_HEALTH_TIMEOUT=3 AF_INSTALL_UP=1 \
  AF_INSTALL_DOMAIN=af.example.org AF_INSTALL_IDP=google AF_INSTALL_GOOGLE_CLIENT_ID=g \
  AF_INSTALL_GOOGLE_CLIENT_SECRET=s AF_INSTALL_ADMIN=a@example.org AF_INSTALL_DATA_DIR="$DATA_BASE/data20e" \
  bash > "$WORK/c.out" 2> "$WORK/c.err" || rc=$?
{ [ "$rc" = 0 ] && grep -q "is running" "$WORK/c.out"; } || { cat "$WORK/c.err"; fail "the script was cut short while docker ran (rc=$rc)"; }
echo "ok"

echo "== case 21: no answers and no terminal: only the bundle is fetched (as before) =="
run_compose "$WORK/dest21" || { cat "$WORK/c.err"; fail "fetch-only run failed"; }
[ -f "$WORK/dest21/agent-fleet-$V/docker-compose.yml" ] || fail "bundle not extracted"
[ ! -e "$WORK/dest21/agent-fleet-$V/.env" ] || fail ".env written without answers"
grep -q "cp .env.example .env" "$WORK/c.out" || fail "manual steps missing"
run_compose "$WORK/dest21b" AF_INSTALL_DOMAIN=af.example.org AF_SKIP_CONFIG=1 \
  || { cat "$WORK/c.err"; fail "AF_SKIP_CONFIG run failed"; }
[ ! -e "$WORK/dest21b/agent-fleet-$V/.env" ] || fail "AF_SKIP_CONFIG=1 still wrote .env"
echo "ok"

echo "== case 22: interactive run on a terminal (AF_TTY): prompts, hidden secrets, start =="
: > "$DOCKER_LOG"
# answers, in the order asked: domain, TLS, IdP, client ID, client secret, administrator,
# allowed (Enter = default), provision (Enter), data dir, "press Enter" after the
# master key, start now?
printf '%s\n' af.example.org '' google gid gsecret admin@example.org '' '' "$DATA_BASE/data22" '' y > "$WORK/tty22"
run_compose "$WORK/dest22" AF_TTY="$WORK/tty22" || { cat "$WORK/c.err"; fail "interactive run failed"; }
E22="$WORK/dest22/agent-fleet-$V/.env"
[ "$(envval "$E22" PUBLIC_DOMAIN)" = af.example.org ] || fail "interactive domain"
grep -qxF 'COMPOSE_PROFILES=caddy' "$E22" || fail "interactive default did not enable Caddy"
[ "$(envval "$E22" AF_OAUTH_ALLOWED_EMAILS)" = admin@example.org ] || fail "interactive allowed default"
[ "$(envval "$E22" AF_PROVISION)" = invite ] || fail "interactive provision default"
grep -q "^docker compose up -d" "$DOCKER_LOG" || fail "interactive start not run"
if grep -qF gsecret "$WORK/c.err" "$WORK/c.out"; then fail "the client secret was echoed"; fi
# an invalid answer is asked again; IdP none never offers to start
printf '%s\n' not-a-domain af.example.org external none a@example.org '' '' "$DATA_BASE/data22b" '' > "$WORK/tty22b"
: > "$DOCKER_LOG"
run_compose "$WORK/dest22b" AF_TTY="$WORK/tty22b" || { cat "$WORK/c.err"; fail "re-ask run failed"; }
grep -q "must be a DNS name" "$WORK/c.err" || fail "an invalid domain was not rejected"
[ "$(envval "$WORK/dest22b/agent-fleet-$V/.env" PUBLIC_DOMAIN)" = af.example.org ] || fail "re-asked domain"
grep -qxF 'COMPOSE_PROFILES=' "$WORK/dest22b/agent-fleet-$V/.env" || fail "interactive external TLS did not disable Caddy"
if grep -q "compose up" "$DOCKER_LOG"; then fail "started with no sign-in provider"; fi
echo "ok"

echo "== case 22b: on a real pseudo-terminal the client secret is not echoed =="
# AF_TTY above is a plain file, where echo cannot show. Here each answer is typed after its
# prompt, as a person would, and everything the terminal echoes back is collected.
cat > "$WORK/pty22.py" <<'PY'
import os, select, subprocess, sys, termios, time

installer, data_dir = sys.argv[1], sys.argv[2]
master, slave = os.openpty()
p = subprocess.Popen(["bash", installer], env=dict(os.environ, AF_TTY=os.ttyname(slave)),
                     stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
err, echoed = b"", b""
deadline = time.monotonic() + 60

def pump():
    global err, echoed
    if time.monotonic() > deadline:
        p.kill()
        sys.exit("timed out; stderr so far:\n" + err.decode(errors="replace"))
    for f in select.select([master, p.stderr], [], [], 0.05)[0]:
        if f == master:
            echoed += os.read(master, 4096)
        else:
            err += os.read(p.stderr.fileno(), 4096)

seen = 0
for prompt, answer in [("DNS name", "af.example.org"), ("HTTPS terminate", "caddy"), ("Sign-in provider", "google"),
                       ("OAuth client ID", "shown-client-id"), ("OAuth client secret", "hidden-client-secret"),
                       ("First administrator", "admin@example.org"), ("Who may sign in", ""),
                       ("Anyone else", ""), ("Data directory", data_dir),
                       ("Press Enter", ""), ("Start it now", "n")]:
    while prompt.encode() not in err[seen:]:
        if p.poll() is not None:
            sys.exit("the installer ended before asking %r:\n%s" % (prompt, err.decode(errors="replace")))
        pump()
    seen = err.index(prompt.encode(), seen) + len(prompt)
    if "secret" in prompt:
        # read -s turns echo off after the prompt is printed: type once it has, or give up
        # after a while so that an installer that never does shows up in the echo
        until = time.monotonic() + 3
        while termios.tcgetattr(slave)[3] & termios.ECHO and time.monotonic() < until:
            time.sleep(0.02)
    os.write(master, (answer + "\n").encode())
while p.poll() is None:
    pump()
while select.select([master], [], [], 0.2)[0]:
    echoed += os.read(master, 4096)
sys.stdout.write(echoed.decode(errors="replace"))
if p.returncode:
    sys.stderr.write(err.decode(errors="replace"))
sys.exit(p.returncode)
PY
env PATH="$CBIN:$PATH" DOCKER_LOG="$DOCKER_LOG" AF_SKIP_PULL=1 AF_VERSION="$V" \
  AF_DIST_URL_BASE="file://$WORK/compose2" AF_DEST="$WORK/dest22p" \
  python3 -I "$WORK/pty22.py" "$ICOMPOSE" "$DATA_BASE/data22p" > "$WORK/echo22.txt" 2> "$WORK/err22p.txt" \
  || { cat "$WORK/err22p.txt"; fail "the run on a pseudo-terminal failed"; }
grep -q shown-client-id "$WORK/echo22.txt" || fail "the terminal echoed nothing: this check would prove nothing"
if grep -q hidden-client-secret "$WORK/echo22.txt"; then fail "the terminal echoed the client secret"; fi
[ "$(envval "$WORK/dest22p/agent-fleet-$V/.env" GOOGLE_OAUTH_CLIENT_SECRET)" = hidden-client-secret ] \
  || fail "the typed secret did not reach .env"
echo "ok"

echo "== case 23: an existing .env is kept whatever the answers say =="
mkdir -p "$WORK/dest23/agent-fleet-$V"; cp -R "$CB2/." "$WORK/dest23/agent-fleet-$V/"
echo "KEEP=me" > "$WORK/dest23/agent-fleet-$V/.env"
run_compose "$WORK/dest23" AF_INSTALL_DOMAIN=af.example.org AF_INSTALL_IDP=none AF_INSTALL_ADMIN=a@example.org
[ "$(cat "$WORK/dest23/agent-fleet-$V/.env")" = "KEEP=me" ] || fail "a pre-existing .env was replaced"
# with the version pinned, an existing .env is found before any answer is looked at
run_compose "$WORK/dest23" AF_INSTALL_UP=1 || { cat "$WORK/c.err"; fail "an incomplete answer set stopped a run that keeps .env"; }
[ "$(cat "$WORK/dest23/agent-fleet-$V/.env")" = "KEEP=me" ] || fail ".env changed on the incomplete re-run"
# a fetch-only run must not tell the reader to copy the template over a configured .env
run_compose "$WORK/dest23" AF_SKIP_CONFIG=1 || { cat "$WORK/c.err"; fail "fetch-only re-run failed"; }
grep -q "Next steps" "$WORK/c.out" || fail "no next steps on a fetch-only re-run"
if grep -q "cp .env.example" "$WORK/c.out"; then fail "told to overwrite an existing .env"; fi
# on a Mac the start command carries the overlay even when .env is kept
run_compose "$WORK/dest23" AF_OS=Darwin || { cat "$WORK/c.err"; fail "kept .env on Darwin failed"; }
grep -q "docker compose -f docker-compose.yml -f docker-compose.macos.yml up -d" "$WORK/c.out" || fail "no overlay in the Mac start command"
echo "ok"

echo "== dist stub test OK =="
