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
STUB="$WORK/stub"; LOG="$WORK/calls.log"; STATE="$WORK/state"; mkdir -p "$STUB" "$STATE"
REAL_CURL="$(command -v curl)"

fail() { echo "NG: $1"; echo "--- output ---"; cat "$WORK/out.txt" 2>/dev/null; echo "--- calls ---"; cat "$LOG" 2>/dev/null; exit 1; }

# The archive line update.sh parses must stay what backup.sh prints.
grep -qF 'echo "==> done: $(du -h "$ARCHIVE" | cut -f1)  $ARCHIVE"' "$SRC/backup.sh" \
  || fail "backup.sh no longer prints '==> done: <size>  <archive>' (update.sh reads the archive path from it)"
# The bundle must ship the script, or the guide's first command does not exist.
grep -qE 'update\.sh' "$SRC/release.sh" || fail "release.sh does not copy update.sh into the bundle"

# The release gate's execute-bit line for update.sh, run as the workflow has it against fake
# bundles: a gate that lets a bad bundle through looks the same as a passing one.
gate="$(grep -F 'VERSION/update\.sh$"' "$ROOT/.github/workflows/release-gate.yml")" \
  || fail "release-gate.yml no longer checks update.sh's execute bit"
gate_case() { # <want: pass|fail> <mode> <path inside the bundle>
  local d="$WORK/gate" got=pass
  rm -rf "$d"; mkdir -p "$d/agent-fleet-0.0.0/$(dirname "$3")"
  : > "$d/agent-fleet-0.0.0/$3"; chmod "$2" "$d/agent-fleet-0.0.0/$3"
  (cd "$d" && tar czf agent-fleet-0.0.0.tar.gz agent-fleet-0.0.0 \
    && VERSION=0.0.0 bash -euo pipefail -c "$gate") >/dev/null 2>&1 || got=fail
  [ "$got" = "$1" ] || fail "release gate: $3 with mode $2 should $1, got $got"
}
gate_case pass 755 update.sh
gate_case fail 644 update.sh
gate_case fail 755 other.sh
gate_case fail 755 aws/ecs/update.sh

REAL_SED="$(command -v sed)"
cat > "$STUB/sed" <<FAKE
#!/usr/bin/env bash
# Fails only the colon-form COMPOSE_FILE read when STUB_SED_FAIL is set; otherwise the real sed.
case "\${STUB_SED_FAIL:-}\$*" in 1*COMPOSE_FILE*"[=:]"*|2*"COMPOSE_FILE="*) exit 2 ;; 3*"/dev/stdin"*) exit 2 ;; esac
exec "$REAL_SED" "\$@"
FAKE
chmod +x "$STUB/sed"

cat > "$STUB/docker" <<'FAKE'
#!/usr/bin/env bash
# State: $STUB_STATE/tag is the version the control plane "runs" (empty = not running);
# `compose up` sets it from VERSION in its environment, like compose would.
echo "docker VERSION=${VERSION:-} $*" >> "$STUB_LOG"
# compose names the project COMPOSE_PROJECT_NAME, else the first compose file's directory, else
# $PWD, so a symlinked directory is another project (#7029).
if [ "$1" = compose ]; then
  dir="$PWD"; if [ -n "${COMPOSE_FILE:-}" ]; then f="${COMPOSE_FILE%%:*}"; case "$f" in /*) dir="${f%/*}" ;; esac; fi
  echo "${COMPOSE_PROJECT_NAME:-${dir##*/}} $2" >> "$STUB_LOG.project"
fi
# STUB_RUNNING / STUB_STOPPED list the projects whose cp `ps -q` / `ps -a -q` find, STUB_QUERY_FAILS
# those for which the two fail. Unset, the cases below answer for one project.
case "$*" in
  "compose ps -q cp"|"compose ps -a -q cp")
    if [ -n "${STUB_RUNNING+x}" ]; then
      project="${COMPOSE_PROJECT_NAME:-${dir##*/}}"
      case " ${STUB_QUERY_FAILS:-} " in *" $project "*) exit 1 ;; esac
      have="${STUB_RUNNING:-}"; [ "$3" != -a ] || have="$have ${STUB_STOPPED:-}"
      case " $have " in *" $project "*) echo "cid-$project" ;; esac
      exit 0
    fi ;;
esac
case "$1 $2" in "compose ps"|"compose up") echo "envcf $1 $2 ${ENV_CF:-}" >> "$STUB_LOG.envcf" ;; esac
case "$1 $2" in
  "compose version") echo "Docker Compose version v2.0.0" ;;
  "compose pull") [ -z "${STUB_PULL_FAIL:-}" ] || exit 1
                  case " $* " in *" caddy "*) [ -z "${STUB_CADDY_PULL_FAIL:-}" ] || exit 1 ;; esac ;;
  "compose up") echo "composefile ${COMPOSE_FILE:-}" >> "$STUB_LOG"
                [ -z "${STUB_UP_FAIL:-}" ] || exit 8
                echo "${STUB_UP_PIN:-$VERSION}" > "$STUB_STATE/tag" ;;
  "compose stop") [ -z "${STUB_STOP_FAIL:-}" ] || exit 1 ;;
  "compose start") ;;
  "compose ps")
    [ -z "${STUB_PSQ_FAIL:-}" ] || case " $* " in *" -q "*) exit 1 ;; esac
    t="$(cat "$STUB_STATE/tag" 2>/dev/null || true)"
    case " $* " in
      *" -q "*) if [ -n "$t" ] || { case " $* " in *" -a "*) true ;; *) false ;; esac; }; then echo cid; fi ;;
      *) [ -z "$t" ] || echo "ghcr.io/k-k1/agent-fleet/control-plane:$t" ;;
    esac ;;
  "inspect -f")
    case "$3" in
      *Mounts*) [ -z "${STUB_MOUNTS_FAIL:-}" ] || exit 1; printf '%b' "${STUB_MOUNTS:-/srv/agent-fleet/data\\n/var/run/docker.sock\\n}" ;;
      *Config.Env*) printf '%b' "${STUB_CP_ENV:-WS_DATA=/srv/agent-fleet/data\\nCP_ADDR=x\\n}" ;;
      *config_files*) [ -z "${STUB_LABEL_FAIL:-}" ] || exit 1; echo "${STUB_CONFIG_FILES:-}" ;;
      *project*) case "$4" in cid-*) echo "${4#cid-}" ;; *) echo afproj ;; esac ;;
      *oneoff*) echo False ;;
    esac ;;
  "ps -q") [ -z "${STUB_PS_FAIL:-}" ] || exit 1
           # a proxy is only found through BOTH label filters, and only in the CP's project
           case " $* " in *" label=com.docker.compose.project=${STUB_CADDY_PROJECT:-afproj} "*) ;; *) exit 0 ;; esac
           case " $* " in *" label=com.docker.compose.service=caddy "*) ;; *) exit 0 ;; esac
           [ "${STUB_CADDY_RUNNING:-1}" != 1 ] || echo cid2 ;;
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
echo "backup.sh $*" >> "$STUB_LOG"
[ -z "${STUB_BACKUP_FAIL:-}" ] || { echo "tar: boom" >&2; exit 1; }
[ -z "${STUB_BACKUP_HANG:-}" ] || sleep 30
echo "==> done: 1M  /srv/backups/agent-fleet-20261203-000000.tar.gz"
B
  chmod +x "$DEP/backup.sh"
  make_release "$v" >/dev/null
  cp "$WORK/mk/agent-fleet-$v/docker-compose.yml" "$WORK/mk/agent-fleet-$v/docker-compose.macos.yml" \
     "$WORK/mk/agent-fleet-$v/Caddyfile" "$WORK/mk/agent-fleet-$v/.env.example" "$DEP/"
  echo "$v" > "$STATE/tag"
  printf 'REGISTRY=ghcr.io/k-k1/agent-fleet\nVERSION=%s\nWS_IMAGE=%s\nAF_MASTER_KEY=secret\nCP_ADDR=127.0.0.1:8099\nDATA_DIR=/srv/agent-fleet/data\n' "$v" "$ws" > "$DEP/.env"
}

run() { # run [args…] -> rc in $RC, output in $WORK/out.txt
  : > "$LOG"; : > "$LOG.envcf"
  RC=0
  ( cd "$DEP" && PATH="${RUN_PATH:-$STUB:$PATH}" STUB_LOG="$LOG" STUB_STATE="$STATE" AF_DIST_URL_BASE="$([ -n "${RUN_PATH:-}" ] || echo "file://$LAYOUT")" \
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
order="$(grep -oE '^backup.sh|compose pull|VERSION= pull|compose stop|compose up|^healthz' "$LOG" | tr '\n' ' ')"
case "$order" in "compose pull compose pull VERSION= pull compose stop backup.sh compose up compose up healthz ") ;; *) fail "happy: order is '$order'" ;; esac
grep -qF "docker VERSION=0.54.0 compose pull" "$LOG" || fail "happy: compose pull did not run on the new version"
grep -qF "docker VERSION= pull ghcr.io/k-k1/agent-fleet/workspace:0.54.0" "$LOG" || fail "happy: workspace image not pulled"
! called 'docker VERSION=[^ ]* (stop|rm|kill|restart|down)( |$)' || fail "happy: a container was stopped"
grep -qE 'compose stop cp caddy$' "$LOG" || fail "happy: cp and caddy were not stopped for the backup"
! grep -E 'compose stop' "$LOG" | grep -vqE 'compose stop cp caddy$' || fail "happy: something other than cp and caddy was stopped"
grep -qF "backup.sh --no-stop" "$LOG" || fail "happy: backup.sh was not told the stack is quiesced"
grep -qF "docker VERSION=0.54.0 compose up -d" "$LOG" || fail "happy: up -d did not run on the new version"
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
! called 'compose up' || fail "backup failure: went on"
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

echo "== case 16: a stop failure means no backup and no change =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_STOP_FAIL=1 AF_VERSION=0.54.0 run
[ "$RC" != 0 ] || fail "stop failure: rc=0"
! called '^backup.sh|compose up' || fail "stop failure: went on"
called 'compose start cp caddy' || fail "stop failure: a partly stopped stack was not started again"
unchanged_env 0.53.0

echo "== case 17: a failed backup starts the stack again =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_BACKUP_FAIL=1 AF_VERSION=0.54.0 run
called 'compose start cp caddy' || fail "backup failure: cp and caddy not started again"

echo "== case 18: a deployment without caddy stops only cp =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_CADDY_RUNNING=0 AF_VERSION=0.54.0 run
[ "$RC" = 0 ] && called 'compose stop cp$' || fail "no caddy: rc=$RC"
! called 'compose stop cp caddy|up -d caddy' || fail "no caddy: touched a proxy that is not running"
! grep -q '^COMPOSE_PROFILES=' "$DEP/.env" || fail "no caddy: persisted the Caddy profile"

echo "== case 19: a failed workspace pull leaves .env and the stack alone =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_WS_PULL_FAIL=1 AF_VERSION=0.54.0 run
[ "$RC" != 0 ] || fail "ws pull failure: rc=0"
! called 'compose stop|^backup.sh|compose up' || fail "ws pull failure: went on"
unchanged_env 0.53.0

echo "== case 20: each changed bundle file stops before anything (Caddyfile, macOS overlay) =="
for f in Caddyfile docker-compose.macos.yml; do
  new_deploy 0.53.0; make_release 0.54.0 >/dev/null
  printf 'changed\n' >> "$WORK/mk/agent-fleet-0.54.0/$f"
  tar czf "$LAYOUT/v0.54.0/agent-fleet-0.54.0.tar.gz" -C "$WORK/mk" agent-fleet-0.54.0
  ( cd "$LAYOUT/v0.54.0" && sha256sum agent-fleet-0.54.0.tar.gz > SHA256SUMS )
  AF_VERSION=0.54.0 run
  [ "$RC" = 3 ] || fail "changed $f: rc=$RC"
  ! called '^backup.sh|compose (pull|stop|up)' || fail "changed $f: touched something"
done

echo "== case 21: a VERSION exported in the caller's shell does not decide the tag =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
VERSION=0.53.0 AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "exported VERSION: rc=$RC"
grep -qF "docker VERSION=0.54.0 compose up -d" "$LOG" || fail "exported VERSION: up ran on the wrong tag"
[ "$(cat "$STATE/tag")" = 0.54.0 ] || fail "exported VERSION: CP not on 0.54.0"

echo "== case 22: a CP running another tag than .env is refused (no silent downgrade) =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null; echo 0.55.0 > "$STATE/tag"
AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "running" "$WORK/out.txt" || fail "tag mismatch: rc=$RC"
! called '^backup.sh|compose (pull|stop|up)' || fail "tag mismatch: touched something"

echo "== case 23: after an up that failed, a re-run says so instead of 'already on' =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_UP_FAIL=1 AF_VERSION=0.54.0 run
[ "$RC" != 0 ] || fail "up failure: rc=0"
env_has "VERSION=0.54.0" || fail "up failure: .env should already say 0.54.0"
AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "docker compose up -d" "$WORK/out.txt" && ! grep -q "already on" "$WORK/out.txt" || fail "up failure re-run: rc=$RC"

echo "== case 23b: .env already on the target but the CP not running: no 'already on' either =="
new_deploy 0.54.0; : > "$STATE/tag"; make_release 0.54.0 >/dev/null
AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "docker compose up -d" "$WORK/out.txt" && ! grep -q "already on" "$WORK/out.txt" || fail "cp down: rc=$RC"

echo "== case 24: a .env with a multi-line quoted value is refused before anything =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
printf 'USER_CONFIG="line1\nVERSION=0.53.0\nline3"\n' >> "$DEP/.env"
AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "spans lines" "$WORK/out.txt" || fail "multi-line: rc=$RC"
! called '^backup.sh|compose (pull|stop|up)' || fail "multi-line: touched something"

echo "== case 25: a VERSION with an inline comment is rewritten, other lines are not =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
sed -i 's/^VERSION=.*/VERSION=0.53.0 # pinned/' "$DEP/.env"
echo 'NOTE_VERSION=VERSION=0.53.0' >> "$DEP/.env"
AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "inline comment: rc=$RC"
env_has "VERSION=0.54.0" || fail "inline comment: VERSION"
env_has "NOTE_VERSION=VERSION=0.53.0" || fail "inline comment: an unrelated line changed"

echo "== case 26: the compose files the stack was started with are reused =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/docker-compose.macos.yml" AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "overlay: rc=$RC"
grep -qF "composefile $DEP/docker-compose.yml:$DEP/docker-compose.macos.yml" "$LOG" || fail "overlay: up ran without the overlay"

echo "== case 27: a commented-out key in .env is not a setting; a bundle without a required file is refused; a malformed version is refused =="
new_deploy 0.53.0; make_release 0.54.0 "" "AF_NEW_KNOB=1" >/dev/null
echo "#AF_NEW_KNOB=2" >> "$DEP/.env"
AF_VERSION=0.54.0 run
[ "$RC" = 3 ] || fail "commented key: rc=$RC"
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
rm "$WORK/mk/agent-fleet-0.54.0/Caddyfile"
tar czf "$LAYOUT/v0.54.0/agent-fleet-0.54.0.tar.gz" -C "$WORK/mk" agent-fleet-0.54.0
( cd "$LAYOUT/v0.54.0" && sha256sum agent-fleet-0.54.0.tar.gz > SHA256SUMS )
AF_VERSION=0.54.0 run
[ "$RC" = 1 ] || fail "incomplete bundle: rc=$RC"
! called '^backup.sh|compose (pull|stop|up)' || fail "incomplete bundle: touched something"
new_deploy 0.53.0
AF_VERSION=0.54..0 run
[ "$RC" = 1 ] || fail "malformed version: rc=$RC"
new_deploy 0.9.0; make_release 0.10.0 >/dev/null
AF_VERSION=v0.10.0 run
[ "$RC" = 0 ] && env_has "VERSION=0.10.0" || fail "0.9.0 -> v0.10.0 (numeric compare, v prefix): rc=$RC"

echo "== case 28: an unwritable candidate .env stops before anything is stopped =="
if [ "$(id -u)" != 0 ]; then
  new_deploy 0.53.0; make_release 0.54.0 >/dev/null
  chmod a-w "$DEP"
  AF_VERSION=0.54.0 run
  chmod u+w "$DEP"
  [ "$RC" != 0 ] || fail "unwritable dir: rc=0"
  ! called 'compose stop|^backup.sh|compose up' || fail "unwritable dir: stopped or backed up first"
  unchanged_env 0.53.0
fi

echo "== case 29: a multi-line value written as export KEY='…' is refused too =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
printf "export USER_CONFIG='line1\nVERSION=0.53.0\nline3'\n" >> "$DEP/.env"
AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "spans lines" "$WORK/out.txt" || fail "export multi-line: rc=$RC"
new_deploy 0.53.0; make_release 0.54.0 >/dev/null; printf 'X="a \\" b"\n' >> "$DEP/.env"
AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "escaped quote: rc=$RC"

echo "== case 30: DATA_DIR in the shell or in the CP's mounts differing from .env is refused =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null; echo "DATA_DIR=/srv/configured" >> "$DEP/.env"
DATA_DIR=/srv/live AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "DATA_DIR" "$WORK/out.txt" || fail "shell DATA_DIR: rc=$RC"
STUB_MOUNTS='/srv/live\n/var/run/docker.sock\n' AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "not mounted from DATA_DIR" "$WORK/out.txt" || fail "mounts: rc=$RC"
! called 'compose (pull|stop|up)|^backup.sh' || fail "DATA_DIR mismatch: touched something"
STUB_MOUNTS='/srv/configured\n' STUB_CP_ENV='WS_DATA=/srv/configured\n' AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "DATA_DIR matching: rc=$RC"

echo "== case 31: an overlay that cannot be restored stops before anything =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/gone.yml" AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "gone.yml" "$WORK/out.txt" || fail "lost overlay: rc=$RC"
! called 'compose (pull|stop|up)|^backup.sh' || fail "lost overlay: touched something"

echo "== case 31b: COMPOSE_FILE in .env (either spelling) beats the container's label =="
for line in "COMPOSE_FILE=docker-compose.yml:extra.yml" "COMPOSE_FILE: docker-compose.yml:extra.yml" "COMPOSE_FILE : docker-compose.yml:extra.yml"; do
  new_deploy 0.53.0; make_release 0.54.0 >/dev/null
  echo "$line" >> "$DEP/.env"; echo "services: {}" > "$DEP/extra.yml"
  STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/gone.yml" AF_VERSION=0.54.0 run
  [ "$RC" = 0 ] || fail ".env COMPOSE_FILE ($line): rc=$RC"
  ! grep -q "config_files" "$LOG" || fail ".env COMPOSE_FILE ($line): the label was read"
  grep -q "gone.yml" "$LOG" && fail ".env COMPOSE_FILE ($line): the label's list was used"
  grep -qE "^composefile $" "$LOG" || fail ".env COMPOSE_FILE ($line): up ran with an exported COMPOSE_FILE"
  env_has "$line" || fail ".env COMPOSE_FILE ($line): the line was lost"
done

echo "== case 31c: with COMPOSE_ENV_FILES set, .env's COMPOSE_FILE is not what compose reads: the label is still used =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
echo "COMPOSE_FILE=docker-compose.yml" >> "$DEP/.env"
echo "A=1" > "$DEP/other.env"
COMPOSE_ENV_FILES=other.env STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/docker-compose.macos.yml" AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "COMPOSE_ENV_FILES: rc=$RC"
grep -qF "composefile $DEP/docker-compose.yml:$DEP/docker-compose.macos.yml" "$LOG" || fail "COMPOSE_ENV_FILES: the label's overlay was dropped"

echo "== case 31d: COMPOSE_ENV_FILES=.env still reads .env; COMPOSE_DISABLE_ENV_FILE does not =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
echo "COMPOSE_FILE=docker-compose.yml" >> "$DEP/.env"
COMPOSE_ENV_FILES=.env STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/gone.yml" AF_VERSION=0.54.0 run
[ "$RC" = 0 ] && ! grep -q "config_files" "$LOG" || fail "COMPOSE_ENV_FILES=.env: rc=$RC"
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
echo "COMPOSE_FILE=docker-compose.yml" >> "$DEP/.env"
COMPOSE_DISABLE_ENV_FILE=1 STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/docker-compose.macos.yml" AF_VERSION=0.54.0 run
[ "$RC" = 0 ] && grep -qF "composefile $DEP/docker-compose.yml:$DEP/docker-compose.macos.yml" "$LOG" || fail "COMPOSE_DISABLE_ENV_FILE: rc=$RC"

echo "== case 31e: DISABLE=0/false still reads .env; .env,other.env reads both; an explicit list beats DISABLE =="
for envs in "COMPOSE_DISABLE_ENV_FILE=0" "COMPOSE_DISABLE_ENV_FILE=false" "COMPOSE_ENV_FILES=.env,other.env" "COMPOSE_DISABLE_ENV_FILE=1 COMPOSE_ENV_FILES=.env"; do
  new_deploy 0.53.0; make_release 0.54.0 >/dev/null
  echo "COMPOSE_FILE=docker-compose.yml" >> "$DEP/.env"; echo "A=1" > "$DEP/other.env"
  for kv in $envs; do export "$kv"; done
  STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/gone.yml" AF_VERSION=0.54.0 run
  unset COMPOSE_DISABLE_ENV_FILE COMPOSE_ENV_FILES
  [ "$RC" = 0 ] && ! grep -q "config_files" "$LOG" || fail "$envs: rc=$RC"
done

echo "== case 31f: a later explicit env file may set COMPOSE_FILE with blanks around = =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
echo "A=1" > "$DEP/first.env"; echo "COMPOSE_FILE = docker-compose.yml" > "$DEP/other.env"
COMPOSE_ENV_FILES=first.env,other.env STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/gone.yml" AF_VERSION=0.54.0 run
[ "$RC" = 0 ] && ! grep -q "config_files" "$LOG" || fail "blanks around = in an explicit env file: rc=$RC"

echo "== case 31g: a COMPOSE_FILE-looking line inside another key's multi-line quoted value is not a setting =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
printf 'A=1\nNOTE="first\nCOMPOSE_FILE: docker-compose.yml\nCOMPOSE_FILE=docker-compose.yml\nend"\n' > "$DEP/other.env"
COMPOSE_ENV_FILES=other.env STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/docker-compose.macos.yml" AF_VERSION=0.54.0 run
[ "$RC" = 0 ] && grep -qF "composefile $DEP/docker-compose.yml:$DEP/docker-compose.macos.yml" "$LOG" || fail "multi-line value hid a fake COMPOSE_FILE: rc=$RC"
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
printf 'NOTE: "first\nCOMPOSE_FILE: docker-compose.yml\nend"\nCOMPOSE_FILE: docker-compose.yml\n' > "$DEP/other.env"
COMPOSE_ENV_FILES=other.env STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/gone.yml" AF_VERSION=0.54.0 run
[ "$RC" = 0 ] && ! grep -q "config_files" "$LOG" || fail "a real COMPOSE_FILE after a multi-line value was missed: rc=$RC"

echo "== case 31h: escaped quotes, bracketed keys, a BOM, and a file name holding = =="
for body in "NOTE='it\\\\'s open\nCOMPOSE_FILE: docker-compose.yml\nend'" 'NOTE="a\\"b\nCOMPOSE_FILE: docker-compose.yml\nend"' \
            'NOTE:\v"first\nCOMPOSE_FILE: docker-compose.yml\nend"' 'NOTE:\xc2\x85"first\nCOMPOSE_FILE: docker-compose.yml\nend"' \
            'NOTE:\xc2\xa0"first\nCOMPOSE_FILE: docker-compose.yml\nend"' \
            'NOTE[0]="first\nCOMPOSE_FILE: docker-compose.yml\nend"' '\xef\xbb\xbfNOTE="first\nCOMPOSE_FILE: docker-compose.yml\nend"'; do
  new_deploy 0.53.0; make_release 0.54.0 >/dev/null
  printf "$body\n" > "$DEP/other.env"
  COMPOSE_ENV_FILES=other.env STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/docker-compose.macos.yml" AF_VERSION=0.54.0 run
  [ "$RC" = 0 ] && grep -qF "composefile $DEP/docker-compose.yml:$DEP/docker-compose.macos.yml" "$LOG" || fail "31h ($body): rc=$RC"
done
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
echo "COMPOSE_FILE=docker-compose.yml" > "$DEP/env=prod"
COMPOSE_ENV_FILES='env=prod' STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/gone.yml" AF_VERSION=0.54.0 run
[ "$RC" = 0 ] && ! grep -q "config_files" "$LOG" || fail "31h: a file named env=prod was not read: rc=$RC"

echo "== case 31h2: a caller-exported ENV_CF reaches every compose call unchanged =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
echo "COMPOSE_FILE=docker-compose.yml" > "$DEP/other.env"
ENV_CF=caller_value COMPOSE_ENV_FILES=other.env AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "31h2: rc=$RC"
E="$LOG.envcf"
grep -q '^envcf compose ps caller_value$' "$E" && grep -q '^envcf compose up caller_value$' "$E" \
  && ! grep -v 'caller_value$' "$E" | grep -q . || fail "31h2: ENV_CF changed between compose ps and up"

echo "== case 31i: a blank-led comment is skipped and the real setting after it wins =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
for lead in '\xc2\xa0' '\v' '\r' '\xc2\x85' '\xe2\x80\x83'; do
  new_deploy 0.53.0; make_release 0.54.0 >/dev/null
  printf "$lead# NOTE=\"example\nCOMPOSE_FILE=docker-compose.yml\n" > "$DEP/other.env"
  COMPOSE_ENV_FILES=other.env STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/gone.yml" AF_VERSION=0.54.0 run
  [ "$RC" = 0 ] && ! grep -q "config_files" "$LOG" || fail "a blank-led comment ($lead) hid a real setting: rc=$RC"
done

echo "== case 31j: an unreadable env file stops the run before the label, pull, stop or up =="
if [ "$(id -u)" != 0 ]; then   # root reads a mode-000 file
  new_deploy 0.53.0; make_release 0.54.0 >/dev/null
  echo "A=1" > "$DEP/dir.env"; chmod 000 "$DEP/dir.env"
  COMPOSE_ENV_FILES=dir.env AF_VERSION=0.54.0 run
  [ "$RC" != 0 ] && ! called 'config_files|compose (pull|stop|up)' || fail "unreadable env file: rc=$RC"
fi

echo "== case 31k: a failing sed on the COMPOSE_FILE read stops the run before the label, pull, stop or up =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
echo "COMPOSE_FILE: docker-compose.yml" > "$DEP/other.env"
STUB_SED_FAIL=1 COMPOSE_ENV_FILES=other.env STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/gone.yml" AF_VERSION=0.54.0 run
[ "$RC" != 0 ] && ! called 'config_files|compose (pull|stop|up)' || fail "failing sed: rc=$RC"

echo "== case 31l: a failing first-stage sed stops the run; a system without /dev/stdin still reads the file =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
echo "COMPOSE_FILE=docker-compose.yml" > "$DEP/other.env"
STUB_SED_FAIL=2 COMPOSE_ENV_FILES=other.env STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/gone.yml" AF_VERSION=0.54.0 run
[ "$RC" != 0 ] && ! called 'config_files|compose (pull|stop|up)' || fail "failing first-stage sed: rc=$RC"
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
echo "COMPOSE_FILE=docker-compose.yml" > "$DEP/other.env"
STUB_SED_FAIL=3 COMPOSE_ENV_FILES=other.env STUB_CONFIG_FILES="$DEP/docker-compose.yml,$DEP/gone.yml" AF_VERSION=0.54.0 run
[ "$RC" = 0 ] && ! grep -q "config_files" "$LOG" || fail "no /dev/stdin: the file was not read: rc=$RC"

echo "== case 32: a running proxy (even one a profile enabled) is stopped and brought back by name; an unlistable project stops the run =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
printf '# COMPOSE_PROFILES=\n' >> "$DEP/.env"
AF_VERSION=0.54.0 run --dry-run
[ "$RC" = 0 ] && grep -q 'unset -> caddy' "$WORK/out.txt" || fail "running caddy: dry-run did not show migration"
! env_has 'COMPOSE_PROFILES=caddy' || fail "running caddy: dry-run rewrote .env"
AF_VERSION=0.54.0 run
[ "$RC" = 0 ] && called 'compose stop cp caddy$' && called 'compose up -d caddy$' || fail "running caddy: rc=$RC"
env_has 'COMPOSE_PROFILES=caddy' || fail "running caddy: did not persist the profile"
for setting in 'COMPOSE_PROFILES=caddy,egress' '  export COMPOSE_PROFILES= # managed externally'; do
  new_deploy 0.53.0; make_release 0.54.0 >/dev/null
  printf '%s\n' "$setting" >> "$DEP/.env"
  AF_VERSION=0.54.0 run
  [ "$RC" = 0 ] && called 'compose up -d caddy$' || fail "explicit profile: running caddy was not restarted"
  env_has "$setting" || fail "explicit profile: assignment changed"
  [ "$(grep -c 'COMPOSE_PROFILES=' "$DEP/.env")" = 1 ] || fail "explicit profile: duplicate assignment"
done
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_PS_FAIL=1 AF_VERSION=0.54.0 run
[ "$RC" = 1 ] || fail "docker ps failing: rc=$RC"
! called 'compose (pull|stop|up)|^backup.sh' || fail "docker ps failing: touched something"

echo "== case 33: a CP that comes up on the old tag is a failure, not a success =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_UP_PIN=0.53.0 AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "not on 0.54.0" "$WORK/out.txt" || fail "pinned tag: rc=$RC"

echo "== case 34: an overlay missing from the new bundle stops =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
rm "$WORK/mk/agent-fleet-0.54.0/docker-compose.macos.yml"
tar czf "$LAYOUT/v0.54.0/agent-fleet-0.54.0.tar.gz" -C "$WORK/mk" agent-fleet-0.54.0
( cd "$LAYOUT/v0.54.0" && sha256sum agent-fleet-0.54.0.tar.gz > SHA256SUMS )
AF_VERSION=0.54.0 run
[ "$RC" = 3 ] && grep -q "docker-compose.macos.yml: not in the 0.54.0 bundle" "$WORK/out.txt" || fail "overlay missing in bundle: rc=$RC"

echo "== case 35: backup.sh runs on bash without mapfile (the bash 3.2 a Mac ships) =="
! grep -vE '^[[:space:]]*#' "$SRC/backup.sh" | grep -q 'mapfile' || fail "backup.sh uses mapfile, which bash 3.2 lacks"

echo "== case 36: an interrupt during the backup starts the stopped services again =="
if command -v setsid >/dev/null 2>&1; then
  new_deploy 0.53.0; make_release 0.54.0 >/dev/null; : > "$LOG"
  ( cd "$DEP" || exit 1
    PATH="$STUB:$PATH" STUB_LOG="$LOG" STUB_STATE="$STATE" STUB_BACKUP_HANG=1 AF_DIST_URL_BASE="file://$LAYOUT" \
      AF_VERSION=0.54.0 setsid bash ./update.sh > "$WORK/out.txt" 2>&1 &
    echo $! > "$WORK/pid" )
  for _ in $(seq 1 100); do called '^backup.sh' && break; sleep 0.1; done
  called '^backup.sh' || fail "interrupt: the backup never started"
  kill -TERM -- "-$(cat "$WORK/pid")"
  for _ in $(seq 1 100); do called 'compose start cp caddy' && break; sleep 0.1; done
  called 'compose start cp caddy' || fail "interrupt: services were not started again"
  ! called 'compose up' || fail "interrupt: went on to up"
  unchanged_env 0.53.0
fi

echo "== case 37: .env syntax the rewrite must respect: indented export, export DATA_DIR, trailing slash =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
printf "  export USER_CONFIG='line1\nVERSION=0.53.0\nline3'\n" >> "$DEP/.env"
AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "spans lines" "$WORK/out.txt" || fail "indented multi-line: rc=$RC"
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
echo "export DATA_DIR=/srv/configured" >> "$DEP/.env"
STUB_MOUNTS='/srv/live\n' AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "not mounted from DATA_DIR=/srv/configured" "$WORK/out.txt" || fail "export DATA_DIR: rc=$RC"
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
echo "DATA_DIR=/srv/configured/" >> "$DEP/.env"
STUB_MOUNTS='/srv/configured\n' STUB_CP_ENV='WS_DATA=/srv/configured\n' AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "trailing slash: rc=$RC"
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
sed -i 's/^VERSION=.*/  export VERSION=0.53.0/' "$DEP/.env"
AF_VERSION=0.54.0 run
[ "$RC" = 0 ] && env_has "VERSION=0.54.0" || fail "indented export VERSION: rc=$RC"

echo "== case 38: an unreadable label or mount list stops before anything; DATA_DIR must be set =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_LABEL_FAIL=1 AF_VERSION=0.54.0 run
[ "$RC" = 1 ] || fail "label inspect failing: rc=$RC"
STUB_MOUNTS_FAIL=1 AF_VERSION=0.54.0 run
[ "$RC" = 1 ] || fail "mounts inspect failing: rc=$RC"
sed -i '/^DATA_DIR=/d' "$DEP/.env"
AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "DATA_DIR is not set" "$WORK/out.txt" || fail "DATA_DIR unset: rc=$RC"
! called 'compose (pull|stop|up)|^backup.sh' || fail "unreadable inspect: touched something"

echo "== case 39: syntax backup.sh cannot source is refused up front (blanks around =) =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
sed -i 's/^VERSION=.*/export VERSION = 0.53.0/' "$DEP/.env"
AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "blanks around" "$WORK/out.txt" || fail "blanks around =: rc=$RC"
! called 'compose (pull|stop|up)|^backup.sh' || fail "blanks around =: touched something"

echo "== case 40: a failing container listing stops; a WS_DATA elsewhere stops; /srv/./x equals /srv/x =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_PSQ_FAIL=1 AF_VERSION=0.54.0 run
[ "$RC" = 1 ] || fail "ps -q failing: rc=$RC"
STUB_CP_ENV='WS_DATA=/srv/live\n' AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "WS_DATA=/srv/live" "$WORK/out.txt" || fail "WS_DATA elsewhere: rc=$RC"
! called 'compose (pull|stop|up)|^backup.sh' || fail "ps/WS_DATA: touched something"
mkdir -p "$WORK/srvx/configured"
sed -i "s#^DATA_DIR=.*#DATA_DIR=$WORK/srvx/./configured#" "$DEP/.env"
STUB_MOUNTS="$WORK/srvx/configured\\n" STUB_CP_ENV="WS_DATA=$WORK/srvx/configured\\n" AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "dot path: rc=$RC"

echo "== case 41: a running proxy is pulled before the stop; another project's proxy is not ours =="
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_CADDY_PULL_FAIL=1 AF_VERSION=0.54.0 run
[ "$RC" != 0 ] || fail "caddy pull failure: rc=0"
! called 'compose stop|^backup.sh|compose up' || fail "caddy pull failure: stopped first"
unchanged_env 0.53.0
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
STUB_CADDY_PROJECT=other AF_VERSION=0.54.0 run
[ "$RC" = 0 ] && called 'compose stop cp$' && ! called 'up -d caddy' || fail "other project's caddy: rc=$RC"

echo "== case 42: a new .env.example key set with export/indent in .env is not news =="
new_deploy 0.53.0; make_release 0.54.0 "" "AF_NEW_KNOB=1" >/dev/null
echo "  export AF_NEW_KNOB=2" >> "$DEP/.env"
AF_VERSION=0.54.0 run
[ "$RC" = 0 ] || fail "export key: rc=$RC"

echo "== case 43: blanks around = in ANY key, and a symlinked DATA_DIR, are refused before the stop =="
for line in 'VERSION= 0.53.0' 'export CP_ADDR = 127.0.0.1:8099' 'OTHER =x'; do
  new_deploy 0.53.0; make_release 0.54.0 >/dev/null
  if [ "${line%%=*}" = "VERSION" ]; then sed -i "s/^VERSION=.*/$line/" "$DEP/.env"; else echo "$line" >> "$DEP/.env"; fi
  AF_VERSION=0.54.0 run
  [ "$RC" = 1 ] && grep -q "blanks around" "$WORK/out.txt" || fail "blanks ($line): rc=$RC"
  ! called 'compose (pull|stop|up)|^backup.sh' || fail "blanks ($line): touched something"
done
new_deploy 0.53.0; make_release 0.54.0 >/dev/null
mkdir -p "$WORK/realdata"; ln -s "$WORK/realdata" "$WORK/linkdata"
sed -i "s#^DATA_DIR=.*#DATA_DIR=$WORK/linkdata/#" "$DEP/.env"
AF_VERSION=0.54.0 run
[ "$RC" = 1 ] && grep -q "is a symlink" "$WORK/out.txt" || fail "symlinked DATA_DIR: rc=$RC"
! called 'compose (pull|stop|up)|^backup.sh' || fail "symlinked DATA_DIR: touched something"

echo "== case wget: with only wget, the FIRST tag_name of a long API answer is the latest tag (#5828) =="
# `sed | head -1` under pipefail made the writer die of SIGPIPE (141) once the answer outgrew the
# pipe buffer. The first match is v0.54.0; the later ones are older, so taking any other is visible.
NOCURL="$WORK/nocurl"; mkdir -p "$NOCURL"
IFS=: read -r -a pdirs <<<"$PATH"
for d in "${pdirs[@]}"; do
  for f in "$d"/*; do
    [ -x "$f" ] && [ ! -d "$f" ] || continue
    b="${f##*/}"; case "$b" in curl|wget|docker|sed) continue ;; esac
    [ -e "$NOCURL/$b" ] || ln -s "$f" "$NOCURL/$b"
  done
done
cp "$STUB/docker" "$STUB/sed" "$NOCURL/"
cat > "$NOCURL/wget" <<'W'
#!/usr/bin/env bash
case "$*" in
  *api.github.com/repos/*/releases/latest*)
    echo "wget latest" >> "$STUB_LOG"
    echo '{"tag_name": "v0.54.0",'
    i=0; while [ "$i" -lt 20000 ]; do echo "\"tag_name\": \"v0.1.$i\", \"padding\": \"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\""; i=$((i+1)); done ;;
  *) exit 1 ;;
esac
W
chmod +x "$NOCURL/wget"
new_deploy 0.54.0
AF_VERSION= RUN_PATH="$NOCURL" run
unset RUN_PATH
called '^wget latest$' || fail "wget latest tag: the latest-release lookup never ran (AF_VERSION set?)"
[ "$RC" = 0 ] && grep -q "already on 0.54.0" "$WORK/out.txt" || fail "wget latest tag: rc=$RC"

echo "== case link: through a \`current\` link, update.sh works where the stack runs (#7029) =="
link_run() { # link_run <running> <stopped>: an upgrade run as `cd current && ./update.sh`
  new_deploy 0.53.0; make_release 0.54.0 >/dev/null
  rm -rf "$WORK/current"; ln -s dep "$WORK/current"; : > "$LOG"; : > "$LOG.project"; RC=0
  ( cd "$WORK/current" && PATH="$STUB:$PATH" STUB_LOG="$LOG" STUB_STATE="$STATE" STUB_RUNNING="$1" STUB_STOPPED="$2" \
      AF_DIST_URL_BASE="file://$LAYOUT" AF_UPDATE_HEALTH_TIMEOUT=3 AF_VERSION=0.54.0 bash ./update.sh ) > "$WORK/out.txt" 2>&1 || RC=$?
}
only_in() { # only_in <case> <project>: the stack was brought up, and every up/stop/pull ran there
  [ "$RC" = 0 ] || fail "$1: rc=$RC"
  grep -qx "$2 up" "$LOG.project" || fail "$1: no up in project $2"
  ! grep -E ' (up|stop|start|pull)$' "$LOG.project" | grep -vq "^$2 " || fail "$1: compose ran outside project $2"
}
refused_link() { # refused_link <case>: nothing pulled, stopped or rewritten
  [ "$RC" = 1 ] || fail "$1: rc=$RC"
  ! called 'backup.sh|compose (pull|stop|up)' || fail "$1: went on"
  unchanged_env 0.53.0
}
link_run dep ""
only_in link dep
link_run current ""
only_in link-started current
# The compose files recorded through the link must not rename the project of a physical stack.
STUB_CONFIG_FILES="$WORK/current/docker-compose.yml,$WORK/current/docker-compose.macos.yml" link_run dep ""
only_in "link, label paths" dep
link_run "dep current" ""
refused_link "two running stacks"
grep -q "two Compose projects" "$WORK/out.txt" || fail "two running stacks: no reason"
link_run "" "dep current"
refused_link "two stopped stacks"
link_run dep current
refused_link "a running and a stopped stack"
STUB_QUERY_FAILS=current link_run "" dep
refused_link "a failing query"
STUB_QUERY_FAILS=current link_run dep ""
refused_link "a failing query through the link, the directory's cp running"

echo "OK"
