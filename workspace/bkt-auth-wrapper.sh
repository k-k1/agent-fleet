#!/usr/bin/env bash
# Bitbucket CLI (bkt) transparent-auth wrapper — the Bitbucket counterpart of gh-auth-wrapper.sh.
#
# bkt reads neither git's credential helper nor the Agent's store, and the container has no OS
# keychain for `bkt auth login`. This sits in front of the real binary (/usr/local/libexec/bkt),
# asks the Agent for the Connections credential on every call (so an expired OAuth token has
# already been refreshed, exactly as for git) and hands it to bkt through its headless
# environment variables (docs/build/08 §8.3).
#
# - An explicit BKT_TOKEN / BKT_HOST, or a config file bkt itself wrote (`bkt auth login`,
#   `bkt context create`, e.g. a Data Center host), is the user's own setup: exec unchanged.
#   Injecting BKT_HOST here would override their contexts.
# - Fails closed: any helper error leaves bkt running with no injected auth.
# - Off a terminal, bkt's stderr runs through a filter for the two lines added below (missing
#   scope, status watch after a 5xx); the exit status stays bkt's.
# - The token only ever lives in this shell's variables and, at the very end, in the exec'd
#   bkt's environment: never argv, never a file, never printed. xtrace is switched off first
#   because an inherited SHELLOPTS=xtrace would echo every assignment below.
set +x

real="${AF_BKT_REAL:-/usr/local/libexec/bkt}"

# `bkt --version` needs no credential. Skipping the helper keeps the Toolchains probe (which
# runs this wrapper) from taking the store lock or refreshing an OAuth token over the network,
# which with a connection can outlast the probe timeout and report the effective column as a
# timeout.
if [ "$#" -eq 1 ] && [ "$1" = "--version" ]; then
  exec "$real" "$@"
fi

if [ -n "${BKT_TOKEN:-}" ] || [ -n "${BKT_HOST:-}" ] ||
  [ -e "${BKT_CONFIG_DIR:-${XDG_CONFIG_HOME:-${HOME:-/nonexistent}/.config}/bkt}/config.yml" ]; then
  exec "$real" "$@"
fi

# First value of a `key=value` line in the credential-protocol text on stdin.
field() { sed -n "s/^$1=//;T;p;q"; }

cred="$(printf 'protocol=https\nhost=bitbucket.org\n\n' | GIT_TERMINAL_PROMPT=0 git credential fill 2>/dev/null)" || cred=""
user="$(printf '%s\n' "$cred" | field username)"
tok="$(printf '%s\n' "$cred" | field password)"
method=""

case "$user" in
  # OAuth connection: the helper's token is a Bitbucket access token, sent as a bearer.
  x-token-auth) [ -n "$tok" ] && method=bearer ;;
  # Pasted API token: git gets a static username, the REST API wants the Atlassian email.
  x-bitbucket-api-token-auth)
    cred="$(workspace-agent bkt-cred 2>/dev/null)" || cred=""
    user="$(printf '%s\n' "$cred" | field username)"
    tok="$(printf '%s\n' "$cred" | field password)"
    [ -n "$user" ] && [ -n "$tok" ] && method=basic
    ;;
esac

[ -n "$method" ] || exec "$real" "$@"

# Exports the credential; called only right before bkt is exec'd, so no other helper (mktemp,
# awk, rm) ever has the token in its environment.
inject() {
  export BKT_TOKEN="$tok" BKT_HOST=https://bitbucket.org BKT_AUTH_METHOD="$method"
  if [ "$method" = basic ]; then export BKT_USERNAME="$user"; else unset BKT_USERNAME; fi
}

# A terminal keeps bkt's own stderr (a person reads the error, and prompts and colours stay).
if [ -t 2 ]; then inject; exec "$real" "$@"; fi

# Bitbucket answers a missing scope with a bare 403 that names no scope, and an agent reading it
# goes looking for another credential. With the Settings connection injected, that 403 means the
# connection lacks the scope, so one line after bkt's own error says what to add and who adds it.
# Only stderr passes through the filter; stdout stays bkt's, so --json output is untouched.
sub=""
verb=""
skip=""
for a in "$@"; do
  if [ -n "$skip" ]; then skip=""; continue; fi
  case "$a" in
    # bkt's global flags that take a separate value; the value is not the subcommand.
    -c | --context | --format | --jq | --template) skip=1 ;;
    --json | --yaml | -h | --help | -*=* | -c?*) ;;
    # After the subcommand, as cobra does: any other flag takes the next word as its value.
    -*) [ -z "$sub" ] || skip=1 ;;
    *) if [ -z "$sub" ]; then sub="$a"; else verb="$a"; break; fi ;;
  esac
done
case "$method:$sub" in
  bearer:pr) need="Pull requests: Read and Write" ;;
  bearer:pipeline) need="Pipelines: Read (and Pipelines: Write to run or stop a pipeline)" ;;
  bearer:*) need="the permission this command needs" ;;
  basic:pr) need="read:pullrequest:bitbucket and write:pullrequest:bitbucket" ;;
  basic:pipeline) need="read:pipeline:bitbucket (and write:pipeline:bitbucket to run or stop a pipeline)" ;;
  basic:*) need="the scope this command needs" ;;
esac
if [ "$method" = bearer ]; then
  hint="bkt: the Bitbucket connection in Settings lacks a scope for this command. A tenant administrator adds $need to the tenant's Bitbucket OAuth consumer, then you reconnect Bitbucket in Settings > Connections (the current token keeps the old permissions). Retrying with another credential will not help."
else
  hint="bkt: the Bitbucket API token saved in Settings lacks a scope for this command. Create a new API token with $need and paste it in Settings > Connections. Retrying with another credential will not help."
fi

# A 5xx from Bitbucket Cloud gets one line naming the status watch that waits for recovery
# (ADR 0133). Only where the answer is bitbucket.org's for certain: the injected BKT_HOST sends the
# call there, but bkt follows a redirect to any host (a log or a download is stored elsewhere) and
# does not say which one answered. So `pipeline logs` and `api`, whose path can be anything, get
# none, nor do an extension, which prints errors of its own, and `auth`, `context` and `project`,
# which take another host. The wording is watch.StatusHint("bitbucket"); a Go test compares the two.
outage=""
case "$sub $verb" in
  "pipeline logs") ;;
  branch\ * | commit\ * | issue\ * | pipeline\ * | pr\ * | repo\ * | status\ * | variable\ * | webhook\ *)
    outage="if Bitbucket is degraded, watch source=status ref=bitbucket types=status.recovered waits for it"
    ;;
esac
# What bkt 0.42.8 puts before the status of a failed call (none for most). Other text there is
# an error of its own, e.g. of a --jq expression, and a number in it is no status. A prefix has to
# show where it ends: "failed to upload <file>" is left out, because the name can hold a status.
doing='^(resolve current Bitbucket (Cloud user|user "[^"]*")|(failed to get|resolving) current user'
doing+='|PR author has no identity and cannot determine current user|fetching default reviewers'
doing+='|fetch (pipeline )?failed after [0-9]+ attempts|fetch mergeability checks'
doing+='|declined PR but failed to delete source branch "[^"]*"|merge task [^ ]+ for .* before retrying'
doing+='|could not confirm inline comment creation\. No task request was sent'
doing+='|created inline comment [0-9]+ on pull request #[0-9]+\. Could not confirm task creation'
doing+='|failed to list deployment environments|failed to (create|update) variable "[^"]*")$'

# bkt no longer replaces this process, so a signal sent to the wrapper's PID (a caller's timeout
# or cancel) is forwarded, or bkt would outlive the caller and keep calling the API. The filter
# reads a FIFO rather than sitting in a pipeline so bkt's PID is known, and it runs without the
# token in its environment. Any setup failure falls back to plain bkt.
command -v awk >/dev/null 2>&1 || { inject; exec "$real" "$@"; }
d="$(mktemp -d 2>/dev/null)" || { inject; exec "$real" "$@"; }
if ! mkfifo "$d/err" 2>/dev/null; then rm -rf "$d"; inject; exec "$real" "$@"; fi

# bkt 0.42.8 ends a failed call with "Error: [what it was doing: ]503 Service Unavailable[: the
# answer's text]". Only that status, on the first such line, is the call's own. What follows is text
# from the API, which can quote another one, also on a line of its own. The filter cannot
# know whether bkt failed, so it hands a 5xx to the wrapper in its exit status, as 10 to 109:
# clear of awk's own failures (1, 2), the shell's (126, 127) and signals (129 and up).
(
  HINT="$hint" DOING="$doing" exec awk '{ print; fflush() }
    tolower($0) ~ /lack one or more required privilege scopes/ { hit = 1 }
    !reported && /^Error: / {
      reported = 1
      split(substr($0, 8, 1000), part, ": ")
      said = part[1] ~ ENVIRON["DOING"] ? part[2] : part[1]
      if (said ~ /^[1-5][0-9][0-9]( |$)/) status = substr(said, 1, 3) + 0
    }
    END {
      if (hit) print ENVIRON["HINT"]
      if (status >= 500) exit status - 490
    }' <"$d/err" >&2
) &
fpid=$!
# A background job's stdin defaults to /dev/null; <&0 keeps the caller's. The subshell execs, so
# $! is bkt's own PID.
(inject; exec "$real" "$@") <&0 2>"$d/err" &
pid=$!
# A signal goes to whichever process the wrapper is waiting on: bkt while it runs, then the
# filter. The filter ends at EOF, which a process bkt left behind holding stderr can postpone,
# so once the caller has signalled, the filter is stopped rather than awaited.
target=$pid
caught=""
signalled=""
for s in TERM INT HUP; do
  # shellcheck disable=SC2064 # expand $s now, $target when the signal arrives
  trap "caught=1; signalled=1; kill -s $s \"\$target\" 2>/dev/null || :" "$s"
done
# wait returns early when a trapped signal arrives; wait again for the process's own status. The
# status is taken in a list: an inherited errexit would otherwise end the script here.
while :; do
  caught=""
  rc=0
  wait "$pid" || rc=$?
  [ -n "$caught" ] || break
done
target=$fpid
[ -z "$signalled" ] || kill "$fpid" 2>/dev/null || :
while :; do
  caught=""
  frc=0
  wait "$fpid" || frc=$?
  [ -n "$caught" ] || break
done
rm -rf "$d"
if [ -n "$outage" ] && [ "$rc" -ne 0 ] && [ -z "$signalled" ] && [ "$frc" -ge 10 ] && [ "$frc" -le 109 ]; then
  # In a process of its own and for a second at most: a reader that is gone or has stalled must
  # change neither the exit status nor, by much, when this call ends. In the background, because
  # the shell would act on a signal only after a foreground command.
  timeout 1 printf 'agent-fleet: Bitbucket answered %s (%s)\n' "$((frc + 490))" "$outage" >&2 &
  target=$!
  # A signal from before the assignment went to the filter.
  [ -n "$signalled" ] || wait "$target" || :
  if [ -n "$signalled" ]; then
    kill "$target" 2>/dev/null || :
    wait "$target" || :
  fi
fi
exit "$rc"
