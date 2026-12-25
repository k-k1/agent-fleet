#!/usr/bin/env bash
# deploy/compose/backup.sh against a stubbed `docker`.
#
#   deploy/local/compose-backup-stub-test.sh
#
# Pinned: the stack is quiesced before tar reads the database, including when the `caddy`
# service has been dropped from compose (the Caddyfile's "Alternative 2"), and a stop that did
# not take effect fails the backup before any archive is written (#5767). .env is read as data,
# so a secret the installers accept (`;`, `&`, `(`) neither runs nor breaks backup.sh or
# restore.sh (#5815).
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

# The stub keeps a running set in $STUB_STATE. Knobs: STUB_SERVICES (defined services),
# STUB_STOP_FAILS=1 (stop exits non-zero and changes nothing), STUB_STOP_PARTIAL=1 (stop takes
# cp down, then exits non-zero), STUB_STOP_NOOP=1 (stop exits 0 but cp keeps running),
# STUB_STOP_RESTARTING=1 (stop exits 0 and cp is waiting on its restart policy), STUB_PS_FAILS=1,
# STUB_START_FAILS=1. STUB_CP_LIST holds the "<state>|<project>|<working dir>" lines `docker ps`
# lists for cp containers (STUB_LIST_FAILS=1 fails it). The stub names a project as compose does,
# COMPOSE_PROJECT_NAME or else $PWD, so a symlinked directory is another project (#7029).
# The state file lists "<service> <running|restarting>" lines. Like real
# compose, naming an undefined service fails the whole call. The profile wildcard lists
# all defined services even when their profiles are disabled.
mkdir -p "$WORK/bin"
cat > "$WORK/bin/docker" <<'FAKE'
#!/usr/bin/env bash
echo "$*" >> "$STUB_DOCKER_LOG"   # every call, before any validation
if [ "$1 $2 $3 $4" = "ps -a --filter label=com.docker.compose.service=cp" ]; then
  [ -z "${STUB_LIST_FAILS:-}" ] || exit 1
  [ -z "${STUB_CP_LIST:-}" ] || printf '%s\n' "$STUB_CP_LIST"
  exit 0
fi
[ "$1" = compose ] || { echo "UNKNOWN: $*" >> "$STUB_LOG"; exit 99; }
shift
echo "${COMPOSE_PROJECT_NAME:-${PWD##*/}} $*" >> "$STUB_DOCKER_LOG.project"
# Only the service listing (config) takes the wildcard; stop/start/ps name services without it.
if [ "$1 $2" = "--profile *" ]; then
  shift 2
  case "$1" in config) ;; *) echo "UNKNOWN (wildcard on $1)" >> "$STUB_LOG"; exit 99 ;; esac
else
  case "$1" in stop|start|ps) ;; *) echo "UNKNOWN (no --profile '*' on $1)" >> "$STUB_LOG"; exit 99 ;; esac
fi
echo "docker compose $*" >> "$STUB_LOG"
check() { for s in "$@"; do grep -qxF "$s" <<<"$STUB_SERVICES" || { echo "no such service: $s" >&2; return 1; }; done; }
case "$1" in
  config) [ "$*" = "config --no-consistency --services" ] || exit 99; printf '%s\n' $STUB_SERVICES ;;
  stop)   shift; check "$@" || exit 1
          [ -z "${STUB_STOP_FAILS:-}" ] || exit 1
          if [ -n "${STUB_STOP_RESTARTING:-}" ]; then sed -i 's/^cp .*/cp restarting/' "$STUB_STATE"; exit 0; fi
          [ -n "${STUB_STOP_NOOP:-}" ] || for s in "$@"; do sed -i "/^$s /d" "$STUB_STATE"; done
          [ -z "${STUB_STOP_PARTIAL:-}" ] || exit 1 ;;
  start)  shift; check "$@" || exit 1
          [ -z "${STUB_START_FAILS:-}" ] || exit 1
          for s in "$@"; do sed -i "/^$s /d" "$STUB_STATE"; echo "$s running" >> "$STUB_STATE"; done ;;
  ps)     shift; want=" "; svcs=0; only=""
          while [ $# -gt 0 ]; do case "$1" in
            --status) want="$want$2 "; shift ;; --services) svcs=1 ;; cp|caddy) only="$1" ;; *) exit 99 ;; esac; shift; done
          [ "$svcs" = 1 ] && [ -n "$only" ] && check "$only" || exit 99
          [ -z "${STUB_PS_FAILS:-}" ] || exit 1
          # Like compose: only the requested statuses are listed.
          while read -r svc st; do [ "$svc" = "$only" ] || continue; case "$want" in *" $st "*) echo "$svc" ;; esac; done < "$STUB_STATE" ;;
  *)      echo "UNKNOWN: $*" >> "$STUB_LOG"; exit 99 ;;
esac
FAKE
chmod +x "$WORK/bin/docker"

# tar wrapper: records whether cp was up at the moment tar started reading, then runs the real tar.
REAL_TAR="$(command -v tar)"
cat > "$WORK/bin/tar" <<FAKE
#!/usr/bin/env bash
if grep -q '^cp ' "\$STUB_STATE"; then echo "TAR cp=up" >> "\$STUB_LOG"; else echo "TAR cp=down" >> "\$STUB_LOG"; fi
exec "$REAL_TAR" "\$@"
FAKE
chmod +x "$WORK/bin/tar"

# sed wrapper: with STUB_SED_FAILS=<KEY> it fails for the .env read of that key only, so the
# read-failure path after grep matched is reachable; otherwise it is the real sed.
REAL_SED="$(command -v sed)"
cat > "$WORK/bin/sed" <<FAKE
#!/usr/bin/env bash
if [ -n "\${STUB_SED_FAILS:-}" ]; then case "\$*" in *"\$STUB_SED_FAILS="*) exit 2 ;; esac; fi
exec "$REAL_SED" "\$@"
FAKE
chmod +x "$WORK/bin/sed"

# Run backup.sh from a copy next to a throwaway .env, so it cannot see this checkout's.
run() { # <name> <services> <env assignments...>; sets RC, OUT, and the case's dirs
  local name="$1" services="$2"; shift 2
  C="$WORK/$name"; mkdir -p "$C/deploy" "$C/data/shared"
  cp "$ROOT/deploy/compose/backup.sh" "$C/deploy/backup.sh"
  printf '%s\n' "DATA_DIR=$C/data" ${ENV_EXTRA:+"$ENV_EXTRA"} > "$C/deploy/.env"
  echo db > "$C/data/control-plane.db"
  STUB_LOG="$C/calls.log"; STUB_DOCKER_LOG="$C/docker.log"; STUB_STATE="$C/state"; : > "$STUB_LOG"; : > "$STUB_DOCKER_LOG"
  printf 'cp running\ncaddy %s\n' "${CADDY_STATE:-running}" > "$STUB_STATE"
  RC=0
  OUT="$(env PATH="$WORK/bin:$PATH" STUB_LOG="$STUB_LOG" STUB_DOCKER_LOG="$STUB_DOCKER_LOG" STUB_STATE="$STUB_STATE" \
         STUB_SERVICES="$services" OUT_DIR="$C/out" KEEP=0 "$@" \
         "$C/deploy/backup.sh" ${ARGS:-} 2>&1)" || RC=$?
}
archives() { ls "$C/out"/agent-fleet-*.tar.gz 2>/dev/null | wc -l; }

# 1. cp and caddy both running: both are stopped, archived, started again.
ARGS="" run both $'cp\ncaddy\negress'
[ "$RC" = 0 ] || fail "1: rc=$RC: $OUT"
grep -qxF 'docker compose stop cp caddy' "$STUB_LOG" || fail "1: stop cp caddy missing"
[ "$(archives)" = 1 ] || fail "1: expected one archive"
grep -qxF 'TAR cp=down' "$STUB_LOG" || fail "1: cp was not down when tar read the data"
grep -qxF 'docker compose start cp caddy' "$STUB_LOG" || fail "1: start missing"

# A leftover stopped container must stay stopped, even though Caddy is defined.
CADDY_STATE=exited ARGS="" run caddystopped $'cp\ncaddy'
[ "$RC" = 0 ] || fail "1b: rc=$RC: $OUT"
grep -qxF 'docker compose stop cp' "$STUB_LOG" || fail "1b: stop cp missing"
grep -qxF 'docker compose start cp' "$STUB_LOG" || fail "1b: start cp missing"
grep -qxF 'caddy exited' "$STUB_STATE" || fail "1b: a stopped Caddy was disturbed"

CADDY_STATE=restarting ARGS="" run caddyrestarting $'cp\ncaddy'
[ "$RC" = 0 ] || fail "1c: rc=$RC: $OUT"
grep -qxF 'docker compose start cp caddy' "$STUB_LOG" || fail "1c: a restarting Caddy was not brought back"

# 2. caddy dropped: only cp is named, so the stop works and the archive is taken with cp down.
ARGS="" run nocaddy $'cp\negress'
[ "$RC" = 0 ] || fail "2: rc=$RC: $OUT"
grep -qxF 'docker compose stop cp' "$STUB_LOG" || fail "2: stop cp missing"
grep -qxF 'docker compose start cp' "$STUB_LOG" || fail "2: start cp missing"
[ "$(archives)" = 1 ] || fail "2: expected one archive"
stop_line="$(grep -n '^docker compose stop' "$STUB_LOG" | head -1 | cut -d: -f1)"
start_line="$(grep -n '^docker compose start' "$STUB_LOG" | head -1 | cut -d: -f1)"
[ "$stop_line" -lt "$start_line" ] || fail "2: stop must precede start"
grep -qxF 'TAR cp=down' "$STUB_LOG" || fail "2: cp was not down when tar read the data"

# 3. stop fails: non-zero, no archive, and the restart is still attempted.
ARGS="" run stopfails $'cp\negress' STUB_STOP_FAILS=1
[ "$RC" != 0 ] || fail "3: backup succeeded although the stop failed"
[ "$(archives)" = 0 ] || fail "3: an archive was written"
grep -qxF 'docker compose start cp' "$STUB_LOG" || fail "3: no restart attempt"

# 4. stop reports success but cp is still running: same.
ARGS="" run noop $'cp\negress' STUB_STOP_NOOP=1
[ "$RC" != 0 ] || fail "4: backup succeeded with cp still running"
[ "$(archives)" = 0 ] || fail "4: an archive was written"

# 4b. cp is waiting on its restart policy (not "running"): also refused.
ARGS="" run restarting $'cp\negress' STUB_STOP_RESTARTING=1
[ "$RC" != 0 ] || fail "4b: backup succeeded with cp waiting to restart"
[ "$(archives)" = 0 ] || fail "4b: an archive was written"

# 4c. the status check itself fails: same.
ARGS="" run psfails $'cp\negress' STUB_PS_FAILS=1
[ "$RC" != 0 ] || fail "4c: backup succeeded although the status check failed"
[ "$(archives)" = 0 ] || fail "4c: an archive was written"
grep -qxF 'docker compose start cp' "$STUB_LOG" || fail "4c: no restart attempt"

# 4d. the stop takes cp down and then reports failure: no archive, and cp is brought back.
ARGS="" run partial $'cp\negress' STUB_STOP_PARTIAL=1
[ "$RC" != 0 ] || fail "4d: backup succeeded although the stop reported failure"
[ "$(archives)" = 0 ] || fail "4d: an archive was written"
grep -qx 'cp running' "$STUB_STATE" || fail "4d: cp was not started again"

# 4e. the profile wildcard is for detection only: the stub refuses it on stop/start (and refuses
# detection without it), so this run passing pins both.
ARGS="" run profiles $'cp\ncaddy'
[ "$RC" = 0 ] || fail "4e: rc=$RC: $OUT"

# 4f. the archive is fine but the restart fails: non-zero, and the archive is kept.
ARGS="" run startfails $'cp\negress' STUB_START_FAILS=1
[ "$RC" != 0 ] || fail "4f: backup exited 0 although cp was not started again"
[ "$(archives)" = 1 ] || fail "4f: the archive should be kept"

# 5. no cp service at all: refuse rather than archive.
ARGS="" run nocp $'egress'
[ "$RC" != 0 ] || fail "5: backup succeeded without a cp service"
[ "$(archives)" = 0 ] || fail "5: an archive was written"

# 6. --no-stop never touches compose.
ARGS="--no-stop" run nostop $'cp\negress'
[ "$RC" = 0 ] || fail "6: rc=$RC: $OUT"
[ ! -s "$STUB_DOCKER_LOG" ] || fail "6: docker was called under --no-stop"
[ "$(archives)" = 1 ] || fail "6: expected one archive"

# 7. .env holds secrets the installers accept: `;` would run a command under `. .env`, `(` is a
# syntax error, `&` backgrounds one. backup.sh reads DATA_DIR as data, so none of it matters.
# The extra lines come after DATA_DIR, so a sourcing backup.sh would have run them.
HOSTILE='GOOGLE_OAUTH_CLIENT_SECRET=ab;touch PWNED;cd
AF_COOKIE_SECRET=a(b)c
AF_OTHER=x&touch PWNED2
AF_PIPE=a|b<c>d'
ENV_EXTRA="$HOSTILE" ARGS="" run hostile $'cp\negress'
[ "$RC" = 0 ] || fail "7: rc=$RC: $OUT"
[ "$(archives)" = 1 ] || fail "7: expected one archive"
[ ! -e "$C/deploy/PWNED" ] && [ ! -e "$C/deploy/PWNED2" ] || fail "7: .env was executed"
# 7b. the same file under --no-stop, which is how update.sh calls it.
ENV_EXTRA="$HOSTILE" ARGS="--no-stop" run hostile2 $'cp\negress'
[ "$RC" = 0 ] || fail "7b: rc=$RC: $OUT"
[ "$(archives)" = 1 ] || fail "7b: expected one archive"

# 8. DATA_DIR itself is read like update.sh's envval: last assignment wins, quotes come off,
# an inline " #" comment is cut, and one in .env beats the environment's.
ENV_EXTRA="DATA_DIR=\"$WORK/nowhere/data\" # moved" ARGS="--no-stop" run quoted $'cp\negress'
[ "$RC" != 0 ] || fail "8: expected DATA_DIR not found: $OUT; $(cat "$C"/deploy/.env)"
grep -qxF "ERROR: DATA_DIR not found: $WORK/nowhere/data" <<<"$OUT" || fail "8: wrong DATA_DIR: $OUT"
ARGS="--no-stop" run envwins $'cp\negress' DATA_DIR=/nonexistent
[ "$RC" = 0 ] || fail "8b: rc=$RC: $OUT"
grep -qF "$C/data" <<<"$OUT" || fail "8b: .env's DATA_DIR should win: $OUT"

# 8c. `export DATA_DIR=... # comment` (unquoted, so the " #" cut is what finds the path).
ENV_EXTRA="export DATA_DIR=$WORK/nowhere/data # moved" ARGS="--no-stop" run exportcomment $'cp\negress'
[ "$RC" != 0 ] || fail "8c: expected DATA_DIR not found"
grep -qxF "ERROR: DATA_DIR not found: $WORK/nowhere/data" <<<"$OUT" || fail "8c: wrong DATA_DIR: $OUT"
# 8d. an empty DATA_DIR= in .env still beats the environment's and is refused, as it was
# when the file was sourced: it must not fall back to the shell's value.
ENV_EXTRA="DATA_DIR=" ARGS="--no-stop" run emptydir $'cp\negress' DATA_DIR="$WORK/emptydir/data"
[ "$RC" != 0 ] || fail "8d: an empty DATA_DIR in .env fell back to the environment"
[ "$(archives)" = 0 ] || fail "8d: an archive was written"
# 8e. an unreadable .env stops the run instead of falling back to the environment.
ARGS="--no-stop" run unreadable $'cp\negress' DATA_DIR="$WORK/unreadable/data"
rm -rf "$C/out"; chmod 000 "$C/deploy/.env"
RC=0; OUT="$(env PATH="$WORK/bin:$PATH" STUB_LOG="$STUB_LOG" STUB_DOCKER_LOG="$STUB_DOCKER_LOG" STUB_STATE="$STUB_STATE" \
       STUB_SERVICES=$'cp\negress' OUT_DIR="$C/out" DATA_DIR="$C/data" "$C/deploy/backup.sh" --no-stop 2>&1)" || RC=$?
chmod 600 "$C/deploy/.env"
if [ "$(id -u)" != 0 ]; then
  [ "$RC" != 0 ] || fail "8e: backup.sh went on with an unreadable .env"
  [ "$(archives)" = 0 ] || fail "8e: an archive was written"
fi
# 8f. KEEP and OUT_DIR in .env are honoured (they were, when the file was sourced), and beat
# the environment's: KEEP=1 prunes down to one archive, into the .env's OUT_DIR. The newest
# archive is the one kept, and an empty `OUT_DIR= # note` still means the default.
C="$WORK/keep"; mkdir -p "$C/deploy" "$C/data" "$C/envout"
cp "$ROOT/deploy/compose/backup.sh" "$C/deploy/backup.sh"
printf '%s\n' "DATA_DIR=$C/data" "OUT_DIR=$C/envout" "KEEP=1" > "$C/deploy/.env"; echo db > "$C/data/control-plane.db"
for stamp in 20200101-000000 20200102-000000; do : > "$C/envout/agent-fleet-$stamp.tar.gz"; touch -t "${stamp:0:8}0000" "$C/envout/agent-fleet-$stamp.tar.gz"; done
printf 'cp running\n' > "$C/state"; : > "$C/calls.log"
RC=0; OUT="$(env PATH="$WORK/bin:$PATH" STUB_LOG="$C/calls.log" STUB_STATE="$C/state" OUT_DIR="$C/ignored" KEEP=0 "$C/deploy/backup.sh" --no-stop 2>&1)" || RC=$?
[ "$RC" = 0 ] || fail "8f: rc=$RC: $OUT"
kept=("$C/envout"/agent-fleet-*.tar.gz)
[ "${#kept[@]}" = 1 ] || fail "8f: KEEP=1 from .env was not applied: ${kept[*]}"
case "${kept[0]}" in *agent-fleet-2020*) fail "8f: the old archive was kept, not the new one" ;; esac
[ -s "${kept[0]}" ] || fail "8f: the new archive is empty"
[ ! -e "$C/ignored" ] || fail "8f: the environment's OUT_DIR beat .env's"
# 8g. `OUT_DIR= # note` and `KEEP= # note` are empty, so the defaults apply: backups/ and KEEP=7.
# Seven older archives are in backups/ already; after the run the oldest one is gone and the
# newest and the other six are kept. KEEP is not in the environment of this run.
C="$WORK/emptynote"; mkdir -p "$C/deploy/backups" "$C/data/shared"
cp "$ROOT/deploy/compose/backup.sh" "$C/deploy/backup.sh"
printf '%s\n' "DATA_DIR=$C/data" "OUT_DIR= # use default" "KEEP= # use default" > "$C/deploy/.env"; echo db > "$C/data/control-plane.db"
for d in 01 02 03 04 05 06 07; do
  : > "$C/deploy/backups/agent-fleet-202001$d-000000.tar.gz"; touch -t "202001${d}0000" "$C/deploy/backups/agent-fleet-202001$d-000000.tar.gz"
done
printf 'cp running\n' > "$C/state"; : > "$C/calls.log"
RC=0; OUT="$(env -u OUT_DIR -u KEEP PATH="$WORK/bin:$PATH" STUB_LOG="$C/calls.log" STUB_STATE="$C/state" "$C/deploy/backup.sh" --no-stop 2>&1)" || RC=$?
[ "$RC" = 0 ] || fail "8g: rc=$RC: $OUT"
kept=("$C/deploy/backups"/agent-fleet-*.tar.gz)
[ "${#kept[@]}" = 7 ] || fail "8g: expected 7 archives (default KEEP=7), got ${#kept[@]}: $OUT"
[ ! -e "$C/deploy/backups/agent-fleet-20200101-000000.tar.gz" ] || fail "8g: the oldest archive was not pruned"
[ -n "$(find "$C/deploy/backups" -newer "$C/deploy/backups/agent-fleet-20200107-000000.tar.gz" -name 'agent-fleet-*.tar.gz' -size +0)" ] || fail "8g: the new archive is missing"
# 8h. the sed read of one key fails after grep found it: the run stops, no archive.
ENV_EXTRA="OUT_DIR=$WORK/elsewhere" ARGS="--no-stop" run sedfails $'cp\negress' STUB_SED_FAILS=OUT_DIR
[ "$RC" != 0 ] || fail "8h: backup.sh went on after a failed .env read"
[ "$(archives)" = 0 ] || fail "8h: an archive was written"

# 9. restore.sh reads .env the same way: restore into an empty DATA_DIR with the hostile file
# next to it.
R="$WORK/restore"; mkdir -p "$R/deploy" "$R/src/data" "$R/parent/data"
"$REAL_TAR" -czf "$R/one.tar.gz" -C "$R/src" data
cp "$ROOT/deploy/compose/restore.sh" "$R/deploy/restore.sh"
{ echo "DATA_DIR=$R/parent/data"; echo "$HOSTILE"; } > "$R/deploy/.env"
printf 'cp running\n' > "$R/state"
RC=0; OUT="$(env PATH="$WORK/bin:$PATH" STUB_LOG="$R/calls.log" STUB_DOCKER_LOG="$R/docker.log" STUB_STATE="$R/state" \
       STUB_SERVICES=$'cp\negress' "$R/deploy/restore.sh" "$R/one.tar.gz" 2>&1)" || RC=$?
[ "$RC" = 0 ] || fail "9: restore rc=$RC: $OUT"
# The CP suspends the permissions to post to Teams when it sees the marker (ADR 0154).
[ -e "$R/parent/data/.af-restored" ] || fail "9: restore.sh left no marker for the CP"
grep -qF "restoring $R/one.tar.gz -> $R/parent/data" <<<"$OUT" || fail "9: wrong DATA_DIR: $OUT"
[ ! -e "$R/deploy/PWNED" ] && [ ! -e "$R/deploy/PWNED2" ] || fail "9: .env was executed by restore.sh"

# 9c. a multi-entry archive restores too (#5828): the listing is far larger than the pipe buffer,
# so a reader that stops after the first line makes tar die of SIGPIPE under pipefail.
R3="$WORK/restore3"; mkdir -p "$R3/deploy" "$R3/src/data" "$R3/parent/data"
for i in $(seq 1 3000); do : > "$R3/src/data/entry-with-a-fairly-long-name-to-fill-the-listing-$i"; done
"$REAL_TAR" -czf "$R3/many.tar.gz" -C "$R3/src" data
cp "$ROOT/deploy/compose/restore.sh" "$R3/deploy/restore.sh"
echo "DATA_DIR=$R3/parent/data" > "$R3/deploy/.env"; printf 'cp running\n' > "$R3/state"
RC=0; OUT="$(env PATH="$WORK/bin:$PATH" STUB_LOG="$R3/calls.log" STUB_DOCKER_LOG="$R3/docker.log" STUB_STATE="$R3/state" \
       STUB_SERVICES=$'cp\negress' "$R3/deploy/restore.sh" "$R3/many.tar.gz" 2>&1)" || RC=$?
[ "$RC" = 0 ] || fail "9c: restore rc=$RC on a multi-entry archive: $OUT"
[ -e "$R3/parent/data/entry-with-a-fairly-long-name-to-fill-the-listing-3000" ] || fail "9c: archive not extracted"

# 9d. a listing that prints the right top-level dir and then fails (a truncated archive) stops
# the restore: no service is stopped and nothing is extracted. Only the -t call is faked.
R4="$WORK/restore4"; mkdir -p "$R4/deploy" "$R4/bin" "$R4/parent/data"
cp "$ROOT/deploy/compose/restore.sh" "$R4/deploy/restore.sh"
echo "DATA_DIR=$R4/parent/data" > "$R4/deploy/.env"; printf 'cp running\n' > "$R4/state"
cat > "$R4/bin/tar" <<FAKE
#!/usr/bin/env bash
case "\$1" in -tzf) echo data/; echo "tar: unexpected EOF" >&2; exit 2 ;; *) echo "EXTRACT \$*" >> "\$STUB_LOG"; exec "$REAL_TAR" "\$@" ;; esac
FAKE
chmod +x "$R4/bin/tar"; : > "$R4/calls.log"; : > "$R4/docker.log"
RC=0; OUT="$(env PATH="$R4/bin:$WORK/bin:$PATH" STUB_LOG="$R4/calls.log" STUB_DOCKER_LOG="$R4/docker.log" STUB_STATE="$R4/state" \
       STUB_SERVICES=$'cp\negress' "$R4/deploy/restore.sh" "$R3/many.tar.gz" 2>&1)" || RC=$?
[ "$RC" != 0 ] || fail "9d: restore went on after a failed listing"
[ ! -s "$R4/docker.log" ] || fail "9d: docker was called after a failed listing"
! grep -q EXTRACT "$R4/calls.log" || fail "9d: extraction started after a failed listing"

# 9b. an empty DATA_DIR= in .env beats the environment's and is refused, nothing is extracted.
R2="$WORK/restore2"; mkdir -p "$R2/deploy" "$R2/parent/data"
cp "$ROOT/deploy/compose/restore.sh" "$R2/deploy/restore.sh"
echo "DATA_DIR=" > "$R2/deploy/.env"
RC=0; OUT="$(env PATH="$WORK/bin:$PATH" STUB_LOG="$R2/calls.log" STUB_DOCKER_LOG="$R2/docker.log" STUB_STATE="$R/state" \
       STUB_SERVICES=$'cp\negress' DATA_DIR="$R2/parent/data" "$R2/deploy/restore.sh" "$R/one.tar.gz" 2>&1)" || RC=$?
[ "$RC" != 0 ] || fail "9b: restore.sh fell back to the environment's DATA_DIR"
[ -z "$(ls -A "$R2/parent/data")" ] || fail "9b: something was extracted"

# 10. The project is the one the stack runs under, not the path's (#7029). ec2-single reaches the
# directory through a `current` link; "@" below is replaced by the case's own directory.
link_run() { # <name> <cp list> <script> <args...>; run as `cd $FROM && ./script`, FROM=current
  local name="$1" list="$2" script="$3"; shift 3
  C="$WORK/$name"; mkdir -p "$C/agent-fleet-1" "$C/data/shared"
  ln -sfn agent-fleet-1 "$C/current"
  cp "$ROOT/deploy/compose/$script" "$C/agent-fleet-1/$script"
  printf '%s\n' "DATA_DIR=$C/data" ${ENV_EXTRA:+"$ENV_EXTRA"} > "$C/agent-fleet-1/.env"; echo db > "$C/data/control-plane.db"
  printf 'cp running\ncaddy running\n' > "$C/state"; : > "$C/calls.log"; : > "$C/docker.log"; : > "$C/docker.log.project"
  RC=0
  OUT="$(cd "$C/${FROM:-current}" && env PATH="$WORK/bin:$PATH" STUB_LOG="$C/calls.log" STUB_DOCKER_LOG="$C/docker.log" STUB_STATE="$C/state" \
         STUB_SERVICES=$'cp\ncaddy' STUB_CP_LIST="${list//@/$C}" OUT_DIR="$C/out" KEEP=0 "./$script" "$@" 2>&1)" || RC=$?
}
# Every state-changing call ran in <project>, and there was at least one stop.
stopped_in() { # <case> <project>
  [ "$RC" = 0 ] || fail "$1: rc=$RC: $OUT"
  grep -q "^$2 stop " "$C/docker.log.project" || fail "$1: no stop in project $2: $(cat "$C/docker.log.project")"
  ! grep -E ' (stop|start) ' "$C/docker.log.project" | grep -vq "^$2 " || fail "$1: stop/start outside project $2"
}
refused() { # <case>: no archive and no service touched
  [ "$RC" != 0 ] || fail "$1: succeeded: $OUT"
  [ "$(archives)" = 0 ] || fail "$1: an archive was written"
  ! grep -Eq ' (stop|start) ' "$C/docker.log.project" || fail "$1: a service was touched"
}
PHYS='running|agentfleet1|@/agent-fleet-1'
LINKED='running|current|@/current'
link_run linkphysical "$PHYS" backup.sh
stopped_in 10 agentfleet1
grep -qF "project agentfleet1: run 'docker compose' in $C/agent-fleet-1" <<<"$OUT" || fail "10: the directory compose runs in is not said: $OUT"
# 10b. a second stack under the other name that is stopped loses to the running one, either way.
link_run linkleftover "exited|current|@/current
$PHYS" backup.sh
stopped_in 10b agentfleet1
link_run physleftover "exited|agentfleet1|@/agent-fleet-1
$LINKED" backup.sh
stopped_in 10b2 current
# 10c. a stack started through the link, run through it and by its physical path.
link_run linkstarted "$LINKED" backup.sh
stopped_in 10c current
[ "$(archives)" = 1 ] || fail "10c: expected one archive"
! grep -qF "run 'docker compose' in" <<<"$OUT" || fail "10c: told to leave the link the stack runs under"
FROM=agent-fleet-1 link_run linkstarted2 "$LINKED" backup.sh
stopped_in 10c2 current
# 10d. both running (what the bug left behind; a restarting one counts): refused.
link_run linkboth "$PHYS
restarting|current|@/current" backup.sh
refused 10d
grep -q "two Compose projects" <<<"$OUT" || fail "10d: no reason: $OUT"
# 10e. both stopped: the one started in the physical directory.
link_run bothstopped "exited|current|@/current
exited|agentfleet1|@/agent-fleet-1" backup.sh
stopped_in 10e agentfleet1
# 10f. a cp container of another directory, or one without a directory label, is not ours.
link_run otherdir "running|other|$WORK
running|unlabelled|
$PHYS" backup.sh
stopped_in 10f agentfleet1
# 10g. docker cannot be asked: no archive, nothing stopped.
STUB_LIST_FAILS=1 link_run listfails "$PHYS" backup.sh
refused 10g
# 10h. an explicit COMPOSE_PROJECT_NAME in .env is left to compose.
ENV_EXTRA='COMPOSE_PROJECT_NAME=mine' link_run explicit "$PHYS
$LINKED" backup.sh
[ "$RC" = 0 ] || fail "10h: rc=$RC: $OUT"
! grep -q '^ps -a --filter' "$C/docker.log" || fail "10h: the project was looked up"
# 10i. restore.sh stops the same stack before it extracts, and refuses two running ones.
mkdir -p "$WORK/linkrestore-src/data"; : > "$WORK/linkrestore-src/data/restored"
"$REAL_TAR" -czf "$WORK/linkrestore.tar.gz" -C "$WORK/linkrestore-src" data
link_run linkrestore "$PHYS" restore.sh "$WORK/linkrestore.tar.gz" --force
stopped_in 10i agentfleet1
link_run linkrestorestarted "$LINKED" restore.sh "$WORK/linkrestore.tar.gz" --force
stopped_in 10i2 current
link_run linkrestoreboth "$PHYS
$LINKED" restore.sh "$WORK/linkrestore.tar.gz" --force
refused 10i3
[ ! -e "$C/data/restored" ] || fail "10i3: extracted over a running stack"

echo "compose backup.sh stub test: ok"
