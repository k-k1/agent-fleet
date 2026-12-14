#!/usr/bin/env bash
# GitLab CLI (glab) transparent-auth wrapper: the GitLab counterpart of bkt-auth-wrapper.sh.
#
# glab reads neither git's credential helper nor the Agent's store, and the container has no OS
# keychain for `glab auth login`. This sits in front of the real binary (/usr/local/libexec/glab),
# asks the Agent which connected GitLab the command is about (`workspace-agent forge-cred`: the
# server of the -R repository, else of the working copy's origin, else the only GitLab
# connected) and hands glab that server and its token through glab's environment variables.
#
# - GITLAB_HOST pins glab to that one server, so the token never reaches another host: a command
#   about a repository elsewhere fails with glab's own "no remote matches" instead.
# - A GitLab under a sub-path also gets GLAB_CONFIG_DIR, a configuration naming its API host (glab
#   has no variable for it). That file holds no credential.
# - A private CA reaches glab as SSL_CERT_FILE: the system roots plus the connection's pinned CA.
# - The member's own setup wins and is left untouched: a GitLab variable in the environment, a
#   GLAB_CONFIG_DIR of their own, or a `glab auth login` for the server (forge-cred checks glab's
#   config). `glab auth` and `glab config` run as they are, so a member can still log in.
# - Fails closed: any helper error leaves glab running with nothing injected.
# - The token only ever lives in this shell's variables and in the exec'd glab's environment:
#   never argv, never a file, never printed. xtrace is switched off first because an inherited
#   SHELLOPTS=xtrace would echo every assignment below.
set +x

real="${AF_GLAB_REAL:-/usr/local/libexec/glab}"

# `glab --version` needs no credential, and the Toolchains probe runs this wrapper: skipping the
# helper keeps the probe off the store lock.
if [ "$#" -eq 1 ] && { [ "$1" = "--version" ] || [ "$1" = "version" ]; }; then
  exec "$real" "$@"
fi

if [ -n "${GITLAB_TOKEN:-}${GITLAB_ACCESS_TOKEN:-}${OAUTH_TOKEN:-}${GITLAB_HOST:-}${GITLAB_URI:-}${GITLAB_URL:-}${GLAB_CONFIG_DIR:-}" ]; then
  exec "$real" "$@"
fi

# The first non-flag word is the command; -R / --repo names the repository it is about.
sub=""
repo=""
want=""
for a in "$@"; do
  if [ -n "$want" ]; then repo="$a"; want=""; continue; fi
  case "$a" in
    -R | --repo) want=1 ;;
    --repo=*) repo="${a#--repo=}" ;;
    -R?*) repo="${a#-R}" ;;
    --) break ;;
    -*) ;;
    *) [ -n "$sub" ] || sub="$a" ;;
  esac
done
case "$sub" in
  auth | config) exec "$real" "$@" ;;
esac

# First value of a `key=value` line on stdin.
field() { sed -n "s/^$1=//;T;p;q"; }

if [ -n "$repo" ]; then
  cred="$(workspace-agent forge-cred glab --repo "$repo" 2>/dev/null)" || cred=""
else
  cred="$(workspace-agent forge-cred glab 2>/dev/null)" || cred=""
fi
host="$(printf '%s\n' "$cred" | field host)"
tok="$(printf '%s\n' "$cred" | field token)"
ca="$(printf '%s\n' "$cred" | field ca_file)"
cfg="$(printf '%s\n' "$cred" | field config_dir)"
cred=""

{ [ -n "$host" ] && [ -n "$tok" ]; } || exec "$real" "$@"

export GITLAB_TOKEN="$tok" GITLAB_HOST="$host"
[ -z "$ca" ] || export SSL_CERT_FILE="$ca"
[ -z "$cfg" ] || export GLAB_CONFIG_DIR="$cfg"
exec "$real" "$@"
