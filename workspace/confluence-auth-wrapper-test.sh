#!/usr/bin/env bash
# Behaviour of workspace/confluence-auth-wrapper.sh against a stub `workspace-agent`
# (confluence-cred) and a stub confluence that records what it was started with.
#
#   workspace/confluence-auth-wrapper-test.sh
#
# Tokens below are fake. What matters: which environment the real CLI receives, that the token
# never shows up in argv, in a file or in the wrapper's own output, that a user's own setup is
# never overridden, and that every helper failure degrades to "confluence without injected auth".
set -u

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WRAPPER="${AF_CONFLUENCE_WRAPPER:-$HERE/confluence-auth-wrapper.sh}"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
mkdir "$T/bin" "$T/home"

cat >"$T/bin/workspace-agent" <<'STUB'
#!/bin/sh
set +x
echo "$*" >>"$STUB_DIR/agent.calls"
[ "$1" = confluence-cred ] || exit 2
# A helper must never see the token in its environment (it is exported only for the final exec).
[ -z "${CONFLUENCE_API_TOKEN-}" ] || echo leaked >"$STUB_DIR/agent.leak"
[ ! -f "$STUB_DIR/agent.why" ] || { cat "$STUB_DIR/agent.why" >&2; exit 0; }
[ -f "$STUB_DIR/agent.out" ] || exit 1
cat "$STUB_DIR/agent.out"
[ ! -f "$STUB_DIR/agent.stale" ] || cat "$STUB_DIR/agent.stale" >&2
STUB
# The "real" CLI: one line per interesting env var plus its argv, one element per line.
cat >"$T/bin/confluence-real" <<'STUB'
#!/bin/sh
set +x
{
  for v in DOMAIN API_PATH AUTH_TYPE API_TOKEN EMAIL SITE_URL PROTOCOL FORCE_CLOUD CLI_ANALYTICS ALLOW_INSECURE_HTTP READ_ONLY; do
    eval "val=\${CONFLUENCE_$v-<unset>}"
    echo "$v=$val"
  done
  for a in "$@"; do echo "ARG=$a"; done
} >"$STUB_DIR/cf.seen"
# The body the CLI would read from --file, as the CLI reads it (by path).
prev=""
for a in "$@"; do
  case "$prev" in -f | --file) cat -- "$a" >"$STUB_DIR/cf.body" 2>/dev/null ;; esac
  case "$a" in --file=*) cat -- "${a#--file=}" >"$STUB_DIR/cf.body" 2>/dev/null ;; esac
  prev="$a"
done
echo x >>"$STUB_DIR/cf.count"
if [ -n "${STUB_CF_HANG-}" ]; then
  echo $$ >"$STUB_DIR/cf.pid"
  exec sleep 30
fi
n=$(wc -l <"$STUB_DIR/cf.count")
if [ "$n" -le "${STUB_CF_FAILS:-0}" ]; then
  echo PARTIAL
  echo "${STUB_CF_ERR:-Error: read ECONNRESET}" >&2
  exit 1
fi
echo GOOD
exit "${STUB_CF_EXIT:-0}"
STUB
chmod +x "$T/bin/"*

fails=0
fail() { echo "FAIL: $*" >&2; fails=$((fails + 1)); }

# run <env assignments…> -- <confluence args…>: a clean slate, then the wrapper.
run() {
  local envs=()
  while [ "$1" != -- ]; do envs+=("$1"); shift; done
  shift
  rm -f "$T/cf.seen" "$T/agent.calls" "$T/agent.leak" "$T/cf.count" "$T/cf.body"
  env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" AF_CONFLUENCE_REAL="$T/bin/confluence-real" AF_CONFLUENCE_RETRY_WAIT=0 \
    "${envs[@]}" bash "$WRAPPER" "$@" >"$T/out" 2>"$T/err" </dev/null
  rc=$?
}
seen() { sed -n "s/^$1=//p" "$T/cf.seen"; }
expect() { # expect <label> <var> <want>
  local got
  got="$(seen "$2")"
  [ "$got" = "$3" ] || fail "$1: $2 = '$got', want '$3'"
}
no_leak() { # no_leak <label> <secret>: not in argv, not in the wrapper's own output, not in a file
  if grep -q "^ARG=.*$2" "$T/cf.seen" 2>/dev/null; then fail "$1: secret in argv"; fi
  if grep -q "$2" "$T/out" "$T/err" 2>/dev/null; then fail "$1: secret in wrapper output"; fi
  if grep -rq "$2" "$T/home" 2>/dev/null; then fail "$1: secret written under HOME"; fi
}
reset() { rm -f "$T/agent.out" "$T/agent.why" "$T/agent.stale"; rm -rf "$T/home/.config" "$T/home/.confluence-cli" "$T/cfg"; }
oauth_answer() {
  printf 'site=https://acme.atlassian.net\ndomain=api.atlassian.com\napipath=/ex/confluence/cid-1/wiki/rest/api\nauth=bearer\ntoken=fake-oauth-tok\n' >"$T/agent.out"
}
untouched() { # untouched <label>: the CLI ran with none of our variables and the helper was not asked
  expect "$1" API_TOKEN '<unset>'
  expect "$1" DOMAIN '<unset>'
  [ ! -f "$T/agent.calls" ] || fail "$1: the Agent was consulted"
}

# 1. OAuth connection → bearer on the api.atlassian.com route, no email, links on the site.
reset; oauth_answer
run -- search 12345 --format "two words"
expect oauth DOMAIN api.atlassian.com
expect oauth API_PATH /ex/confluence/cid-1/wiki/rest/api
expect oauth AUTH_TYPE bearer
expect oauth API_TOKEN fake-oauth-tok
expect oauth EMAIL '<unset>'
expect oauth SITE_URL https://acme.atlassian.net
expect oauth PROTOCOL https
expect oauth FORCE_CLOUD true
expect oauth CLI_ANALYTICS false
[ "$(grep -c '^ARG=' "$T/cf.seen")" = 4 ] || fail "oauth: argv not passed through intact"
grep -q '^ARG=two words$' "$T/cf.seen" || fail "oauth: argument with a space was split"
[ ! -f "$T/agent.leak" ] || fail "oauth: token visible to the helper"
no_leak oauth fake-oauth-tok

# 2. API-token connection → basic with the email, against the site's own host.
reset
printf 'site=https://acme.atlassian.net\ndomain=acme.atlassian.net\napipath=/wiki/rest/api\nauth=basic\nlogin=me@example.com\ntoken=fake-api-tok\n' >"$T/agent.out"
run -- search "q"
expect api DOMAIN acme.atlassian.net
expect api API_PATH /wiki/rest/api
expect api AUTH_TYPE basic
expect api EMAIL me@example.com
expect api API_TOKEN fake-api-tok
no_leak api fake-api-tok

# 3. Inherited insecure-http / site / email settings cannot weaken or leak into the injected run.
reset; oauth_answer
run CONFLUENCE_ALLOW_INSECURE_HTTP=true -- search 1
expect http ALLOW_INSECURE_HTTP '<unset>'
expect http PROTOCOL https

# 4. The helper fails / answers nothing → the CLI still runs, nothing injected, exit status kept,
#    and the hint names the real next step.
reset
run STUB_CF_EXIT=7 -- search 1
[ "$rc" = 7 ] || fail "helper failure: exit status $rc, want 7 from the CLI"
expect nohelper API_TOKEN '<unset>'
expect nohelper DOMAIN '<unset>'
grep -q "Connect Jira" "$T/err" || fail "nohelper: no hint on stderr"

# 5. A partial answer (no token) injects nothing.
reset
printf 'domain=api.atlassian.com\napipath=/x\nauth=bearer\n' >"$T/agent.out"
run -- search 1
expect partial API_TOKEN '<unset>'
expect partial DOMAIN '<unset>'

# 6. unusable= (expired and not renewable, or no Confluence scopes): the CLI is NOT run, one line
#    on stderr says what to do, exit 1, and a reason that embeds a lookalike secret is not echoed raw.
reset
printf 'unusable=this Atlassian authorization has no Confluence scopes\n' >"$T/agent.why"
run -- search 1
[ "$rc" = 1 ] || fail "unusable: exit status $rc, want 1"
[ ! -f "$T/cf.seen" ] || fail "unusable: the CLI was run"
grep -q "has no Confluence scopes" "$T/err" || fail "unusable: reason not shown"
grep -q "Reconnect Jira" "$T/err" || fail "unusable: next step not shown"
[ "$(wc -l <"$T/err")" = 1 ] || fail "unusable: want exactly one line"

# 7. User's own setup is never overridden, and the Agent is not even asked.
for v in CONFLUENCE_DOMAIN CONFLUENCE_HOST CONFLUENCE_API_TOKEN CONFLUENCE_PASSWORD CONFLUENCE_EMAIL \
  CONFLUENCE_USERNAME CONFLUENCE_AUTH_TYPE CONFLUENCE_API_PATH CONFLUENCE_COOKIE CONFLUENCE_PROFILE \
  CONFLUENCE_TLS_CLIENT_CERT CONFLUENCE_TLS_CLIENT_KEY; do
  reset; oauth_answer
  run "$v=mine" -- search 1
  [ -f "$T/cf.seen" ] || fail "own $v: the CLI did not run"
  expect "own $v" API_TOKEN "$([ "$v" = CONFLUENCE_API_TOKEN ] && echo mine || echo '<unset>')"
  [ ! -f "$T/agent.calls" ] || fail "own $v: the Agent was consulted"
done
reset; oauth_answer
run CONFLUENCE_API_TOKEN=mine CONFLUENCE_DOMAIN=wiki.example.test -- search 1
expect own-env DOMAIN wiki.example.test
expect own-env API_TOKEN mine
expect own-env AUTH_TYPE '<unset>'

# 8. --profile (either spelling) is the user's own setup.
reset; oauth_answer
run -- --profile work search 1
untouched profile-flag
reset; oauth_answer
run -- search 1 --profile=work
untouched profile-eq

# 9. A config.json in any directory the CLI may use wins over injection.
reset; oauth_answer
mkdir -p "$T/home/.config/confluence-cli"; : >"$T/home/.config/confluence-cli/config.json"
run -- search 1
untouched xdg-config
reset; oauth_answer
mkdir -p "$T/home/.confluence-cli"; : >"$T/home/.confluence-cli/config.json"
run -- search 1
untouched legacy-config
reset; oauth_answer
mkdir -p "$T/cfg"; : >"$T/cfg/config.json"
run CONFLUENCE_CONFIG_DIR="$T/cfg" -- search 1
untouched config-dir
reset; oauth_answer
mkdir -p "$T/xdg/confluence-cli"; : >"$T/xdg/confluence-cli/config.json"
run XDG_CONFIG_HOME="$T/xdg" -- search 1
untouched xdg-home
rm -rf "$T/xdg"
# …but an empty config directory does not (the CLI's analytics file creates it by merely running),
# and with CONFLUENCE_CONFIG_DIR set the default places are not looked at.
reset; oauth_answer
mkdir -p "$T/home/.config/confluence-cli"; : >"$T/home/.config/confluence-cli/stats.json"
run -- search 1
expect empty-dir API_TOKEN fake-oauth-tok
reset; oauth_answer
mkdir -p "$T/home/.config/confluence-cli" "$T/cfg"; : >"$T/home/.config/confluence-cli/config.json"
run CONFLUENCE_CONFIG_DIR="$T/cfg" -- search 1
expect config-dir-only API_TOKEN fake-oauth-tok

# 10. Subcommands and flags that need no credential skip the Agent (the Toolchains probe).
for a in "--version" "-V" "--help" "init" "profile list" "stats" "help" "completion" ""; do
  reset; oauth_answer
  # shellcheck disable=SC2086
  run -- $a
  untouched "no-cred [$a]"
  [ -f "$T/cf.seen" ] || fail "no-cred [$a]: the CLI did not run"
done

# 11. An inherited xtrace / allexport must not echo or export the token.
reset; oauth_answer
run SHELLOPTS=xtrace -- search 1
expect xtrace API_TOKEN fake-oauth-tok
no_leak xtrace fake-oauth-tok
reset; oauth_answer
run SHELLOPTS=allexport -- search 1
[ ! -f "$T/agent.leak" ] || fail "allexport: token visible to the helper"

# 12. A token that arrives under a name the CLI reads (a stale export from the caller) is replaced
#     only when we inject, and a lookalike field in the reason cannot become the credential.
reset
printf 'unusable=x\ntoken=sneaky\n' >"$T/agent.why"
run -- search 1
[ ! -f "$T/cf.seen" ] || fail "reason with a token= line: the CLI ran"

# 13. The Agent hanging is bounded when no terminal is attached (30 s in production; shortened by
#     replacing `timeout` with a stub that records the bound).
reset; oauth_answer
cat >"$T/bin/timeout" <<'STUB'
#!/bin/sh
echo "$*" >>"$STUB_DIR/timeout.args"
shift 3
exec "$@"
STUB
chmod +x "$T/bin/timeout"
rm -f "$T/timeout.args"
run -- search 1
grep -q '^-k 5 30 workspace-agent confluence-cred' "$T/timeout.args" 2>/dev/null || fail "helper call was not bounded"
expect bounded API_TOKEN fake-oauth-tok
rm -f "$T/bin/timeout"

# 14. `api --jq` would hand the token to the jq child: refused on an injected run (CLI not started),
#     with a positive control that the same call without --jq, and --jq on the user's own setup, run.
reset; oauth_answer
run -- api content --jq .
[ "$rc" = 2 ] || fail "jq: exit status $rc, want 2"
[ ! -f "$T/cf.seen" ] || fail "jq: the CLI was run with the token in reach of a child"
grep -q "Pipe instead" "$T/err" || fail "jq: no pointer to a pipe"
run -- api content --jq=.
[ ! -f "$T/cf.seen" ] || fail "jq=: the CLI was run"
run -- api content
[ -f "$T/cf.seen" ] || fail "jq control: api without --jq did not run"
expect jq-control API_TOKEN fake-oauth-tok
run CONFLUENCE_API_TOKEN=mine -- api content --jq .
[ -f "$T/cf.seen" ] || fail "jq own setup: the CLI did not run"
run -- search 1 --jq .
[ -f "$T/cf.seen" ] || fail "jq on another subcommand: the CLI did not run"

# 15. The page commands go to the real CLI with the injected connection, argv untouched: the CLI
# itself switches to the v2 API where v1 answers 410.
for sub in read info create create-child update edit move space-lookup children; do
  reset; oauth_answer
  run -- "$sub" 12345 -c "日本語 **太字**" --format markdown
  [ "$rc" = 0 ] || fail "page $sub: exit status $rc, want 0"
  expect "page $sub" API_TOKEN fake-oauth-tok
  [ "$(sed -n 's/^ARG=//p' "$T/cf.seen" | head -1)" = "$sub" ] || fail "page $sub: argv not passed on"
  grep -qxF 'ARG=日本語 **太字**' "$T/cf.seen" || fail "page $sub: argument altered"
  [ ! -s "$T/err" ] || fail "page $sub: unexpected stderr: $(cat "$T/err")"
done

# 16. An outdated grant: one hint line before a v2 page command, none before search; the CLI runs
# either way, with the token, and the hint never carries it.
reset; oauth_answer
echo "outdated=this Atlassian authorization predates the scopes; reconnect Jira" >"$T/agent.stale"
run -- info 1
[ -f "$T/cf.seen" ] || fail "outdated info: the CLI did not run"
expect "outdated info" API_TOKEN fake-oauth-tok
[ "$(grep -c 'reconnect Jira' "$T/err")" = 1 ] || fail "outdated info: want one hint line, got: $(cat "$T/err")"
grep -q '^confluence: this Atlassian authorization' "$T/err" || fail "outdated info: hint not prefixed"
no_leak "outdated info" fake-oauth-tok
run -- search x
[ -f "$T/cf.seen" ] || fail "outdated search: the CLI did not run"
grep -q 'reconnect Jira' "$T/err" && fail "outdated search: hint printed for a v1 command"

# 17. A user's own setup is never given the hint (the helper is not asked at all).
reset; oauth_answer
echo "outdated=reconnect Jira" >"$T/agent.stale"
run CONFLUENCE_API_TOKEN=mine -- read 1
[ -f "$T/cf.seen" ] || fail "own setup: the CLI did not run"
grep -q 'reconnect Jira' "$T/err" && fail "own setup: hint printed"
expect "own setup" API_TOKEN mine

# 18. Read-only commands are re-run after a transport failure (up to twice); only the last attempt
# is shown. Writes, answered errors and unknown words run once.
attempts() { [ -f "$T/cf.count" ] && wc -l <"$T/cf.count" || echo 0; }
for cmdline in "search q" "spaces" "find T" "children 1" "comments 1" "attachments 1" "versions 1" "property-list 1"; do
  reset; oauth_answer
  # shellcheck disable=SC2086
  run STUB_CF_FAILS=2 -- $cmdline
  [ "$rc" = 0 ] && [ "$(attempts)" = 3 ] || fail "retry [$cmdline]: rc=$rc attempts=$(attempts), want 0 and 3"
  [ "$(cat "$T/out")" = GOOD ] || fail "retry [$cmdline]: output '$(cat "$T/out")'"
  [ ! -s "$T/err" ] || fail "retry [$cmdline]: a failed attempt's stderr reached the caller: $(cat "$T/err")"
  expect "retry [$cmdline]" API_TOKEN fake-oauth-tok
  no_leak "retry [$cmdline]" fake-oauth-tok
done
reset; oauth_answer
run STUB_CF_FAILS=9 -- search q
[ "$rc" = 1 ] && [ "$(attempts)" = 3 ] || fail "give up: rc=$rc attempts=$(attempts), want 1 and 3"
grep -q "giving up after 3 attempts" "$T/err" && grep -q ECONNRESET "$T/err" || fail "give up: no explanation / last error"
for cmdline in "delete 1" "comment 1 -m x" "attachment-upload 1 -f x" "attachment-delete 1 2" \
  "attachments 1 -d" "attachments 1 --download" "attachments 1 -ld" "attachments 1 -dl2" "attachments 1 -dp*.txt" "attachments 1 -l2d" "attachments 1 --dest=/tmp" "comment-delete 1" "move 1 2" "api x" "bogus-word"; do
  reset; oauth_answer
  # shellcheck disable=SC2086
  run STUB_CF_FAILS=9 -- $cmdline
  [ "$rc" = 1 ] && [ "$(attempts)" = 1 ] || fail "no retry [$cmdline]: rc=$rc attempts=$(attempts), want 1 and 1"
  grep -q ECONNRESET "$T/err" || fail "no retry [$cmdline]: stderr lost"
done
for msg in "Error: Request failed with status code 404" "Error: Request failed with status code 503"; do
  reset; oauth_answer
  run STUB_CF_FAILS=9 "STUB_CF_ERR=$msg" -- search q
  [ "$(attempts)" = 1 ] || fail "answered error [$msg]: attempts=$(attempts), want 1"
done
reset; oauth_answer
run STUB_CF_FAILS=1 "STUB_CF_ERR=Error: timeout of 10000ms exceeded" -- search q
[ "$(attempts)" = 2 ] || fail "axios timeout: attempts=$(attempts), want 2"

# 19. Only the CLI's own error message decides (never the API response after it); axios's
# "stream has been aborted" (headers sent, body cut) is a transport failure.
reset; oauth_answer
run STUB_CF_FAILS=1 "STUB_CF_ERR=Error: stream has been aborted" -- search q
[ "$(attempts)" = 2 ] || fail "stream aborted: attempts=$(attempts), want 2"
reset; oauth_answer
run STUB_CF_FAILS=9 "STUB_CF_ERR=$(printf 'Error: Request failed with status code 400\nAPI response: invalid query ECONNRESET')" -- search q
[ "$(attempts)" = 1 ] || fail "answered 400 mentioning ECONNRESET: attempts=$(attempts), want 1"
reset; oauth_answer
run STUB_CF_FAILS=9 "STUB_CF_ERR=$(printf '{\n  "error": "Request failed with status code 400",\n  "code": "ERR_BAD_REQUEST",\n  "status": 400,\n  "details": "ECONNRESET"\n}')" -- --json search q
[ "$(attempts)" = 1 ] || fail "json 400 mentioning ECONNRESET: attempts=$(attempts), want 1"
reset; oauth_answer
run STUB_CF_FAILS=1 "STUB_CF_ERR=$(printf '{\n  "error": "read ECONNRESET",\n  "code": "ECONNRESET",\n  "status": null,\n  "details": null\n}')" -- --json search q
[ "$(attempts)" = 2 ] || fail "json transport failure: attempts=$(attempts), want 2"

# 20. The token reaches the CLI alone: mktemp, sleep, grep, sed, cat, rm and the watchdog must not
# inherit it (the stubs only record that the variable existed, never its value).
mkdir -p "$T/hbin"
for h in mktemp sleep grep sed cat rm head kill; do
  cat >"$T/hbin/$h" <<STUB
#!/bin/sh
[ -z "\${CONFLUENCE_API_TOKEN+x}" ] || echo $h >>"\$STUB_DIR/helper.leak"
exec /usr/bin/$h "\$@"
STUB
  chmod +x "$T/hbin/$h"
done
reset; oauth_answer; rm -f "$T/helper.leak"
run "PATH=$T/hbin:$T/bin:/usr/bin:/bin" AF_CONFLUENCE_RETRY_WAIT=5 AF_CONFLUENCE_TIMEOUT=20 STUB_CF_FAILS=1 -- search q
[ "$(attempts)" = 2 ] || fail "helper leak run: attempts=$(attempts)"
expect helper-leak API_TOKEN fake-oauth-tok
[ ! -f "$T/helper.leak" ] || fail "token inherited by: $(sort -u "$T/helper.leak" | tr '\n' ' ')"
rm -f "$T/helper.leak"
run "PATH=$T/hbin:$T/bin:/usr/bin:/bin" -- create T S -c x
[ ! -f "$T/helper.leak" ] || fail "token inherited on the single-run path by: $(sort -u "$T/helper.leak" | tr '\n' ' ')"

# 21. A hung attempt is cut at AF_CONFLUENCE_TIMEOUT, counted as a transport failure, and the
# wrapper gives up after three.
reset; oauth_answer
run AF_CONFLUENCE_TIMEOUT=1 STUB_CF_HANG=1 -- search q
[ "$rc" = 124 ] && [ "$(attempts)" = 3 ] || fail "hang: rc=$rc attempts=$(attempts), want 124 and 3"
grep -q "no answer within 1 s" "$T/err" && grep -q "giving up after 3" "$T/err" || fail "hang: messages: $(cat "$T/err")"
pid="$(cat "$T/cf.pid" 2>/dev/null)"
[ -z "$pid" ] || ! kill -0 "$pid" 2>/dev/null || fail "hang: the CLI was left running"

# 22. A signal ends the wrapper (130) and takes the attempt with it; nothing is left in TMPDIR.
reset; oauth_answer; mkdir -p "$T/tmp2"; rm -f "$T/cf.pid" "$T/cf.count"
env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" AF_CONFLUENCE_REAL="$T/bin/confluence-real" \
  AF_CONFLUENCE_RETRY_WAIT=0 STUB_CF_HANG=1 TMPDIR="$T/tmp2" bash "$WRAPPER" search q >"$T/out" 2>"$T/err" </dev/null &
wpid=$!
for _ in $(seq 1 50); do [ -s "$T/cf.pid" ] && break; sleep 0.1; done
kill -TERM "$wpid"
wait "$wpid"; rc=$?
[ "$rc" = 130 ] || fail "signal: exit status $rc, want 130"
pid="$(cat "$T/cf.pid" 2>/dev/null)"
[ -z "$pid" ] || ! kill -0 "$pid" 2>/dev/null || fail "signal: the CLI was left running"
[ "$(attempts)" = 1 ] || fail "signal: attempts=$(attempts), want 1"
[ -z "$(ls -A "$T/tmp2")" ] || fail "signal: left files behind: $(ls -A "$T/tmp2")"

# 23. A coloured error label (FORCE_COLOR makes chalk colour even off a terminal) is still read;
# the last attempt's stderr is replayed as the CLI wrote it.
esc="$(printf '\033')"
reset; oauth_answer
run STUB_CF_FAILS=9 "STUB_CF_ERR=${esc}[31mError:${esc}[39m read ECONNRESET" -- search q
[ "$(attempts)" = 3 ] || fail "coloured ECONNRESET: attempts=$(attempts), want 3"
grep -q "${esc}\[31mError:${esc}\[39m read ECONNRESET" "$T/err" || fail "coloured ECONNRESET: stderr not replayed verbatim"
reset; oauth_answer
run STUB_CF_FAILS=9 "STUB_CF_ERR=$(printf '%s[31mError:%s[39m Request failed with status code 400\nAPI response: invalid ECONNRESET' "$esc" "$esc")" -- search q
[ "$(attempts)" = 1 ] || fail "coloured 400 with ECONNRESET body: attempts=$(attempts), want 1"

# 24. A page write is sent once: a transport failure or a timeout is not re-run, and the output says
# the page may or may not have been written. A write that succeeds gets no such line.
for cmdline in "create T SP -c x" "create-child T 1 -c x" "update 1 -c x" "move 1 2"; do
  reset; oauth_answer
  run STUB_CF_FAILS=9 -- $cmdline
  [ "$(attempts)" = 1 ] || fail "write '$cmdline' ECONNRESET: attempts=$(attempts), want 1"
  [ "$rc" = 1 ] || fail "write '$cmdline' ECONNRESET: exit status $rc, want 1"
  grep -q "may or may not have been written" "$T/err" || fail "write '$cmdline': no may-or-may-not line"
  grep -q "ECONNRESET" "$T/err" || fail "write '$cmdline': the CLI's error was not replayed"
  no_leak "write '$cmdline'" fake-oauth-tok
done
reset; oauth_answer
run AF_CONFLUENCE_TIMEOUT=1 STUB_CF_HANG=1 -- update 1 -c x
[ "$(attempts)" = 1 ] || fail "write timeout: attempts=$(attempts), want 1"
[ "$rc" = 124 ] || fail "write timeout: exit status $rc, want 124"
grep -q "may or may not have been written" "$T/err" || fail "write timeout: no may-or-may-not line"
reset; oauth_answer
run -- update 1 -c x
[ "$rc" = 0 ] && grep -q GOOD "$T/out" || fail "write success: rc=$rc out=$(cat "$T/out")"
grep -q "may or may not" "$T/err" && fail "write success: may-or-may-not line printed"
reset; oauth_answer
run STUB_CF_FAILS=9 "STUB_CF_ERR=$(printf 'Error: Request failed with status code 409\nAPI response: version conflict ECONNRESET')" -- update 1 -c x
grep -q "may or may not" "$T/err" && fail "write answered 409: may-or-may-not line printed"

# 25. A --file body that is not UTF-8 is refused before anything runs or is fetched; UTF-8 passes.
printf '\202\240\n' >"$T/sjis.md"
printf '日本語 **太字**\n' >"$T/ok.md"
for form in "-f $T/sjis.md" "--file $T/sjis.md" "--file=$T/sjis.md" "-f$T/sjis.md"; do
  for subcmd in "create T SP" "create-child T 1" "update 1"; do
    reset; oauth_answer
    run -- $subcmd $form
    [ "$rc" = 1 ] || fail "non-UTF-8 '$subcmd $form': exit status $rc, want 1"
    [ ! -f "$T/cf.seen" ] || fail "non-UTF-8 '$subcmd $form': the CLI ran"
    grep -q "not valid UTF-8" "$T/err" || fail "non-UTF-8 '$subcmd $form': no reason given"
  done
done
reset; oauth_answer
run -- update 1 --file "$T/ok.md" --format markdown
[ "$rc" = 0 ] && [ -f "$T/cf.seen" ] || fail "UTF-8 file: rc=$rc, CLI ran: $([ -f "$T/cf.seen" ] && echo yes || echo no)"
reset; oauth_answer
run -- search -f "$T/sjis.md"
[ -f "$T/cf.seen" ] || fail "non-UTF-8 check applied to search"
# glibc's UTF-8 -> UTF-8 lets these through; Node would write U+FFFD for each.
for bad in '\364\220\200\200' '\370\210\200\200\200' '\355\240\200' '\300\257'; do
  printf "$bad\\n" >"$T/bad.md"
  reset; oauth_answer
  run -- update 1 --file "$T/bad.md"
  [ "$rc" = 1 ] && [ ! -f "$T/cf.seen" ] || fail "invalid UTF-8 $bad: rc=$rc, CLI ran: $([ -f "$T/cf.seen" ] && echo yes || echo no)"
done

# 26. --file /dev/stdin (a pipe) reaches the CLI intact: the wrapper reads it once into a private
# copy, checks it and passes the copy's path, which is removed afterwards. A non-UTF-8 pipe is
# refused like a file.
for mode in unattended attached; do
  reset; oauth_answer
  rm -f "$T/cf.seen" "$T/cf.body"; mkdir -p "$T/tmp3"; rm -rf "$T/tmp3/"*
  if [ "$mode" = unattended ]; then
    printf '日本語の本文\n' | env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" TMPDIR="$T/tmp3" \
      AF_CONFLUENCE_REAL="$T/bin/confluence-real" bash "$WRAPPER" update 1 --file /dev/stdin --format markdown >"$T/out" 2>"$T/err"
    rc=$?
  else
    # Only stdout is a terminal here: still "attached", so no watchdog and stdin stays the pipe.
    printf '日本語の本文\n' | env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" TMPDIR="$T/tmp3" \
      AF_CONFLUENCE_REAL="$T/bin/confluence-real" script -qec "bash '$WRAPPER' update 1 --file /dev/stdin --format markdown" /dev/null >"$T/out" 2>"$T/err"
    rc=$?
  fi
  [ "$rc" = 0 ] || fail "stdin body ($mode): exit status $rc: $(cat "$T/err" "$T/out")"
  [ "$(cat "$T/cf.body" 2>/dev/null)" = "日本語の本文" ] || fail "stdin body ($mode): the CLI read '$(cat "$T/cf.body" 2>/dev/null)'"
  grep -q '^ARG=/dev/stdin$' "$T/cf.seen" && fail "stdin body ($mode): /dev/stdin passed on"
  [ -z "$(ls -A "$T/tmp3")" ] || fail "stdin body ($mode): left files behind: $(ls -A "$T/tmp3")"
done
reset; oauth_answer; rm -f "$T/cf.seen"
printf '\202\240\n' | env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" \
  AF_CONFLUENCE_REAL="$T/bin/confluence-real" bash "$WRAPPER" update 1 --file /dev/stdin >"$T/out" 2>"$T/err"
rc=$?
[ "$rc" = 1 ] && [ ! -f "$T/cf.seen" ] || fail "non-UTF-8 stdin: rc=$rc, CLI ran: $([ -f "$T/cf.seen" ] && echo yes || echo no)"

# 27. With a terminal attached a write is not bounded, but a transport failure still gets the
# unknown-outcome line (stderr is shown as it comes and kept); a success does not.
reset; oauth_answer
env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" STUB_CF_FAILS=9 STUB_CF_ERR="Error: socket hang up" \
  AF_CONFLUENCE_REAL="$T/bin/confluence-real" script -qec "bash '$WRAPPER' create T SP -c x" /dev/null >"$T/out" 2>&1
grep -q "socket hang up" "$T/out" || fail "tty write failure: CLI error not shown: $(cat "$T/out")"
grep -q "may or may not have been written" "$T/out" || fail "tty write failure: no may-or-may-not line"
grep -q "fake-oauth-tok" "$T/out" && fail "tty write failure: token in output"
reset; oauth_answer; rm -f "$T/cf.count"
env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" \
  AF_CONFLUENCE_REAL="$T/bin/confluence-real" script -qec "bash '$WRAPPER' create T SP -c x" /dev/null >"$T/out" 2>&1
grep -q GOOD "$T/out" || fail "tty write success: output not shown"
grep -q "may or may not" "$T/out" && fail "tty write success: may-or-may-not line printed"

# 28. --file is found the way the CLI's parser finds it: an option value that looks like --file is
# a value (left untouched), and of two --file only the last is read, checked and copied.
pipe_run() { # pipe_run <stdin text> <args…>: the wrapper with that stdin, no terminal
  local input="$1"
  shift
  rm -f "$T/cf.seen" "$T/cf.body"
  printf '%s' "$input" | env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" \
    AF_CONFLUENCE_REAL="$T/bin/confluence-real" bash "$WRAPPER" "$@" >"$T/out" 2>"$T/err"
  rc=$?
}
reset; oauth_answer
pipe_run '' create Title SP --content '--file=/dev/stdin'
grep -qxF 'ARG=--file=/dev/stdin' "$T/cf.seen" || fail "--content value rewritten: $(grep '^ARG=' "$T/cf.seen")"
pipe_run '' update 1 -c '-f/dev/stdin'
grep -qxF 'ARG=-f/dev/stdin' "$T/cf.seen" || fail "-c value rewritten: $(grep '^ARG=' "$T/cf.seen")"
pipe_run '' update 1 --title --file
grep -qxF 'ARG=--file' "$T/cf.seen" || fail "--title value taken as --file"
pipe_run $'日本語の本文\n' update 1 --file /dev/stdin --file /dev/stdin
[ "$rc" = 0 ] && [ "$(cat "$T/cf.body" 2>/dev/null)" = "日本語の本文" ] || fail "two --file /dev/stdin: rc=$rc, the CLI read '$(cat "$T/cf.body" 2>/dev/null)'"
pipe_run '' update 1 --file "$T/sjis.md" --file "$T/ok.md"
[ "$rc" = 0 ] && [ -f "$T/cf.seen" ] || fail "an overridden non-UTF-8 --file was checked: rc=$rc $(cat "$T/err")"
pipe_run '' update 1 --file "$T/ok.md" --file "$T/sjis.md"
[ "$rc" = 1 ] && [ ! -f "$T/cf.seen" ] || fail "the last --file (non-UTF-8) was not checked: rc=$rc"

# A body file whose name starts with "-" is still checked (iconv must not take it for an option).
mkdir -p "$T/dashdir"
printf '\202\240\n' >"$T/dashdir/-c"
printf 'ok\n' >"$T/dashdir/-ok"
for form in "--file=-c" "-f-c"; do
  reset; oauth_answer; rm -f "$T/cf.seen"
  (cd "$T/dashdir" && env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" \
    AF_CONFLUENCE_REAL="$T/bin/confluence-real" bash "$WRAPPER" update 1 "$form" >"$T/out" 2>"$T/err" </dev/null)
  rc=$?
  [ "$rc" = 1 ] && [ ! -f "$T/cf.seen" ] || fail "dash-named non-UTF-8 file ($form): rc=$rc, CLI ran: $([ -f "$T/cf.seen" ] && echo yes || echo no)"
done
reset; oauth_answer; rm -f "$T/cf.seen"
(cd "$T/dashdir" && env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" \
  AF_CONFLUENCE_REAL="$T/bin/confluence-real" bash "$WRAPPER" update 1 --file -ok >"$T/out" 2>"$T/err" </dev/null)
rc=$?
[ "$rc" = 0 ] && grep -qxF 'ARG=-ok' "$T/cf.seen" || fail "dash-named UTF-8 file: rc=$rc, args: $(grep '^ARG=' "$T/cf.seen" 2>/dev/null)"

# 29. A slow tee (attached write) is waited for: the unknown-outcome line still appears and nothing
# complains about a removed file.
mkdir -p "$T/slowbin"
cat >"$T/slowbin/tee" <<'STUB'
#!/bin/sh
sleep 0.4
exec /usr/bin/tee "$@"
STUB
chmod +x "$T/slowbin/tee"
reset; oauth_answer
env -i PATH="$T/slowbin:$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" STUB_CF_FAILS=9 STUB_CF_ERR="Error: socket hang up" \
  AF_CONFLUENCE_REAL="$T/bin/confluence-real" script -qec "bash '$WRAPPER' create T SP -c x" /dev/null >"$T/out" 2>&1
grep -q "may or may not have been written" "$T/out" || fail "slow tee: no may-or-may-not line: $(cat "$T/out")"
grep -q "No such file" "$T/out" && fail "slow tee: the copy was removed under tee"

# 30. A 5xx that Confluence Cloud answered gets one line naming the status watch, after the CLI's own
# error, on the runs whose stderr the wrapper holds: a read-only command off a terminal (last attempt
# only) and a page write. stdout and the exit status are the CLI's.
HINT='agent-fleet: Confluence answered 503 (if Confluence is degraded, watch source=status ref=confluence types=status.recovered waits for it)'
hints() { grep -c '^agent-fleet: Confluence answered' "$1" 2>/dev/null; }
api_answer() { # api_answer <site> <domain>: an API-token connection
  printf 'site=%s\ndomain=%s\napipath=/wiki/rest/api\nauth=basic\nlogin=me@example.com\ntoken=fake-api-tok\n' "$1" "$2" >"$T/agent.out"
}
e503="$(printf 'Error: Request failed with status code 503\nAPI response: {"message": "Service Unavailable"}')"
j503="$(printf '{\n  "error": "Request failed with status code 503",\n  "code": "API_ERROR",\n  "status": 503,\n  "details": "upstream"\n}')"
for cmdline in "search q" "read 1" "children 1" "attachments 1" "create T SP -c x" "update 1 -c x" "move 1 2"; do
  reset; oauth_answer
  # shellcheck disable=SC2086
  run STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" -- $cmdline
  [ "$rc" = 1 ] || fail "5xx hint [$cmdline]: exit status $rc, want 1"
  [ "$(tail -n 1 "$T/err")" = "$HINT" ] || fail "5xx hint [$cmdline]: last stderr line '$(tail -n 1 "$T/err")'"
  [ "$(hints "$T/err")" = 1 ] || fail "5xx hint [$cmdline]: $(hints "$T/err") hint lines"
  [ "$(head -n 2 "$T/err")" = "$e503" ] || fail "5xx hint [$cmdline]: the CLI's error was not relayed first"
  [ "$(cat "$T/out")" = PARTIAL ] || fail "5xx hint [$cmdline]: stdout '$(cat "$T/out")'"
  grep -q "may or may not" "$T/err" && fail "5xx hint [$cmdline]: unknown-outcome line on an answered error"
done
# Every 5xx, alone or with a body, and coloured.
for msg in "Error: Request failed with status code 500" "Error: Request failed with status code 502" \
  "$(printf 'Error: Request failed with status code 504\nAPI response: <html>\n<p>Gateway timeout</p>')" \
  "$(printf '%s[31mError:%s[39m Request failed with status code 503' "$esc" "$esc")"; do
  reset; oauth_answer
  run STUB_CF_FAILS=9 "STUB_CF_ERR=$msg" -- search q
  [ "$(hints "$T/err")" = 1 ] || fail "5xx form [$msg]: $(hints "$T/err") hint lines"
done
# The status is the one Confluence sent.
reset; oauth_answer
run STUB_CF_FAILS=9 "STUB_CF_ERR=Error: Request failed with status code 502" -- search q
grep -q '^agent-fleet: Confluence answered 502 (' "$T/err" || fail "5xx status: $(cat "$T/err")"
# The API-token route, against the site's own host (also with :443).
for dom in acme.atlassian.net acme.atlassian.net:443; do
  reset; api_answer https://acme.atlassian.net "$dom"
  run STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" -- search q
  [ "$(hints "$T/err")" = 1 ] || fail "5xx api token [$dom]: $(hints "$T/err") hint lines"
done
reset; api_answer https://ACME.Atlassian.NET:443/ ACME.atlassian.net
run STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" -- search q
[ "$(hints "$T/err")" = 1 ] || fail "5xx api token, upper case site: $(hints "$T/err") hint lines"
# No hint: a 4xx, success, a transport failure, a timeout, a self-hosted or look-alike site, a
# status in Confluence's text or wrapped in a command's own message, another line first.
for msg in "Error: Request failed with status code 404" "Error: Request failed with status code 429" \
  "$(printf 'Error: Request failed with status code 400\nAPI response: upstream answered 503 Service Unavailable')" \
  "$(printf 'Error: Request failed with status code 400\nError: Request failed with status code 503')" \
  "Error: Failed to export root page: Request failed with status code 503" \
  "$(printf 'Error resolving children macro: x\nError: Request failed with status code 503')" \
  "$(printf 'Warning: "--format json" is deprecated and will be removed in a future major version. Use the global "--json" flag instead.\nError: Request failed with status code 503')" \
  "$(printf 'Warning: front matter has no "properties" map; no content properties will be set.\nError: Request failed with status code 503')" \
  "$j503" \
  "$(printf 'Error: Request failed with status code 503\nsomething else')" \
  "Error: Request failed with status code 5030" "Error: Request failed with status code 503 " \
  "Error: read ECONNRESET" "{\"message\": \"Request failed with status code 503\"}" \
  "$(printf '{\n  "error": "Request failed with status code 503",\n  "code": "API_ERROR",\n  "status": 502,\n  "details": null\n}')" \
  "$(printf '{\n  "error": "Request failed with status code 503",\n  "code": "VALIDATION",\n  "status": 503,\n  "details": null\n}')" \
  "$(printf '{\n  "error": "Request failed with status code 503",\n  "code": "API_ERROR",\n  "status": 503\n}')" \
  "$(printf '{\n  "error": "Request failed with status code 503",\n  "code": "API_ERROR",\n  "status": 503,\n  "error": "x"\n}')"; do
  reset; oauth_answer
  run STUB_CF_FAILS=9 "STUB_CF_ERR=$msg" -- search q
  [ "$(hints "$T/err")" = 0 ] || fail "no 5xx hint [$msg]: hinted"
done
# --json: the CLI's stderr is one JSON object, and nothing may follow it.
reset; oauth_answer
run STUB_CF_FAILS=9 "STUB_CF_ERR=$j503" -- --json search q
[ "$rc" = 1 ] && [ "$(cat "$T/err")" = "$j503" ] || fail "--json 503: rc=$rc, stderr is not the CLI's object alone: $(cat "$T/err")"
# A proxy for https URLs (what axios and Node read) may have answered: axios replays a failed
# CONNECT's status as the server's. http_proxy alone does not apply to the https API.
for pv in https_proxy HTTPS_PROXY all_proxy ALL_PROXY; do
  reset; oauth_answer
  run "$pv=http://127.0.0.1:3128" STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" -- search q
  [ "$rc" = 1 ] && [ "$(hints "$T/err")" = 0 ] || fail "proxy $pv: rc=$rc, $(hints "$T/err") hint lines"
done
reset; oauth_answer
run http_proxy=http://127.0.0.1:3128 STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" -- search q
[ "$(hints "$T/err")" = 1 ] || fail "http_proxy only: $(hints "$T/err") hint lines"
reset; oauth_answer
run "STUB_CF_ERR=$e503" -- search q
[ "$rc" = 0 ] && [ "$(hints "$T/err")" = 0 ] || fail "success: rc=$rc, $(hints "$T/err") hint lines"
reset; oauth_answer
run STUB_CF_EXIT=0 STUB_CF_FAILS=0 -- search q
[ "$(hints "$T/err")" = 0 ] || fail "exit 0: hinted"
reset; oauth_answer
run AF_CONFLUENCE_TIMEOUT=1 STUB_CF_HANG=1 -- search q
[ "$(hints "$T/err")" = 0 ] || fail "timeout: hinted"
for pair in "https://wiki.example.com wiki.example.com" "https://acme.atlassian.net.example.com acme.atlassian.net.example.com" \
  "https://atlassian.net atlassian.net" "https://acme.atlassian.net:8443 acme.atlassian.net:8443" \
  "https://acme.atlassian.net wiki.example.com" "wiki.example.com wiki.example.com" "https://evilatlassian.net evilatlassian.net"; do
  reset
  # shellcheck disable=SC2086
  api_answer $pair
  run STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" -- search q
  [ "$(hints "$T/err")" = 0 ] || fail "self-hosted [$pair]: hinted"
  grep -q '503' "$T/err" || fail "self-hosted [$pair]: the CLI's error was lost"
done
# Only the last attempt counts: a re-run that ends in a transport failure, or in success, is not
# hinted, and a 5xx is not re-run.
reset; oauth_answer
run STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" -- search q
[ "$(attempts)" = 1 ] || fail "5xx re-run: attempts=$(attempts), want 1"
cat >"$T/bin/confluence-seq" <<'STUB'
#!/bin/sh
echo x >>"$STUB_DIR/cf.count"
n=$(wc -l <"$STUB_DIR/cf.count")
eval "msg=\${STUB_SEQ_$n-}"
[ -n "$msg" ] || { echo GOOD; exit 0; }
printf '%s\n' "$msg" >&2
exit "${STUB_SEQ_RC:-1}"
STUB
chmod +x "$T/bin/confluence-seq"
reset; oauth_answer
run AF_CONFLUENCE_REAL="$T/bin/confluence-seq" "STUB_SEQ_1=Error: read ECONNRESET" "STUB_SEQ_2=Error: read ECONNRESET" "STUB_SEQ_3=$e503" -- search q
[ "$rc" = 1 ] && [ "$(attempts)" = 3 ] && [ "$(hints "$T/err")" = 1 ] || fail "last attempt 503: rc=$rc attempts=$(attempts) hints=$(hints "$T/err")"
reset; oauth_answer
run AF_CONFLUENCE_REAL="$T/bin/confluence-seq" "STUB_SEQ_1=Error: read ECONNRESET" -- search q
[ "$rc" = 0 ] && [ "$(hints "$T/err")" = 0 ] || fail "transport then success: rc=$rc hints=$(hints "$T/err")"
reset; oauth_answer
run AF_CONFLUENCE_REAL="$T/bin/confluence-seq" "STUB_SEQ_1=$e503" STUB_SEQ_RC=0 -- search q
[ "$rc" = 0 ] && [ "$(hints "$T/err")" = 0 ] || fail "5xx text with exit 0: rc=$rc hints=$(hints "$T/err")"
# No hint where the wrapper does not hold stderr: a read-only command with a terminal, an unknown
# word, the user's own setup, no connection.
reset; oauth_answer
env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" \
  AF_CONFLUENCE_REAL="$T/bin/confluence-real" script -qec "bash '$WRAPPER' search q" /dev/null >"$T/out" 2>&1
grep -q 'status code 503' "$T/out" && [ "$(hints "$T/out")" = 0 ] || fail "tty read: $(cat "$T/out")"
reset; oauth_answer
run STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" -- delete 1
[ "$(hints "$T/err")" = 0 ] || fail "delete (not held): hinted"
reset; oauth_answer
run STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" CONFLUENCE_API_TOKEN=mine CONFLUENCE_DOMAIN=acme.atlassian.net -- search q
[ "$(hints "$T/err")" = 0 ] || fail "own setup: hinted"
reset
run STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" -- search q
[ "$(hints "$T/err")" = 0 ] || fail "no connection: hinted"
# A reader of stderr that has gone before the hint is written (SIGPIPE) does not end the wrapper:
# the exit status is still the CLI's. The awk shim holds the hint back until the reader has closed.
mkdir -p "$T/awkbin"
cat >"$T/awkbin/awk" <<'STUB'
#!/bin/sh
[ -z "${STUB_AWK_INT-}" ] || kill -INT "$(cat "$STUB_DIR/w.pid")"
[ -z "${STUB_AWK_SLEEP-}" ] || sleep "$STUB_AWK_SLEEP"
exec /usr/bin/awk "$@"
STUB
chmod +x "$T/awkbin/awk"
reset; oauth_answer; rm -f "$T/cf.count" "$T/errfifo"; mkfifo "$T/errfifo"
env -i PATH="$T/awkbin:$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" AF_CONFLUENCE_REAL="$T/bin/confluence-real" \
  STUB_AWK_SLEEP=0.5 STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" bash "$WRAPPER" search q >"$T/out" 2>"$T/errfifo" </dev/null &
wpid=$!
head -n 1 <"$T/errfifo" >"$T/err1"
wait "$wpid"; rc=$?
[ "$rc" = 1 ] || fail "closed stderr reader: exit status $rc, want the CLI's 1"
[ "$(cat "$T/err1")" = "Error: Request failed with status code 503" ] || fail "closed stderr reader: read '$(cat "$T/err1")'"
# A signal while the output is read for the hint wins: 130, no hint, nothing left in TMPDIR.
reset; oauth_answer; rm -f "$T/cf.count" "$T/w.pid"; mkdir -p "$T/tmp4"; rm -rf "$T/tmp4/"*
env -i PATH="$T/awkbin:$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" AF_CONFLUENCE_REAL="$T/bin/confluence-real" \
  TMPDIR="$T/tmp4" STUB_AWK_INT=1 STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" WRAPPER="$WRAPPER" \
  bash -c 'echo $$ >"$STUB_DIR/w.pid"; exec bash "$WRAPPER" search q' >"$T/out" 2>"$T/err" </dev/null
rc=$?
[ "$rc" = 130 ] || fail "signal during the hint: exit status $rc, want 130"
[ "$(hints "$T/err")" = 0 ] || fail "signal during the hint: hinted"
[ -z "$(ls -A "$T/tmp4")" ] || fail "signal during the hint: left files behind: $(ls -A "$T/tmp4")"
# A page write with a terminal attached (stderr shown as it comes, a copy kept) gets the hint too.
reset; oauth_answer
env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" \
  AF_CONFLUENCE_REAL="$T/bin/confluence-real" script -qec "bash '$WRAPPER' update 1 -c x" /dev/null >"$T/out" 2>&1
[ "$(hints "$T/out")" = 1 ] || fail "tty write 503: $(cat "$T/out")"
grep -q "may or may not" "$T/out" && fail "tty write 503: unknown-outcome line"
# With `stty tostop` only the terminal's foreground group may write to it: the hint's writer must
# stay in the wrapper's group, or it is stopped and the line is lost.
reset; oauth_answer
env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T/home" STUB_DIR="$T" STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" WRAPPER="$WRAPPER" \
  AF_CONFLUENCE_REAL="$T/bin/confluence-real" script -qec 'stty tostop; bash "$WRAPPER" update 1 -c x' /dev/null >"$T/out" 2>&1
[ "$(hints "$T/out")" = 1 ] || fail "tty write 503 with tostop: $(cat "$T/out")"
# Without timeout the line could not be bounded, so it is not written; the CLI's error and exit
# status are unchanged.
mkdir -p "$T/nt"
for f in /usr/bin/* /bin/*; do
  b="${f##*/}"
  [ "$b" = timeout ] || [ -e "$T/nt/$b" ] || ln -s "$f" "$T/nt/$b"
done
reset; oauth_answer
run "PATH=$T/bin:$T/nt" STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" -- search q
[ "$rc" = 1 ] && [ "$(hints "$T/err")" = 0 ] && grep -q 'status code 503' "$T/err" || fail "no timeout: rc=$rc $(cat "$T/err")"
# An inherited nounset does not stop the wrapper on any of these paths.
for site in cloud self-hosted; do
  for cmdline in "search q" "update 1 -c x" "delete 1"; do
    reset
    if [ "$site" = cloud ]; then oauth_answer; else api_answer https://wiki.example.com wiki.example.com; fi
    # shellcheck disable=SC2086
    run SHELLOPTS=nounset STUB_CF_FAILS=9 "STUB_CF_ERR=$e503" -- $cmdline
    [ "$rc" = 1 ] && [ -f "$T/cf.seen" ] && ! grep -q 'unbound variable' "$T/err" || fail "nounset $site [$cmdline]: rc=$rc $(cat "$T/err")"
  done
done
reset; oauth_answer
run SHELLOPTS=nounset CONFLUENCE_API_TOKEN=mine -- search q
[ "$rc" = 0 ] && ! grep -q 'unbound variable' "$T/err" || fail "nounset own setup: rc=$rc $(cat "$T/err")"
reset
run SHELLOPTS=nounset -- search q
[ "$rc" = 0 ] && ! grep -q 'unbound variable' "$T/err" || fail "nounset no connection: rc=$rc $(cat "$T/err")"

if [ "$fails" != 0 ]; then
  echo "confluence-auth-wrapper-test: $fails failure(s)" >&2
  exit 1
fi
echo "confluence-auth-wrapper-test: ok"
