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
# Compose names a project after the directory it runs in, so through a link to this one
# (ec2-single's `current`) the path used now can name a second project beside the running stack,
# and a `stop` there leaves the real Control Plane writing.
LINK_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HERE="$(cd -P "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$HERE"
# The cp containers compose lists here, stopped ones too, without `compose run` one-offs.
service_cp() {
  local ids id oneoff
  ids="$(docker compose ps -a -q cp)" || return 1
  for id in $ids; do
    oneoff="$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.oneoff" }}' "$id")" || return 1
    [ "$oneoff" = True ] || echo "$id"
  done
}
# The stack runs under the physical directory's name, or under the link's when it was started
# through the link: ask compose under both and work where the cp container is. A run that did
# not come through a link asks nothing. Returns 1 when it cannot be told, 2 when each name has
# its own cp, running or not.
follow_stack() {
  local here link name
  [ "$LINK_DIR" != "$HERE" ] || return 0
  # A stopped cp under one name still says a stack of its own is there.
  link="$(cd "$LINK_DIR" && service_cp)" || return 1
  # Failing under the directory's name alone is believed only when the link has the stack.
  here="$(service_cp)" || { [ -n "$link" ] || return 1; here=""; }
  if [ -n "$here" ] && [ -n "$link" ] && [ "$here" != "$link" ]; then
    echo "ERROR: $HERE and $LINK_DIR each have a Control Plane container (two Compose projects). Remove the one you do not use (docker compose -p <name> down), then run this again" >&2
    return 2
  fi
  # The link's side also when both answer with one container: the project name is set then, and
  # only relative compose paths differ, which the link resolves as it always did.
  if [ -n "$link" ]; then cd "$LINK_DIR" || return 1; here="$link"; fi
  if [ -n "$here" ]; then
    # Pinned, so that compose files recorded through the link cannot rename the project.
    name="$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.project" }}' "${here%%$'\n'*}")" || return 1
    [ -z "$name" ] || export COMPOSE_PROJECT_NAME="$name"
  fi
  [ "$PWD" = "$LINK_DIR" ] || echo "==> compose runs in $PWD: run 'docker compose' there too, not through $LINK_DIR"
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
