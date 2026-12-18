#!/bin/sh
# Publishes the release in $DIST: the release of its own tag, then the fixed channel release.
# Safe to re-run after a failure half-way. The tag's release, once published, is the source of
# truth: a re-run verifies it (signature, files, version and download URLs of THIS tag) and
# reuses its manifest and signatures. The installers are always this run's own stamped copies
# in $DIST, never files taken from a release, since nothing signs them. Whether the channel
# may move is decided from the list of published releases alone (this version must be newer
# than every other stable one and not older than the version the channel already serves), so a
# half-replaced channel cannot block a re-run, and a recalled per-version release or a listing
# that is cut off cannot roll the channel back. Recovery from a stop between two channel uploads is to run this again.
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

# The other published (not draft) releases, from the full list. A list that reached its limit
# may be cut off, and then the newest release could be missing from it: stop instead.
listing=$(gh release list --limit 1000 --exclude-drafts --json tagName --jq '.[].tagName')
if [ "$(printf '%s\n' "$listing" | grep -c .)" -ge 1000 ]; then
  echo "::error::the release list reached its 1000-entry limit; cannot tell which version is newest"
  exit 1
fi
others=$(printf '%s\n' "$listing" | sed -n 's/^ssh-helper-v//p' | grep -vxF "${TAG#ssh-helper-v}" || true)

# The version the channel serves now is a floor too: a per-version release that was recalled
# after publishing no longer shows up in the list, but its manifest may still be on the channel.
# Only the version is read (unverified: it can only make this run more cautious, and whoever
# can edit the channel's files can do far worse). A channel that exists but whose manifest
# cannot be read is an error; one without a manifest yet (an interrupted first release) is not.
state=$(release_state "$CHANNEL")
if [ "$state" != missing ]; then
  assets=$(gh release view "$CHANNEL" --json assets --jq '.assets[].name')
  if printf '%s\n' "$assets" | grep -qxF manifest.json; then
    cur=$WORK/channel-current
    rm -rf "$cur"; mkdir -p "$cur"
    gh release download "$CHANNEL" --pattern manifest.json --dir "$cur"
    floor=$(sed -n 's/.*"version": *"\([^"]*\)".*/\1/p' "$cur/manifest.json" | sed -n 1p)
    case $floor in
      [0-9]*.[0-9]*.[0-9]*) others=$(printf '%s\n%s\n' "$others" "$floor") ;;
      *) echo "::error::the channel's manifest names no usable version"; exit 1 ;;
    esac
  fi
fi
rc=0
printf '%s\n' "$others" | "$RELEASE" channel-newest -version "$VERSION" || rc=$?
case $rc in
  0) ;;
  3) echo "::notice::a newer stable release is published; the channel is not moved"; exit 0 ;;
  *) exit 1 ;;
esac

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
