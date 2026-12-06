#!/usr/bin/env bash
# Agent Fleet — tear an ec2-single deployment down (the executable form of "Delete the stack" in
# guide/operate/aws-ec2-single.md, with a snapshot of the data first).
#
#   deploy/aws/ec2-single/teardown.sh --profile <p> --region <r> --stack <s>          # plan only
#   deploy/aws/ec2-single/teardown.sh --profile <p> --region <r> --stack <s> --yes    # really delete
#
# The order matters:
#
#  1. Stop Docker Compose and the instance. The snapshot is taken of a volume nothing writes to.
#  2. Snapshot the data volume and wait for it. A retained volume cannot be attached to a new
#     stack (the template only builds one from DataSnapshotId), so this snapshot is what a
#     rebuild starts from (AF_INSTALL_DATA_SNAPSHOT=snap-…). --no-snapshot skips it.
#  3. Delete the stack: the instance, its root volume, the Elastic IP (a rebuild gets a new
#     address), the DNS record, the security group and the instance role. The data volume goes
#     with it when Persistence=delete, and stays when it is retain.
#  4. --purge-retained: delete the retained data volume. The snapshot stays; it is the rebuild
#     source, and is deleted by hand (the command is printed).
#  5. --purge-secrets: delete the SSM parameters under the stack's SsmPrefix. Kept by default, so a
#     rebuild in the same account reuses the master key.
#
# What a run learns on the way (the volume, the snapshot, the SSM prefix) is written to a record
# beside the CLI's state, because the stack's outputs are unreadable once it is gone. A run that
# was cut off is run again with the same command: it reads what AWS holds now and carries on.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=deploy/aws/ec2-single/lib.sh
. "$HERE/lib.sh"

usage() {
  cat >&2 <<'USAGE'
usage: teardown.sh --profile <p> --region <r> [--stack <s>] [--yes] [--no-snapshot] [--purge-retained] [--purge-secrets]
  --profile         aws cli profile (this is how a deployment is addressed)
  --region          region of the deployment
  --stack           stack name (default af-single)
  --yes             actually delete (without it: the plan only)
  --no-snapshot     do not snapshot the data volume first. With Persistence=delete the data is lost
  --purge-retained  also delete the data volume that Persistence=retain kept. The snapshot stays
  --purge-secrets   also delete the SSM parameters under the stack's SsmPrefix (master key, cookie
                    secret, IdP client secret). Keep them to rebuild in the same account
USAGE
}

PROFILE=""; REGION=""; STACK="af-single"; AF_YES=0; NO_SNAP=0; PURGE_RETAINED=0; PURGE_SECRETS=0
while [ $# -gt 0 ]; do
  case "$1" in
    --profile) PROFILE="${2:?--profile needs a value}"; shift ;;
    --region)  REGION="${2:?--region needs a value}"; shift ;;
    --stack)   STACK="${2:?--stack needs a value}"; shift ;;
    --yes)     AF_YES=1 ;;
    --no-snapshot)    NO_SNAP=1 ;;
    --purge-retained) PURGE_RETAINED=1 ;;
    --purge-secrets)  PURGE_SECRETS=1 ;;
    -h|--help) usage; exit 0 ;;
    *) usage; die_usage "unknown arg: $1" ;;
  esac
  shift
done
if [ -z "$PROFILE" ] || [ -z "$REGION" ]; then usage; exit 2; fi
ec2_init "$PROFILE" "$REGION" "$STACK"

REC="${AF_DEPLOY_STATE_DIR:-$HOME/.config/agent-fleet/deploy}/ec2-single.$REGION.$STACK.teardown"
# rec_get <key>: a value of the record, empty when there is none.
rec_get() { [ -r "$REC" ] && sed -n "s/^$1=//p" "$REC" | tail -1 || true; }
# rec_set <key> <value>: the record is key=value lines, read back with sed and never sourced.
rec_set() {
  mkdir -p "$(dirname "$REC")"
  { [ ! -r "$REC" ] || grep -v "^$1=" "$REC" || true; printf '%s=%s\n' "$1" "$2"; } > "$REC.tmp"
  mv "$REC.tmp" "$REC"
}

# What is there now. A stack that is gone is carried on only from this script's own record: a
# record alone proves nothing about what is deleted now, but one this script wrote before it
# deleted says which volume and which parameters are left from that very deletion.
while :; do
  st="$(stack_status)"
  [ "$st" = DELETE_IN_PROGRESS ] || break
  say "==> $STACK is being deleted; waiting"; sleep "$POLL"
done
case "$st" in
  "")
    [ -r "$REC" ] || die "stack $STACK does not exist in region $REGION, and no teardown of it is waiting to be finished here"
    say "==> $STACK is gone; carrying on with the teardown an earlier run began" ;;
  *_IN_PROGRESS) die "$STACK is $st (a deploy is still going on AWS); run this again once it settles" ;;
esac

if [ -n "$st" ]; then
  fqdn="$(stack_param Fqdn)"
  persistence="$(stack_param Persistence)"; persistence="${persistence:-retain}"
  ssm_prefix="$(stack_param SsmPrefix)"
  vol="$(stack_output DataVolumeId)"
  id="$(stack_instance)"
else
  fqdn="$(rec_get fqdn)"; persistence="$(rec_get persistence)"; ssm_prefix="$(rec_get ssm_prefix)"
  vol="$(rec_get volume)"; id=""
fi
snap="$(rec_get snapshot)"
[ -n "$fqdn" ] || die "no FQDN for $STACK; nothing was changed"
account="$("${A[@]}" sts get-caller-identity --query Account --output text 2>/dev/null || echo '?')"
say "==> teardown $fqdn ($STACK) in account $account, region $REGION"

# The plan.
{
  echo "plan:"
  if [ -n "$st" ]; then
    [ -z "$id" ] || echo "  1. stop Docker Compose and the instance $id ($(instance_state "$id"))"
  fi
  if [ -z "$vol" ]; then echo "  2. no data volume to snapshot"
  elif [ -n "$snap" ]; then echo "  2. the data volume $vol was snapshotted as $snap"
  elif [ "$NO_SNAP" = 1 ]; then echo "  2. no snapshot of $vol (--no-snapshot)"
  else echo "  2. snapshot the data volume $vol, and wait for it"; fi
  [ -z "$st" ] || echo "  3. delete stack $STACK: the instance, its root volume, the Elastic IP, the DNS record for $fqdn"
  if [ "$persistence" = delete ]; then
    echo "     Persistence=delete: the data volume is deleted with the stack"
  elif [ "$PURGE_RETAINED" = 1 ]; then echo "  4. delete the retained data volume ${vol:-?} (--purge-retained)"
  else echo "  4. the data volume ${vol:-?} is kept (Persistence=retain); it bills until deleted (--purge-retained)"; fi
  if [ "$PURGE_SECRETS" = 1 ]; then echo "  5. delete the SSM parameters under ${ssm_prefix:-(none)} (--purge-secrets)"
  else echo "  5. the SSM parameters under ${ssm_prefix:-(none)} are kept (--purge-secrets deletes them)"; fi
  if [ "$persistence" = delete ] && [ "$NO_SNAP" = 1 ] && [ -z "$snap" ]; then
    echo "  ⚠ Persistence=delete and no snapshot: the data is lost for good"
  fi
  echo "  The Elastic IP goes with the stack: a rebuild is served from a new address."
} >&2
if [ "$AF_YES" != 1 ]; then say "(plan only: add --yes to delete)"; exit 0; fi

rec_set fqdn "$fqdn"; rec_set persistence "$persistence"; rec_set ssm_prefix "$ssm_prefix"; rec_set volume "$vol"

# 1-2. Quiet the instance, then snapshot.
if [ -n "$st" ] && [ -n "$id" ]; then
  case "$(instance_state "$id")" in terminated|shutting-down) ;; *) pause_instance "$id" ;; esac
fi
if [ -n "$vol" ] && [ "$NO_SNAP" = 0 ] && [ -z "$snap" ]; then
  snap="$("${A[@]}" ec2 create-snapshot --volume-id "$vol" \
    --description "agent-fleet $STACK final snapshot before teardown" \
    --tag-specifications "ResourceType=snapshot,Tags=[{Key=Name,Value=agent-fleet-$STACK-final},{Key=agent-fleet:stack,Value=$STACK}]" \
    --query SnapshotId --output text)" || die "cannot snapshot $vol; nothing was deleted"
  rec_set snapshot "$snap"
  say "==> snapshot $snap of $vol started"
fi
if [ -n "$snap" ]; then
  # `wait` gives up after 10 minutes, and the first snapshot of a large volume can take longer.
  for _ in $(seq 1 12); do
    "${A[@]}" ec2 wait snapshot-completed --snapshot-ids "$snap" 2>/dev/null && break
  done
  [ "$("${A[@]}" ec2 describe-snapshots --snapshot-ids "$snap" --query 'Snapshots[0].State' --output text)" = completed ] \
    || die "snapshot $snap is not completed yet; nothing was deleted. Run this again"
  say "==> snapshot $snap is completed"
fi

# 3. The stack.
if [ -n "$st" ]; then
  say "==> deleting stack $STACK"
  "${A[@]}" cloudformation delete-stack --stack-name "$STACK" || die "cannot delete $STACK"
  "${A[@]}" cloudformation wait stack-delete-complete --stack-name "$STACK" \
    || die "the deletion of $STACK did not complete (the CloudFormation console has the failed resource). Run this again"
  say "==> stack $STACK deleted"
fi

# 4. The retained volume.
if [ "$persistence" = retain ] && [ "$PURGE_RETAINED" = 1 ] && [ -n "$vol" ]; then
  if out="$("${A[@]}" ec2 delete-volume --volume-id "$vol" 2>&1)"; then say "==> volume $vol deleted"
  else
    case "$out" in *InvalidVolume.NotFound*) say "==> volume $vol is already gone" ;; *) die "cannot delete volume $vol: $out. Run this again" ;; esac
  fi
fi

# 5. The secrets.
if [ "$PURGE_SECRETS" = 1 ]; then
  case "$ssm_prefix" in
    /agent-fleet/?*)
      names="$("${A[@]}" ssm get-parameters-by-path --path "$ssm_prefix" --recursive --query 'Parameters[].Name' --output text)" \
        || die "cannot list $ssm_prefix"
      # shellcheck disable=SC2086
      set -- $names
      while [ $# -gt 0 ]; do
        batch=("${@:1:10}"); shift "$(( $# < 10 ? $# : 10 ))"
        "${A[@]}" ssm delete-parameters --names "${batch[@]}" >/dev/null || die "cannot delete parameters under $ssm_prefix"
      done
      say "==> parameters under $ssm_prefix deleted" ;;
    *) say "==> SsmPrefix '$ssm_prefix' is not under /agent-fleet/; the parameters are left alone" ;;
  esac
fi

rm -f "$REC"
say "==> torn down."
if [ -n "$snap" ]; then
  say "    Rebuild from the data: AF_INSTALL_TARGET=ec2-single AF_INSTALL_STACK_PREFIX=$STACK AF_INSTALL_FQDN=$fqdn AF_INSTALL_DATA_SNAPSHOT=$snap, run the installer."
  say "    Delete the snapshot when it is no longer needed: ${A[*]} ec2 delete-snapshot --snapshot-id $snap"
fi
