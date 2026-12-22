#!/bin/sh
# Installs af-ssh-helper for the current user (macOS and Linux). No root needed.
#
#   curl -q --proto '=https' --tlsv1.2 -fsSL <channel>/install.sh | sh
#
# What it does, in order: downloads the release manifest and its signature from the channel,
# checks the signature against the release key pinned below, picks the build for this OS and
# CPU, checks that file's size and sha256 from the manifest, and installs it into
# ~/.local/bin (AF_SSH_HELPER_DIR changes that). Nothing is written outside that directory
# and a temporary one. Running it again upgrades.
#
# Safe to pipe into sh: only definitions come before main, everything that acts is inside it,
# and the one call to it is the last line, a brace group whose closing brace is its last
# character. sh reads a compound command to its end before it runs any of it, so a transfer
# that is cut anywhere short of that brace (including inside the last line) leaves a syntax
# error, never a half or a whole install. (A bare call on the last line would run when the cut
# fell right after the word main.) Its stdin is /dev/null: nothing it starts may read the rest
# of the script from the pipe.
#
# Optional environment:
#   AF_SSH_HELPER_DIR      install directory
#   AF_SSH_HELPER_CHANNEL  https URL holding manifest.json and manifest.json.sshsig; use it for
#                          a mirror of the release files (same signing key)
#   AF_SSH_HELPER_FILES    https URL to fetch the binary from instead of the manifest's url
#   AF_SSH_HELPER_ALLOW_PRERELEASE=1  accept a release candidate (the channel only has stable ones)
#   AF_SSH_HELPER_ALLOW_DOWNGRADE=1   install over a newer helper, or over one whose version cannot be read
#   AF_SSH_HELPER_RETRY_DELAY  seconds to wait before the first retry of a download (default 2;
#                          each further retry waits that much longer; up to 3 digits)
#   AF_SSH_HELPER_DOWNLOAD_TIMEOUT  seconds one download attempt may take, in all (default 300;
#                          up to 4 digits)

say() { printf '%s\n' "$*"; }
die() { printf 'af-ssh-helper install: %s\n' "$*" >&2; exit 1; }
# $1 as one shell word that reads back as exactly $1: single quotes, each ' written as '\''. A
# line printed for the member to copy must not expand a $ or a backtick in a directory name.
# Parameter expansion only: a command substitution would drop a newline that ends the name, and
# sed differs between systems in whether it adds one.
shquote() {
  q_rest=$1
  q_acc=
  while :; do
    case $q_rest in
      *\'*) q_acc=$q_acc${q_rest%%\'*}"'\\''"
            q_rest=${q_rest#*\'} ;;
      *) q_acc=$q_acc$q_rest; break ;;
    esac
  done
  printf "'%s'" "$q_acc"
}

# Whether $1 stays on one line when printed and can be pasted back. Refused: control characters,
# line and paragraph separators, and every format character (zero-width and direction marks among
# them). grep sees bytes, so each is listed as its UTF-8 encoding, in code point order.
pasteable() {
  case $1 in
    *[[:cntrl:]]*) return 1 ;;
  esac
  # U+0080-009F, 00AD, 0600-0605, 061C, 06DD, 070F, 0890-0891, 08E2, 180E
  u='\302[\200-\237\255]|\330[\200-\205\234]|\333\235|\334\217|\340\242[\220\221]|\340\243\242|\341\240\216'
  # U+200B-200F, 2028-202E, 2060-2064, 2066-206F, FEFF, FFF9-FFFB
  u=$u'|\342\200[\213-\217\250-\256]|\342\201[\240-\244\246-\257]|\357\273\277|\357\277[\271-\273]'
  # U+110BD, 110CD, 13430-1343F, 1BCA0-1BCA3, 1D173-1D17A, E0001, E0020-E007F
  u=$u'|\360\221\202\275|\360\221\203\215|\360\223\220[\260-\277]|\360\233\262[\240-\243]|\360\235\205[\263-\272]'
  u=$u'|\363\240\200[\201\240-\277]|\363\240\201[\200-\277]'
  # shellcheck disable=SC2059 # the variable is the format: printf turns its octal escapes into bytes
  ! printf '%s' "$1" | LC_ALL=C grep -qE "$(printf "$u")"
}

# $1 as it can be shown: itself when pasteable, else with every byte outside printable ASCII
# replaced.
visible() {
  if pasteable "$1"; then
    printf '%s' "$1"
  else
    printf '%s' "$1" | LC_ALL=C tr -c '\040-\176' '?'
  fi
}

# Downloads $1 into $2 and leaves the number of attempts in $attempts. A transport failure
# (reset, timeout, no route) or an HTTP 408, 429 or 5xx is tried again, up to 4 attempts in all,
# waiting longer each time; anything else (a 404, a refused redirect, a bad certificate) is
# final. Not curl's --retry-all-errors: it needs curl 7.71, and the curl of RHEL 8 is older.
# A server that sends the headers and then stops would otherwise hold the install forever, so
# an attempt may take $max_time seconds in all (connecting included).
# Every request is https only, redirects included: a redirect to http would hand the signature
# check data from anyone on the path (the files are signed, but the point of a pinned key is
# that nothing before it is trusted). Only curl is used: wget's --https-only is for recursive
# fetches and does not promise this for a single download.
fetch() {
  attempts=0
  while :; do
    attempts=$((attempts + 1))
    rc=0
    code=$(curl -q --proto '=https' --proto-redir '=https' --tlsv1.2 --connect-timeout 15 --max-time "$max_time" -fsSL -o "$2" -w '%{http_code}' "$1") || rc=$?
    [ "$rc" -ne 0 ] || return 0
    case $rc in
      5 | 6 | 7 | 16 | 18 | 28 | 35 | 52 | 55 | 56 | 92) ;;
      22) case $code in 408 | 429 | 5??) ;; *) return "$rc" ;; esac ;;
      *) return "$rc" ;;
    esac
    [ "$attempts" -lt 4 ] || return "$rc"
    pause=$((retry_delay * attempts))
    say "  could not download $1 (curl exit $rc); trying again in ${pause}s"
    sleep "$pause"
  done
}
# "1 attempt" / "4 attempts", for the end of a download failure.
tries() { if [ "$attempts" -eq 1 ]; then printf '1 attempt'; else printf '%s attempts' "$attempts"; fi; }

filesize() { out=$(wc -c <"$1") || return 1; printf '%s\n' "$out" | tr -d ' '; }
is_hex64() { [ "${#1}" -eq 64 ] && case $1 in *[!0-9a-f]*) return 1 ;; esac; }
is_number() { case $1 in '' | *[!0-9]*) return 1 ;; esac; }
# A number of at most $2 digits: what a setting that is multiplied or put into a command may be.
is_short_number() { is_number "$1" && [ "${#1}" -le "$2" ]; }
# Drops the leading zeros of a plain number, so that "08" is eight and not an illegal octal number
# in the arithmetic of a shell that reads a leading zero as octal ("010" is ten here, too).
decimal() {
  d=$1
  while [ "${#d}" -gt 1 ] && [ "${d#0}" != "$d" ]; do d=${d#0}; done
  printf '%s\n' "$d"
}
is_semver() { printf '%s\n' "$1" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; }

# True when pre-release $1 sorts before pre-release $2 (semver 2.0.0 section 11: identifiers
# one by one, numbers numerically and below names, a shorter list below a longer).
pre_older() {
  a=$1; b=$2
  while [ -n "$a" ] && [ -n "$b" ]; do
    x=${a%%.*}; y=${b%%.*}
    case $a in *.*) a=${a#*.} ;; *) a= ;; esac
    case $b in *.*) b=${b#*.} ;; *) b= ;; esac
    if [ "$x" != "$y" ]; then
      if is_number "$x" && is_number "$y"; then [ "$x" -lt "$y" ]; return; fi
      if is_number "$x"; then return 0; fi
      if is_number "$y"; then return 1; fi
      [ "$(printf '%s\n%s\n' "$x" "$y" | LC_ALL=C sort | sed -n 1p)" = "$x" ]; return
    fi
  done
  [ -z "$a" ] && [ -n "$b" ]
}

# True when version $1 is older than $2.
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
  case $1:$2 in
    *-*:*-*) pre_older "${1#*-}" "${2#*-}"; return ;;
    *-*:*) return 0 ;;
  esac
  return 1
}

cleanup() {
  rm -rf "$tmp"
  if [ -n "$new" ]; then rm -f "$new"; fi
  # Only the run that created the lock removes it: a waiter that is interrupted must not
  # delete the lock of the install it was waiting for.
  if [ -n "$held" ]; then rm -f "$lock"; fi
}

main() {
  set -eu

  # Both values are filled in when the release is published. The key is the only thing this
  # script trusts: a manifest that the key did not sign is refused.
  KEY='@@AF_SSH_HELPER_PUBKEY@@'
  CHANNEL="${AF_SSH_HELPER_CHANNEL:-@@AF_SSH_HELPER_CHANNEL@@}"
  FILES="${AF_SSH_HELPER_FILES:-}"
  DIR="${AF_SSH_HELPER_DIR:-$HOME/.local/bin}"
  # The folder as messages show it; the commands and the file operations use DIR itself.
  dir_shown=$(visible "$DIR")
  retry_delay=${AF_SSH_HELPER_RETRY_DELAY:-2}
  is_short_number "$retry_delay" 3 || retry_delay=2
  retry_delay=$(decimal "$retry_delay")
  max_time=${AF_SSH_HELPER_DOWNLOAD_TIMEOUT:-300}
  is_short_number "$max_time" 4 || max_time=300
  max_time=$(decimal "$max_time")
  [ "$max_time" -gt 0 ] || max_time=300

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

  command -v curl >/dev/null 2>&1 || die "needs curl"
  command -v ssh-keygen >/dev/null 2>&1 || die "needs ssh-keygen (OpenSSH 8.1 or newer) to check the signature; not installing without it"
  # Prints the hash, or nothing and a failure: a hash tool that fails must not look like a match.
  if command -v sha256sum >/dev/null 2>&1; then
    sha256() { out=$(sha256sum "$1") || return 1; printf '%s\n' "${out%% *}"; }
  elif command -v shasum >/dev/null 2>&1; then
    sha256() { out=$(shasum -a 256 "$1") || return 1; printf '%s\n' "${out%% *}"; }
  else
    die "needs sha256sum or shasum"
  fi

  say "af-ssh-helper: installing for $os/$arch into $dir_shown"
  say "  channel: $(visible "$CHANNEL")"

  tmp=$(mktemp -d "${TMPDIR:-/tmp}/af-ssh-helper.XXXXXX")
  new=
  lock=
  held=
  trap cleanup EXIT
  trap 'exit 1' INT TERM

  say "  downloading the manifest and its signature"
  fetch "$CHANNEL/manifest.json" "$tmp/manifest.json" || die "could not download $CHANNEL/manifest.json ($(tries))"
  fetch "$CHANNEL/manifest.json.sshsig" "$tmp/manifest.json.sshsig" || die "could not download $CHANNEL/manifest.json.sshsig ($(tries))"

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

  # The channel carries stable releases only (the signed version says which this is).
  case "$version" in
    *-*) [ "${AF_SSH_HELPER_ALLOW_PRERELEASE:-}" = 1 ] || die "$version is a pre-release; set AF_SSH_HELPER_ALLOW_PRERELEASE=1 to install it" ;;
  esac

  say "  downloading $name (version $version)"
  fetch "$url" "$tmp/$name" || die "could not download $url ($(tries))"
  got=$(filesize "$tmp/$name") || die "could not read the size of $name"
  [ "$got" = "$size" ] || die "$name has the wrong size; nothing was installed"
  got=$(sha256 "$tmp/$name") || die "could not compute the checksum of $name"
  [ "$got" = "$want" ] || die "$name does not match the signed checksum; nothing was installed"

  mkdir -p "$DIR"
  # One install at a time per directory: the version check and the replacement are one step, or a
  # slower older install that compared first would overwrite a newer one that finished meanwhile.
  # The lock is a file created with noclobber (O_EXCL), holding the owner's pid. It is not
  # mkdir: measured on a CI runner whose coreutils is a different implementation, two concurrent
  # mkdir of the same directory both succeeded in 174 of 200 rounds. A lock is never taken over
  # automatically: two waiters that both found the owner dead could each remove the lock the
  # other had just recreated, and a third install would then interrupt the check and the
  # replacement. After AF_SSH_HELPER_LOCK_WAIT seconds (60) the run stops and says what to remove.
  lock="$DIR/.af-ssh-helper.lock"
  limit=${AF_SSH_HELPER_LOCK_WAIT:-60}
  is_number "$limit" || limit=60
  waited=0
  until (set -C; echo $$ >"$lock") 2>/dev/null; do
    if [ "$waited" -ge "$limit" ]; then
      owner=$(cat "$lock" 2>/dev/null) || owner=
      die "another install into $dir_shown has held its lock for $limit seconds (process ${owner:-unknown}); if it is not running, remove $dir_shown/.af-ssh-helper.lock and run this again"
    fi
    waited=$((waited + 1))
    sleep 1
  done
  held=1

  # An install must not go backwards, and an unknown installed version is not assumed to be old:
  # both are signed-manifest facts the signature cannot judge (a replayed old manifest verifies).
  if [ -e "$DIR/af-ssh-helper" ] && [ "${AF_SSH_HELPER_ALLOW_DOWNGRADE:-}" != 1 ]; then
    # The call must succeed and its first line must be "af-ssh-helper <semver>"; a helper that
    # fails but prints a stray version number is an unknown version, not a known one.
    out=$("$DIR/af-ssh-helper" version 2>/dev/null) || out=
    have=$(printf '%s\n' "$out" | sed -n '1s/^af-ssh-helper \([^ ]*\)\( .*\)\{0,1\}$/\1/p')
    is_semver "$have" || have=
    if [ -z "$have" ]; then
      die "cannot tell which version $dir_shown/af-ssh-helper is; set AF_SSH_HELPER_ALLOW_DOWNGRADE=1 to replace it anyway"
    fi
    if older "$version" "$have"; then
      die "$dir_shown/af-ssh-helper is version $have, newer than $version; set AF_SSH_HELPER_ALLOW_DOWNGRADE=1 to go back"
    fi
  fi
  # A file of this run's own in the same directory, then one rename: a running helper keeps its
  # old file and nothing half-written is ever on the path.
  new=$(mktemp "$DIR/.af-ssh-helper.XXXXXX") || die "cannot write to $dir_shown"
  cp "$tmp/$name" "$new" || die "could not copy into $dir_shown"
  chmod 755 "$new" || die "could not make $new executable"
  mv -f "$new" "$DIR/af-ssh-helper" || die "could not replace $dir_shown/af-ssh-helper"
  new=
  say "  installed $dir_shown/af-ssh-helper"

  # Only printed, never run: the caller's shell is not changed from here. Off the PATH, the next
  # step names the file in full, so it works in this very shell. A command is alone on its line,
  # between blank lines, so it can be selected and pasted.
  case ":$PATH:" in
    *":$DIR:"*) on_path=1 ;;
    *) on_path=0
       say ""
       say "$dir_shown is not on your PATH."
       if pasteable "$DIR"; then
         say "For this shell only:"
         say ""
         say "  export PATH=$(shquote "$DIR"):\"\$PATH\""
         say ""
         say "To keep it, add that same line to ~/.profile or ~/.zshrc, then open a new"
         say "terminal."
       fi ;;
  esac
  # The bare name is printed only when the PATH finds the file just installed: an older install
  # earlier on the PATH would run otherwise. -ef compares the files; dash, bash, busybox and zsh
  # have it.
  found=$(command -v af-ssh-helper 2>/dev/null) || found=
  by_name=0
  # shellcheck disable=SC3013
  if [ -n "$found" ] && [ "$found" -ef "$DIR/af-ssh-helper" ]; then
    by_name=1
  elif [ "$on_path" = 1 ] && [ -n "$found" ]; then
    say ""
    say "Another af-ssh-helper comes first on your PATH: $(visible "$found")"
  fi
  say ""
  say "Next: sign in this computer"
  say ""
  if [ "$by_name" = 1 ]; then
    say "  af-ssh-helper login <URL of your Agent Fleet>"
  elif pasteable "$DIR"; then
    say "  $(shquote "$DIR/af-ssh-helper") login <URL of your Agent Fleet>"
  else
    say "No command is shown: the folder name holds a character that cannot be pasted."
    say "To get one, run the installer again with AF_SSH_HELPER_DIR set to another folder."
  fi
  say ""
}

{ main "$@" </dev/null; }
