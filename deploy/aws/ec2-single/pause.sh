#!/usr/bin/env bash
# Agent Fleet — put an ec2-single deployment to sleep without tearing it down, and wake it again.
#
#   deploy/aws/ec2-single/pause.sh --profile <p> --region <r> --stack <s>          # plan only
#   deploy/aws/ec2-single/pause.sh --profile <p> --region <r> --stack <s> --yes    # stop it
#   deploy/aws/ec2-single/pause.sh --profile <p> --region <r> --stack <s> --up     # start it again
#   deploy/aws/ec2-single/pause.sh --profile <p> --region <r> --stack <s> --status
#
# A pause stops Docker Compose on the instance and then the instance itself. What stays is what
# makes the round trip safe: the root and data volumes, the Elastic IP and the DNS record, so
# the Console comes back on the same address, with the same data, when the instance starts and
# agent-fleet-boot.service starts what /srv/agent-fleet/current points at.
#
# The saving is the instance's compute only. Both EBS volumes and the public IPv4 address bill
# while it is stopped (the stack's EIP stays attached). For "as close to $0 as possible" use
# teardown.sh, which takes a snapshot of the data volume first.
#
# Nothing here changes the stack: a stack update could replace the instance (stack-policy.json
# refuses that), and a stopped instance is not drift CloudFormation acts on.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=deploy/aws/ec2-single/lib.sh
. "$HERE/lib.sh"

usage() {
  cat >&2 <<'USAGE'
usage: pause.sh --profile <p> --region <r> [--stack <s>] [--up|--status] [--yes]
  --profile  aws cli profile (this is how a deployment is addressed)
  --region   region of the deployment
  --stack    stack name (default af-single)
  --up       resume: start the instance and wait for the Console to answer
  --status   print what state it is in and what still bills; change nothing
  --yes      actually stop it (without this, the pause only prints the plan)
USAGE
}

PROFILE=""; REGION=""; STACK="af-single"; MODE=down; AF_YES=0
while [ $# -gt 0 ]; do
  case "$1" in
    --profile) PROFILE="${2:?--profile needs a value}"; shift ;;
    --region)  REGION="${2:?--region needs a value}"; shift ;;
    --stack)   STACK="${2:?--stack needs a value}"; shift ;;
    --up)      MODE=up ;;
    --status)  MODE=status ;;
    --yes)     AF_YES=1 ;;
    -h|--help) usage; exit 0 ;;
    *) usage; die_usage "unknown arg: $1" ;;
  esac
  shift
done
if [ -z "$PROFILE" ] || [ -z "$REGION" ]; then usage; exit 2; fi
ec2_init "$PROFILE" "$REGION" "$STACK"

st="$(require_settled_stack)"
case "$st" in
  CREATE_COMPLETE|UPDATE_COMPLETE|UPDATE_ROLLBACK_COMPLETE) ;;
  *) die "$STACK is $st; there is nothing to pause" ;;
esac
pin_stack ""
require_ec2_single
id="$(stack_instance)"
[ -n "$id" ] || die "$STACK has no instance"
fqdn="$(stack_param Fqdn)"
state="$(instance_state "$id")"
account="$("${A[@]}" sts get-caller-identity --query Account --output text 2>/dev/null || echo '?')"
say "==> $MODE $STACK ($fqdn): instance $id is $state, in account $account, region $REGION"

billing() {
  cat >&2 <<'BILL'
Still billed while stopped: the root volume, the data volume and the Elastic IP (public IPv4).
Billed only while running: the instance. For none of it, tear the deployment down.
BILL
}
url="${AF_HEALTH_URL:-https://$fqdn/healthz}"
# wait_console <tries>: until the Console answers ok on its public name.
wait_console() {
  local _
  for _ in $(seq 1 "$1"); do
    ! console_healthy "$url" || return 0
    sleep "$POLL"
  done
  return 1
}

case "$MODE" in
  status)
    billing ;;
  down)
    case "$state" in
      stopped) say "==> already paused"; billing; exit 0 ;;
      running|stopping|pending) ;;
      *) die "$id is $state; nothing to pause" ;;
    esac
    say "plan: stop Docker Compose on $id (Run Command), stop the instance, wait until it is stopped."
    billing
    if [ "$AF_YES" != 1 ]; then say "(plan only: add --yes to pause)"; exit 0; fi
    pause_instance "$id"
    say "==> paused. Bring it back by running the installer with resume (AF_INSTALL_TARGET=ec2-single)." ;;
  up)
    case "$state" in
      stopped)
        say "==> starting $id"
        "${A[@]}" ec2 start-instances --instance-ids "$id" >/dev/null || die "cannot start $id"
        "${A[@]}" ec2 wait instance-running --instance-ids "$id" || die "$id did not reach running; run this again" ;;
      running)
        # A pause cut off after Compose stopped and before the instance did leaves this: running,
        # and no Console. Say so, and start Compose again.
        say "==> $id is already running"
        if ! wait_console 3; then
          say "==> the Console does not answer; starting Docker Compose again"
          run_compose "$id" start && [ "${RUN_RC:-1}" = 0 ] || die "Docker Compose did not start on $id (Run Command exit ${RUN_RC:-?}); look at it: $AWS_SHOWN ssm start-session --target $id"
        fi ;;
      stopping) die "$id is still stopping; run this again once it is stopped" ;;
      pending) ;;
      *) die "$id is $state; cannot resume" ;;
    esac
    say "==> waiting for $url (the boot service mounts the data volume and starts Compose)"
    if wait_console "${AF_EC2_HEALTH_TRIES:-90}"; then say "==> resumed: https://$fqdn"; exit 0; fi
    die "https://$fqdn/healthz does not answer ok yet. Look at the instance: $AWS_SHOWN ssm start-session --target $id, then sudo journalctl -u agent-fleet-boot" ;;
esac
