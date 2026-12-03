#!/usr/bin/env bash
# deploy/compose/backup.sh against a stubbed `docker`.
#
#   deploy/local/compose-backup-stub-test.sh
#
# Pinned: the stack is quiesced before tar reads the database, including when the `caddy`
# service has been dropped from compose (the Caddyfile's "Alternative 2"), and a stop that did
# not take effect fails the backup before any archive is written (#5767).
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

# The stub keeps a running set in $STUB_STATE. Knobs: STUB_SERVICES (defined services),
# STUB_STOP_FAILS=1 (stop exits non-zero and changes nothing), STUB_STOP_NOOP=1 (stop exits 0
# but cp keeps running). Like real compose, naming an undefined service fails the whole call.
mkdir -p "$WORK/bin"
cat > "$WORK/bin/docker" <<'FAKE'
#!/usr/bin/env bash
[ "$1" = compose ] || { echo "UNKNOWN: $*" >> "$STUB_LOG"; exit 99; }
shift
echo "docker compose $*" >> "$STUB_LOG"
check() { for s in "$@"; do grep -qxF "$s" <<<"$STUB_SERVICES" || { echo "no such service: $s" >&2; return 1; }; done; }
case "$1" in
  config) [ "$2" = --services ] || exit 99; printf '%s\n' $STUB_SERVICES ;;
  stop)   shift; check "$@" || exit 1
          [ -z "${STUB_STOP_FAILS:-}" ] || exit 1
          [ -n "${STUB_STOP_NOOP:-}" ] || for s in "$@"; do sed -i "/^$s\$/d" "$STUB_STATE"; done ;;
  start)  shift; check "$@" || exit 1; for s in "$@"; do grep -qx "$s" "$STUB_STATE" || echo "$s" >> "$STUB_STATE"; done ;;
  ps)     [ "$*" = "ps --status running --services" ] || exit 99; cat "$STUB_STATE" ;;
  *)      echo "UNKNOWN: $*" >> "$STUB_LOG"; exit 99 ;;
esac
FAKE
chmod +x "$WORK/bin/docker"

# Run backup.sh from a copy next to a throwaway .env, so it cannot see this checkout's.
run() { # <name> <services> <env assignments...>; sets RC, OUT, and the case's dirs
  local name="$1" services="$2"; shift 2
  C="$WORK/$name"; mkdir -p "$C/deploy" "$C/data/shared"
  cp "$ROOT/deploy/compose/backup.sh" "$C/deploy/backup.sh"
  echo "DATA_DIR=$C/data" > "$C/deploy/.env"
  echo db > "$C/data/control-plane.db"
  STUB_LOG="$C/calls.log"; STUB_STATE="$C/state"; : > "$STUB_LOG"
  printf 'cp\ncaddy\n' > "$STUB_STATE"
  RC=0
  OUT="$(env PATH="$WORK/bin:$PATH" STUB_LOG="$STUB_LOG" STUB_STATE="$STUB_STATE" \
         STUB_SERVICES="$services" OUT_DIR="$C/out" KEEP=0 "$@" \
         "$C/deploy/backup.sh" ${ARGS:-} 2>&1)" || RC=$?
}
archives() { ls "$C/out"/agent-fleet-*.tar.gz 2>/dev/null | wc -l; }

# 1. cp and caddy both defined: both are stopped, archived, started again.
ARGS="" run both $'cp\ncaddy\negress'
[ "$RC" = 0 ] || fail "1: rc=$RC: $OUT"
grep -qxF 'docker compose stop cp caddy' "$STUB_LOG" || fail "1: stop cp caddy missing"
[ "$(archives)" = 1 ] || fail "1: expected one archive"
grep -qxF 'docker compose start cp caddy' "$STUB_LOG" || fail "1: start missing"

# 2. caddy dropped: only cp is named, so the stop works and the archive is taken with cp down.
ARGS="" run nocaddy $'cp\negress'
[ "$RC" = 0 ] || fail "2: rc=$RC: $OUT"
grep -qxF 'docker compose stop cp' "$STUB_LOG" || fail "2: stop cp missing"
grep -qxF 'docker compose start cp' "$STUB_LOG" || fail "2: start cp missing"
[ "$(archives)" = 1 ] || fail "2: expected one archive"
stop_line="$(grep -n '^docker compose stop' "$STUB_LOG" | head -1 | cut -d: -f1)"
start_line="$(grep -n '^docker compose start' "$STUB_LOG" | head -1 | cut -d: -f1)"
[ "$stop_line" -lt "$start_line" ] || fail "2: stop must precede start"

# 3. stop fails: non-zero, no archive, and the restart is still attempted.
ARGS="" run stopfails $'cp\negress' STUB_STOP_FAILS=1
[ "$RC" != 0 ] || fail "3: backup succeeded although the stop failed"
[ "$(archives)" = 0 ] || fail "3: an archive was written"
grep -qxF 'docker compose start cp' "$STUB_LOG" || fail "3: no restart attempt"

# 4. stop reports success but cp is still running: same.
ARGS="" run noop $'cp\negress' STUB_STOP_NOOP=1
[ "$RC" != 0 ] || fail "4: backup succeeded with cp still running"
[ "$(archives)" = 0 ] || fail "4: an archive was written"

# 5. no cp service at all: refuse rather than archive.
ARGS="" run nocp $'egress'
[ "$RC" != 0 ] || fail "5: backup succeeded without a cp service"
[ "$(archives)" = 0 ] || fail "5: an archive was written"

# 6. --no-stop never touches compose.
ARGS="--no-stop" run nostop $'cp\negress'
[ "$RC" = 0 ] || fail "6: rc=$RC: $OUT"
[ ! -s "$STUB_LOG" ] || fail "6: compose was called under --no-stop"
[ "$(archives)" = 1 ] || fail "6: expected one archive"

echo "compose backup.sh stub test: ok"
