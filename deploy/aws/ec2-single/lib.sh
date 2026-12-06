# shellcheck shell=bash
# shellcheck disable=SC2034,SC2016 # variables are read by the sourcing scripts; the remote script and the JSON are single-quoted on purpose
# Shared helpers of pause.sh and teardown.sh (sourced, never run). They address one ec2-single
# stack by profile, region and stack name, as the ECS scripts do, and read everything else from
# the stack, so a run needs no record of its own beyond what teardown.sh writes.

say() { printf '%s\n' "$*" >&2; }
die() { echo "ERROR: $*" >&2; exit 1; }
die_usage() { echo "ERROR: $*" >&2; exit 2; }

# ec2_init <profile> <region> <stack>: sets A, the aws command every call goes through. SREF is
# what stack calls address: the name until pin_stack replaces it with the stack's ID, after which
# a stack of the same name built meanwhile is never read or deleted by mistake.
ec2_init() {
  PROFILE="$1" REGION="$2" STACK="$3"
  command -v aws >/dev/null 2>&1 || die "aws is not installed"
  A=(aws --profile "$PROFILE" --region "$REGION")
  SREF="$STACK" STACK_ID=""
  POLL="${AF_EC2_POLL_SEC:-10}"
  # What to print for a command the user runs in their own shell (the installer sets it, with
  # the config files of the CloudShell profile).
  if [ -n "${AF_AWS_SHOWN:-}" ]; then AWS_SHOWN="$AF_AWS_SHOWN"
  else printf -v AWS_SHOWN 'aws --profile %q --region %q' "$PROFILE" "$REGION"; fi
}

# stack_status: its status, nothing when it does not exist or is DELETE_COMPLETE. Only
# CloudFormation's "does not exist" means absent; any other failure stops, because a throttled
# read taken for "no stack" would report a live deployment as gone.
stack_status() {
  local out
  if out="$("${A[@]}" cloudformation describe-stacks --stack-name "$SREF" --query 'Stacks[0].StackStatus' --output text 2>&1)"; then
    [ "$out" = DELETE_COMPLETE ] || printf '%s' "$out"
  else
    case "$out" in *ValidationError*"does not exist"*) ;; *) die "cannot read stack $STACK: $out" ;; esac
  fi
}
# pin_stack [expected-id]: from here on every stack call goes to this very stack, waits for a
# deletion included. Nothing happens when the stack does not exist. An expected ID (the one the
# caller was shown) that is not the stack's stops the run.
pin_stack() {
  local out
  if out="$("${A[@]}" cloudformation describe-stacks --stack-name "$STACK" --query 'Stacks[0].StackId' --output text 2>&1)"; then
    [ -z "${1:-}" ] || [ "$1" = "$out" ] || die "$STACK is not the stack that was shown (it was replaced meanwhile); nothing was changed. Run this again to see the new plan"
    STACK_ID="$out" SREF="$out"
  else
    case "$out" in *ValidationError*"does not exist"*) ;; *) die "cannot read the ID of stack $STACK: $out" ;; esac
  fi
}
# stack_param <key>: a parameter's value; empty when the stack has none (a manual stack leaves
# several empty).
stack_param() {
  local out
  out="$("${A[@]}" cloudformation describe-stacks --stack-name "$SREF" \
    --query "Stacks[0].Parameters[?ParameterKey=='$1'].ParameterValue" --output text 2>&1)" \
    || die "cannot read $1 of stack $STACK: $out"
  case "$out" in None) out="" ;; esac
  printf '%s' "$out"
}
# require_ec2_single: the stack is one of this template's. The names are the template's own
# parameters, which a stack has from its first moment (its resources may not exist yet), and no
# other stack of the deployment has them: an ECS stack named by mistake is refused here.
require_ec2_single() {
  local keys k
  keys="$("${A[@]}" cloudformation describe-stacks --stack-name "$SREF" --query 'Stacks[0].Parameters[].ParameterKey' --output text 2>&1)" \
    || die "cannot read the parameters of stack $STACK: $keys"
  for k in Persistence DataVolumeSizeGb LatestUbuntuAmi SsmPrefix; do
    case " ${keys//$'\t'/ } " in *" $k "*) ;; *) die "stack $STACK is not an ec2-single stack (it has no $k parameter); nothing was changed" ;; esac
  done
}
# stack_resource <logical id>: its physical ID, empty when the stack has no such resource yet.
stack_resource() {
  local out
  if out="$("${A[@]}" cloudformation describe-stack-resource --stack-name "$SREF" --logical-resource-id "$1" \
        --query StackResourceDetail.PhysicalResourceId --output text 2>&1)"; then
    case "$out" in None) ;; *) printf '%s' "$out" ;; esac
  else
    case "$out" in *ValidationError*) ;; *) die "cannot read $1 of $STACK: $out" ;; esac
  fi
}
stack_instance() { local o; o="$(stack_resource Instance)"; case "$o" in i-*) printf '%s' "$o" ;; esac; }
# stack_data_volume: the data volume's ID when EC2 has it (the stack's outputs are not enough: a
# create that failed late has the volume and no outputs, and a deleted one has the ID and no
# volume).
stack_data_volume() {
  local o
  o="$(stack_resource DataVolume)"
  case "$o" in vol-*) if volume_exists "$o"; then printf '%s' "$o"; fi ;; esac
}
# volume_exists <id>: whether EC2 has it. "Not found" is an answer; any other failure stops.
# The answer is read from stdout alone, so a warning on stderr cannot turn "there" into "gone"; a
# success that does not name the volume is not an answer.
volume_exists() {
  local out err rc=0 e
  e="$(mktemp)"
  out="$("${A[@]}" ec2 describe-volumes --volume-ids "$1" --query 'Volumes[0].VolumeId' --output text 2>"$e")" || rc=$?
  err="$(cat "$e")"; rm -f "$e"
  if [ "$rc" = 0 ]; then
    [ "$out" = "$1" ] || die "unexpected answer when looking for volume $1: '$out'"
  else
    case "$err" in *InvalidVolume.NotFound*) return 1 ;; *) die "cannot read volume $1: $err" ;; esac
  fi
}
# instance_state <id>: pending, running, stopping, stopped, shutting-down or terminated; gone
# when EC2 no longer knows it (a terminated instance is forgotten after about an hour).
instance_state() {
  local out
  if out="$("${A[@]}" ec2 describe-instances --instance-ids "$1" --query 'Reservations[0].Instances[0].State.Name' --output text 2>&1)"; then
    printf '%s' "$out"
  else
    case "$out" in *InvalidInstanceID.NotFound*) printf gone ;; *) die "cannot read the state of $1: $out" ;; esac
  fi
}

# require_settled_stack: the stack is there and settled; prints its status. A deploy still going
# stops the run: it can replace or move the instance.
require_settled_stack() {
  local st
  st="$(stack_status)"
  case "$st" in
    "") die "stack $STACK does not exist in region $REGION" ;;
    *_IN_PROGRESS) die "$STACK is $st (a deploy or a deletion is still going on AWS); run this again once it settles" ;;
  esac
  printf '%s' "$st"
}

# console_healthy <url>: the Console answers 200 and ok, as the installer's own check does. A
# file:// URL (testing) has no status.
console_healthy() {
  local body code
  body="$(curl -sS --max-time 10 -w '\n%{http_code}' "$1" 2>/dev/null)" || return 1
  code="${body##*$'\n'}"; body="$(printf '%s' "${body%$'\n'*}")"
  case "$1" in file://*) code=200 ;; esac
  [ "$code" = 200 ] && [ "$body" = ok ]
}

# The script that runs on the instance. It enters the deployment the way the installer's helper
# does (the real directory: compose names the project after it, and through the link it would be
# "current"), keeps the compose files the stack was started with, and takes the host's installer
# lock so it never runs beside an upgrade.
REMOTE_COMPOSE='set -u
exec 9>/run/agent-fleet-installer.lock
flock -n 9 || { echo "another installer command is running on this host"; exit 7; }
[ -f /srv/agent-fleet/current/.env ] || { echo "no deployment at /srv/agent-fleet/current"; exit 4; }
cd -P /srv/agent-fleet/current
q="$(printf "\047")"
envv() {
  local v
  v="$(sed -n -E "s/^[[:space:]]*(export[[:space:]]+)?$1=//p" .env | tail -n 1)"
  v="${v#"${v%%[![:space:]]*}"}"
  case "$v" in
    \"*\"*) v="${v#\"}"; v="${v%%\"*}" ;;
    "$q"*"$q"*) v="${v#"$q"}"; v="${v%%"$q"*}" ;;
    *) v="${v%%[[:space:]]#*}"; v="${v%"${v##*[![:space:]]}"}" ;;
  esac
  printf "%s" "$v"
}
if [ -z "${COMPOSE_FILE:-}" ] && [ -z "$(envv COMPOSE_FILE)" ]; then
  id="$(docker compose ps -a -q cp 2>/dev/null | head -1)"
  if [ -n "$id" ]; then
    cf="$(docker inspect -f "{{ index .Config.Labels \"com.docker.compose.project.config_files\" }}" "$id")" || exit 1
    case "$cf" in *,*) COMPOSE_FILE="${cf//,/:}"; export COMPOSE_FILE ;; esac
  fi
fi
case "$MODE" in
  stop) docker compose stop -t 120 </dev/null ;;
  start) docker compose up -d </dev/null ;;
esac'

# run_compose <instance> <stop|start>: run it on the instance and wait. Sets RUN_RC; the output
# goes to the terminal. Returns 0 when the command ran to its end (check RUN_RC), 1 when it could
# not be sent or did not end in time.
run_compose() {
  local id="$1" b64 d cid res st="" code=""
  b64="$(printf 'MODE=%q\n%s\n' "$2" "$REMOTE_COMPOSE" | base64 -w0)"
  d="$(mktemp -d)"
  printf '{"commands":["f=$(mktemp /root/af-compose.XXXXXX) && echo %s | base64 -d > $f && bash $f; rc=$?; rm -f $f; exit $rc"],"executionTimeout":["900"]}' "$b64" > "$d/p.json"
  cid="$("${A[@]}" ssm send-command --instance-ids "$id" --document-name AWS-RunShellScript \
    --comment "agent-fleet compose-$2" --parameters "file://$d/p.json" --query Command.CommandId --output text 2>&1)" \
    || { rm -rf "$d"; say "==> cannot send the $2 command to $id: $cid"; return 1; }
  rm -rf "$d"
  say "==> docker compose $2 on $id (Run Command $cid)"
  for _ in $(seq 1 180); do
    sleep "$POLL"
    res="$("${A[@]}" ssm get-command-invocation --command-id "$cid" --instance-id "$id" \
      --query '[Status,ResponseCode]' --output text 2>/dev/null)" || continue
    read -r st code <<< "$res"
    case "$st" in Pending|InProgress|Delayed|Cancelling) ;; *) break ;; esac
  done
  # Only a command that ran to its end has a result worth reading (Cancelled and TimedOut do not).
  case "$st" in Success|Failed) ;; *) say "==> the $2 command $cid ended $st (or has not ended); follow it in the Systems Manager console"; return 1 ;; esac
  RUN_RC="$code"; [ "$st" = Success ] || [ "$RUN_RC" != 0 ] || RUN_RC=1
  "${A[@]}" ssm get-command-invocation --command-id "$cid" --instance-id "$id" \
    --query StandardOutputContent --output text 2>/dev/null >&2 || true
  return 0
}

# stop_compose <instance>: stop Compose before the instance does, so a database that is told to
# stop finishes its writes. A host busy with an upgrade (exit 7) stops the run. Any other failure
# is a warning, not a reason to leave the instance running: the caller asked for it to stop.
stop_compose() {
  local id="$1" ping
  # A failed query is not "offline": nothing is stopped without knowing.
  ping="$("${A[@]}" ssm describe-instance-information --filters "Key=InstanceIds,Values=$id" \
    --query 'InstanceInformationList[0].PingStatus' --output text 2>&1)" \
    || die "cannot read the SSM state of $id: $ping. Nothing was stopped"
  if [ "$ping" != Online ]; then
    say "==> the SSM agent on $id is not online; stopping the instance without stopping Docker Compose first"
    return 0
  fi
  # Not knowing how the command ended could mean an upgrade holds the host (exit 7): the instance
  # is not stopped under it.
  run_compose "$id" stop || die "could not confirm that Docker Compose stopped on $id; nothing was stopped. Run this again"
  [ "${RUN_RC:-0}" != 7 ] || die "another installer command (an upgrade?) is running on $id; nothing was stopped. Run this again once it has ended"
  [ "${RUN_RC:-0}" = 0 ] || say "==> Docker Compose did not stop cleanly (exit $RUN_RC); the instance is stopped anyway"
}

# pause_instance <id>: Compose, then the instance, until it is stopped. Idempotent: a stopped
# instance is left as it is, a stopping one is waited for.
pause_instance() {
  local id="$1" s
  s="$(instance_state "$id")"
  case "$s" in
    stopped) say "==> $id is already stopped"; return 0 ;;
    stopping) ;;
    running) stop_compose "$id"; "${A[@]}" ec2 stop-instances --instance-ids "$id" >/dev/null || die "cannot stop $id" ;;
    pending) die "$id is still starting; run this again once it is running" ;;
    *) die "$id is $s; nothing to stop" ;;
  esac
  say "==> waiting for $id to stop"
  "${A[@]}" ec2 wait instance-stopped --instance-ids "$id" || die "$id did not reach stopped; run this again"
}
