#!/bin/sh
# Installs af-ssh-helper for the current user (macOS and Linux). No root needed.
#
#   curl -fsSL <channel>/install.sh | sh
#
# What it does, in order: downloads the release manifest and its signature from the channel,
# checks the signature against the release key pinned below, picks the build for this OS and
# CPU, checks that file's size and sha256 from the manifest, and installs it into
# ~/.local/bin (AF_SSH_HELPER_DIR changes that). Nothing is written outside that directory
# and a temporary one. Running it again upgrades.
#
# Optional environment:
#   AF_SSH_HELPER_DIR      install directory
#   AF_SSH_HELPER_CHANNEL  https URL holding manifest.json and manifest.json.sshsig; use it for
#                          a mirror of the release files (same signing key)
#   AF_SSH_HELPER_FILES    https URL to fetch the binary from instead of the manifest's url
#   AF_SSH_HELPER_ALLOW_PRERELEASE=1  accept a release candidate (the channel only has stable ones)
#   AF_SSH_HELPER_ALLOW_DOWNGRADE=1   install over a newer helper
set -eu

# Both values are filled in when the release is published. The key is the only thing this
# script trusts: a manifest that the key did not sign is refused.
KEY='@@AF_SSH_HELPER_PUBKEY@@'
CHANNEL="${AF_SSH_HELPER_CHANNEL:-@@AF_SSH_HELPER_CHANNEL@@}"
FILES="${AF_SSH_HELPER_FILES:-}"
DIR="${AF_SSH_HELPER_DIR:-$HOME/.local/bin}"

say() { printf '%s\n' "$*"; }
die() { printf 'af-ssh-helper install: %s\n' "$*" >&2; exit 1; }

case "$KEY$CHANNEL" in
  *@@*) die "this copy has no release key or channel filled in; use the installer published with a release" ;;
esac
for u in "$CHANNEL" "$FILES"; do
  case "$u" in ''|https://*) ;; *) die "refusing a URL that is not https: $u" ;; esac
done

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) die "unsupported OS $(uname -s); on Windows use install.ps1" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) die "unsupported CPU $(uname -m)" ;;
esac

# Every request is https only, redirects included: a redirect to http would hand the signature
# check data from anyone on the path (the files are signed, but the point of a pinned key is
# that nothing before it is trusted).
if command -v curl >/dev/null 2>&1; then
  fetch() { curl -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
  fetch() { wget -q --https-only -O "$2" "$1"; }
else
  die "needs curl or wget"
fi
command -v ssh-keygen >/dev/null 2>&1 || die "needs ssh-keygen (OpenSSH 8.1 or newer) to check the signature; not installing without it"
# Prints the hash, or nothing and a failure: a hash tool that fails must not look like a match.
if command -v sha256sum >/dev/null 2>&1; then
  sha256() { out=$(sha256sum "$1") || return 1; printf '%s\n' "${out%% *}"; }
elif command -v shasum >/dev/null 2>&1; then
  sha256() { out=$(shasum -a 256 "$1") || return 1; printf '%s\n' "${out%% *}"; }
else
  die "needs sha256sum or shasum"
fi
filesize() { out=$(wc -c <"$1") || return 1; printf '%s\n' "$out" | tr -d ' '; }
is_hex64() { [ "${#1}" -eq 64 ] && case $1 in *[!0-9a-f]*) return 1 ;; esac; }
is_number() { case $1 in '' | *[!0-9]*) return 1 ;; esac; }
is_semver() { printf '%s\n' "$1" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; }

# True when version $1 is older than $2 (a pre-release is older than its release; two
# pre-releases of one version are not ordered here).
older() {
  a=${1%%-*}; b=${2%%-*}
  IFS=. read -r a1 a2 a3 <<EOF
$a
EOF
  IFS=. read -r b1 b2 b3 <<EOF
$b
EOF
  if [ "$a1" -ne "$b1" ]; then [ "$a1" -lt "$b1" ]; return; fi
  if [ "$a2" -ne "$b2" ]; then [ "$a2" -lt "$b2" ]; return; fi
  if [ "$a3" -ne "$b3" ]; then [ "$a3" -lt "$b3" ]; return; fi
  case $1 in
    *-*) case $2 in *-*) return 1 ;; *) return 0 ;; esac ;;
  esac
  return 1
}

say "af-ssh-helper: installing for $os/$arch into $DIR"
say "  channel: $CHANNEL"

tmp=$(mktemp -d "${TMPDIR:-/tmp}/af-ssh-helper.XXXXXX")
new=
trap 'rm -rf "$tmp"; if [ -n "$new" ]; then rm -f "$new"; fi' EXIT INT TERM

say "  downloading the manifest and its signature"
fetch "$CHANNEL/manifest.json" "$tmp/manifest.json" || die "could not download $CHANNEL/manifest.json"
fetch "$CHANNEL/manifest.json.sshsig" "$tmp/manifest.json.sshsig" || die "could not download $CHANNEL/manifest.json.sshsig"

say "  checking the signature"
printf 'af-ssh-helper-release namespaces="af-ssh-helper-release@v1" ssh-ed25519 %s\n' "$KEY" >"$tmp/allowed"
ssh-keygen -Y verify -f "$tmp/allowed" -I af-ssh-helper-release -n af-ssh-helper-release@v1 \
  -s "$tmp/manifest.json.sshsig" <"$tmp/manifest.json" >/dev/null 2>&1 \
  || die "the manifest is not signed by the release key (or ssh-keygen is older than 8.1); nothing was installed. If a release is being published right now, wait a minute and run it again"

# The manifest has one file per line, in a fixed order, and is signed. Each value is still
# checked for its shape before it is used.
line=
if line=$(grep -m 1 "\"os\":\"$os\",\"arch\":\"$arch\"" "$tmp/manifest.json"); then :; else
  [ $? -eq 1 ] || die "could not read the manifest"
  die "the release has no build for $os/$arch"
fi
field() { printf '%s' "$line" | sed -n "s/.*\"$1\":\"\\([^\"]*\\)\".*/\\1/p"; }
name=$(field name)
url=$(field url)
want=$(field sha256)
size=$(printf '%s' "$line" | sed -n 's/.*"size":\([0-9][0-9]*\).*/\1/p')
version=$(sed -n '1s/.*"version":"\([^"]*\)".*/\1/p' "$tmp/manifest.json")
case "$name" in
  af-ssh-helper_*[!A-Za-z0-9._-]* | */*) die "unexpected file name in the manifest: $name" ;;
  af-ssh-helper_*) ;;
  *) die "unexpected file name in the manifest: $name" ;;
esac
is_hex64 "$want" || die "the manifest's checksum for $name is not a sha256"
is_number "$size" || die "the manifest's size for $name is not a number"
is_semver "$version" || die "the manifest's version is not a semantic version: $version"
if [ -n "$FILES" ]; then url="${FILES%/}/$name"; fi
case "$url" in https://*) ;; *) die "refusing a download URL that is not https: $url" ;; esac

# The channel carries stable releases only, and a fresh install must not go backwards: both
# are signed facts, so a replayed old manifest is the one thing the signature cannot tell.
case "$version" in
  *-*) [ "${AF_SSH_HELPER_ALLOW_PRERELEASE:-}" = 1 ] || die "$version is a pre-release; set AF_SSH_HELPER_ALLOW_PRERELEASE=1 to install it" ;;
esac
if [ -x "$DIR/af-ssh-helper" ] && [ "${AF_SSH_HELPER_ALLOW_DOWNGRADE:-}" != 1 ]; then
  have=$("$DIR/af-ssh-helper" version 2>/dev/null | grep -Eo '[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?' | sed -n 1p) || have=
  if [ -n "$have" ] && older "$version" "$have"; then
    die "$DIR/af-ssh-helper is version $have, newer than $version; set AF_SSH_HELPER_ALLOW_DOWNGRADE=1 to go back"
  fi
fi

say "  downloading $name (version $version)"
fetch "$url" "$tmp/$name" || die "could not download $url"
got=$(filesize "$tmp/$name") || die "could not read the size of $name"
[ "$got" = "$size" ] || die "$name has the wrong size; nothing was installed"
got=$(sha256 "$tmp/$name") || die "could not compute the checksum of $name"
[ "$got" = "$want" ] || die "$name does not match the signed checksum; nothing was installed"

mkdir -p "$DIR"
# A file of this run's own in the same directory, then one rename: a running helper keeps its
# old file, two installs at once cannot rename each other's half-copied file, and nothing
# half-written is ever on the path.
new=$(mktemp "$DIR/.af-ssh-helper.XXXXXX") || die "cannot write to $DIR"
cp "$tmp/$name" "$new" || die "could not copy into $DIR"
chmod 755 "$new" || die "could not make $new executable"
mv -f "$new" "$DIR/af-ssh-helper" || die "could not replace $DIR/af-ssh-helper"
new=
say "  installed $DIR/af-ssh-helper"

case ":$PATH:" in
  *":$DIR:"*) ;;
  *) say ""
     say "$DIR is not on your PATH. Add it (for example in ~/.profile or ~/.zshrc):"
     say "  export PATH=\"$DIR:\$PATH\"" ;;
esac
say ""
say "Next: af-ssh-helper login <URL of your Agent Fleet>"
