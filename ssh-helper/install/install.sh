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

if command -v curl >/dev/null 2>&1; then
  fetch() { curl -fsSL --proto '=https' --tlsv1.2 -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
  fetch() { wget -q --https-only -O "$2" "$1"; }
else
  die "needs curl or wget"
fi
command -v ssh-keygen >/dev/null 2>&1 || die "needs ssh-keygen (OpenSSH 8.1 or newer) to check the signature; not installing without it"
if command -v sha256sum >/dev/null 2>&1; then
  sha256() { sha256sum "$1" | cut -d ' ' -f 1; }
elif command -v shasum >/dev/null 2>&1; then
  sha256() { shasum -a 256 "$1" | cut -d ' ' -f 1; }
else
  die "needs sha256sum or shasum"
fi

say "af-ssh-helper: installing for $os/$arch into $DIR"
say "  channel: $CHANNEL"

tmp=$(mktemp -d "${TMPDIR:-/tmp}/af-ssh-helper.XXXXXX")
trap 'rm -rf "$tmp"' EXIT INT TERM

say "  downloading the manifest and its signature"
fetch "$CHANNEL/manifest.json" "$tmp/manifest.json" || die "could not download $CHANNEL/manifest.json"
fetch "$CHANNEL/manifest.json.sshsig" "$tmp/manifest.json.sshsig" || die "could not download $CHANNEL/manifest.json.sshsig"

say "  checking the signature"
printf 'af-ssh-helper-release namespaces="af-ssh-helper-release@v1" ssh-ed25519 %s\n' "$KEY" >"$tmp/allowed"
ssh-keygen -Y verify -f "$tmp/allowed" -I af-ssh-helper-release -n af-ssh-helper-release@v1 \
  -s "$tmp/manifest.json.sshsig" <"$tmp/manifest.json" >/dev/null 2>&1 \
  || die "the manifest is not signed by the release key (or ssh-keygen is older than 8.1); nothing was installed"

# The manifest has one file per line, in a fixed order; it is signed, so it is not hostile.
line=$(grep "\"os\":\"$os\",\"arch\":\"$arch\"" "$tmp/manifest.json" | head -n 1) || true
[ -n "$line" ] || die "the release has no build for $os/$arch"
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
if [ -n "$FILES" ]; then url="${FILES%/}/$name"; fi
case "$url" in https://*) ;; *) die "refusing a download URL that is not https: $url" ;; esac

say "  downloading $name (version $version)"
fetch "$url" "$tmp/$name" || die "could not download $url"
[ "$(wc -c <"$tmp/$name" | tr -d ' ')" = "$size" ] || die "$name has the wrong size; nothing was installed"
[ "$(sha256 "$tmp/$name")" = "$want" ] || die "$name does not match the signed checksum; nothing was installed"

mkdir -p "$DIR"
chmod 755 "$tmp/$name"
# Same directory, then rename: a running helper keeps its old file, and a half-copied one
# is never on the path.
cp "$tmp/$name" "$DIR/.af-ssh-helper.new"
mv -f "$DIR/.af-ssh-helper.new" "$DIR/af-ssh-helper"
say "  installed $DIR/af-ssh-helper"

case ":$PATH:" in
  *":$DIR:"*) ;;
  *) say ""
     say "$DIR is not on your PATH. Add it (for example in ~/.profile or ~/.zshrc):"
     say "  export PATH=\"$DIR:\$PATH\"" ;;
esac
say ""
say "Next: af-ssh-helper login <URL of your Agent Fleet>"
