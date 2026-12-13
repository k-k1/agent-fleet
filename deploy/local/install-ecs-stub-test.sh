#!/usr/bin/env bash
# Stub test for deploy/release/dist-repo/install-ecs.sh (the CloudShell entry point of an ECS
# build). A fake release (file://) carries the repository's real deploy/aws/ecs/example/ and
# recording stand-ins for standup.sh, update.sh and capture-env.sh; aws and crane are stubs on
# PATH that answer the way the real CLIs do (error texts included: absence is read from them).
# Nothing reaches AWS or the network.
#
#   deploy/local/install-ecs-stub-test.sh
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
INSTALL="$ROOT/deploy/release/dist-repo/install-ecs.sh"
W="$(mktemp -d)"; trap 'rm -rf "$W"' EXIT
LOG="$W/log"; export STUB_LOG="$LOG"
STATE="$W/aws-state"; mkdir -p "$STATE"

fail() { echo "NG: $1"; echo "--- log ---"; cat "$LOG" 2>/dev/null || true; exit 1; }
hasx() { grep -qxF -- "$1" "$LOG" || fail "expected as a whole line in the log: $1"; }
has() { grep -qF -- "$1" "$LOG" || fail "expected in the log: $1"; }
hasnt() { ! grep -qF -- "$1" "$LOG" || fail "not expected in the log: $1"; }
VER=9.9.9
ACCT=123456789012
GHCR_DIGEST=sha256:1111111111111111111111111111111111111111111111111111111111111111

# ---- the fake release -------------------------------------------------------
mk_release() { # mk_release <dir> <version> [noupdate]: noupdate leaves the compose update.sh out
  local d="$1" v="$2" b="$1/stage/agent-fleet-$2/aws/ecs"
  mkdir -p "$b" "$d/v$v"
  cp -R "$ROOT/deploy/aws/ecs/example" "$b/example"
  for s in standup.sh update.sh capture-env.sh pause.sh teardown.sh; do
    cat > "$b/$s" <<'EOF'
#!/usr/bin/env bash
# a recording stand-in; standup.sh's real one takes --params-dir
kind=redirected; [ -t 0 ] && kind=tty
# pause.sh and teardown.sh must get /dev/null: under curl | bash their stdin would be the script itself.
case "$(basename "$0")" in pause.sh|teardown.sh) [ "$(readlink /proc/self/fd/0 2>/dev/null)" != /dev/null ] || kind=devnull ;; esac
printf '%s VERSION=%s stdin=%s %s\n' "$(basename "$0")" "${VERSION:-}" "$kind" "$*" >> "$STUB_LOG"
# STUB_REPLACE_ON_PLAN=1: another operator replaces the stack while teardown's plan is shown.
if [ "$(basename "$0")" = teardown.sh ] && [ "${STUB_REPLACE_ON_PLAN:-0}" = 1 ] && [[ " $* " != *" --yes "* ]]; then echo arn:replaced > "$STUB_STATE/stackid"; fi
# STUB_UPDATE_ON_PLAN=1: the same stack is updated (say, its SsmPrefix) while the plan is shown.
if [ "$(basename "$0")" = teardown.sh ] && [ "${STUB_UPDATE_ON_PLAN:-0}" = 1 ] && [[ " $* " != *" --yes "* ]]; then date +%s%N > "$STUB_STATE/stackupd"; fi
# STUB_LC_FAIL=1: pause.sh and teardown.sh stop part way (a lost session, a failed wait).
case "$(basename "$0")" in pause.sh|teardown.sh) [ "${STUB_LC_FAIL:-0}" != 1 ] || exit 7 ;; esac
# STUB_LC_FAIL_YES=1: the same, only for the run that deletes (the plan before it is fine).
case "$(basename "$0")" in pause.sh|teardown.sh) [[ " $* " != *" --yes "* ]] || [ "${STUB_LC_FAIL_YES:-0}" != 1 ] || exit 7 ;; esac
# STUB_PLAN_PENDING=1: the plan says what the real one says when the record holds a release that
# was chosen for this very deployment and did not finish.
if [ "$(basename "$0")" = teardown.sh ] && [ "${STUB_PLAN_PENDING:-0}" = 1 ] && [[ " $* " != *" --yes "* ]]; then
  echo "    nat eip        : 203.0.113.9 (eipalloc-KEPT) is released after the network stack: the release chosen on the earlier run is carried on"
fi
# standup.sh: what it is actually given for 00-network (the parameter directory it reads).
if [ "$(basename "$0")" = standup.sh ]; then
  a="$*"; d="${a#*--params-dir }"; d="${d%% *}"
  echo "standup-nat=$(sed -n 's/^NatEipAllocationId=//p' "$d/params/00-network" 2>/dev/null | tail -1)" >> "$STUB_LOG"
fi
# The flags this teardown.sh understands are named here, as the real one's usage does: the installer
# looks for them before passing one. (--keep-nat-eip --release-nat-eip)
# STUB_UPDATE_FAIL=1: update.sh moves the ingress stack's ImageTag, then fails on a later stack.
if [ "$(basename "$0")" = update.sh ]; then
  echo "$VERSION" > "$STUB_STATE/stack"
  [ "${STUB_UPDATE_FAIL:-0}" != 1 ] || exit 1
fi
# A build (--yes) leaves the ingress stack behind, at the image tag it was given.
if [ "$(basename "$0")" = standup.sh ] && [[ " $* " == *" --yes "* ]]; then
  a="$*"; t="${a#*--image-tag }"; echo "${t%% *}" > "$STUB_STATE/stack"
fi
# capture-env.sh writes its record in place, file by file; STUB_CAPTURE_FAIL=1 fails after
# emptying one, the way a throttled read part way does.
if [ "$(basename "$0")" = capture-env.sh ]; then
  set -- "$@"; prof="" reg="" st=af-ecs-ingress
  while [ $# -gt 0 ]; do case "$1" in --profile) prof="$2"; shift ;; --region) reg="$2"; shift ;; --stack) st="$2"; shift ;; esac; shift; done
  key="$prof.$reg"; [ "$st" = af-ecs-ingress ] || key="$key.$st"
  d="$AF_DEPLOY_STATE_DIR/$key"; mkdir -p "$d/params"
  echo "capture-into $AF_DEPLOY_STATE_DIR" >> "$STUB_LOG"
  : > "$d/params/10-data"
  [ "${STUB_CAPTURE_FAIL:-0}" != 1 ] || exit 1
  # STUB_CAPTURE_SKIP=<file>: a throttled read taken for "no such stack" skips that file, exit 0.
  for f in 00-network 10-data 20-platform 30-ingress; do
    [ "$f" = "${STUB_CAPTURE_SKIP:-}" ] && { rm -f "$d/params/$f"; continue; }
    echo "Key=$f" > "$d/params/$f"
  done
  echo "Fqdn=af.example.test" >> "$d/params/30-ingress"
  # STUB_LT: the ingress stack's Ec2SlotLaunchTemplate; STUB_CAPTURE_POOL=1 also records a pool stack.
  [ -z "${STUB_LT:-}" ] || echo "Ec2SlotLaunchTemplate=$STUB_LT" >> "$d/params/30-ingress"
  [ "${STUB_CAPTURE_POOL:-0}" != 1 ] || echo "Key=pool" > "$d/params/40-ec2-pool"
  dev=0; ! grep -q '^AF_DEV_DEPLOY=1' "$d/env" 2>/dev/null || dev=1
  printf 'AF_IMAGE_TAG=%s\nAF_DEV_DEPLOY=%s\n' "$(cat "$STUB_STATE/stack" 2>/dev/null)" "$dev" > "$d/env"
fi
EOF
    chmod +x "$b/$s"
  done
  # The real template: the installer reads the fixed ECR repository names from it.
  mkdir -p "$b/cfn"; cp "$ROOT/deploy/aws/ecs/cfn/20-platform.yaml" "$b/cfn/"
  mkdir -p "$b/../ec2-single"; cp "$ROOT/deploy/aws/ec2-single/cfn.yaml" "$ROOT/deploy/aws/ec2-single/stack-policy.json" \
        "$ROOT/deploy/aws/ec2-single/lib.sh" "$ROOT/deploy/aws/ec2-single/pause.sh" "$ROOT/deploy/aws/ec2-single/teardown.sh" "$b/../ec2-single/"
  # The compose update.sh the ec2-single upgrade runs on the instance: it records its run and
  # moves VERSION in .env and the running Control Plane. STUB_UPD_DRY_RC=3: the release changes
  # a compose file (a diff between the releases) and this host's Caddyfile differs (a diff that
  # may hold the host's secrets). STUB_UPD_PARTIAL=1: .env moved, then the start failed.
  if [ "${3:-}" != noupdate ]; then
    cat > "$1/stage/agent-fleet-$2/update.sh" <<'EOF'
#!/usr/bin/env bash
echo "update.sh AF_VERSION=$AF_VERSION args=$* base=${AF_DIST_URL_BASE:-} in=${PWD##*/}" >> "$STUB_LOG"
echo "==> upgrading to $AF_VERSION"
if [ "${STUB_UPD_DRY_RC:-0}" = 3 ]; then
  echo "--- docker-compose.yml: changed in $AF_VERSION (diff 9.9.8 -> $AF_VERSION)"; echo "+release-change"
  echo "--- Caddyfile: differs from the $AF_VERSION bundle (diff yours -> $AF_VERSION)"; echo "+host-secret-header"
  echo "STOP: the $AF_VERSION bundle changes docker-compose.yml Caddyfile."
fi
# STUB_CHANGE_AFTER_DRY=1: the host's compose files change after the dry run (an edit, another
# upgrade); =2: .env gains a key.
case " $* " in *" --dry-run "*) [ "${STUB_CHANGE_AFTER_DRY:-0}" != 1 ] || echo "# edited" >> .env.example
                                  [ "${STUB_CHANGE_AFTER_DRY:-0}" != 2 ] || echo "NEWKEY=1" >> .env
                                  exit "${STUB_UPD_DRY_RC:-0}" ;; esac
if [ "${STUB_UPD_DRY_RC:-0}" = 3 ]; then case " $* " in *" --bundle-reviewed "*) ;; *) exit 3 ;; esac; fi
[ "${STUB_UPD_RC:-0}" = 0 ] || exit "$STUB_UPD_RC"
sed -i "s/^VERSION=.*/VERSION=$AF_VERSION/" .env
if [ "${STUB_UPD_PARTIAL:-0}" = 1 ]; then echo down > "$STUB_STATE/cp-health"; echo down > "$STUB_STATE/public-health"; echo "ERROR: docker compose up -d failed"; exit 1; fi
echo "$AF_VERSION" > "$STUB_STATE/cp-tag"; echo ok > "$STUB_STATE/cp-health"; [ "${STUB_PUBLIC_DOWN:-0}" = 1 ] || echo ok > "$STUB_STATE/public-health"
EOF
    chmod +x "$1/stage/agent-fleet-$2/update.sh"
  fi
  ( cd "$d/stage" && tar czf "$d/v$v/agent-fleet-$v.tar.gz" "agent-fleet-$v" )
  ( cd "$d/v$v" && sha256sum "agent-fleet-$v.tar.gz" > SHA256SUMS )
}
mk_release "$W/rel" "$VER"

# ---- stubs ------------------------------------------------------------------
mkdir -p "$W/bin"
cat > "$W/bin/aws" <<'EOF'
#!/usr/bin/env bash
# The ingress stack exists when $STUB_STATE/stack holds its ImageTag. An SSM parameter is a file
# holding the JSON it was put with.
echo "aws $*" >> "$STUB_LOG"
args="$*"
# STUB_EAT_STDIN=1: a command that reads its stdin, as the script's own source under curl | bash.
[ "${STUB_EAT_STDIN:-0}" != 1 ] || cat > /dev/null
ssm_file() { local n="${args#*--name }"; n="${n%% *}"; printf '%s' "$STUB_STATE/ssm${n//\//_}"; }
case "$args" in
  *"configure get cli_history"*) [ "${STUB_CLI_HISTORY:-0}" = 1 ] && echo enabled; exit 0 ;;
  *"configure get region"*) [ -z "${STUB_PROFILE_REGION:-}" ] || echo "$STUB_PROFILE_REGION"; exit 0 ;;
  *"configure set"*) exit 0 ;;
  *"get-caller-identity --query Account"*) echo 123456789012 ;;
  *"sts get-caller-identity"*) echo "cfg=${AWS_CONFIG_FILE:-} creds=${AWS_SHARED_CREDENTIALS_FILE:-}" >> "$STUB_LOG"
    printf '123456789012\tarn:aws:sts::123456789012:assumed-role/x/y\n' ;;
  # ec2-single, stack afs: it exists when $STUB_STATE/ec2 holds its status. The instance's data
  # volume is $STUB_STATE/srv, its Control Plane's image tag $STUB_STATE/cp-tag, its /healthz on
  # the host $STUB_STATE/cp-health and the public one (AF_HEALTH_URL) $STUB_STATE/public-health:
  # STUB_PUBLIC_DOWN=1 keeps the public one down (the proxy does not start).
  *"cloudformation describe-stacks --stack-name afs "*|*"cloudformation describe-stacks --stack-name arn:aws:cloudformation:ap-northeast-3:123456789012:stack/afs/"*)
    [ -s "$STUB_STATE/ec2" ] || { echo "An error occurred (ValidationError) when calling the DescribeStacks operation: Stack with id afs does not exist" >&2; exit 254; }
    case "$args" in
      # STUB_NOT_EC2=1: the stack has none of this template's parameters (an ECS stack).
      *"Parameters[].ParameterKey"*) if [ "${STUB_NOT_EC2:-0}" = 1 ]; then printf 'ImageTag\tFqdn\n'; else printf 'Persistence\tDataVolumeSizeGb\tLatestUbuntuAmi\tSsmPrefix\tFqdn\n'; fi ;;
      *StackStatus*) [ ! -e "$STUB_STATE/throttle" ] || { echo "An error occurred (Throttling) when calling the DescribeStacks operation: Rate exceeded" >&2; exit 254; }
        case "$args" in *StackId*) printf '%s\tarn:aws:cloudformation:ap-northeast-3:123456789012:stack/afs/e1\tNone\n' "$(cat "$STUB_STATE/ec2")" ;; *) cat "$STUB_STATE/ec2" ;; esac ;;
      *StackId*) echo "arn:aws:cloudformation:ap-northeast-3:123456789012:stack/afs/e1" ;;
      *"'Fqdn'"*) echo afs.example.test ;;
      *"'Persistence'"*) echo "${STUB_PERSISTENCE:-retain}" ;;
      *"'InstanceType'"*) echo "${STUB_INSTANCE_TYPE:-t3.large}" ;;
      *"'SsmPrefix'"*) echo "${STUB_SSM_PREFIX-/agent-fleet/afs}" ;;
      *"'DataSnapshotId'"*) cat "$STUB_STATE/snap" 2>/dev/null || true ;;
      *"'ClientSecretName'"*) sed -n 's/.*"ParameterKey":"ClientSecretName","ParameterValue":"\([^"]*\)".*/\1/p' "$STUB_STATE/ec2-params.json" ;;
    esac ;;
  *"cloudformation create-stack --stack-name afs "*)
    echo "$args" > "$STUB_STATE/ec2-create"
    p="${args#*--parameters file://}"; p="${p%% *}"; cp "$p" "$STUB_STATE/ec2-params.json"
    [ "${STUB_EC2_RACE:-0}" != 1 ] || { echo "An error occurred (AlreadyExistsException) when calling the CreateStack operation: Stack [afs] already exists" >&2; exit 254; }
    echo CREATE_COMPLETE > "$STUB_STATE/ec2"
    v="$(sed -n 's/.*"ParameterKey":"Version","ParameterValue":"\([^"]*\)".*/\1/p' "$p")"; echo "$v" > "$STUB_STATE/boot-version"
    sed -n 's/.*"ParameterKey":"DataSnapshotId","ParameterValue":"\([^"]*\)".*/\1/p' "$p" > "$STUB_STATE/snap"
    # The first boot: as on the instance, current links to the directory the release went into.
    # STUB_FIRSTBOOT_FAIL=1: it stopped before that (agent-fleet-boot.service failed).
    # A volume from a snapshot holds 9.9.7, serving STUB_SNAP_DOMAIN; STUB_SNAP_NOCURRENT=1: no
    # current link on it (a manual install), so nothing starts.
    if [ -s "$STUB_STATE/snap" ]; then
      if [ "${STUB_SNAP_NOCURRENT:-0}" != 1 ]; then
        mkdir -p "$STUB_STATE/srv/agent-fleet-9.9.7"; ln -sfn agent-fleet-9.9.7 "$STUB_STATE/srv/current"
        printf 'VERSION=9.9.7\nPUBLIC_DOMAIN=%s\n' "${STUB_SNAP_DOMAIN:-afs.example.test}" > "$STUB_STATE/srv/current/.env"
        echo 9.9.7 > "$STUB_STATE/cp-tag"; echo ok > "$STUB_STATE/cp-health"; echo ok > "$STUB_STATE/public-health"
      fi
    elif [ "${STUB_FIRSTBOOT_FAIL:-0}" = 1 ]; then echo failed > "$STUB_STATE/boot-state"
    else
      mkdir -p "$STUB_STATE/srv/agent-fleet-$v"; ln -sfn "agent-fleet-$v" "$STUB_STATE/srv/current"
      echo "VERSION=$v" > "$STUB_STATE/srv/current/.env"; echo "$v" > "$STUB_STATE/cp-tag"; echo ok > "$STUB_STATE/cp-health"; [ "${STUB_PUBLIC_DOWN:-0}" = 1 ] || echo ok > "$STUB_STATE/public-health"
    fi
    # STUB_CREATE_LOST=1: AWS accepted the create, and its answer was lost.
    [ "${STUB_CREATE_LOST:-0}" != 1 ] || { echo "Read timeout on endpoint URL" >&2; exit 255; }
    echo "arn:aws:cloudformation:ap-northeast-3:123456789012:stack/afs/e1" ;;
  *"cloudformation wait stack-create-complete --stack-name afs"*) ;;
  # The ec2-single lifecycle: the instance's state is $STUB_STATE/inst-state (running by default),
  # the stack goes when it is deleted, and every call that changes something is in the log.
  *"cloudformation delete-stack --stack-name arn:aws:cloudformation:ap-northeast-3:123456789012:stack/afs/"*)
    # STUB_DELETE_DENIED=1: the call is refused (a permission, a termination protection).
    # STUB_DELETE_THROTTLE=1: and the reads that follow it fail too.
    [ "${STUB_DELETE_THROTTLE:-0}" != 1 ] || : > "$STUB_STATE/throttle"
    if [ "${STUB_DELETE_DENIED:-0}" = 1 ] || [ "${STUB_DELETE_THROTTLE:-0}" = 1 ]; then echo "An error occurred (AccessDenied) when calling the DeleteStack operation: denied" >&2; exit 254; fi
    rm -f "$STUB_STATE/ec2" ;;
  *"cloudformation wait stack-delete-complete --stack-name arn:aws:cloudformation:ap-northeast-3:123456789012:stack/afs/"*) ;;
  # STUB_VOL_ATT: instance IDs the volume is attached to; STUB_VOL_STATE: its state (available).
  *"describe-volumes --volume-ids vol-0data"*"Attachments[].InstanceId"*) [ ! -e "$STUB_STATE/vol-gone" ] || exit 254; printf '%s\n' "${STUB_VOL_ATT:-}" ;;
  *"describe-volumes --volume-ids vol-0data"*"Volumes[0].State"*) echo "${STUB_VOL_STATE:-available}" ;;
  *"ec2 describe-volumes --volume-ids vol-0data"*)
    if [ -e "$STUB_STATE/vol-gone" ]; then echo "An error occurred (InvalidVolume.NotFound) when calling the DescribeVolumes operation: The volume 'vol-0data' does not exist." >&2; exit 254; fi
    # STUB_VOL_WARN=1: the call succeeds and also writes a warning to stderr.
    [ "${STUB_VOL_WARN:-0}" != 1 ] || echo "warning: something on stderr" >&2
    echo vol-0data ;;
  *"ec2 describe-instances --instance-ids i-0abc"*) cat "$STUB_STATE/inst-state" 2>/dev/null || echo running ;;
  *"ec2 stop-instances"*) echo stopped > "$STUB_STATE/inst-state" ;;
  *"ec2 start-instances"*) echo running > "$STUB_STATE/inst-state"; [ "${STUB_NO_START_HEALTH:-0}" = 1 ] || echo ok > "$STUB_STATE/public-health" ;;
  *"ec2 wait instance-stopped"*|*"ec2 wait instance-running"*|*"ec2 wait snapshot-completed"*) ;;
  *"ec2 create-snapshot"*) echo snap-0final ;;
  # STUB_SNAP_STATE: pending | error | completed (default); STUB_SNAP_VOL: the volume it says it is of.
  # STUB_SNAP_LOST_AFTER=N: from the N+1th read on the snapshot is gone (a cleanup job deleted it).
  *"ec2 describe-snapshots --snapshot-ids snap-0final"*)
    if [ -n "${STUB_SNAP_LOST_AFTER:-}" ]; then
      n="$(cat "$STUB_STATE/snap-reads" 2>/dev/null || echo 0)"; echo $((n+1)) > "$STUB_STATE/snap-reads"
      if [ "$n" -ge "$STUB_SNAP_LOST_AFTER" ]; then echo "An error occurred (InvalidSnapshot.NotFound) when calling the DescribeSnapshots operation: gone" >&2; exit 254; fi
    fi
    printf '%s\t%s\t123456789012\n' "${STUB_SNAP_STATE:-completed}" "${STUB_SNAP_VOL:-vol-0data}" ;;
  *"ec2 delete-volume"*) ;;
  *"ssm send-command"*"agent-fleet compose-stop"*) echo cmd-stop ;;
  *"ssm send-command"*"agent-fleet compose-start"*) echo ok > "$STUB_STATE/public-health"; echo cmd-start ;;
  *"ssm get-command-invocation --command-id cmd-stop"*|*"ssm get-command-invocation --command-id cmd-start"*) printf 'Success\t0\n' ;;
  *"ssm get-parameters-by-path"*)
    # STUB_SSM_PAGES=2: the CLI prints one line per page, as it does.
    i=0; for f in "$STUB_STATE"/ssm_agent-fleet_afs_*; do [ -e "$f" ] || continue; n="${f##*/ssm_agent-fleet_afs_}"
      if [ "${STUB_SSM_PAGES:-1}" = 2 ] && [ "$i" = 1 ]; then echo; fi
      printf '/agent-fleet/afs/%s\t' "$n"; i=$((i+1)); done; echo ;;
  *"ssm delete-parameters --names"*)
    n="${args#*--names }"; for x in $n; do rm -f "$STUB_STATE/ssm${x//\//_}"; done ;;
  *"cloudformation describe-stack-resource --stack-name afs "*|*"cloudformation describe-stack-resource --stack-name arn:aws:cloudformation:ap-northeast-3:123456789012:stack/afs/"*)
    case "$args" in *"--logical-resource-id DataVolume"*) echo vol-0data ;; *) echo i-0abc ;; esac ;;
  *"route53 get-hosted-zone"*) if [ "${STUB_ZONE_PRIVATE:-0}" = 1 ]; then printf 'example.test.\tTrue\n'; else printf 'example.test.\tFalse\n'; fi ;;
  # STUB_RECORD: the records at or after the FQDN, one name<TAB>type per line (unset: one record of
  # another name; set but empty: an empty window, as the CLI answers when nothing follows the name).
  *"route53 list-resource-record-sets"*) printf '%s\n' "${STUB_RECORD-zz.example.test.	A}" ;;
  # The region's default VPC: STUB_NO_DEFAULT_VPC=1 has none (the CLI prints None for an empty
  # result); STUB_VPC_ERR=1 cannot read.
  *"ec2 describe-vpcs"*)
    [ "${STUB_VPC_ERR:-0}" != 1 ] || { echo "An error occurred (UnauthorizedOperation) when calling the DescribeVpcs operation: not allowed" >&2; exit 254; }
    if [ "${STUB_NO_DEFAULT_VPC:-0}" = 1 ]; then echo None; else echo vpc-0default; fi ;;
  *"ec2 describe-snapshots"*) echo "${STUB_SNAP_SIZE:-8}" ;;
  # STUB_EIP: the address a rebuild record names: free (default), used (associated), gone (released),
  # denied (the lookup is refused).
  *"ec2 describe-addresses --allocation-ids"*)
    case "${STUB_EIP:-free}" in
      gone) echo "An error occurred (InvalidAllocationID.NotFound) when calling the DescribeAddresses operation: The allocation ID 'x' does not exist" >&2; exit 254 ;;
      denied) echo "An error occurred (UnauthorizedOperation) when calling the DescribeAddresses operation: You are not authorized to perform this operation." >&2; exit 254 ;;
      used) printf '203.0.113.9\teipassoc-1\n' ;;
      *) printf '203.0.113.9\tNone\n' ;;
    esac ;;
  *"ssm describe-instance-information"*)
    [ "${STUB_PING_ERR:-0}" != 1 ] || { echo "An error occurred (AccessDeniedException) when calling the DescribeInstanceInformation operation: denied" >&2; exit 254; }
    echo "${STUB_PING:-Online}" ;;
  # Run Command runs the helper here, its host paths moved under $STUB_STATE.
  *"ssm send-command"*)
    p="${args#*file://}"; p="${p%% *}"; cp "$p" "$STUB_STATE/last-cmd.json"
    b64="$(sed -n 's/.*echo \([A-Za-z0-9+\/=]*\) | base64.*/\1/p' "$p")"
    printf '%s' "$b64" | base64 -d | sed -e "s|/srv/agent-fleet/current|$STUB_STATE/srv/current|g" \
      -e "s|/run/agent-fleet-installer.lock|$STUB_STATE/lock|" -e "s|/var/lib/agent-fleet|$STUB_STATE/varlib|g" \
      -e "s|curl -s --max-time 5 \"http://\$a/healthz\"|cat \"$STUB_STATE/cp-health\"|" > "$STUB_STATE/helper.sh"
    rc=0; bash "$STUB_STATE/helper.sh" > "$STUB_STATE/cmd.out" 2>&1 || rc=$?
    echo "$rc" > "$STUB_STATE/cmd.rc"; echo "helper rc=$rc" >> "$STUB_LOG"; echo cmd-1 ;;
  *"ssm get-command-invocation"*)
    rc="$(cat "$STUB_STATE/cmd.rc")"
    case "$args" in
      # STUB_CMD_HANG=1: the command never ends while this run watches.
      *"[Status,ResponseCode]"*) if [ "${STUB_CMD_HANG:-0}" = 1 ]; then printf 'InProgress\tNone\n'
                                 elif [ "$rc" = 0 ]; then printf 'Success\t0\n'; else printf 'Failed\t%s\n' "$rc"; fi ;;
      # STUB_CMD_TRUNC=1: the output is cut short (SSM keeps 24000 characters inline).
      *StandardOutputContent*) if [ "${STUB_CMD_TRUNC:-0}" = 1 ]; then grep -v '^AF-END' "$STUB_STATE/cmd.out"; else cat "$STUB_STATE/cmd.out"; fi ;;
    esac ;;
  *"cloudformation describe-stacks"*)
    [ -z "${STUB_CFN_ERROR:-}" ] || { echo "$STUB_CFN_ERROR" >&2; exit 254; }
    # STUB_NETWORK_ERR: reading afb-network, and only that stack, fails with this text.
    [[ "$args" != *"--stack-name afb-network "* ]] || [ -z "${STUB_NETWORK_ERR:-}" ] || { echo "$STUB_NETWORK_ERR" >&2; exit 254; }
    [[ "$args" != *"--stack-name afb-platform "* ]] || [ -z "${STUB_PLATFORM_ERROR:-}" ] || { echo "$STUB_PLATFORM_ERROR" >&2; exit 254; }
    # STUB_PLATFORM_BUILT=1: afb-platform is built (and STUB_PLATFORM_IMPORTERS import it).
    [[ "$args" != *"--stack-name afb-platform "* ]] || [ "${STUB_PLATFORM_BUILT:-0}" != 1 ] || { echo CREATE_COMPLETE; exit 0; }
    # STUB_NETWORK_BUILT=1: afb-network exists (a build that was cut off after its first stack).
    # Its NatEipAllocationId parameter is STUB_NETWORK_EIP (None: the stack allocated its own).
    if [[ "$args" == *"--stack-name afb-network "* ]] && [ "${STUB_NETWORK_BUILT:-0}" = 1 ]; then
      case "$args" in *"NatEipAllocationId"*) echo "${STUB_NETWORK_EIP:-None}" ;; *) echo CREATE_COMPLETE ;; esac
      exit 0
    fi
    case "$args" in *"--stack-name afb-ingress "*|*"--stack-name af-ecs-ingress "*|*"--stack-name afi-ingress "*) ;;
      *) echo "An error occurred (ValidationError) when calling the DescribeStacks operation: Stack with id x does not exist" >&2; exit 254 ;; esac
    if [ ! -s "$STUB_STATE/stack" ]; then
      echo "An error occurred (ValidationError) when calling the DescribeStacks operation: Stack with id x does not exist" >&2; exit 254
    fi
    case "$args" in
      # $STATE/status-seq: one status per read (the last one stays); GONE is "does not exist",
      # THROTTLE a read that fails for another reason. A query for the status and the ID gets both.
      *StackStatus*)
        if [ -s "$STUB_STATE/status-seq" ]; then
          l="$(head -1 "$STUB_STATE/status-seq")"; [ "$(wc -l < "$STUB_STATE/status-seq")" -le 1 ] || sed -i 1d "$STUB_STATE/status-seq"
          if [ "$l" = GONE ]; then echo "An error occurred (ValidationError) when calling the DescribeStacks operation: Stack with id x does not exist" >&2; exit 254; fi
          if [ "$l" = THROTTLE ]; then echo "An error occurred (Throttling) when calling the DescribeStacks operation (reached max retries: 2): Rate exceeded" >&2; exit 254; fi
        else l="${STUB_STATUS:-UPDATE_COMPLETE}"; fi
        case "$args" in
          *StackId*) if [ -s "$STUB_STATE/stackid" ]; then id="$(cat "$STUB_STATE/stackid")"; else id="arn:aws:cloudformation:ap-northeast-3:123456789012:stack/x/${STUB_STACK_ID:-id1}"; fi
            printf '%s\t%s\t%s\n' "$l" "$id" "$(cat "$STUB_STATE/stackupd" 2>/dev/null || echo None)" ;;
          *) echo "$l" ;;
        esac ;;
      # StackId, and with the [StackId,LastUpdatedTime] query also the time ($STATE/stackupd).
      *StackId*) if [ -s "$STUB_STATE/stackid" ]; then id="$(cat "$STUB_STATE/stackid")"; else id="arn:aws:cloudformation:ap-northeast-3:123456789012:stack/x/${STUB_STACK_ID:-id1}"; fi
        case "$args" in *LastUpdatedTime*) printf '%s\t%s\n' "$id" "$(cat "$STUB_STATE/stackupd" 2>/dev/null || echo None)" ;; *) echo "$id" ;; esac ;;
      *"'ImageTag'"*) [ -z "${STUB_PARAM_ERROR:-}" ] || { echo "$STUB_PARAM_ERROR" >&2; exit 254; }; cat "$STUB_STATE/stack" ;;
      *"'Fqdn'"*) echo "${STUB_FQDN:-af.example.test}" ;;
      *"'Ec2SlotLaunchTemplate'"*) echo "${STUB_LT:-}" ;;
      *"'McpCatalog'"*) echo "${STUB_MCP_CATALOG:-on}" ;;
    esac ;;
  # STUB_EXPORTS: the export names that match the query (a stack of this account made the value).
  *"cloudformation list-exports"*) echo "${STUB_EXPORTS:-}" ;;
  *"cloudformation list-imports"*)
    [ -n "${STUB_PLATFORM_IMPORTERS:-}" ] && { echo "$STUB_PLATFORM_IMPORTERS"; exit 0; }
    echo "An error occurred (ValidationError) when calling the ListImports operation: Export 'x' is not imported by any stack." >&2; exit 254 ;;
  # STUB_ECR_REPOS: the repositories in this region (another deployment's, for the test).
  *"ecr describe-repositories"*) echo "${STUB_ECR_REPOS:-}" ;;
  # An ECR tag holds what was copied there ($STUB_STATE/ecr_<repo>).
  *"ecr describe-images"*)
    [ -z "${STUB_ECR_IMG_ERROR:-}" ] || { echo "$STUB_ECR_IMG_ERROR" >&2; exit 254; }
    r="${args#*--repository-name }"; r="${r%% *}"
    [ -e "$STUB_STATE/ecr_$r" ] || { echo "An error occurred (ImageNotFoundException) when calling the DescribeImages operation: not found" >&2; exit 254; }
    cat "$STUB_STATE/ecr_$r" ;;
  *"route53 list-hosted-zones"*)
    [ -z "${STUB_ZONES_ERROR:-}" ] || { echo "$STUB_ZONES_ERROR" >&2; exit 254; }
    printf '/hostedzone/ZPRIV1\texample.test.\tTrue\n/hostedzone/ZOTHER1\tother.test.\tFalse\n/hostedzone/ZEXAMPLE1\texample.test.\tFalse\n' ;;
  *"ssm get-parameter --name "*)
    [ -z "${STUB_SSM_ERROR:-}" ] || { echo "$STUB_SSM_ERROR" >&2; exit 254; }
    f="$(ssm_file)"
    [ -e "$f" ] || { echo "An error occurred (ParameterNotFound) when calling the GetParameter operation" >&2; exit 254; }
    case "$args" in
      *Parameter.Type*) sed -n 's/.*"Type":"\([^"]*\)".*/\1/p' "$f" ;;
      *--with-decryption*) sed -n 's/.*"Value":"\(.*\)","Overwrite".*/\1/p' "$f" | sed 's/\\"/"/g; s/\\\\/\\/g' ;;
    esac ;;
  *"ssm delete-parameter --name "*) rm -f "$(ssm_file)" ;;
  *"ssm put-parameter --cli-input-json file://"*)
    # The real CLI reads the JSON from a file (a pipe through file:///dev/stdin is refused).
    p="${args#*file://}"; p="${p%% *}"
    [ "$p" != /dev/stdin ] || { echo "Error parsing parameter 'cli-input-json': Invalid JSON received." >&2; exit 252; }
    echo "mode $(stat -c %a "$p")" >> "$STUB_LOG"
    # STUB_PUT_HANG=1: the call is still waiting when the run is interrupted.
    [ "${STUB_PUT_HANG:-0}" != 1 ] || { echo put-hang >> "$STUB_LOG"; sleep 30; }
    n="$(sed -n 's/.*"Name":"\([^"]*\)".*/\1/p' "$p")"; f="$STUB_STATE/ssm${n//\//_}"
    if [ -e "$f" ] && grep -q '"Overwrite":false' "$p"; then
      echo "An error occurred (ParameterAlreadyExists) when calling the PutParameter operation" >&2; exit 254
    fi
    cp "$p" "$f"; echo 1 ;;
  *"ecr get-login-password"*) echo pw ;;
  *) echo "unexpected aws call: $args" >&2; exit 99 ;;
esac
EOF
cat > "$W/bin/crane" <<'EOF'
#!/usr/bin/env bash
# GHCR's tags have $GHCR_DIGEST; an ECR tag has what was copied there ($STUB_STATE/ecr_<repo>).
# Like the real one, `auth login` stores the token in $DOCKER_CONFIG (default ~/.docker).
if [ "$1" = auth ]; then
  cat >/dev/null
  d="${DOCKER_CONFIG:-$HOME/.docker}"; mkdir -p "$d"; echo '{"auths":{"ecr":{}}}' > "$d/config.json"
  echo "login-config-dir=$d" >> "$STUB_LOG"
fi
echo "crane $*" >> "$STUB_LOG"
case "$1" in
  digest) case "$2" in ghcr.io/*) echo "$GHCR_DIGEST" ;; *) echo "unexpected: crane digest $2" >&2; exit 1 ;; esac ;;
  copy) r="${3#*/}"; r="${r%%:*}"; echo "${2#*@}" > "$STUB_STATE/ecr_$r" ;;
esac
EOF
# The instance's docker and systemd, for the ec2-single helper.
cat > "$W/bin/docker" <<'EOF'
#!/usr/bin/env bash
echo "docker $* in=${PWD##*/} files=${COMPOSE_FILE:-}" >> "$STUB_LOG"
case "$*" in
  "compose ps cp --format"*) [ ! -s "$STUB_STATE/cp-tag" ] || echo "reg/control-plane:$(cat "$STUB_STATE/cp-tag")" ;;
  # STUB_OVERLAY: the compose files (comma separated) the Control Plane was started with.
  "compose ps -a -q cp") [ -z "${STUB_OVERLAY:-}" ] || echo cid1 ;;
  "inspect -f"*) echo "$STUB_OVERLAY" ;;
  "compose up -d") [ "${STUB_UP_FAIL:-0}" != 1 ] || exit 1
                   sed -n 's/^VERSION=//p' .env > "$STUB_STATE/cp-tag"; echo ok > "$STUB_STATE/cp-health"; [ "${STUB_PUBLIC_DOWN:-0}" = 1 ] || echo ok > "$STUB_STATE/public-health" ;;
esac
EOF
cat > "$W/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
echo "systemctl $*" >> "$STUB_LOG"
case "$1" in
  # STUB_NO_BOOT_UNIT=1: the user data never wrote agent-fleet-boot.service (unless cloud-init,
  # still running, writes it: STUB_CLOUDINIT_LATE=1).
  cat) [ "${STUB_NO_BOOT_UNIT:-0}" != 1 ] || [ -e "$STUB_STATE/unit-written" ] || exit 1 ;;
  is-active) cat "$STUB_STATE/boot-state" 2>/dev/null || echo active ;;
  restart) # agent-fleet-boot.service, run again: it installs what the stack's Version names.
    [ "${STUB_BOOT_FAIL:-0}" != 1 ] || exit 1
    v="$(cat "$STUB_STATE/boot-version")"
    # Without a Version (a restore) it installs nothing.
    [ -n "$v" ] || { echo active > "$STUB_STATE/boot-state"; exit 0; }
    mkdir -p "$STUB_STATE/srv/agent-fleet-$v"; ln -sfn "agent-fleet-$v" "$STUB_STATE/srv/current"
    echo "VERSION=$v" > "$STUB_STATE/srv/current/.env"; echo "$v" > "$STUB_STATE/cp-tag"; echo ok > "$STUB_STATE/cp-health"; [ "${STUB_PUBLIC_DOWN:-0}" = 1 ] || echo ok > "$STUB_STATE/public-health"
    echo active > "$STUB_STATE/boot-state" ;;
esac
EOF
printf '#!/usr/bin/env bash\necho "[agent-fleet] cannot read SSM"\n' > "$W/bin/journalctl"
cat > "$W/bin/cloud-init" <<'EOF'
#!/usr/bin/env bash
echo "cloud-init $*" >> "$STUB_LOG"
case "$*" in
  "status --wait") [ "${STUB_CLOUDINIT_LATE:-0}" != 1 ] || touch "$STUB_STATE/unit-written" ;;
  status) if [ "${STUB_CLOUDINIT_RUNNING:-0}" = 1 ]; then echo "status: running"; else echo "status: done"; fi ;;
esac
EOF
chmod +x "$W/bin/aws" "$W/bin/crane" "$W/bin/docker" "$W/bin/systemctl" "$W/bin/journalctl" "$W/bin/cloud-init"
export PATH="$W/bin:$PATH"

# Every run starts from a clean environment: only what a case names is set.
run_env=(HOME="$W/home" PATH="$PATH" STUB_LOG="$LOG" GHCR_DIGEST="$GHCR_DIGEST"
         AF_VERSION="$VER" AF_DIST_URL_BASE="file://$W/rel" AF_TTY="$W/no-tty"
         AWS_CONTAINER_CREDENTIALS_FULL_URI=http://127.0.0.1:1/creds AWS_REGION=ap-northeast-3
         AF_DEPLOY_STATE_DIR="$W/deploy-state" TMPDIR="$W/tmp")
REC="$W/deploy-state/agent-fleet-cloudshell.ap-northeast-3.afb-ingress"
run() { # run <name> [VAR=value ...]: run the installer, output in $W/out.<name>
  local name="$1"; shift
  : > "$LOG"
  env -i "${run_env[@]}" STUB_STATE="$STATE" "$@" bash "$INSTALL" > "$W/out.$name" 2>&1
}
# shellcheck disable=SC2054 # the commas are inside one value
ANSWERS=(AF_INSTALL_FQDN=af.example.test AF_INSTALL_ADMIN=a@example.test
         AF_INSTALL_ALLOWED=a@example.test,b@example.test,@corp.example.test
         AF_INSTALL_GOOGLE_CLIENT_ID=gid.apps AF_INSTALL_GOOGLE_CLIENT_SECRET='s3cr"et\x'
         AF_INSTALL_STACK_PREFIX=afb)
PDIR="$W/home/agent-fleet-ecs/$ACCT-ap-northeast-3-afb-ingress"
mkdir -p "$W/home" "$W/tmp"

echo "== 1: no terminal and no answers: refuse, change nothing =="
rc=0; run none || rc=$?
[ "$rc" = 2 ] || fail "expected exit 2 without answers, got $rc"
[ ! -s "$LOG" ] || fail "something ran without answers"

echo "== 2: answers given, no AF_INSTALL_YES: secrets in SSM, the plan, no build =="
run plan "${ANSWERS[@]}" || { cat "$W/out.plan"; fail "the plan run failed"; }
has "aws configure set region ap-northeast-3 --profile agent-fleet-cloudshell"
has "standup.sh VERSION= stdin=redirected --profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress --params-dir $PDIR --image-tag $VER"
hasnt "--yes"
grep -q "plan only" "$W/out.plan" || fail "the plan run did not say how to build"
for s in cookie-secret master-key google-client-secret; do
  grep -q '"Type":"SecureString"' "$STATE/ssm_af-cp_$s" 2>/dev/null || fail "SSM /af-cp/$s was not written as a SecureString"
  grep -q '"Overwrite":false' "$STATE/ssm_af-cp_$s" || fail "SSM /af-cp/$s was written without Overwrite false"
done
grep -qF '"Value":"s3cr\"et\\x"' "$STATE/ssm_af-cp_google-client-secret" || fail "the client secret was not JSON-escaped"
! grep -q 's3cr' "$LOG" || fail "the client secret reached a command line"
[ "$(grep -c '^mode 600$' "$LOG")" = 3 ] || fail "a parameter file was readable by others"
mk="$(sed -n 's/.*"Value":"\([0-9a-f]*\)".*/\1/p' "$STATE/ssm_af-cp_master-key")"
[ "${#mk}" = 64 ] || fail "master-key is not 32 random bytes in hex"
! grep -q "$mk" "$W/out.plan" || fail "an unattended run printed the master key into its output"
# The command is pasted into the user's own shell, which does not have this run's config files.
grep -qF "AWS_CONFIG_FILE=$W/home/agent-fleet-ecs/aws/config AWS_SHARED_CREDENTIALS_FILE=$W/home/agent-fleet-ecs/aws/credentials aws --profile agent-fleet-cloudshell --region ap-northeast-3 ssm get-parameter --name /af-cp/master-key --with-decryption" "$W/out.plan" \
  || fail "an unattended run did not say how to read the master key, with this run's config"
# The parameter directory: every <fill-in> answered (a new one in example/ fails here), names
# from the prefix, the allow-list split into addresses and domains.
! grep -rn '^[^#]*<fill-in' "$PDIR" || fail "the parameter directory still has a <fill-in>"
grep -qx 'AF_STACK_DATA=afb-data' "$PDIR/env" || fail "env does not name the data stack from the prefix"
grep -qx 'Fqdn=af.example.test' "$PDIR/params/30-ingress" || fail "Fqdn"
grep -qx 'HostedZoneId=ZEXAMPLE1' "$PDIR/params/30-ingress" || fail "the public zone was not picked (private zone or the wrong suffix)"
grep -qx 'AllowedEmails=a@example.test,b@example.test' "$PDIR/params/30-ingress" || fail "AllowedEmails"
grep -qx 'AllowedDomains=corp.example.test' "$PDIR/params/30-ingress" || fail "AllowedDomains"
grep -qx 'Persistence=retain' "$PDIR/params/10-data" || fail "Persistence did not default to retain"
[ ! -e "$PDIR/params/40-ec2-pool" ] || fail "a pool without AF_INSTALL_POOL=1"
! grep -q '^McpCatalog=' "$PDIR/params/30-ingress" || fail "McpCatalog written without AF_INSTALL_MCP_CATALOG"
[ ! -e "$PDIR/README.md" ] || fail "README.md copied into the parameter directory"
cp "$PDIR/params/30-ingress" "$W/30-ingress.saved"
mk_before="$(cat "$STATE/ssm_af-cp_master-key")"

echo "== 3: AF_INSTALL_YES=1 builds; the directory and the SSM values are kept =="
# A catalog answer that differs from the saved directory, or from a parameter directory, stops
# before the build and names the file; the same value goes on.
for how in saved params; do
  extra=(); [ "$how" = saved ] || extra=(AF_INSTALL_PARAMS_DIR="$PDIR")
  rc=0; run catdiff-$how AF_INSTALL_YES=1 AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_MCP_CATALOG=off "${extra[@]}" || rc=$?
  [ "$rc" = 1 ] || fail "a catalog answer unlike the $how directory did not stop the build ($rc)"
  hasnt "standup.sh"
  grep -qF "$PDIR/params/30-ingress has McpCatalog=on (no line means on). Set McpCatalog=off" "$W/out.catdiff-$how" \
    || fail "the $how directory's file was not named"
done
cmp -s "$PDIR/params/30-ingress" "$W/30-ingress.saved" || fail "the refused run changed the answers"
run build AF_INSTALL_YES=1 AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_MCP_CATALOG=on || { cat "$W/out.build"; fail "the build run failed"; }
grep -qF "Tenant settings > Operations > Members > Add member" "$W/out.build" || fail "the build summary did not include member onboarding"
has "standup.sh VERSION= stdin=redirected --profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress --params-dir $PDIR --image-tag $VER --yes"
has "capture-env.sh VERSION= stdin=redirected --profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress"
hasnt "ssm put-parameter"
[ "$(cat "$STATE/ssm_af-cp_master-key")" = "$mk_before" ] || fail "master-key was overwritten"
grep -q "continuing the build" "$W/out.build" || fail "the re-run did not say it continues"
cmp -s "$PDIR/params/30-ingress" "$W/30-ingress.saved" || fail "the re-run rewrote the answers"
[ -s "$REC/env" ] || fail "the build was not recorded"
# Staged beside the record, so that it is published with a rename, not a copy across file systems.
grep -q "^capture-into $W/deploy-state/\.capture\." "$LOG" || fail "the capture was not staged beside the record"
grep -q "cfg=$W/home/agent-fleet-ecs/aws/config creds=$W/home/agent-fleet-ecs/aws/credentials" "$LOG" \
  || fail "the CloudShell run did not use a config of its own"

# The first-build cases below start from no ingress stack again.
rm -f "$STATE/stack"

echo "== 3b: a traced run (bash -x) prints no secret =="
rm -rf "$PDIR" "$STATE/ssm_af-cp_master-key"
: > "$LOG"
env -i "${run_env[@]}" STUB_STATE="$STATE" "${ANSWERS[@]}" AF_INSTALL_REPLACE_SECRET=1 AF_INSTALL_GOOGLE_CLIENT_SECRET=x-traced-secret \
  bash -x "$INSTALL" > "$W/out.trace" 2>&1 || { cat "$W/out.trace"; fail "the traced run failed"; }
mk="$(sed -n 's/.*"Value":"\([0-9a-f]*\)".*/\1/p' "$STATE/ssm_af-cp_master-key")"
! grep -q -e "$mk" -e x-traced-secret "$W/out.trace" || fail "a traced run printed a secret"
grep -q "replaced /af-cp/google-client-secret" "$W/out.trace" || fail "AF_INSTALL_REPLACE_SECRET did not replace the secret of a fresh answer set"

echo "== 3c: fresh answers with another client secret than SSM holds stop, unless replaced =="
rm -rf "$PDIR"
rc=0; run mismatch "${ANSWERS[@]}" AF_INSTALL_GOOGLE_CLIENT_SECRET=another || rc=$?
{ [ "$rc" = 1 ] && grep -q "AF_INSTALL_REPLACE_SECRET=1" "$W/out.mismatch"; } || fail "a different client secret was used silently ($rc)"
hasnt "standup.sh"
# The same answers again: the directory the first attempt saved is continued, and the given
# secret is still compared.
rc=0; run mismatch2 "${ANSWERS[@]}" AF_INSTALL_GOOGLE_CLIENT_SECRET=another || rc=$?
{ [ "$rc" = 1 ] && grep -q "continuing the build" "$W/out.mismatch2" && grep -q "AF_INSTALL_REPLACE_SECRET=1" "$W/out.mismatch2"; } \
  || fail "a re-run skipped the client secret check ($rc)"
hasnt "standup.sh"

echo "== 3e: an IdP secret stored as a plain String is not used =="
cp "$STATE/ssm_af-cp_google-client-secret" "$W/gcs.saved"
sed -i 's/"Type":"SecureString"/"Type":"String"/' "$STATE/ssm_af-cp_google-client-secret"
rc=0; run plainstr AF_INSTALL_STACK_PREFIX=afb || rc=$?
{ [ "$rc" = 1 ] && grep -q "google-client-secret is String, not a SecureString" "$W/out.plainstr"; } || fail "a String client secret was used ($rc)"
cp "$W/gcs.saved" "$STATE/ssm_af-cp_google-client-secret"

echo "== 3f: a run interrupted while a secret is on its way to SSM leaves no file behind =="
rm -rf "$PDIR" "$STATE/ssm_af-cp_master-key" "$STATE/ssm_af-cp_cookie-secret"; rm -rf "${W:?}/tmp/"*
: > "$LOG"
setsid env -i "${run_env[@]}" STUB_STATE="$STATE" STUB_PUT_HANG=1 "${ANSWERS[@]}" bash "$INSTALL" > "$W/out.intr" 2>&1 &
pid=$!
for _ in $(seq 1 100); do grep -q put-hang "$LOG" && break; sleep 0.1; done
grep -q put-hang "$LOG" || fail "the interrupted run never reached put-parameter"
[ -n "$(find "$W/tmp" -name p.json)" ] || fail "the test did not catch the parameter file in place"
# HUP, a closed CloudShell tab: a background job here ignores INT, so INT would test nothing.
kill -HUP -- "-$pid"; rc=0; wait "$pid" || rc=$?
[ "$rc" = 129 ] || fail "the interrupted run did not stop on the hangup ($rc)"
[ -z "$(find "$W/tmp" -name p.json)" ] || fail "an interrupted run left a secret on disk"

echo "== 3c2: continued answers and another client ID stop before SSM =="
rc=0; run otherclient "${ANSWERS[@]}" AF_INSTALL_GOOGLE_CLIENT_ID=other.apps AF_INSTALL_REPLACE_SECRET=1 || rc=$?
{ [ "$rc" = 1 ] && grep -q "AF_INSTALL_GOOGLE_CLIENT_ID is other.apps, but .* has gid.apps" "$W/out.otherclient"; } || fail "a client ID other than the saved one was accepted ($rc)"
hasnt "ssm put-parameter"
rc=0; run otheridp "${ANSWERS[@]}" AF_INSTALL_IDP=oidc || rc=$?
[ "$rc" = 1 ] || fail "an IdP other than the saved one was accepted ($rc)"

echo "== 3d: an SSM read that fails is not 'absent' =="
rm -rf "$PDIR"
rc=0; run ssmdenied "${ANSWERS[@]}" STUB_SSM_ERROR="An error occurred (AccessDeniedException) when calling the GetParameter operation" || rc=$?
{ [ "$rc" = 1 ] && grep -q "cannot read SSM /af-cp/cookie-secret" "$W/out.ssmdenied"; } || fail "a refused SSM read was taken for an absent parameter"
hasnt "ssm put-parameter"

echo "== 3g: a rebuild takes the NAT Elastic IP the teardown kept =="
# The answers directory is what a rebuild continues from, and it names no address: 00-network would
# allocate one more. The rebuild record (capture-env.sh's, completed by teardown.sh) names the kept one.
# 3b left another client secret in SSM; this block is about the address, so the given one replaces it.
NATANS=("${ANSWERS[@]}" AF_INSTALL_REPLACE_SECRET=1)
NATREC="$REC/params/00-network"; mkdir -p "$REC/params"
cp "$NATREC" "$W/00-network.saved" 2>/dev/null || : > "$W/00-network.saved"
nat_in_answers() { sed -n 's/^NatEipAllocationId=//p' "$PDIR/params/00-network" | tail -1; }
rm -rf "$PDIR"; echo "NatEipAllocationId=eipalloc-KEPT" > "$NATREC"
run nat1 "${NATANS[@]}" || { cat "$W/out.nat1"; fail "a rebuild with a kept address failed"; }
[ "$(nat_in_answers)" = eipalloc-KEPT ] || fail "the kept address was not handed to 00-network: '$(nat_in_answers)'"
has "ec2 describe-addresses --allocation-ids eipalloc-KEPT"
grep -q "reusing the NAT Elastic IP 203.0.113.9 (eipalloc-KEPT)" "$W/out.nat1" || fail "the reuse was not said"
hasx "standup-nat=eipalloc-KEPT"   # what standup.sh reads, not only what the installer wrote
has "standup.sh VERSION= stdin=redirected --profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress --params-dir $PDIR"
# The building call (--yes) is given the same value as the plan.
# A build's record is of a new deployment: a release chosen for an earlier teardown is not carried into it.
printf 'AF_NAT_EIP_FATE=pending-release\nAF_NAT_EIP_ALLOCATION=eipalloc-KEPT\n' >> "$REC/env"
run nat1y "${NATANS[@]}" AF_INSTALL_YES=1 || { cat "$W/out.nat1y"; fail "the build with a kept address failed"; }
has "--image-tag $VER --yes"
[ "$(grep -c '^standup-nat=eipalloc-KEPT$' "$LOG")" = 2 ] || fail "the plan and the building call did not both get the kept address"
! grep -q '^AF_NAT_EIP_' "$REC/env" || fail "a build's record inherited a pending release"
rm -f "$STATE/stack"; echo "NatEipAllocationId=eipalloc-KEPT" > "$NATREC"   # the build recorded itself over it
# Run again: the same, and nothing else is rewritten.
run nat2 "${NATANS[@]}" || fail "the re-run failed"
[ "$(nat_in_answers)" = eipalloc-KEPT ] || fail "the re-run lost the kept address"
# Released since (by hand, or by another teardown): a new address, said so, and no stale id left
# behind for CloudFormation to refuse.
run nat3 "${NATANS[@]}" STUB_EIP=gone || { cat "$W/out.nat3"; fail "a rebuild whose kept address was released failed"; }
[ -z "$(nat_in_answers)" ] || fail "a released address stayed in the answers: '$(nat_in_answers)'"
hasx "standup-nat="
grep -q "has been released: 00-network allocates a new address" "$W/out.nat3" || fail "the released address was not said"
has "standup.sh"
# Attached elsewhere: not ours to take.
run nat4 "${NATANS[@]}" || fail "the re-apply failed"
[ "$(nat_in_answers)" = eipalloc-KEPT ] || fail "the address came back from the record was not applied"
run nat5 "${NATANS[@]}" STUB_EIP=used || { cat "$W/out.nat5"; fail "a rebuild whose kept address is in use failed"; }
[ -z "$(nat_in_answers)" ] || fail "an address in use was handed to 00-network"
grep -q "is in use (eipassoc-1): 00-network allocates a new address" "$W/out.nat5" || fail "the address in use was not said"
# A lookup that is refused is not 'released': the run stops before anything is written to SSM.
run nat4 "${NATANS[@]}" || fail "the re-apply failed"
rm -f "$STATE"/ssm_af-cp_master-key
rc=0; run nat6 "${NATANS[@]}" STUB_EIP=denied || rc=$?
{ [ "$rc" = 1 ] && grep -q "cannot read the NAT Elastic IP eipalloc-KEPT" "$W/out.nat6"; } || { cat "$W/out.nat6"; fail "a refused lookup was taken for a released address ($rc)"; }
hasnt "standup.sh"; hasnt "ssm put-parameter"
[ "$(nat_in_answers)" = eipalloc-KEPT ] || fail "a refused lookup changed the answers"
# A record that names none (released at the teardown, or never kept): a new address, said so.
echo "NatEipAllocationId=" > "$NATREC"
run nat7 "${NATANS[@]}" || fail "a record without an address failed"
[ -z "$(nat_in_answers)" ] || fail "an empty record left an address in the answers"
grep -q "no rebuild record names a NAT Elastic IP" "$W/out.nat7" || fail "the absence was not said"
hasnt "describe-addresses"
rm -f "$NATREC"
run nat8 "${NATANS[@]}" || fail "a rebuild without a record failed"
grep -q "no rebuild record names a NAT Elastic IP" "$W/out.nat8" || fail "the missing record was not said"
# An address the operator wrote into the answers is theirs: not looked up, not replaced.
echo "NatEipAllocationId=eipalloc-MINE" > "$NATREC"
sed -i 's/^NatEipAllocationId=.*/NatEipAllocationId=eipalloc-MINE/' "$PDIR/params/00-network"
grep -q '^NatEipAllocationId=eipalloc-MINE' "$PDIR/params/00-network" || printf 'NatEipAllocationId=eipalloc-MINE\n' >> "$PDIR/params/00-network"
run nat9 "${NATANS[@]}" || fail "answers with an address of their own failed"
[ "$(nat_in_answers)" = eipalloc-MINE ] || fail "the operator's address was replaced"
hasnt "describe-addresses"
# A network stack that exists: changing the address on it would replace the NAT gateway.
echo "NatEipAllocationId=eipalloc-KEPT" > "$NATREC"; sed -i '/^NatEipAllocationId=/d' "$PDIR/params/00-network"
run nat10 "${NATANS[@]}" STUB_NETWORK_BUILT=1 || { cat "$W/out.nat10"; fail "a build with a live network stack failed"; }
[ -z "$(nat_in_answers)" ] || fail "an address was handed to a network stack that exists"
hasnt "describe-addresses"
# What the live stack was built with is what standup.sh is given again (an empty value on a stack
# built with an address replaces its NAT gateway), whatever the record says.
run nat10b "${NATANS[@]}" STUB_NETWORK_BUILT=1 STUB_NETWORK_EIP=eipalloc-LIVE || { cat "$W/out.nat10b"; fail "a build with a live network stack with an address failed"; }
[ "$(nat_in_answers)" = eipalloc-LIVE ] || fail "the live stack's address was not kept: '$(nat_in_answers)'"
hasx "standup-nat=eipalloc-LIVE"
# A stack that cannot be read is not "no stack": nothing is changed and nothing reaches SSM.
rm -f "$STATE"/ssm_af-cp_master-key
rc=0; run nat10c "${NATANS[@]}" STUB_NETWORK_ERR="An error occurred (Throttling) when calling the DescribeStacks operation: Rate exceeded" || rc=$?
{ [ "$rc" = 1 ] && grep -q "cannot read stack afb-network" "$W/out.nat10c"; } || { cat "$W/out.nat10c"; fail "a failed read of the network stack went on ($rc)"; }
hasnt "standup.sh"; hasnt "ssm put-parameter"
[ "$(nat_in_answers)" = eipalloc-LIVE ] || fail "a failed stack read changed the answers"
# The stack is gone again (the answers hold only ids this script wrote): the record decides again.
echo "NatEipAllocationId=eipalloc-NEWER" > "$NATREC"
run nat10d "${NATANS[@]}" || fail "the rebuild after a gone network stack failed"
[ "$(nat_in_answers)" = eipalloc-NEWER ] || fail "an id this script wrote earlier was not replaced from the record: '$(nat_in_answers)'"
sed -i '/^NatEipAllocationId=/d' "$PDIR/params/00-network"
# An id this script wrote once and the operator put back by hand later is the operator's.
echo "NatEipAllocationId=eipalloc-KEPT" > "$NATREC"; sed -i '/^NatEipAllocationId=/d' "$PDIR/params/00-network"
run nat12a "${NATANS[@]}" || fail "the first apply failed"
echo "NatEipAllocationId=eipalloc-OTHER" > "$NATREC"
run nat12b "${NATANS[@]}" || fail "the second apply failed"
[ "$(nat_in_answers)" = eipalloc-OTHER ] || fail "the record's newer address was not applied"
sed -i 's/^NatEipAllocationId=.*/NatEipAllocationId=eipalloc-KEPT/' "$PDIR/params/00-network"
echo "NatEipAllocationId=" > "$NATREC"
run nat12c "${NATANS[@]}" || fail "answers with an address restored by hand failed"
[ "$(nat_in_answers)" = eipalloc-KEPT ] || fail "an address the operator put back by hand was overwritten"
sed -i '/^NatEipAllocationId=/d' "$PDIR/params/00-network"; rm -f "$PDIR/.nat-eip-from-record"
# A marker that cannot be written stops the run before SSM and leaves the answers as they were.
echo "NatEipAllocationId=eipalloc-KEPT" > "$NATREC"; sed -i '/^NatEipAllocationId=/d' "$PDIR/params/00-network"
run nat12d "${NATANS[@]}" || fail "the apply before the marker test failed"
echo "NatEipAllocationId=eipalloc-OTHER" > "$NATREC"
mkdir "$PDIR/.nat-eip-from-record.new"; rc=0
run nat12e "${NATANS[@]}" || rc=$?
rmdir "$PDIR/.nat-eip-from-record.new"
{ [ "$rc" != 0 ] && grep -q "cannot write" "$W/out.nat12e"; } || fail "a marker that could not be written went on ($rc)"
hasnt "standup.sh"
[ "$(nat_in_answers)" = eipalloc-KEPT ] || fail "the answers changed although the marker could not be written"
sed -i '/^NatEipAllocationId=/d' "$PDIR/params/00-network"; rm -f "$PDIR/.nat-eip-from-record"
# A parameter directory the operator brought is not touched.
run nat11 "${NATANS[@]}" AF_INSTALL_PARAMS_DIR="$PDIR" || { cat "$W/out.nat11"; fail "a run with a parameter directory failed"; }
[ -z "$(nat_in_answers)" ] || fail "the operator's parameter directory was edited"
hasnt "describe-addresses"
cp "$W/00-network.saved" "$NATREC"

echo "== 4: a pool, and an OIDC provider =="
run pool AF_INSTALL_STACK_PREFIX=afp AF_INSTALL_FQDN=af2.other.test AF_INSTALL_ADMIN=a@example.test \
  AF_INSTALL_IDP=oidc AF_INSTALL_OIDC_ID=ENTRA AF_INSTALL_OIDC_ISSUER=https://login.example.test/t/v2.0 \
  AF_INSTALL_OIDC_CLIENT_ID=cid AF_INSTALL_OIDC_CLIENT_SECRET=osecret AF_INSTALL_POOL=1 AF_INSTALL_PERSISTENCE=delete \
  AF_INSTALL_MCP_CATALOG=off \
  || { cat "$W/out.pool"; fail "the pool run failed"; }
P2="$W/home/agent-fleet-ecs/$ACCT-ap-northeast-3-afp-ingress"
[ -r "$P2/params/40-ec2-pool" ] || fail "no params/40-ec2-pool with AF_INSTALL_POOL=1"
grep -qx 'AF_STACK_POOL=afp-ec2-pool' "$P2/env" || fail "the pool stack was not named from the prefix"
grep -qx 'WsRuntime=ecs-ec2' "$P2/params/30-ingress" || fail "WsRuntime=ecs-ec2 missing with a pool"
grep -qx 'HostedZoneId=ZOTHER1' "$P2/params/30-ingress" || fail "the zone of other.test was not picked"
grep -qx 'OidcProviderId=ENTRA' "$P2/params/30-ingress" || fail "OidcProviderId"
! grep -q '^GoogleClientId=' "$P2/params/30-ingress" || fail "GoogleClientId left in an OIDC build"
grep -qx 'AllowedEmails=a@example.test' "$P2/params/30-ingress" || fail "ALLOWED did not default to ADMIN"
grep -qx 'Persistence=delete' "$P2/params/10-data" || fail "Persistence=delete"
grep -qx 'McpCatalog=off' "$P2/params/30-ingress" || fail "AF_INSTALL_MCP_CATALOG=off did not reach params/30-ingress"
[ -e "$STATE/ssm_af-cp_oidc-client-secret" ] || fail "the OIDC secret was not stored"
! grep -rn '^[^#]*<fill-in' "$P2" || fail "an OIDC directory still has a <fill-in>"

echo "== 4b: another deployment's ECR repositories in this region stop the run before SSM =="
rm -rf "$STATE"/ssm_*
rc=0; run ecrtaken "${ANSWERS[@]}" AF_INSTALL_STACK_PREFIX=afz STUB_ECR_REPOS="other af-workspace" || rc=$?
{ [ "$rc" = 1 ] && grep -q "another deployment uses ap-northeast-3 (ECR repository af-workspace" "$W/out.ecrtaken"; } || fail "a second deployment in one region was not stopped"
hasnt "ssm put-parameter"; hasnt "standup.sh"
# A parameter directory of one's own goes through the same check, against the stacks it names.
rc=0; run ecrtaken2 AF_INSTALL_PARAMS_DIR="$PDIR" AF_INSTALL_STACK_PREFIX=afb STUB_ECR_REPOS=af-control-plane || rc=$?
{ [ "$rc" = 1 ] && grep -q "stack afb-platform is not built" "$W/out.ecrtaken2"; } || fail "AF_INSTALL_PARAMS_DIR skipped the region check"
hasnt "ssm put-parameter"
# An unreadable platform stack stops the run; it is not "not built".
rc=0; run platerr "${ANSWERS[@]}" STUB_PLATFORM_ERROR="An error occurred (Throttling) when calling the DescribeStacks operation" || rc=$?
{ [ "$rc" = 1 ] && grep -q "cannot read stack afb-platform" "$W/out.platerr"; } || fail "an unreadable platform stack was taken for an empty region"
hasnt "ssm put-parameter"

echo "== 4c: a built platform that serves another ingress is not built beside =="
rm -rf "$STATE"/ssm_*
rc=0; run platimp AF_INSTALL_PARAMS_DIR="$PDIR" AF_INSTALL_STACK_PREFIX=afb2 STUB_PLATFORM_BUILT=1 STUB_PLATFORM_IMPORTERS=afb-ingress || rc=$?
{ [ "$rc" = 1 ] && grep -q "stack afb-platform already serves the ingress stack afb-ingress" "$W/out.platimp"; } || fail "a second ingress on a used platform was not stopped ($rc)"
hasnt "ssm put-parameter"
# Its own ingress (a first build continued) is not "another".
rc=0; run platown AF_INSTALL_PARAMS_DIR="$PDIR" AF_INSTALL_STACK_PREFIX=afb STUB_PLATFORM_BUILT=1 STUB_PLATFORM_IMPORTERS=afb-ingress || rc=$?
! grep -q "already serves" "$W/out.platown" || fail "the platform's own ingress was taken for another"

echo "== 5: the stack runs this version: report, build nothing =="
echo "$VER" > "$STATE/stack"
run same AF_INSTALL_STACK_PREFIX=afb || { cat "$W/out.same"; fail "the same-version run failed"; }
hasnt "standup.sh"; hasnt "update.sh"
hasnt "capture-env.sh"   # recorded by the build already
grep -q "already runs $VER" "$W/out.same" || fail "the same version was not reported"
# The catalog answer reaches update.sh only with an upgrade: on a running version with another
# value the run fails and prints the update.sh command; with the same value it is quiet.
rc=0; run same-cat AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_MCP_CATALOG=off || rc=$?
[ "$rc" = 1 ] || fail "a catalog answer the running version does not have was taken silently ($rc)"
hasnt "update.sh VERSION"
grep -qF "update.sh --profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress --mcp-catalog off" "$W/out.same-cat" \
  || fail "the command that switches a running version was not printed"
grep -qF "VERSION=$VER AWS_CONFIG_FILE=" "$W/out.same-cat" || fail "the printed command lacks the version or this run's config"
run same-cat-ok AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_MCP_CATALOG=off STUB_MCP_CATALOG=off || fail "the same catalog value failed the same-version run"
# A build cut off after the ingress stack was created has no record yet: the re-run makes one.
rm -rf "$REC"
run same2 AF_INSTALL_STACK_PREFIX=afb || { cat "$W/out.same2"; fail "the same-version run without a record failed"; }
[ -s "$REC/env" ] || fail "a missing record was not made"

echo "== 5b: read from a real pipe (curl | bash): a command that reads stdin cannot eat the script =="
: > "$LOG"
cat "$INSTALL" | env -i "${run_env[@]}" STUB_STATE="$STATE" STUB_EAT_STDIN=1 AF_INSTALL_STACK_PREFIX=afb bash > "$W/out.piped" 2>&1 \
  || { cat "$W/out.piped"; fail "the piped run failed"; }
grep -q "Redirect URI: https://af.example.test/oauth2/callback" "$W/out.piped" || { cat "$W/out.piped"; fail "the piped run stopped before its summary"; }
# A download cut off part way is never run in part: bash reads the braces whole or not at all.
: > "$LOG"
head -n 300 "$INSTALL" | env -i "${run_env[@]}" STUB_STATE="$STATE" AF_INSTALL_STACK_PREFIX=afb bash > "$W/out.cut" 2>&1 || true
[ ! -s "$LOG" ] || fail "a truncated script ran commands"

echo "== 6: an older version: digest-pinned copy, update.sh, capture --force (only with AF_INSTALL_YES=1) =="
echo 9.9.8 > "$STATE/stack"
rc=0; run upg-no AF_INSTALL_STACK_PREFIX=afb || rc=$?
[ "$rc" = 2 ] || fail "an upgrade without AF_INSTALL_YES and no terminal did not exit 2 ($rc)"
hasnt "update.sh"
run upg AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 || { cat "$W/out.upg"; fail "the upgrade failed"; }
has "crane copy ghcr.io/k-k1/agent-fleet/control-plane@$GHCR_DIGEST $ACCT.dkr.ecr.ap-northeast-3.amazonaws.com/af-control-plane:$VER"
has "crane copy ghcr.io/k-k1/agent-fleet/workspace@$GHCR_DIGEST $ACCT.dkr.ecr.ap-northeast-3.amazonaws.com/af-workspace:$VER"
has "update.sh VERSION=$VER stdin=redirected --profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress"
hasnt "--mcp-catalog"
grep -qx "AF_IMAGE_TAG=$VER" "$REC/env" || fail "the record does not name the new tag after the upgrade"
# The ECR token must not outlive the run: not in ~/.docker, and the private directory is gone.
has "login-config-dir="
[ ! -e "$W/home/.docker/config.json" ] || fail "the ECR login was left in ~/.docker/config.json"
ldir="$(sed -n 's/^login-config-dir=//p' "$LOG" | head -1)"
[ "$ldir" != "$W/home/.docker" ] && [ ! -e "$ldir" ] || fail "the login directory $ldir was not removed on exit"
hasnt "standup.sh"
[ "$(grep -n "crane copy" "$LOG" | head -1 | cut -d: -f1)" -lt "$(grep -n "update.sh" "$LOG" | cut -d: -f1)" ] \
  || fail "update.sh ran before the images were in ECR"

echo "== 6a: AF_INSTALL_MCP_CATALOG reaches update.sh on an upgrade, and a bad value stops first =="
echo 9.9.8 > "$STATE/stack"; rm -f "$STATE"/ecr_*
rc=0; run upg-badcat AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 AF_INSTALL_MCP_CATALOG=maybe || rc=$?
[ "$rc" = 2 ] || fail "AF_INSTALL_MCP_CATALOG=maybe did not exit 2 ($rc)"
hasnt "update.sh"; hasnt "crane copy"
# Through an answers file, as CloudShell users keep them: the key has to be a known answer.
printf 'AF_INSTALL_MCP_CATALOG=off\n' > "$W/answers-cat"
run upg-cat AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 AF_INSTALL_ANSWERS="$W/answers-cat" || { cat "$W/out.upg-cat"; fail "the upgrade with the catalog off failed"; }
has "update.sh VERSION=$VER stdin=redirected --profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress --mcp-catalog off"
# At a terminal the setting alone keeps the run interactive: it still asks before upgrading.
echo 9.9.8 > "$STATE/stack"; rm -f "$STATE"/ecr_*
# target, region, prefix, upgrade?
printf '%s\n' "" "" afb y > "$W/tty-upg"
run upg-tty AF_TTY="$W/tty-upg" AF_INSTALL_MCP_CATALOG=off || { cat "$W/out.upg-tty"; fail "the interactive upgrade with the catalog off failed"; }
grep -q "now?" "$W/tty-upg" || grep -q "now?" "$W/out.upg-tty" || fail "the upgrade was not confirmed on the terminal"
has "update.sh VERSION=$VER stdin=redirected --profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress --mcp-catalog off"

echo "== 6b: an upgrade that stopped part way is finished by the next run, though ImageTag moved =="
echo 9.9.8 > "$STATE/stack"; rm -f "$STATE"/ecr_*
rc=0; run upg-fail AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 STUB_UPDATE_FAIL=1 || rc=$?
[ "$rc" = 1 ] || fail "a failed update.sh was not passed on ($rc)"
[ "$(cat "$STATE/stack")" = "$VER" ] || fail "the stub did not move ImageTag"
run upg-again AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 || { cat "$W/out.upg-again"; fail "the second upgrade run failed"; }
has "update.sh VERSION=$VER"
grep -q "did not finish last time" "$W/out.upg-again" || fail "the unfinished upgrade was not named"
run upg-done AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 || fail "the run after a finished upgrade failed"
hasnt "update.sh"

echo "== 6b2: a capture that fails after the upgrade leaves the old record whole, and is retried =="
echo 9.9.8 > "$STATE/stack"; rm -f "$STATE"/ecr_*; cp -r "$REC" "$W/rec.saved"
rc=0; run capfail AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 STUB_CAPTURE_FAIL=1 || rc=$?
diff -r "$REC" "$W/rec.saved" > /dev/null || fail "a failed capture changed the record"
grep -q "record in .* is unchanged" "$W/out.capfail" || fail "the failed capture was not reported"
run capretry AF_INSTALL_STACK_PREFIX=afb || { cat "$W/out.capretry"; fail "the retry run failed"; }
hasnt "update.sh"
grep -qx "AF_IMAGE_TAG=$VER" "$REC/env" || fail "the next run did not retry the capture"
rm -rf "$W/rec.saved"

echo "== 6b2b: a capture that exits 0 without a file is not used; the dev mark survives a capture =="
sed -i 's/^AF_DEV_DEPLOY=.*/AF_DEV_DEPLOY=1/' "$REC/env"
echo 9.9.8 > "$STATE/stack"; rm -f "$STATE"/ecr_*; cp -r "$REC" "$W/rec.saved"
rc=0; run capskip AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 STUB_CAPTURE_SKIP=10-data || rc=$?
diff -r "$REC" "$W/rec.saved" > /dev/null || fail "a capture missing params/10-data replaced the record"
grep -q "not recorded (no params/10-data)" "$W/out.capskip" || fail "the incomplete capture was not reported"
run capskip2 AF_INSTALL_STACK_PREFIX=afb || { cat "$W/out.capskip2"; fail "the retry run failed"; }
grep -qx "AF_IMAGE_TAG=$VER" "$REC/env" || fail "the retry did not record the new tag"
grep -qx "AF_DEV_DEPLOY=1" "$REC/env" || fail "the capture dropped the dev-deployment mark"
# A swap cut off between its two moves: only the old record is there, under .old.
mv "$REC" "$REC.old"
run swap AF_INSTALL_STACK_PREFIX=afb || { cat "$W/out.swap"; fail "the run after a cut-off swap failed"; }
{ [ -s "$REC/env" ] && [ ! -e "$REC.old" ]; } || fail "the record was not put back from .old"
hasnt "capture-env.sh"
rm -rf "$W/rec.saved"
# A launch template made elsewhere (exported by no stack) needs no pool file, only its value in
# params/30-ingress; one a pool stack of this account exports needs the pool file.
rm -rf "$REC"
run extlt AF_INSTALL_STACK_PREFIX=afb STUB_LT=lt-ext || { cat "$W/out.extlt"; fail "the run with an external launch template failed"; }
[ -s "$REC/env" ] || { cat "$W/out.extlt"; fail "a deployment with an external launch template was not recorded"; }
rm -rf "$REC"
run mgdlt AF_INSTALL_STACK_PREFIX=afb STUB_LT=lt-1 STUB_EXPORTS=afb-ec2-pool-SlotLaunchTemplateId || { cat "$W/out.mgdlt"; fail "the managed-pool run failed"; }
{ [ ! -e "$REC/env" ] && grep -q "not recorded (no params/40-ec2-pool)" "$W/out.mgdlt"; } || fail "a record without its pool stack was used"
run mgdlt2 AF_INSTALL_STACK_PREFIX=afb STUB_LT=lt-1 STUB_EXPORTS=afb-ec2-pool-SlotLaunchTemplateId STUB_CAPTURE_POOL=1 || fail "the managed-pool retry failed"
[ -s "$REC/params/40-ec2-pool" ] || fail "the pool stack was not recorded"

echo "== 6b3: an old upgrade marker neither overrides the version order nor another stack =="
mk="$W/home/agent-fleet-ecs/state/$ACCT-ap-northeast-3-afb-ingress.upgrading"
echo "9.9.9 arn:aws:cloudformation:ap-northeast-3:123456789012:stack/x/id1" > "$mk"
echo 9.9.10 > "$STATE/stack"
rc=0; run stale AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 || rc=$?
[ "$rc" = 1 ] || fail "a stale marker let 9.9.9 go over 9.9.10 ($rc)"
hasnt "update.sh"
echo "$VER" > "$STATE/stack"
run otherstack AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 STUB_STACK_ID=id2 || fail "the other-stack run failed"
hasnt "update.sh"
grep -q "already runs $VER" "$W/out.otherstack" || fail "a marker of another stack was followed"
rm -f "$mk"
run nomarker AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 || fail "the run without a marker failed"
! grep -q "\.upgrading" "$W/out.nomarker" || fail "a missing upgrade marker leaked a shell error"

echo "== 6c: an ECR tag that holds something else than the release is refused, not deployed =="
echo 9.9.8 > "$STATE/stack"; echo sha256:2222 > "$STATE/ecr_af-control-plane"
rc=0; run ecrdiff AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 || rc=$?
{ [ "$rc" = 1 ] && grep -q "pushed some other way" "$W/out.ecrdiff"; } || fail "a foreign ECR tag was used"
hasnt "update.sh"; rm -f "$STATE"/ecr_*
rc=0; run ecrerr AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 STUB_ECR_IMG_ERROR="An error occurred (AccessDeniedException) when calling the DescribeImages operation" || rc=$?
{ [ "$rc" = 1 ] && grep -q "cannot read ECR af-control-plane" "$W/out.ecrerr"; } || fail "a refused ECR read was taken for a missing tag"
hasnt "crane copy"

echo "== 7: versions: a downgrade is refused, a release after its pre-release is not =="
echo 10.0.0 > "$STATE/stack"
rc=0; run newer AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 || rc=$?
[ "$rc" = 1 ] || fail "a downgrade was not refused ($rc)"
hasnt "update.sh"
echo 9.9.10-rc.1 > "$STATE/stack"
rc=0; run newer-rc AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 || rc=$?
[ "$rc" = 1 ] || fail "9.9.9 over 9.9.10-rc.1 was not refused ($rc)"
echo 9.9.9-rc.1 > "$STATE/stack"
run from-rc AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 || { cat "$W/out.from-rc"; fail "9.9.9-rc.1 -> 9.9.9 was refused"; }
has "update.sh VERSION=$VER"
rm -f "$STATE/stack" "$STATE"/ecr_*

echo "== 8: ROLLBACK_COMPLETE, an unreadable stack or parameter stop the run =="
echo "$VER" > "$STATE/stack"
rc=0; run rb AF_INSTALL_STACK_PREFIX=afb STUB_STATUS=ROLLBACK_COMPLETE || rc=$?
{ [ "$rc" = 1 ] && grep -qF "AWS_CONFIG_FILE=$W/home/agent-fleet-ecs/aws/config AWS_SHARED_CREDENTIALS_FILE=$W/home/agent-fleet-ecs/aws/credentials aws --profile agent-fleet-cloudshell --region ap-northeast-3 cloudformation delete-stack --stack-name arn:aws:cloudformation:ap-northeast-3:123456789012:stack/x/id1)" "$W/out.rb"; } \
  || fail "ROLLBACK_COMPLETE was not stopped with the way out (by stack ID, with this run's config)"
echo 9.9.8 > "$STATE/stack"
rc=0; run paramerr AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 STUB_PARAM_ERROR="An error occurred (Throttling) when calling the DescribeStacks operation" || rc=$?
{ [ "$rc" = 1 ] && grep -q "cannot read ImageTag of stack afb-ingress" "$W/out.paramerr"; } || fail "an unreadable ImageTag was taken for empty"
hasnt "update.sh"
rm -f "$STATE/stack"
rc=0; run denied AF_INSTALL_STACK_PREFIX=afb STUB_CFN_ERROR="An error occurred (AccessDenied) when calling the DescribeStacks operation: Stack with id x does not exist or is not authorized" || rc=$?
{ [ "$rc" = 1 ] && grep -q "cannot read stack afb-ingress" "$W/out.denied"; } || fail "an AccessDenied was taken for 'no stack'"
hasnt "standup.sh"
echo "$VER" > "$STATE/stack"
run review AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_GOOGLE_CLIENT_SECRET=s STUB_STATUS=REVIEW_IN_PROGRESS || { cat "$W/out.review"; fail "an ingress stack in REVIEW_IN_PROGRESS did not continue the first build"; }
has "standup.sh VERSION= stdin=redirected --profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress --params-dir"
rm -f "$STATE/stack"

echo "== 9: the download is checked =="
cp "$W/rel/v$VER/SHA256SUMS" "$W/sums.saved"
echo "0000000000000000000000000000000000000000000000000000000000000000  agent-fleet-$VER.tar.gz" > "$W/rel/v$VER/SHA256SUMS"
rm -rf "$W/home/agent-fleet-ecs/agent-fleet-$VER"
rc=0; run sum AF_INSTALL_STACK_PREFIX=afb || rc=$?
{ [ "$rc" = 1 ] && grep -q "sha256 mismatch" "$W/out.sum"; } || fail "a bundle that does not match SHA256SUMS was used"
[ ! -e "$W/home/agent-fleet-ecs/agent-fleet-$VER" ] || fail "an unverified bundle was extracted"
cp "$W/sums.saved" "$W/rel/v$VER/SHA256SUMS"

echo "== 10: profiles =="
# A profile the user names is the user's, whatever its name: its config is not written.
run ownname AWS_CONTAINER_CREDENTIALS_FULL_URI= AF_PROFILE=agent-fleet-cloudshell AF_INSTALL_STACK_PREFIX=afb || { cat "$W/out.ownname"; fail "AF_PROFILE=agent-fleet-cloudshell failed"; }
hasnt "configure set"
# A printed command survives a space in the install home: each word is shell-quoted.
S4="$W/aws-state4"; mkdir -p "$S4"
run spaced "${ANSWERS[@]}" AF_INSTALL_STACK_PREFIX=afs AF_INSTALL_HOME="$W/my home" STUB_STATE="$S4" || { cat "$W/out.spaced"; fail "the run with a space in its home failed"; }
line="$(grep 'ssm get-parameter --name' "$W/out.spaced" | sed 's/^ *//')"
python3 -I -c 'import shlex,sys; w=shlex.split(sys.argv[1]); sys.exit(0 if w[0]=="AWS_CONFIG_FILE="+sys.argv[2]+"/aws/config" and w[1]=="AWS_SHARED_CREDENTIALS_FILE="+sys.argv[2]+"/aws/credentials" and w[2]=="aws" else 1)' \
  "$line" "$W/my home" || fail "the printed command does not keep the home path in one word: $line"
rc=0; run noprof AWS_CONTAINER_CREDENTIALS_FULL_URI= AF_INSTALL_STACK_PREFIX=afb || rc=$?
{ [ "$rc" = 2 ] && grep -q "set AF_PROFILE" "$W/out.noprof"; } || fail "outside CloudShell with no AF_PROFILE was not refused"
run prof AWS_CONTAINER_CREDENTIALS_FULL_URI= AF_PROFILE=mine AF_INSTALL_STACK_PREFIX=afb || { cat "$W/out.prof"; fail "AF_PROFILE run failed"; }
has "aws --profile mine --region ap-northeast-3 sts get-caller-identity"
hasnt "configure set"
run awsprof AWS_PROFILE=theirs AF_INSTALL_STACK_PREFIX=afb || { cat "$W/out.awsprof"; fail "AWS_PROFILE run failed"; }
has "aws --profile theirs --region ap-northeast-3 sts get-caller-identity"
hasnt "agent-fleet-cloudshell"
# A new region has no saved answers, so this run stops at the first question; the region is the point.
run profregion AWS_REGION= AF_PROFILE=mine STUB_PROFILE_REGION=eu-west-1 AF_INSTALL_STACK_PREFIX=afb || true
has "aws --profile mine --region eu-west-1 sts get-caller-identity"
# A profile of the same name in the user's config, in any header spelling, is never read.
mkdir -p "$W/home/.aws"; printf '[profile "agent-fleet-cloudshell"]\nregion = ap-northeast-3\nlogin_session = arn:aws:iam::1:user/x\n' > "$W/home/.aws/config"
run clash AF_INSTALL_STACK_PREFIX=afb || { cat "$W/out.clash"; fail "the CloudShell run failed beside a user profile of the same name"; }
has "cfg=$W/home/agent-fleet-ecs/aws/config"
rc=0; run history AF_INSTALL_STACK_PREFIX=afb STUB_CLI_HISTORY=1 || rc=$?
{ [ "$rc" = 1 ] && grep -q "cli_history enabled" "$W/out.history"; } || fail "a profile with cli_history enabled was used"
hasnt "sts get-caller-identity"

echo "== 11: answer checks =="
rc=0; run badprefix AF_INSTALL_STACK_PREFIX=Bad_Name || rc=$?
[ "$rc" = 2 ] || fail "a bad stack prefix was accepted ($rc)"
rc=0; run longprefix AF_INSTALL_STACK_PREFIX=abcdefghijklmnopqrstu || rc=$?
[ "$rc" = 2 ] || fail "a 21-character prefix was accepted ($rc)"
rc=0; run badmail AF_INSTALL_STACK_PREFIX=afc AF_INSTALL_FQDN=af.example.test AF_INSTALL_ADMIN=nobody AF_INSTALL_GOOGLE_CLIENT_ID=g AF_INSTALL_GOOGLE_CLIENT_SECRET=s || rc=$?
{ [ "$rc" = 2 ] && grep -q "AF_INSTALL_ADMIN" "$W/out.badmail"; } || fail "a bad administrator address was accepted"
printf 'AF_INSTALL_STACK_PREFIX=afd\nAF_INSTALL_BOGUS=1\n' > "$W/answers"
rc=0; run bogus AF_INSTALL_ANSWERS="$W/answers" || rc=$?
{ [ "$rc" = 2 ] && grep -q "unknown answer AF_INSTALL_BOGUS" "$W/out.bogus"; } || fail "an unknown answer in the file was accepted"
# An answers file is read, not sourced: a command in it is a value.
# shellcheck disable=SC2016 # the $(...) is the payload
printf 'AF_INSTALL_STACK_PREFIX=afe\nAF_INSTALL_FQDN=$(touch %s/pwned).example.test\n' "$W" > "$W/answers2"
rc=0; run inject AF_INSTALL_ANSWERS="$W/answers2" || rc=$?
[ ! -e "$W/pwned" ] || fail "the answers file was executed"
[ "$rc" = 2 ] || fail "a command in an answers file was taken as a DNS name ($rc)"

echo "== 12: curl | bash with the questions answered on the terminal =="
S2="$W/aws-state2"; mkdir -p "$S2"; rm -f "$W/home/.aws/config"
# target, region, prefix, FQDN, zone, admin, allowed, IdP, client ID, Persistence, pool, client secret, build?
printf '%s\n' "" "" afi afi.example.test "" a@example.test "" "" gid.tty "" "" tty-secret n > "$W/tty"
: > "$LOG"
cat "$INSTALL" | env -i "${run_env[@]}" STUB_STATE="$S2" AF_TTY="$W/tty" bash > "$W/out.tty" 2>&1 \
  || { cat "$W/out.tty"; fail "the interactive run failed"; }
P3="$W/home/agent-fleet-ecs/$ACCT-ap-northeast-3-afi-ingress"
grep -qx 'Fqdn=afi.example.test' "$P3/params/30-ingress" || fail "the terminal's FQDN was not used"
grep -qx 'GoogleClientId=gid.tty' "$P3/params/30-ingress" || fail "the terminal's client ID was not used"
grep -qF '"Value":"tty-secret"' "$S2/ssm_af-cp_google-client-secret" || fail "the terminal's client secret was not stored"
mk="$(sed -n 's/.*"Value":"\([0-9a-f]*\)".*/\1/p' "$S2/ssm_af-cp_master-key")"
grep -q "$mk" "$W/tty" || fail "the master key was not shown on the terminal"
! grep -q -e "$mk" -e tty-secret "$W/out.tty" || fail "a secret reached the run's output"
grep -q "nothing was built" "$W/out.tty" || fail "answering n to the build did not stop it"
hasnt "--yes"

echo "== 12b: the same on a real terminal: the client secret is not echoed, the master key is shown =="
# A file as AF_TTY cannot tell `read -s` from `read`: only a pseudo-terminal echoes what is typed.
S3="$W/aws-state3"; mkdir -p "$S3"
PTY_SECRET=pty-typed-secret
cat > "$W/pty.py" <<'PY'
import os, pty, select, sys, termios, time
answers = sys.argv[1].split("|"); cmd = sys.argv[2:]
secret = None
if cmd[0] == "--secret":
    secret = cmd[1]
    cmd = cmd[2:]
pid, fd = pty.fork()
if pid == 0:
    os.execvp(cmd[0], cmd)
out = b""; pending = b""; deadline = time.monotonic() + 60
waiting_for_echo = False
while time.monotonic() < deadline:
    r, _, _ = select.select([fd], [], [], 0.01 if waiting_for_echo else 0.5)
    if r:
        try:
            chunk = os.read(fd, 4096)
        except OSError:
            break
        if not chunk:
            break
        out += chunk; pending += chunk
    prompt = pending.rstrip(b" ")
    if prompt.endswith(b":") and answers:
        # The secret prompt is printed before `read -s` switches echo off. No more output is
        # expected until the answer, so poll the terminal mode as well as the PTY output.
        waiting_for_echo = answers[0] == secret and bool(termios.tcgetattr(fd)[3] & termios.ECHO)
        if not waiting_for_echo:
            os.write(fd, answers.pop(0).encode() + b"\n"); pending = b""
if time.monotonic() >= deadline:
    os.kill(pid, 9); os.waitpid(pid, 0)
    sys.stdout.buffer.write(out + b"\n[pty.py: timed out waiting for the child]\n")
    sys.exit(124)
_, status = os.waitpid(pid, 0)
sys.stdout.buffer.write(out)
sys.exit(os.waitstatus_to_exitcode(status))
PY
: > "$LOG"
# shellcheck disable=SC2016 # $1 is the inner shell's
python3 -I "$W/pty.py" "||afy|afy.example.test||a@example.test|||gid.pty|||$PTY_SECRET|n" --secret "$PTY_SECRET" \
  env -i "${run_env[@]}" STUB_STATE="$S3" AF_TTY=/dev/tty bash -c 'cat "$1" | bash' _ "$INSTALL" > "$W/out.pty" 2>&1 \
  || { cat "$W/out.pty"; fail "the run on a pseudo-terminal failed"; }
grep -qF "\"Value\":\"$PTY_SECRET\"" "$S3/ssm_af-cp_google-client-secret" || { cat "$W/out.pty"; fail "the typed client secret was not stored"; }
! grep -qF "$PTY_SECRET" "$W/out.pty" || fail "the client secret was echoed on the terminal"
mk="$(sed -n 's/.*"Value":"\([0-9a-f]*\)".*/\1/p' "$S3/ssm_af-cp_master-key")"
grep -q "$mk" "$W/out.pty" || fail "the master key was not shown on the terminal"
# The typed prefix on its prompt's line: the terminal echoes what is typed (proof it is one).
grep -q "stack name prefix .*\]: afy" "$W/out.pty" || fail "the typed prefix was not echoed (no terminal?)"

# ---- ec2-single ----------------------------------------------------------------
# One stack (afs); the instance's data volume is $S4/srv, and Run Command runs the helper on it
# in place (see the aws stand-in). The public /healthz is $S4/public-health.
S4="$W/aws-state-ec2"
fresh4() { rm -rf "$S4"; mkdir -p "$S4"; }
fresh4
EC2_ANS=(AF_INSTALL_TARGET=ec2-single AF_INSTALL_STACK_PREFIX=afs AF_INSTALL_FQDN=afs.example.test
         AF_INSTALL_ADMIN=a@example.test AF_INSTALL_GOOGLE_CLIENT_ID=gid.apps
         AF_INSTALL_GOOGLE_CLIENT_SECRET=ec2-secret AF_EC2_POLL_SEC=0 AF_EC2_HEALTH_TRIES=2
         AF_HEALTH_URL="file://$S4/public-health")
RERUN=(AF_INSTALL_TARGET=ec2-single AF_INSTALL_STACK_PREFIX=afs AF_EC2_POLL_SEC=0 AF_EC2_HEALTH_TRIES=2
       AF_HEALTH_URL="file://$S4/public-health")
CMDS="$W/home/agent-fleet-ecs/state/ec2-single.ap-northeast-3.afs.commands"
run4() { # run4 <name> [VAR=value ...]: as run, against the ec2-single state
  local name="$1"; shift
  : > "$LOG"
  env -i "${run_env[@]}" STUB_STATE="$S4" "$@" bash "$INSTALL" > "$W/out.$name" 2>&1
}
expect() { # expect <rc> <name> <text> [VAR=value ...]: run4 exits <rc> and says <text>
  local want="$1" name="$2" text="$3" rc=0; shift 3
  run4 "$name" "$@" || rc=$?
  { [ "$rc" = "$want" ] && grep -qF -- "$text" "$W/out.$name"; } || { cat "$W/out.$name"; fail "$name: expected exit $want and '$text', got $rc"; }
}

echo "== 13: ec2-single without AF_INSTALL_YES: secrets under /agent-fleet/afs, the plan, no stack =="
run4 e13 "${EC2_ANS[@]}" || { cat "$W/out.e13"; fail "the ec2-single plan run failed"; }
for x in cookie-secret master-key google-client-secret; do
  grep -q '"Type":"SecureString"' "$S4/ssm_agent-fleet_afs_$x" 2>/dev/null || fail "SSM /agent-fleet/afs/$x was not written"
done
[ ! -e "$S4/ssm_af-cp_master-key" ] || fail "ec2-single wrote under /af-cp"
hasnt "cloudformation create-stack"; hasnt "crane"
grep -q "plan only" "$W/out.e13" || fail "the ec2-single plan run did not say how to build"

echo "== 13b: answers install-compose.sh would refuse on the instance stop before anything is written =="
fresh4
# shellcheck disable=SC2016 # a literal $ in the secret
expect 2 e13b "AF_INSTALL_GOOGLE_CLIENT_SECRET" "${EC2_ANS[@]}" 'AF_INSTALL_GOOGLE_CLIENT_SECRET=ab$c'
hasnt "ssm put-parameter"
expect 2 e13c "not covered by the sign-in list" "${EC2_ANS[@]}" AF_INSTALL_ALLOWED=b@example.test
hasnt "ssm put-parameter"
expect 1 e13d "is private" "${EC2_ANS[@]}" STUB_ZONE_PRIVATE=1
hasnt "ssm put-parameter"
expect 1 e13e "cannot list the Route 53 hosted zones" "${EC2_ANS[@]}" STUB_ZONES_ERROR="An error occurred (AccessDenied)"
expect 1 e13f "release versions (x.y.z)" "${EC2_ANS[@]}" AF_VERSION=9.9.9-rc.1 AF_ECS_SOURCE="$ROOT/deploy/aws"
# A URL the host fetches is readable in the stack and the command: no credentials in it.
# Refused by the variable's name: the URL, credential included, is never printed.
expect 2 e13g "AF_EC2_UPDATE_URL carries credentials" "${EC2_ANS[@]}" AF_EC2_UPDATE_URL=https://u:pw-leak@example.test/update.sh
expect 2 e13h "AF_EC2_INSTALLER_URL carries credentials" "${EC2_ANS[@]}" "AF_EC2_INSTALLER_URL=https://example.test/i.sh?X-Amz-Signature=sig-leak"
expect 2 e13i "AF_DIST_URL_BASE carries credentials" "${EC2_ANS[@]}" "AF_DIST_URL_BASE=https://example.test/rel?token=tok-leak"
expect 2 e13j "AF_EC2_UPDATE_URL carries credentials" "${EC2_ANS[@]}" AF_EC2_UPDATE_URL=HTTPS://u:pw-leak@example.test/update.sh
expect 2 e13k "AF_EC2_INSTALLER_URL is not an https" "${EC2_ANS[@]}" AF_EC2_INSTALLER_URL=ftp://example.test/i.sh
! grep -q -- '-leak' "$W/out.e13g" "$W/out.e13h" "$W/out.e13i" "$W/out.e13j" || fail "a credential in a URL was printed"
hasnt "ssm send-command"
hasnt "ssm put-parameter"
# A source directory with the ECS files only still serves ECS.
mkdir -p "$W/ecs-only"; cp -R "$W/rel/stage/agent-fleet-$VER/aws/ecs" "$W/ecs-only/ecs"
run ecsonly "${ANSWERS[@]}" AF_ECS_SOURCE="$W/ecs-only" || true
grep -q "using the deploy files in $W/ecs-only" "$W/out.ecsonly" || { cat "$W/out.ecsonly"; fail "an ECS-only source was refused"; }

echo "== 14: ec2-single builds: create-stack with its parameters and the stack policy, then /healthz =="
run4 e14 "${EC2_ANS[@]}" AF_INSTALL_YES=1 || { cat "$W/out.e14"; fail "the ec2-single build failed"; }
grep -qF "Tenant settings > Operations > Members > Add member" "$W/out.e14" || fail "the ec2-single build summary did not include member onboarding"
c="$(cat "$S4/ec2-create")"
for a in "--template-body file://$W/home/agent-fleet-ecs/agent-fleet-$VER/aws/ec2-single/cfn.yaml" \
         "--stack-policy-body file://$W/home/agent-fleet-ecs/agent-fleet-$VER/aws/ec2-single/stack-policy.json" \
         "--capabilities CAPABILITY_IAM CAPABILITY_AUTO_EXPAND"; do
  case "$c" in *"$a"*) ;; *) fail "create-stack lacks $a: $c" ;; esac
done
for kv in HostedZoneId:ZEXAMPLE1 Fqdn:afs.example.test "Version:$VER" SsmPrefix:/agent-fleet/afs \
          AdminEmails:a@example.test AllowedSignIn:a@example.test IdP:google GoogleClientId:gid.apps \
          Persistence:retain InstanceType:t3.large DataVolumeSizeGb:50 "DistUrlBase:file://$W/rel" \
          ClientSecretName:google-client-secret \
          InstallerUrl:https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-compose.sh; do
  grep -qF "{\"ParameterKey\":\"${kv%%:*}\",\"ParameterValue\":\"${kv#*:}\"}" "$S4/ec2-params.json" || fail "the stack lacks ${kv%%:*}=${kv#*:}: $(cat "$S4/ec2-params.json")"
done
! grep -q ec2-secret "$LOG" "$S4/ec2-params.json" || fail "the client secret reached a command line or the stack"
grep -q "up: https://afs.example.test ($VER)" "$W/out.e14" || fail "the build did not report the Console"
grep -q "oauth2/callback" "$W/out.e14" || fail "the build did not name the redirect URI"

echo "== 15: the same version again: nothing to do; another FQDN is another deployment =="
run4 e15 "${RERUN[@]}" || { cat "$W/out.e15"; fail "the re-run failed"; }
grep -q "already runs $VER" "$W/out.e15" || fail "the re-run did not see $VER installed"
hasnt "cloudformation create-stack"; hasnt "update.sh AF_VERSION"
expect 1 e15b "serves afs.example.test, not other.example.test" "${RERUN[@]}" AF_INSTALL_FQDN=other.example.test AF_INSTALL_YES=1
hasnt "ssm send-command"
# Each command runs from a file of its own, and is recorded when it is sent.
grep -q 'mktemp /root/af-installer' "$S4/last-cmd.json" || fail "the helper does not run from a file of its own"
grep -q " i-0abc cmd-1 status" "$CMDS" || fail "the command was not recorded"
# The Control Plane answers on the host, the public name does not (the proxy is down): not done.
echo down > "$S4/public-health"
run4 e15c "${RERUN[@]}" || { cat "$W/out.e15c"; fail "the re-run did not start the proxy again"; }
grep -q "does not answer ok; starting the stack again" "$W/out.e15c" || fail "a Console down on its public name was taken for done"
has "docker compose up -d in=agent-fleet-$VER"
echo down > "$S4/public-health"
expect 1 e15d "docker compose logs caddy" "${RERUN[@]}" STUB_PUBLIC_DOWN=1
echo ok > "$S4/public-health"

echo "== 16: an older install upgrades through Run Command: dry run, then update.sh =="
echo VERSION=9.9.8 > "$S4/srv/current/.env"; echo 9.9.8 > "$S4/cp-tag"
expect 2 e16a "AF_INSTALL_YES=1" "${RERUN[@]}"
hasnt "update.sh AF_VERSION"
run4 e16 "${RERUN[@]}" AF_INSTALL_YES=1 || { cat "$W/out.e16"; fail "the upgrade failed"; }
# In the directory itself, not through the link: compose names the project after it.
has "update.sh AF_VERSION=$VER args=--dry-run base=file://$W/rel in=agent-fleet-$VER"
has "update.sh AF_VERSION=$VER args= base=file://$W/rel in=agent-fleet-$VER"
grep -qx "VERSION=$VER" "$S4/srv/current/.env" || fail "the upgrade did not move VERSION"
grep -q "afs runs $VER" "$W/out.e16" || fail "the upgrade did not report the new version"

echo "== 17: a bundle that changes the compose files stops until reviewed; the host's own diff stays on it =="
echo VERSION=9.9.8 > "$S4/srv/current/.env"; echo 9.9.8 > "$S4/cp-tag"; echo "# the host's own" > "$S4/srv/current/update.sh"
expect 1 e17 "AF_INSTALL_BUNDLE_REVIEWED=1" "${RERUN[@]}" AF_INSTALL_YES=1 STUB_UPD_DRY_RC=3
grep -q "+release-change" "$W/out.e17" || fail "the difference between the releases was not shown"
! grep -q "host-secret-header" "$W/out.e17" || fail "a difference against the host's own files left the host"
grep -rq "host-secret-header" "$S4/varlib/logs" || fail "the whole dry-run output was not kept on the host"
[ "$(stat -c %a "$S4/varlib/logs")" = 700 ] || fail "the host log directory is readable by others"
grep -qx "# the host's own" "$S4/srv/current/update.sh" || fail "the dry run replaced the host's update.sh"
hasnt "update.sh AF_VERSION=$VER args= "
grep -qx "VERSION=9.9.8" "$S4/srv/current/.env" || fail "VERSION moved without a review"
[ ! -e "$S4/srv/current/.af-dryrun-update.sh" ] || fail "the dry run left its update.sh on the host"
expect 1 e17c "was not read whole" "${RERUN[@]}" AF_INSTALL_YES=1 AF_INSTALL_BUNDLE_REVIEWED=1 STUB_UPD_DRY_RC=3 STUB_CMD_TRUNC=1
hasnt "args=--bundle-reviewed"
# The host's compose files change between the dry run and the real run: the approval was for
# the dry run's diff.
expect 1 e17d "changed since the dry run" "${RERUN[@]}" AF_INSTALL_YES=1 AF_INSTALL_BUNDLE_REVIEWED=1 STUB_UPD_DRY_RC=3 STUB_CHANGE_AFTER_DRY=1
hasnt "args=--bundle-reviewed"
grep -qx "VERSION=9.9.8" "$S4/srv/current/.env" || fail "VERSION moved after the plan changed"
# A key set in .env is part of what update.sh reviews.
expect 1 e17e "changed since the dry run" "${RERUN[@]}" AF_INSTALL_YES=1 AF_INSTALL_BUNDLE_REVIEWED=1 STUB_UPD_DRY_RC=3 STUB_CHANGE_AFTER_DRY=2
hasnt "args=--bundle-reviewed"
sed -i '/^NEWKEY=/d' "$S4/srv/current/.env"
run4 e17b "${RERUN[@]}" AF_INSTALL_YES=1 AF_INSTALL_BUNDLE_REVIEWED=1 STUB_UPD_DRY_RC=3 || { cat "$W/out.e17b"; fail "the reviewed upgrade failed"; }
has "update.sh AF_VERSION=$VER args=--bundle-reviewed"
grep -qx "VERSION=$VER" "$S4/srv/current/.env" || fail "the reviewed upgrade did not move VERSION"

echo "== 18: no downgrade; a failing update.sh is an error; a start that stopped part way is resumed =="
echo VERSION=10.0.0 > "$S4/srv/current/.env"; echo 10.0.0 > "$S4/cp-tag"
expect 1 e18 "newer than $VER" "${RERUN[@]}" AF_INSTALL_YES=1
hasnt "update.sh AF_VERSION"
echo VERSION=9.9.8 > "$S4/srv/current/.env"; echo 9.9.8 > "$S4/cp-tag"
expect 1 e18b "update.sh on i-0abc stopped (exit 7)" "${RERUN[@]}" AF_INSTALL_YES=1 STUB_UPD_RC=7
expect 1 e18c "update.sh on i-0abc stopped (exit 1)" "${RERUN[@]}" AF_INSTALL_YES=1 STUB_UPD_PARTIAL=1
grep -qx "VERSION=$VER" "$S4/srv/current/.env" || fail "the partial upgrade stand-in did not move .env"
# .env says the new version but the Control Plane is down: the re-run starts it, no update.sh.
# It was started with an overlay: the start keeps it.
run4 e18d "${RERUN[@]}" STUB_OVERLAY=/x/docker-compose.yml,/x/over.yml || { cat "$W/out.e18d"; fail "the re-run did not resume the start"; }
grep -q "starting it again" "$W/out.e18d" || fail "the re-run took a stopped Control Plane for done"
has "docker compose up -d in=agent-fleet-$VER files=/x/docker-compose.yml:/x/over.yml"; hasnt "update.sh AF_VERSION"
# A COMPOSE_FILE in .env wins over the list on the container: compose reads it there itself.
echo down > "$S4/cp-health"; echo "COMPOSE_FILE=docker-compose.yml:new.yml" >> "$S4/srv/current/.env"
run4 e18e "${RERUN[@]}" STUB_OVERLAY=/x/docker-compose.yml,/x/over.yml || { cat "$W/out.e18e"; fail "the start with COMPOSE_FILE in .env failed"; }
has "docker compose up -d in=agent-fleet-$VER files="; hasnt "files=/x/docker-compose.yml"
sed -i '/^COMPOSE_FILE=/d' "$S4/srv/current/.env"
grep -q "afs runs $VER" "$W/out.e18d" || fail "the resumed start was not reported"

echo "== 19: a bad bundle, a busy host and a command that does not end =="
echo VERSION=9.9.8 > "$S4/srv/current/.env"; echo 9.9.8 > "$S4/cp-tag"
cp "$W/rel/v$VER/SHA256SUMS" "$W/sums.saved"
# Always a different first character, so the sum is wrong whatever it was.
sed -i 's/^[0-9]/x/; s/^[a-f]/0/' "$W/rel/v$VER/SHA256SUMS"
cmp -s "$W/rel/v$VER/SHA256SUMS" "$W/sums.saved" && fail "the checksum was not changed"
expect 1 e19 "sha256 mismatch" "${RERUN[@]}" AF_INSTALL_YES=1
cp "$W/sums.saved" "$W/rel/v$VER/SHA256SUMS"
hasnt "update.sh AF_VERSION"; hasnt "file://$S4/public-health"
flock "$S4/lock" sleep 30 & holder=$!
sleep 0.5
expect 1 e19b "another command of this script is running on i-0abc" "${RERUN[@]}" AF_INSTALL_YES=1
kill "$holder"; wait "$holder" 2>/dev/null || true
hasnt "update.sh AF_VERSION"
expect 1 e19c "has not ended" "${RERUN[@]}" AF_INSTALL_YES=1 STUB_CMD_HANG=1
grep -q "cmd-1" "$W/out.e19c" || fail "the command ID was not printed"

echo "== 19d: ec2-single needs the region's default VPC: it is looked for before any question =="
fresh4
# No Console name is given: were the check after the first build question, the run would stop on
# "AF_INSTALL_FQDN is required" instead.
expect 1 e19d "has no default VPC" "${EC2_ANS[@]}" AF_INSTALL_FQDN= AF_INSTALL_YES=1 STUB_NO_DEFAULT_VPC=1
has "ec2 describe-vpcs"; hasnt "route53"
grep -qF "ec2 create-default-vpc" "$W/out.e19d" || fail "e19d: the way out was not shown"
grep -qF "ap-northeast-3" "$W/out.e19d" || fail "e19d: the region was not named"
hasnt "cloudformation create-stack"; hasnt "ssm put-parameter"
expect 1 e19e "cannot look for the default VPC" "${EC2_ANS[@]}" AF_INSTALL_FQDN= AF_INSTALL_YES=1 STUB_VPC_ERR=1
! grep -qF "has no default VPC" "$W/out.e19e" || fail "e19e: a failed lookup was reported as a missing VPC"
hasnt "cloudformation create-stack"; hasnt "ssm put-parameter"
fresh4

echo "== 19f: Graviton: a t4g type reaches the stack; a bundle whose template predates it stops early =="
fresh4
expect 0 e19f "up: https://afs.example.test ($VER)" "${EC2_ANS[@]}" AF_INSTALL_INSTANCE_TYPE=t4g.large AF_INSTALL_YES=1
grep -qF '{"ParameterKey":"InstanceType","ParameterValue":"t4g.large"}' "$S4/ec2-params.json" || fail "e19f: the stack lacks InstanceType=t4g.large"
fresh4
expect 2 e19g "the same size of t4g" "${EC2_ANS[@]}" AF_INSTALL_INSTANCE_TYPE=t4g.nano AF_INSTALL_YES=1
hasnt "ssm put-parameter"
mkdir -p "$W/old-aws"; cp -R "$W/rel/stage/agent-fleet-$VER/aws/." "$W/old-aws/"
# The trailing comment names a t4g type: a comment is not an offer.
sed -i 's/^\(    AllowedValues: \[t3\.medium.*t3\.2xlarge\).*\]$/\1] # not t4g.large/' "$W/old-aws/ec2-single/cfn.yaml"
grep -qxF '    AllowedValues: [t3.medium, t3.large, t3.xlarge, t3.2xlarge] # not t4g.large' "$W/old-aws/ec2-single/cfn.yaml" || fail "e19h: the old template was not made"
expect 1 e19h "does not offer t4g.large" "${EC2_ANS[@]}" AF_ECS_SOURCE="$W/old-aws" AF_INSTALL_INSTANCE_TYPE=t4g.large AF_INSTALL_YES=1
hasnt "ssm put-parameter"; hasnt "cloudformation create-stack"
fresh4
expect 0 e19i "plan only" "${EC2_ANS[@]}" AF_ECS_SOURCE="$W/old-aws"
fresh4

echo "== 19j: every instance type the installer takes is in the template, and every t4g picks the arm64 AMI =="
CFN_T="$ROOT/deploy/aws/ec2-single/cfn.yaml"
# shellcheck disable=SC2016 # the $1 is the text being matched
types="$(sed -n -E 's/^valid_instance_type\(\) \{ case "\$1" in ([^)]*)\).*/\1/p' "$INSTALL" | tr '|' '\n' | sort)"
[ -n "$types" ] || fail "e19j: the installer's types were not read"
listed="$(sed -n -E 's/^    AllowedValues: \[(t3\..*)\]$/\1/p' "$CFN_T" | tr -d ' ' | tr ',' '\n' | sort)"
[ "$types" = "$listed" ] || fail "e19j: installer and template differ: [$types] vs [$listed]"
arm="$(sed -n -E 's/^    - !Equals \[!Ref InstanceType, (.*)\]$/\1/p' "$CFN_T" | sort)"
[ "$(printf '%s\n' "$listed" | grep '^t4g\.')" = "$arm" ] || fail "e19j: the Arm64 condition does not list exactly the t4g types: [$arm]"
grep -qxF '  Arm64: !Or' "$CFN_T" || fail "e19j: the Arm64 condition is not an OR of the types"
grep -qF 'ImageId: !If [Arm64, !Ref LatestUbuntuArm64Ami, !Ref LatestUbuntuAmi]' "$CFN_T" || fail "e19j: the AMI does not follow Arm64"
for a in ':amd64' 'Arm64:arm64'; do
  sed -n "/^  LatestUbuntu${a%:*}Ami:/,/Default:/p" "$CFN_T" | grep -qxF '    Type: AWS::SSM::Parameter::Value<AWS::EC2::Image::Id>' \
    || fail "e19j: the ${a#*:} AMI parameter is not resolved from SSM"
  sed -n "/^  LatestUbuntu${a%:*}Ami:/,/Default:/p" "$CFN_T" \
    | grep -qxF "    Default: /aws/service/canonical/ubuntu/server/24.04/stable/current/${a#*:}/hvm/ebs-gp3/ami-id" \
    || fail "e19j: the ${a#*:} AMI parameter does not name Canonical's ${a#*:} image"
done

echo "== 20: a DNS record of the name, or a stack another run created meanwhile, stops a first build =="
fresh4
expect 1 e20 "already has a DNS record" "${EC2_ANS[@]}" AF_INSTALL_YES=1 STUB_RECORD="afs.example.test.	CNAME"
hasnt "cloudformation create-stack"
# What stops a build is a record the stack's A record cannot sit beside, by type: an A or CNAME at
# the name (even behind another record there), an NS below the apex. The zone's own name, with only
# its NS and SOA, is a valid Console name; a TXT or AAAA at the name does not collide either.
expect 1 e20i "already has a DNS record (A)" "${EC2_ANS[@]}" AF_INSTALL_YES=1 STUB_RECORD="afs.example.test.	A"
hasnt "cloudformation create-stack"
expect 1 e20j "already has a DNS record (A)" "${EC2_ANS[@]}" AF_INSTALL_YES=1 \
  STUB_RECORD=$'afs.example.test.\tAAAA\nafs.example.test.\tA'
hasnt "cloudformation create-stack"
expect 1 e20k "already has a DNS record (NS, a delegation)" "${EC2_ANS[@]}" AF_INSTALL_YES=1 STUB_RECORD="afs.example.test.	NS"
hasnt "cloudformation create-stack"
fresh4
expect 0 e20g "example.test" "${EC2_ANS[@]}" AF_INSTALL_FQDN=example.test \
  STUB_RECORD=$'example.test.\tNS\nexample.test.\tSOA'
! grep -qF "already has a DNS record" "$W/out.e20g" || fail "e20g: the zone apex with only NS and SOA was refused"
expect 0 e20h "afs.example.test" "${EC2_ANS[@]}" STUB_RECORD=$'afs.example.test.\tAAAA\nafs.example.test.\tTXT'
! grep -qF "already has a DNS record" "$W/out.e20h" || fail "e20h: a TXT and an AAAA at the name were refused"
expect 0 e20l "afs.example.test" "${EC2_ANS[@]}" STUB_RECORD=
! grep -qF "already has a DNS record" "$W/out.e20l" || fail "e20l: an empty window was taken for a record"
fresh4
expect 1 e20b "another run created afs meanwhile" "${EC2_ANS[@]}" AF_INSTALL_YES=1 STUB_EC2_RACE=1
[ ! -s "$S4/ec2" ] || fail "the race stand-in made a stack"
# A replaced client secret goes to a parameter of the build's own, written before the stack:
# a run that loses the name leaves the shared one alone and removes its own.
expect 1 e20c "another run created afs meanwhile" "${EC2_ANS[@]}" AF_INSTALL_YES=1 STUB_EC2_RACE=1 \
  AF_INSTALL_GOOGLE_CLIENT_SECRET=loser-secret AF_INSTALL_REPLACE_SECRET=1
grep -q '"Value":"ec2-secret"' "$S4/ssm_agent-fleet_afs_google-client-secret" || fail "the losing run replaced the client secret"
! ls "$S4"/ssm_agent-fleet_afs_google-client-secret.b* >/dev/null 2>&1 || fail "the losing run left its own secret"
# The winner's stack names its own parameter; nothing is written after create-stack, so a run
# cut off right after it leaves a stack that reads the right secret.
run4 e20d "${EC2_ANS[@]}" AF_INSTALL_YES=1 AF_INSTALL_GOOGLE_CLIENT_SECRET=winner-secret AF_INSTALL_REPLACE_SECRET=1 \
  || { cat "$W/out.e20d"; fail "the build that replaces the client secret failed"; }
own="$(sed -n 's/.*"ParameterKey":"ClientSecretName","ParameterValue":"\(google-client-secret\.b[0-9]*\)".*/\1/p' "$S4/ec2-params.json")"
[ -n "$own" ] || fail "the stack does not name the build's own secret: $(cat "$S4/ec2-params.json")"
grep -q '"Value":"winner-secret"' "$S4/ssm_agent-fleet_afs_$own" || fail "the build's own secret does not hold the new value"
grep -q '"Value":"ec2-secret"' "$S4/ssm_agent-fleet_afs_google-client-secret" || fail "the shared secret was written over"
c="$(grep -n 'cloudformation create-stack' "$LOG" | cut -d: -f1)"
! tail -n +"$c" "$LOG" | grep -q 'ssm put-parameter' || fail "a secret was written after create-stack"
grep -q -- '--client-request-token agent-fleet-' "$LOG" || fail "create-stack was sent without a request token"
# The answer to an accepted create is lost. Without a secret of its own the run stops and a
# re-run follows the stack; with one, the stack names it: the run follows it, the secret stays.
fresh4
expect 1 e20e "a re-run follows the stack" "${EC2_ANS[@]}" AF_INSTALL_YES=1 STUB_CREATE_LOST=1
run4 e20e2 "${RERUN[@]}" || { cat "$W/out.e20e2"; fail "the re-run did not follow the accepted create"; }
fresh4
printf '{"Name":"/agent-fleet/afs/google-client-secret","Type":"SecureString","Value":"ec2-secret","Overwrite":false}' > "$S4/ssm_agent-fleet_afs_google-client-secret"
run4 e20f "${EC2_ANS[@]}" AF_INSTALL_YES=1 AF_INSTALL_GOOGLE_CLIENT_SECRET=winner-secret AF_INSTALL_REPLACE_SECRET=1 STUB_CREATE_LOST=1 \
  || { cat "$W/out.e20f"; fail "a lost answer to an accepted create was taken for a failure"; }
grep -q "was created by this run" "$W/out.e20f" || fail "the lost answer was not recognised"
own="$(sed -n 's/.*"ParameterKey":"ClientSecretName","ParameterValue":"\(google-client-secret\.b[0-9]*\)".*/\1/p' "$S4/ec2-params.json")"
[ -e "$S4/ssm_agent-fleet_afs_$own" ] || fail "the created stack's own secret was deleted"

echo "== 21: a first boot that did not finish is finished by the re-run =="
fresh4
expect 1 e21 "Run this script again to keep waiting" "${EC2_ANS[@]}" AF_INSTALL_YES=1 STUB_FIRSTBOOT_FAIL=1
run4 e21b "${RERUN[@]}" || { cat "$W/out.e21b"; fail "the re-run did not finish the first boot"; }
has "systemctl restart agent-fleet-boot"
grep -q "already runs $VER" "$W/out.e21b" || fail "the finished first boot was not reported"
rm -f "$S4/boot-state" "$S4/srv/current"
expect 1 e21c "did not finish" "${RERUN[@]}" STUB_BOOT_FAIL=1
grep -q "cannot read SSM" "$W/out.e21c" || fail "the failed boot's log lines did not come back"
# The user data stopped before it wrote the service: say so, not "restart failed".
expect 1 e21d "has no agent-fleet-boot.service, and cloud-init is done" "${RERUN[@]}" STUB_NO_BOOT_UNIT=1
hasnt "systemctl restart"
# cloud-init is still running after the wait: run again later, not "delete the stack".
expect 1 e21f "is still running after 20 minutes" "${RERUN[@]}" STUB_NO_BOOT_UNIT=1 STUB_CLOUDINIT_RUNNING=1
! grep -q "delete the stack" "$W/out.e21f" || fail "a stack still initialising was given up"
# cloud-init is still writing it: wait for cloud-init, then run the service.
run4 e21e "${RERUN[@]}" STUB_NO_BOOT_UNIT=1 STUB_CLOUDINIT_LATE=1 || { cat "$W/out.e21e"; fail "a unit cloud-init wrote late was taken for missing"; }
has "cloud-init status --wait"; has "systemctl restart agent-fleet-boot"

echo "== 22: a data volume from a snapshot: its size, no new secrets =="
fresh4
run4 e22 "${EC2_ANS[@]}" AF_INSTALL_YES=1 AF_INSTALL_DATA_SNAPSHOT=snap-0abc STUB_SNAP_SIZE=80 || { cat "$W/out.e22"; fail "the snapshot build failed"; }
grep -qF '{"ParameterKey":"DataSnapshotId","ParameterValue":"snap-0abc"}' "$S4/ec2-params.json" || fail "DataSnapshotId was not passed"
grep -qF '{"ParameterKey":"DataVolumeSizeGb","ParameterValue":"80"}' "$S4/ec2-params.json" || fail "the volume is smaller than the snapshot"
# A restore never installs afresh: no Version, no SSM prefix to install from.
for k in Version SsmPrefix; do
  grep -qF "{\"ParameterKey\":\"$k\",\"ParameterValue\":\"\"}" "$S4/ec2-params.json" || fail "a restore passed $k: $(cat "$S4/ec2-params.json")"
done
hasnt "ssm put-parameter"
grep -q "runs 9.9.7: run this script again to upgrade" "$W/out.e22" || fail "the restored version was not reported"
fresh4
expect 1 e22b "serves old.example.test (PUBLIC_DOMAIN in its .env), not afs.example.test" "${EC2_ANS[@]}" AF_INSTALL_YES=1 \
  AF_INSTALL_DATA_SNAPSHOT=snap-0abc STUB_SNAP_DOMAIN=old.example.test
fresh4
expect 1 e22c "has no deployment at /srv/agent-fleet/current" "${EC2_ANS[@]}" AF_INSTALL_YES=1 \
  AF_INSTALL_DATA_SNAPSHOT=snap-0abc STUB_SNAP_NOCURRENT=1
[ ! -e "$S4/srv/current" ] || fail "a restore without a deployment installed one"
# A quoted PUBLIC_DOMAIN is read as compose reads it.
fresh4
run4 e22d "${EC2_ANS[@]}" AF_INSTALL_YES=1 AF_INSTALL_DATA_SNAPSHOT=snap-0abc 'STUB_SNAP_DOMAIN="afs.example.test"' \
  || { cat "$W/out.e22d"; fail "a quoted PUBLIC_DOMAIN stopped the restore"; }

echo "== 23: the extracted release is reused for its own source only =="
fresh4
cp -R "$W/rel" "$W/rel2"
run4 e23 "${EC2_ANS[@]}" AF_DIST_URL_BASE="file://$W/rel2" || { cat "$W/out.e23"; fail "the run from another source failed"; }
grep -q "downloading agent-fleet $VER" "$W/out.e23" || fail "the release of another source was taken from the cache"
run4 e23b "${EC2_ANS[@]}" AF_DIST_URL_BASE="file://$W/rel2" || { cat "$W/out.e23b"; fail "the second run from that source failed"; }
grep -q "already in" "$W/out.e23b" || fail "the release was downloaded again from the same source"

echo "== 24: pause / resume / teardown: the same bundle, profile and stack as a build =="
runc() { # runc <name> [VAR=value ...] -- <installer arguments>: run the installer with arguments
  local name="$1"; shift; local envs=()
  while [ "$1" != -- ]; do envs+=("$1"); shift; done; shift
  : > "$LOG"
  env -i "${run_env[@]}" STUB_STATE="$STATE" "${envs[@]}" bash "$INSTALL" "$@" > "$W/out.$name" 2>&1
}
LC_ARGS="--profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress"
LC_ENV=(AF_INSTALL_STACK_PREFIX=afb)
MARK="$W/home/agent-fleet-ecs/state/$ACCT-ap-northeast-3-afb-ingress.teardown"
rm -rf "$W/deploy-state" "$PDIR"; rm -f "$STATE"/ssm_* "$MARK"; echo "$VER" > "$STATE/stack"
# Arguments the installer does not know, and the ones of another subcommand, change nothing.
for bad in "bogus" "pause --purge-secrets" "resume --yes" "teardown --fast" "pause --nope" "pause [--yes]"; do
  : > "$LOG"; rc=0
  # shellcheck disable=SC2086 # the words are the arguments
  runc lcbad "${LC_ENV[@]}" -- $bad || rc=$?
  [ "$rc" = 2 ] || fail "'$bad' was not refused with exit 2 ($rc)"
  [ ! -s "$LOG" ] || fail "'$bad' reached AWS"
done
# The flags of the other kind of deployment are refused before AWS is reached.
for bad in "pause --fast" "teardown --keep-nat-eip"; do
  : > "$LOG"; rc=0
  # shellcheck disable=SC2086 # the words are the arguments
  runc lcec2 AF_INSTALL_TARGET=ec2-single AF_INSTALL_STACK_PREFIX=afs -- $bad || rc=$?
  [ "$rc" = 2 ] || fail "'$bad' on ec2-single was not refused ($rc)"
  grep -q "are for an ecs deployment" "$W/out.lcec2" || fail "ec2-single refusal does not say why"
done
rc=0; runc lcecs2 AF_INSTALL_STACK_PREFIX=afb -- teardown --no-snapshot || rc=$?
{ [ "$rc" = 2 ] && grep -q "is for an ec2-single deployment" "$W/out.lcecs2"; } || fail "--no-snapshot on an ecs deployment was not refused ($rc)"
# --help is answered before anything else.
runc lchelp -- teardown --help || fail "--help failed"
grep -q "usage: install-ecs.sh" "$W/out.lchelp" || fail "--help printed no usage"
[ ! -s "$LOG" ] || fail "--help reached AWS"

# A plan: the account and region first, the record made again (CloudShell reclaimed the home),
# the bundle's pause.sh without --yes. No secret, no image copy, no build.
runc lcplan "${LC_ENV[@]}" -- pause || { cat "$W/out.lcplan"; fail "the pause plan failed"; }
grep -q "==> account $ACCT, region ap-northeast-3" "$W/out.lcplan" || fail "the account and region were not printed"
grep -q "==> pause af.example.test (afb-ingress) in account $ACCT, region ap-northeast-3" "$W/out.lcplan" || fail "the target was not printed"
has "capture-env.sh VERSION= stdin=redirected $LC_ARGS --force"
has "pause.sh VERSION= stdin=devnull $LC_ARGS"
hasnt "--yes"; hasnt "--fast"; hasnt "standup.sh"; hasnt "crane "; hasnt "ssm put-parameter"
grep -q "plan only: add --yes to pause" "$W/out.lcplan" || fail "the pause plan did not say how to go on"
[ -s "$REC/params/30-ingress" ] || fail "the missing record was not made"
grep -q "verified and extracted" "$W/out.lcplan" || fail "the bundle was not downloaded and checked"

# With the record present it is not made again; the flags reach pause.sh.
runc lcpause "${LC_ENV[@]}" -- pause --yes --fast --keep-db --keep-nat || { cat "$W/out.lcpause"; fail "pause --yes failed"; }
has "pause.sh VERSION= stdin=devnull $LC_ARGS --fast --keep-db --keep-nat --yes"
hasnt "capture-env.sh"
grep -q "paused" "$W/out.lcpause" || fail "pause --yes did not say it is paused"
# The answers file's AF_INSTALL_YES is a build's, never a pause's or a teardown's: the child is
# started for its plan alone.
runc lcenvyes "${LC_ENV[@]}" AF_INSTALL_YES=1 -- teardown || fail "teardown with AF_INSTALL_YES failed"
grep -q "teardown.sh .*afb-ingress$" "$LOG" || fail "teardown did not start in plan mode"
hasnt "--yes"

runc lcresume "${LC_ENV[@]}" -- resume || { cat "$W/out.lcresume"; fail "resume failed"; }
has "pause.sh VERSION= stdin=devnull $LC_ARGS --up"
hasnt "capture-env.sh"; hasnt "--yes"
grep -q "resumed: https://af.example.test" "$W/out.lcresume" || fail "resume did not say where it is"

echo "== 24b: teardown: the record is made fresh, the plan stops without --yes, the flags pass =="
runc lctd "${LC_ENV[@]}" -- teardown || { cat "$W/out.lctd"; fail "the teardown plan failed"; }
has "capture-env.sh VERSION= stdin=redirected $LC_ARGS --force"
has "teardown.sh VERSION= stdin=devnull $LC_ARGS"
hasnt "--yes"; hasnt "--purge"
grep -q "plan only: add --yes to delete" "$W/out.lctd" || fail "the teardown plan did not say how to go on"
[ ! -e "$MARK" ] || fail "a plan left a teardown mark"
runc lctdy "${LC_ENV[@]}" -- teardown --yes --purge-retained --purge-secrets || { cat "$W/out.lctdy"; fail "teardown --yes failed"; }
has "teardown.sh VERSION= stdin=devnull $LC_ARGS --purge-retained --purge-secrets --yes"
grep -q "no terminal to ask on: --yes is taken as the confirmation" "$W/out.lctdy" || fail "an unattended teardown did not say what confirmed it"
[ ! -e "$MARK" ] || fail "a finished teardown left its mark"
grep -q "Rebuild from the record in CloudShell" "$W/out.lctdy" || fail "the rebuild pointer was not shown"

echo "== 24c: with a terminal, a teardown asks for the FQDN; a wrong one deletes nothing =="
printf 'wrong.example.test\n' > "$W/tty-wrong"; printf 'af.example.test\n' > "$W/tty-right"
rc=0; runc lctty1 "${LC_ENV[@]}" AF_TTY="$W/tty-wrong" -- teardown --yes || rc=$?
[ "$rc" = 1 ] || fail "a wrong FQDN did not stop the teardown ($rc)"
hasnt "--yes"
has "teardown.sh VERSION= stdin=devnull $LC_ARGS"   # the plan is shown before the question
grep -q "Type the FQDN" "$W/out.lctty1" || fail "the FQDN was not asked for"
[ ! -e "$MARK" ] || fail "a refused teardown left its mark"
runc lctty2 "${LC_ENV[@]}" AF_TTY="$W/tty-right" -- teardown --yes || { cat "$W/out.lctty2"; fail "the right FQDN did not go on"; }
# The NAT Elastic IP question follows the FQDN. AF_TTY is a plain file here, which every read opens
# from its start: the answer is the FQDN again, which is not an "n", so it keeps (the default).
grep -q "Keep the NAT gateway's Elastic IP" "$W/out.lctty2" || fail "the NAT Elastic IP was not asked about"
has "teardown.sh VERSION= stdin=devnull $LC_ARGS --keep-nat-eip --yes"
# A pause is not irreversible: no question.
runc lctty3 "${LC_ENV[@]}" AF_TTY="$W/tty-wrong" -- pause --yes || fail "pause asked for the FQDN"
has "pause.sh VERSION= stdin=devnull $LC_ARGS --yes"
# The terminal alone (no answers) asks the usual region and prefix questions first.
printf '\nafb\naf.example.test\n\n' > "$W/tty-asked"
runc lctty4 AF_TTY="$W/tty-asked" -- teardown --yes || { cat "$W/out.lctty4"; fail "teardown on a terminal without answers failed"; }
has "teardown.sh VERSION= stdin=devnull $LC_ARGS --keep-nat-eip --yes"
# The NAT Elastic IP: "n" releases it, the flags decide without asking, and both at once are refused.
runc lcnat2 "${LC_ENV[@]}" AF_TTY="$W/tty-right" -- teardown --yes --release-nat-eip || { cat "$W/out.lcnat2"; fail "teardown --release-nat-eip failed"; }
has "teardown.sh VERSION= stdin=devnull $LC_ARGS --release-nat-eip --yes"
! grep -q "Keep the NAT gateway's Elastic IP" "$W/out.lcnat2" || fail "a flag was asked about again"
runc lcnat3 "${LC_ENV[@]}" -- teardown --yes --keep-nat-eip || fail "teardown --keep-nat-eip failed"
has "teardown.sh VERSION= stdin=devnull $LC_ARGS --keep-nat-eip --yes"
rc=0; runc lcnat4 "${LC_ENV[@]}" -- teardown --yes --keep-nat-eip --release-nat-eip || rc=$?
[ "$rc" = 2 ] || fail "both NAT Elastic IP flags were accepted ($rc)"
hasnt "teardown.sh"
# A bundle from before the choice has a teardown.sh that stops on a flag it does not know: the
# flags are not passed (keeping is what it always did), and a release is refused before anything changes.
BUNDLE_TD="$W/home/agent-fleet-ecs/agent-fleet-$VER/aws/ecs/teardown.sh"
cp "$BUNDLE_TD" "$W/teardown.stub.saved"
sed -i -e '/--release-nat-eip/d' -e '2i case " $* " in *" --keep-nat"*|*" --release-"*) exit 64 ;; esac' "$BUNDLE_TD"
runc lcold1 "${LC_ENV[@]}" AF_TTY="$W/tty-right" -- teardown --yes || { cat "$W/out.lcold1"; fail "an old bundle's teardown failed"; }
has "teardown.sh VERSION= stdin=devnull $LC_ARGS --yes"
! grep -q "Keep the NAT gateway's Elastic IP" "$W/out.lcold1" || fail "an old bundle was asked about the address"
runc lcold2 "${LC_ENV[@]}" -- teardown --yes --keep-nat-eip || { cat "$W/out.lcold2"; fail "--keep-nat-eip failed on an old bundle"; }
hasnt "--keep-nat-eip"
rc=0; runc lcold3 "${LC_ENV[@]}" -- teardown --yes --release-nat-eip || rc=$?
{ [ "$rc" = 2 ] && grep -q "cannot release the NAT Elastic IP" "$W/out.lcold3"; } || fail "a release on an old bundle was not refused ($rc)"
hasnt "teardown.sh"; hasnt "capture-env.sh"
cp "$W/teardown.stub.saved" "$BUNDLE_TD"
rc=0; runc lcnat5 "${LC_ENV[@]}" -- pause --release-nat-eip || rc=$?
[ "$rc" = 2 ] || fail "pause took a teardown flag ($rc)"
# A build's AF_INSTALL_YES left in the environment is not an answer: the questions are asked, and
# a pause is not aimed at the default stack unasked. On a real terminal, through curl | bash.
cat > "$W/pty-lc.sh" <<'SH'
#!/usr/bin/env bash
# pty-lc.sh <installer> <args...>: the installer on stdin, as under curl | bash
inst="$1"; shift
cat "$inst" | bash -s -- "$@"
SH
: > "$LOG"
python3 -I "$W/pty.py" "|afb" \
  env -i "${run_env[@]}" STUB_STATE="$STATE" AF_TTY=/dev/tty AF_INSTALL_YES=1 bash "$W/pty-lc.sh" "$INSTALL" pause --yes > "$W/out.lcpty1" 2>&1 \
  || { cat "$W/out.lcpty1"; fail "pause on a terminal with a leftover AF_INSTALL_YES failed"; }
grep -q "stack name prefix .*\]: afb" "$W/out.lcpty1" || fail "the stack prefix was not asked for (AF_INSTALL_YES counted as an answer)"
has "pause.sh VERSION= stdin=devnull $LC_ARGS --yes"
# The FQDN typed on a real terminal, the script on stdin: wrong first, then right.
: > "$LOG"; rc=0
python3 -I "$W/pty.py" "wrong.example.test" \
  env -i "${run_env[@]}" STUB_STATE="$STATE" AF_TTY=/dev/tty "${LC_ENV[@]}" bash "$W/pty-lc.sh" "$INSTALL" teardown --yes > "$W/out.lcpty2" 2>&1 || rc=$?
[ "$rc" = 1 ] || { cat "$W/out.lcpty2"; fail "a wrong FQDN on a terminal did not stop the teardown ($rc)"; }
hasnt "--yes"
: > "$LOG"
python3 -I "$W/pty.py" "af.example.test|" \
  env -i "${run_env[@]}" STUB_STATE="$STATE" AF_TTY=/dev/tty "${LC_ENV[@]}" bash "$W/pty-lc.sh" "$INSTALL" teardown --yes > "$W/out.lcpty3" 2>&1 \
  || { cat "$W/out.lcpty3"; fail "the right FQDN on a terminal did not go on"; }
hasx "teardown.sh VERSION= stdin=devnull $LC_ARGS"          # the plan, with its own stdin
hasx "teardown.sh VERSION= stdin=devnull $LC_ARGS --keep-nat-eip --yes"    # the deletion, with its own
# An "n" at the NAT Elastic IP question releases it (a real terminal gives each read its own line).
: > "$LOG"
python3 -I "$W/pty.py" "af.example.test|n" \
  env -i "${run_env[@]}" STUB_STATE="$STATE" AF_TTY=/dev/tty "${LC_ENV[@]}" bash "$W/pty-lc.sh" "$INSTALL" teardown --yes > "$W/out.lcnat1" 2>&1 \
  || { cat "$W/out.lcnat1"; fail "teardown with an answer of n failed"; }
hasx "teardown.sh VERSION= stdin=devnull $LC_ARGS --release-nat-eip --yes"
# A release that did not finish (the child failed after "n") is carried on by the same command:
# the question is not asked again, so "keep" cannot overwrite the pending release.
rec_td="$W/deploy-state/agent-fleet-cloudshell.ap-northeast-3.afb-ingress"
: > "$LOG"; rc=0
python3 -I "$W/pty.py" "af.example.test|n" \
  env -i "${run_env[@]}" STUB_STATE="$STATE" AF_TTY=/dev/tty STUB_LC_FAIL_YES=1 "${LC_ENV[@]}" bash "$W/pty-lc.sh" "$INSTALL" teardown --yes > "$W/out.lcnat6" 2>&1 || rc=$?
[ "$rc" = 7 ] || { cat "$W/out.lcnat6"; fail "the failed teardown did not end in its own exit status ($rc)"; }
[ -r "$MARK" ] || fail "the failed teardown left no mark to carry on from"
printf 'AF_NAT_EIP_FATE=pending-release\nAF_NAT_EIP_ALLOCATION=eipalloc-KEPT\n' >> "$rec_td/env"
: > "$LOG"
python3 -I "$W/pty.py" "af.example.test" \
  env -i "${run_env[@]}" STUB_STATE="$STATE" AF_TTY=/dev/tty STUB_PLAN_PENDING=1 "${LC_ENV[@]}" bash "$W/pty-lc.sh" "$INSTALL" teardown --yes > "$W/out.lcnat7" 2>&1 \
  || { cat "$W/out.lcnat7"; fail "the same command did not finish the teardown"; }
! grep -q "Keep the NAT gateway's Elastic IP" "$W/out.lcnat7" || fail "a pending release was asked about again"
grep -q "release of the NAT Elastic IP chosen on the earlier run is carried on" "$W/out.lcnat7" || fail "the pending release was not said"
hasx "teardown.sh VERSION= stdin=devnull $LC_ARGS --yes"
hasnt "--keep-nat-eip"
[ ! -e "$MARK" ] || fail "a finished teardown left its mark"
# The capture that came before it did not drop the choice (capture-env.sh writes env afresh).
grep -qx 'AF_NAT_EIP_FATE=pending-release' "$rec_td/env" || fail "the record lost the pending release"
# A record that says pending while the plan does not (it is for another deployment) is asked as usual.
: > "$LOG"
python3 -I "$W/pty.py" "af.example.test|" \
  env -i "${run_env[@]}" STUB_STATE="$STATE" AF_TTY=/dev/tty "${LC_ENV[@]}" bash "$W/pty-lc.sh" "$INSTALL" teardown --yes > "$W/out.lcnat8" 2>&1 \
  || { cat "$W/out.lcnat8"; fail "the teardown with a stale pending release failed"; }
grep -q "Keep the NAT gateway's Elastic IP" "$W/out.lcnat8" || fail "a stale pending release suppressed the question"
hasx "teardown.sh VERSION= stdin=devnull $LC_ARGS --keep-nat-eip --yes"
sed -i '/^AF_NAT_EIP_/d' "$rec_td/env"
# The stack is replaced (or updated) while the plan is on the screen: what was confirmed is not
# what would be deleted.
rm -f "$STATE/stackid"; : > "$LOG"; rc=0
python3 -I "$W/pty.py" "af.example.test|" \
  env -i "${run_env[@]}" STUB_STATE="$STATE" AF_TTY=/dev/tty STUB_REPLACE_ON_PLAN=1 "${LC_ENV[@]}" bash "$W/pty-lc.sh" "$INSTALL" teardown --yes > "$W/out.lcpty4" 2>&1 || rc=$?
{ [ "$rc" = 1 ] && grep -q "changed while you were asked" "$W/out.lcpty4"; } || { cat "$W/out.lcpty4"; fail "a stack that changed after the plan was deleted anyway ($rc)"; }
hasnt "--yes"
[ ! -e "$MARK" ] || fail "a refused teardown left its mark"
rm -f "$STATE/stackid"
# The same stack, updated while the plan is shown (the ID is the same: the update time is not).
: > "$LOG"; rc=0
python3 -I "$W/pty.py" "af.example.test|" \
  env -i "${run_env[@]}" STUB_STATE="$STATE" AF_TTY=/dev/tty STUB_UPDATE_ON_PLAN=1 "${LC_ENV[@]}" bash "$W/pty-lc.sh" "$INSTALL" teardown --yes > "$W/out.lcpty4b" 2>&1 || rc=$?
{ [ "$rc" = 1 ] && grep -q "changed while you were asked" "$W/out.lcpty4b"; } || { cat "$W/out.lcpty4b"; fail "a stack updated after the plan was deleted anyway ($rc)"; }
hasnt "--yes"
rm -f "$STATE/stackupd"
# A teardown carried on after the ingress stack is gone: it comes back (built again under the
# same name) while the plan is shown. The stack was absent when the plan was made; it is not now.
printf 'GONE\nCREATE_COMPLETE\n' > "$STATE/status-seq"; printf 'af.example.test\n' > "$MARK"; : > "$LOG"; rc=0
python3 -I "$W/pty.py" "af.example.test|" \
  env -i "${run_env[@]}" STUB_STATE="$STATE" AF_TTY=/dev/tty "${LC_ENV[@]}" bash "$W/pty-lc.sh" "$INSTALL" teardown --yes > "$W/out.lcpty4c" 2>&1 || rc=$?
{ [ "$rc" = 1 ] && grep -q "exists again" "$W/out.lcpty4c"; } || { cat "$W/out.lcpty4c"; fail "a stack built again during the plan was deleted ($rc)"; }
hasnt "--yes"
rm -f "$STATE/status-seq" "$MARK"
# Leftovers of a build in the environment that are not the region or the prefix do not skip the
# questions either (a target of ecs, a parameter directory since deleted).
: > "$LOG"
python3 -I "$W/pty.py" "|afb" \
  env -i "${run_env[@]}" STUB_STATE="$STATE" AF_TTY=/dev/tty AF_INSTALL_TARGET=ecs bash "$W/pty-lc.sh" "$INSTALL" pause --yes > "$W/out.lcpty5" 2>&1 \
  || { cat "$W/out.lcpty5"; fail "pause on a terminal with a leftover AF_INSTALL_TARGET failed"; }
grep -q "stack name prefix .*\]: afb" "$W/out.lcpty5" || fail "the stack prefix was not asked for (AF_INSTALL_TARGET counted as an answer)"
runc lcparams "${LC_ENV[@]}" AF_INSTALL_PARAMS_DIR="$W/deleted-params-dir" -- resume || { cat "$W/out.lcparams"; fail "a deleted parameter directory stopped a resume"; }
# A name in punycode is a valid FQDN.
runc lcidn "${LC_ENV[@]}" STUB_FQDN=af.example.xn--p1ai -- pause || { cat "$W/out.lcidn"; fail "a valid FQDN in punycode was refused"; }
grep -q "pause af.example.xn--p1ai (afb-ingress)" "$W/out.lcidn" || fail "the punycode FQDN was not used"

echo "== 24d: no record and no way to make one: a teardown deletes nothing =="
rm -rf "$W/deploy-state"
rc=0; runc lccapfail "${LC_ENV[@]}" STUB_CAPTURE_FAIL=1 -- teardown --yes || rc=$?
[ "$rc" = 1 ] || fail "a teardown without a record went on ($rc)"
hasnt "teardown.sh"
grep -q "rebuild record could not be made" "$W/out.lccapfail" || fail "the missing record was not reported"
# A pause does not need the record to scale down: it warns and goes on.
runc lccappause "${LC_ENV[@]}" STUB_CAPTURE_FAIL=1 -- pause --yes || { cat "$W/out.lccappause"; fail "a pause stopped on a record that could not be made"; }
has "pause.sh VERSION= stdin=devnull $LC_ARGS --yes"
grep -q "WARNING: the deployment was not recorded" "$W/out.lccappause" || fail "the failed record was not reported"
# The record cannot even be staged (a file where its directory goes): the same, not a silent exit.
: > "$W/statefile"
rc=0; runc lcnostage "${LC_ENV[@]}" AF_DEPLOY_STATE_DIR="$W/statefile" -- teardown --yes || rc=$?
{ [ "$rc" = 1 ] && grep -q "rebuild record could not be made" "$W/out.lcnostage"; } || fail "an unwritable record directory did not stop the teardown cleanly ($rc)"
hasnt "teardown.sh"
runc lcnostage2 "${LC_ENV[@]}" AF_DEPLOY_STATE_DIR="$W/statefile" -- pause --yes || { cat "$W/out.lcnostage2"; fail "an unwritable record directory stopped a pause"; }
has "pause.sh VERSION= stdin=devnull $LC_ARGS --yes"
grep -q "WARNING: the deployment was not recorded" "$W/out.lcnostage2" || fail "the unwritable record directory was not reported"

echo "== 24e: a script that stops part way: its exit status, then a re-run that finishes =="
rm -rf "$W/deploy-state"
rc=0; runc lcfail "${LC_ENV[@]}" STUB_LC_FAIL=1 -- pause --yes || rc=$?
[ "$rc" = 7 ] || fail "the exit status of pause.sh was lost ($rc)"
grep -q "Run the same command again" "$W/out.lcfail" || fail "a stopped run did not say to run again"
rc=0; runc lcfailtd "${LC_ENV[@]}" STUB_LC_FAIL=1 -- teardown --yes || rc=$?
[ "$rc" = 7 ] || fail "the exit status of teardown.sh was lost ($rc)"
[ -r "$MARK" ] || fail "a teardown that stopped part way left no mark to carry on from"
runc lcfail2 "${LC_ENV[@]}" -- teardown --yes || { cat "$W/out.lcfail2"; fail "the re-run after the failure did not finish"; }
[ ! -e "$MARK" ] || fail "a finished re-run left the mark"

echo "== 24f: what is not there, what is still changing, what a record alone is not =="
rc=0; runc lcstatus "${LC_ENV[@]}" STUB_STATUS=UPDATE_IN_PROGRESS -- pause --yes || rc=$?
{ [ "$rc" = 1 ] && grep -q "UPDATE_IN_PROGRESS" "$W/out.lcstatus"; } || fail "a stack in the middle of a deploy was paused ($rc)"
hasnt "pause.sh"
# A teardown does not start under a deploy either: it would stop the Control Plane and fail on the stack.
rc=0; runc lcstatus2 "${LC_ENV[@]}" STUB_STATUS=UPDATE_IN_PROGRESS -- teardown --yes || rc=$?
{ [ "$rc" = 1 ] && grep -q "UPDATE_IN_PROGRESS" "$W/out.lcstatus2"; } || fail "a stack in the middle of a deploy was torn down ($rc)"
hasnt "teardown.sh"; hasnt "capture-env.sh"
# A deletion that failed is carried on from the earlier record, which is not made again.
rc=0; runc lcdelfail "${LC_ENV[@]}" STUB_STATUS=DELETE_FAILED -- teardown --yes || rc=$?
[ "$rc" = 0 ] || { cat "$W/out.lcdelfail"; fail "a teardown over a DELETE_FAILED stack did not go on ($rc)"; }
hasnt "capture-env.sh"; has "teardown.sh VERSION= stdin=devnull $LC_ARGS --yes"
rc=0; runc lcdelfail2 "${LC_ENV[@]}" STUB_STATUS=DELETE_FAILED -- pause --yes || rc=$?
[ "$rc" = 1 ] || fail "a DELETE_FAILED stack was paused ($rc)"
# A deletion in flight is waited for, and nothing starts meanwhile: it ends failed (the earlier
# record is what there is) ...
printf 'DELETE_IN_PROGRESS\nDELETE_IN_PROGRESS\nDELETE_FAILED\n' > "$STATE/status-seq"
runc lcdelwait "${LC_ENV[@]}" AF_STACK_POLL_SEC=0 -- teardown --yes || { cat "$W/out.lcdelwait"; fail "a teardown over a deletion in flight failed"; }
[ "$(grep -c StackStatus "$LOG")" -ge 3 ] || fail "the deletion in flight was not waited for"
[ "$(grep -n StackStatus "$LOG" | tail -1 | cut -d: -f1)" -lt "$(grep -n 'teardown.sh VERSION' "$LOG" | head -1 | cut -d: -f1)" ] || fail "teardown.sh started before the deletion settled"
hasnt "capture-env.sh"
# ... or gone, and then only the mark of a teardown this installer began lets it go on.
printf 'DELETE_IN_PROGRESS\nDELETE_IN_PROGRESS\nGONE\n' > "$STATE/status-seq"; rm -f "$MARK"
rc=0; runc lcdelgone1 "${LC_ENV[@]}" AF_STACK_POLL_SEC=0 -- teardown --yes || rc=$?
{ [ "$rc" = 1 ] && grep -q "nothing to tear down" "$W/out.lcdelgone1"; } || fail "a deletion that finished under a record alone was carried on ($rc)"
hasnt "teardown.sh"
printf 'DELETE_IN_PROGRESS\nDELETE_IN_PROGRESS\nGONE\n' > "$STATE/status-seq"; printf 'af.example.test\n' > "$MARK"
runc lcdelgone2 "${LC_ENV[@]}" AF_STACK_POLL_SEC=0 -- teardown --yes || { cat "$W/out.lcdelgone2"; fail "a deletion that finished with its mark was not carried on"; }
grep -q "carrying on with the teardown an earlier run began" "$W/out.lcdelgone2" || fail "the finished deletion was not carried on from the mark"
hasx "teardown.sh VERSION= stdin=devnull $LC_ARGS --yes"
[ "$(grep -n StackStatus "$LOG" | tail -1 | cut -d: -f1)" -lt "$(grep -n 'teardown.sh VERSION' "$LOG" | head -1 | cut -d: -f1)" ] || fail "teardown.sh started before the deletion settled"
rm -f "$STATE/status-seq" "$MARK"
# The last read before the delete fails (throttled): that is not "gone". Nothing is started, and
# the mark of the teardown stays for the next run.
printf 'GONE\nTHROTTLE\n' > "$STATE/status-seq"; printf 'af.example.test\n' > "$MARK"
rc=0; runc lcthrottle "${LC_ENV[@]}" -- teardown --yes || rc=$?
{ [ "$rc" = 1 ] && grep -q "cannot read stack" "$W/out.lcthrottle"; } || { cat "$W/out.lcthrottle"; fail "a failed last read was taken for a stack that is gone ($rc)"; }
hasnt "teardown.sh"
[ -r "$MARK" ] || fail "the mark of an unfinished teardown was lost"
rm -f "$STATE/status-seq" "$MARK"
# A deploy that starts after the stack was read, with the same ID and update time: refused, also
# with no terminal to ask on.
printf 'UPDATE_COMPLETE\nUPDATE_COMPLETE\nUPDATE_IN_PROGRESS\n' > "$STATE/status-seq"
rc=0; runc lcdeploying "${LC_ENV[@]}" -- teardown --yes || rc=$?
{ [ "$rc" = 1 ] && grep -q "changed while you were asked" "$W/out.lcdeploying"; } || { cat "$W/out.lcdeploying"; fail "a stack that began deploying was torn down ($rc)"; }
hasnt "teardown.sh"
rm -f "$STATE/status-seq" "$MARK"
rm -f "$STATE/stack" "$MARK"
rc=0; runc lcgone "${LC_ENV[@]}" -- resume || rc=$?
{ [ "$rc" = 1 ] && grep -q "does not exist" "$W/out.lcgone"; } || fail "a deployment that is not there was resumed ($rc)"
hasnt "pause.sh"
# The record of a deployment that is gone is not a reason to delete in its name: it is made
# for rebuilding. Another deployment may stand where it stood, and teardown.sh sweeps by account.
[ -r "$REC/params/30-ingress" ] || fail "the test has no record to refuse"
rc=0; runc lcnomark "${LC_ENV[@]}" -- teardown --yes || rc=$?
{ [ "$rc" = 1 ] && grep -q "nothing to tear down" "$W/out.lcnomark"; } || fail "a record alone restarted a teardown ($rc)"
hasnt "teardown.sh"
# A mark of another account is not this deployment's.
printf 'af.example.test\n' > "$W/home/agent-fleet-ecs/state/999999999999-ap-northeast-3-afb-ingress.teardown"
rc=0; runc lcnomark2 "${LC_ENV[@]}" -- teardown --yes || rc=$?
[ "$rc" = 1 ] || fail "another account's mark restarted a teardown ($rc)"
hasnt "teardown.sh"
# A mark and a record, and no FQDN in the mark: nothing is confirmed against an empty name.
: > "$MARK"
rc=0; runc lcnofqdn AF_TTY="$W/tty-right" "${LC_ENV[@]}" -- teardown --yes || rc=$?
{ [ "$rc" = 1 ] && grep -q "no usable FQDN" "$W/out.lcnofqdn"; } || fail "a teardown with no FQDN went on ($rc)"
hasnt "teardown.sh"
# The teardown an earlier run began: the mark and the record are what it goes on from.
printf 'af.example.test\n' > "$MARK"
runc lcgone2 "${LC_ENV[@]}" -- teardown --yes || { cat "$W/out.lcgone2"; fail "the re-run of a cut-off teardown failed"; }
has "teardown.sh VERSION= stdin=devnull $LC_ARGS --yes"
hasnt "capture-env.sh"
grep -q "carrying on with the teardown an earlier run began" "$W/out.lcgone2" || fail "the re-run did not say it carries on"
[ ! -e "$MARK" ] || fail "the re-run left the mark"
rm -rf "$W/deploy-state"
rc=0; runc lcnorec "${LC_ENV[@]}" -- teardown --yes || rc=$?
{ [ "$rc" = 1 ] && grep -q "nothing to tear down" "$W/out.lcnorec"; } || fail "a teardown of nothing did not say so ($rc)"
hasnt "teardown.sh"

echo "== 24g: a profile with a slash keeps its record where capture-env.sh writes it =="
rm -rf "$W/deploy-state"; echo "$VER" > "$STATE/stack"
runc lcslash AF_PROFILE=team/prod AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 -- || { cat "$W/out.lcslash"; fail "the run with a slash in the profile failed"; }
[ -s "$W/deploy-state/team/prod.ap-northeast-3.afb-ingress/env" ] || fail "the record of a profile with a slash was not published"
! grep -q "WARNING" "$W/out.lcslash" || fail "the record of a profile with a slash was judged incomplete"

echo "== 25: ec2-single pause / resume / teardown run the bundle's scripts =="
fresh4
E=(AF_INSTALL_TARGET=ec2-single AF_INSTALL_STACK_PREFIX=afs AF_EC2_POLL_SEC=0 AF_EC2_HEALTH_TRIES=2 AF_HEALTH_URL="file://$S4/public-health"
   STUB_STATE="$S4")
e2() { # e2 <name> [VAR=value | installer argument ...]: the VAR=value words are the environment
  local n="$1" a; shift; local ev=() ar=()
  for a in "$@"; do case "$a" in [A-Z]*=*) ev+=("$a") ;; *) ar+=("$a") ;; esac; done
  : > "$LOG"; env -i "${run_env[@]}" "${E[@]}" "${ev[@]}" bash "$INSTALL" "${ar[@]}" > "$W/out.$n" 2>&1; }
e2rc() { local n="$1" want="$2" text="$3" rc=0; shift 3; e2 "$n" "$@" || rc=$?; { [ "$rc" = "$want" ] && grep -qF -- "$text" "$W/out.$n"; } || { cat "$W/out.$n"; fail "$n: expected exit $want and '$text', got $rc"; }; }
up4() { echo CREATE_COMPLETE > "$S4/ec2"; echo running > "$S4/inst-state"; echo ok > "$S4/public-health"
        printf '{"Name":"/agent-fleet/afs/master-key"}' > "$S4/ssm_agent-fleet_afs_master-key"
        printf '{"Name":"/agent-fleet/afs/cookie-secret"}' > "$S4/ssm_agent-fleet_afs_cookie-secret"; rm -f "$W/deploy-state"/ec2-single.*; }
up4
# A stack that is not there is said so, and a plan changes nothing.
rm -f "$S4/ec2"
e2rc p0 1 "does not exist" pause
up4
e2 p1 pause || { cat "$W/out.p1"; fail "the ec2-single pause plan failed"; }
grep -q "plan only: add --yes to pause" "$W/out.p1" || fail "the pause plan did not say it changed nothing"
hasnt "ec2 stop-instances"; hasnt "agent-fleet compose-stop"
# pause --yes: Compose first, then the instance; the stack is not touched.
e2 p2 pause --yes || { cat "$W/out.p2"; fail "the ec2-single pause failed"; }
c="$(grep -n 'agent-fleet compose-stop' "$LOG" | head -1 | cut -d: -f1)"; d="$(grep -n 'ec2 stop-instances' "$LOG" | head -1 | cut -d: -f1)"
{ [ -n "$c" ] && [ -n "$d" ] && [ "$c" -lt "$d" ]; } || fail "the instance was stopped before Compose (compose line '$c', stop line '$d')"
hasnt "cloudformation update-stack"; hasnt "cloudformation delete-stack"
[ "$(cat "$S4/inst-state")" = stopped ] || fail "the instance is not stopped"
# Again: already paused, nothing more is sent.
e2 p3 pause --yes || { cat "$W/out.p3"; fail "pausing a paused deployment failed"; }
grep -q "already paused" "$W/out.p3" || fail "a paused deployment was not recognised"
hasnt "ec2 stop-instances"
# resume: the instance starts, the Console answers.
rm -f "$S4/public-health"
e2 r1 resume || { cat "$W/out.r1"; fail "the ec2-single resume failed"; }
has "ec2 start-instances"
grep -q "resumed: https://afs.example.test" "$W/out.r1" || fail "resume did not report the Console"
# A Console that stays down is an error that says where to look.
echo stopped > "$S4/inst-state"; rm -f "$S4/public-health"
e2rc r2 1 "journalctl -u agent-fleet-boot" resume AF_EC2_HEALTH_TRIES=1 STUB_NO_START_HEALTH=1
echo stopped > "$S4/inst-state"

# teardown: a plan writes nothing.
up4
e2 t1 teardown || { cat "$W/out.t1"; fail "the ec2-single teardown plan failed"; }
grep -q "snapshot the data volume vol-0data" "$W/out.t1" || fail "the plan does not name the snapshot"
hasnt "create-snapshot"; hasnt "delete-stack"
# --yes (no terminal): stop, snapshot, then the stack; secrets stay, the volume stays.
e2 t2 teardown --yes STUB_INSTANCE_TYPE=t4g.large || { cat "$W/out.t2"; fail "the ec2-single teardown failed"; }
for step in 'ec2 stop-instances' 'ec2 create-snapshot' 'cloudformation delete-stack'; do
  n="$(grep -n "$step" "$LOG" | head -1 | cut -d: -f1)"; [ -n "$n" ] || fail "no '$step' in the teardown"
  [ "${n:-0}" -gt "${prev:-0}" ] || fail "'$step' is out of order"; prev="$n"
done
unset prev
hasnt "ec2 delete-volume"; hasnt "ssm delete-parameters"
grep -q "AF_INSTALL_DATA_SNAPSHOT=snap-0final" "$W/out.t2" || fail "the rebuild command was not printed"
grep -q "AF_INSTALL_INSTANCE_TYPE=t4g.large" "$W/out.t2" || fail "the rebuild command does not name the instance type"
[ ! -s "$S4/ec2" ] || fail "the stack is still there"
[ ! -e "$W/deploy-state/ec2-single.ap-northeast-3.afs.teardown" ] || fail "the teardown left its record"
# --purge-*: the volume and the parameters go, the snapshot is the rebuild source and stays.
up4
e2 t3 teardown --yes --purge-retained --purge-secrets || { cat "$W/out.t3"; fail "the purging teardown failed"; }
has "ec2 delete-volume --volume-id vol-0data"; has "ssm delete-parameters"; hasnt "ec2 delete-snapshot"
[ ! -e "$S4/ssm_agent-fleet_afs_master-key" ] || fail "--purge-secrets left a parameter"
# --no-snapshot, and Persistence=delete: said out loud.
up4
e2 t4 teardown --no-snapshot STUB_PERSISTENCE=delete || { cat "$W/out.t4"; fail "the no-snapshot plan failed"; }
grep -q "the data is lost for good" "$W/out.t4" || fail "losing the data was not said"
e2 t5 teardown --yes --no-snapshot STUB_PERSISTENCE=delete || { cat "$W/out.t5"; fail "the no-snapshot teardown failed"; }
hasnt "create-snapshot"; has "cloudformation delete-stack"
# A teardown cut off after delete-stack (the record names the stack and says it was deleting) is
# carried on, and its snapshot is reused; with no record there is nothing to do.
ARN=arn:aws:cloudformation:ap-northeast-3:123456789012:stack/afs/e1
REC25="$W/deploy-state/ec2-single.ap-northeast-3.afs.teardown"
up4; rm -f "$S4/ec2"
e2rc t6 1 "nothing to tear down" teardown --yes
printf 'stack_id=%s\naccount=123456789012\nfqdn=afs.example.test\npersistence=retain\nssm_prefix=/agent-fleet/afs\nvolume=vol-0data\nsnapshot=snap-0final\ndeleting=%s\nssm_listed=1\nssm_names=/agent-fleet/afs/master-key\n' "$ARN" "$ARN" > "$REC25"
mkdir -p "$W/home/agent-fleet-ecs/state"; printf 'afs.example.test\n' > "$W/home/agent-fleet-ecs/state/$ACCT-ap-northeast-3-afs.teardown"
e2 t7 teardown --yes --purge-retained --purge-secrets || { cat "$W/out.t7"; fail "the cut-off teardown was not carried on"; }
grep -q "carrying on with the teardown an earlier run began" "$W/out.t7" || fail "carrying on was not said"
# The stack is gone but the retained volume is not: it may have been attached elsewhere and written
# to, so it is snapshotted afresh before it is deleted.
c="$(grep -n 'ec2 create-snapshot' "$LOG" | head -1 | cut -d: -f1)"; d="$(grep -n 'ec2 delete-volume --volume-id vol-0data' "$LOG" | head -1 | cut -d: -f1)"
{ [ -n "$c" ] && [ -n "$d" ] && [ "$c" -lt "$d" ]; } || fail "the retained volume was deleted without a new snapshot first (snapshot line '$c', delete line '$d')"
hasnt "cloudformation delete-stack"
has "ssm delete-parameters --names /agent-fleet/afs/master-key"; hasnt "cookie-secret"
# A record of another deployment of the same name (another stack ID) is never carried on.
up4; printf 'stack_id=arn:aws:cloudformation:ap-northeast-3:123456789012:stack/afs/OLD\naccount=123456789012\nsnapshot=snap-0old\ndeleting=x\n' > "$REC25"
e2rc t8 1 "belongs to an earlier deployment" teardown --yes
hasnt "cloudformation delete-stack"; hasnt "create-snapshot"; rm -f "$REC25"
# A live stack is snapshotted afresh even when a record holds an older snapshot (the volume may have
# been written to since); the old one is never read.
up4; printf 'stack_id=%s\naccount=123456789012\nsnapshot=snap-0old\n' "$ARN" > "$REC25"
e2 t9 teardown --yes || { cat "$W/out.t9"; fail "the teardown with an old snapshot in the record failed"; }
has "ec2 create-snapshot"; hasnt "snap-0old"
# A delete-stack the AWS refuses leaves no proof of a deletion: the next run snapshots again (the
# volume may have been written to after a resume) and the record is never taken as a deletion.
up4; rm -f "$REC25"
e2rc t9b 1 "cannot delete afs" teardown --yes STUB_DELETE_DENIED=1 STUB_INSTANCE_TYPE=t4g.xlarge
grep -qx 'instance_type=t4g.xlarge' "$REC25" || fail "the record does not keep the instance type: $(cat "$REC25")"
! grep -q '^deleting=' "$REC25" || fail "a refused delete-stack was recorded as a deletion"
e2 t9c teardown --yes || { cat "$W/out.t9c"; fail "the run after a refused delete-stack failed"; }
has "ec2 create-snapshot"
# A stack that is gone and a record that never had its deletion accepted: nothing is deleted.
up4; printf 'stack_id=%s\naccount=123456789012\nvolume=vol-0data\nsnapshot=snap-0final\nssm_listed=1\nssm_names=/agent-fleet/afs/master-key\n' "$ARN" > "$REC25"
rm -f "$S4/ec2"; printf 'afs.example.test\n' > "$W/home/agent-fleet-ecs/state/$ACCT-ap-northeast-3-afs.teardown"
e2rc t9d 1 "never had its deletion accepted" teardown --yes --purge-secrets --purge-retained
hasnt "ssm delete-parameters"; hasnt "ec2 delete-volume"; rm -f "$REC25" "$W/home/agent-fleet-ecs/state/$ACCT-ap-northeast-3-afs.teardown"
# The volume is already gone (Persistence=delete) when a cut-off teardown is run again: the
# recorded snapshot is still named for the rebuild.
up4; printf 'stack_id=%s\naccount=123456789012\nfqdn=afs.example.test\npersistence=delete\nssm_prefix=/agent-fleet/afs\ninstance_type=t4g.xlarge\nvolume=vol-0data\nsnapshot=snap-0final\ndeleting=%s\n' "$ARN" "$ARN" > "$REC25"
rm -f "$S4/ec2"; : > "$S4/vol-gone"; printf 'afs.example.test\n' > "$W/home/agent-fleet-ecs/state/$ACCT-ap-northeast-3-afs.teardown"
e2 t9e teardown --yes || { cat "$W/out.t9e"; fail "the teardown of a stack whose volume is gone failed"; }
grep -q "AF_INSTALL_DATA_SNAPSHOT=snap-0final" "$W/out.t9e" || fail "the recorded snapshot was not named when the volume was gone"
grep -q "AF_INSTALL_INSTANCE_TYPE=t4g.xlarge" "$W/out.t9e" || fail "the recorded instance type was not named"
rm -f "$S4/vol-gone"
# Parameters listed on two pages are all deleted.
up4; printf '{"Name":"/agent-fleet/afs/oidc-client-secret"}' > "$S4/ssm_agent-fleet_afs_oidc-client-secret"; rm -f "$REC25"
e2 t9f teardown --yes --purge-secrets STUB_SSM_PAGES=2 || { cat "$W/out.t9f"; fail "the purge of two pages failed"; }
for k in master-key cookie-secret oidc-client-secret; do
  [ ! -e "$S4/ssm_agent-fleet_afs_$k" ] || fail "--purge-secrets left $k (a second page was not read)"
done
# A run without a snapshot clears the one an earlier run recorded, so a later run never reuses it.
up4; printf 'stack_id=%s\naccount=123456789012\nsnapshot=snap-0old\n' "$ARN" > "$REC25"
e2rc t9g 1 "cannot delete afs" teardown --yes --no-snapshot STUB_DELETE_DENIED=1
grep -q '^snapshot=$' "$REC25" || fail "--no-snapshot left the recorded snapshot: $(cat "$REC25")"
# A record of another stack is not carried on for the stack the caller was shown.
printf 'stack_id=%s\naccount=123456789012\nfqdn=afs.example.test\nvolume=vol-0data\nsnapshot=snap-0final\ndeleting=%s\n' "$ARN" "$ARN" > "$REC25"
rm -f "$S4/ec2"; : > "$LOG"; rc=0
env -i "${run_env[@]}" PATH="$W/bin:$PATH" STUB_STATE="$S4" AF_EC2_POLL_SEC=0 bash "$W/home/agent-fleet-ecs/agent-fleet-$VER/aws/ec2-single/teardown.sh" \
  --profile p --region ap-northeast-3 --stack afs --stack-id arn:aws:cloudformation:ap-northeast-3:123456789012:stack/afs/OTHER --yes --purge-retained > "$W/out.t9h" 2>&1 || rc=$?
{ [ "$rc" = 1 ] && grep -q "is not the stack that was shown" "$W/out.t9h"; } || { cat "$W/out.t9h"; fail "a record of another stack was carried on ($rc)"; }
hasnt "ec2 delete-volume"; rm -f "$REC25"
# A refused delete-stack with a failing state read is not a deletion: nothing is recorded as one.
up4; rm -f "$REC25" "$S4/throttle"
e2rc t9i 1 "state could not be read" teardown --yes STUB_DELETE_THROTTLE=1
! grep -q '^deleting=' "$REC25" || fail "a refused delete-stack with a failed read was recorded as a deletion"
rm -f "$S4/throttle" "$REC25"
# A teardown without a snapshot keeps naming the one recorded with the accepted deletion.
up4; printf 'stack_id=%s\naccount=123456789012\nfqdn=afs.example.test\npersistence=delete\nvolume=vol-0data\nsnapshot=snap-0final\ndeleting=%s\n' "$ARN" "$ARN" > "$REC25"
rm -f "$S4/ec2"; : > "$S4/vol-gone"; printf 'afs.example.test\n' > "$W/home/agent-fleet-ecs/state/$ACCT-ap-northeast-3-afs.teardown"
e2 t9j teardown --yes --no-snapshot || { cat "$W/out.t9j"; fail "the no-snapshot run of an accepted deletion failed"; }
grep -q "AF_INSTALL_DATA_SNAPSHOT=snap-0final" "$W/out.t9j" || fail "the snapshot of the accepted deletion was dropped"
rm -f "$S4/vol-gone"
# An SSM state that cannot be read stops the pause before anything is stopped.
up4
e2rc p9 1 "cannot read the SSM state" pause --yes STUB_PING_ERR=1
hasnt "ec2 stop-instances"
# A deletion that was accepted and then failed leaves the stack and the volume: the instance may
# have been started and written to since, so the recorded snapshot is not reused.
up4; printf 'stack_id=%s\naccount=123456789012\nfqdn=afs.example.test\nvolume=vol-0data\nsnapshot=snap-0old\ndeleting=%s\n' "$ARN" "$ARN" > "$REC25"
e2 t9k0 teardown || { cat "$W/out.t9k0"; fail "the plan after a failed deletion failed"; }
grep -q "snapshot the data volume vol-0data" "$W/out.t9k0" || fail "the plan does not announce a new snapshot"
! grep -q "was snapshotted as snap-0old" "$W/out.t9k0" || fail "the plan promised the old snapshot"
e2 t9k teardown --yes || { cat "$W/out.t9k"; fail "the teardown after a failed deletion failed"; }
has "ec2 create-snapshot"; hasnt "snap-0old"
# The snapshot decides: still pending, failed or of another volume, and nothing is deleted.
for st in pending error; do
  up4; rm -f "$REC25"
  e2rc "t10$st" 1 "snapshot snap-0final is " teardown --yes STUB_SNAP_STATE=$st
  grep -q "snap-0final is .*$st" "$W/out.t10$st" || fail "the $st snapshot was not named"
  hasnt "cloudformation delete-stack"; hasnt "ec2 delete-volume"
done
up4; rm -f "$REC25"
e2rc t11 1 "is not of vol-0data" teardown --yes STUB_SNAP_VOL=vol-0other
hasnt "cloudformation delete-stack"
# Not an ec2-single stack (an ECS ingress stack named by mistake): refused before anything changes.
up4; rm -f "$REC25"
e2rc t12 1 "is not an ec2-single stack" teardown --yes STUB_NOT_EC2=1
hasnt "cloudformation delete-stack"; hasnt "create-snapshot"; hasnt "ec2 stop-instances"
# --no-snapshot with --purge-retained would delete the only copy; --purge-secrets refuses a prefix
# that is not the stack's own.
up4
e2rc t13 2 "only copy of the data" teardown --yes --no-snapshot --purge-retained
e2rc t14 1 "not /agent-fleet/afs" teardown --yes --purge-secrets STUB_SSM_PREFIX=/agent-fleet/other
hasnt "cloudformation delete-stack"; hasnt "ssm delete-parameters"; rm -f "$REC25"
# The stack it was shown is the stack it deletes: the script addressed directly, with another ID.
up4
: > "$LOG"; rc=0
env -i "${run_env[@]}" PATH="$W/bin:$PATH" STUB_STATE="$S4" AF_EC2_POLL_SEC=0 bash "$W/home/agent-fleet-ecs/agent-fleet-$VER/aws/ec2-single/teardown.sh" \
  --profile p --region ap-northeast-3 --stack afs --stack-id arn:aws:cloudformation:ap-northeast-3:123456789012:stack/afs/OTHER --yes > "$W/out.t15" 2>&1 || rc=$?
{ [ "$rc" = 1 ] && grep -q "is not the stack that was shown" "$W/out.t15"; } || { cat "$W/out.t15"; fail "a replaced stack was not refused ($rc)"; }
hasnt "cloudformation delete-stack"; rm -f "$REC25"
# A surviving volume that something else holds is not snapshotted or deleted: the stack is gone and
# the volume is attached to another instance.
up4; rm -f "$S4/ec2"
printf 'stack_id=%s\naccount=123456789012\nfqdn=afs.example.test\npersistence=retain\nssm_prefix=/agent-fleet/afs\nvolume=vol-0data\ndeleting=%s\n' "$ARN" "$ARN" > "$REC25"
e2rc t16 1 "is attached to i-other" teardown --yes --purge-retained STUB_VOL_ATT=i-other
hasnt "create-snapshot"; hasnt "ec2 delete-volume"; rm -f "$REC25"
# A volume that is still in use when the stack is gone is left alone.
up4; rm -f "$REC25"
e2rc t17 1 "is not available" teardown --yes --purge-retained STUB_VOL_STATE=in-use
has "cloudformation delete-stack"; hasnt "ec2 delete-volume"; rm -f "$REC25"
# A snapshot that is gone while the stack was being deleted is looked for again before the volume goes.
up4; rm -f "$REC25"; rm -f "$S4/snap-reads"
e2rc t18 1 "snapshot snap-0final is missing" teardown --yes --purge-retained STUB_SNAP_LOST_AFTER=1
has "cloudformation delete-stack"; hasnt "ec2 delete-volume"; rm -f "$REC25" "$S4/snap-reads"
# A warning on stderr beside the right answer is not "gone": the checks still run before the volume goes.
up4; rm -f "$REC25" "$S4/snap-reads"
e2rc t18b 1 "snapshot snap-0final is missing" teardown --yes --purge-retained STUB_SNAP_LOST_AFTER=1 STUB_VOL_WARN=1
hasnt "ec2 delete-volume"; rm -f "$REC25" "$S4/snap-reads"
# A list cut off before its marker is never deleted from, and a prefix that is empty deletes nothing.
up4; printf 'stack_id=%s\naccount=123456789012\nssm_prefix=/agent-fleet/afs\nssm_names=/agent-fleet/afs/master-key\n' "$ARN" > "$REC25"
e2 t19b teardown --yes --purge-secrets STUB_SSM_PREFIX= || { cat "$W/out.t19b"; fail "the teardown with a half-written list failed"; }
hasnt "ssm delete-parameters"; rm -f "$REC25"
# A list of parameters belongs to the prefix it was made under: a stack that no longer says the same
# prefix does not get the old list deleted.
up4; printf 'stack_id=%s\naccount=123456789012\nssm_prefix=/agent-fleet/afs\nssm_listed=1\nssm_names=/agent-fleet/afs/master-key\n' "$ARN" > "$REC25"
e2 t19 teardown --yes --purge-secrets STUB_SSM_PREFIX= || { cat "$W/out.t19"; fail "the teardown with a changed prefix failed"; }
hasnt "ssm delete-parameters"; rm -f "$REC25"
# A pause cut off after Compose stopped leaves the instance running with no Console: resume starts Compose.
up4; rm -f "$S4/public-health"
e2 r3 resume || { cat "$W/out.r3"; fail "resume of a running instance without a Console failed"; }
has "agent-fleet compose-start"; hasnt "ec2 start-instances"

echo "OK: install-ecs stub test passed"
