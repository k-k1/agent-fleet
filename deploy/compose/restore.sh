#!/usr/bin/env bash
# agent-fleet — restore (P3-10 stage 3)
#
# Extracts a tar.gz made by backup.sh into ${DATA_DIR}. Bring-up on a clean host:
#   1) prepare .env (**AF_MASTER_KEY must be identical to the backup source's**,
#      restored from your separate vault)
#   2) restore.sh <archive.tar.gz>
#   3) docker compose up -d
#   4) browser → Start (the CP recreates af-ws-* from the restored DB's port/token
#      state; secrets.enc / claude-config in home revive each user's connections
#      and claude login)
#
# ⚠️ If AF_MASTER_KEY differs from the original or is missing, wrapped DEKs cannot
#    be unwrapped and the credentials stay undecryptable.
# The restore parent path may differ from the source (e.g. /srv→/mnt). At start the
# CP re-roots each workspace's on-disk root onto the current WS_DATA(=DATA_DIR)
# (rootedDataDir), so as long as .env's DATA_DIR points at the restore target, homes
# mount correctly even on a different host/path. However, the archive's top-level
# directory name (= the source DATA_DIR's basename) must match the restore DATA_DIR's
# basename (checked below).
#
#   deploy/compose/restore.sh backups/agent-fleet-YYYYMMDD-HHMMSS.tar.gz
#   deploy/compose/restore.sh <archive>   # refuses if DATA_DIR is non-empty
#                                         # (--force overwrites)
set -euo pipefail
# Compose names a project after the directory it was started in, so a name derived from the path
# used now can be a second project beside the running stack (through ec2-single's `current`
# link, say), and a `stop` there leaves the real Control Plane writing. Work in the physical
# directory, and take the project from the running containers (follow_stack).
LINK_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HERE="$(cd -P "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$HERE"
# Take over the project of the cp container started from this directory, under any path to
# it: a running one before a stopped one, and in the directory it was started in, so relative
# compose paths resolve as they did then. An explicit COMPOSE_PROJECT_NAME wins, as in compose.
# Returns 1 when docker cannot be asked, 2 when two such stacks are running.
follow_stack() {
  local list state project dir live="" found=""
  [ -z "${COMPOSE_PROJECT_NAME:-}" ] || return 0
  if [ -f .env ] && grep -Eq '^[[:space:]]*(export[[:space:]]+)?COMPOSE_PROJECT_NAME[[:space:]]*[=:][[:space:]]*[^[:space:]#]' .env; then
    return 0
  fi
  list="$(docker ps -a --filter label=com.docker.compose.service=cp \
    --format '{{.State}}|{{.Label "com.docker.compose.project"}}|{{.Label "com.docker.compose.project.working_dir"}}')" || return 1
  while IFS='|' read -r state project dir; do
    # `cd ""` succeeds in older bash (the 3.2 of a Mac), so an empty label would match here.
    [ -n "$dir" ] && [ "$(cd -P "$dir" 2>/dev/null && pwd)" = "$HERE" ] || continue
    case "$state" in
      running|restarting|paused)
        if [ -n "$live" ] && [ "${live%%|*}" != "$project" ]; then
          echo "ERROR: two Compose projects started from this directory are running: ${live%%|*} and $project. Remove the one you do not use (docker compose -p <name> down), then run this again" >&2
          return 2
        fi
        live="$project|$dir" ;;
    esac
    if [ -z "$found" ] || [ "$dir" = "$HERE" ]; then found="$project|$dir"; fi
  done <<< "$list"
  found="${live:-$found}"
  [ -n "$found" ] || return 0
  export COMPOSE_PROJECT_NAME="${found%%|*}"
  cd "${found#*|}" || return 1
  [ "$PWD" = "$LINK_DIR" ] || echo "==> the stack is Compose project $COMPOSE_PROJECT_NAME: run 'docker compose' in $PWD"
}

ARCHIVE="${1:?usage: restore.sh <archive.tar.gz> [--force]}"
FORCE=0
[ "${2:-}" = "--force" ] && FORCE=1
[ -f "$ARCHIVE" ] || { echo "ERROR: archive not found: $ARCHIVE" >&2; exit 1; }

# Read DATA_DIR from .env as data, never by sourcing it: bash would run `;` and `&` in an
# unquoted value as commands and fail on `(` (the installers accept secrets with those
# characters; compose reads them as plain text). Same reading rules as update.sh's envval:
# the last assignment, a quoted value unquoted, an unquoted one cut at an inline " #". No
# expansion and no multi-line values (update.sh refuses a .env with one). A key that is set in
# .env, even empty, beats the environment's, as it did when the file was sourced.
envval() {
  local v t
  v="$(sed -n -E "s/^[[:space:]]*(export[[:space:]]+)?$1=//p" "${2:-.env}" | tail -n 1)" || return 1
  t="${v#"${v%%[![:space:]]*}"}"
  case "$t" in \#*) [ "$t" = "$v" ] || t="" ;; esac   # `KEY= # note` is empty, as bash read it
  v="$t"
  case "$v" in
    \"*\"*) v="${v#\"}"; v="${v%%\"*}" ;;
    \'*\'*) v="${v#\'}"; v="${v%%\'*}" ;;
    *) v="${v%%[[:space:]]#*}"; v="${v%"${v##*[![:space:]]}"}" ;;
  esac
  printf '%s' "$v"
}
# An unreadable .env stops here, as the source did: falling back to the environment could
# archive or restore another directory than the deployment's.
load_env() { # <KEY>...
  local k rc v
  for k in "$@"; do
    rc=0; grep -Eq "^[[:space:]]*(export[[:space:]]+)?$k=" .env || rc=$?
    [ "$rc" != 1 ] || continue
    [ "$rc" = 0 ] || return 1
    v="$(envval "$k")" || return 1
    printf -v "$k" '%s' "$v"
  done
}
if [ -f .env ]; then
  load_env DATA_DIR || { echo "ERROR: cannot read .env" >&2; exit 1; }
fi
DATA_DIR="${DATA_DIR:?DATA_DIR must be set (deploy/compose/.env)}"

# Verify the archive's top-level directory name (basename of DATA_DIR).
# sed reads the whole listing: `head -1` closes the pipe early and tar then dies of SIGPIPE
# (141) under pipefail once the listing outgrows the pipe buffer (#5828).
TOP="$(tar -tzf "$ARCHIVE" | sed -n '1{s,/.*,,;p;}')"
WANT="$(basename "$DATA_DIR")"
if [ "$TOP" != "$WANT" ]; then
  echo "ERROR: archive top-level dir '$TOP' != DATA_DIR basename '$WANT'." >&2
  echo "       DATA_DIR in .env must match the source deployment's path." >&2
  exit 1
fi

if [ -e "$DATA_DIR" ] && [ -n "$(ls -A "$DATA_DIR" 2>/dev/null)" ] && [ "$FORCE" = 0 ]; then
  echo "ERROR: $DATA_DIR is not empty. Refusing to overwrite (pass --force)." >&2
  exit 1
fi

# Stop the CP for consistency if it is running (no-op on a clean host). This goes on when docker
# cannot be asked (a clean host has no stack to find), but not past two running stacks: only one
# of them would be stopped, and the other would write into the restored data.
FOLLOW_RC=0; follow_stack || FOLLOW_RC=$?
[ "$FOLLOW_RC" != 2 ] || exit 1
docker compose stop cp caddy >/dev/null 2>&1 || true

echo "==> restoring $ARCHIVE -> $DATA_DIR"
mkdir -p "$(dirname "$DATA_DIR")"
# --numeric-owner: restore the stored uid(1000) as-is (keeps ownership when run as root).
tar --numeric-owner -xzf "$ARCHIVE" -C "$(dirname "$DATA_DIR")"
# The CP reads this at its next start: a permission to post to Teams that the member stopped after
# the backup was made is back in the database, so every permission is suspended (ADR 0154).
: > "$DATA_DIR/.af-restored"

echo "==> restored. next:"
echo "   1) confirm AF_MASTER_KEY in .env matches the backup source (separate vault)"
echo "      set COMPOSE_PROFILES=caddy in .env if bundled Caddy handles TLS"
echo "   2) docker compose up -d"
echo "   3) browser → Start to recreate af-ws-* (connections and claude login revive)"
