#!/usr/bin/env bash
# deploy/compose/update.sh against a stubbed `docker`, a stubbed backup.sh and a fake release
# layout served over file:// (#5785). No Docker, no network.
#
#   deploy/local/compose-update-stub-test.sh
#
# Pinned: the ORDER of refusals. A downgrade, a failed backup, a changed bundle file and a
# failed pull must each stop before anything is restarted, and a failed pull must leave .env
# as it was. The happy path pins what `up -d` is run with, and that no workspace is stopped.
# shellcheck disable=SC2016 # single-quoted heredocs are the stubs' own scripts
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
SRC="$ROOT/deploy/compose"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
STUB="$WORK/stub"; LOG="$WORK/calls.log"; mkdir -p "$STUB"
REAL_CURL="$(command -v curl)"

fail() { echo "NG: $1"; echo "--- output ---"; cat "$WORK/out.txt" 2>/dev/null; echo "--- calls ---"; cat "$LOG" 2>/dev/null; exit 1; }

# The archive line update.sh parses must stay what backup.sh prints.
grep -qF 'echo "==> done: $(du -h "$ARCHIVE" | cut -f1)  $ARCHIVE"' "$SRC/backup.sh" \
  || fail "backup.sh no longer prints '==> done: <size>  <archive>' (update.sh reads the archive path from it)"
# The bundle must ship the script, or the guide's first command does not exist.
grep -qE 'update\.sh' "$SRC/release.sh" || fail "release.sh does not copy update.sh into the bundle"

cat > "$STUB/docker" <<'FAKE'
#!/usr/bin/env bash
echo "docker VERSION=${VERSION:-} $*" >> "$STUB_LOG"
case "$1 $2" in
  "compose version") echo "Docker Compose version v2.0.0" ;;
  "compose pull") [ -z "${STUB_PULL_FAIL:-}" ] || exit 1 ;;
  "compose up") ;;
  "compose ps") echo "ghcr.io/k-k1/agent-fleet/control-plane:$(sed -n 's/^VERSION=//p' .env)" ;;
  "pull "*) [ -z "${STUB_WS_PULL_FAIL:-}" ] || exit 1 ;;
  "ps --filter") printf '%b' "${STUB_WORKSPACES:-}" ;;
  *) echo "UNKNOWN docker call: $*" >> "$STUB_LOG"; exit 99 ;;
esac
FAKE
# healthz answers from the stub; every other URL (the file:// release layout) is real curl.
cat > "$STUB/curl" <<FAKE
#!/usr/bin/env bash
for a in "\$@"; do
  case "\$a" in
    */healthz) [ -z "\${STUB_HEALTH_DOWN:-}" ] || exit 7; echo "healthz \$a" >> "\$STUB_LOG"; printf ok; exit 0 ;;
  esac
done
exec "$REAL_CURL" "\$@"
FAKE
chmod +x "$STUB/docker" "$STUB/curl"

# A release layout: <base>/v<ver>/agent-fleet-<ver>.tar.gz + SHA256SUMS.
LAYOUT="$WORK/layout"
make_release() { # make_release <ver> [extra file content for docker-compose.yml] [extra .env.example line]
  local v="$1" d="$WORK/mk/agent-fleet-$1"
  rm -rf "$WORK/mk"; mkdir -p "$d" "$LAYOUT/v$v"
  printf 'services: {cp: {}}\n%s\n' "${2:-}" > "$d/docker-compose.yml"
  printf 'overlay\n' > "$d/docker-compose.macos.yml"
  printf 'example.com {}\n' > "$d/Caddyfile"
  printf 'REGISTRY=ghcr.io/k-k1/agent-fleet\nVERSION=%s\nWS_IMAGE=ghcr.io/k-k1/agent-fleet/workspace:%s\n# Where the data lives.\nDATA_DIR=/srv/x\n#AF_OLD_KNOB=1\n%s\n' "$v" "$v" "${3:-}" > "$d/.env.example"
  printf '#!/bin/sh\n# update.sh %s\n' "$v" > "$d/update.sh"
  printf '#!/bin/sh\n# backup.sh\n' > "$d/backup.sh"
  tar czf "$LAYOUT/v$v/agent-fleet-$v.tar.gz" -C "$WORK/mk" "agent-fleet-$v"
  ( cd "$LAYOUT/v$v" && sha256sum "agent-fleet-$v.tar.gz" > SHA256SUMS )
}

# A deployment directory: the real update.sh, a stub backup.sh, the files of the old release.
new_deploy() { # new_deploy <installed version> [.env WS_IMAGE value]
  local v="$1" ws="${2:-ghcr.io/k-k1/agent-fleet/workspace:$1}"
  DEP="$WORK/dep"; rm -rf "$DEP"; mkdir -p "$DEP"
  cp "$SRC/update.sh" "$DEP/update.sh"
  cat > "$DEP/backup.sh" <<'B'
#!/usr/bin/env bash
echo "backup.sh" >> "$STUB_LOG"
[ -z "${STUB_BACKUP_FAIL:-}" ] || { echo "tar: boom" >&2; exit 1; }
echo "==> done: 1M  /srv/backups/agent-fleet-20261203-000000.tar.gz"
B
  chmod +x "$DEP/backup.sh"
  make_release "$v" >/dev/null
  cp "$WORK/mk/agent-fleet-$v/docker-compose.yml" "$WORK/mk/agent-fleet-$v/docker-compose.macos.yml" \
     "$WORK/mk/agent-fleet-$v/Caddyfile" "$WORK/mk/agent-fleet-$v/.env.example" "$DEP/"
  printf 'REGISTRY=ghcr.io/k-k1/agent-fleet\nVERSION=%s\nWS_IMAGE=%s\nAF_MASTER_KEY=secret\nCP_ADDR=127.0.0.1:8099\n' "$v" "$ws" > "$DEP/.env"
}

run() { # run [args…] -> rc in $RC, output in $WORK/out.txt
  : > "$LOG"
  RC=0
  ( cd "$DEP" && PATH="$STUB:$PATH" STUB_LOG="$LOG" AF_DIST_URL_BASE="file://$LAYOUT" \
      AF_UPDATE_HEALTH_TIMEOUT=3 bash ./update.sh "$@" ) > "$WORK/out.txt" 2>&1 || RC=$?
}
called() { grep -qE "$1" "$LOG"; }
env_has() { grep -qxF "$1" "$DEP/.env"; }
unchanged_env() { env_has "VERSION=$1" || fail ".env VERSION is not $1"; }

echo "== case 1: a downgrade is refused before anything =="
new_deploy 0.53.0; make_release 0.52.0 >/dev/null
AF_VERSION=0.52.0 run
[ "$RC" = 1 ] || fail "downgrade: rc=$RC"
grep -qi "older than" "$WORK/out.txt" || fail "downgrade: no reason"
! called 'backup.sh|pull|up' || fail "downgrade: touched something"
unchanged_env 0.53.0

echo "== case 2: the same version is a no-op =="
AF_VERSION=0.53.0 run
[ "$RC" = 0 ] && grep -q "already on 0.53.0" "$WORK/out.txt" || fail "same version"
! called 'backup.sh|pull|up' || fail "same version: touched something"

echo "== case 3: VERSION=dev (built from source) is refused =="
new_deploy 0.53.0; sed -i 's/^VERSION=.*/VERSION=dev/' "$DEP/.env"; make_release 0.54.0 >/dev/null
AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "not a release version" "$WORK/out.txt" || fail "dev: rc=$RC"

echo "== case 4: happy path — backup first, pulls on the new version, .env rewritten, up -d =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_WORKSPACES='af-ws-a ghcr.io/k-k1/agent-fleet/workspace:0.53.0\n' AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "happy: rc=$RC"
env_has "VERSION=0.54.0" || fail "happy: VERSION"
env_has "WS_IMAGE=ghcr.io/k-k1/agent-fleet/workspace:0.54.0" || fail "happy: WS_IMAGE"
env_has "AF_MASTER_KEY=secret" || fail "happy: other .env lines changed"
order="$(grep -oE '^backup.sh|compose pull|VERSION= pull|compose up|^healthz' "$LOG" | tr '\n' ' ')"
case "$order" in "backup.sh compose pull VERSION= pull compose up healthz ") ;; *) fail "happy: order is '$order'" ;; esac
grep -qF "docker VERSION=0.54.0 compose pull" "$LOG" || fail "happy: compose pull did not run on the new version"
grep -qF "docker VERSION= pull ghcr.io/k-k1/agent-fleet/workspace:0.54.0" "$LOG" || fail "happy: workspace image not pulled"
! called 'docker VERSION=[^ ]* (compose )?(stop|rm|kill|restart|down)( |$)' || fail "happy: a container was stopped"
grep -q "af-ws-a" "$WORK/out.txt" || fail "happy: running workspaces not listed"
grep -q "agent-fleet-20261203-000000.tar.gz" "$WORK/out.txt" || fail "happy: archive path not reported"
grep -q "newer update.sh" "$WORK/out.txt" || fail "happy: moved scripts not reported"

echo "== case 5: a custom WS_IMAGE is left alone and not pulled =="
new_deploy 0.53.0 registry.internal/ws:team; make_release 0.54.0 >/dev/null
AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "custom ws: rc=$RC"
env_has "WS_IMAGE=registry.internal/ws:team" || fail "custom ws: rewritten"
! called 'docker VERSION=[^ ]* pull ' || fail "custom ws: pulled"
grep -q "left alone" "$WORK/out.txt" || fail "custom ws: not said"

echo "== case 6: a failing backup stops everything =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_BACKUP_FAIL=1 AF_VERSION=0.54.0 run
[ "$RC" != 0 ] || fail "backup failure: rc=0"
! called 'pull|compose up' || fail "backup failure: went on"
unchanged_env 0.53.0

echo "== case 7: a changed docker-compose.yml stops before the backup =="
new_deploy 0.53.0; make_release 0.54.0 "# new service" >/dev/null
AF_VERSION=0.54.0 run
[ "$RC" = 3 ] || fail "changed bundle: rc=$RC"
grep -q "docker-compose.yml" "$WORK/out.txt" && grep -q "^+# new service" "$WORK/out.txt" || fail "changed bundle: no diff printed"
! called 'backup.sh|pull|compose up' || fail "changed bundle: touched something"
[ -f "$DEP/.update/agent-fleet-0.54.0/docker-compose.yml" ] || fail "changed bundle: new bundle not kept for review"
unchanged_env 0.53.0

echo "== case 8: --bundle-reviewed goes on =="
AF_VERSION=0.54.0 run --bundle-reviewed
[ "$RC" = 0 ] || fail "reviewed: rc=$RC"
env_has "VERSION=0.54.0" || fail "reviewed: not upgraded"
[ ! -e "$DEP/.update" ] || fail "reviewed: kept bundle not cleaned up"

echo "== case 9: a file you already brought to the new state is not a stop =="
new_deploy 0.53.0; make_release 0.54.0 "# new service" >/dev/null
printf 'services: {cp: {}}\n# new service\n' > "$DEP/docker-compose.yml"
AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "applied: rc=$RC"

echo "== case 10: your own edit of a file the release left alone is not a stop =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
printf 'my.example.com {}\n' > "$DEP/Caddyfile"
AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "own edit: rc=$RC"
grep -qF 'my.example.com' "$DEP/Caddyfile" || fail "own edit: Caddyfile overwritten"

echo "== case 11: a new .env.example key stops; one you already have in .env does not =="
new_deploy 0.53.0; make_release 0.54.0 "" "AF_NEW_KNOB=1" >/dev/null
AF_VERSION=0.54.0 run
[ "$RC" = 3 ] && grep -q "AF_NEW_KNOB" "$WORK/out.txt" || fail "new key: rc=$RC"
! grep -q "AF_OLD_KNOB" "$WORK/out.txt" || fail "new key: listed a key the old bundle had"
new_deploy 0.53.0; make_release 0.54.0 "" "AF_NEW_KNOB=1" >/dev/null
echo "AF_NEW_KNOB=2" >> "$DEP/.env"
AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "new key already set: rc=$RC"

echo "== case 12: a failed pull leaves .env as it was =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_PULL_FAIL=1 AF_VERSION=0.54.0 run
[ "$RC" != 0 ] || fail "pull failure: rc=0"
! called 'compose up' || fail "pull failure: ran up"
unchanged_env 0.53.0
env_has "WS_IMAGE=ghcr.io/k-k1/agent-fleet/workspace:0.53.0" || fail "pull failure: WS_IMAGE changed"

echo "== case 13: --dry-run takes no backup and changes nothing =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
AF_VERSION=0.54.0 run --dry-run
[ "$RC" = 0 ] || fail "dry-run: rc=$RC"
! called 'backup.sh| pull|compose up' || fail "dry-run: touched something"
unchanged_env 0.53.0

echo "== case 14: an unhealthy Control Plane fails the run and names the backup =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_HEALTH_DOWN=1 AF_VERSION=0.54.0 run
[ "$RC" = 1 ] || fail "unhealthy: rc=$RC"
grep -q "agent-fleet-20261203-000000.tar.gz" "$WORK/out.txt" || fail "unhealthy: backup not named"

echo "== case 15: a tampered bundle is refused =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
echo junk >> "$LAYOUT/v0.54.0/agent-fleet-0.54.0.tar.gz"
AF_VERSION=0.54.0 run
[ "$RC" != 0 ] || fail "tampered: rc=0"
! called 'backup.sh|pull|compose up' || fail "tampered: touched something"

echo "OK"
