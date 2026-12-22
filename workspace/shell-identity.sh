# shellcheck shell=bash
# Sourced at the end of /etc/bash.bashrc (workspace/Dockerfile): names the tenant and the
# deployment in the prompt and the terminal title, and prints the login banner.
#
# The Control Plane passes AF_WS_TENANT, AF_WS_DEPLOYMENT and AF_WS_CONSOLE_URL at Workspace
# start, and the Agent hands them on to Workspace SSH sessions. With neither a tenant nor a
# deployment this does nothing, so an older Control Plane and the native runtime leave the shell
# as it was.
#
# The values are text people typed, and bash expands PS1 (promptvars): each one is cut down to a
# plain character set before it reaches a prompt or a terminal.
#
# A member's own PS1 wins because ~/.bashrc is read after this file; AF_WS_LABEL is exported for
# it. ~/.hushlogin suppresses the banner.

# __af_clean VALUE leaves VALUE in __af_out with everything outside a small ASCII set removed.
# The set has no dollar, backtick, backslash, quote or control character. LC_ALL=C makes the
# match byte by byte, so no multi-byte character (a C1 control included) can slip through.
__af_clean() {
  local LC_ALL=C
  local v=${1-}
  v=${v//[^A-Za-z0-9 ._:()+-]/}
  v=${v:0:64}
  v=${v#"${v%%[! ]*}"}
  __af_out=${v%"${v##*[! ]}"}
}

# __af_clean_url VALUE leaves VALUE in __af_out if it is a plain http(s) URL, else nothing: a
# URL with characters cut out of it would name some other place.
__af_clean_url() {
  local LC_ALL=C
  local re='^https?://[][A-Za-z0-9._~:/-]+$'
  __af_out=
  [[ ${1-} =~ $re ]] && ((${#1} <= 200)) && __af_out=$1
  return 0
}

__af_shell_identity() {
  case $- in *i*) ;; *) return 0 ;; esac
  local tenant deployment label
  __af_clean "${AF_WS_TENANT-}"
  tenant=$__af_out
  __af_clean "${AF_WS_DEPLOYMENT-}"
  deployment=$__af_out
  [ -n "$tenant$deployment" ] || return 0

  label=$tenant
  [ -n "$deployment" ] && label=${label:+$label.}$deployment
  label=${label// /-}
  export AF_WS_LABEL="$label"

  # The label is written into PS1 as text, not as a variable, so it works with promptvars off.
  # shellcheck disable=SC2016,SC2154 # expanded by the prompt, set by /etc/bash.bashrc
  PS1='${debian_chroot:+($debian_chroot)}\u@'"$label"':\w\$ '
  # Not in a session's pane (AF_SESSION_NAME): the Console names a shell session's row after the
  # pane title, which would then read the same on every row. The title sits inside \[ \] so that
  # bash does not count it in the width of the line.
  if [ -z "${AF_SESSION_NAME-}" ]; then
    case ${TERM-} in
    xterm* | rxvt* | screen* | tmux* | alacritty* | foot* | wezterm*)
      PS1='\[\e]0;\u@'"$label"': \w\a\]'"$PS1"
      ;;
    esac
  fi

  # The banner is for a person at a login shell. `ssh host command`, scp, sftp and agents' tool
  # shells are not interactive or have no terminal; `bash -ilc` (an IDE reading the
  # environment) has a command string, which may be empty.
  shopt -q login_shell || return 0
  [ -t 0 ] && [ -t 1 ] || return 0
  [ -z "${BASH_EXECUTION_STRING+x}" ] || return 0
  [ -e "${HOME-}/.hushlogin" ] && return 0
  [ -z "${__af_banner_shown-}" ] || return 0
  __af_banner_shown=1
  __af_banner "$tenant" "$deployment"
}

# __af_banner TENANT DEPLOYMENT prints the five-line banner. A value that is missing takes its
# text with it; the logo stays.
__af_banner() {
  local tenant=$1 deployment=$2 key val version='' sha='' date='' build='' who='' url=''
  local info=${AF_WS_BUILD_INFO:-/usr/local/share/agent-fleet/build-info}
  if [ -r "$info" ]; then
    while IFS='=' read -r key val || [ -n "$key" ]; do
      __af_clean "$val"
      case $key in
      version) version=$__af_out ;;
      sha) sha=$__af_out ;;
      date) date=$__af_out ;;
      esac
    done <"$info"
  fi
  if [ -n "$sha" ]; then
    build="build $sha${date:+ ($date)}"
  elif [ -n "$date" ]; then
    build="build $date"
  fi
  if [ -n "$tenant" ]; then
    who="Tenant : $tenant${deployment:+ ($deployment)}"
  elif [ -n "$deployment" ]; then
    who="Deployment: $deployment"
  fi
  __af_clean_url "${AF_WS_CONSOLE_URL-}"
  [ -n "$__af_out" ] && url="Console: $__af_out"

  printf '%s\n' '    _    _____     Agent Fleet Workspace'"${version:+ $version}"
  printf '%s\n' '   / \  |  ___|'"${build:+    $build}"
  printf '%s\n' '  / _ \ | |_'
  printf '%s\n' ' / ___ \|  _|'"${who:+      $who}"
  printf '%s\n' '/_/   \_\_|'"${url:+        $url}"
}

__af_shell_identity
unset -f __af_clean __af_clean_url __af_shell_identity __af_banner
unset __af_out
