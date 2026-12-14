#!/usr/bin/env bash
# Gitea / Forgejo CLI (tea) transparent-auth wrapper: the Gitea counterpart of
# glab-auth-wrapper.sh.
#
# tea keeps its logins in its own config file, which the container has no way to fill without
# writing the token to disk. This sits in front of the real binary (/usr/local/libexec/tea), asks
# the Agent which connected Gitea / Forgejo the command is about (`workspace-agent forge-cred`:
# the server of the --remote or --repo path, else of the working copy's origin, else the only
# one connected) and hands tea that server's base URL and token as tea's environment login
# (GITEA_INSTANCE_URL, GITEA_TOKEN).
#
# - tea sends an environment login only to its own URL, whichever repository the command names,
#   so the token never reaches another host.
# - A private CA reaches tea as SSL_CERT_FILE: the system roots plus the connection's pinned CA.
# - The member's own setup wins and is left untouched: GITEA_TOKEN or GITEA_INSTANCE_URL in the
#   environment, --login, or a `tea login` for the server (forge-cred checks tea's config; tea
#   would otherwise always prefer the environment login). `tea login` / `tea logout` run as they
#   are.
# - Fails closed: any helper error leaves tea running with nothing injected.
# - The token only ever lives in this shell's variables and in the exec'd tea's environment:
#   never argv, never a file, never printed. xtrace is switched off first because an inherited
#   SHELLOPTS=xtrace would echo every assignment below.
set +x

real="${AF_TEA_REAL:-/usr/local/libexec/tea}"

# `tea --version` needs no credential, and the Toolchains probe runs this wrapper: skipping the
# helper keeps the probe off the store lock.
if [ "$#" -eq 1 ] && { [ "$1" = "--version" ] || [ "$1" = "-v" ]; }; then
  exec "$real" "$@"
fi

if [ -n "${GITEA_TOKEN:-}${GITEA_INSTANCE_URL:-}" ]; then
  exec "$real" "$@"
fi

# The first non-flag word is the command; --remote names a git remote, --repo a local path or
# an OWNER/NAME slug, --login one of the member's own logins.
sub=""
repo=""
remote=""
want=""
for a in "$@"; do
  case "$want" in
    repo) repo="$a"; want=""; continue ;;
    remote) remote="$a"; want=""; continue ;;
  esac
  case "$a" in
    -r | --repo) want=repo ;;
    --repo=*) repo="${a#--repo=}" ;;
    -R | --remote) want=remote ;;
    --remote=*) remote="${a#--remote=}" ;;
    -l | --login | --login=*) exec "$real" "$@" ;;
    -*) ;;
    *) [ -n "$sub" ] || sub="$a" ;;
  esac
done
case "$sub" in
  login | logins | logout) exec "$real" "$@" ;;
esac

# First value of a `key=value` line on stdin.
field() { sed -n "s/^$1=//;T;p;q"; }

args=(forge-cred tea)
[ -z "$repo" ] || args+=(--repo "$repo")
[ -z "$remote" ] || args+=(--remote "$remote")
cred="$(workspace-agent "${args[@]}" 2>/dev/null)" || cred=""
base="$(printf '%s\n' "$cred" | field base)"
tok="$(printf '%s\n' "$cred" | field token)"
ca="$(printf '%s\n' "$cred" | field ca_file)"
cred=""

{ [ -n "$base" ] && [ -n "$tok" ]; } || exec "$real" "$@"

# GITEA_INSTANCE_INSECURE would turn certificate checks off for the injected login.
unset GITEA_INSTANCE_INSECURE
export GITEA_INSTANCE_URL="$base" GITEA_TOKEN="$tok"
[ -z "$ca" ] || export SSL_CERT_FILE="$ca"
exec "$real" "$@"
