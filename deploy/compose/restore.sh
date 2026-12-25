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
#                                         # (--force overwrites) or cannot be listed
set -euo pipefail
# Compose names a project after the directory it runs in, so through a link to this one
# (ec2-single's `current`) the path used now can name a second project beside the running stack.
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

# True when DATA_DIR is absent or listed with nothing in it. One that cannot be listed may hold
# anything although ls prints nothing, so it stops the run, --force or not.
data_dir_empty() {
  local dir up names
  # A trailing slash hides a symlink from -L.
  dir="${DATA_DIR%"${DATA_DIR##*[!/]}"}"; dir="${dir:-/}"
  # -e is also false for a link that leads nowhere it can stat (ls decides that one) and behind a
  # directory that cannot be searched: only a searchable ancestor proves DATA_DIR is absent.
  if [ ! -e "$dir" ] && [ ! -L "$dir" ]; then
    up="$(dirname -- "$dir")"
    while [ ! -e "$up" ] && [ ! -L "$up" ]; do up="$(dirname -- "$up")"; done
    [ ! -x "$up" ] || return 0
  fi
  # Follow a link explicitly: some ls (uutils) prints one it cannot reach and exits 0.
  [ ! -L "$dir" ] || dir="$dir/"
  names="$(ls -A -- "$dir" 2>/dev/null)" || { echo "ERROR: cannot list $DATA_DIR (check its permissions); nothing restored" >&2; exit 1; }
  [ -z "$names" ]
}
if ! data_dir_empty && [ "$FORCE" = 0 ]; then
  echo "ERROR: $DATA_DIR is not empty. Refusing to overwrite (pass --force)." >&2
  exit 1
fi

# Stop the CP for consistency if it is running (no-op on a clean host). Compose that cannot say
# which project that is does not stop a restore into an empty DATA_DIR (a clean host), only one
# over existing data.
FOLLOW_RC=0; follow_stack || FOLLOW_RC=$?
[ "$FOLLOW_RC" != 2 ] || exit 1
if [ "$FOLLOW_RC" != 0 ] && ! data_dir_empty; then
  echo "ERROR: cannot tell which Compose project runs this stack; nothing restored over $DATA_DIR" >&2
  exit 1
fi
# Naming a service the compose file no longer has (caddy) fails the whole stop: then cp alone.
docker compose stop cp caddy >/dev/null 2>&1 || docker compose stop cp >/dev/null 2>&1 || true
# A stop that did not take would let the running CP write into the restored data.
if LIVE="$(docker compose ps --status running --status restarting --services cp 2>/dev/null)"; then
  [ "$LIVE" != cp ] || { echo "ERROR: cp is still running after stop; nothing restored" >&2; exit 1; }
elif ! data_dir_empty; then
  echo "ERROR: cannot confirm that cp is stopped (is Docker running?); nothing restored over $DATA_DIR" >&2
  exit 1
fi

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
