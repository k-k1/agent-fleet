#!/usr/bin/env bash
# Behaviour of workspace/gh-auth-wrapper.sh against a stub `git` (the credential helper) and a
# stub real gh.
#
#   workspace/gh-auth-wrapper-test.sh
#
# Tokens below are fake. What matters: `gh auth token --user <login>` (how Copilot asks) is
# answered for the connection's own account only, every other call reaches gh as before, and the
# token never appears in anything's argv.
set -u

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
mkdir "$T/bin"

# The credential helper answers with $T/conn when it exists (the connection's token), and hangs,
# deaf to TERM, when $T/git-hang exists. Every hanging stub execs its sleep so that it stays one
# process: Ubuntu 26.04's timeout (uutils) sends KILL to its direct child only, and a surviving
# sleep would hold the wrapper's pipe. The image's GNU timeout signals the whole group.
cat >"$T/bin/git" <<'STUB'
#!/bin/sh
cat >/dev/null
echo "prompt=${GIT_TERMINAL_PROMPT-} askpass=${GIT_ASKPASS-}" >"$STUB_DIR/git.env"
if [ -f "$STUB_DIR/git-hang" ]; then trap '' TERM; exec sleep 60; fi
[ -f "$STUB_DIR/git-fail" ] && exit 1
[ -f "$STUB_DIR/conn" ] && printf 'username=x-access-token\npassword=%s\n' "$(cat "$STUB_DIR/conn")"
exit 0
STUB
# The stub gh, after gh 2.107.0's `auth token`: `--user` in any spelling knows only the account in
# $T/stored (which warns on stderr, as for a refreshable token), fails with $T/stored-error for
# every account when that exists, and hangs when $T/stored-hang does. `api user` answers $T/login,
# fails without it, and hangs deaf to TERM when $T/hang exists.
cat >"$T/bin/gh-real" <<'STUB'
#!/bin/sh
echo "$*" >>"$STUB_DIR/calls"
case "$*" in
  *"auth"*"token"*)
    user=""
    while [ $# -gt 0 ]; do
      case "$1" in
        --user | -u) user="$2"; shift ;;
        --user=* | -u=*) user="${1#*=}" ;;
        -u?*) user="${1#-u}" ;;
      esac
      shift
    done
    if [ -z "$user" ]; then printf '%s\n' "${GH_TOKEN:-}"; exit 0; fi
    [ -f "$STUB_DIR/stored-hang" ] && { trap '' TERM; exec sleep 60; }
    if [ -f "$STUB_DIR/stored-error" ]; then cat "$STUB_DIR/stored-error" >&2; exit 1; fi
    if [ -f "$STUB_DIR/stored" ] && [ "$user" = "$(cat "$STUB_DIR/stored")" ]; then
      echo "! This token will expire" >&2
      echo stored-token; exit 0
    fi
    echo "no oauth token found for github.com account $user" >&2
    exit 1
    ;;
  "api --hostname "*)
    [ -f "$STUB_DIR/hang" ] && { trap '' TERM; exec sleep 60; }
    [ -f "$STUB_DIR/login" ] || { echo '{"message":"Bad credentials"}'; exit 1; }
    cat "$STUB_DIR/login"
    ;;
  *)
    echo "token=${GH_TOKEN:-<unset>}"
    [ -f "$STUB_DIR/fail" ] && { cat "$STUB_DIR/fail" >&2; exit "$(cat "$STUB_DIR/fail-rc")"; }
    exit 0
    ;;
esac
STUB
chmod +x "$T/bin/"*

fails=0
fail() { echo "FAIL: $*" >&2; fails=$((fails + 1)); }

reset() {
  rm -f "$T/stored" "$T/stored-error" "$T/stored-hang" "$T/git-hang" "$T/git-fail" "$T/hang" "$T/calls" "$T/fail" "$T/fail-rc"
  echo conn-token >"$T/conn"
  echo Octo-Cat >"$T/login"
}
# run [env assignments…] -- <gh args…>
run() {
  local envs=()
  while [ "$1" != -- ]; do envs+=("$1"); shift; done
  shift
  rm -f "$T/calls"
  env -i PATH="$T/bin:/usr/bin:/bin" HOME="$T" STUB_DIR="$T" AF_GH_REAL="$T/bin/gh-real" \
    "${envs[@]}" bash "$HERE/gh-auth-wrapper.sh" "$@" >"$T/out" 2>"$T/err"
  rc=$?
}
expect() { # expect <label> <rc> <stdout>
  [ "$rc" = "$2" ] || fail "$1: rc = $rc, want $2 (stderr: $(cat "$T/err"))"
  [ "$(cat "$T/out")" = "$3" ] || fail "$1: stdout = '$(cat "$T/out")', want '$3'"
}
refused() { # refused <label> <login> — fails exactly as gh itself does
  expect "$1" 1 ""
  [ "$(cat "$T/err")" = "no oauth token found for github.com account $2" ] ||
    fail "$1: stderr = '$(cat "$T/err")'"
}

reset
run -- auth token --hostname github.com --user octo-cat
expect "own account, any case" 0 conn-token
grep -q conn-token "$T/calls" && fail "own account: token in gh's argv"
[ "$(cat "$T/git.env")" = "prompt=0 askpass=true" ] || fail "token call: git could prompt: $(cat "$T/git.env")"
[ -s "$T/err" ] && fail "own account: stderr = '$(cat "$T/err")'"

for form in "--user=Octo-Cat" "-u Octo-Cat" "-h github.com --user Octo-Cat" "--hostname=github.com -u=Octo-Cat"; do
  # shellcheck disable=SC2086
  run -- auth token $form
  expect "spelling $form" 0 conn-token
done

run -- auth token --hostname github.com --user someone-else
refused "another account" someone-else

echo member >"$T/stored"
run -- auth token --hostname github.com --user member
expect "gh's own stored account" 0 stored-token
[ "$(cat "$T/err")" = "! This token will expire" ] || fail "stored account: stderr = '$(cat "$T/err")'"
grep -q '^api ' "$T/calls" && fail "stored account: asked the API"

# Any failure of gh's but "no such account" stands, even for the connection's login.
reset
expired="the token for github.com has expired for account Octo-Cat; please run 'gh auth login' to re-authenticate"
echo "$expired" >"$T/stored-error"
run -- auth token --hostname github.com --user Octo-Cat
expect "expired stored login" 1 ""
[ "$(cat "$T/err")" = "$expired" ] || fail "expired stored login: stderr = '$(cat "$T/err")'"
[ "$(wc -l <"$T/calls")" = 1 ] || fail "expired stored login: calls = '$(cat "$T/calls")'"

reset
run -- auth token --hostname github.com --user someone-else
[ "$(grep -c '^auth token' "$T/calls")" = 1 ] || fail "another account: gh ran more than once"

# A trailing newline makes it another name.
run -- auth token --hostname github.com --user "Octo-Cat"$'\n'
expect "login with a newline" 1 ""

# Only the spellings below are answered; the rest reach gh untouched.
for form in "-uOcto-Cat" "-hgithub.com --user Octo-Cat" "-h=github.com --user Octo-Cat" "--user Octo-Cat --no-refresh"; do
  # shellcheck disable=SC2086
  run -- auth token $form
  [ "$rc" = 1 ] || fail "unsupported $form: rc = $rc, want 1"
  [ "$(cat "$T/calls")" = "auth token $form" ] || fail "unsupported $form: calls = '$(cat "$T/calls")'"
done
run -- --hostname github.com auth token --user Octo-Cat
[ "$rc" = 1 ] || fail "flags first: rc = $rc, want 1"

reset
run -- auth token --hostname ghe.example.com --user Octo-Cat
refused "another host" Octo-Cat
grep -q '^api ' "$T/calls" && fail "another host: asked the API"
run GH_HOST=ghe.example.com -- auth token --user Octo-Cat
refused "another default host" Octo-Cat

for v in GH_TOKEN GITHUB_TOKEN; do
  run "$v=own-token" -- auth token --hostname github.com --user Octo-Cat
  refused "member's $v" Octo-Cat
  grep -q '^api ' "$T/calls" && fail "member's $v: asked the API"
done

rm "$T/conn"
run -- auth token --hostname github.com --user Octo-Cat
refused "no connection" Octo-Cat
grep -q '^api ' "$T/calls" && fail "no connection: asked the API"

reset
rm "$T/login"
run -- auth token --hostname github.com --user Octo-Cat
refused "refused token" Octo-Cat

reset
touch "$T/hang"
start=$SECONDS
run -- auth token --hostname github.com --user Octo-Cat
refused "hanging lookup" Octo-Cat
[ $((SECONDS - start)) -lt 20 ] || fail "hanging lookup: took $((SECONDS - start)) s"

reset
run -- auth token --hostname github.com
expect "active account" 0 conn-token
for args in "--help" "auth git-credential get"; do
  # shellcheck disable=SC2086
  run -- $args
  expect "$args" 0 token=conn-token
  [ "$(cat "$T/calls")" = "$args" ] || fail "$args: calls = '$(cat "$T/calls")'"
done
run --
expect "no arguments" 0 token=conn-token

run SHELLOPTS=xtrace -- auth token --hostname github.com --user Octo-Cat
expect "xtrace" 0 conn-token
grep -q conn-token "$T/err" && fail "xtrace: token on stderr"

# A caller's errexit (inherited SHELLOPTS, or a BASH_ENV file) must not end the script at gh's or
# the helper's failure.
printf 'set -eo pipefail\nset -u\n' >"$T/bashenv"
for opts in SHELLOPTS=errexit "BASH_ENV=$T/bashenv"; do
  reset
  run "$opts" -- auth token --hostname github.com --user Octo-Cat
  expect "$opts, own account" 0 conn-token
  run "$opts" -- auth token --hostname github.com --user someone-else
  refused "$opts, another account" someone-else
  touch "$T/git-fail"
  run "$opts" -- auth token --hostname github.com --user Octo-Cat
  refused "$opts, failing helper" Octo-Cat
done

reset
touch "$T/git-hang"
for args in "auth token --hostname github.com" "auth token --hostname github.com --user Octo-Cat"; do
  start=$SECONDS
  # shellcheck disable=SC2086
  run AF_GH_TOKEN_TIMEOUT=2 -- $args
  [ $((SECONDS - start)) -lt 20 ] || fail "hanging helper, $args: took $((SECONDS - start)) s"
done

reset
touch "$T/stored-hang"
start=$SECONDS
run AF_GH_TOKEN_TIMEOUT=2 -- auth token --hostname github.com --user Octo-Cat
[ "$rc" != 0 ] || fail "hanging stored lookup: rc = 0"
[ ! -s "$T/out" ] || fail "hanging stored lookup: stdout = '$(cat "$T/out")'"
[ $((SECONDS - start)) -lt 20 ] || fail "hanging stored lookup: took $((SECONDS - start)) s"

reset
run -- pr list --user Octo-Cat
expect "other command" 0 token=conn-token
[ "$(cat "$T/git.env")" = "prompt= askpass=" ] || fail "other command: helper environment changed: $(cat "$T/git.env")"
[ "$(cat "$T/calls")" = "pr list --user Octo-Cat" ] || fail "other command: calls = '$(cat "$T/calls")'"

# The 5xx hint: one stderr line after gh's own, only for a failed call that says 5xx.
hint="agent-fleet: GitHub answered 5xx."
gh_fails() { echo "$2" >"$T/fail"; echo "$1" >"$T/fail-rc"; }
for msg in \
  "HTTP 502: 502 Bad Gateway (https://api.github.com/graphql)" \
  "gh: Server Error (HTTP 500)" \
  "gh: HTTP 503" \
  "non-200 OK status code: 504 Gateway Timeout body: \"\""; do
  reset
  gh_fails 1 "$msg"
  for opts in SHELLOPTS=errexit:pipefail X=; do
    run "$opts" -- pr view 7
    expect "5xx $msg, $opts" 1 token=conn-token
    [ "$(head -n1 "$T/err")" = "$msg" ] || fail "5xx $msg: stderr = '$(cat "$T/err")'"
    [ "$(grep -c "^$hint" "$T/err")" = 1 ] || fail "5xx $msg, $opts: no hint: '$(cat "$T/err")'"
  done
done

for msg in "gh: Not Found (HTTP 404)" "HTTP 422: Validation Failed" "boom: port 5000 is busy"; do
  reset
  gh_fails 4 "$msg"
  run -- api repos/o/r
  expect "no hint for $msg" 4 token=conn-token
  [ "$(cat "$T/err")" = "$msg" ] || fail "no hint for $msg: stderr = '$(cat "$T/err")'"
done

reset
gh_fails 0 "gh: Server Error (HTTP 500)"
run -- pr view 7
expect "success" 0 token=conn-token
[ "$(cat "$T/err")" = "gh: Server Error (HTTP 500)" ] || fail "success: stderr = '$(cat "$T/err")'"

reset
gh_fails 1 "HTTP 502: Bad Gateway"
for args in "extension exec x" "--help"; do
  # shellcheck disable=SC2086
  run -- $args
  [ "$(cat "$T/err")" = "HTTP 502: Bad Gateway" ] || fail "unhinted command $args: stderr = '$(cat "$T/err")'"
done
run GH_HOST=ghe.example.com -- pr view 7
[ "$(cat "$T/err")" = "HTTP 502: Bad Gateway" ] || fail "another host: stderr = '$(cat "$T/err")'"

if [ "$fails" -ne 0 ]; then
  echo "gh-auth-wrapper-test: $fails failure(s)" >&2
  exit 1
fi
echo "gh-auth-wrapper-test: ok"
