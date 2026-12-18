#!/bin/sh
# The steps that turn a directory of builds into a release, one phase per workflow step so
# that the signing key is in the environment of the `sign` step only.
#   package.sh manifest   manifest.json and SHA256SUMS
#   package.sh sign       manifest.json.sig and .sshsig (needs SSH_HELPER_RELEASE_KEY)
#   package.sh finish     verify everything, stamp the installers
# Needs: RELEASE (the release tool), DIST, VERSION, PUBKEY, RELEASES_URL, UPDATE_URL.
set -eu
: "${RELEASE:?}" "${DIST:?}" "${VERSION:?}" "${PUBKEY:?}" "${RELEASES_URL:?}"
src=$(cd "$(dirname "$0")/.." && pwd)
case "${1:-}" in
  manifest)
    "$RELEASE" manifest -dir "$DIST" -version "$VERSION" \
      -base-url "$RELEASES_URL/ssh-helper-v$VERSION" -released "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    ;;
  sign)
    "$RELEASE" sign -dir "$DIST" -pub "$PUBKEY"
    ;;
  finish)
    : "${UPDATE_URL:?}"
    "$RELEASE" verify -dir "$DIST" -pub "$PUBKEY"
    "$RELEASE" check-embedded -dir "$DIST" -pub "$PUBKEY" -update-url "$UPDATE_URL"
    for f in install.sh install.ps1; do
      "$RELEASE" stamp -pub "$PUBKEY" -channel "$RELEASES_URL/ssh-helper-channel" \
        -in "$src/install/$f" -out "$DIST/$f"
    done
    sh -n "$DIST/install.sh"
    (cd "$DIST" && sha256sum -c SHA256SUMS)
    ls -l "$DIST"
    ;;
  *) echo "usage: package.sh manifest|sign|finish" >&2; exit 2 ;;
esac
