#!/usr/bin/env bash
# The prompt, terminal title and login banner of shell-identity.sh, and login-bashrc.sh's
# reading of ~/.bashrc, driven through real interactive login shells on a pty. The two hook
# lines are taken from the Dockerfile, so a change to where or how they are appended is what
# runs here. No Docker, no network.
#
#   workspace/shell-identity-test.sh
#
# Expected text is literal shell syntax, and labels name ~ files.
# shellcheck disable=SC1010,SC2016,SC2088,SC2015
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

command -v script >/dev/null || {
  echo "NG: util-linux 'script' is needed for a pty"
  exit 1
}

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
ROOT="$WORK/root" HOME_DIR="$WORK/home" OUT="$WORK/out"
mkdir -p "$ROOT" "$OUT"
USER_NAME="$(id -un)"
failures=0
fail() {
  echo "NG: $*"
  failures=$((failures + 1))
}
eq() { [ "$2" = "$3" ] || fail "$1"$'\n'"  want: $(printf '%q' "$3")"$'\n'"  got:  $(printf '%q' "$2")"; }

# --- the image's wiring -----------------------------------------------------------------

hook() { # hook <target file>: the line the Dockerfile appends to it, pointed at this tree
  local line
  line="$(sed -n "s/^\(RUN \| && \)echo '\(.*\)' >> ${1//\//\\/}.*/\2/p" "$HERE/Dockerfile")"
  [ -n "$line" ] || {
    echo "NG: the Dockerfile appends no hook to $1" >&2
    exit 1
  }
  printf '%s\n' "${line//\/usr\/local\/share\/agent-fleet/$HERE}"
}
# Debian's shape: /etc/profile reads bash.bashrc for an interactive shell, and each file gets
# the Dockerfile's line at its end.
{
  echo '[ -z "${PS1-}" ] && return'
  echo "PS1='\${debian_chroot:+(\$debian_chroot)}\\u@\\h:\\w\\\$ '"
  hook /etc/bash.bashrc
} >"$ROOT/bash.bashrc"
{
  echo "if [ \"\${PS1-}\" ] && [ \"\${BASH-}\" ] && [ \"\$BASH\" != /bin/sh ]; then . \"$ROOT/bash.bashrc\"; fi"
  hook /etc/profile
} >"$ROOT/profile"

# What bash does after /etc/profile.
cat >"$ROOT/chain.sh" <<EOF
. "$ROOT/profile"
for f in "\$HOME/.bash_profile" "\$HOME/.bash_login" "\$HOME/.profile"; do
  [ -r "\$f" ] && { . "\$f"; break; }
done
unset f
EOF

# --- driving a shell --------------------------------------------------------------------

# login_session: an interactive login shell on a pty, which runs chain.sh. What the chain
# printed goes to $OUT/printed; PS1, its expansion and AF_WS_LABEL to files. Extra arguments
# are KEY=VAL for the shell's environment.
login_session() {
  cat >"$ROOT/session.sh" <<EOF
PS1='\\u@\\h:\\w\\\$ '
printf '@@BEGIN@@\n'
eval "\${SESSION_PRELUDE-}"
. "$ROOT/chain.sh"
printf '@@END@@\n'
printf '%s' "\$PS1" >"$OUT/ps1"
printf '%s' "\${PS1@P}" >"$OUT/expanded"
printf '%s' "\${AF_WS_LABEL-}" >"$OUT/label"
env | grep -c '^AF_WS_LABEL=' >"$OUT/exported" || true
{ declare -F | grep -c ' __af_' || true; } >"$OUT/functions"
printf '%s' "\${MEMBER_DECLARED-}" >"$OUT/declared"
exit 0
EOF
  rm -f "$OUT"/*
  (cd "$HOME_DIR" && printf '. %q\n' "$ROOT/session.sh" |
    env -i PATH="$PATH" HOME="$HOME_DIR" LANG=C.UTF-8 TERM=xterm-256color "$@" \
      timeout 30 script -qfec 'bash --noprofile --norc -il' /dev/null >"$OUT/raw" 2>&1) || true
  [ -f "$OUT/ps1" ] || {
    fail "the session did not finish: $(cat "$OUT/raw")"
    : >"$OUT/ps1"
    : >"$OUT/expanded"
    : >"$OUT/label"
  }
  tr -d '\r' <"$OUT/raw" >"$OUT/lines"
  # An empty $OUT/printed has to mean "the hooks printed nothing", so both markers must be there.
  # bash may put its bracketed-paste switch in front of the first one.
  grep -q '@@BEGIN@@$' "$OUT/lines" && grep -qx '@@END@@' "$OUT/lines" ||
    fail "the session's output has no markers: $(cat -v "$OUT/lines")"
  sed -n '/@@BEGIN@@$/,/^@@END@@$/p' "$OUT/lines" | sed '1d;$d' >"$OUT/printed"
}
printed() { cat "$OUT/printed"; }
expanded() { tr -d '\001\002' <"$OUT/expanded"; }
reset_home() {
  rm -rf "$HOME_DIR"
  mkdir -p "$HOME_DIR"
}

INFO="$WORK/build-info"
printf 'version=0.61.0\nsha=1a2b3c4\ndate=2026-12-23\n' >"$INFO"
SAMPLE=(AF_WS_BUILD_INFO="$INFO" AF_WS_TENANT=acme AF_WS_DEPLOYMENT=prod
  AF_WS_CONSOLE_URL=https://af.example.com)
# The layout the banner was designed with: do not reformat.
BANNER='    _    _____     Agent Fleet Workspace 0.61.0
   / \  |  ___|    build 1a2b3c4 (2026-12-23)
  / _ \ | |_
 / ___ \|  _|      Tenant : acme (prod)
/_/   \_\_|        Console: https://af.example.com'
TITLE=$'\e]0;'"$USER_NAME@acme.prod: ~"$'\a'
PROMPT="$USER_NAME@acme.prod:~\$ "

# --- prompt, title, banner --------------------------------------------------------------

reset_home
login_session "${SAMPLE[@]}"
eq "banner" "$(printed)" "$BANNER"
eq "prompt and title" "$(expanded)" "$TITLE$PROMPT"
# The title has to be inside \[ \], or line editing counts it in the width of the line.
eq "title is marked as zero width" "$(cat "$OUT/expanded")" $'\001'"$TITLE"$'\002'"$PROMPT"
eq "label" "$(cat "$OUT/label")" acme.prod
eq "label is exported" "$(cat "$OUT/exported")" 1
eq "no helper functions left in the shell" "$(cat "$OUT/functions")" 0

for term in tmux-256color screen-256color rxvt-unicode; do
  login_session "${SAMPLE[@]}" TERM="$term"
  eq "title under TERM=$term" "$(expanded)" "$TITLE$PROMPT"
done
for term in dumb vt100 linux; do
  login_session "${SAMPLE[@]}" TERM="$term"
  eq "no title under TERM=$term" "$(cat "$OUT/expanded")" "$PROMPT"
done
# A session's pane: the Console would name the session's row after the title.
login_session "${SAMPLE[@]}" AF_SESSION_NAME=s1a2b3c TERM=tmux-256color
eq "no title in a session's pane" "$(cat "$OUT/expanded")" "$PROMPT"

# --- hushlogin --------------------------------------------------------------------------

reset_home
: >"$HOME_DIR/.hushlogin"
login_session "${SAMPLE[@]}"
eq "~/.hushlogin suppresses the banner" "$(printed)" ""
eq "~/.hushlogin keeps the prompt" "$(expanded)" "$TITLE$PROMPT"

# --- shells nobody is looking at --------------------------------------------------------

reset_home
run_env() { env -i PATH="$PATH" HOME="$HOME_DIR" LANG=C.UTF-8 TERM=xterm-256color "${SAMPLE[@]}" "$@"; }
# `ssh host command` reads bash.bashrc in Debian's bash; scp and sftp run the same way.
eq "non-interactive: no output" "$(run_env bash --noprofile --norc -c ". '$ROOT/bash.bashrc'; . '$ROOT/profile'; echo done" 2>&1)" done
eq "non-interactive login: no output" "$(run_env bash --noprofile -lc ". '$ROOT/chain.sh'; echo done" 2>&1)" done
eq "non-interactive: the hook file itself is silent and sets nothing" \
  "$(run_env bash --noprofile --norc -c "PS1=x; . '$HERE/shell-identity.sh'; echo \"\$PS1:\${AF_WS_LABEL-none}\"" 2>&1)" "x:none"
# Interactive but without a terminal (an agent's tool shell).
out="$(printf '. %q; echo done\n' "$ROOT/chain.sh" | run_env bash --noprofile --norc -il 2>/dev/null)"
eq "no terminal: no banner" "$out" done
# Interactive login with a command string (an IDE reading the environment), on a terminal.
out="$(cd "$HOME_DIR" && run_env timeout 30 script -qfec "bash --noprofile -ilc '. $ROOT/chain.sh; echo done'" /dev/null </dev/null | tr -d '\r')"
case $out in *"Agent Fleet"*) fail "bash -ilc printed the banner" ;; *done*) ;; *) fail "bash -ilc did not run: $out" ;; esac
# The same with a ~/.bashrc and no profile: the command's output must not gain the member's.
echo 'echo MEMBER-RC' >"$HOME_DIR/.bashrc"
out="$(cd "$HOME_DIR" && run_env timeout 30 script -qfec "bash --noprofile -ilc '. $ROOT/chain.sh; echo done'" /dev/null </dev/null | tr -d '\r')"
case $out in *MEMBER-RC*) fail "bash -ilc read ~/.bashrc" ;; *done*) ;; *) fail "bash -ilc with a ~/.bashrc did not run: $out" ;; esac
# `-c ''` sets the command string to nothing, which still is one. A real `-ilc ''` reads no file
# of this test, so the variable is set by hand.
login_session "${SAMPLE[@]}" SESSION_PRELUDE='BASH_EXECUTION_STRING='
eq "an empty command string: neither banner nor ~/.bashrc" "$(printed)" ""
rm "$HOME_DIR/.bashrc"
# Interactive but not a login shell: the prompt, not the banner.
out="$(cd "$HOME_DIR" && printf '. %q; echo "[${PS1@P}]"; exit\n' "$ROOT/bash.bashrc" |
  run_env timeout 30 script -qfec 'bash --noprofile --norc -i' /dev/null | tr -d '\r\001\002')"
case $out in *"Agent Fleet"*) fail "a non-login shell printed the banner" ;; esac
case $out in *"[$TITLE$PROMPT]"*) ;; *) fail "a non-login shell has no prompt: $(printf '%q' "$out")" ;; esac

# --- hostile values ---------------------------------------------------------------------

reset_home
CANARY="$WORK/canary"
C1=$'\xc2\x9b31m' # U+009B, the one-byte CSI, in UTF-8
HOSTILE_INFO="$WORK/hostile-info"
printf 'version=$(touch %s)\e]0;x\a\nsha=`touch %s`\ndate=\\u\\[%s\n' "$CANARY" "$CANARY" "$C1" >"$HOSTILE_INFO"
login_session AF_WS_BUILD_INFO="$HOSTILE_INFO" \
  AF_WS_TENANT='ac$(touch '"$CANARY"')me' \
  AF_WS_DEPLOYMENT='`touch '"$CANARY"'`\[\e]0;pwn\a!'$'\e[31m\n'"$C1"'"'"'" \
  AF_WS_CONSOLE_URL='https://af.example.com/$(touch '"$CANARY"')'
[ ! -e "$CANARY" ] || fail "a value was executed"
for f in ps1 printed label; do
  # Our own title sequence in PS1 is written as backslash escapes, so no control byte is due.
  if LC_ALL=C grep -q '[^[:print:]]' "$OUT/$f"; then fail "control or non-ASCII byte in $f: $(cat -v "$OUT/$f")"; fi
  if grep -q '[$`\\]' "$OUT/$f" && [ "$f" = label ]; then fail "shell metacharacter in the label: $(cat "$OUT/label")"; fi
done
case "$(printed)" in *'$('* | *'`'*) fail "shell syntax reached the banner: $(printed)" ;; esac
case "$(printed)" in *Console:*) fail "a URL with shell syntax was printed: $(printed)" ;; esac
# Expanded: exactly one title and one prompt, and nothing the values asked for.
label="$(cat "$OUT/label")"
eq "hostile values expand to plain text" "$(expanded)" \
  $'\e]0;'"$USER_NAME@$label: ~"$'\a'"$USER_NAME@$label:~\$ "
for url in 'javascript:alert(1)' 'https://user:pw@af.example.com' 'https://af.example.com/a b' $'https://af.example.com/\e[2J'; do
  login_session "${SAMPLE[@]}" AF_WS_CONSOLE_URL="$url"
  case "$(printed)" in *Console:*) fail "printed the URL $(printf '%q' "$url")" ;; esac
done
login_session "${SAMPLE[@]}" AF_WS_CONSOLE_URL='http://[2001:db8::1]:8080/af'
case "$(printed)" in *'Console: http://[2001:db8::1]:8080/af'*) ;; *) fail "IPv6 URL: $(printed)" ;; esac
login_session "${SAMPLE[@]}" AF_WS_DEPLOYMENT='EU staging'
eq "a space in the deployment name, label" "$(cat "$OUT/label")" acme.EU-staging
case "$(printed)" in *'Tenant : acme (EU staging)'*) ;; *) fail "a space in the deployment name: $(printed)" ;; esac

# --- missing values ---------------------------------------------------------------------

# An older Control Plane and the native runtime send neither name.
login_session AF_WS_BUILD_INFO="$INFO" AF_WS_CONSOLE_URL=https://af.example.com
eq "no names: no banner" "$(printed)" ""
eq "no names: PS1 untouched" "$(cat "$OUT/ps1")" '${debian_chroot:+($debian_chroot)}\u@\h:\w\$ '
eq "no names: no label" "$(cat "$OUT/label")$(cat "$OUT/exported")" 0

login_session AF_WS_BUILD_INFO="$INFO" AF_WS_TENANT=acme
eq "tenant only: banner" "$(printed)" '    _    _____     Agent Fleet Workspace 0.61.0
   / \  |  ___|    build 1a2b3c4 (2026-12-23)
  / _ \ | |_
 / ___ \|  _|      Tenant : acme
/_/   \_\_|'
eq "tenant only: label" "$(cat "$OUT/label")" acme

login_session AF_WS_BUILD_INFO="$WORK/absent" AF_WS_DEPLOYMENT=prod
eq "deployment only, no build info: banner" "$(printed)" '    _    _____     Agent Fleet Workspace
   / \  |  ___|
  / _ \ | |_
 / ___ \|  _|      Deployment: prod
/_/   \_\_|'
eq "deployment only: label" "$(cat "$OUT/label")" prod

printf 'version=0.61.0\nsha=\ndate=2026-12-23\n' >"$WORK/no-sha"
login_session AF_WS_BUILD_INFO="$WORK/no-sha" AF_WS_TENANT=acme
case "$(printed)" in *'|    build 2026-12-23'*) ;; *) fail "no commit: $(printed)" ;; esac

# The stamp the Dockerfile writes is what the banner reads.
stamp="$(sed -n '/^ARG AF_BUILD_DATE=/,/build-info$/p' "$HERE/Dockerfile" | sed '1d' | sed 's/^RUN //' |
  sed "s#/usr/local/share/agent-fleet/build-info#$WORK/stamped#")"
env -i PATH="$PATH" VERSION=1.2.3 AF_BUILD_SHA=abc1234 AF_BUILD_DATE=2026-01-02 bash -c "$stamp"
login_session AF_WS_BUILD_INFO="$WORK/stamped" AF_WS_TENANT=acme
case "$(printed)" in *'Workspace 1.2.3'*'build abc1234 (2026-01-02)'*) ;; *) fail "the Dockerfile's stamp: $(printed)" ;; esac
env -i PATH="$PATH" VERSION=1.2.3 AF_BUILD_SHA= AF_BUILD_DATE= bash -c "$stamp"
grep -qx 'date=[0-9]\{4\}-[0-9][0-9]-[0-9][0-9]' "$WORK/stamped" || fail "no build date by default: $(cat "$WORK/stamped")"

# --- the member's own ~/.bashrc ---------------------------------------------------------

MINE="PS1='mine> '; declare MEMBER_DECLARED=yes; echo rc >>\"\$HOME/reads\""
member_case() { # member_case <name> <want: mine|ours> <reads of ~/.bashrc>
  login_session "${SAMPLE[@]}"
  local want=$TITLE$PROMPT got
  [ "$2" = mine ] && want='mine> '
  got="$(expanded)"
  eq "$1: prompt" "$got" "$want"
  eq "$1: reads of ~/.bashrc" "$(wc -l 2>/dev/null <"$HOME_DIR/reads" || echo 0)" "$3"
  if [ "$2" = mine ]; then eq "$1: declare stays global" "$(cat "$OUT/declared")" yes; fi
}

reset_home
echo "$MINE" >"$HOME_DIR/.bashrc"
member_case "no profile files" mine 1

reset_home
echo "$MINE" >"$HOME_DIR/.bashrc"
: >"$HOME_DIR/.bash_profile"
: >"$HOME_DIR/.profile"
member_case "empty ~/.bash_profile" mine 1
[ ! -s "$HOME_DIR/.bash_profile" ] && [ ! -s "$HOME_DIR/.profile" ] || fail "a file in the home was written"

reset_home
echo "$MINE" >"$HOME_DIR/.bashrc"
: >"$HOME_DIR/.bash_login"
member_case "empty ~/.bash_login" mine 1

reset_home
echo "$MINE" >"$HOME_DIR/.bashrc"
: >"$HOME_DIR/.profile"
member_case "empty ~/.profile" mine 1

reset_home
echo "$MINE" >"$HOME_DIR/.bashrc"
echo 'true' >"$HOME_DIR/.bash_profile"
member_case "a ~/.bash_profile of the member's is left in charge" ours 0

reset_home
echo "$MINE" >"$HOME_DIR/.bashrc"
echo '. "$HOME/.bashrc"' >"$HOME_DIR/.profile"
member_case "a ~/.profile that reads ~/.bashrc" mine 1

reset_home
echo "$MINE" >"$HOME_DIR/.bashrc"
echo ". '$ROOT/profile'" >>"$HOME_DIR/.bashrc"
login_session "${SAMPLE[@]}"
eq "a ~/.bashrc that reads /etc/profile does not loop" "$(wc -l <"$HOME_DIR/reads")" 1
# The same file in a non-login shell, which bash has already read it for.
rm "$HOME_DIR/reads"
(cd "$HOME_DIR" && printf 'exit\n' |
  run_env timeout 30 script -qfec "bash --noprofile --rcfile '$HOME_DIR/.bashrc' -i" /dev/null >/dev/null) || true
eq "a non-login shell reads ~/.bashrc once" "$(wc -l 2>/dev/null <"$HOME_DIR/reads" || echo 0)" 1

# bash stops at a profile it cannot source, and what it cannot source says nothing.
reset_home
echo "$MINE" >"$HOME_DIR/.bashrc"
mkdir "$HOME_DIR/.bash_profile"
echo 'true' >"$HOME_DIR/.profile"
member_case "a directory as ~/.bash_profile" mine 1

# What is not a regular file is not read as ~/.bashrc: a directory is an error, a FIFO a hang.
for kind in directory fifo; do
  reset_home
  : >"$HOME_DIR/.bash_profile"
  if [ "$kind" = fifo ]; then mkfifo "$HOME_DIR/.bashrc"; else mkdir "$HOME_DIR/.bashrc"; fi
  login_session "${SAMPLE[@]}"
  eq "a $kind as ~/.bashrc: only the banner" "$(printed)" "$BANNER"
done

reset_home
echo "$MINE" >"$HOME_DIR/.bashrc"
echo "echo \"\$AF_WS_LABEL\" >\"\$HOME/seen-label\"" >>"$HOME_DIR/.bashrc"
login_session "${SAMPLE[@]}"
eq "~/.bashrc sees AF_WS_LABEL" "$(cat "$HOME_DIR/seen-label")" acme.prod

# Without the names nothing changes, a ~/.bashrc that login shells skipped included.
reset_home
echo "$MINE" >"$HOME_DIR/.bashrc"
login_session
[ ! -e "$HOME_DIR/reads" ] || fail "no names: ~/.bashrc was read"

# sh reads /etc/profile too.
if command -v dash >/dev/null; then
  out="$(env -i HOME="$HOME_DIR" AF_WS_TENANT=acme dash -ic "PS1=x; . '$HERE/login-bashrc.sh'; echo ok" 2>&1)"
  eq "dash passes over the login hook" "${out##*$'\n'}" ok
fi

if [ "$failures" -gt 0 ]; then
  echo "shell-identity-test: $failures failure(s)"
  exit 1
fi
echo "OK: prompt, title, banner and ~/.bashrc"
