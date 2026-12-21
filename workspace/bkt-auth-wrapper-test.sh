#!/usr/bin/env bash
# Behaviour of workspace/bkt-auth-wrapper.sh against a stub `git` (the credential helper), a
# stub `workspace-agent` (bkt-cred) and a stub bkt that records what it was started with.
#
#   workspace/bkt-auth-wrapper-test.sh
#
# Tokens below are fake. What matters: which environment the real binary receives, that the
# token never shows up in argv or in the wrapper's own output, and that every helper failure
# degrades to "bkt without injected auth".
set -u

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WRAPPER="$HERE/bkt-auth-wrapper.sh"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
mkdir "$T/bin" "$T/home"

# `git credential fill` answers $T/git.out verbatim (or fails when it is absent) and logs the call.
cat >"$T/bin/git" <<'STUB'
#!/bin/sh
set +x
echo "$*" >>"$STUB_DIR/git.calls"
[ "$1 $2" = "credential fill" ] || exit 2
cat >"$STUB_DIR/git.stdin"
[ -f "$STUB_DIR/git.out" ] || exit 1
cat "$STUB_DIR/git.out"
STUB
cat >"$T/bin/workspace-agent" <<'STUB'
#!/bin/sh
set +x
echo "$*" >>"$STUB_DIR/agent.calls"
[ "$1" = bkt-cred ] || exit 2
[ -f "$STUB_DIR/agent.out" ] || exit 1
cat "$STUB_DIR/agent.out"
STUB
# The "real" bkt: one line per interesting env var plus its argv, one element per line.
cat >"$T/bin/bkt-real" <<'STUB'
#!/bin/sh
set +x
{
  echo "TOKEN=${BKT_TOKEN-<unset>}"
  echo "HOST=${BKT_HOST-<unset>}"
  echo "METHOD=${BKT_AUTH_METHOD-<unset>}"
  echo "USERNAME=${BKT_USERNAME-<unset>}"
  for a in "$@"; do echo "ARG=$a"; done
} >"$STUB_DIR/bkt.seen"
[ -z "${STUB_BKT_STDIN-}" ] || cat >"$STUB_DIR/bkt.stdin"
if [ -n "${STUB_BKT_SLEEP-}" ]; then
  echo $$ >"$STUB_DIR/bkt.pid"
  # The sleep is left running on purpose: it holds stderr open after bkt dies, as a process
  # bkt leaves behind would, and the wrapper must not wait for it.
  trap 'echo TERM >"$STUB_DIR/bkt.sig"; exit 143' TERM
  sleep "$STUB_BKT_SLEEP" &
  echo $! >"$STUB_DIR/sleep.pid"
  wait
fi
[ -z "${STUB_BKT_OUT-}" ] || echo "$STUB_BKT_OUT"
if [ -n "${STUB_BKT_PROGRESS-}" ]; then
  printf '  progress\\step \000 \n' >&2
  while [ ! -e "$STUB_DIR/proceed" ]; do sleep 0.1; done
fi
[ -z "${STUB_BKT_ERR-}" ] || echo "$STUB_BKT_ERR" >&2
exit "${STUB_BKT_EXIT:-0}"
STUB
chmod +x "$T/bin/"*

fails=0
fail() { echo "FAIL: $*" >&2; fails=$((fails + 1)); }

# run <env assignments…> -- <bkt args…>: a clean slate, then the wrapper. stdout/stderr land in
# $T/out and $T/err, the exit status in $rc, what the stub saw in $T/bkt.seen.
run() {
  local envs=()
  while [ "$1" != -- ]; do envs+=("$1"); shift; done
  shift
  rm -f "$T/bkt.seen" "$T/git.calls" "$T/agent.calls" "$T/git.stdin"
  env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" AF_BKT_REAL="$T/bin/bkt-real" \
    "${envs[@]}" bash "$WRAPPER" "$@" >"$T/out" 2>"$T/err"
  rc=$?
}
seen() { sed -n "s/^$1=//p" "$T/bkt.seen"; }
expect() { # expect <label> <var> <want>
  local got
  got="$(seen "$2")"
  [ "$got" = "$3" ] || fail "$1: $2 = '$got', want '$3'"
}
no_leak() { # no_leak <label> <secret>: not in argv, not in the wrapper's own output
  if grep -q "^ARG=.*$2" "$T/bkt.seen" 2>/dev/null; then fail "$1: secret in argv"; fi
  if grep -q "$2" "$T/out" "$T/err" 2>/dev/null; then fail "$1: secret in wrapper output"; fi
}

reset() { rm -f "$T/git.out" "$T/agent.out"; rm -rf "$T/home/.config"; }

# 1. OAuth connection → bearer, no username.
reset
printf 'protocol=https\nhost=bitbucket.org\nusername=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
run BKT_USERNAME=stale -- pr list --state "open pr"
expect oauth TOKEN fake-oauth-tok
expect oauth HOST https://bitbucket.org
expect oauth METHOD bearer
expect oauth USERNAME '<unset>'
[ "$(grep -c '^ARG=' "$T/bkt.seen")" = 4 ] || fail "oauth: argv not passed through intact"
grep -q '^ARG=open pr$' "$T/bkt.seen" || fail "oauth: argument with a space was split"
grep -q 'host=bitbucket.org' "$T/git.stdin" || fail "oauth: helper not asked for bitbucket.org"
[ ! -f "$T/agent.calls" ] || fail "oauth: bkt-cred must not be consulted"
no_leak oauth fake-oauth-tok

# 2. Pasted API token → basic with the Atlassian email from bkt-cred.
reset
printf 'username=x-bitbucket-api-token-auth\npassword=fake-git-tok\n' >"$T/git.out"
printf 'username=me@example.com\npassword=fake-api-tok\n' >"$T/agent.out"
run -- pr list
expect api TOKEN fake-api-tok
expect api HOST https://bitbucket.org
expect api METHOD basic
expect api USERNAME me@example.com
no_leak api fake-api-tok
no_leak api fake-git-tok

# 3. API-token connection but bkt-cred answers nothing → no injection (fail closed).
reset
printf 'username=x-bitbucket-api-token-auth\npassword=fake-git-tok\n' >"$T/git.out"
run -- pr list
[ -f "$T/bkt.seen" ] || fail "no bkt-cred answer: bkt did not run"
expect nocred TOKEN '<unset>'
expect nocred HOST '<unset>'

# 4. The helper fails / answers nothing → bkt still runs, nothing injected, exit status kept.
reset
run STUB_BKT_EXIT=7 -- pr list
[ "$rc" = 7 ] || fail "helper failure: exit status $rc, want 7 from bkt"
expect nohelper TOKEN '<unset>'
expect nohelper METHOD '<unset>'

# 5. A credential for another kind of user (not one of the two shapes) is left alone.
reset
printf 'username=someone\npassword=fake-other\n' >"$T/git.out"
run -- pr list
expect other TOKEN '<unset>'

# 5b. OAuth username with an empty password → nothing.
reset
printf 'username=x-token-auth\npassword=\n' >"$T/git.out"
run -- pr list
expect emptytok TOKEN '<unset>'

# 6. Explicit BKT_TOKEN is never replaced, and the helper is not even consulted.
reset
printf 'username=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
run BKT_TOKEN=mine -- pr list
expect explicit TOKEN mine
expect explicit HOST '<unset>'
[ ! -f "$T/git.calls" ] || fail "explicit BKT_TOKEN: helper was consulted"

# 7. Explicit BKT_HOST (a Data Center host) is the user's setup too.
reset
printf 'username=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
run BKT_HOST=https://bitbucket.example.test -- pr list
expect explicit-host HOST https://bitbucket.example.test
expect explicit-host TOKEN '<unset>'

# 8. A config bkt wrote itself (contexts) wins over injection, both in the default place and
#    under BKT_CONFIG_DIR.
reset
printf 'username=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
mkdir -p "$T/home/.config/bkt"
: >"$T/home/.config/bkt/config.yml"
run -- pr list
expect config TOKEN '<unset>'
rm -rf "$T/home/.config"
mkdir -p "$T/cfg"
: >"$T/cfg/config.yml"
run BKT_CONFIG_DIR="$T/cfg" -- pr list
expect config-dir TOKEN '<unset>'
# …but an empty config dir does not (bkt never creates the file by merely running).
rm -f "$T/cfg/config.yml"
run BKT_CONFIG_DIR="$T/cfg" -- pr list
expect empty-config-dir TOKEN fake-oauth-tok

# 9. An inherited xtrace must not echo the token.
reset
printf 'username=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
run SHELLOPTS=xtrace -- pr list
expect xtrace TOKEN fake-oauth-tok
no_leak xtrace fake-oauth-tok

# 10. The wrapper does not export the token to the helpers it calls (they run before the
#     export); a stub that dumps its env would otherwise see it. Checked through the API path:
#     bkt-cred runs with no BKT_TOKEN in its environment.
reset
printf 'username=x-bitbucket-api-token-auth\npassword=fake-git-tok\n' >"$T/git.out"
cat >"$T/bin/workspace-agent" <<'STUB'
#!/bin/sh
set +x
[ -z "${BKT_TOKEN-}" ] || echo leaked >"$STUB_DIR/agent.leak"
printf 'username=me@example.com\npassword=fake-api-tok\n'
STUB
rm -f "$T/agent.leak"
run -- pr list
[ ! -f "$T/agent.leak" ] || fail "BKT_TOKEN visible to a helper"
expect helperenv TOKEN fake-api-tok

# 11. A missing-scope 403 on the injected connection gets one line naming the scope and who adds
#     it; bkt's own error, its stdout and its exit status pass through unchanged.
scope403='Error: 403 Forbidden: Your credentials lack one or more required privilege scopes.'
reset
printf 'username=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
run STUB_BKT_EXIT=1 STUB_BKT_ERR="$scope403" STUB_BKT_OUT='{"partial":true}' -- pr create --title t
[ "$rc" = 1 ] || fail "scope oauth: exit status $rc, want 1 from bkt"
[ "$(cat "$T/out")" = '{"partial":true}' ] || fail "scope oauth: stdout changed: $(cat "$T/out")"
[ "$(sed -n 1p "$T/err")" = "$scope403" ] || fail "scope oauth: bkt's error not passed first"
grep -q 'Pull requests: Read and Write' "$T/err" || fail "scope oauth: hint does not name the PR scope"
grep -q 'OAuth consumer' "$T/err" || fail "scope oauth: hint does not say who adds it"
[ "$(wc -l <"$T/err")" = 2 ] || fail "scope oauth: want exactly one hint line"
no_leak scope-oauth fake-oauth-tok

reset
printf 'username=x-bitbucket-api-token-auth\npassword=fake-git-tok\n' >"$T/git.out"
printf 'username=me@example.com\npassword=fake-api-tok\n' >"$T/agent.out"
run STUB_BKT_EXIT=1 STUB_BKT_ERR="$scope403" -- --json pipeline list
grep -q 'read:pipeline:bitbucket' "$T/err" || fail "scope api: hint does not name the pipeline scope"
grep -q 'new API token' "$T/err" || fail "scope api: hint does not say to mint a new token"
no_leak scope-api fake-api-tok

# 12. Other errors get no hint, and neither does a 403 on the user's own setup (BKT_TOKEN).
reset
printf 'username=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
run STUB_BKT_EXIT=1 STUB_BKT_ERR='Error: 404 Not Found' -- pr view 1
[ "$(cat "$T/err")" = 'Error: 404 Not Found' ] || fail "404: stderr changed: $(cat "$T/err")"
run BKT_TOKEN=mine STUB_BKT_EXIT=1 STUB_BKT_ERR="$scope403" -- pr create
[ "$(cat "$T/err")" = "$scope403" ] || fail "own token: hint added to the user's own setup"

# 13. Global flags that take a value are not the subcommand.
reset
printf 'username=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
run STUB_BKT_EXIT=1 STUB_BKT_ERR="$scope403" -- --format json pr create
grep -q 'Pull requests: Read and Write' "$T/err" || fail "--format value taken as the subcommand"
run STUB_BKT_EXIT=1 STUB_BKT_ERR="$scope403" -- --template pr pipeline list
grep -q 'Pipelines: Read' "$T/err" || fail "--template value taken as the subcommand"
run STUB_BKT_EXIT=1 STUB_BKT_ERR="$scope403" -- --jq=.x -c work pipeline list
grep -q 'Pipelines: Read' "$T/err" || fail "-c value taken as the subcommand"
run STUB_BKT_EXIT=1 STUB_BKT_ERR="$scope403" -- -mmsg pr decline 42
grep -q 'Pull requests: Read and Write' "$T/err" || fail "-mmsg took the subcommand as its value"
run STUB_BKT_EXIT=1 STUB_BKT_ERR="$scope403" -- --workspace w pr list
grep -q 'Pull requests: Read and Write' "$T/err" || fail "--workspace value taken as the subcommand"

# 14. Only bkt gets the token: the filter and the FIFO helpers run without it.
reset
printf 'username=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
for h in python3 mktemp mkfifo rm; do
  cat >"$T/bin/$h" <<STUB
#!/bin/sh
[ -z "\${BKT_TOKEN-}" ] || echo $h >>"\$STUB_DIR/helper.leak"
echo $h >>"\$STUB_DIR/helper.ran"
exec /usr/bin/$h "\$@"
STUB
  chmod +x "$T/bin/$h"
done
/usr/bin/rm -f "$T/helper.leak" "$T/helper.ran"
run STUB_BKT_EXIT=1 STUB_BKT_ERR="$scope403" -- pr create
[ ! -f "$T/helper.leak" ] || fail "BKT_TOKEN visible to: $(tr '\n' ' ' <"$T/helper.leak")"
for h in python3 mktemp mkfifo rm; do
  grep -qx "$h" "$T/helper.ran" 2>/dev/null || fail "helper stub $h never ran"
done
grep -q 'Pull requests' "$T/err" || fail "helper stubs: filter did not run"
expect helpers TOKEN fake-oauth-tok
/usr/bin/rm -f "$T/bin/python3" "$T/bin/mktemp" "$T/bin/mkfifo" "$T/bin/rm"

# 15. stdin still reaches bkt (a background job would otherwise read /dev/null).
reset
printf 'username=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
rm -f "$T/bkt.stdin"
echo 'body from stdin' | env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" \
  AF_BKT_REAL="$T/bin/bkt-real" STUB_BKT_STDIN=1 bash "$WRAPPER" pr create >/dev/null 2>"$T/err"
[ "$(cat "$T/bkt.stdin" 2>/dev/null)" = 'body from stdin' ] || fail "stdin did not reach bkt"

# 16. SIGTERM to the wrapper's own PID reaches bkt, and the wrapper exits with bkt's status.
reset
printf 'username=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
rm -f "$T/bkt.pid" "$T/bkt.sig" "$T/sleep.pid"
env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" AF_BKT_REAL="$T/bin/bkt-real" \
  STUB_BKT_SLEEP=30 bash "$WRAPPER" pr list >/dev/null 2>"$T/err" &
wpid=$!
for _ in $(seq 50); do [ -s "$T/bkt.pid" ] && break; sleep 0.1; done
start=$SECONDS
kill -TERM "$wpid"
wait "$wpid"
rc=$?
[ $((SECONDS - start)) -lt 10 ] || fail "after SIGTERM the wrapper waited for bkt's leftover child"
kill "$(cat "$T/sleep.pid")" 2>/dev/null || true
[ -f "$T/bkt.sig" ] || fail "SIGTERM to the wrapper did not reach bkt"
[ "$rc" = 143 ] || fail "after SIGTERM: exit status $rc, want 143"
bpid="$(cat "$T/bkt.pid" 2>/dev/null)"
if [ -n "$bpid" ] && kill -0 "$bpid" 2>/dev/null; then fail "bkt outlived the wrapper"; kill "$bpid"; fi

# 17. bkt exits first but leaves a child holding stderr, so the wrapper waits on the filter.
#     Cancellation then stops the filter without adding diagnostics to bkt's stderr.
reset
printf 'username=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
cat >"$T/bin/python3" <<'STUB'
#!/bin/sh
echo $$ >"$STUB_DIR/filter.pid"
case "$STUB_SIGNAL_CASE" in
  INT) exec env --ignore-signal=INT /usr/bin/python3 "$@" ;;
  filter-INT) exec env --default-signal=INT /usr/bin/python3 "$@" ;;
  *) exec /usr/bin/python3 "$@" ;;
esac
STUB
cat >"$T/bin/bkt-orphan" <<'STUB'
#!/bin/sh
sleep 30 &
echo $! >"$STUB_DIR/sleep.pid"
echo 'orphan ready' >&2
exit 0
STUB
chmod +x "$T/bin/python3" "$T/bin/bkt-orphan"
for signal_case in TERM INT filter-INT; do
  rm -f "$T/filter.pid" "$T/sleep.pid"
  : >"$T/err"
  # A Bash background job can inherit SIGINT ignored, unlike a foreground call interrupted by Ctrl-C.
  env -i --default-signal=INT PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" \
    STUB_SIGNAL_CASE="$signal_case" AF_BKT_REAL="$T/bin/bkt-orphan" \
    bash "$WRAPPER" pr list >/dev/null 2>"$T/err" &
  wpid=$!
  for _ in $(seq 50); do grep -Fxq 'orphan ready' "$T/err" && break; sleep 0.1; done
  if [ ! -s "$T/filter.pid" ] || ! grep -Fxq 'orphan ready' "$T/err"; then
    fail "orphan $signal_case: the filter did not start (test is void)"
  fi
  filter_pid="$(cat "$T/filter.pid" 2>/dev/null)"
  sleep 0.3
  kill -0 "$wpid" 2>/dev/null || fail "orphan $signal_case: wrapper did not wait for the filter (test is void)"
  start=$SECONDS
  case "$signal_case" in
    filter-INT) [ -z "$filter_pid" ] || kill -INT "$filter_pid" ;;
    *) kill -s "$signal_case" "$wpid" ;;
  esac
  wait "$wpid"
  rc=$?
  [ "$rc" = 0 ] || fail "orphan $signal_case: exit status $rc, want 0"
  [ $((SECONDS - start)) -lt 10 ] || fail "orphan $signal_case: wrapper did not end promptly"
  [ "$(cat "$T/err")" = 'orphan ready' ] || fail "orphan $signal_case: unexpected stderr: $(cat "$T/err")"
  if [ -n "$filter_pid" ] && kill -0 "$filter_pid" 2>/dev/null; then
    fail "orphan $signal_case: the filter outlived the wrapper"
    kill "$filter_pid"
  fi
  [ ! -s "$T/sleep.pid" ] || kill "$(cat "$T/sleep.pid")" 2>/dev/null || true
done
rm -f "$T/bin/python3" "$T/bin/bkt-orphan"

# 18. A 5xx from Bitbucket Cloud adds one line naming the status watch; bkt's error, stdout and
#     exit status stay. The wordings are bkt 0.42.8's, taken from a local server.
watch_hint='if Bitbucket is degraded, watch source=status ref=bitbucket types=status.recovered waits for it'
hinted() { # hinted <label> <status> <bkt's stderr>
  [ "$(cat "$T/err")" = "$3
agent-fleet: Bitbucket answered $2 ($watch_hint)" ] || fail "$1: stderr: $(cat "$T/err")"
}
unhinted() { # unhinted <label> <bkt's stderr>
  [ "$(cat "$T/err")" = "$2" ] || fail "$1: stderr changed: $(cat "$T/err")"
}
oauth() {
  reset
  printf 'username=x-token-auth\npassword=fake-oauth-tok\n' >"$T/git.out"
}
oauth
e='Error: 503 Service Unavailable'
run STUB_BKT_EXIT=1 STUB_BKT_ERR="$e" STUB_BKT_OUT='{"partial":true}' -- pr list
hinted '5xx' 503 "$e"
[ "$rc" = 1 ] || fail "5xx: exit status $rc, want 1 from bkt"
[ "$(cat "$T/out")" = '{"partial":true}' ] || fail "5xx: stdout changed: $(cat "$T/out")"
no_leak 5xx fake-oauth-tok
run STUB_BKT_EXIT=4 STUB_BKT_ERR="$e" -- pr list
[ "$rc" = 4 ] || fail "5xx: exit status $rc, want 4 from bkt"
while IFS='|' read -r want e; do
  e="$(printf '%b' "$e")"
  run STUB_BKT_EXIT=1 STUB_BKT_ERR="$e" -- pr list
  hinted "wording '$e'" "$want" "$e"
done <<'CASES'
500|Error: 500 Internal Server Error: Something went wrong
502|Error: 502 Bad Gateway: <html>\n<body>502: 404 Not Found</body>\nError: 400 Bad Request
520|Error: 520 : x
599|Error: 599 Custom
503|Error: resolve current Bitbucket user "a@example.com": 503 Service Unavailable
503|Error: fetch failed after 3 attempts: 503 Service Unavailable
502|Error: created inline comment 404 on pull request #7. Could not confirm task creation: 502 Bad Gateway
500|Error: failed to create variable "KEY": 500 Internal Server Error
503|  Error fetching status (attempt 1/3): 500 Internal Server Error\nError: 503 Service Unavailable: upstream said: 404 Not Found
CASES
e='Error: 503 Service Unavailable'
for c in branch commit issue pipeline pr repo status variable webhook; do
  run STUB_BKT_EXIT=1 STUB_BKT_ERR="$e" -- --format json "$c"
  hinted "command $c" 503 "$e"
done
reset
printf 'username=x-bitbucket-api-token-auth\npassword=fake-git-tok\n' >"$T/git.out"
run STUB_BKT_EXIT=1 STUB_BKT_ERR="$e" -- pr list
hinted 'api token' 503 "$e"

# 19. No hint: another status, one only quoted by the API or in an error of bkt's own, a retry that
#     recovered, a call that succeeded, or a command that another host can have answered.
oauth
for e in \
  'Error: 404 Not Found' \
  'Error: 429 Too Many Requests' \
  'Error: 400 Bad Request: upstream said: 503 Service Unavailable' \
  'Error: 400 Bad Request: bad
Error: 503 Service Unavailable' \
  'Error: fetch mergeability checks: 403 Forbidden: 503 Service Unavailable' \
  'Error: exit status 128
Error: 503 Service Unavailable' \
  'Error: 5031 things are wrong' \
  'Error: jq evaluation failed: error: 503 Service Unavailable' \
  'Error: jq evaluation failed: 503 Service Unavailable' \
  'Error: failed to download a.txt: 503 Service Unavailable' \
  'Error: failed to upload /tmp/image: 503 Service Unavailable.png: 403 Forbidden' \
  'Error: failed to create variable "a: 503 b": 403 Forbidden' \
  'Error: refusing to send credentials to https://503 x' \
  '<-- 503 Service Unavailable' \
  '  ⚠ Error fetching status (attempt 1/3): 503 Service Unavailable'; do
  run STUB_BKT_EXIT=1 STUB_BKT_ERR="$e" -- pr checks 1
  unhinted "no hint for '$e'" "$e"
  [ "$rc" = 1 ] || fail "no hint for '$e': exit status $rc"
done
e='Error: 503 Service Unavailable'
run STUB_BKT_ERR="$e" -- pr list
unhinted 'success' "$e"
[ "$rc" = 0 ] || fail "success: exit status $rc"
for c in api auth context extension mcp project skill; do
  run STUB_BKT_EXIT=1 STUB_BKT_ERR="$e" -- "$c" pr
  unhinted "command $c" "$e"
done
for a in 'pipeline logs 42' 'pipeline --workspace w logs 42' '--json pipeline --json logs 42' \
  'pipeline -c w --repo=r logs 42' '--workspace pr pipeline logs 42'; do
  # shellcheck disable=SC2086 # one word per argument
  run STUB_BKT_EXIT=1 STUB_BKT_ERR="$e" -- $a
  unhinted "$a" "$e"
done
for a in 'pipeline list --workspace logs --repo r' 'pipeline --workspace logs list' 'pipeline view logs' \
  '--workspace w pipeline list' '--json pr list' '-cwork pr list' \
  '-Rapp variable list' '-R app variable list' '-m=x pr decline 42'; do
  # shellcheck disable=SC2086 # one word per argument
  run STUB_BKT_EXIT=1 STUB_BKT_ERR="$e" -- $a
  hinted "$a" 503 "$e"
done

# 20. The user's own setup may be a Data Center host, which has no public status page.
run BKT_HOST=https://bitbucket.example.test BKT_TOKEN=mine STUB_BKT_EXIT=1 STUB_BKT_ERR="$e" -- pr list
unhinted 'own host' "$e"
mkdir -p "$T/home/.config/bkt"
: >"$T/home/.config/bkt/config.yml"
run STUB_BKT_EXIT=1 STUB_BKT_ERR="$e" -- pr list
unhinted 'own config' "$e"
reset
run STUB_BKT_EXIT=1 STUB_BKT_ERR="$e" -- pr list
unhinted 'no credential' "$e"

# 21. The next cases act between bkt's last error and the hint, when the wrapper runs rm: the stub
#     runs $STUB_RM there.
#     A caller that closed stderr by then still gets bkt's exit status.
oauth
cat >"$T/bin/rm" <<'STUB'
#!/bin/sh
eval "$STUB_RM"
exec /usr/bin/rm "$@"
STUB
chmod +x "$T/bin/rm"
# shellcheck disable=SC2016 # expanded by the stub
await='for _ in $(seq 50); do [ -e "$STUB_DIR/go" ] && break; sleep 0.1; done'
/usr/bin/rm -f "$T/go"
# shellcheck disable=SC2016 # expanded by the inner shell
env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" AF_BKT_REAL="$T/bin/bkt-real" \
  STUB_BKT_EXIT=7 STUB_BKT_ERR="$e" STUB_RM="$await" bash -c '
    bash "$1" pr list 2> >(read -r _; exec <&-; : >"$STUB_DIR/go")
    echo $? >"$STUB_DIR/rc"' _ "$WRAPPER"
[ -e "$T/go" ] || fail "closed stderr: the reader never left (test is void)"
[ "$(cat "$T/rc")" = 7 ] || fail "closed stderr: exit status $(cat "$T/rc"), want 7"

# 22. A caller that holds stderr open, full and unread, does not hold up the call for long.
mkfifo "$T/err.fifo"
exec 9<>"$T/err.fifo"
# shellcheck disable=SC2016 # expanded by the stub
fill='dd if=/dev/zero of="$STUB_DIR/err.fifo" oflag=nonblock bs=1 2>/dev/null; : >"$STUB_DIR/filled"'
timeout 10 env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" AF_BKT_REAL="$T/bin/bkt-real" \
  STUB_BKT_EXIT=7 STUB_BKT_ERR="$e" STUB_RM="$fill" bash "$WRAPPER" pr list 2>"$T/err.fifo"
rc=$?
[ "$rc" = 7 ] || fail "stalled stderr: exit status $rc, want 7"
[ -e "$T/filled" ] || fail "stalled stderr: the pipe was never filled (test is void)"
read -r -t 5 line <&9
[ "$line" = "$e" ] || fail "stalled stderr: first line '$line'"
dd if="$T/err.fifo" of=/dev/null iflag=nonblock bs=64k 2>/dev/null

#     A signal ends the wrapper while the hint is stuck there, and the hint never comes. The stub
#     lets the writer wait much longer than the wrapper does.
cat >"$T/bin/timeout" <<'STUB'
#!/bin/sh
: >"$STUB_DIR/writing"
shift
exec /usr/bin/timeout 8 "$@"
STUB
chmod +x "$T/bin/timeout"
env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" AF_BKT_REAL="$T/bin/bkt-real" \
  STUB_BKT_EXIT=7 STUB_BKT_ERR="$e" STUB_RM="$fill" bash "$WRAPPER" pr list 2>"$T/err.fifo" &
wpid=$!
for _ in $(seq 50); do [ -e "$T/writing" ] && break; sleep 0.1; done
[ -e "$T/writing" ] || fail "signal while writing: no hint was begun (test is void)"
sleep 0.3
start=$SECONDS
kill -TERM "$wpid"
wait "$wpid"
rc=$?
[ "$rc" = 7 ] || fail "signal while writing: exit status $rc, want 7"
[ $((SECONDS - start)) -lt 5 ] || fail "signal while writing: the wrapper waited for the writer"
dd if="$T/err.fifo" of="$T/drained" iflag=nonblock bs=64k 2>/dev/null
if grep -aq agent-fleet "$T/drained"; then fail "signal while writing: the hint was printed"; fi
grep -aqF "$e" "$T/drained" || fail "signal while writing: bkt's error is missing"
/usr/bin/rm -f "$T/bin/timeout"
exec 9>&-

# 23. A signal that arrives then suppresses the hint.
/usr/bin/rm -f "$T/go" "$T/rm.in"
env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" AF_BKT_REAL="$T/bin/bkt-real" \
  STUB_BKT_EXIT=7 STUB_BKT_ERR="$e" STUB_RM=": >\"\$STUB_DIR/rm.in\"; $await" \
  bash "$WRAPPER" pr list >/dev/null 2>"$T/err" &
wpid=$!
for _ in $(seq 50); do [ -e "$T/rm.in" ] && break; sleep 0.1; done
[ -e "$T/rm.in" ] || fail "late signal: the cleanup never ran (test is void)"
kill -TERM "$wpid"
: >"$T/go"
wait "$wpid"
rc=$?
[ "$rc" = 7 ] || fail "late signal: exit status $rc, want 7"
unhinted 'late signal' "$e"
/usr/bin/rm -f "$T/bin/rm"

# 24. An inherited errexit changes neither the exit status nor the cleanup.
oauth
mkdir "$T/tmp"
run TMPDIR="$T/tmp" SHELLOPTS=errexit STUB_BKT_ERR="$e" -- pr list
[ "$rc" = 0 ] || fail "errexit: exit status $rc, want 0"
unhinted 'errexit success' "$e"
run TMPDIR="$T/tmp" SHELLOPTS=errexit STUB_BKT_EXIT=7 STUB_BKT_ERR="$e" -- pr list
[ "$rc" = 7 ] || fail "errexit: exit status $rc, want 7"
hinted 'errexit failure' 503 "$e"
[ -z "$(ls -A "$T/tmp")" ] || fail "errexit: temporary directory left behind"

# 25. A complete stderr line reaches the caller while bkt is still waiting to finish.
oauth
printf '  progress\\step \000 \n' >"$T/progress.expected"
e='Error: 503 Service Unavailable'
timeout 15 env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" \
  AF_BKT_REAL="$T/bin/bkt-real" STUB_BKT_PROGRESS=1 STUB_BKT_EXIT=7 STUB_BKT_ERR="$e" \
  bash "$WRAPPER" pr list >"$T/out" 2>"$T/err" &
wpid=$!
for _ in $(seq 50); do
  cmp -s "$T/progress.expected" "$T/err" && break
  sleep 0.1
done
cmp -s "$T/progress.expected" "$T/err" || fail "streaming: progress was delayed or changed before bkt finished"
: >"$T/proceed"
wait "$wpid"
rc=$?
[ "$rc" = 7 ] || fail "streaming: exit status $rc, want 7"
printf '%s\n' "$e" "agent-fleet: Bitbucket answered 503 ($watch_hint)" >>"$T/progress.expected"
cmp -s "$T/progress.expected" "$T/err" || fail "streaming: final stderr differs from expected"

if [ "$fails" != 0 ]; then
  echo "bkt-auth-wrapper-test: $fails failure(s)" >&2
  exit 1
fi
echo "bkt-auth-wrapper-test: ok"
