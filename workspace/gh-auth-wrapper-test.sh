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

# The credential helper answers with $T/conn when it exists (the connection's token).
cat >"$T/bin/git" <<'STUB'
#!/bin/sh
cat >/dev/null
[ -f "$STUB_DIR/conn" ] && printf 'username=x-access-token\npassword=%s\n' "$(cat "$STUB_DIR/conn")"
exit 0
STUB
# The stub gh: `auth token --user` knows only the account in $T/stored; `api user` answers
# $T/login, fails without it, and hangs when $T/hang exists.
cat >"$T/bin/gh-real" <<'STUB'
#!/bin/sh
echo "$*" >>"$STUB_DIR/calls"
case "$1 $2" in
  "auth token")
    user=""
    while [ $# -gt 0 ]; do
      case "$1" in --user | -u) user="$2" ;; --user=*) user="${1#--user=}" ;; esac
      shift
    done
    if [ -z "$user" ]; then printf '%s\n' "${GH_TOKEN:-}"; exit 0; fi
    if [ -f "$STUB_DIR/stored" ] && [ "$user" = "$(cat "$STUB_DIR/stored")" ]; then
      echo stored-token; exit 0
    fi
    echo "no oauth token found for github.com account $user" >&2
    exit 1
    ;;
  "api --hostname")
    [ -f "$STUB_DIR/hang" ] && exec sleep 60
    [ -f "$STUB_DIR/login" ] || { echo '{"message":"Bad credentials"}'; exit 1; }
    cat "$STUB_DIR/login"
    ;;
  *) echo "token=${GH_TOKEN:-<unset>}" ;;
esac
STUB
chmod +x "$T/bin/"*

fails=0
fail() { echo "FAIL: $*" >&2; fails=$((fails + 1)); }

reset() {
  rm -f "$T/stored" "$T/hang" "$T/calls"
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
grep -q '^api ' "$T/calls" && fail "stored account: asked the API"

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
run -- pr list --user Octo-Cat
expect "other command" 0 token=conn-token
[ "$(cat "$T/calls")" = "pr list --user Octo-Cat" ] || fail "other command: calls = '$(cat "$T/calls")'"

if [ "$fails" -ne 0 ]; then
  echo "gh-auth-wrapper-test: $fails failure(s)" >&2
  exit 1
fi
echo "gh-auth-wrapper-test: ok"
