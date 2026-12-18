#!/usr/bin/env bash
# Confluence CLI (confluence, pchuri/confluence-cli) transparent-auth wrapper — the Confluence
# counterpart of jira-auth-wrapper.sh, over the same Atlassian connection.
#
# confluence-cli reads its token from CONFLUENCE_API_TOKEN or a config file, neither of which
# can follow a one-hour OAuth token. This sits in front of the real CLI
# (/usr/local/libexec/confluence), asks the Agent for the Connections credential on every call
# (`workspace-agent confluence-cred`, which renews an OAuth token about to expire through the
# same cross-process refresh lock jira uses, so a rotating refresh token is exchanged once) and
# hands it over through the CLI's environment (CONFLUENCE_DOMAIN, CONFLUENCE_API_PATH,
# CONFLUENCE_AUTH_TYPE, CONFLUENCE_API_TOKEN, CONFLUENCE_EMAIL). Environment variables make the
# CLI ignore its config file entirely, which is why the user's own setup is detected first.
#
# - Whose setup is it? Decided by what is there, never by reading a config: any CONFLUENCE_*
#   variable that selects a host, identity or credential, a --profile flag, or a config.json in
#   any directory the CLI may use is the user's own, and the CLI runs unchanged. A misdetection
#   can only make a setup look like someone else's, which runs the CLI without the token: that
#   is the direction to fail in.
# - An OAuth grant that predates the scopes the CLI's v2 page commands need is still served
#   (search works on it), but confluence-cred adds an `outdated=` hint, printed once before a
#   command that would otherwise end in a bare 401.
# - `init`, `profile` and `stats` manage or read the user's configuration and never need the
#   token; `--version` / `--help` do not either. Skipping the Agent for them keeps the Toolchains
#   probe (which runs this wrapper) from taking the store lock or renewing a token over the network.
# - Fails closed: any helper error leaves the CLI running with no injected auth. The one exception
#   is a connection the Agent reports as unusable (`unusable=<reason>` on confluence-cred's
#   stderr: an OAuth authorization that expired and could not be renewed, or one that holds no
#   Confluence scope): the CLI would print "run confluence init", which is the wrong advice, so
#   one line naming the real next step is printed and the CLI is not run. No connection at all is
#   not that case and still runs the CLI as before, after a one-line hint.
# - The token only ever lives in this shell's variables and, at the very end, in the exec'd CLI's
#   environment: never argv, never a file, never printed. xtrace and allexport are switched off
#   first, and the variables are unset so none inherits an export attribute: otherwise the
#   assignments below would be echoed, or exported to every helper.
# - CONFLUENCE_CLI_ANALYTICS=false: the CLI otherwise writes a usage counter file into its config
#   directory on every call, which would also create that directory.
# - When Confluence Cloud answered with a 5xx, one line after the CLI's own error names the status
#   watch that waits for recovery (ADR 0133; outage_hint below). Only the runs whose stderr this
#   wrapper already holds are looked at: a read-only command off a terminal (its last attempt) and a
#   page write. Every other run, the user's own setup included, gets none.
set +xa
unset cred tok site domain apipath auth login why stale sub arg own v d f pre wdir unknown_write args fi_ seen i a errfd teepid
unset cloud h
cloud="" wdir=""

real="${AF_CONFLUENCE_REAL:-/usr/local/libexec/confluence}"

# First non-option word: the subcommand. Options before it that take a value are not told
# apart, which is harmless: a value read as the subcommand just is not one of the skipped ones.
sub=""
own=""
for arg in "$@"; do
  case "$arg" in
    --profile | --profile=*) own=1 ;;
    --help | -h | --version | -V) sub=help ;;
    -*) ;;
    *) [ -n "$sub" ] || sub="$arg" ;;
  esac
done
case "$sub" in
  "" | help | init | profile | stats | completion) exec "$real" "$@" ;;
esac
[ -z "$own" ] || exec "$real" "$@"

# Page writes. The CLI sets no request timeout and prints only the socket error when a write loses
# its answer, so these go through run_write below: bounded when unattended, never re-sent, and
# followed by a "may or may not have been written" line when the outcome is unknown.
page_write_cmd() {
  case "$sub" in create | create-child | update | move) true ;; *) false ;; esac
}

for v in CONFLUENCE_DOMAIN CONFLUENCE_HOST CONFLUENCE_API_TOKEN CONFLUENCE_PASSWORD \
  CONFLUENCE_EMAIL CONFLUENCE_USERNAME CONFLUENCE_AUTH_TYPE CONFLUENCE_API_PATH \
  CONFLUENCE_COOKIE CONFLUENCE_PROFILE CONFLUENCE_TLS_CLIENT_CERT CONFLUENCE_TLS_CLIENT_KEY; do
  [ -z "${!v:-}" ] || exec "$real" "$@"
done
# The CLI uses CONFLUENCE_CONFIG_DIR alone when set, else the XDG directory, else the legacy one.
if [ -n "${CONFLUENCE_CONFIG_DIR:-}" ]; then
  [ ! -e "$CONFLUENCE_CONFIG_DIR/config.json" ] || exec "$real" "$@"
else
  for d in "${XDG_CONFIG_HOME:-${HOME:-/nonexistent}/.config}/confluence-cli" "${HOME:-/nonexistent}/.confluence-cli"; do
    [ ! -e "$d/config.json" ] || exec "$real" "$@"
  done
fi

# First value of a `key=value` line in the helper's answer on stdin.
field() { sed -n "s/^$1=//;T;p;q"; }

# A stuck helper must cost a command a delay, not a hang. No terminal on any of stdin / stdout /
# stderr means nobody can interrupt it, so only that run is bounded.
bounded() {
  if [ ! -t 0 ] && [ ! -t 1 ] && [ ! -t 2 ] && command -v timeout >/dev/null 2>&1; then
    timeout -k 5 30 "$@"
  else
    "$@"
  fi
}

# stderr joins the capture: confluence-cred writes nothing there but an `unusable=` reason line,
# and fields are picked by their key, so noise on it cannot become a credential.
cred="$(bounded workspace-agent confluence-cred 2>&1)" || cred=""
why="$(printf '%s\n' "$cred" | field unusable | tr -cd '[:print:]' | cut -c1-200)"
stale="$(printf '%s\n' "$cred" | field outdated | tr -cd '[:print:]' | cut -c1-300)"
tok="$(printf '%s\n' "$cred" | field token)"
domain="$(printf '%s\n' "$cred" | field domain)"
apipath="$(printf '%s\n' "$cred" | field apipath)"
auth="$(printf '%s\n' "$cred" | field auth)"
site="$(printf '%s\n' "$cred" | field site)"
login="$(printf '%s\n' "$cred" | field login)"

# Whether the connection is Confluence Cloud's, by the rule of watch.JiraCloudHost (Confluence Cloud
# sites are the same hosts): the site under atlassian.net with no port or 443, and the API host that
# site or Atlassian's OAuth gateway. Only then does a 5xx get the hint (outage_hint): a self-hosted
# Confluence has no public status page.
cloud_host() {
  h="${1#*://}" h="${h%%/*}" h="${h,,}" h="${h%:443}"
  case "$h" in ?*.atlassian.net) return 0 ;; esac
  return 1
}
case "$site" in
  https://* | http://*)
    if cloud_host "$site"; then
      case "${domain,,}" in
        api.atlassian.com | api.atlassian.com:443) cloud=1 ;;
        *) ! cloud_host "https://$domain" || cloud=1 ;;
      esac
    fi ;;
esac
if [ -z "$tok" ] || [ -z "$domain" ] || [ -z "$apipath" ] || [ -z "$auth" ]; then
  if [ -n "$why" ]; then
    echo "confluence: the Atlassian connection cannot be used for Confluence [$why]. Reconnect Jira in Settings (one Atlassian connection serves both); if the authorization has no Confluence scopes, the tenant administrator first adds them to the Atlassian app and ticks the Confluence option on the tenant's Jira card." >&2
    exit 1
  fi
  echo "confluence: no Atlassian connection in this workspace. Connect Jira in Settings (it serves Confluence too), or set up your own with 'confluence init'." >&2
  exec "$real" "$@"
fi

# A page write's --file body is checked before anything is sent: the CLI decodes it with
# replacement characters and would write the mangled text with exit 0. UTF-32LE as the target makes
# iconv reject what a UTF-8 -> UTF-8 pass lets through (code points above U+10FFFF, 5-byte forms).
# A --file that is not a regular file (/dev/stdin, a pipe) is read once into a private copy that
# is checked and handed to the CLI by path, since run_write gives the CLI no stdin.
# The arguments are read the way the CLI's parser (commander) reads them: an option that takes a
# value takes the next word whatever it looks like (`--content '--file=x'` is a body, not a file),
# nothing after `--` is an option, and of several --file the last one is used. Only that one is
# checked and, if it is not a regular file, copied.
wdir=""
if page_write_cmd; then
  args=("$@")
  fi_=-1     # index of the word that holds the --file value
  pre=""     # what precedes the path inside that word (--file= or -f), empty when separate
  seen=""
  i=0
  while [ "$i" -lt "${#args[@]}" ]; do
    a="${args[$i]}"
    if [ -z "$seen" ]; then
      [ "$a" = "$sub" ] && seen=1
    else
      case "$a" in
        --) break ;;
        --file=*) fi_=$i pre="--file=" ;;
        -f | --file) i=$((i + 1)) fi_=$i pre="" ;;
        -f?*) fi_=$i pre="-f" ;;
        -c | --content | -t | --title | --format | --type | --plantuml-format) i=$((i + 1)) ;;
      esac
    fi
    i=$((i + 1))
  done
  if [ "$fi_" -ge 0 ] && [ "$fi_" -lt "${#args[@]}" ]; then
    f="${args[$fi_]#"$pre"}"
    if [ -n "$f" ] && [ ! -f "$f" ] && [ -r "$f" ]; then
      wdir="$(mktemp -d 2>/dev/null)" || { echo "confluence: cannot create a temporary directory" >&2; exit 1; }
      trap 'rm -rf "$wdir"' EXIT
      cat -- "$f" >"$wdir/body" || exit 1
      f="$wdir/body"
      args[$fi_]="$pre$f"
    fi
    # A relative name starting with "-" would be read by iconv as an option.
    case "$f" in -*) f="./$f" ;; esac
    if [ -n "$f" ] && [ -f "$f" ] && command -v iconv >/dev/null 2>&1 &&
      ! iconv -f UTF-8 -t UTF-32LE "$f" >/dev/null 2>&1; then
      echo "confluence: the --file body is not valid UTF-8, so nothing was sent; convert it first (for example: iconv -f SHIFT_JIS -t UTF-8 page.txt > page.md)" >&2
      exit 1
    fi
  fi
  set -- "${args[@]}"
  unset args fi_ pre seen i a f
fi

# The commands confluence-cli moves to the v2 API once v1 answers 410 (its README's list), where a
# grant without the newer granular scopes gets a bare 401.
if [ -n "$stale" ]; then
  case "$sub" in
    read | info | create | create-child | update | edit | move | delete | children | copy-tree | \
      export | spaces | space-lookup)
      echo "confluence: $stale" >&2 ;;
  esac
fi

# `confluence api --jq EXPR` spawns jq, which would inherit the token with the rest of the CLI's
# environment. Refuse it on an injected run (before anything is exported) and point at a pipe,
# which gives jq the response body and nothing else. A run on the user's own setup never gets here.
if [ "$sub" = api ]; then
  for arg in "$@"; do
    case "$arg" in
      --jq | --jq=*)
        echo "confluence: --jq is not available with the saved Atlassian connection (jq would inherit the token). Pipe instead: confluence api ... | jq '<expr>'" >&2
        exit 2 ;;
    esac
  done
fi

export CONFLUENCE_DOMAIN="$domain" CONFLUENCE_API_PATH="$apipath" CONFLUENCE_AUTH_TYPE="$auth" \
  CONFLUENCE_PROTOCOL=https CONFLUENCE_FORCE_CLOUD=true CONFLUENCE_CLI_ANALYTICS=false
unset CONFLUENCE_ALLOW_INSECURE_HTTP CONFLUENCE_SITE_URL CONFLUENCE_EMAIL
[ -z "$site" ] || export CONFLUENCE_SITE_URL="$site"
[ "$auth" != basic ] || [ -z "$login" ] || export CONFLUENCE_EMAIL="$login"
# The token is a plain (never exported) shell variable and reaches the CLI alone, as a prefix
# assignment on the one command that runs it: mktemp, sleep, grep, cat and the watchdog below are
# ordinary processes on PATH and must not inherit it.

# Read-only commands are re-run after a transport failure, as the jira wrapper does (up to twice,
# only the last attempt is shown). A word this does not know is a write: the direction to fail in
# is "run once", because a lost answer to a create/update/delete/comment/upload may have been
# applied.
readonly_cmd() {
  case "$sub" in
    search | read | info | spaces | space-lookup | find | children | comments | comment-lookup | \
      attachment-lookup | versions | property-list | property-get) true ;;
    attachments)
      # A download writes files, and a re-run would save them again under a new name. Commander
      # reads a short cluster (-dl2, -ld, -pd*.txt) option by option, so any single-dash word
      # with a d in it is taken as a download, whatever else it holds.
      for arg in "$@"; do
        case "$arg" in
          --download | --download=* | --dest | --dest=*) return 1 ;;
          --*) ;;
          -*d*) return 1 ;;
        esac
      done ;;
    *) false ;;
  esac
}
# True when the attempt failed without a proper answer. Only the CLI's own error message is read
# (`Error: …`, or the "error" field with --json), never the API response printed after it: that
# is the server's text, and an answered 400 whose body happens to say ECONNRESET was answered.
# "stream has been aborted" is axios's message for a response cut off after its headers.
transport_failure() {
  local msg esc
  # chalk colours the label when FORCE_COLOR is set even off a terminal: strip SGR codes first.
  esc="$(printf '\033')"
  msg="$(sed "s/${esc}\\[[0-9;]*m//g" "$1" 2>/dev/null |
    sed -n 's/^Error: //p;t;s/^[[:space:]]*"error": "\(.*\)",\{0,1\}$/\1/p' | head -n 1)"
  case "$msg" in "" | *"Request failed with status code"*) return 1 ;; esac
  printf '%s\n' "$msg" | grep -Eiq 'ECONNRESET|ETIMEDOUT|ECONNABORTED|EPIPE|EAI_AGAIN|socket hang up|Client network socket disconnected|timeout of [0-9]+ms exceeded|stream has been aborted'
}
# The status of a failed confluence-cli 2.31 call that Confluence answered with a 5xx, from its
# stderr in the file $1; nothing otherwise. The CLI's error handler prints axios's message for the
# request that failed, so the output must start as that handler's does: "Error: Request failed
# with status code 5xx" alone, or followed by "API response: <body>". What follows is Confluence's
# text and can quote anything, so only those two lines are read. Anything else gives nothing: an
# error wrapped in a command's own message, a warning or another line before it, the `api`
# command's bare body, and --json's object (its stderr must stay one JSON value, so no line may
# follow it).
confluence_5xx() {
  local esc
  esc="$(printf '\033')"
  head -n 2 -- "$1" 2>/dev/null | sed "s/${esc}\\[[0-9;]*m//g" | awk '
    NR == 1 { l1 = $0 } NR == 2 { l2 = $0 }
    END {
      if (l1 ~ /^Error: Request failed with status code 5[0-9][0-9]$/ && (NR == 1 || index(l2, "API response: ") == 1))
        print substr(l1, length(l1) - 2)
    }'
}
# outage_hint FILE RC: after a failed run whose stderr is in FILE (already relayed), one line
# naming the status watch when Confluence Cloud answered it with a 5xx (ADR 0133). A hint only:
# nothing creates the watch. The wording is watch.StatusHint("confluence"); a Go test compares the
# two. In doubt there is none:
# - Only for a Confluence Cloud connection ($cloud): a self-hosted Confluence has no status page.
# - Not when a proxy may carry the request (the variables axios and Node read for an https URL):
#   axios replays a failed CONNECT's status as if the server had answered it.
# - The status is taken as the site's. axios follows a redirect to any host without naming it;
#   none of the commands that get here is known to be redirected off the site, but a 5xx from
#   such a redirect target would be told as Confluence's.
# - A signal that arrived while the output was read wins: run_bounded's trap only sets $sig.
# The line is written by a separate, bounded process, so a reader that has gone (SIGPIPE) or
# stopped reading cannot end or hold the wrapper; without timeout it could not be bounded, so it is
# not written. --foreground keeps that process in the wrapper's process group: with `stty tostop`
# a writer outside the terminal's foreground group is stopped and the line lost.
outage_hint() {
  local st
  [ -n "$cloud" ] && [ -n "$1" ] && [ "$2" != 0 ] || return 0
  [ -z "${https_proxy:-}${HTTPS_PROXY:-}${all_proxy:-}${ALL_PROXY:-}" ] || return 0
  st="$(confluence_5xx "$1")"
  [ -n "$st" ] && [ -z "${sig:-}" ] && command -v timeout >/dev/null 2>&1 || return 0
  timeout --foreground -k 1 1 printf 'agent-fleet: Confluence answered %s (%s)\n' "$st" \
    "if Confluence is degraded, watch source=status ref=confluence types=status.recovered waits for it" \
    >&2 2>/dev/null || :
  return 0
}
# Runs the CLI into a private directory, re-running a read-only command on a transport failure
# (retries = 2; a page write gets 0), then replays the last attempt with the CLI's exit status.
# AF_CONFLUENCE_TIMEOUT bounds one attempt (seconds, default 60, 0 = none) with a shell watchdog,
# so no helper process holds the token; a timeout counts as a transport failure.
# AF_CONFLUENCE_RETRY_WAIT (ms) is for the tests.
run_bounded() {
  local retries="$1" d n=0 rc wait lim="${AF_CONFLUENCE_TIMEOUT:-60}" late pid="" wd="" sig=""
  shift
  d="$(mktemp -d 2>/dev/null)" || return 1
  case "$lim" in "" | *[!0-9]*) lim=60 ;; esac
  trap 'rm -rf "$d"; [ -z "$wdir" ] || rm -rf "$wdir"' EXIT
  trap 'sig=1; [ -z "$pid" ] || kill -TERM "$pid" 2>/dev/null' INT TERM HUP
  while :; do
    rm -f "$d/late"
    CONFLUENCE_API_TOKEN="$tok" "$real" "$@" >"$d/out" 2>"$d/err" </dev/null &
    pid=$!
    if [ "$lim" -gt 0 ]; then
      (
        sleep "$lim" &
        s=$!
        trap 'kill "$s" 2>/dev/null; exit 0' TERM
        wait "$s" || exit 0
        : >"$d/late"
        kill -TERM "$pid" 2>/dev/null
        sleep 5 &
        s=$!
        wait "$s"
        kill -KILL "$pid" 2>/dev/null
      ) &
      wd=$!
    fi
    wait "$pid"; rc=$?
    while kill -0 "$pid" 2>/dev/null; do wait "$pid"; rc=$?; done
    pid=""
    if [ -n "$wd" ]; then kill -TERM "$wd" 2>/dev/null; wait "$wd" 2>/dev/null; wd=""; fi
    [ -z "$sig" ] || exit 130
    late=""
    if [ -e "$d/late" ]; then
      late=1
      rc=124
      echo "confluence: no answer within $lim s (AF_CONFLUENCE_TIMEOUT sets the limit, 0 = none)" >>"$d/err"
    fi
    if [ "$rc" -eq 0 ] || { [ -z "$late" ] && ! transport_failure "$d/err"; }; then break; fi
    if [ "$retries" -eq 0 ]; then
      echo "$unknown_write" >>"$d/err"
      break
    fi
    if [ "$n" -ge "$retries" ]; then
      echo "confluence: giving up after $((n + 1)) attempts: Confluence did not answer" >&2
      break
    fi
    n=$((n + 1))
    wait="${AF_CONFLUENCE_RETRY_WAIT:-$((n * 500 + RANDOM % (n * 500 + 1)))}"
    case "$wait" in *[!0-9]*) wait=0 ;; esac
    sleep "$((wait / 1000)).$(printf '%03d' "$((wait % 1000))")"
    [ -z "$sig" ] || exit 130
  done
  cat "$d/out"
  cat "$d/err" >&2
  [ -n "$late" ] || outage_hint "$d/err" "$rc"
  [ -z "$sig" ] || exit 130
  exit "$rc"
}
unknown_write="confluence: the request was sent but no answer came back, so the page may or may not have been written; search for the title or read the page before running it again"
# A page write: unattended, it runs once under the watchdog; with a terminal attached it runs with
# no limit (the person can interrupt it) and its stderr is shown as it comes and also kept, so a
# transport failure still gets the unknown-outcome line. tee runs without the token.
run_write() {
  local rc
  if [ ! -t 1 ] && [ ! -t 2 ]; then run_bounded 0 "$@"; fi
  if [ -z "$wdir" ]; then
    wdir="$(mktemp -d 2>/dev/null)" || { CONFLUENCE_API_TOKEN="$tok" exec "$real" "$@" </dev/null; }
    trap 'rm -rf "$wdir"' EXIT
  fi
  # tee is started from this shell so its PID is known: the copy is read only after tee has
  # written all of it, and before the EXIT trap removes the directory.
  exec {errfd}> >(tee "$wdir/err" >&2)
  teepid=$!
  CONFLUENCE_API_TOKEN="$tok" "$real" "$@" </dev/null 2>&"$errfd"
  rc=$?
  exec {errfd}>&-
  wait "$teepid" 2>/dev/null
  if [ "$rc" -ne 0 ] && transport_failure "$wdir/err"; then echo "$unknown_write" >&2; fi
  outage_hint "$wdir/err" "$rc"
  exit "$rc"
}
if page_write_cmd; then run_write "$@"; fi
if readonly_cmd "$@" && [ ! -t 1 ] && [ ! -t 2 ]; then
  run_bounded 2 "$@"
fi
CONFLUENCE_API_TOKEN="$tok" exec "$real" "$@"
