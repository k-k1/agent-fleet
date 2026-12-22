# shellcheck shell=bash
# Sourced at the end of /etc/profile (workspace/Dockerfile). A bash login shell reads ~/.bashrc
# only through ~/.bash_profile (or ~/.bash_login, ~/.profile). A Workspace home often has none
# of them, or empty ones some tool left behind, and then what a member wrote in ~/.bashrc, a PS1
# of their own included, is never read. Read it here in that case only: a file the member wrote
# stays in charge, and nothing in the home is created or changed.
#
# Only an interactive login shell without a command string: a non-login shell reads ~/.bashrc by
# itself (and may get here through it), and `bash -ilc` (an IDE reading the environment) must not
# pick up the output of a file it did not read before.
#
# /etc/profile is read by sh too, so everything outside the guard stays plain POSIX. The guard
# on AF_WS_TENANT / AF_WS_DEPLOYMENT leaves the native runtime, and a Workspace started by an
# older Control Plane, as they were.

if [ -n "${BASH_VERSION-}" ] && [ "${BASH-}" != /bin/sh ] && shopt -q login_shell &&
  [ -z "${BASH_EXECUTION_STRING+x}" ] &&
  [ -n "${AF_WS_TENANT-}${AF_WS_DEPLOYMENT-}" ] && [ -z "${__af_bashrc_read-}" ]; then
  case $- in
  *i*)
    # True when the file bash would read after /etc/profile says nothing.
    __af_wants_bashrc() {
      local f
      for f in "${HOME-}/.bash_profile" "${HOME-}/.bash_login" "${HOME-}/.profile"; do
        [ -e "$f" ] || continue
        # bash stops at this one even when it cannot read it (a directory, no permission).
        if [ -f "$f" ] && [ -r "$f" ] && [ -s "$f" ]; then return 1; fi
        break
      done
      # A regular file only: sourcing a directory fails, and a FIFO would hang the login.
      [ -f "${HOME-}/.bashrc" ] && [ -r "${HOME-}/.bashrc" ]
    }
    if __af_wants_bashrc; then
      __af_bashrc_read=1
      unset -f __af_wants_bashrc
      # At the top level, not inside a function: a `declare` in ~/.bashrc must stay global.
      # shellcheck disable=SC1091
      . "$HOME/.bashrc"
    else
      unset -f __af_wants_bashrc
    fi
    ;;
  esac
fi
