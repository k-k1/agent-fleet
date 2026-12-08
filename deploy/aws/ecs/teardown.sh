#!/usr/bin/env bash
# Agent Fleet — tear a whole deployment down (the executable form of guide/operate/aws-ecs/teardown.md).
#
#   deploy/aws/ecs/teardown.sh --profile <p> --region <r>          # inventory and plan only (default)
#   deploy/aws/ecs/teardown.sh --profile <p> --region <r> --yes    # really delete
#
# This is the order two deployments (`Persistence=delete` and `=retain`) were taken down
# by hand until every sweep counter reached zero in both accounts, plus the traps met on
# the way.
#
# ## Nothing finishes in any other order
#
# Most of what a deployment owns is not in the stacks. The CP creates it at runtime
# (workspace services, EFS access points, SSM, and on ecs-ec2 the slots, the home EBS
# volumes and the golden snapshots). Delete the stacks first and all of that is left
# behind, blocking on dependencies.
#
#  1. Stop the CP first. Steps 2-7 are all entries in its ledger, and it raises slots on
#     demand — a running CP recreates what was just deleted.
#  2. Workspace services (`delete-service --force` removes the Cloud Map entry too;
#     deleting that by hand gives ServiceNotFound)
#  3. Terminate the pool's instances — the slots, and the engine boxes the CP buys (ADR
#     0077). The home EBS volumes do not go with them (deferred release, by design — they
#     stay and keep costing money)
#  4. Deregister the container instances (leftovers make the cluster deletion fail;
#     measured: 3 of 4)
#  5. EFS access points (forget them and the 10-data deletion stalls)
#  6. SSM `/af-ws/*` (`<SsmPrefix>/*`, `/af-cp/*` by default, is kept unless --purge-secrets,
#     also when SsmPrefix lies inside `/af-ws/`, so the same account can be rebuilt into)
#  7. Snapshots (golden, hibernation, backup)
#  8. Stacks in reverse order, one at a time, waiting for each. Issued together, the
#     deletion of an exporting stack is cancelled silently while an importer is alive and
#     only the wait loop keeps spinning
#  9. `Persistence=retain` needs deletion protection removed or step 8 fails. The final
#     snapshot, the EFS and its AWS Backup vault are kept — that is what retain means, so
#     they go only when `--purge-retained` is given. That covers every file system of this
#     data stack name (found by its stack-name tag), also those an earlier teardown kept.
#     The vault's recovery points still expire on their own (EfsBackupRetentionDays), since
#     the lifecycle is on each point
# 10. Task definitions (they cost nothing but outlive the stacks)
# 11. The ACM validation CNAMEs, which stay in the zone otherwise — and then the next
#     deployment's certificate validates "too fast", which means the issuing path was
#     never exercised
#
# ## What this never touches
#
# The hosted zone itself; `<SsmPrefix>/*` (deleted only with `--purge-secrets`); the RDS final
# snapshot, EFS and EFS backup vault that retain kept (only with `--purge-retained`); the NAT
# gateway's Elastic IP (kept unless `--release-nat-eip`, or "n" at the question a terminal gets,
# and only when this deployment's 00-network allocated it); and anything that does not match this deployment's tags or names — under Control Tower the
# account also holds `StackSet-*`, `<org>-baseline-*` and Account Factory VPCs.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=deploy/aws/ecs/env.sh
. "$HERE/env.sh"

usage() {
  cat >&2 <<'EOF'
usage: teardown.sh --profile <p> --region <r> [--yes] [--purge-retained] [--purge-secrets] [--keep-nat-eip|--release-nat-eip] [--dry-run]
  --profile         aws cli profile (this is how a deployment is addressed)
  --region          region of the deployment
  --stack           ingress stack name (default af-ecs-ingress)
                    ⚠️ run capture-env.sh first — the parameters are unreadable once the
                    stacks are gone, and they are what a rebuild needs
  --yes             actually delete (without it: inventory + plan only)
  --purge-retained  also delete what Persistence=retain deliberately kept (RDS final
                    snapshot, EFS filesystems — including those an earlier teardown of
                    the same data stack kept —, the EFS backup vault and its recovery
                    points). Ignored when persistence=delete
  --purge-secrets   also delete <SsmPrefix>/*, /af-cp/* by default (cookie-secret, master-key, IdP client secret, and any optional one such as the Web Push key).
                    Keep them to redeploy into the same account
  --keep-nat-eip    keep the NAT gateway's Elastic IP, so a rebuild egresses from the same address
                    (the default; with a terminal and --yes the run asks, and "n" releases it)
  --release-nat-eip release it once the network stack is gone, so nothing is left unattached and
                    billed. A rebuild then takes a new address. Only an address 00-network
                    allocated itself is ever released
  --dry-run         print every write instead of making it
EOF
}

PROFILE=""; REGION=""; STACK="af-ecs-ingress"; AF_YES=0; AF_DRY=0; PURGE_RETAINED=0; PURGE_SECRETS=0
NAT_EIP_CHOICE=ask   # ask | keep | release
while [ $# -gt 0 ]; do
  case "$1" in
    --profile)        PROFILE="${2:?--profile needs a value}"; shift ;;
    --region)         REGION="${2:?--region needs a value}"; shift ;;
    --stack)          STACK="${2:?--stack needs a value}"; shift ;;
    --yes)            AF_YES=1 ;;
    --purge-retained) PURGE_RETAINED=1 ;;
    --purge-secrets)  PURGE_SECRETS=1 ;;
    --keep-nat-eip)    [ "$NAT_EIP_CHOICE" != release ] || { echo "--keep-nat-eip and --release-nat-eip exclude each other" >&2; exit 2; }; NAT_EIP_CHOICE=keep ;;
    --release-nat-eip) [ "$NAT_EIP_CHOICE" != keep ] || { echo "--keep-nat-eip and --release-nat-eip exclude each other" >&2; exit 2; }; NAT_EIP_CHOICE=release ;;
    --dry-run)        AF_DRY=1 ;;
    -h|--help)        usage; exit 0 ;;
    *) echo "unknown arg: $1" >&2; usage; exit 2 ;;
  esac
  shift
done
if [ -z "$PROFILE" ] || [ -z "$REGION" ]; then usage; exit 2; fi
export AF_YES AF_DRY
af_env_init "$PROFILE" "$REGION" "$STACK"
CLUSTER="$(af_cluster)"
CP_SERVICE="af-$AF_STACK_INGRESS-cp"
# A teardown gets re-run from the middle, and by then the ingress stack is gone, so its
# parameters are unreadable. Carrying on regardless leaves the ACM validation CNAMEs in
# the hosted zone (it happened). They break nothing, but the next deployment's certificate
# then validates "too fast", which means the issuing path was never exercised. Fall back
# to the captured parameters when the stack is no longer live.
captured_param_in() {  # captured_param_in <slug> <key> — a parameter of a captured stack
  local f line
  f="$(af_params_file "$1")"
  [ -r "$f" ] || return 0
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in "$2"=*) echo "${line#*=}"; return ;; esac
  done < "$f"
}
captured_param() { captured_param_in 30-ingress "$1"; }
SSM_PREFIX="$(af_stack_param "$AF_STACK_INGRESS" SsmPrefix)"
[ -n "$SSM_PREFIX" ] || SSM_PREFIX="$(captured_param SsmPrefix)"
# Neither the live stack nor the capture named it. The /af-cp default is a guess, and step 6
# must not sweep /af-ws/ on a guess: the real prefix may lie inside it.
SSM_PREFIX_KNOWN=1
[ -n "$SSM_PREFIX" ] || SSM_PREFIX_KNOWN=0
: "${SSM_PREFIX:=/af-cp}"
HOSTED_ZONE="$(af_stack_param "$AF_STACK_INGRESS" HostedZoneId)"
[ -n "$HOSTED_ZONE" ] || HOSTED_ZONE="$(captured_param HostedZoneId)"
EFS_ID="$(af_stack_output "$AF_STACK_DATA" EfsId)"
# The Control Plane's own file system (its data root, #4089) follows Persistence like EFS_ID;
# a data stack older than it has none. Holds no runtime access points, so only 9b and the
# residue count see it.
CP_EFS_ID="$(af_stack_output "$AF_STACK_DATA" CpDataEfsId)"
# 10-data names its EFS backup vault `<data stack>-efs-<stack id suffix>`, so every vault an
# earlier build of the same stack name left behind is found by prefix, the stack does not
# have to exist, and a deployment that is on `delete` now still shows the vault of its
# retain period.
VAULT_PREFIX="$AF_STACK_DATA-efs-"
# How long 9d waits for deleted recovery points to leave the vault (tests shorten it).
VAULT_WAIT_TRIES="${AF_VAULT_WAIT_TRIES:-30}"
VAULT_WAIT_SEC="${AF_VAULT_WAIT_SEC:-10}"
DB_ID=""
if af_stack_exists "$AF_STACK_DATA"; then
  DB_ID="$("${AWS[@]}" cloudformation describe-stack-resource --stack-name "$AF_STACK_DATA" \
    --logical-resource-id Db --query 'StackResourceDetail.PhysicalResourceId' --output text 2>/dev/null || true)"
  case "$DB_ID" in None) DB_ID="" ;; esac
fi

txt() { tr '\t' '\n' | grep -v '^$' || true; }

# --- 0) what is there right now (without --yes this is where it ends) --------
echo "==> teardown plan: ${AF_FQDN:-<no live ingress stack>} (profile=$AF_PROFILE region=$AF_REGION)"
echo "    stacks   : $AF_STACK_INGRESS${AF_STACK_ENGINES:+ / $AF_STACK_ENGINES}${AF_STACK_TTS:+ / $AF_STACK_TTS}${AF_STACK_POOL:+ / $AF_STACK_POOL} / $AF_STACK_PLATFORM / $AF_STACK_DATA / $AF_STACK_NETWORK"
echo "    cluster  : $CLUSTER   persistence=$AF_PERSISTENCE   runtime=$AF_WS_RUNTIME"

list_ws_svcs() { "${AWS[@]}" ecs list-services --cluster "$CLUSTER" --query 'serviceArns' --output text 2>/dev/null | txt | grep '/af-ws-' || true; }
# Every instance the pool owns: the slots, and since ADR 0077 the engine boxes the Control
# Plane buys with EC2 Fleet. One filter on af-pool covers both, because both carry it. A
# Managed Instances box never appeared here at all (it ran in an AWS-managed account and
# nothing in the calling account could enumerate it), which is why step 3 could be about
# slots alone until now.
list_slots() { "${AWS[@]}" ec2 describe-instances \
  --filters "Name=tag:af-pool,Values=$CLUSTER" \
    "Name=instance-state-name,Values=pending,running,stopping,stopped" \
  --query 'Reservations[].Instances[].InstanceId' --output text 2>/dev/null | txt || true; }
# The engine boxes on their own, for the counter and for the line step 3 prints. They are a
# SUBSET of the above; nothing here terminates them twice.
list_engine_boxes() { "${AWS[@]}" ec2 describe-instances \
  --filters "Name=tag:af-pool,Values=$CLUSTER" "Name=tag:af-role,Values=engine-*" \
    "Name=instance-state-name,Values=pending,running,stopping,stopped" \
  --query 'Reservations[].Instances[].InstanceId' --output text 2>/dev/null | txt || true; }
list_homes() { "${AWS[@]}" ec2 describe-volumes --filters "Name=tag:af-pool,Values=$CLUSTER" \
  --query 'Volumes[].VolumeId' --output text 2>/dev/null | txt || true; }
list_snaps() { "${AWS[@]}" ec2 describe-snapshots --owner-ids self --filters "Name=tag:af-pool,Values=$CLUSTER" \
  --query 'Snapshots[].SnapshotId' --output text 2>/dev/null | txt || true; }
list_aps() {
  [ -n "$EFS_ID" ] || return 0
  "${AWS[@]}" efs describe-access-points --file-system-id "$EFS_ID" \
    --query 'AccessPoints[].AccessPointId' --output text 2>/dev/null | txt || true
}
list_vaults() {
  "${AWS[@]}" backup list-backup-vaults \
    --query "BackupVaultList[?starts_with(BackupVaultName,'$VAULT_PREFIX')].BackupVaultName" \
    --output text 2>/dev/null | txt || true
}
# One EFS describe call with stdout and stderr kept apart: IDs and rows come from stdout only (a
# CLI warning on stderr is not a file system), and stderr is what tells "not found" from "could
# not look". Sets EFS_OUT / EFS_ERR and returns the CLI's status.
efs_describe() {
  local errf rc=0
  errf="$(mktemp)"
  EFS_OUT="$("${AWS[@]}" efs describe-file-systems "$@" 2>"$errf")" || rc=$?
  EFS_ERR="$(cat "$errf")"; rm -f "$errf"
  return "$rc"
}
# Every file system the data stack of this name made, found by what CloudFormation stamped on it
# (not by the live stack's outputs): the stack-name tag equal to the data stack's name and the
# logical ID of one of 10-data's two file systems. Under retain each build-and-teardown cycle
# leaves its file systems behind, and the stack that made them is gone, so its outputs name only
# the newest ones: a sweep keyed on those reported 0 while 4 of 6 were still billing (measured).
# Why this much and no less — the list feeds an irreversible delete:
#   - `aws:` tags cannot be set by a user, so they are CloudFormation's own record; a Name tag is
#     free text any file system can carry and is never used.
#   - a stack name can be reused by an unrelated app, so the stack name alone is not enough: its
#     retained file system has another logical ID (Archive, say) and is left for a person.
# The comparison is done here, not in the --query, so the exact match (`af-ecs-data` is not
# `af-ecs-data2`) is one visible `=`. join() makes a missing tag an empty string, not the text
# "None", which is also a legal stack name. `[?Tags]` drops a file system whose response has no
# Tags at all first: join() of a missing property is a type error that would fail the whole
# listing, and such a file system cannot match anyway. Fails (non-zero, reason on stderr) when the listing
# itself fails: an empty answer must never mean "could not look".
list_efs() {
  local id stack logical
  efs_describe --output text --query "FileSystems[?Tags].[FileSystemId,join('',Tags[?Key=='aws:cloudformation:stack-name'].Value),join('',Tags[?Key=='aws:cloudformation:logical-id'].Value)]" \
    || { printf '%s\n' "$EFS_ERR" | tail -1 >&2; return 1; }
  while IFS=$'\t' read -r id stack logical; do
    [ "$stack" = "$AF_STACK_DATA" ] || continue
    case "$logical" in FileSystem|CpDataFileSystem) echo "$id" ;; esac
  done <<< "$EFS_OUT"
  return 0
}
list_recovery_points() {  # list_recovery_points <vault>
  "${AWS[@]}" backup list-recovery-points-by-backup-vault --backup-vault-name "$1" \
    --query 'RecoveryPoints[].RecoveryPointArn' --output text 2>/dev/null | txt || true
}
WS_SVCS="$(list_ws_svcs)"; SLOTS="$(list_slots)"; HOMES="$(list_homes)"; SNAPS="$(list_snaps)"; APS="$(list_aps)"
ENGINE_BOXES="$(list_engine_boxes)"
VAULTS="$(list_vaults)"
count() {
  if [ -z "${1// /}" ]; then echo 0; else printf '%s\n' "$1" | wc -l | tr -d ' '; fi
}
# What retain keeps: the live stack's two file systems, then every one an earlier cycle of the
# same data stack name left (list_efs), one space-separated line, each ID once, in that order.
EFS_LISTED=1
EFS_BY_TAG="$(list_efs)" || EFS_LISTED=0
RETAINED_EFS="$({ printf '%s\n' "$EFS_ID" "$CP_EFS_ID" "$EFS_BY_TAG"; } | txt | awk '!seen[$0]++' | tr '\n' ' ')"
RETAINED_EFS="${RETAINED_EFS% }"
if [ "$EFS_LISTED" != 1 ]; then
  echo "⚠️ could not list the EFS file systems of $AF_STACK_DATA (see above): ones an earlier teardown kept are NOT in this plan" >&2
  # Nothing has been touched yet. A purge that cannot see them would say it finished.
  if [ "$AF_PERSISTENCE" = retain ] && [ "$PURGE_RETAINED" = 1 ]; then
    echo "ERROR: refusing --purge-retained without the EFS list; fix the access (elasticfilesystem:DescribeFileSystems) and re-run" >&2
    exit 1
  fi
fi
# The ones no live stack owns. Persistence=delete removes the live stack's own with the stack,
# so only these outlive it there.
EARLIER_EFS=""
for fs in $RETAINED_EFS; do
  [ "$fs" = "$EFS_ID" ] || [ "$fs" = "$CP_EFS_ID" ] || EARLIER_EFS="$EARLIER_EFS${EARLIER_EFS:+ }$fs"
done
echo "    runtime residue: workspaces=$(count "$WS_SVCS") pool-instances=$(count "$SLOTS") (engine boxes=$(count "$ENGINE_BOXES")) volumes=$(count "$HOMES") snapshots=$(count "$SNAPS") efs-access-points=$(count "$APS")"
echo "    keeping        : hosted zone $HOSTED_ZONE / $SSM_PREFIX/* $([ "$PURGE_SECRETS" = 1 ] && echo '(NO — --purge-secrets)')"
if [ "$AF_PERSISTENCE" = retain ]; then
  echo "    retain         : RDS final snapshot + EFS $RETAINED_EFS are kept $([ "$PURGE_RETAINED" = 1 ] && echo '(NO — --purge-retained)')"
elif [ -n "$EARLIER_EFS" ]; then
  echo "    efs kept       : $EARLIER_EFS (left by an earlier retain period of $AF_STACK_DATA) — persistence=delete, so --purge-retained does not apply; delete by hand (guide/operate/aws-ecs/teardown.md, step 9)"
fi
for v in $VAULTS; do
  if [ "$AF_PERSISTENCE" != retain ]; then
    fate="kept — persistence=delete, so --purge-retained does not apply; delete it by hand (guide/operate/aws-ecs/teardown.md, step 9)"
  elif [ "$PURGE_RETAINED" = 1 ]; then fate="deleted (--purge-retained)"; else fate="kept"; fi
  echo "    efs backups    : vault $v ($(count "$(list_recovery_points "$v")") recovery points) is $fate"
done

# The NAT gateway's Elastic IP is the deployment's one egress address, and NatEip is Retain, so
# the stack delete never frees it: it stays allocated, unattached and billed, until released.
# Keeping it is the default because a rebuild reuses it (install-ecs.sh and standup.sh both read
# NatEipAllocationId from the capture), and a customer allow-lists that address.
# nat_eip_describe <allocation id>: reads the address once. Sets NAT_ROW_ADDR, NAT_ROW_ASSOC (None
# when nothing holds it) and NAT_ROW_OWN (1 only for what 00-network itself allocated: CloudFormation's
# own tags, so an address handed in as NatEipAllocationId is the operator's, never this script's to
# free). Returns 0, 1 for "does not exist" (the error code alone says so) or 2 for any other failure,
# with the reason in NAT_ROW_ERR.
nat_eip_describe() {
  local row logical stack
  NAT_ROW_ADDR="" NAT_ROW_ASSOC="" NAT_ROW_OWN=0 NAT_ROW_ERR=""
  if row="$("${AWS[@]}" ec2 describe-addresses --allocation-ids "$1" \
      --query "Addresses[0].[PublicIp,AssociationId,Tags[?Key=='aws:cloudformation:logical-id'].Value|[0],Tags[?Key=='aws:cloudformation:stack-name'].Value|[0]]" \
      --output text 2>&1)"; then
    row="$(printf '%s\n' "$row" | tail -1)"   # a CLI warning on stderr is not the row
    IFS=$'\t' read -r NAT_ROW_ADDR NAT_ROW_ASSOC logical stack <<< "$row"
    if [ "$logical" = NatEip ] && [ "$stack" = "$AF_STACK_NETWORK" ]; then NAT_ROW_OWN=1; fi
    return 0
  fi
  NAT_ROW_ERR="$(printf '%s' "$row" | tail -1)"
  case "$row" in *"(InvalidAllocationID.NotFound)"*) return 1 ;; esac
  return 2
}
# The live stack's output names the address; once the network stack is gone (a re-run) the capture
# does. A stack that exists but is being changed has no answer yet, and a failed read is not "gone":
# both leave the address alone.
env_get() { sed -n "s/^$1=//p" "$AF_ENV_DIR/env" 2>/dev/null | tail -1 || true; }
# A release chosen on an earlier run that did not finish (pending-release) is about one address.
# It is bound to the address and to the network stack it was chosen for (its StackId, or "none" when
# the stack was already gone): the same address under a stack built later is another teardown's.
NAT_PENDING_ID="" NAT_PENDING_NET=""
if [ "$(env_get AF_NAT_EIP_FATE)" = pending-release ]; then
  NAT_PENDING_ID="$(env_get AF_NAT_EIP_ALLOCATION)"; NAT_PENDING_NET="$(env_get AF_NAT_EIP_NETWORK_ID)"
fi
# nat_unrecorded_stop <network stack status>: with nothing in the capture naming an address, a stack
# that is being created or updated will name it once it settles, so the run waits for that: going on
# would delete the stack and leave an allocated address no rebuild can find. A complete stack that
# names none is an older template (nothing to record), one being deleted will not name one, and one
# in REVIEW_IN_PROGRESS (its first change set never ran) holds nothing and never settles on its own.
nat_unrecorded_stop() {
  case "$1" in
    DELETE_IN_PROGRESS|REVIEW_IN_PROGRESS) return 0 ;;
    *_IN_PROGRESS)
      [ -n "$(captured_param_in 00-network NatEipAllocationId)" ] || {
        echo "ERROR: $AF_STACK_NETWORK is $1 and names no NAT Elastic IP yet, and the capture names none: the address that stays allocated could not be recorded. Nothing was deleted; run this again once the stack settles" >&2
        exit 1
      } ;;
  esac
}
NAT_EIP_ALLOC="" NAT_EIP_ADDR="" NAT_EIP_OWN=0 NAT_EIP_STATE=none
net_st="$(af_stack_status "$AF_STACK_NETWORK")" || exit 1
NAT_NET_ID=none NAT_NET_UNKNOWN=0
if [ -n "$net_st" ]; then
  NAT_NET_ID="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$AF_STACK_NETWORK" --query 'Stacks[0].StackId' --output text 2>/dev/null)" || NAT_NET_ID=""
  case "$NAT_NET_ID" in None) NAT_NET_ID="" ;; esac
  # The identity only tells a release chosen earlier from another one's: the address itself comes
  # from the output, and a failed identity read must not hide it from what is kept.
  if [ -z "$NAT_NET_ID" ]; then
    NAT_NET_UNKNOWN=1
    echo "⚠️ could not read the identity of $AF_STACK_NETWORK" >&2
  fi
fi
case "$net_st" in
  "") ;;
  *_IN_PROGRESS)
    NAT_EIP_STATE=unreadable
    echo "⚠️ $AF_STACK_NETWORK is $net_st: which NAT Elastic IP it ends up with is not settled, so it is left alone" >&2
    nat_unrecorded_stop "$net_st" ;;
  *)
    if [ "$NAT_EIP_STATE" = unreadable ]; then :
    elif ! NAT_EIP_ALLOC="$(af_stack_output_strict "$AF_STACK_NETWORK" NatEipAllocationId)"; then
      NAT_EIP_ALLOC=""; NAT_EIP_STATE=unreadable
      echo "⚠️ could not read the NatEipAllocationId output of $AF_STACK_NETWORK: the NAT Elastic IP is left alone" >&2
      # With nothing in the capture either, the address that is kept could not be recorded for a rebuild.
      if [ -z "$(captured_param_in 00-network NatEipAllocationId)" ]; then
        echo "ERROR: the capture names no NAT Elastic IP and the stack's output could not be read, so the address that stays allocated could not be recorded. Nothing was deleted; run this again" >&2
        exit 1
      fi
    fi ;;
esac
if [ "$NAT_EIP_STATE" != unreadable ] && [ -z "$NAT_EIP_ALLOC" ]; then
  if [ -n "$net_st" ]; then
    # The stack exists and names no address: a template that has no such output, or an update that
    # began after its status was read. An older record's address may not be the one it ends up
    # with, so none is acted on.
    NAT_EIP_STATE=unreadable
    echo "⚠️ $AF_STACK_NETWORK ($net_st) names no NatEipAllocationId: the NAT Elastic IP is left alone" >&2
    # The status was read before the output: an update may have begun in between.
    net_st2="$(af_stack_status "$AF_STACK_NETWORK")" || exit 1
    nat_unrecorded_stop "$net_st2"
  else
    # Only with the stack gone may the run go on from what the earlier run wrote down. The address
    # it chose to release comes first: the parameter can hold an older one (a capture that was not
    # refreshed), and the choice must not lose to it.
    NAT_EIP_ALLOC="$NAT_PENDING_ID"
    [ -n "$NAT_EIP_ALLOC" ] || NAT_EIP_ALLOC="$(captured_param_in 00-network NatEipAllocationId)"
  fi
fi
if [ -n "$NAT_PENDING_ID" ] && [ "$NAT_NET_UNKNOWN" = 1 ]; then
  echo "ERROR: an earlier run chose to release the NAT Elastic IP $NAT_PENDING_ID, and which network stack it was for cannot be checked now. Nothing was deleted; run this again" >&2
  exit 1
fi
# A choice for another network stack (a deployment built over the same address since) is not
# applied. A stack whose state is not settled is not "another": the run stops until it is, because
# going on would decide "keep" for an address that was chosen to be released.
if [ -n "$NAT_PENDING_ID" ] && [ -n "$net_st" ] && [ -n "$NAT_NET_ID" ] && [ "$NAT_PENDING_NET" != "$NAT_NET_ID" ]; then
  echo "⚠️ an earlier run chose to release $NAT_PENDING_ID for another network stack ($NAT_PENDING_NET; this one is $NAT_NET_ID): that choice is not applied" >&2
  NAT_PENDING_ID=""
fi
if [ -n "$NAT_EIP_ALLOC" ]; then
  nat_rc=0; nat_eip_describe "$NAT_EIP_ALLOC" || nat_rc=$?
  case "$nat_rc" in
    0) NAT_EIP_STATE=allocated; NAT_EIP_ADDR="$NAT_ROW_ADDR"; NAT_EIP_OWN="$NAT_ROW_OWN" ;;
    1) NAT_EIP_STATE=gone ;;
    *) NAT_EIP_STATE=unreadable
       echo "⚠️ could not read the NAT Elastic IP $NAT_EIP_ALLOC: $NAT_ROW_ERR" >&2 ;;
  esac
fi
if [ -n "$NAT_PENDING_ID" ] && [ "$NAT_EIP_STATE" = unreadable ]; then
  echo "ERROR: an earlier run chose to release the NAT Elastic IP $NAT_PENDING_ID, and what $AF_STACK_NETWORK holds is not settled or could not be read (see above). Nothing was deleted; run this again once it is" >&2
  exit 1
fi
if [ -n "$NAT_PENDING_ID" ] && [ "$NAT_PENDING_ID" != "$NAT_EIP_ALLOC" ]; then
  echo "⚠️ an earlier run chose to release $NAT_PENDING_ID, which is not the address this deployment has now (${NAT_EIP_ALLOC:-none}): that choice is not applied" >&2
  NAT_PENDING_ID=""
fi
# The choice an earlier run made stands, in the plan as well as in the run that carries it out.
if [ "$NAT_EIP_CHOICE" = ask ] && [ -n "$NAT_PENDING_ID" ]; then NAT_EIP_CHOICE=release; fi
case "$NAT_EIP_STATE" in
  none)       echo "    nat eip        : none recorded (nothing to keep or release)" ;;
  gone)       echo "    nat eip        : $NAT_EIP_ALLOC is already released; a rebuild allocates a new address" ;;
  unreadable) echo "    nat eip        : ${NAT_EIP_ALLOC:-(unknown)} could not be read; it is left alone" ;;
  allocated)
    if [ "$NAT_EIP_OWN" != 1 ]; then
      echo "    nat eip        : $NAT_EIP_ADDR ($NAT_EIP_ALLOC) was not allocated by $AF_STACK_NETWORK, so it is left alone"
    elif [ -n "$NAT_PENDING_ID" ] && [ "$NAT_EIP_CHOICE" = release ]; then
      # install-ecs.sh looks for this sentence in the plan: it asks nothing more when it is there.
      echo "    nat eip        : $NAT_EIP_ADDR ($NAT_EIP_ALLOC) is released after the network stack: the release chosen on the earlier run is carried on"
    elif [ "$NAT_EIP_CHOICE" = release ]; then
      echo "    nat eip        : $NAT_EIP_ADDR ($NAT_EIP_ALLOC) is released after the network stack (NO — --release-nat-eip); a rebuild takes a new address"
    else
      echo "    nat eip        : $NAT_EIP_ADDR ($NAT_EIP_ALLOC) is kept, so a rebuild egresses from the same address (--release-nat-eip frees it)"
    fi ;;
esac
echo ""
echo "⚠️ ECR (af-control-plane / af-workspace) is a 20-platform resource with EmptyOnDelete: true."
echo "   Deleting the stack deletes the images with it. A rebuild starts over from crane copy."

# Check that the captured recovery point really exists before deleting anything — this is
# the last chance. Once ECR is emptied below, a workspace tag that is not in GHCR exists
# nowhere. The "is params/30-ingress there" test further down only looks at the file, and
# a capture that exists while the image it points at does not is the whole failure mode
# (explained in env.sh).
#
# The three Japanese lines below stay Japanese: capture-restore-test.sh asserts them
# verbatim ("capture is stale", "restore point will be lost", "in GHCR too"). Change one and
# check passes without testing anything.
TD_CAPTURED_TAG="$(sed -n 's/^AF_IMAGE_TAG=//p' "$AF_ENV_DIR/env" 2>/dev/null | head -1)"
if [ "$AF_LIVE" = 1 ] && [ -n "$AF_IMAGE_TAG" ] && [ -n "$TD_CAPTURED_TAG" ] && [ "$TD_CAPTURED_TAG" != "$AF_IMAGE_TAG" ]; then
  echo "🔴 capture is stale: AF_IMAGE_TAG=$TD_CAPTURED_TAG / what is running is $AF_IMAGE_TAG"
  echo "   A rebuild would come up on the older tag. To re-capture: deploy/aws/ecs/capture-env.sh --profile $AF_PROFILE --region $AF_REGION --force"
fi
case "$(af_image_recoverable "${TD_CAPTURED_TAG:-$AF_IMAGE_TAG}")" in
  no)
    echo "🔴 restore point will be lost: ${TD_CAPTURED_TAG:-$AF_IMAGE_TAG} is not complete in GHCR (it exists only in ECR)."
    echo "   Delete it as-is and standup.sh cannot rebuild — the tag is in neither ECR nor GHCR. Copy it out NOW:"
    echo "     crane copy \$(aws sts get-caller-identity --query Account --output text).dkr.ecr.$AF_REGION.amazonaws.com/af-workspace:${TD_CAPTURED_TAG:-$AF_IMAGE_TAG} $AF_GHCR_DEFAULT/workspace:${TD_CAPTURED_TAG:-$AF_IMAGE_TAG}" ;;
  unknown)
    echo "⚠️ could not check whether the recovery point can be pulled (no crane). Not assumed missing — but not verified either." ;;
  yes)
    echo "    restore point: ${TD_CAPTURED_TAG:-$AF_IMAGE_TAG} is in GHCR too (it can be stood back up)" ;;
esac

# This prompt stays Japanese too: ecs-lifecycle-stub-test.sh asserts that a plan-only run
# says "cannot be undone" - that a teardown announces it is irreversible.
if ! af_confirm "delete this whole deployment (cannot be undone; the contents of every home go too)"; then
  echo ""
  echo "(nothing was done. Add --yes to execute)"
  exit 0
fi

# The capture's files are replaced whole, from a file beside them, and only when the new content was
# produced without a single failed step: a write or a read cut off part way must not leave a
# rebuild's parameters truncated. A failed write is an error the run ends with, not a success:
# what the capture says is what a rebuild believes.
CAPTURE_WRITE_FAILED=0
rewrite_file() {  # rewrite_file <file> <generator> [args...]: the generator prints the new content
  local f="$1" t; shift
  t="$(mktemp "$f.XXXXXX")" || return 1
  if "$@" "$f" > "$t" && chmod 600 "$t" && mv -f "$t" "$f"; then return 0; fi
  rm -f "$t"; return 1
}
gen_param() {  # gen_param <key> <value> <file>: the key replaced, or added as a line of its own
  # One pass over the lines: a last line without its newline is ended before the new one follows it,
  # and awk's status is the status of reading the file.
  awk -v k="$1" -v v="$2" 'index($0, k "=") == 1 { print k "=" v; seen = 1; next } { print } END { if (!seen) print k "=" v }' "$3"
}
gen_env() {  # gen_env <key> <value> [<key> <value>...] <file>: the file without those keys, then the pairs
  local f="${!#}" n=$(( $# - 1 )) i rc=0 args=()
  for ((i = 1; i <= n; i += 2)); do args+=(-e "^${!i}="); done
  # grep -v: 0 = lines kept, 1 = none left (an empty result is a result), 2 = the file could not be read.
  grep -v "${args[@]}" "$f" || rc=$?
  [ "$rc" -le 1 ] || return 1
  for ((i = 1; i <= n; i += 2)); do printf '%s=%s\n' "${!i}" "${@:i+1:1}" || return 1; done
}
set_capture_param() {  # set_capture_param <slug> <key> <value>
  local f; f="$(af_params_file "$1")"
  [ -e "$f" ] || return 0
  if [ "$AF_DRY" = 1 ]; then echo "DRY: set $2=$3 in $f"; return 0; fi
  if rewrite_file "$f" gen_param "$2" "$3"; then return 0; fi
  echo "ERROR: could not write $2 to $f" >&2; CAPTURE_WRITE_FAILED=1; return 1
}
set_capture_env() {  # set_capture_env <key> <value> [<key> <value>...] — lines of the capture's env file, in one rewrite
  local f="$AF_ENV_DIR/env"
  [ -e "$f" ] || return 0
  if [ "$AF_DRY" = 1 ]; then echo "DRY: set $* in $f"; return 0; fi
  if rewrite_file "$f" gen_env "$@"; then return 0; fi
  echo "ERROR: could not write $1 to $f" >&2; CAPTURE_WRITE_FAILED=1; return 1
}
# Asked only where someone can answer: --yes with no terminal (an agent, CI) is the statement of
# intent, and keeping is the answer that loses nothing a rebuild wants back.
# A release that was chosen and did not finish is remembered in the capture (pending-release), so
# the same command run again carries it out without asking: the answer is not lost to a cut-off.
if [ "$NAT_EIP_CHOICE" = ask ]; then
  NAT_EIP_CHOICE=keep
  if [ "$NAT_EIP_STATE" = allocated ] && [ "$NAT_EIP_OWN" = 1 ] && [ -t 0 ]; then
    printf '    keep the NAT Elastic IP %s, so a rebuild egresses from the same address? [Y/n]: ' "$NAT_EIP_ADDR"
    nat_answer=""
    read -r nat_answer || true
    case "$nat_answer" in n|N|no|NO|No) NAT_EIP_CHOICE=release ;; esac
  fi
fi

# What will really be released: only an address this deployment allocated and that could be read.
# (--release-nat-eip on anything else keeps it, and is stored as kept.)
NAT_WILL_RELEASE=0
if [ "$NAT_EIP_CHOICE" = release ] && [ "$NAT_EIP_STATE" = allocated ] && [ "$NAT_EIP_OWN" = 1 ]; then NAT_WILL_RELEASE=1; fi

# A release that was asked for needs the address to be known: not read, not settled, is not "none".
if [ "$NAT_EIP_CHOICE" = release ] && [ "$NAT_EIP_STATE" = unreadable ]; then
  echo "ERROR: --release-nat-eip (or the answer n) cannot be carried out: the NAT Elastic IP could not be determined (see above). Nothing was deleted" >&2
  exit 1
fi

# The release chosen is written down before anything is deleted: a run cut off from here on (a
# CloudShell session ending, a failed wait) must not lose the answer.
if [ "$NAT_WILL_RELEASE" = 1 ] && [ "$AF_DRY" != 1 ]; then
  if ! set_capture_env AF_NAT_EIP_ALLOCATION "$NAT_EIP_ALLOC" AF_NAT_EIP_ADDRESS "$NAT_EIP_ADDR" AF_NAT_EIP_NETWORK_ID "$NAT_NET_ID" AF_NAT_EIP_FATE pending-release; then
    echo "ERROR: could not record the choice to release the NAT Elastic IP in $AF_ENV_DIR; nothing was deleted" >&2; exit 1
  fi
fi

# What is kept is named by the parameter a rebuild reads, and that is settled now, while nothing is
# deleted: a write that fails after the network stack is gone could not be repaired by a re-run.
# The id counts when the stack named it, even if the address itself could not be looked at.
if [ "$NAT_WILL_RELEASE" != 1 ] && [ "$AF_DRY" != 1 ] && [ -n "$NAT_EIP_ALLOC" ] \
   && { [ "$NAT_EIP_STATE" = allocated ] || [ "$NAT_EIP_STATE" = unreadable ]; }; then
  if [ ! -e "$(af_params_file 00-network)" ]; then
    echo "ERROR: no $(af_params_file 00-network) in the capture, so the kept NAT Elastic IP $NAT_EIP_ALLOC cannot be recorded — run capture-env.sh first. Nothing was deleted" >&2; exit 1
  fi
  if [ "$(captured_param_in 00-network NatEipAllocationId)" != "$NAT_EIP_ALLOC" ] \
     && ! set_capture_param 00-network NatEipAllocationId "$NAT_EIP_ALLOC"; then
    echo "ERROR: could not record the kept NAT Elastic IP $NAT_EIP_ALLOC in the capture; nothing was deleted" >&2; exit 1
  fi
fi

# Deleting without a captured set of parameters loses what a rebuild is made of.
if [ ! -r "$AF_ENV_DIR/params/30-ingress" ]; then
  echo "ERROR: no $AF_ENV_DIR/params/30-ingress — run capture-env.sh first" >&2
  echo "       (the templates are in the repo, but what was passed to them exists only inside the deployment)" >&2
  exit 1
fi

# --- 1) stop the control plane -----------------------------------------------
echo "==> 1. stopping the control plane ($CP_SERVICE)"
CP_STOP_ERR=""
cp_errf="$(mktemp)"
af_run "${AWS[@]}" ecs update-service --cluster "$CLUSTER" --service "$CP_SERVICE" --desired-count 0 \
  >/dev/null 2>"$cp_errf" || CP_STOP_ERR="$(tail -1 "$cp_errf")"
rm -f "$cp_errf"

# Count only after the CP has actually stopped. desired=0 just tells the task to die, and
# until it does the CP keeps working — and this cleanup is itself what makes it work:
# delete the golden snapshots and the deployment looks like it has none, so the CP starts
# baking a new one and raises a slot (measured: one m7i and one m8g appeared mid-teardown).
# Terminating from the list counted before that leaves whatever appeared afterwards as an
# orphan that keeps costing money.
# The wait is on the task reaching STOPPED, never on runningCount: that reads 0 as soon as
# the task starts stopping, and the CP still ran RunInstances and raised the golden probe
# service a minute later, after 1b had counted (measured on ecs-ec2; the slot then held the
# slot security group and the pool stack ended in DELETE_FAILED).
CP_UNCONFIRMED=0
if [ "$AF_DRY" != 1 ]; then
  case "$CP_STOP_ERR" in
    # A re-run from the middle: the CP service or the cluster is already gone, so nothing
    # of the CP is left to wait for.
    *ServiceNotFoundException*|*ServiceNotActiveException*|*ClusterNotFoundException*)
      echo "    no CP service left to stop ($CP_STOP_ERR)" ;;
    *)
      [ -z "$CP_STOP_ERR" ] || echo "⚠️ could not set $CP_SERVICE to desired 0: $CP_STOP_ERR" >&2
      echo "==> 1a. waiting until the CP's tasks have reached STOPPED"
      if ! af_cp_tasks_wait "$CLUSTER" "$CP_SERVICE"; then
        CP_UNCONFIRMED=1
        echo "⚠️ could not confirm that the CP's task is STOPPED: it may still raise a slot or a workspace service after the residue below is read." >&2
        echo "   Carrying on; this run will exit non-zero, and a re-run of teardown.sh --yes once the CP has stopped deletes what it raised." >&2
        echo "   An unreadable task (see above) can also be a missing ecs:ListTasks / ecs:DescribeTasks permission, which a re-run does not fix." >&2
      fi ;;
  esac
  echo "==> 1b. re-reading the residue now that the CP is down"
  WS_SVCS="$(list_ws_svcs)"; SLOTS="$(list_slots)"; HOMES="$(list_homes)"; SNAPS="$(list_snaps)"; APS="$(list_aps)"
  ENGINE_BOXES="$(list_engine_boxes)"
  echo "    workspaces=$(count "$WS_SVCS") pool-instances=$(count "$SLOTS") (engine boxes=$(count "$ENGINE_BOXES")) volumes=$(count "$HOMES") snapshots=$(count "$SNAPS") efs-access-points=$(count "$APS")"
fi

# --- 1c) the speech engine (ADR 0070) ----------------------------------------
# Scaled to 0 before its stack is deleted. Deleting the stack would stop the task anyway,
# but the Cloud Map service in it cannot be deleted while a registered instance is still
# around, and a task that is still shutting down is exactly that — a race that surfaces as
# a stack stuck in DELETE_FAILED long after the reason has scrolled away.
if [ -n "${AF_STACK_TTS:-}" ]; then
  TTS_SERVICE="$(af_stack_output "$AF_STACK_TTS" TtsEcsService)"
  if [ -n "$TTS_SERVICE" ]; then
    echo "==> 1c. stopping the speech engine ($TTS_SERVICE)"
    af_run "${AWS[@]}" ecs update-service --cluster "$CLUSTER" --service "$TTS_SERVICE" \
      --desired-count 0 >/dev/null 2>&1 || true
  fi
fi

# --- 1d) the inference engines (ADR 0071) ------------------------------------
# Same Cloud Map race as the speech engine, and a GPU box on top: an engine left running
# keeps billing $1.26/hour through however long the rest of this teardown takes. Stop the
# task first so its box is idle by the time step 3 terminates it - since ADR 0077 the box is
# an ordinary EC2 instance this script owns, not one Managed Instances drains away for us.
#
# ⚠️ What this does NOT delete is the models bucket — it is Retain, deliberately. Re-fetching
# a 17 GB model from Hugging Face measured 31 minutes at the speed it happened to serve that
# day, and there is no way to know in advance what that speed will be.
if [ -n "${AF_STACK_ENGINES:-}" ]; then
  for out in LlmServiceName ImageServiceName; do
    ENG_SERVICE="$(af_stack_output "$AF_STACK_ENGINES" "$out")"
    # "-" is a role with no model staged, i.e. no service to stop (the output is never empty
    # because an empty Export rolls the stack back).
    case "$ENG_SERVICE" in ""|"-") continue ;; esac
    echo "==> 1d. stopping the engine ($ENG_SERVICE)"
    af_run "${AWS[@]}" ecs update-service --cluster "$CLUSTER" --service "$ENG_SERVICE" \
      --desired-count 0 >/dev/null 2>&1 || true
  done
fi

# --- 2) workspace services ---------------------------------------------------
echo "==> 2. deleting workspace services ($(count "$WS_SVCS"))"
for s in $WS_SVCS; do
  af_run "${AWS[@]}" ecs update-service --cluster "$CLUSTER" --service "$s" --desired-count 0 >/dev/null 2>&1 || true
  af_run "${AWS[@]}" ecs delete-service --cluster "$CLUSTER" --service "$s" --force >/dev/null 2>&1 || true
done

# --- 3) slots and home volumes -----------------------------------------------
if [ -n "$SLOTS" ]; then
  # Slots AND engine boxes. ADR 0077 gave the terminate to whoever owns the box: Managed
  # Instances used to drain an engine box away on its own some minutes after the task went
  # (427-463 s measured), and nothing does that now - the Control Plane would, and it was
  # stopped in step 1. A box left behind is a GPU billing at $1.26/hour with no one watching.
  echo "==> 3. terminating pool instances ($(count "$SLOTS"), of which $(count "$ENGINE_BOXES") engine boxes)"
  # shellcheck disable=SC2086
  af_run "${AWS[@]}" ec2 terminate-instances --instance-ids $SLOTS >/dev/null
  # shellcheck disable=SC2086
  [ "$AF_DRY" = 1 ] || "${AWS[@]}" ec2 wait instance-terminated --instance-ids $SLOTS
fi
if [ -n "$HOMES" ]; then
  echo "==> 3b. deleting home volumes (terminate does not remove them)"
  for v in $HOMES; do
    af_run "${AWS[@]}" ec2 delete-volume --volume-id "$v" >/dev/null 2>&1 || echo "    (skip $v)"
  done
fi

# --- 4) deregister the container instances -----------------------------------
CIS="$("${AWS[@]}" ecs list-container-instances --cluster "$CLUSTER" --query 'containerInstanceArns' --output text 2>/dev/null | txt || true)"
if [ -n "$CIS" ]; then
  echo "==> 4. deregistering container instances ($(count "$CIS"))"
  for ci in $CIS; do
    af_run "${AWS[@]}" ecs deregister-container-instance --cluster "$CLUSTER" --container-instance "$ci" --force >/dev/null 2>&1 || true
  done
fi

# --- 5) EFS access points ----------------------------------------------------
if [ -n "$APS" ]; then
  echo "==> 5. deleting EFS access points ($(count "$APS"))"
  for ap in $APS; do
    af_run "${AWS[@]}" efs delete-access-point --access-point-id "$ap" >/dev/null 2>&1 || true
  done
fi

# --- 6) SSM ------------------------------------------------------------------
# BeginsWith is a NAME prefix, not a path level, so this sweep also takes the parameters
# CloudFormation does not own and would therefore leave behind: the engine active sets the
# Control Plane publishes at /af-ws/engines/<key>/active (ADR 0072 decision 2). Left in place
# they are read by the NEXT deployment's engine boxes, which would sync a checkpoint from a
# bucket that no longer exists.
#
# 30-ingress accepts an SsmPrefix inside /af-ws/, so the sweep can reach the CP secrets
# (cookie-secret, master-key, ...). Those go only with --purge-secrets: without it the
# SsmPrefix subtree is left out here, exactly what 6b would otherwise delete.
WS_PARAMS="$("${AWS[@]}" ssm describe-parameters --parameter-filters "Key=Name,Option=BeginsWith,Values=/af-ws/" \
  --query 'Parameters[].Name' --output text 2>/dev/null | txt || true)"
WS_KEPT=""
if [ "$PURGE_SECRETS" != 1 ] && [ -n "$WS_PARAMS" ] && [ "$SSM_PREFIX_KNOWN" != 1 ]; then
  echo "==> 6. keeping /af-ws/* ($(count "$WS_PARAMS")): SsmPrefix could not be read from the stack or the capture," \
    "and the secrets may be under /af-ws/. Re-run once it can be read, or with --purge-secrets"
  WS_PARAMS=""
fi
if [ "$PURGE_SECRETS" != 1 ] && [ -n "$WS_PARAMS" ]; then
  case "$SSM_PREFIX/" in
    /af-ws/*)
      ws_swept=""
      for p in $WS_PARAMS; do
        case "$p" in
          "$SSM_PREFIX"/*) WS_KEPT="$WS_KEPT${WS_KEPT:+$'\n'}$p" ;;
          *) ws_swept="$ws_swept${ws_swept:+$'\n'}$p" ;;
        esac
      done
      WS_PARAMS="$ws_swept" ;;
  esac
fi
if [ -n "$WS_KEPT" ]; then
  echo "==> 6. keeping $SSM_PREFIX/* ($(count "$WS_KEPT")) inside /af-ws/ — SsmPrefix; --purge-secrets deletes them"
  if [ "$SSM_PREFIX" = /af-ws ]; then
    # Here the secrets share one subtree with the per-workspace keys and the engine active
    # sets, so nothing can be swept without taking the secrets too.
    echo "    ⚠️ SsmPrefix is /af-ws itself: every /af-ws/* parameter is kept, including the engine" \
      "active sets a later deployment's engine boxes would read. Re-run with --purge-secrets to delete them"
  fi
fi
if [ -n "$WS_PARAMS" ]; then
  echo "==> 6. deleting /af-ws/* ($(count "$WS_PARAMS"))"
  for p in $WS_PARAMS; do
    af_run "${AWS[@]}" ssm delete-parameter --name "$p" >/dev/null 2>&1 || true
  done
fi
if [ "$PURGE_SECRETS" = 1 ]; then
  CP_PARAMS="$("${AWS[@]}" ssm describe-parameters --parameter-filters "Key=Name,Option=BeginsWith,Values=$SSM_PREFIX/" \
    --query 'Parameters[].Name' --output text 2>/dev/null | txt || true)"
  echo "==> 6b. deleting $SSM_PREFIX/* ($(count "$CP_PARAMS")) — a rebuild will have to recreate them"
  for p in $CP_PARAMS; do
    af_run "${AWS[@]}" ssm delete-parameter --name "$p" >/dev/null 2>&1 || true
  done
fi

# --- 7) snapshots ------------------------------------------------------------
if [ -n "$SNAPS" ]; then
  echo "==> 7. deleting snapshots ($(count "$SNAPS")): golden / hibernation / backup"
  for s in $SNAPS; do
    af_run "${AWS[@]}" ec2 delete-snapshot --snapshot-id "$s" >/dev/null 2>&1 || echo "    (skip $s)"
  done
fi

# --- 9a) retain: remove deletion protection first (step 8 fails without it) --
if [ "$AF_PERSISTENCE" = retain ] && [ -n "$DB_ID" ]; then
  echo "==> 8pre. removing RDS deletion protection ($DB_ID)"
  af_run "${AWS[@]}" rds modify-db-instance --db-instance-identifier "$DB_ID" \
    --no-deletion-protection --apply-immediately >/dev/null 2>&1 || true
fi

# --- 8a) empty the CFN staging bucket (20-platform will not delete while it has objects) --
#
# CloudFormation cannot delete a bucket that still has contents. Skip this and the
# 20-platform deletion stops at DELETE_FAILED and the teardown dies half way — and a
# teardown that dies half way is the same shape as the reason nobody hit the 51,200-byte
# limit for months (docs/log/73 §73.7.2): a path that is never run is broken without
# anyone finding out. The lifecycle rule (expire after 7 days) helps, but it only makes
# the accident rarer; it does not satisfy the precondition for deletion.
CFN_BUCKET="$(af_stack_output "$AF_STACK_PLATFORM" CfnTemplatesBucket)"
if [ -n "$CFN_BUCKET" ]; then
  echo "==> 8pre2. emptying s3://$CFN_BUCKET (CFN template staging)"
  # The bucket is not versioned, so `s3 rm --recursive` is enough.
  #
  # Never drop the reason for a failure. If the operator only sees "(skip)", then "it was
  # never there" (NoSuchBucket) is indistinguishable from "it could not be emptied"
  # (permissions, object lock) — and the next thing to fail is the 20-platform deletion,
  # by which point the cause is gone. Capture stderr and show it as-is.
  s3_err=""
  if ! s3_err="$(af_run "${AWS[@]}" s3 rm "s3://$CFN_BUCKET" --recursive 2>&1 >/dev/null)"; then
    echo "    ✗ could not empty it: ${s3_err:-(the AWS CLI gave no reason)}" >&2
    echo "      if the 20-platform deletion now stops at DELETE_FAILED, this is why" >&2
    echo "      (CloudFormation cannot delete a bucket with contents). By hand:" >&2
    echo "      aws s3 rm s3://$CFN_BUCKET --recursive --profile $AF_PROFILE --region $AF_REGION" >&2
  fi
fi

# --- 8) stacks in reverse order, one at a time -------------------------------
echo "==> 8. deleting stacks in reverse order, one at a time"
for st in "$AF_STACK_INGRESS" "$AF_STACK_ENGINES" "$AF_STACK_TTS" "$AF_STACK_POOL" "$AF_STACK_PLATFORM" "$AF_STACK_DATA" "$AF_STACK_NETWORK"; do
  [ -n "$st" ] || continue
  if ! af_stack_exists "$st"; then echo "    - $st: already gone"; continue; fi
  echo "    - $st: delete"
  af_run "${AWS[@]}" cloudformation delete-stack --stack-name "$st"
  if [ "$AF_DRY" != 1 ]; then
    # Waiting here is the point. Issued together, the deletion of an exporting stack is
    # cancelled silently and the teardown moves on believing the stack is gone.
    if ! "${AWS[@]}" cloudformation wait stack-delete-complete --stack-name "$st"; then
      echo "ERROR: $st was not deleted. Read the CloudFormation events" >&2
      echo "       (typically an importer is still alive, or leftover runtime resources depend on it)" >&2
      exit 1
    fi
    echo "      done"
  fi
done

# --- 8b) the NAT gateway's Elastic IP ----------------------------------------
# After the network stack: until the NAT gateway is gone the address is still attached to it.
# The capture records what happened, because it is what a rebuild reads: kept, it names the
# allocation id (capture-env.sh already copied it from the stack's output; set here as well for a
# capture that predates that); released, the id is blanked so a rebuild does not ask for an
# address that no longer exists.
# The facts first, the parameter last: a run cut off between them still knows which address it was
# about, and a re-run repairs the rest.
record_nat_eip() {  # record_nat_eip <fate>
  set_capture_env AF_NAT_EIP_ALLOCATION "$NAT_EIP_ALLOC" AF_NAT_EIP_ADDRESS "$NAT_EIP_ADDR" AF_NAT_EIP_FATE "$1"
}
# nat_eip_release: releases the address once it is certain to be ours to release. The network stack
# must be read as absent (a throttled read taken for "gone" would free the address of a live NAT
# gateway), and the address is read again: still allocated, still unattached (one that was attached
# elsewhere after the stack went must not be taken, and AWS would detach it), still allocated by
# 00-network. Sets NAT_EIP_FATE to released, or leaves it and says why.
nat_eip_release() {
  local now rc=0
  if [ "$AF_DRY" = 1 ]; then echo "DRY: ec2 release-address --allocation-id $NAT_EIP_ALLOC"; NAT_EIP_FATE=released; return 0; fi
  if ! now="$(af_stack_status "$AF_STACK_NETWORK")"; then
    echo "    ⚠️ not released: the network stack could not be read" >&2; return 1
  fi
  if [ -n "$now" ]; then echo "    ⚠️ not released: $AF_STACK_NETWORK is still $now" >&2; return 1; fi
  nat_eip_describe "$NAT_EIP_ALLOC" || rc=$?
  case "$rc" in
    1) NAT_EIP_FATE=released; return 0 ;;
    2) echo "    ⚠️ not released: $NAT_ROW_ERR" >&2; return 1 ;;
  esac
  if [ "$NAT_ROW_OWN" != 1 ]; then echo "    ⚠️ not released: $NAT_EIP_ALLOC is no longer an address $AF_STACK_NETWORK allocated" >&2; return 1; fi
  if [ -n "$NAT_ROW_ASSOC" ] && [ "$NAT_ROW_ASSOC" != None ]; then
    echo "    ⚠️ not released: $NAT_EIP_ALLOC is attached to something now ($NAT_ROW_ASSOC)" >&2; return 1
  fi
  if nat_err="$("${AWS[@]}" ec2 release-address --allocation-id "$NAT_EIP_ALLOC" 2>&1)"; then NAT_EIP_FATE=released; return 0; fi
  # A lost answer is not a failure: ask again what is true.
  rc=0; nat_eip_describe "$NAT_EIP_ALLOC" || rc=$?
  if [ "$rc" = 1 ]; then NAT_EIP_FATE=released; return 0; fi
  echo "    ⚠️ not released: $(printf '%s' "$nat_err" | tail -1) — it is still allocated and billed" >&2
  return 1
}
NAT_EIP_FATE="" NAT_EIP_INCOMPLETE=0
case "$NAT_EIP_STATE" in
  allocated)
    NAT_EIP_FATE=kept
    if [ "$NAT_EIP_OWN" = 1 ] && [ "$NAT_EIP_CHOICE" = release ]; then
      echo "==> 8b. releasing the NAT Elastic IP $NAT_EIP_ADDR ($NAT_EIP_ALLOC)"
      if nat_eip_release; then
        # The parameter is blanked only once the facts are safely written: a run cut off between
        # the two still has the id, and a re-run finds the address gone and finishes the record.
        if record_nat_eip released; then set_capture_param 00-network NatEipAllocationId "" || true
        else NAT_EIP_INCOMPLETE=1; fi
      else
        # Not done: the capture keeps naming it and says a release is pending, and the run ends in
        # failure so the wrapper keeps its resume marker and the same command finishes it.
        NAT_EIP_FATE=pending-release; NAT_EIP_INCOMPLETE=1
        record_nat_eip pending-release
        set_capture_param 00-network NatEipAllocationId "$NAT_EIP_ALLOC" || true
      fi
    else
      record_nat_eip kept
      set_capture_param 00-network NatEipAllocationId "$NAT_EIP_ALLOC" || true
    fi ;;
  gone)
    # The capture names an address that no longer exists; a rebuild from it would be refused.
    NAT_EIP_FATE=gone
    if set_capture_env AF_NAT_EIP_ALLOCATION "$NAT_EIP_ALLOC" AF_NAT_EIP_FATE released; then
      set_capture_param 00-network NatEipAllocationId "" || true
    fi ;;
esac

# --- 9b) what retain kept ----------------------------------------------------
if [ "$AF_PERSISTENCE" = retain ]; then
  if [ "$PURGE_RETAINED" = 1 ]; then
    # Never swallow a failure here. When something retain kept fails to delete it is hard
    # to see: the stacks are gone, so CloudFormation says nothing and only the bill
    # remains. The common case is an EFS that still has mount targets (`FileSystemInUse`).
    # So catch the error, print it, and at the end look the resource up again to confirm
    # it is really gone.
    SNAP_ID="$("${AWS[@]}" rds describe-db-snapshots --snapshot-type manual \
      --query "DBSnapshots[?starts_with(DBSnapshotIdentifier,'$AF_STACK_DATA')].DBSnapshotIdentifier" \
      --output text 2>/dev/null | txt || true)"
    for s in $SNAP_ID; do
      echo "==> 9. deleting the RDS final snapshot $s"
      if [ "$AF_DRY" = 1 ]; then
        echo "DRY: rds delete-db-snapshot --db-snapshot-identifier $s"
      else
        err="$("${AWS[@]}" rds delete-db-snapshot --db-snapshot-identifier "$s" 2>&1)" \
          || echo "    ⚠️ not deleted: $(printf '%s' "$err" | tail -1)"
      fi
    done
    for fs in $RETAINED_EFS; do
      echo "==> 9b. deleting the retained EFS $fs"
      if [ "$AF_DRY" = 1 ]; then
        echo "DRY: efs delete-file-system --file-system-id $fs"
      else
        err="$("${AWS[@]}" efs delete-file-system --file-system-id "$fs" 2>&1)" \
          || echo "    ⚠️ not deleted: $(printf '%s' "$err" | tail -1)"
      fi
    done
    # AWS refuses to delete a vault that still holds recovery points, and deleting a point
    # is asynchronous (it sits in DELETING for a while), so wait for the vault to empty. A
    # deployment that went retain before 10-data declared backups has no vault at all.
    for v in $(list_vaults); do
      RPS="$(list_recovery_points "$v")"
      echo "==> 9c. deleting $(count "$RPS") EFS recovery points and the vault $v"
      for rp in $RPS; do
        if [ "$AF_DRY" = 1 ]; then
          echo "DRY: backup delete-recovery-point --backup-vault-name $v --recovery-point-arn $rp"
        else
          err="$("${AWS[@]}" backup delete-recovery-point --backup-vault-name "$v" \
            --recovery-point-arn "$rp" 2>&1)" || echo "    ⚠️ not deleted: $rp: $(printf '%s' "$err" | tail -1)"
        fi
      done
      if [ "$AF_DRY" = 1 ]; then
        echo "DRY: backup delete-backup-vault --backup-vault-name $v"
        continue
      fi
      for _ in $(seq 1 "$VAULT_WAIT_TRIES"); do
        [ -z "$(list_recovery_points "$v")" ] && break
        sleep "$VAULT_WAIT_SEC"
      done
      still="$(list_recovery_points "$v")"
      if [ -n "$still" ]; then
        # Typically a backup job that started before the plan went: its point cannot be
        # deleted while it is being created, and appears once the job finishes.
        echo "    ⚠️ $(count "$still") recovery points still in $v after $((VAULT_WAIT_TRIES * VAULT_WAIT_SEC))s" \
          "(a backup job still running?) — re-run with --purge-retained later"
      fi
      err="$("${AWS[@]}" backup delete-backup-vault --backup-vault-name "$v" 2>&1)" \
        || echo "    ⚠️ not deleted: $(printf '%s' "$err" | tail -1)"
    done
  else
    echo "==> 9. persistence=retain: kept the RDS final snapshot, EFS $RETAINED_EFS and the EFS backup vault (--purge-retained deletes them)"
  fi
fi

# --- 10) task definitions ----------------------------------------------------
# `--family-prefix af-ws` returned 0 while 9 were ACTIVE (measured), so list without the
# prefix and filter here. With `--max-items`, --output text also mixes in a trailing
# pagination token (`None`) as its own line, so only pass lines shaped like an ARN.
echo "==> 10. task definitions"
TDS="$("${AWS[@]}" ecs list-task-definitions --status ACTIVE --query 'taskDefinitionArns' --output text 2>/dev/null \
  | txt | grep -E '/(af-ws-|af-.*-cp|af-.*-voicevox)' || true)"
for td in $TDS; do
  af_run "${AWS[@]}" ecs deregister-task-definition --task-definition "$td" >/dev/null 2>&1 || true
done
[ -n "$TDS" ] && echo "    deregistered $(count "$TDS")"

# --- 11) ACM validation CNAMEs -----------------------------------------------
# Deleting the certificate leaves `_<hash>.<fqdn>` in the zone. A DELETE needs the TTL and
# the value to match exactly, so send back what is currently there, unchanged.
if [ -n "$HOSTED_ZONE" ]; then
  REC="$("${AWS[@]}" route53 list-resource-record-sets --hosted-zone-id "$HOSTED_ZONE" \
    --query "ResourceRecordSets[?Type=='CNAME'&&ends_with(Name,'.$AF_FQDN.')].[Name,TTL,ResourceRecords[0].Value]" \
    --output text 2>/dev/null || true)"
  if [ -n "${REC// /}" ]; then
    echo "==> 11. deleting ACM validation CNAMEs"
    printf '%s\n' "$REC" | while IFS=$'\t' read -r name ttl value; do
      [ -n "$name" ] || continue
      case "$name" in _*) ;; *) continue ;; esac
      echo "    - $name"
      # af_run here would send its own DRY line to >/dev/null too, giving a dry-run that
      # looks like it does nothing. Spelling the branch out is the honest form.
      if [ "$AF_DRY" = 1 ]; then
        echo "      DRY: route53 DELETE $name CNAME $value (TTL $ttl)"
      else
        "${AWS[@]}" route53 change-resource-record-sets --hosted-zone-id "$HOSTED_ZONE" \
          --change-batch "{\"Changes\":[{\"Action\":\"DELETE\",\"ResourceRecordSet\":{\"Name\":\"$name\",\"Type\":\"CNAME\",\"TTL\":$ttl,\"ResourceRecords\":[{\"Value\":\"$value\"}]}}]}" >/dev/null 2>&1 \
          || echo "      (skip — the contents changed; check with list-resource-record-sets)"
      fi
    done
  fi
fi

# --- 12) sweep (confirm the zeroes) ------------------------------------------
# Reap once more here; counting is not enough. A slot the CP raised while the stacks were
# being deleted, or a home volume that slot created, can still be around (same reason as
# 1b above, for the window between "deletion started" and "the CP died"). Nothing is
# running any more, so by definition everything found here is residue.
if [ "$AF_DRY" != 1 ]; then
  late_slots="$(list_slots)"
  if [ -n "${late_slots// /}" ]; then
    echo "==> late arrivals: terminating $late_slots"
    # shellcheck disable=SC2086
    "${AWS[@]}" ec2 terminate-instances --instance-ids $late_slots >/dev/null 2>&1 || true
    # shellcheck disable=SC2086
    "${AWS[@]}" ec2 wait instance-terminated --instance-ids $late_slots 2>/dev/null || true
  fi
  for v in $(list_homes); do
    echo "==> late arrival: deleting volume $v"
    "${AWS[@]}" ec2 delete-volume --volume-id "$v" >/dev/null 2>&1 || echo "    (skip $v)"
  done
  for sn in $(list_snaps); do
    echo "==> late arrival: deleting snapshot $sn"
    "${AWS[@]}" ec2 delete-snapshot --snapshot-id "$sn" >/dev/null 2>&1 || echo "    (skip $sn)"
  done
fi

echo ""
echo "==> sweep (anything that is not 0 is residue)"
left() { printf '    %-22s %s\n' "$1" "$(count "$2")"; }
left "cfn stacks" "$(for st in "$AF_STACK_INGRESS" "$AF_STACK_ENGINES" "$AF_STACK_TTS" "$AF_STACK_POOL" "$AF_STACK_PLATFORM" "$AF_STACK_DATA" "$AF_STACK_NETWORK"; do
  [ -n "$st" ] && af_stack_exists "$st" && echo "$st"; done || true)"
left "ec2 instances" "$("${AWS[@]}" ec2 describe-instances --filters "Name=tag:af-pool,Values=$CLUSTER" \
  "Name=instance-state-name,Values=pending,running,stopping,stopped" \
  --query 'Reservations[].Instances[].InstanceId' --output text 2>/dev/null | txt || true)"
left "ebs volumes" "$("${AWS[@]}" ec2 describe-volumes --filters "Name=tag:af-pool,Values=$CLUSTER" \
  --query 'Volumes[].VolumeId' --output text 2>/dev/null | txt || true)"
left "snapshots" "$("${AWS[@]}" ec2 describe-snapshots --owner-ids self --filters "Name=tag:af-pool,Values=$CLUSTER" \
  --query 'Snapshots[].SnapshotId' --output text 2>/dev/null | txt || true)"
left "ecs clusters" "$("${AWS[@]}" ecs list-clusters --query 'clusterArns' --output text 2>/dev/null | txt | grep -F "/$CLUSTER" || true)"
left "task definitions" "$("${AWS[@]}" ecs list-task-definitions --status ACTIVE --query 'taskDefinitionArns' \
  --output text 2>/dev/null | txt | grep -E '/(af-ws-|af-.*-cp|af-.*-voicevox)' || true)"
left "log groups /af" "$("${AWS[@]}" logs describe-log-groups --log-group-name-prefix /af \
  --query 'logGroups[].logGroupName' --output text 2>/dev/null | txt || true)"
# EFS and RDS are the only resources that can outlive the stacks (Persistence=retain), so go as
# far as counting them — every cycle's, not just the live stack's. Kept on purpose by retain they
# are not residue, so say which of the two it is.
# The planned IDs are looked up one by one (a file system whose tags were lost is still found),
# and the CloudFormation-tag listing is read again for ones the plan never saw.
# Only "not found" means gone. Any other failure leaves the ID unchecked, and an unchecked ID
# makes the count unknown: a number printed after a lookup that could not run would read as a
# verified one. "Not found" is the error code and operation of the CLI's own heading, never a
# substring of the message (a role name can contain the word).
efs_unknown=0
efs_unchecked=""
efs_fresh="$(list_efs)" || efs_unknown=1
efs_left=""
for fs in $RETAINED_EFS; do
  if efs_describe --file-system-id "$fs" --query 'FileSystems[].FileSystemId' --output text; then
    efs_left="$efs_left${efs_left:+$'\n'}$EFS_OUT"
  elif ! printf '%s' "$EFS_ERR" | grep -q '(FileSystemNotFound) when calling the DescribeFileSystems operation'; then
    efs_unchecked="$efs_unchecked${efs_unchecked:+ }$fs"; efs_unknown=1
  fi
done
efs_left="$(printf '%s\n' "$efs_left" "$efs_fresh" | txt | sort -u)"
efs_count="$(count "$efs_left")"
[ "$efs_unknown" = 0 ] || efs_count="unknown ($efs_count confirmed there${efs_unchecked:+, could not check: $efs_unchecked}; the lookup failed, check by hand)"
rds_left="$("${AWS[@]}" rds describe-db-instances \
  --query "DBInstances[?starts_with(DBInstanceIdentifier,'$AF_STACK_DATA')].DBInstanceIdentifier" \
  --output text 2>/dev/null | txt || true)"
snap_left="$("${AWS[@]}" rds describe-db-snapshots --snapshot-type manual \
  --query "DBSnapshots[?starts_with(DBSnapshotIdentifier,'$AF_STACK_DATA')].DBSnapshotIdentifier" \
  --output text 2>/dev/null | txt || true)"
vault_left="$(list_vaults)"
if [ "$AF_PERSISTENCE" = retain ] && [ "$PURGE_RETAINED" != 1 ]; then
  printf '    %-22s %s\n' "efs (kept by retain)" "$efs_count"
  printf '    %-22s %s\n' "rds snap (retain)" "$(count "$snap_left")"
  printf '    %-22s %s\n' "efs vault (retain)" "$(count "$vault_left")"
  left "rds instances" "$rds_left"
else
  printf '    %-22s %s\n' "efs filesystems" "$efs_count"
  left "rds instances" "$rds_left"
  left "rds snapshots" "$snap_left"
  left "efs backup vaults" "$vault_left"
fi

cat <<EOF

==> torn down: ${AF_FQDN:-this deployment}
    rebuild it: deploy/aws/ecs/standup.sh --profile $AF_PROFILE --region $AF_REGION
    ⚠️ ECR is empty (it went with the stack), so standup will crane copy from GHCR again.
    kept: hosted zone $HOSTED_ZONE / $SSM_PREFIX/* $([ "$PURGE_SECRETS" = 1 ] && echo '(deleted)')
EOF
case "$NAT_EIP_FATE" in
  gone)     echo "    nat eip: $NAT_EIP_ALLOC was already released; a rebuild takes a new address" ;;
  pending-release) echo "    nat eip: ${NAT_EIP_ADDR:+$NAT_EIP_ADDR }(${NAT_EIP_ALLOC:-unknown}) is NOT released yet (see above); run this command again to finish it" ;;
  kept)     echo "    nat eip: $NAT_EIP_ADDR ($NAT_EIP_ALLOC) is KEPT and billed while unattached (about \$3.6 a month); a rebuild from the capture reuses it. To free it: aws ec2 release-address --allocation-id $NAT_EIP_ALLOC (then a rebuild takes a new address)" ;;
  released)
    if [ "$AF_DRY" = 1 ]; then echo "    nat eip: $NAT_EIP_ADDR ($NAT_EIP_ALLOC) WOULD BE released (--dry-run); a rebuild would take a new address"
    else echo "    nat eip: $NAT_EIP_ADDR ($NAT_EIP_ALLOC) was RELEASED; a rebuild takes a new address (the outbound IP changes)"; fi ;;
esac

# The release was chosen and is not done, or the capture could not be written: a success here
# would let the wrapper drop its resume marker and leave the address billed.
if [ "$NAT_EIP_INCOMPLETE" = 1 ] || [ "$CAPTURE_WRITE_FAILED" = 1 ]; then
  echo "" >&2
  echo "ERROR: the NAT Elastic IP release or the capture update did not finish (see above). Everything else ran; run the same command again to finish it." >&2
  exit 1
fi

# Everything above ran, but on a residue read while the CP may still have been working.
if [ "$CP_UNCONFIRMED" = 1 ]; then
  echo "" >&2
  echo "ERROR: step 1 could not confirm that the CP's task had STOPPED, so it may have raised" >&2
  echo "       a slot or a workspace service after the residue was read. Once it has stopped," >&2
  echo "       re-run: deploy/aws/ecs/teardown.sh --profile $AF_PROFILE --region $AF_REGION --stack $STACK --yes" >&2
  exit 1
fi
