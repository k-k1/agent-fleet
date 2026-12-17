#!/usr/bin/env bash
# GitHub CLI（gh）透過認証ラッパー。
#
# gh は git の credential.helper を参照しないため、そのままでは Connections
# （`workspace-agent cred`）で保存した GitHub トークンを使えず `gh auth login` が
# 別途必要になる。このラッパーを PATH 上の実 gh（/usr/local/libexec/gh）より前段に
# 置き、呼び出しのたびに git と同一のヘルパーからトークンを取り出して GH_TOKEN に
# 注入することで、全ユーザーが意識せず gh を使えるようにする（docs/build/08 §8.3）。
#
# - 明示的な GH_TOKEN / GITHUB_TOKEN があればそれを尊重（上書きしない）。
# - 都度取得なので git と同じ鮮度。トークン失効/ローテーションに自己修復する。
# - 注入対象は github.com のみ。GitHub Enterprise は従来どおり利用者が自分で設定する。
#
# `gh auth token --user <login>` is answered here too: gh looks a named account up in its own
# config only, never in GH_TOKEN, so it has none for the connection. Copilot asks exactly that
# (`auth token --hostname github.com --user <login>`, measured) when it signs in through gh, and
# without an answer a Terminal session cannot sign in. Only the connection's own account is
# answered, and only when gh says it has no such account; any other outcome is gh's own.
#
# The supported syntax is `auth token` first, then only -h/--hostname and -u/--user with a
# separate value, --hostname=, --user= or -u=. Every other spelling reaches gh untouched.

# An inherited SHELLOPTS=xtrace would echo the token.
set +x

real="${AF_GH_REAL:-/usr/local/libexec/gh}"

# Copilot waits on `auth token`, so on that command the credential helper is bounded, and so is
# gh's own lookup where a named account may fall back to the connection; every other call execs gh
# unbounded. The limit is above the helper's own 30 s: cutting a token renewal half-way can lose
# the new refresh token.
bound=() quiet=()
if [ "${1:-}" = auth ] && [ "${2:-}" = token ]; then
  bound=(timeout -k 2 "${AF_GH_TOKEN_TIMEOUT:-40}")
  # With no credential git would prompt on the terminal, which belongs to the caller's screen.
  quiet=(env GIT_TERMINAL_PROMPT=0 GIT_ASKPASS=true)
fi

injected=""
if [ -z "${GH_TOKEN:-}" ] && [ -z "${GITHUB_TOKEN:-}" ]; then
  tok="$(printf 'protocol=https\nhost=github.com\n\n' | "${quiet[@]}" "${bound[@]}" git credential fill 2>/dev/null | sed -n 's/^password=//p')" || tok=""
  [ -n "${tok:-}" ] && export GH_TOKEN="$tok" && injected=1
fi

# Sets $login when the call is `auth token` for a named account on github.com. A variable, not
# output: a command substitution would drop a trailing newline and so change the name asked for.
asked_login() {
  [ "${1:-}" = auth ] && [ "${2:-}" = token ] || return 1
  shift 2
  local host="${GH_HOST:-github.com}"
  login=""
  while [ "$#" -gt 0 ]; do
    case "$1" in
      -h | --hostname) [ "$#" -ge 2 ] || return 1; host="$2"; shift ;;
      -u | --user) [ "$#" -ge 2 ] || return 1; login="$2"; shift ;;
      --hostname=*) host="${1#*=}" ;;
      --user=* | -u=*) login="${1#*=}" ;;
      *) return 1 ;;
    esac
    shift
  done
  [ "$host" = github.com ] && [ -n "$login" ]
}

if [ -n "$injected" ] && asked_login "$@"; then
  # gh runs once, and a login of the member's own (`gh auth login`) comes first: its token goes
  # straight to the caller, its stderr is kept to tell "no such account" from every other failure.
  exec 3>&1
  # The status is taken in a list: an inherited errexit would otherwise end the script here.
  rc=0
  err="$("${bound[@]}" "$real" "$@" 2>&1 >&3)" || rc=$?
  exec 3>&-
  if [ "$rc" -eq 1 ] && [ "$err" = "no oauth token found for github.com account $login" ] &&
    own="$(timeout -k 2 5 "$real" api --hostname github.com user --jq .login 2>/dev/null)" &&
    [ "${own,,}" = "${login,,}" ]; then
    printf '%s\n' "$GH_TOKEN"
    exit 0
  fi
  [ -n "$err" ] && printf '%s\n' "$err" >&2
  exit "$rc"
fi
# An upstream 5xx gets one extra stderr line naming the status watch (ADR 0133); nothing creates
# one. Only the commands that talk to GitHub, and only when stderr is not a terminal: there the
# wrapper keeps gh's exec and its TTY. stdout is never touched, and the hint needs both a failure
# and gh's own wording of a 5xx. Another host (GH_HOST) is not what github's status page covers.
hint_wanted() {
  [ ! -t 2 ] && [ "${GH_HOST:-github.com}" = github.com ] || return 1
  case "${1:-}" in
    api | cache | gist | issue | label | pr | release | repo | ruleset | run | search | secret | status | variable | workflow) return 0 ;;
  esac
  return 1
}

if hint_wanted "$@" && errlog="$(mktemp 2>/dev/null)"; then
  trap 'rm -f "$errlog"' EXIT
  # A pipeline, not a process substitution: it returns only once the last error byte is through.
  # An inherited errexit would end the script at gh's failure, before the hint.
  set +e
  exec {out}>&1
  "$real" "$@" 2>&1 >&"$out" {out}>&- | tee "$errlog" >&2
  rc=${PIPESTATUS[0]}
  if [ "$rc" -ne 0 ] &&
    grep -qE '^gh: .*HTTP 5[0-9]{2}|^HTTP 5[0-9]{2}|non-200 OK status code: 5[0-9]{2}' "$errlog"; then
    echo "agent-fleet: GitHub answered 5xx. If it is degraded, the watch tool (source status, ref github, type status.recovered) waits for recovery." >&2
  fi
  exit "$rc"
fi
exec "$real" "$@"
