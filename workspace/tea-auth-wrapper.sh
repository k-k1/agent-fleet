#!/usr/bin/env bash
# Gitea / Forgejo CLI (tea) transparent-auth wrapper: the Gitea counterpart of
# glab-auth-wrapper.sh.
#
# tea keeps its logins in its own config file, which the container has no way to fill without
# writing the token to disk. This sits in front of the real binary (/usr/local/libexec/tea), asks
# the Agent which connected Gitea / Forgejo the command is about (`workspace-agent forge-cred`:
# the server of the --remote or --repo directory, else of the working copy's remotes, else the
# only one connected) and hands tea that server's base URL and token as tea's environment login
# (GITEA_INSTANCE_URL, GITEA_TOKEN), which tea sends only to that URL.
#
# Commands that would take the token past that are run without it:
# - `clone`, `pulls checkout` / `co`, `pulls clean` and `pulls create --agit` give it to git as an
#   `http.extraHeader` on git's command line, where any process can read it and a failed git
#   prints it in the error.
# - `--debug` / `--vvv` print the login, token included.
# - `api` with a full URL checks only its host, so an http:// URL or another path on that host
#   would still get the token; with --repo, the OWNER/NAME it names is put into the endpoint
#   unescaped, which can turn it into such a URL.
# - `api` puts the repository's owner, name and branch into {owner}, {repo} and {branch}
#   unescaped and only then tells a full URL by its http(s):// start, so an endpoint with one of
#   them gets the token only when it starts with `/` and can therefore never become such a URL.
# - `--` ends the flags of one command level only (urfave/cli hands the rest to the subcommand to
#   parse again), so a call with one is left alone rather than guessed at.
#
# - A private CA reaches tea as SSL_CERT_FILE: the system roots plus the connection's pinned CA.
# - The member's own setup wins and is left untouched: GITEA_TOKEN or GITEA_INSTANCE_URL in the
#   environment, --login, or any login in their tea config (forge-cred checks; tea would
#   otherwise prefer the environment login to it). `tea login` / `logout` run as they are.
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

# Words are the non-flag arguments; --remote names a git remote, --repo a local path or an
# OWNER/NAME slug, --login one of the member's own logins. urfave/cli takes -f VAL, -f=VAL and
# the long names with one dash or two. urfave/cli trims every argument with Go's
# strings.TrimSpace before it reads it as a flag or a word, so the scan reads a copy trimmed of
# the same characters (unicode.IsSpace, as UTF-8 bytes so the locale does not matter: bash's
# [[:space:]] leaves out U+00A0 and the rest). A value given as the next argument is taken as it
# is, as urfave/cli takes it; tea always gets the arguments as given.
ws=(' ' $'\t' $'\n' $'\v' $'\f' $'\r' $'\xc2\x85' $'\xc2\xa0' $'\xe1\x9a\x80'
  $'\xe2\x80\x80' $'\xe2\x80\x81' $'\xe2\x80\x82' $'\xe2\x80\x83' $'\xe2\x80\x84' $'\xe2\x80\x85'
  $'\xe2\x80\x86' $'\xe2\x80\x87' $'\xe2\x80\x88' $'\xe2\x80\x89' $'\xe2\x80\x8a'
  $'\xe2\x80\xa8' $'\xe2\x80\xa9' $'\xe2\x80\xaf' $'\xe2\x81\x9f' $'\xe3\x80\x80')
trim() {
  local s="$1" w more=1
  while [ -n "$more" ]; do
    more=""
    for w in "${ws[@]}"; do
      case "$s" in "$w"*) s="${s#"$w"}"; more=1 ;; esac
      case "$s" in *"$w") s="${s%"$w"}"; more=1 ;; esac
    done
  done
  printf '%s' "$s"
}
words=()
repo=""
remote=""
want=""
for raw in "$@"; do
  case "$want" in
    repo) repo="$raw"; want=""; continue ;;
    remote) remote="$raw"; want=""; continue ;;
  esac
  a="$(trim "$raw")"
  case "$a" in
    --) exec "$real" "$@" ;;
    -r | --repo | -repo) want=repo ;;
    -r=* | --repo=* | -repo=*) repo="${a#*=}" ;;
    -R | --remote | -remote) want=remote ;;
    -R=* | --remote=* | -remote=*) remote="${a#*=}" ;;
    -l | --login | -login | -l=* | --login=* | -login=*) exec "$real" "$@" ;;
    --debug | -debug | --vvv | -vvv | --debug=* | -debug=* | --vvv=* | -vvv=*) exec "$real" "$@" ;;
    --agit | -agit | --agit=* | -agit=*) exec "$real" "$@" ;;
    -*) ;;
    *) words+=("$a") ;;
  esac
done
case "${words[0]:-}" in
  login | logins | logout | clone | C) exec "$real" "$@" ;;
  api)
    [ -z "$repo" ] || exec "$real" "$@"
    for a in "$@"; do
      case "$a" in
        *://*) exec "$real" "$@" ;;
        /*) ;;
        *"{owner}"* | *"{repo}"* | *"{branch}"*) exec "$real" "$@" ;;
      esac
    done
    ;;
esac
# A value of a flag this loop does not know counts as a word too: a `checkout` there only costs
# the injection.
for w in "${words[@]}"; do
  case "$w" in checkout | co | clean) exec "$real" "$@" ;; esac
done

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
