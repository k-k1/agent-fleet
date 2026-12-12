#!/usr/bin/env bash
# Agent Fleet — tear an ec2-single deployment down (the executable form of "Delete the stack" in
# guide/operate/aws-ec2-single.md, with a snapshot of the data first).
#
#   deploy/aws/ec2-single/teardown.sh --profile <p> --region <r> --stack <s>          # plan only
#   deploy/aws/ec2-single/teardown.sh --profile <p> --region <r> --stack <s> --yes    # really delete
#
# The order matters:
#
#  1. Stop Docker Compose and the instance, so the snapshot is of a volume nothing writes to.
#  2. Snapshot the data volume and wait until it is completed and is of this volume. A retained
#     volume cannot be attached to a new stack (the template builds one only from DataSnapshotId),
#     so this snapshot is what a rebuild starts from. --no-snapshot skips it.
#  3. Delete the stack, addressed by its ID: the instance, its root volume, the Elastic IP (a
#     rebuild gets a new address), the DNS record, the security group and the instance role. The
#     data volume goes with it when Persistence=delete and stays when it is retain.
#  4. --purge-retained: delete the retained data volume. The snapshot stays; it is the rebuild
#     source.
#  5. --purge-secrets: delete the SSM parameters that were under /agent-fleet/<stack>/ when the
#     teardown began. Kept by default, so a rebuild in the same account reuses the master key.
#
# A record beside the CLI's state (one file per region and stack, written before anything is
# changed) holds the stack's ID, the volume, the snapshot and the parameter names, because the
# stack is unreadable once it is gone. A run that was cut off is run again with the same command.
# The record is bound to one stack by its ID and one account: a record of another deployment of the
# same name stops the run, and a snapshot is reused only after delete-stack was issued (until then
# the volume can still change, so a live stack is snapshotted afresh).
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=deploy/aws/ec2-single/lib.sh
. "$HERE/lib.sh"

usage() {
  cat >&2 <<'USAGE'
usage: teardown.sh --profile <p> --region <r> [--stack <s>] [--stack-id <id>] [--yes] [--no-snapshot] [--purge-retained] [--purge-secrets]
  --profile         aws cli profile (this is how a deployment is addressed)
  --region          region of the deployment
  --stack           stack name (default af-single)
  --stack-id        the stack's ID the caller showed its user: another stack of that name stops the run
  --yes             actually delete (without it: the plan only)
  --no-snapshot     do not snapshot the data volume first. With Persistence=delete the data is lost
  --purge-retained  also delete the data volume that Persistence=retain kept. The snapshot stays.
                    Refused together with --no-snapshot: that would delete the only copy
  --purge-secrets   also delete the SSM parameters under /agent-fleet/<stack>/ (master key, cookie
                    secret, IdP client secret). Keep them to rebuild in the same account
USAGE
}

PROFILE=""; REGION=""; STACK="af-single"; EXPECT_ID=""; AF_YES=0; NO_SNAP=0; PURGE_RETAINED=0; PURGE_SECRETS=0
while [ $# -gt 0 ]; do
  case "$1" in
    --profile)  PROFILE="${2:?--profile needs a value}"; shift ;;
    --region)   REGION="${2:?--region needs a value}"; shift ;;
    --stack)    STACK="${2:?--stack needs a value}"; shift ;;
    --stack-id) EXPECT_ID="${2:?--stack-id needs a value}"; shift ;;
    --yes)      AF_YES=1 ;;
    --no-snapshot)    NO_SNAP=1 ;;
    --purge-retained) PURGE_RETAINED=1 ;;
    --purge-secrets)  PURGE_SECRETS=1 ;;
    -h|--help) usage; exit 0 ;;
    *) usage; die_usage "unknown arg: $1" ;;
  esac
  shift
done
if [ -z "$PROFILE" ] || [ -z "$REGION" ]; then usage; exit 2; fi
[ "$NO_SNAP" = 0 ] || [ "$PURGE_RETAINED" = 0 ] \
  || die_usage "--no-snapshot and --purge-retained together would delete the only copy of the data. Take the snapshot, or delete the volume by hand"
ec2_init "$PROFILE" "$REGION" "$STACK"
account="$("${A[@]}" sts get-caller-identity --query Account --output text 2>&1)" || die "the AWS credentials of profile $PROFILE do not work: $account"

REC="${AF_DEPLOY_STATE_DIR:-$HOME/.config/agent-fleet/deploy}/ec2-single.$REGION.$STACK.teardown"
mkdir -p "$(dirname "$REC")"
# Two runs of one teardown would mix their records and snapshot twice.
if command -v flock >/dev/null 2>&1; then
  exec 8> "$REC.lock"
  flock -n 8 || die "another teardown of $STACK is running here"
fi
# rec_get <key>: a value of the record, empty when there is none.
rec_get() { if [ -r "$REC" ]; then sed -n "s/^$1=//p" "$REC" | tail -1; fi; }
# rec_put <key> <value>: the record is key=value lines, read back with sed and never sourced; the
# new file replaces the old in one rename.
rec_put() {
  local t
  t="$(mktemp "$REC.XXXXXX")"
  { if [ -r "$REC" ]; then grep -v "^$1=" "$REC" || true; fi; printf '%s=%s\n' "$1" "$2"; } > "$t"
  mv "$t" "$REC"
}
rec_del() { [ ! -r "$REC" ] || rec_put "$1" ""; }

# What is there now. The stack is pinned by its ID before anything else, the wait for a deletion
# in progress included, so a stack of the same name built meanwhile is never the one that is
# waited for and then deleted. A stack that is gone is carried on only from this script's own
# record, and only when the record proves that a deletion of that very stack was accepted.
pin_stack "$EXPECT_ID"
while :; do
  st="$(stack_status)"
  [ "$st" = DELETE_IN_PROGRESS ] || break
  say "==> $STACK is being deleted; waiting"; sleep "$POLL"
done
rec_stack="$(rec_get stack_id)"
case "$st" in
  "")
    { [ -n "$rec_stack" ] && [ "$(rec_get account)" = "$account" ]; } \
      || die "stack $STACK does not exist in region $REGION, and no teardown of it is waiting to be finished here"
    { [ -z "$STACK_ID" ] || [ "$STACK_ID" = "$rec_stack" ]; } \
      || die "$REC belongs to another deployment named $STACK (stack $rec_stack). Remove that file if it is stale, and run this again"
    # The caller was shown one stack; a record of another is not carried on for it.
    [ -z "$EXPECT_ID" ] || [ "$EXPECT_ID" = "$rec_stack" ] \
      || die "$STACK is not the stack that was shown (the record is of $rec_stack); nothing was changed"
    [ "$(rec_get deleting)" = "$rec_stack" ] \
      || die "stack $STACK is gone, but the record shows that this teardown never had its deletion accepted (its snapshot, if any: '$(rec_get snapshot)'): something else deleted it. Nothing is deleted from a record alone. Remove $REC, and delete what is left by hand (guide: Remove retained data and secrets)"
    STACK_ID="$rec_stack"
    say "==> $STACK is gone; carrying on with the teardown an earlier run began" ;;
  *_IN_PROGRESS) die "$STACK is $st (a deploy is still going on AWS); run this again once it settles" ;;
esac
# A stack that appeared after the ID was looked up is not the one that was pinned.
{ [ -z "$st" ] || [ -n "$STACK_ID" ]; } || die "$STACK appeared while this run started; nothing was changed. Run this again to see the plan"

rec_vol="$(rec_get volume)"
if [ -n "$st" ]; then
  require_ec2_single
  [ -z "$rec_stack" ] || [ "$rec_stack" = "$STACK_ID" ] \
    || die "$REC belongs to an earlier deployment named $STACK (stack $rec_stack). Remove that file if it is stale, and run this again"
  fqdn="$(stack_param Fqdn)"
  persistence="$(stack_param Persistence)"; persistence="${persistence:-retain}"
  ssm_prefix="$(stack_param SsmPrefix)"
  itype="$(stack_param InstanceType)"
  vol="$(stack_data_volume)"
  id="$(stack_instance)"
else
  fqdn="$(rec_get fqdn)"; persistence="$(rec_get persistence)"; ssm_prefix="$(rec_get ssm_prefix)"
  itype="$(rec_get instance_type)"
  vol="$rec_vol"; id=""
  if [ -n "$vol" ] && ! volume_exists "$vol"; then vol=""; fi
fi
[ -n "$fqdn" ] || die "no FQDN for $STACK; nothing was changed"
# Only the parameters the installer wrote for this very stack: anything else under another or a
# shared path belongs to something this script does not know.
want_prefix="/agent-fleet/$STACK"
if [ "$PURGE_SECRETS" = 1 ] && [ -n "$ssm_prefix" ] && [ "$ssm_prefix" != "$want_prefix" ]; then
  die "SsmPrefix of $STACK is '$ssm_prefix', not $want_prefix; --purge-secrets would delete parameters this deployment may share. Nothing was changed"
fi
istate=""; [ -z "$id" ] || istate="$(instance_state "$id")"
say "==> teardown $fqdn ($STACK, $STACK_ID) in account $account, region $REGION"

# A recorded snapshot is final only when a deletion was accepted and the volume is gone. A volume
# that is still there can have been written to since: by an instance started after a failed
# deletion (DELETE_FAILED), or by one it was attached to after the stack was gone.
reusable=0
if [ "$(rec_get deleting)" = "$STACK_ID" ] && [ -z "$vol" ]; then reusable=1; fi

{
  echo "plan:"
  case "$istate" in
    ""|gone|terminated) echo "  1. no instance to stop" ;;
    *) echo "  1. stop Docker Compose and the instance $id ($istate)" ;;
  esac
  if [ "$NO_SNAP" = 1 ]; then echo "  2. no snapshot (--no-snapshot)"
  elif [ "$reusable" = 1 ] && [ -n "$(rec_get snapshot)" ]; then echo "  2. the data was snapshotted as $(rec_get snapshot); its volume is gone"
  elif [ -n "$vol" ]; then echo "  2. snapshot the data volume $vol, and wait for it"
  else echo "  2. no data volume to snapshot"; fi
  [ -z "$st" ] || echo "  3. delete stack $STACK: the instance, its root volume, the Elastic IP, the DNS record for $fqdn"
  if [ "$persistence" = delete ]; then
    echo "     Persistence=delete: the data volume is deleted with the stack"
  elif [ "$PURGE_RETAINED" = 1 ]; then echo "  4. delete the retained data volume ${vol:-?} (--purge-retained)"
  else echo "  4. the data volume ${vol:-?} is kept (Persistence=retain); it bills until deleted (--purge-retained)"; fi
  if [ "$PURGE_SECRETS" = 1 ]; then echo "  5. delete the SSM parameters under ${ssm_prefix:-(none)} (--purge-secrets)"
  else echo "  5. the SSM parameters under ${ssm_prefix:-(none)} are kept (--purge-secrets deletes them)"; fi
  if [ "$persistence" = delete ] && [ "$NO_SNAP" = 1 ] && [ -n "$vol" ]; then
    echo "  ⚠ Persistence=delete and no snapshot: the data is lost for good"
  fi
  echo "  The Elastic IP goes with the stack: a rebuild is served from a new address."
} >&2
if [ "$AF_YES" != 1 ]; then say "(plan only: add --yes to delete)"; exit 0; fi

# A list belongs to the prefix it was made under. A stack that exists now decides the prefix: when
# it no longer says what the record says (changed by hand since), the old list names parameters of
# something else and is dropped.
if [ -n "$st" ] && [ "$(rec_get ssm_prefix)" != "$ssm_prefix" ]; then
  rec_put ssm_names ""; rec_put ssm_listed ""
fi
rec_put stack_id "$STACK_ID"; rec_put account "$account"; rec_put fqdn "$fqdn"
rec_put persistence "$persistence"; rec_put ssm_prefix "$ssm_prefix"
rec_put instance_type "$itype"
[ -z "$vol" ] || rec_put volume "$vol"
# The parameters this deployment owns, as they are while the stack exists, listed once. A list
# is the only thing a later purge deletes: a record without one never lists again.
if [ "$PURGE_SECRETS" = 1 ] && [ -n "$st" ] && [ -n "$ssm_prefix" ] && [ "$(rec_get ssm_listed)" != 1 ]; then
  names="$("${A[@]}" ssm get-parameters-by-path --path "$ssm_prefix" --recursive --query 'Parameters[].Name' --output text)" \
    || die "cannot list $ssm_prefix; nothing was deleted"
  # The CLI prints one line per page of results.
  names="$(printf '%s' "$names" | tr '\t\n' '  ' | tr -s ' ')"
  rec_put ssm_names "${names# }"; rec_put ssm_listed 1
fi

# 1. Quiet the instance.
case "$istate" in
  ""|gone|terminated) ;;
  shutting-down) "${A[@]}" ec2 wait instance-terminated --instance-ids "$id" || die "$id did not terminate; run this again" ;;
  *) pause_instance "$id" ;;
esac

# 2. The snapshot. One taken before the deletion was accepted is not reused: the volume could have
# been written to since (a refused delete-stack, a resume). After it, the instance is going away
# and the snapshot is final, whether or not the volume still exists.
snap=""
# vol_detached <allowed-instance-id>: a volume that is attached to anything but the instance this
# stack knows (stopped by this run), or to anything at all once the stack is gone, may be written to
# by something this script cannot see.
vol_detached() {
  local att x
  att="$("${A[@]}" ec2 describe-volumes --volume-ids "$vol" --query 'Volumes[0].Attachments[].InstanceId' --output text)" \
    || die "cannot read the attachments of $vol; nothing was deleted"
  for x in $att; do
    [ "$x" = "$1" ] || die "volume $vol is attached to $x, which is not part of $STACK; detach it first. Nothing was deleted"
  done
}
# check_snapshot: the snapshot this run holds exists, is completed, and is of this volume and account.
check_snapshot() {
  local row sstate svol sowner
  if row="$("${A[@]}" ec2 describe-snapshots --snapshot-ids "$snap" --query 'Snapshots[0].[State,VolumeId,OwnerId]' --output text 2>&1)"; then
    read -r sstate svol sowner <<< "$row"
  else
    case "$row" in *InvalidSnapshot.NotFound*) sstate=missing svol="" sowner="" ;; *) die "cannot read snapshot $snap: $row" ;; esac
  fi
  case "$sstate" in
    completed) ;;
    pending) die "snapshot $snap is still $sstate; nothing was deleted. Run this again" ;;
    *) rec_put snapshot ""; die "snapshot $snap is $sstate; nothing was deleted. Run this again to take a new one" ;;
  esac
  if [ "$svol" != "$want_vol" ] || [ "$sowner" != "$account" ]; then
    rec_put snapshot ""; die "snapshot $snap is not of $want_vol in account $account; nothing was deleted. Run this again to take a new one"
  fi
}
# What an earlier run recorded is not this run's snapshot: a run without one clears it, so a later
# run never takes a snapshot of older data for the data that was deleted.
[ "$NO_SNAP" = 0 ] || [ "$reusable" = 1 ] || rec_put snapshot ""
if [ "$NO_SNAP" = 0 ]; then
  snap="$(rec_get snapshot)"
  if [ -z "$snap" ] || [ "$reusable" = 0 ]; then
    snap=""
    if [ -n "$vol" ]; then
      vol_detached "$id"
      snap="$("${A[@]}" ec2 create-snapshot --volume-id "$vol" \
        --description "agent-fleet $STACK final snapshot before teardown" \
        --tag-specifications "ResourceType=snapshot,Tags=[{Key=Name,Value=agent-fleet-$STACK-final},{Key=agent-fleet:stack,Value=$STACK}]" \
        --query SnapshotId --output text)" || die "cannot snapshot $vol; nothing was deleted"
      rec_put snapshot "$snap"
      say "==> snapshot $snap of $vol started"
    fi
  fi
  if [ -n "$snap" ]; then
    want_vol="${vol:-$rec_vol}"
    # `wait` gives up after 10 minutes, and the first snapshot of a large volume can take longer.
    for _ in $(seq 1 12); do
      "${A[@]}" ec2 wait snapshot-completed --snapshot-ids "$snap" 2>/dev/null && break
    done
    check_snapshot
    say "==> snapshot $snap is completed"
  fi
fi

# 3. The stack, by its ID.
if [ -n "$st" ]; then
  # The instance is still quiet: a resume while the snapshot was taken would make it stale.
  if [ -n "$id" ]; then
    case "$(instance_state "$id")" in stopped|terminated|gone|shutting-down) ;; *) die "$id was started again while the snapshot was taken; nothing was deleted. Run this again" ;; esac
  fi
  say "==> deleting stack $STACK"
  # A call that failed after AWS accepted it (a timeout) is told by the stack: deleting, or gone.
  if ! "${A[@]}" cloudformation delete-stack --stack-name "$SREF"; then
    # A failed read is not an answer: only a status that says deleting or gone counts as accepted.
    now_rc=0; now="$(stack_status)" || now_rc=$?
    [ "$now_rc" = 0 ] || die "cannot delete $STACK, and its state could not be read to tell whether the deletion started. Nothing is recorded as deleted; run this again"
    case "$now" in ""|DELETE_IN_PROGRESS) say "==> delete-stack returned an error, but $STACK is being deleted" ;; *) die "cannot delete $STACK (the snapshot, if any, is kept)" ;; esac
  fi
  # Only now is the deletion accepted: the record says so, and a later run may use the snapshot.
  rec_put deleting "$STACK_ID"
  "${A[@]}" cloudformation wait stack-delete-complete --stack-name "$SREF" \
    || die "the deletion of $STACK did not complete (the CloudFormation console has the failed resource). Run this again"
  say "==> stack $STACK deleted"
fi

# 4. The retained volume.
if [ "$persistence" = retain ] && [ "$PURGE_RETAINED" = 1 ] && [ -n "$vol" ]; then
  # The wait for the stack can be long: the snapshot is looked at again, and the volume must be
  # free, right before it is deleted. Nothing may attach or write to it from the snapshot on.
  if volume_exists "$vol"; then
    check_snapshot
    vol_detached ""
    [ "$("${A[@]}" ec2 describe-volumes --volume-ids "$vol" --query 'Volumes[0].State' --output text)" = available ] \
      || die "volume $vol is not available (not detached yet); nothing was deleted. Run this again"
    if out="$("${A[@]}" ec2 delete-volume --volume-id "$vol" 2>&1)"; then say "==> volume $vol deleted"
    else
      case "$out" in *InvalidVolume.NotFound*) say "==> volume $vol is already gone" ;; *) die "cannot delete volume $vol: $out. Run this again" ;; esac
    fi
  else
    say "==> volume $vol is already gone"
  fi
fi

# 5. The secrets, only the ones listed when the teardown began.
if [ "$PURGE_SECRETS" = 1 ]; then
  names="$(rec_get ssm_names)"
  if [ -z "$ssm_prefix" ]; then
    say "==> no SSM prefix is known for $STACK, so no parameter is deleted"
  elif [ "$(rec_get ssm_listed)" != 1 ] || [ "$(rec_get ssm_prefix)" != "$ssm_prefix" ]; then
    say "==> no list of the parameters under $ssm_prefix was recorded while the stack existed, so none is deleted. Delete them by hand if they are not wanted (guide: Remove retained data and secrets)"
  elif [ -z "$names" ]; then say "==> no parameters under ${ssm_prefix:-(none)} to delete"
  else
    # shellcheck disable=SC2086
    set -- $names
    for n in "$@"; do case "$n" in "$want_prefix"/*) ;; *) die "'$n' is not under $want_prefix; no parameter was deleted" ;; esac; done
    while [ $# -gt 0 ]; do
      batch=("${@:1:10}"); shift "$(( $# < 10 ? $# : 10 ))"
      "${A[@]}" ssm delete-parameters --names "${batch[@]}" >/dev/null || die "cannot delete parameters under $ssm_prefix"
    done
    say "==> parameters under $ssm_prefix deleted"
  fi
fi

# A snapshot recorded with an accepted deletion is that deletion's: named even when this run took none.
[ "$NO_SNAP" = 0 ] || [ "$reusable" = 0 ] || snap="$(rec_get snapshot)"
rm -f "$REC" "$REC.lock"
say "==> torn down."
if [ -n "$snap" ]; then
  say "    The data is in snapshot $snap. To rebuild from it, run the installer (AF_INSTALL_TARGET=ec2-single) with:"
  say "      AF_INSTALL_STACK_PREFIX=$STACK"
  say "      AF_INSTALL_FQDN=$fqdn"
  say "      AF_INSTALL_DATA_SNAPSHOT=$snap"
  # The installer's default is t3.large: a rebuild that leaves it out can change the architecture.
  [ -z "$itype" ] || say "      AF_INSTALL_INSTANCE_TYPE=$itype"
  say "    and the sign-in answers (guide: Restore from a snapshot of the data volume)."
  say "    Delete the snapshot when it is no longer needed: $AWS_SHOWN ec2 delete-snapshot --snapshot-id $snap"
elif [ "$NO_SNAP" = 1 ]; then
  say "    No snapshot was taken (--no-snapshot)."
fi
