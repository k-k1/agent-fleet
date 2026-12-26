#!/usr/bin/env bash
# Runs independent test commands several at a time and fails when any of them fails.
#
# Usage: scripts/run-parallel.sh JOBS COMMAND...
#   Each COMMAND is one string for bash. Its output is held back and printed in one piece when it
#   ends, under a "== COMMAND" line, so that the logs of two commands never mix. Every command
#   runs even after one failed; the failed ones are listed at the end.
#
# It polls instead of using `wait -n`, which the bash 3.2 of macOS lacks.
set -uo pipefail

if [ $# -lt 2 ] || ! [[ $1 =~ ^[1-9][0-9]*$ ]]; then
  echo "usage: run-parallel.sh JOBS COMMAND..." >&2
  exit 2
fi
max=$1; shift
cmds=("$@")
total=$#
out=$(mktemp -d) || exit 1
trap 'rm -rf "$out"' EXIT

printed=()
failed=()

# one N: runs command N. The status file is written last, so a non-empty one means the log is
# complete.
one() {
  local start=$SECONDS rc
  bash -c "${cmds[$1]}" >"$out/$1.log" 2>&1 </dev/null
  rc=$?
  echo "$rc $((SECONDS - start))" >"$out/$1.rc"
}

# report N: prints command N's output and notes a failure. Without a status file the wrapper died,
# which is a failure too.
report() {
  local rc=none secs=?
  [ ! -s "$out/$1.rc" ] || read -r rc secs <"$out/$1.rc"
  printed[$1]=1
  printf '== %s (%ss)\n' "${cmds[$1]}" "$secs"
  cat "$out/$1.log"
  if [ "$rc" != 0 ]; then
    printf '== FAILED (exit %s): %s\n' "$rc" "${cmds[$1]}"
    failed+=("${cmds[$1]}")
  fi
}

# report_ended: reports every started command that has ended since the last call.
started=0
report_ended() {
  local i
  for ((i = 0; i < started; i++)); do
    if [ -z "${printed[$i]:-}" ] && [ -s "$out/$i.rc" ]; then report "$i"; fi
  done
}

while [ "$started" -lt "$total" ]; do
  if [ "$(jobs -rp | wc -l)" -lt "$max" ]; then
    one "$started" &
    started=$((started + 1))
  else
    sleep 0.2
  fi
  report_ended
done
while [ "$(jobs -rp | wc -l)" -gt 0 ]; do
  sleep 0.2
  report_ended
done
wait
for ((i = 0; i < total; i++)); do
  [ -n "${printed[$i]:-}" ] || report "$i"
done

if [ ${#failed[@]} -gt 0 ]; then
  printf '\nrun-parallel: %d of %d FAILED:\n' "${#failed[@]}" "$total"
  printf '  %s\n' "${failed[@]}"
  exit 1
fi
printf '\nrun-parallel: all %d passed\n' "$total"
