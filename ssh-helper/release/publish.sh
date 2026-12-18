#!/bin/sh
# Publishes the release in $DIST: the release of its own tag, then the fixed channel release.
# Safe to re-run after a failure half-way. The tag's release, once published, is the source of
# truth: a re-run verifies it (signature, files, version and download URLs of THIS tag) and
# reuses its manifest and signatures. The installers are always this run's own stamped copies
# in $DIST, never files taken from a release, since nothing signs them. Whether the channel
# may move is decided from the list of published releases alone (this version must be newer
# than every other stable one), so a half-replaced channel can neither block a re-run nor be
# used to roll back. Recovery from a stop between two channel uploads is to run this again.
# Needs: RELEASE, DIST, VERSION, PUBKEY, TAG, RELEASES_URL, GH_TOKEN, GITHUB_SHA, WORK.
set -eu
: "${RELEASE:?}" "${DIST:?}" "${VERSION:?}" "${PUBKEY:?}" "${TAG:?}" "${RELEASES_URL:?}" "${GITHUB_SHA:?}" "${WORK:?}"
CHANNEL=ssh-helper-channel
pre=
case "$VERSION" in *-rc.*) pre=--prerelease ;; esac

# Prints "exists", "missing" or fails: only gh's own "not found" counts as missing, so an
# outage cannot read as "no such release".
release_state() {
  if err=$(gh release view "$1" --json isDraft --jq '.isDraft' 2>&1); then
    case $err in true) echo draft ;; *) echo exists ;; esac
  else
    case $err in *"release not found"*) echo missing ;; *) echo "could not look up release $1: $err" >&2; return 1 ;; esac
  fi
}

state=$(release_state "$TAG")
case $state in
  draft) echo "::error::$TAG is a draft release; publish or delete it by hand first"; exit 1 ;;
  exists)
    echo "release $TAG exists: verifying it and resuming from it"
    existing=$WORK/existing
    rm -rf "$existing"; mkdir -p "$existing"
    gh release download "$TAG" --dir "$existing"
    "$RELEASE" verify -dir "$existing" -pub "$PUBKEY" -version "$VERSION" -base-url "$RELEASES_URL/$TAG"
    manifests=$existing
    ;;
  missing)
    # --latest=false: the repository's "latest" release is the product's, not the helper's.
    gh release create "$TAG" --verify-tag --latest=false $pre \
      --title "af-ssh-helper $VERSION" \
      --notes "Workspace SSH helper $VERSION. Every file is listed in manifest.json, which is signed (manifest.json.sig, manifest.json.sshsig)." \
      "$DIST"/af-ssh-helper_* "$DIST"/manifest.json "$DIST"/manifest.json.sig "$DIST"/manifest.json.sshsig \
      "$DIST"/SHA256SUMS "$DIST"/install.sh "$DIST"/install.ps1
    manifests=$DIST
    ;;
  *) exit 1 ;;
esac

# A release candidate never moves the channel members install and update from.
if [ -n "$pre" ]; then echo "pre-release: the channel is left alone"; exit 0; fi

# The other published (not draft) releases, from the full list; a failed listing stops here.
listing=$(gh release list --limit 1000 --exclude-drafts --json tagName --jq '.[].tagName')
others=$(printf '%s\n' "$listing" | sed -n 's/^ssh-helper-v//p' | grep -vxF "${TAG#ssh-helper-v}" || true)
rc=0
printf '%s\n' "$others" | "$RELEASE" channel-newest -version "$VERSION" || rc=$?
case $rc in
  0) ;;
  3) echo "::notice::a newer stable release is published; the channel is not moved"; exit 0 ;;
  *) exit 1 ;;
esac

state=$(release_state "$CHANNEL")
if [ "$state" = missing ]; then
  gh release create "$CHANNEL" --prerelease --latest=false --target "$GITHUB_SHA" \
    --title "af-ssh-helper channel" \
    --notes "Fixed URL of the newest stable af-ssh-helper: manifest and installers, replaced on every release. Versions are in the ssh-helper-v* releases."
fi
# The signatures go first, the manifest next: a reader between two uploads fails its signature
# check and is told to run again; it can never accept something unsigned.
gh release upload "$CHANNEL" --clobber "$manifests/manifest.json.sig" "$manifests/manifest.json.sshsig"
gh release upload "$CHANNEL" --clobber "$manifests/manifest.json"
gh release upload "$CHANNEL" --clobber "$DIST/install.sh" "$DIST/install.ps1"
echo "channel: $RELEASES_URL/$CHANNEL"
