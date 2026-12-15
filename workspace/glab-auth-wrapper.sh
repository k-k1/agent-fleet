#!/usr/bin/env bash
# GitLab CLI (glab) transparent-auth wrapper: the GitLab counterpart of bkt-auth-wrapper.sh.
#
# glab reads neither git's credential helper nor the Agent's store, and the container has no OS
# keychain for `glab auth login`. This sits in front of the real binary (/usr/local/libexec/glab),
# asks the Agent which connected GitLab the command is about (`workspace-agent forge-cred`: the
# server of the -R repository, else of the working copy's remotes, else the only GitLab
# connected) and hands glab that server and its token through glab's environment variables.
#
# - glab sends an environment token only to its default host and the hosts its config lists, so
#   it runs here on GLAB_CONFIG_DIR, a config of forge-cred's that lists the one server (with its
#   API host when it is under a sub-path) and no credential, and GITLAB_HOST names that server.
# - `glab api` takes a full URL, --hostname or a --placeholder value that can expand into one,
#   and then sends the token wherever they point, so such a call runs without it. So does one
#   with a placeholder glab fills with text (:fullpath, :repo, :branch…): the text can carry a
#   `:` that, next to a `//` of the endpoint, makes the URL glab tells by its `://`. :id is a
#   number and stays.
# - `--` is left alone: which command it ends the flags of is cobra's to decide, and a word after
#   it the scan below cannot place could be any of the cases above.
# - A private CA reaches glab as SSL_CERT_FILE: the system roots plus the connection's pinned CA.
# - The member's own setup wins and is left untouched: any variable that changes which server
#   glab talks to, how, or with what credential, and any login in their glab config (forge-cred
#   checks). `glab auth` and `glab config` run as they are, so a member can still log in.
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

for v in GITLAB_TOKEN GITLAB_ACCESS_TOKEN OAUTH_TOKEN GITLAB_HOST GITLAB_URI GL_HOST GITLAB_URL \
  GLAB_CONFIG_DIR GITLAB_REPO GITLAB_HEAD_REPO GITLAB_API_HOST GITLAB_SUBFOLDER \
  GLAB_API_PROTOCOL API_PROTOCOL GLAB_SKIP_TLS_VERIFY SKIP_TLS_VERIFY GLAB_ENABLE_CI_AUTOLOGIN \
  GLAB_IS_OAUTH2 GLAB_USE_KEYRING USE_KEYRING GLAB_CA_CERT CA_CERT GLAB_CLIENT_CERT CLIENT_CERT \
  GLAB_CLIENT_KEY CLIENT_KEY; do
  if [ -n "${!v:-}" ]; then exec "$real" "$@"; fi
done

# The first non-flag word is the command; -R / --repo names the repository it is about. The
# spellings are pflag's: -R VAL, -RVAL, -R=VAL, --repo VAL, --repo=VAL.
sub=""
repo=""
want=""
api_target=""
for a in "$@"; do
  if [ -n "$want" ]; then repo="$a"; want=""; continue; fi
  case "$a" in
    --) exec "$real" "$@" ;;
    -R | --repo) want=1 ;;
    --repo=*) repo="${a#--repo=}" ;;
    -R=*) repo="${a#-R=}" ;;
    -R?*) repo="${a#-R}" ;;
    --hostname | --hostname=* | --placeholder | --placeholder=*) api_target=1 ;;
    -*) ;;
    *) [ -n "$sub" ] || sub="$a" ;;
  esac
done
case "$sub" in
  auth | config | alias) exec "$real" "$@" ;;
  api)
    for a in "$@"; do
      case "$a" in
        *://*) api_target=1 ;;
        *:fullpath* | *:user* | *:group* | *:namespace* | *:repo* | *:branch*) api_target=1 ;;
      esac
    done
    [ -z "$api_target" ] || exec "$real" "$@"
    ;;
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

# Without its own config glab would also trust the hosts of the member's: no config, no token.
{ [ -n "$host" ] && [ -n "$tok" ] && [ -n "$cfg" ]; } || exec "$real" "$@"

export GITLAB_TOKEN="$tok" GITLAB_HOST="$host" GLAB_CONFIG_DIR="$cfg"
[ -z "$ca" ] || export SSL_CERT_FILE="$ca"
exec "$real" "$@"
