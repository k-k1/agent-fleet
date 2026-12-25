#!/usr/bin/env bash
# agent-fleet — backup (P3-10 stage 3)
#
# Packs the whole ${DATA_DIR} into a timestamped tar.gz:
#   - control-plane.db(+ -wal/-shm)   ... tenant/membership/port/token graph
#   - <key>/home/.config/secrets.enc  ... envelope-encrypted git/claude credentials
#   - <key>/home/...                  ... per-user working trees and dotfiles
#   - <key>/claude-config             ... claude login state (plaintext)
#   - caddy/                          ... ACME certs (no re-issue on restore = avoids
#                                         Let's Encrypt rate limits)
# shared/jvm (re-provisionable Temurin, huge) is excluded by default.
#
# ⚠️ AF_MASTER_KEY is NOT in this archive (it lives in .env). Keep it in a SEPARATE vault.
#    Losing it = no wrapped DEK can be unwrapped = crypto-shred (this backup too).
# ⚠️ The archive itself is sensitive (contains plaintext claude state). Guard the
#    storage location's permissions and encryption.
#
# By default CP (and Caddy, if running) are stopped briefly to quiesce SQLite
# for a consistent snapshot, then restarted (workspace containers af-ws-* are not
# compose-managed and stay up, so users are not disconnected). If the CP is still running
# after the stop, the backup fails without writing an archive.
#
#   deploy/compose/backup.sh                 # to ./backups/, briefly stopping the CP
#   OUT_DIR=/mnt/bkp deploy/compose/backup.sh
#   deploy/compose/backup.sh --no-stop       # snapshot without stopping (caller quiesced)
#   KEEP=7 deploy/compose/backup.sh          # generations to retain (default 7, 0=unlimited)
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

NO_STOP=0
[ "${1:-}" = "--no-stop" ] && NO_STOP=1

# Read DATA_DIR, OUT_DIR and KEEP from .env as data, never by sourcing it: bash would run `;` and `&` in an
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
  load_env DATA_DIR OUT_DIR KEEP || { echo "ERROR: cannot read .env" >&2; exit 1; }
fi
DATA_DIR="${DATA_DIR:?DATA_DIR must be set (deploy/compose/.env)}"
[ -d "$DATA_DIR" ] || { echo "ERROR: DATA_DIR not found: $DATA_DIR" >&2; exit 1; }
OUT_DIR="${OUT_DIR:-$HERE/backups}"
KEEP="${KEEP:-7}"
EXCLUDES=(--exclude=shared/jvm)   # re-provisionable and huge

TS="$(date +%Y%m%d-%H%M%S)"
ARCHIVE="$OUT_DIR/agent-fleet-$TS.tar.gz"
mkdir -p "$OUT_DIR"

# Check the model first so an undefined service cannot make the entire stop fail.
# Use the wildcard here only: validating other profiles could break a backup
# that needs only cp and caddy. Include Caddy only if it was active before the
# stop, since starting a leftover container could expose ports 80/443 again.
STOP_SVCS=()
pick_services() {
  local defined live
  defined="$(docker compose --profile '*' config --no-consistency --services)" || return 1
  grep -qx cp <<<"$defined" || { echo "ERROR: no 'cp' service in docker-compose.yml" >&2; return 1; }
  STOP_SVCS=(cp)
  if grep -qx caddy <<<"$defined"; then
    live="$(docker compose ps --status running --status restarting --services caddy)" || return 1
    if grep -qx caddy <<<"$live"; then STOP_SVCS+=(caddy); fi
  fi
}
# Stopping is only believed once cp is seen neither running nor waiting to restart (a
# restart policy brings it back mid-tar): a stop that failed must not produce an archive of
# a database that is still being written.
stop_stack() {
  docker compose stop "${STOP_SVCS[@]}" >/dev/null || return 1
  local live
  live="$(docker compose ps --status running --status restarting --services cp)" || return 1
  if grep -qx cp <<<"$live"; then echo "ERROR: cp is still running after stop" >&2; return 1; fi
}
# A restart that failed leaves the Control Plane down: say so and fail, never exit 0 on it.
start_stack() {
  docker compose start "${STOP_SVCS[@]}" >/dev/null 2>&1 \
    || { echo "ERROR: could not start ${STOP_SVCS[*]} again; start it by hand" >&2; return 1; }
}
START_FAILED=0

if [ "$NO_STOP" = 0 ]; then
  follow_stack || { echo "ERROR: cannot tell which Compose project runs this stack; no archive written (use --no-stop if already quiesced)" >&2; exit 1; }
  pick_services || { echo "ERROR: cannot determine the compose services; refusing to archive a live database (use --no-stop if already quiesced)" >&2; exit 1; }
  echo "==> quiescing ${STOP_SVCS[*]} (workspaces stay up)"
  trap 'start_stack || true' EXIT   # always restart, even when the stop only half worked
  stop_stack || { echo "ERROR: could not stop the Control Plane; no archive written (use --no-stop if already quiesced)" >&2; exit 1; }
fi

echo "==> archiving $DATA_DIR -> $ARCHIVE"
# --numeric-owner: store uid 1000(dev) ownership numerically so a restore run as
# root keeps the owner.
tar --numeric-owner "${EXCLUDES[@]}" \
    -czf "$ARCHIVE" -C "$(dirname "$DATA_DIR")" "$(basename "$DATA_DIR")"

if [ "$NO_STOP" = 0 ]; then
  trap - EXIT
  if start_stack; then echo "==> ${STOP_SVCS[*]} resumed"; else START_FAILED=1; fi
fi

echo "==> done: $(du -h "$ARCHIVE" | cut -f1)  $ARCHIVE"

# Generation retention (keep the newest KEEP archives).
if [ "$KEEP" -gt 0 ]; then
  # (a while-read loop, not mapfile: the bash 3.2 a Mac ships has no mapfile)
  OLD=()
  while IFS= read -r f; do
    [ -z "$f" ] || OLD+=("$f")
  done < <(ls -1t "$OUT_DIR"/agent-fleet-*.tar.gz 2>/dev/null | tail -n +$((KEEP+1)))
  if [ "${#OLD[@]}" -gt 0 ]; then
    echo "==> pruning $(( ${#OLD[@]} )) old archive(s) beyond KEEP=$KEEP"
    rm -f "${OLD[@]}"
  fi
fi

echo "reminder: store AF_MASTER_KEY separately (losing it = crypto-shred)."
[ "$START_FAILED" = 0 ] || exit 1
