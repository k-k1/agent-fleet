#!/bin/sh
# Publishes the release in $DIST to the distribution repository $DIST_REPO (not to the
# repository the workflow runs in): the release of its own tag, then the fixed channel release.
# Safe to re-run after a failure half-way. The tag's release, once published, is the source of
# truth: a re-run verifies it (signature, files, version and download URLs of THIS tag) and
# reuses its manifest and signatures. The installers are always this run's own stamped copies
# in $DIST, never files taken from a release, since nothing signs them. Whether the channel
# may move is decided from the list of published releases alone (this version must be newer
# than every other stable one and not older than the version the channel already serves), so a
# half-replaced channel cannot block a re-run, and a recalled per-version release or a listing
# that is cut off cannot roll the channel back. Recovery from a stop between two channel uploads is to run this again.
#
# The distribution repository's "Latest" release belongs to the product: its installers, the
# update script and the Control Plane's release notice all follow `releases/latest`. Nothing
# here may ever become it. Both releases are created with --latest=false (a release candidate
# and the channel are also pre-releases, which GitHub never serves as latest), and on every way
# out of this script the latest release is read again and compared with what it was at the
# start; a run that finds it changed, or finds that it is not a product release (v<X.Y.Z>)
# to begin with, fails. The flag is what keeps the helper out of the place; the comparison
# only reports a change that it happens to see (a GitHub rule that changes, or a product
# release published meanwhile, shows up as one).
# What the comparison can see: the latest release at the start and at the end of the run, not
# in between (a helper release that held it for a moment and gave it back is not seen). A run
# that is cancelled (SIGINT, SIGTERM, SIGHUP) makes the same comparison on its way out, once
# the gh call it is waiting for returns. SIGKILL, a lost runner or a cancellation that outlasts
# its grace period cannot be trapped: nothing is checked then, and the next run's first
# comparison is against whatever the latest release is by then.
# A draft is never published by this script or by hand. A stable version's release created with
# files and interrupted leaves a draft; it is deleted and the job run again (published by hand
# it would get GitHub's default for "latest": the helper in the product's place). The channel
# is created without files, as a published pre-release, so a draft channel is not something
# this script makes: it is refused the same way.
#
# Every release command names the repository (--repo): the checkout this runs in is the
# private repository, whose releases are the wrong place.
# Needs: RELEASE, DIST, VERSION, PUBKEY, TAG, RELEASES_URL, DIST_REPO, GH_TOKEN, WORK.
set -eu
: "${RELEASE:?}" "${DIST:?}" "${VERSION:?}" "${PUBKEY:?}" "${TAG:?}" "${RELEASES_URL:?}" "${DIST_REPO:?}" "${GH_TOKEN:?}" "${WORK:?}"
CHANNEL=ssh-helper-channel
pre=
case "$VERSION" in *-rc.*) pre=--prerelease ;; esac

# ghd <gh command> <subcommand> [args]: the gh command, aimed at the distribution repository.
ghd() {
  _c=$1; _s=$2; shift 2
  gh "$_c" "$_s" --repo "$DIST_REPO" "$@"
}

# Prints the tag of the distribution repository's latest release. A lookup that fails (an
# outage, no latest release at all) fails too: when in doubt nothing is written.
read_latest() {
  if ! _t=$(gh api "repos/$DIST_REPO/releases/latest" --jq .tag_name 2>&1); then
    echo "::error::cannot read the latest release of $DIST_REPO: $_t" >&2
    return 1
  fi
  printf '%s\n' "$_t"
}

# The same, and it must be a product release.
product_latest() {
  _t=$(read_latest) || return 1
  if ! printf '%s\n' "$_t" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then
    echo "::error::the latest release of $DIST_REPO is '$_t', not a product release (v<X.Y.Z>); fix it first (gh release edit <product tag> --repo $DIST_REPO --latest)" >&2
    return 1
  fi
  printf '%s\n' "$_t"
}

# The branch a new tag is created on: the distribution repository's own default branch, never
# a commit of the repository this runs in (it does not exist there).
default_branch() {
  _b=$(gh api "repos/$DIST_REPO" --jq .default_branch) && [ -n "$_b" ] \
    || { echo "::error::cannot read the default branch of $DIST_REPO" >&2; return 1; }
  printf '%s\n' "$_b"
}

latest_before=$(product_latest)
echo "latest release of $DIST_REPO: $latest_before (it must be the same when this run ends)"
# On every way out: success, early exit, failure and a cancelled run. A run that failed keeps
# its own status whatever this finds; one that did not fails with 1.
latest_guard() {
  _rc=$?
  trap - EXIT INT TERM HUP
  _fail=$_rc
  [ "$_fail" -ne 0 ] || _fail=1
  if ! _after=$(read_latest); then exit "$_fail"; fi
  if [ "$_after" != "$latest_before" ]; then
    if printf '%s\n' "$_after" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then
      # This job's releases are ssh-helper-*: a product release moved it, and it is not ours to undo.
      echo "::error::the latest release of $DIST_REPO changed from $latest_before to $_after, another product release; this job only creates ssh-helper-* releases, so it did not do that and there is nothing to restore. Run the job again (it resumes safely)." >&2
    else
      echo "::error::the latest release of $DIST_REPO changed from $latest_before to $_after during this run. Restore it now: gh release edit $latest_before --repo $DIST_REPO --latest" >&2
    fi
    exit "$_fail"
  fi
  exit "$_rc"
}
trap latest_guard EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# Prints "exists", "missing" or fails: only gh's own "not found" counts as missing, so an
# outage cannot read as "no such release".
release_state() {
  if err=$(ghd release view "$1" --json isDraft --jq '.isDraft' 2>&1); then
    case $err in true) echo draft ;; *) echo exists ;; esac
  else
    case $err in *"release not found"*) echo missing ;; *) echo "could not look up release $1: $err" >&2; return 1 ;; esac
  fi
}

# A stable version's draft is what an interrupted `gh release create` leaves: files uploaded,
# never published. It is not resumed and not published by hand (GitHub's default would make it
# the latest release): it is deleted, and the job run again. A draft channel is unexpected
# (the channel is created as a published pre-release without files): same answer.
refuse_draft() {
  if [ "$1" = "$CHANNEL" ]; then
    _why="a draft this job never creates (it creates the channel as a published pre-release)"
  else
    _why="a draft, left by an interrupted run"
  fi
  echo "::error::$1 is $_why in $DIST_REPO. Delete it and run the job again: gh release delete $1 --repo $DIST_REPO --yes. Do not publish it by hand." >&2
  exit 1
}
# The channel is checked first, before anything is created: a draft channel would be treated
# as the existing release, get the files, and stay invisible at the install URL.
if [ -z "$pre" ]; then
  cstate=$(release_state "$CHANNEL")
  if [ "$cstate" = draft ]; then refuse_draft "$CHANNEL"; fi
fi

state=$(release_state "$TAG")
case $state in
  draft) refuse_draft "$TAG" ;;
  exists)
    echo "release $TAG exists: verifying it and resuming from it"
    existing=$WORK/existing
    rm -rf "$existing"; mkdir -p "$existing"
    ghd release download "$TAG" --dir "$existing"
    "$RELEASE" verify -dir "$existing" -pub "$PUBKEY" -version "$VERSION" -base-url "$RELEASES_URL/$TAG"
    manifests=$existing
    ;;
  missing)
    # --latest=false: the repository's "latest" release is the product's, not the helper's.
    # The tag does not exist in the distribution repository yet: the release creates it on
    # that repository's default branch (so no --verify-tag).
    branch=$(default_branch)
    ghd release create "$TAG" --target "$branch" --latest=false $pre \
      --title "af-ssh-helper $VERSION" \
      --notes "Workspace SSH helper $VERSION. Every file is listed in manifest.json, which is signed (manifest.json.sig, manifest.json.sshsig). From 0.2.0 on the helper keeps one device per tenant; 0.1.x cannot see them, so do not install 0.1.x over it while several tenants are signed in (its uninstall leaves those keys unrevoked and removes known_hosts and every config block)." \
      "$DIST"/af-ssh-helper_* "$DIST"/manifest.json "$DIST"/manifest.json.sig "$DIST"/manifest.json.sshsig \
      "$DIST"/SHA256SUMS "$DIST"/install.sh "$DIST"/install.ps1
    manifests=$DIST
    ;;
  *) exit 1 ;;
esac

# A release candidate never moves the channel members install and update from.
if [ -n "$pre" ]; then echo "pre-release: the channel is left alone"; exit 0; fi

# The other published (not draft) releases, from the full list. The distribution repository also
# holds the product's releases; only the ssh-helper-v* tags are read below. A list that reached its limit
# may be cut off, and then the newest release could be missing from it: stop instead.
listing=$(ghd release list --limit 1000 --exclude-drafts --json tagName --jq '.[].tagName')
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
if [ "$state" = draft ]; then refuse_draft "$CHANNEL"; fi
if [ "$state" != missing ]; then
  assets=$(ghd release view "$CHANNEL" --json assets --jq '.assets[].name')
  if printf '%s\n' "$assets" | grep -qxF manifest.json; then
    cur=$WORK/channel-current
    rm -rf "$cur"; mkdir -p "$cur"
    ghd release download "$CHANNEL" --pattern manifest.json --dir "$cur"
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
  branch=$(default_branch)
  ghd release create "$CHANNEL" --prerelease --latest=false --target "$branch" \
    --title "af-ssh-helper channel" \
    --notes "Fixed URL of the newest stable af-ssh-helper: manifest and installers, replaced on every release. Versions are in the ssh-helper-v* releases."
fi
# The signatures go first, the manifest next: a reader between two uploads fails its signature
# check and is told to run again; it can never accept something unsigned.
ghd release upload "$CHANNEL" --clobber "$manifests/manifest.json.sig" "$manifests/manifest.json.sshsig"
ghd release upload "$CHANNEL" --clobber "$manifests/manifest.json"
ghd release upload "$CHANNEL" --clobber "$DIST/install.sh" "$DIST/install.ps1"
echo "channel: $RELEASES_URL/$CHANNEL"
