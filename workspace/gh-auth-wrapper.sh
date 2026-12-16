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
# answered, and only after gh itself has failed; any other call reaches gh as it is.

# An inherited SHELLOPTS=xtrace would echo the token.
set +x

real="${AF_GH_REAL:-/usr/local/libexec/gh}"

injected=""
if [ -z "${GH_TOKEN:-}" ] && [ -z "${GITHUB_TOKEN:-}" ]; then
  tok="$(printf 'protocol=https\nhost=github.com\n\n' | git credential fill 2>/dev/null | sed -n 's/^password=//p')"
  [ -n "${tok:-}" ] && export GH_TOKEN="$tok" && injected=1
fi

# Prints the login when the call is `auth token` for a named account on github.com. Any argument
# it does not know means "not that call".
asked_login() {
  [ "${1:-}" = auth ] && [ "${2:-}" = token ] || return 1
  shift 2
  local host="${GH_HOST:-github.com}" user=""
  while [ "$#" -gt 0 ]; do
    case "$1" in
      -h | --hostname) [ "$#" -ge 2 ] || return 1; host="$2"; shift ;;
      -u | --user) [ "$#" -ge 2 ] || return 1; user="$2"; shift ;;
      --hostname=*) host="${1#*=}" ;;
      --user=* | -u=*) user="${1#*=}" ;;
      *) return 1 ;;
    esac
    shift
  done
  [ "$host" = github.com ] && [ -n "$user" ] && printf '%s' "$user"
}

if [ -n "$injected" ] && login="$(asked_login "$@")"; then
  # A login of the member's own (`gh auth login`) comes first.
  if out="$("$real" "$@" 2>/dev/null)"; then
    printf '%s\n' "$out"
    exit 0
  fi
  # Bounded: a session is waiting on this, and on failure gh's own answer stands.
  if own="$(timeout -k 2 5 "$real" api --hostname github.com user --jq .login 2>/dev/null)" &&
    [ "${own,,}" = "${login,,}" ]; then
    printf '%s\n' "$GH_TOKEN"
    exit 0
  fi
fi
exec "$real" "$@"
