#!/bin/sh
# Publishes the release in $DIST: the release of its own tag, then the fixed channel release.
# Safe to re-run after a failure half-way: an existing tag release is verified and reused, and
# the channel is only ever moved forward (or completed, when it holds half of this release).
# Needs: RELEASE, DIST, VERSION, PUBKEY, TAG, RELEASES_URL, GH_TOKEN, GITHUB_SHA, WORK (scratch dir).
set -eu
: "${RELEASE:?}" "${DIST:?}" "${VERSION:?}" "${PUBKEY:?}" "${TAG:?}" "${RELEASES_URL:?}" "${GITHUB_SHA:?}" "${WORK:?}"
CHANNEL=ssh-helper-channel
pre=
case "$VERSION" in *-rc.*) pre=--prerelease ;; esac

src=$DIST
if gh release view "$TAG" >/dev/null 2>&1; then
  echo "release $TAG exists: verifying its assets and resuming from them"
  src=$WORK/existing
  rm -rf "$src"; mkdir -p "$src"
  gh release download "$TAG" --dir "$src"
  "$RELEASE" verify -dir "$src" -pub "$PUBKEY"
else
  # --latest=false: the repository's "latest" release is the product's, not the helper's.
  gh release create "$TAG" --verify-tag --latest=false $pre \
    --title "af-ssh-helper $VERSION" \
    --notes "Workspace SSH helper $VERSION. Every file is listed in manifest.json, which is signed (manifest.json.sig, manifest.json.sshsig)." \
    "$DIST"/af-ssh-helper_* "$DIST"/manifest.json "$DIST"/manifest.json.sig "$DIST"/manifest.json.sshsig \
    "$DIST"/SHA256SUMS "$DIST"/install.sh "$DIST"/install.ps1
fi

# A release candidate never moves the channel members install and update from.
if [ -n "$pre" ]; then echo "pre-release: the channel is left alone"; exit 0; fi

cur=$WORK/channel-current
rm -rf "$cur"; mkdir -p "$cur"
if gh release view "$CHANNEL" >/dev/null 2>&1; then
  gh release download "$CHANNEL" --dir "$cur" --pattern 'manifest.json*' || true
else
  gh release create "$CHANNEL" --prerelease --latest=false --target "$GITHUB_SHA" \
    --title "af-ssh-helper channel" \
    --notes "Fixed URL of the newest stable af-ssh-helper: manifest and installers, replaced on every release. Versions are in the ssh-helper-v* releases."
fi
curarg=
if [ -f "$cur/manifest.json" ]; then curarg=$cur; fi
rc=0
"$RELEASE" channel-ok -dir "$src" -current "$curarg" -pub "$PUBKEY" || rc=$?
case $rc in
  0) ;;
  3) echo "::notice::the channel already serves this version or a newer one; not moved"; exit 0 ;;
  *) echo "::error::the channel's current files do not verify; not touching them"; exit 1 ;;
esac
# The signatures go first, the manifest next: a reader between two uploads fails its signature
# check and retries; it can never accept something unsigned. The installers carry the same key
# and the channel URL, so their order does not matter.
gh release upload "$CHANNEL" --clobber "$src/manifest.json.sig" "$src/manifest.json.sshsig"
gh release upload "$CHANNEL" --clobber "$src/manifest.json"
gh release upload "$CHANNEL" --clobber "$src/install.sh" "$src/install.ps1"
echo "channel: $RELEASES_URL/$CHANNEL"
