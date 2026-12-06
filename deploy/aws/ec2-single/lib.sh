# shellcheck shell=bash
# Shared helpers of pause.sh and teardown.sh (sourced, never run). They address one ec2-single
# stack by profile, region and stack name, as the ECS scripts do, and read everything else from
# the stack, so a run needs no record of its own.

say() { printf '%s\n' "$*" >&2; }
die() { echo "ERROR: $*" >&2; exit 1; }
die_usage() { echo "ERROR: $*" >&2; exit 2; }

# ec2_init <profile> <region> <stack>: sets A, the aws command every call goes through.
ec2_init() {
  PROFILE="$1" REGION="$2" STACK="$3"
  command -v aws >/dev/null 2>&1 || die "aws is not installed"
  A=(aws --profile "$PROFILE" --region "$REGION")
  POLL="${AF_EC2_POLL_SEC:-10}"
}

# stack_status: its status, nothing when it does not exist. Only CloudFormation's "does not exist"
# means absent; any other failure stops, because a throttled read taken for "no stack" would
# report a live deployment as gone.
stack_status() {
  local out
  if out="$("${A[@]}" cloudformation describe-stacks --stack-name "$STACK" --query 'Stacks[0].StackStatus' --output text 2>&1)"; then
    printf '%s' "$out"
  else
    case "$out" in *ValidationError*"does not exist"*) ;; *) die "cannot read stack $STACK: $out" ;; esac
  fi
}
# stack_param <key>: a parameter's value; empty when the stack has none (a manual stack leaves
# several empty).
stack_param() {
  local out
  out="$("${A[@]}" cloudformation describe-stacks --stack-name "$STACK" \
    --query "Stacks[0].Parameters[?ParameterKey=='$1'].ParameterValue" --output text 2>&1)" \
    || die "cannot read $1 of stack $STACK: $out"
  case "$out" in None) out="" ;; esac
  printf '%s' "$out"
}
stack_output() {
  local out
  out="$("${A[@]}" cloudformation describe-stacks --stack-name "$STACK" \
    --query "Stacks[0].Outputs[?OutputKey=='$1'].OutputValue" --output text 2>&1)" \
    || die "cannot read output $1 of stack $STACK: $out"
  case "$out" in None) out="" ;; esac
  printf '%s' "$out"
}
# stack_instance: the instance's ID, empty when the stack has none (a create that rolled back).
stack_instance() {
  local out
  if out="$("${A[@]}" cloudformation describe-stack-resource --stack-name "$STACK" --logical-resource-id Instance \
        --query StackResourceDetail.PhysicalResourceId --output text 2>&1)"; then
    case "$out" in i-*) printf '%s' "$out" ;; esac
  else
    case "$out" in *ValidationError*) ;; *) die "cannot read the instance of $STACK: $out" ;; esac
  fi
}
# instance_state <id>: pending, running, stopping, stopped, shutting-down or terminated.
instance_state() {
  local out
  out="$("${A[@]}" ec2 describe-instances --instance-ids "$1" --query 'Reservations[0].Instances[0].State.Name' --output text 2>&1)" \
    || die "cannot read the state of $1: $out"
  printf '%s' "$out"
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

# stop_compose <instance>: ask the Control Plane and everything beside it to stop before the
# instance does. Best effort: the OS shutdown stops the containers too, but a database that is
# told to stop has its writes finished first, and a stop that took longer than the shutdown's
# grace period is not left to chance. A failure is a warning, not a reason to leave the instance
# running: the caller asked for it to stop.
stop_compose() {
  local id="$1" ping cid res st code
  ping="$("${A[@]}" ssm describe-instance-information --filters "Key=InstanceIds,Values=$id" \
    --query 'InstanceInformationList[0].PingStatus' --output text 2>/dev/null || true)"
  if [ "$ping" != Online ]; then
    say "==> the SSM agent on $id is not online; stopping the instance without stopping Docker Compose first"
    return 0
  fi
  cid="$("${A[@]}" ssm send-command --instance-ids "$id" --document-name AWS-RunShellScript \
    --comment "agent-fleet pause" \
    --parameters '{"commands":["cd /srv/agent-fleet/current && docker compose stop -t 120"],"executionTimeout":["600"]}' \
    --query Command.CommandId --output text 2>&1)" || { say "==> cannot send the stop command to $id ($cid); stopping the instance anyway"; return 0; }
  say "==> stopping Docker Compose on $id (Run Command $cid)"
  st=""
  for _ in $(seq 1 120); do
    sleep "$POLL"
    res="$("${A[@]}" ssm get-command-invocation --command-id "$cid" --instance-id "$id" \
      --query '[Status,ResponseCode]' --output text 2>/dev/null)" || continue
    read -r st code <<< "$res"
    case "$st" in Pending|InProgress|Delayed) ;; *) break ;; esac
  done
  [ "$st" = Success ] || say "==> Docker Compose did not report a clean stop (${st:-no answer}, exit ${code:-?}); the instance is stopped anyway"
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
