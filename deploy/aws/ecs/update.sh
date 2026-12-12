#!/usr/bin/env bash
# Agent Fleet — update an ECS / ecs-ec2 deployment in one command (guide/operate/aws-ecs/upgrade.md, executable).
#
#   VERSION=0.2.0 deploy/aws/ecs/update.sh --profile af-sandbox --region ap-northeast-1
#   VERSION=0.2.0 deploy/aws/ecs/update.sh --profile p --region r --push   # from the ECR push on
#
# The counterpart of `docker compose pull && docker compose up -d` for a compose deployment
# (guide/operate/run/upgrade.md, "Upgrade Docker Compose") and of `deploy/local/run-dev.sh` for dev. Running the
# steps by hand from guide/operate/aws-ecs/upgrade.md is fine; this exists because three of its steps are
# pitfalls unless you already know them:
#
#  1. A tag can be deployed while it is not in ECR. CloudFormation only takes a string, so an
#     update that forgot to push (or pushed to another region) "succeeds", and the CP task then
#     fails to come up with CannotPullContainerError. Here both images are checked to exist
#     before the deploy, so it fails earlier.
#  2. With a mutable tag (the :dev sandbox style), CFN reports "no changes" and nothing happens.
#     An update re-pushed to the same tag has zero template diff, so the CP keeps running the
#     old task. The empty changeset is detected and turned into an ECS force-new-deployment.
#  3. Workspaces do not update themselves. The adapter rebuilds the task definition on every
#     Start, so a running workspace picks the release up only when it is stopped and started
#     again. Who is running now is listed at the end (in the Console the same fact reaches
#     each user as the "restart required" badge on the WS bar —
#     control-plane/runtime_ecs_stale.go).
#  4. A release can need a NEW ECR repository and a new image in it, and CloudFormation will
#     happily deploy the stack that names them first. 0.19.0 moved the engine's fetch and
#     ingest steps into af-engine-tools; a deployment taking that release without the
#     repository (20-platform) and the image (a crane copy from GHCR) gets a 60-engines whose
#     fetch containers cannot pull, while the stack reports a steady state. The three steps go
#     in ONE order, and step 1 below is where it is written down.
#
# Never stop a workspace on the operator's behalf. Stopping kills sessions, and choosing the
# moment belongs to the user (the ADR reason the update toast does not push for a restart).
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
usage: VERSION=<v> update.sh --profile <p> --region <r>
                             [--stack <af-ecs-ingress>] [--template <cfn/30-ingress.yaml>]
                             [--push] [--images-tar <B.tar.gz>] [--registry <prefix>]
                             [--comfy-digest <sha256:…>] [--pool-stack <name>]
                             [--mcp-catalog on|off] [--mcp-catalog-featured on|off] [--force] [--dry-run]
  --profile     aws cli profile (required)
  --region      region of the deployment (required)
  --stack       ingress stack name (default af-ecs-ingress) — the one with ImageTag
  --template    template file (default <script dir>/cfn/30-ingress.yaml)
  --push        run release-ecr.sh first (build must already have produced the images)
  --images-tar  passed through to release-ecr.sh (air-gap B tar)
  --registry    passed through to release-ecr.sh (local image name prefix)
  --comfy-digest pin the ComfyUI image copied when this update moves ImageComfyImageTag off an
                earlier default to this digest of GHCR's comfyui (sha256:<64 hex>). Same
                contract as standup.sh --comfy-digest; ignored (with a warning) when no
                ComfyUI image is copied
  --pool-stack  the 40-ec2-pool stack (ecs-ec2 only), when it cannot be found from the launch
                template's export; it is checked to own that launch template
  --mcp-catalog set 30-ingress McpCatalog in this deploy; later updates keep it. off stops the
                CP's MCP catalog and its reads of the Registry and mcporigin (ADR 0150)
  --mcp-catalog-featured set 30-ingress McpCatalogFeatured; later updates keep it. off stops the
                featured list's fetch of mcporigin's shortlist and its Registry reads; the rest
                of the catalog stays as --mcp-catalog has it
  --force       force a new CP deployment even when CloudFormation reports a change
  --dry-run     print what would happen; touch nothing
EOF
}

VERSION="${VERSION:?set VERSION=<tag> (the ImageTag both images are pushed under)}"
PROFILE=""; REGION=""; STACK="af-ecs-ingress"; TEMPLATE=""
PUSH=0; IMAGES_TAR=""; LOCAL_REGISTRY=""; FORCE=0; DRY=0; COMFY_DIGEST=""; POOL_STACK_ARG=""; MCP_CATALOG=""; MCP_FEATURED=""
while [ $# -gt 0 ]; do
  case "$1" in
    --profile)    PROFILE="${2:?--profile needs a value}"; shift ;;
    --region)     REGION="${2:?--region needs a value}"; shift ;;
    --stack)      STACK="${2:?--stack needs a value}"; shift ;;
    --template)   TEMPLATE="${2:?--template needs a path}"; shift ;;
    --push)       PUSH=1 ;;
    --images-tar) IMAGES_TAR="${2:?--images-tar needs a path}"; shift ;;
    --registry)   LOCAL_REGISTRY="${2:?--registry needs a value}"; shift ;;
    --comfy-digest) COMFY_DIGEST="${2:?--comfy-digest needs a sha256:<64 hex> value}"; shift ;;
    --pool-stack) POOL_STACK_ARG="${2:?--pool-stack needs a value}"; shift ;;
    --mcp-catalog) MCP_CATALOG="${2:?--mcp-catalog needs on or off}"; shift ;;
    --mcp-catalog-featured) MCP_FEATURED="${2:?--mcp-catalog-featured needs on or off}"; shift ;;
    --force)      FORCE=1 ;;
    --dry-run)    DRY=1 ;;
    -h|--help)    usage; exit 0 ;;
    *) echo "unknown arg: $1" >&2; usage; exit 2 ;;
  esac
  shift
done
if [ -z "$PROFILE" ] || [ -z "$REGION" ]; then usage; exit 2; fi
case "$MCP_CATALOG" in
  ""|on|off) ;;
  *) echo "--mcp-catalog wants on or off (got '$MCP_CATALOG')" >&2; exit 2 ;;
esac
case "$MCP_FEATURED" in
  ""|on|off) ;;
  *) echo "--mcp-catalog-featured wants on or off (got '$MCP_FEATURED')" >&2; exit 2 ;;
esac
# Set in the same deploy as the new image, so an opt-out never sees a CP with the catalog on.
CATALOG_OVR=()
[ -z "$MCP_CATALOG" ] || CATALOG_OVR=("McpCatalog=$MCP_CATALOG")
[ -z "$MCP_FEATURED" ] || CATALOG_OVR+=("McpCatalogFeatured=$MCP_FEATURED")
if [ -n "$COMFY_DIGEST" ] && ! [[ "$COMFY_DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "--comfy-digest wants sha256:<64 lowercase hex characters> (got '$COMFY_DIGEST')" >&2
  exit 2
fi

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
[ -n "$TEMPLATE" ] || TEMPLATE="$HERE/cfn/30-ingress.yaml"
AWS=(aws --profile "$PROFILE" --region "$REGION")
# shellcheck source=deploy/aws/ecs/env.sh
# Sourced only for af_cfn_deploy (which goes through S3 past 51,200 bytes) and af_stack_output.
# af_env_init is deliberately NOT called: this script updates a LIVE deployment, and its value
# is that it works with no local capture. The bucket comes from 20-platform's outputs.
. "$HERE/env.sh"
AF_STACK_INGRESS="$STACK"
AF_STACK_PLATFORM="$(af_stack_param "$STACK" PlatformStackName)"
: "${AF_STACK_PLATFORM:=af-ecs-platform}"
TTS_STACK="$(af_tts_stack || true)"
ENGINES_STACK="$(af_engines_stack || true)"
# The pool stack is not optional on ecs-ec2: its user data carries security settings
# (ECS_AWSVPC_BLOCK_IMDS), so an update that cannot find it must stop rather than report
# success while every future slot keeps the old template. af_pool_stack answers "none" for
# a failed lookup too, which is right for env.sh's discovery and wrong here, so the reads
# below do not swallow errors.
stack_param_strict() {
  local v
  v="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$1" \
    --query "Stacks[0].Parameters[?ParameterKey=='$2'].ParameterValue" --output text)" || return 1
  case "$v" in None) v="" ;; esac
  echo "$v"
}
pool_fail() {
  echo "ERROR: $STACK runs WsRuntime=ecs-ec2, but its slot pool stack (40-ec2-pool) $1." >&2
  echo "       This update must redeploy it: the slot user data blocks IMDS for workspace" >&2
  echo "       tasks, and a pool left behind launches every new slot without that." >&2
  echo "       Name it with --pool-stack <stack> (checked against the launch template)." >&2
  exit 1
}
POOL_STACK=""
WS_RUNTIME="$(stack_param_strict "$STACK" WsRuntime)" \
  || { echo "ERROR: cannot read WsRuntime of $STACK" >&2; exit 1; }
if [ "$WS_RUNTIME" = ecs-ec2 ]; then
  pool_lt="$(stack_param_strict "$STACK" Ec2SlotLaunchTemplate)" \
    || pool_fail "cannot be found (reading Ec2SlotLaunchTemplate failed)"
  [ -n "$pool_lt" ] || pool_fail "cannot be found (Ec2SlotLaunchTemplate is empty)"
  if [ -n "$POOL_STACK_ARG" ]; then
    owned="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$POOL_STACK_ARG" \
      --query "Stacks[0].Outputs[?OutputKey=='SlotLaunchTemplateId'].OutputValue" --output text)" \
      || pool_fail "named with --pool-stack ($POOL_STACK_ARG) cannot be read"
    [ "$owned" = "$pool_lt" ] \
      || pool_fail "named with --pool-stack ($POOL_STACK_ARG) owns launch template '$owned', not '$pool_lt'"
    POOL_STACK="$POOL_STACK_ARG"
  else
    exports="$("${AWS[@]}" cloudformation list-exports \
      --query "Exports[?Value=='$pool_lt'&&ends_with(Name,'-SlotLaunchTemplateId')].Name" \
      --output text)" || pool_fail "cannot be looked up (cloudformation list-exports failed)"
    export_name="${exports%%[[:space:]]*}"
    case "$export_name" in
      ?*-SlotLaunchTemplateId) POOL_STACK="${export_name%-SlotLaunchTemplateId}" ;;
      *) pool_fail "cannot be found (no export <stack>-SlotLaunchTemplateId holds $pool_lt)" ;;
    esac
  fi
elif [ -n "$POOL_STACK_ARG" ]; then
  echo "ERROR: --pool-stack given, but $STACK runs WsRuntime=${WS_RUNTIME:-ecs} (no slot pool)" >&2
  exit 2
fi
ACCOUNT="$("${AWS[@]}" sts get-caller-identity --query Account --output text)"
ECR_HOST="$ACCOUNT.dkr.ecr.$REGION.amazonaws.com"

run() {  # dry-run support. Reads always run; only writes go through here.
  if [ "$DRY" = 1 ]; then echo "DRY: $*"; return 0; fi
  "$@"
}
# env.sh's helpers write through af_run, which reads this. Same rule as `run` above: a dry run
# prints the command and touches nothing.
export AF_DRY="$DRY"

# --- 1) the order, in one place (pitfall 4) ---------------------------------
# 🔴 ECR REPOSITORY (20-platform) -> IMAGE (crane copy) -> STACK (60-engines). Each step needs
# the one before it and none of them fails at the time it is skipped:
#
#   - no repository and the crane copy has nowhere to go;
#   - no image and 60-engines deploys perfectly, after which both roles' fetch containers and
#     the ingest task sit in CannotPullContainerError. The service reports a steady state.
#
# Measured 2026-09-11 on the hardware lane, the first time 0.19.0 was put on a deployment:
# neither GHCR nor ECR had the image and 20-platform (which owns the repository) had not been
# updated, so it took three hand-run steps that existed in no script. The plan is printed
# before anything happens so that the order is readable on a --dry-run.
ET_TAG=""; ET_REPAIR=0
# The first default this parameter ever had, and the one that cannot be somebody's choice: it
# names an image speaking contract 1, while the template has asked for a newer number since
# 0.21.0. A live stack records the resolved default, so `deploy` would keep it for ever and
# every ingest would go on exiting 78 — the same shape as OfferBudgetSec=180 below, repaired the
# same way and only for this one value.
ET_STALE_DEFAULT="2026-09-11"
if [ -n "$ENGINES_STACK" ]; then
  # What 60-engines will ask for: the live value, or — on the update that INTRODUCES the
  # parameter — the default the new template brings with it.
  ET_TAG="$(af_stack_param "$ENGINES_STACK" EngineToolsImageTag)"
  [ -n "$ET_TAG" ] || ET_TAG="$(af_cfn_param_default "$HERE/cfn/60-engines.yaml" EngineToolsImageTag)"
  if [ "$ET_TAG" = "$ET_STALE_DEFAULT" ]; then
    et_new="$(af_cfn_param_default "$HERE/cfn/60-engines.yaml" EngineToolsImageTag)"
    case "$et_new" in
      ""|"$ET_STALE_DEFAULT") ;;
      *) ET_TAG="$et_new"; ET_REPAIR=1 ;;
    esac
  fi
fi
# The ComfyUI tag goes stale the same way on every bump of its Default, but an old tag still
# runs — it only lacks the families the new one brings — so this repair never stops a release.
# COMFY_STALE_DEFAULTS lists every Default the template has ever shipped: a live value on one of
# them was never chosen and is moved on; any other value is somebody's choice and is kept.
# 🔴 Moving the Default in cfn/60-engines.yaml means appending the old one here (the stub test
# fails while the current Default is missing from the template or present in this list).
COMFY_STALE_DEFAULTS="v0.34.0"
COMFY_TAG=""; COMFY_REPAIR=0; COMFY_PULLED=0
if [ -n "$ENGINES_STACK" ]; then
  comfy_live="$(af_stack_param "$ENGINES_STACK" ImageComfyImageTag)"
  comfy_new="$(af_cfn_param_default "$HERE/cfn/60-engines.yaml" ImageComfyImageTag)"
  case " $COMFY_STALE_DEFAULTS " in
    *" $comfy_live "*)
      if [ -n "$comfy_new" ] && [ "$comfy_new" != "$comfy_live" ]; then
        COMFY_TAG="$comfy_new"; COMFY_REPAIR=1
      fi ;;
  esac
  # Only a role that runs pulls the image; an LLM-only deployment is told the tag and pays for
  # no copy. Read the way step 1f reads it: before ADR 0072 P6 a model key implied the role.
  comfy_on="$(af_stack_param "$ENGINES_STACK" ImageEnabled)"
  if [ -z "$comfy_on" ] && [ -n "$(af_stack_param "$ENGINES_STACK" ImageModelS3Key)" ]; then
    comfy_on=true
  fi
  [ "$comfy_on" = true ] && COMFY_PULLED=1
fi
echo "==> plan for $STACK (ImageTag=$VERSION):"
[ -n "$POOL_STACK" ] && echo "      0. $POOL_STACK (40-ec2-pool — before 20-platform: it carries the CP's slot PassRole)"
echo "      1. $AF_STACK_PLATFORM (20-platform — it owns the ECR repositories)"
[ "$PUSH" = 1 ] && echo "      2. release-ecr.sh (push af-control-plane / af-workspace :$VERSION)"
[ -n "$TTS_STACK" ] && echo "      3. $TTS_STACK (50-tts)"
if [ -n "$ENGINES_STACK" ]; then
  if [ "$COMFY_REPAIR" = 1 ] && [ "$COMFY_PULLED" = 1 ]; then
    echo "      4. af-engine-tools:${ET_TAG:-<unknown>} and af-comfyui:$COMFY_TAG into ECR, then $ENGINES_STACK (60-engines)"
  else
    echo "      4. af-engine-tools:${ET_TAG:-<unknown>} into ECR, then $ENGINES_STACK (60-engines)"
  fi
fi
echo "      5. $STACK (30-ingress, ImageTag=$VERSION)"

# --- 0) EFS backup preflight (read-only, advisory) ---------------------------------------
# 10-data is not part of this update, so a data stack older than 0.26.0 stays without the EFS
# backup vault and plan. Said before anything runs and again at the end, where it is not lost
# in the deploy output. Never blocks: the upgrade itself does not touch the data stack.
# shellcheck source=deploy/aws/ecs/efs-backup-check.sh
. "$HERE/efs-backup-check.sh"
# A failed read of the ingress stack is "unknown", never the default name (that could be another
# deployment's data stack).
DATA_STACK="$(af_efs_backup_data_stack "$STACK")" || DATA_STACK=""
af_efs_backup_check "$DATA_STACK" "$PROFILE" "$REGION"

# The home task's role is 10-data's (HomeOpsEfsRole), and this script does not deploy 10-data. A
# data stack from before the EFS file-system policy has no such export, and 30-ingress would fail
# on its import after 20-platform had already moved. Read-only, and fail-closed: an unreadable
# ingress stack (no data stack name) or data stack stops here too, before anything runs.
# Order, the window and recovery: cfn/PARAMETERS.md, "Home task (volume root)".
if [ -z "$DATA_STACK" ]; then
  echo "ERROR: could not read $STACK to find its data stack; nothing was changed. Fix access and run again." >&2
  exit 1
fi
if [ -z "$(af_stack_output "$DATA_STACK" HomeOpsEfsRoleArn)" ]; then
  echo "ERROR: $DATA_STACK has no readable HomeOpsEfsRoleArn output - it predates the EFS file-system" >&2
  echo "       policy, or could not be read. If it predates it, update it from this release's" >&2
  echo "       cfn/10-data.yaml first (same parameters), then run this script again straight away:" >&2
  echo "       until 30-ingress follows, Recreate / Clean home / Destroy fail. Nothing was changed." >&2
  exit 1
fi
# The same for the CP's own data root (10-data CpDataFileSystem, #4089): 30-ingress mounts it
# and imports CpDataEfsId. Until 10-data is updated the internal git keeps losing its
# repositories on every CP task replacement, so this stops rather than skip the mount.
if [ -z "$(af_stack_output "$DATA_STACK" CpDataEfsId)" ]; then
  echo "ERROR: $DATA_STACK has no readable CpDataEfsId output - it predates the Control Plane's own" >&2
  echo "       file system, or could not be read. If it predates it, update it from this release's" >&2
  echo "       cfn/10-data.yaml first (same parameters; it only adds resources), then run this script" >&2
  echo "       again. Before that, copy out every internal git repository that still answers: this" >&2
  echo "       upgrade replaces the task whose disk holds their only copy. guide/operate/aws-ecs/upgrade.md," >&2
  echo "       \"The Control Plane's data root\". Nothing was changed." >&2
  exit 1
fi
# The same for the security groups that keep workspace tasks off NFS (#3903): 30-ingress imports
# HomeOpsSgId for the home task, and 40-ec2-pool imports EfsSgId for the slots' rule.
if [ -z "$(af_stack_output "$DATA_STACK" HomeOpsSgId)" ] || [ -z "$(af_stack_output "$DATA_STACK" EfsSgId)" ]; then
  echo "ERROR: $DATA_STACK has no readable HomeOpsSgId / EfsSgId output - it predates the home task's" >&2
  echo "       own security group, or could not be read. If it predates it, update it from this" >&2
  echo "       release's cfn/10-data.yaml first (same parameters; it only adds resources), then run" >&2
  echo "       this script again. cfn/PARAMETERS.md, \"EFS: who may reach the mount targets\"." >&2
  echo "       Nothing was changed." >&2
  exit 1
fi
# The same verdict goes to the Console: the ingress stack carries it to the Control Plane as
# EfsBackup, so an operator who never reads this output still sees the warning. Empty = unknown,
# in which case the parameter is not passed at all.
EFS_BACKUP_MARKER="$(af_efs_backup_marker "$AF_EFS_BACKUP_VERDICT" || true)"

# Workspace subnets (#2716): a fact of the network stack, passed on every update so the CP
# follows it. This script does not deploy 00-network, so a network stack older than the
# subnets has no such output: nothing is passed and the workspaces stay where they are.
NETWORK_STACK="$(af_stack_param "$STACK" NetworkStackName)"
: "${NETWORK_STACK:=af-ecs-network}"
WS_SUBNETS="$(af_stack_output "$NETWORK_STACK" WorkspaceSubnets)"
# Every value below that comes out empty while the ingress stack still holds one is cleared after
# the deploy by af_cfn_clear_params (env.sh): an empty --parameter-overrides value did not clear
# one in the #2763 rehearsal. Before clearing, the empty answer is read again strictly, so a failed read stops the run
# instead of moving workspaces back to the private subnets or dropping the egress proxy.
CLEAR_INGRESS=()
network_output_empty() {  # <output>: 0 when the network stack really has no such output
  local v
  v="$(af_stack_output_strict "$NETWORK_STACK" "$1")" || {
    echo "ERROR: could not read the $1 output of $NETWORK_STACK; stopping so that a transient" >&2
    echo "       failure cannot clear it on $STACK. Re-run." >&2
    exit 1
  }
  [ -z "$v" ]
}
WS_SUBNETS_LIVE="$(af_stack_param "$STACK" WorkspaceSubnets)"
WS_OVR=()
if [ -n "$WS_SUBNETS" ]; then
  WS_OVR=("WorkspaceSubnets=$WS_SUBNETS")
elif [ -n "$WS_SUBNETS_LIVE" ] && network_output_empty WorkspaceSubnets; then
  # 00-network went back to a template without workspace subnets: the ids the CP has are gone.
  WS_OVR=("WorkspaceSubnets="); CLEAR_INGRESS+=(WorkspaceSubnets)
fi
# The egress gateway (EgressRoute=gateway, ADR 0122): its proxy address and token secret, also
# facts of the network stack. Passed whenever the network has them or the ingress stack still
# does, so switching back to nat-gateway clears them.
EGRESS_ADDR="$(af_stack_output "$NETWORK_STACK" EgressProxyAddr)"
EGRESS_SECRET="$(af_stack_output "$NETWORK_STACK" EgressTokenSecretArn)"
EGRESS_OVR=()
if [ -n "$EGRESS_SECRET" ] || [ -n "$(af_stack_param "$STACK" EgressTokenSecretArn)" ]; then
  if [ -z "$EGRESS_SECRET" ] && network_output_empty EgressTokenSecretArn; then
    CLEAR_INGRESS+=(EgressProxyAddr EgressTokenSecretArn)
  fi
  EGRESS_OVR=("EgressProxyAddr=$EGRESS_ADDR" "EgressTokenSecretArn=$EGRESS_SECRET")
fi
# The egress event archive bucket (#2732), a fact of the data stack like the two above: passed
# when 10-data has one or the ingress stack still names one (so dropping the bucket clears it),
# and not at all when the data stack is unknown. A failed read of the output stops the run: the
# purger deletes events once the archive is off, so "could not read" must never mean "none".
# 20-platform carries the CP's grant on it, so that stack's change set below gets it too.
ARCHIVE_OVR=(); PLATFORM_ARCHIVE_OVR=(); PLATFORM_CLEAR=0
if [ -n "$DATA_STACK" ]; then
  if ! ARCHIVE_BUCKET="$(af_stack_output_strict "$DATA_STACK" EgressArchiveBucket)"; then
    echo "ERROR: could not read the EgressArchiveBucket output of $DATA_STACK; stopping so that a" >&2
    echo "       transient failure cannot switch the egress archive off. Re-run." >&2
    exit 1
  fi
  if [ -n "$ARCHIVE_BUCKET" ] || [ -n "$(af_stack_param "$STACK" EgressArchiveBucket)" ]; then
    ARCHIVE_OVR=("EgressArchiveBucket=$ARCHIVE_BUCKET")
    [ -n "$ARCHIVE_BUCKET" ] || CLEAR_INGRESS+=(EgressArchiveBucket)
  fi
  if [ -n "$ARCHIVE_BUCKET" ] || [ -n "$(af_stack_param "$AF_STACK_PLATFORM" EgressArchiveBucket)" ]; then
    PLATFORM_ARCHIVE_OVR=(--parameter-overrides "EgressArchiveBucket=$ARCHIVE_BUCKET")
    [ -n "$ARCHIVE_BUCKET" ] || PLATFORM_CLEAR=1
  fi
fi
if [ -z "$WS_SUBNETS" ]; then
  cat >&2 <<EOF
NOTE: $NETWORK_STACK has no WorkspaceSubnets output (its 00-network template has no workspace
      subnets), so workspaces run in the private subnets. This script never deploys 00-network.
      To move them, follow guide/operate/aws-ecs/upgrade.md, "Upgrade from v0.34.x": 00-network with S3EndpointEnabled=false
      through a change set, this script again, every running workspace stopped and started, and
      only then S3EndpointEnabled=true. Do not deploy the new 00-network with its defaults:
      S3EndpointEnabled defaults to true, and the endpoint's policy then refuses (AccessDenied) the
      S3 requests of every workspace still in a private subnet.
EOF
fi
# Egress gateway switch order (#4399): the CP must hold the gateway's token before workspaces
# are routed through it, or the gateway agent gets 401 until this update's new CP task is up and
# its closed bootstrap mode cuts every workspace off. GatewayRouteEnabled=false is the first half.
GW_ROUTE=""
if [ -n "$EGRESS_SECRET" ]; then
  GW_ROUTE="$(af_stack_param "$NETWORK_STACK" GatewayRouteEnabled)"
  if [ "$GW_ROUTE" != false ] && [ "$(af_stack_param "$STACK" EgressTokenSecretArn)" != "$EGRESS_SECRET" ]; then
    cat >&2 <<EOF
WARNING: $NETWORK_STACK already routes workspaces through the egress gateway, but $STACK does not
         hold its token yet. Until the new Control Plane task is up (about 90 s) the gateway agent is
         refused (401) and every workspace is cut off, even in log-only. Next time deploy
         00-network with GatewayRouteEnabled=false first (guide/operate/aws-ecs/egress-gateway.md,
         "Turn it on"). Continuing: this update is what gives the CP the token.
EOF
  fi
fi
# The pin only applies to the copy above. Said here, before anything runs, so a pin that would
# otherwise do nothing is not mistaken for one that was checked.
if [ -n "$COMFY_DIGEST" ] && { [ "$COMFY_REPAIR" != 1 ] || [ "$COMFY_PULLED" != 1 ]; }; then
  echo "WARNING: --comfy-digest is ignored: this update copies no ComfyUI image (it only does" >&2
  echo "         so when it moves ImageComfyImageTag off an earlier default and the image role is on)." >&2
fi

# --- 1a-pre) ADR 0083 migration guard: EcrSdcppUri --------------------------
# EcrSdcpp/EcrSdcppUri (20-platform) and 60-engines' import of it were retired TOGETHER, and
# ADR 0083 decision 9 states the order: 60-engines drops the import FIRST, 20-platform drops
# the export SECOND — the opposite of this script's usual 20-platform-first order, which
# exists for a different reason entirely (a NEW repository must exist in 20-platform before
# 60-engines can reference it, pitfall 4 above). A deployment whose 60-engines is still on the
# OLD template is still importing EcrSdcppUri, so running 20-platform first here would try to
# delete an export CloudFormation refuses to let go while it is in use — the change set itself
# looks clean (a deletion is not a Replacement, so the check below would not catch it), and the
# failure only surfaces once `execute-change-set` runs, as a stack-update rollback rather than
# a named fix. Catch it before that, while nothing has been touched yet.
if [ -n "$ENGINES_STACK" ] && af_stack_exists "$AF_STACK_PLATFORM"; then
  sdcpp_export="${AF_STACK_PLATFORM}-EcrSdcppUri"
  sdcpp_importers="$("${AWS[@]}" cloudformation list-imports --export-name "$sdcpp_export" \
    --query 'Imports' --output text 2>/dev/null || true)"
  if [ -n "$sdcpp_importers" ] && [ "$sdcpp_importers" != "None" ]; then
    cat >&2 <<EOF
ERROR: $ENGINES_STACK still imports $sdcpp_export (ADR 0083 retired it from 20-platform).
       Update 60-engines to the current template FIRST, on its own — the reverse of this
       script's usual order — then re-run update.sh:
         aws cloudformation deploy --stack-name $ENGINES_STACK \\
           --template-file $HERE/cfn/60-engines.yaml --capabilities CAPABILITY_NAMED_IAM \\
           --profile $PROFILE --region $REGION
       Deploying 20-platform first would try to delete an export still in use and roll back.
EOF
    exit 1
  fi
fi

# --- 1a-0) the EC2 slot pool, when this deployment has one (ecs-ec2) ------------------
# Kept in step for the same reason as 50-tts: the slot user data carries security settings
# (ECS_AWSVPC_BLOCK_IMDS keeps workspace tasks off the slot's instance profile), and a pool
# left on an old template launches every future slot without them. It only adds a launch
# template version; the CP takes $Latest when it launches a slot, so running slots and
# their homes are untouched, and slots launched before it keep the old user data until
# they are replaced (guide/operate/aws-ecs/slot-maintenance.md). SlotAmiId resolves at this update, which is
# how slots get patched anyway.
#
# BEFORE 20-platform, the reverse of this script's usual order: this stack carries the CP's
# iam:PassRole for its slot role (CpSlotLaunchManagedPolicy), and the 20-platform template no
# longer grants any. Deployed second, any stop in between - a failed image check, a refused
# change set, this deploy rolling back - leaves a CP that cannot grow a slot (AccessDenied
# on PassRole) until somebody notices. Deployed first, a failure here leaves 20-platform
# untouched, and a failure after it leaves both grants in place. It needs nothing new from
# 20-platform: CpTaskRoleArn and the other imports are exports every 20-platform has.
if [ -n "$POOL_STACK" ]; then
  echo "==> cloudformation deploy $POOL_STACK (40-ec2-pool, parameters unchanged)"
  if [ "$DRY" = 1 ]; then
    echo "DRY: aws cloudformation deploy --stack-name $POOL_STACK --template-file $HERE/cfn/40-ec2-pool.yaml --capabilities CAPABILITY_NAMED_IAM --parameter-overrides DataStackName=$DATA_STACK"
  else
    # DataStackName is named because the template's default may not be this deployment's
    # data stack; every other parameter keeps its value.
    af_cfn_deploy "$POOL_STACK" "$HERE/cfn/40-ec2-pool.yaml" --no-fail-on-empty-changeset \
      --capabilities CAPABILITY_NAMED_IAM --parameter-overrides "DataStackName=$DATA_STACK"
  fi
fi

# --- 1a) 20-platform, through a change set that is shown first --------------
# It is deployed only on the round where the template or a parameter actually moved (an empty
# change set is exactly that fact), and never blindly: 20-platform owns the ECR repositories,
# the cluster and the task roles, so an unreviewed update here is the one that can take a
# deployment apart. A change set that REPLACES anything is handed back rather than executed —
# replacing a repository throws its images away, and replacing a role breaks every task that
# names it.
if ! af_stack_exists "$AF_STACK_PLATFORM"; then
  echo "==> no $AF_STACK_PLATFORM stack — skipping 20-platform (standup.sh is what creates it)"
elif [ "$DRY" = 1 ]; then
  echo "DRY: aws cloudformation deploy --stack-name $AF_STACK_PLATFORM --template-file $HERE/cfn/20-platform.yaml --no-execute-changeset${PLATFORM_ARCHIVE_OVR[*]:+ ${PLATFORM_ARCHIVE_OVR[*]}}"
  echo "     (then describe-change-set, printed here, and execute-change-set only when nothing is replaced)"
else
  echo "==> 20-platform: building a change set for $AF_STACK_PLATFORM"
  set +e
  cs_out="$(af_cfn_deploy "$AF_STACK_PLATFORM" "$HERE/cfn/20-platform.yaml" \
    --capabilities CAPABILITY_NAMED_IAM --no-execute-changeset --no-fail-on-empty-changeset \
    ${PLATFORM_ARCHIVE_OVR[@]+"${PLATFORM_ARCHIVE_OVR[@]}"} 2>&1)"
  cs_rc=$?
  set -e
  printf '%s\n' "$cs_out" | while IFS= read -r l; do echo "    $l"; done
  [ $cs_rc -eq 0 ] || exit $cs_rc
  if echo "$cs_out" | grep -qi "No changes to deploy"; then
    echo "    · nothing moved in 20-platform — not deployed"
  else
    # The CLI prints the review command; the ARN in it is the only handle to the change set it
    # just made. Not being able to read it stops the run: continuing would deploy 60-engines
    # against a repository that may not exist yet, which is the failure this section is for.
    cs_arn="$(printf '%s\n' "$cs_out" | sed -n 's/.*--change-set-name \([^ ]*\).*/\1/p' | tail -1)"
    if [ -z "$cs_arn" ]; then
      echo "ERROR: a change set was created for $AF_STACK_PLATFORM but its name could not be read" >&2
      echo "       from the output above. Review and execute it by hand (aws cloudformation" >&2
      echo "       list-change-sets --stack-name $AF_STACK_PLATFORM), then re-run this script." >&2
      exit 1
    fi
    cs_changes="$("${AWS[@]}" cloudformation describe-change-set --change-set-name "$cs_arn" \
      --query 'Changes[].ResourceChange.[Action,LogicalResourceId,Replacement]' --output text 2>/dev/null || true)"
    if [ -z "${cs_changes// /}" ]; then
      echo "ERROR: the change set $cs_arn could not be read — nothing was executed." >&2
      exit 1
    fi
    printf '%s\n' "$cs_changes" | while IFS=$'\t' read -r act lid repl; do
      echo "    · $act $lid (replacement: ${repl:-None})"
    done
    replaced="$(printf '%s\n' "$cs_changes" | awk '$NF == "True" { print $2 }' | tr '\n' ' ')"
    if [ -n "${replaced// /}" ]; then
      echo "ERROR: this 20-platform change set REPLACES: $replaced" >&2
      echo "       A release does not do that unreviewed — replacing an ECR repository throws its" >&2
      echo "       images away, and replacing a role breaks every task that names it. Nothing was" >&2
      echo "       executed; the change set is left for you to read:" >&2
      echo "         aws cloudformation describe-change-set --change-set-name $cs_arn --profile $PROFILE --region $REGION" >&2
      exit 1
    fi
    echo "==> executing the 20-platform change set"
    "${AWS[@]}" cloudformation execute-change-set --change-set-name "$cs_arn" >/dev/null
    "${AWS[@]}" cloudformation wait stack-update-complete --stack-name "$AF_STACK_PLATFORM"
    echo "    · $AF_STACK_PLATFORM updated"
  fi
fi
# The CP's grant on an archive bucket 10-data no longer has, not trusted to the empty value above.
if [ "$PLATFORM_CLEAR" = 1 ] && af_stack_exists "$AF_STACK_PLATFORM"; then
  af_cfn_clear_params "$AF_STACK_PLATFORM" CAPABILITY_NAMED_IAM EgressArchiveBucket
fi

# --- 1b) push (optional) ----------------------------------------------------
# After 20-platform on purpose: it owns the ECR repositories, and release-ecr.sh refuses to
# create one out of band (an out-of-band create breaks the later CFN deploy with AlreadyExists).
if [ "$PUSH" = 1 ]; then
  args=(--profile "$PROFILE" --region "$REGION" --stack "$STACK")
  [ -n "$IMAGES_TAR" ] && args+=(--images-tar "$IMAGES_TAR")
  [ -n "$LOCAL_REGISTRY" ] && args+=(--registry "$LOCAL_REGISTRY")
  echo "==> release-ecr.sh (VERSION=$VERSION)"
  run env VERSION="$VERSION" "$HERE/release-ecr.sh" "${args[@]}"
fi

# --- 1c) is the tag really in ECR (pitfall 1) -------------------------------
missing=""
for repo in af-control-plane af-workspace; do
  if ! "${AWS[@]}" ecr describe-images --repository-name "$repo" \
        --image-ids "imageTag=$VERSION" >/dev/null 2>&1; then
    missing="$missing $repo:$VERSION"
  fi
done
if [ -n "$missing" ]; then
  echo "ERROR: not in ECR:$missing" >&2
  echo "       push first (--push, or VERSION=$VERSION $HERE/release-ecr.sh --profile $PROFILE --region $REGION)." >&2
  echo "       Deploying a tag that is not there succeeds, and the CP task then fails to pull." >&2
  exit 1
fi
echo "==> ECR has af-control-plane:$VERSION and af-workspace:$VERSION"

# --- 1d) does the CP image's architecture match CpArch (sibling of pitfall 1) -----
# Pitfall 1 is "the tag is missing". This one is "the tag is there but that architecture is
# not", and the symptom is worse: not even a CannotPullContainerError — ECS simply cannot
# place the task and spins at desired=1 / running=0 (docs/log/72). CpArch=arm64 is only
# possible for a build where publish-dist ran with control_plane_arm64, which is off by
# default.
# Fail only when it can be proven. Passing when it could not be checked is deliberate: this is
# an update preflight, not a publishing gate. AF_CP_ARCH_CHECK=0 disables it entirely.
if [ "${AF_CP_ARCH_CHECK:-1}" = 1 ]; then
  # An older stack without the parameter at all is x86_64 (the default Fargate applies when it
  # is omitted).
  cp_arch="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$STACK" \
    --query "Stacks[0].Parameters[?ParameterKey=='CpArch'].ParameterValue" \
    --output text 2>/dev/null || true)"
  case "$cp_arch" in ""|None) cp_arch=x86_64 ;; esac
  want=amd64; [ "$cp_arch" = arm64 ] && want=arm64   # CFN's vocabulary -> OCI's
  manifest="$("${AWS[@]}" ecr batch-get-image --repository-name af-control-plane \
    --image-ids "imageTag=$VERSION" \
    --accepted-media-types \
      "application/vnd.docker.distribution.manifest.v2+json" \
      "application/vnd.oci.image.manifest.v1+json" \
      "application/vnd.docker.distribution.manifest.list.v2+json" \
      "application/vnd.oci.image.index.v1+json" \
    --query 'images[0].imageManifest' --output text 2>/dev/null || true)"
  case "$manifest" in
    *'"manifests"'*)   # A manifest list: the architectures inside are readable, so this is
                       # something we can assert.
      # Parsed this way to avoid needing jq (an operator does not necessarily have it). Only
      # the platform side's "architecture" appears, so splitting on commas is enough.
      archs="$(printf '%s' "$manifest" | tr ',' '\n' \
        | sed -n 's/.*"architecture"[[:space:]]*:[[:space:]]*"\([a-z0-9_]*\)".*/\1/p' \
        | sort -u | tr '\n' ' ')"
      echo "==> af-control-plane:$VERSION is an index of: ${archs:-<none read>}"
      case " $archs " in
        *" $want "*) ;;
        *)
          echo "ERROR: CpArch=$cp_arch needs a '$want' entry, and af-control-plane:$VERSION has: ${archs:-<none>}" >&2
          echo "       Deploying this puts the service in desired=1 / running=0 with no pull error to read." >&2
          echo "       Publish with control_plane_arm64, or set CpArch back (docs/log/72)." >&2
          exit 1 ;;
      esac
      ;;
    *)                 # A single manifest: one architecture only, and its contents cannot be
                       # read here.
      if [ "$want" = arm64 ]; then
        echo "ERROR: CpArch=arm64 but af-control-plane:$VERSION is a SINGLE manifest — it can only" >&2
        echo "       serve one architecture, and this pipeline's single-arch builds are the build" >&2
        echo "       host's (amd64). Re-publish with control_plane_arm64 (docs/log/72)." >&2
        echo "       Check by hand: crane manifest <ecr>/af-control-plane:$VERSION" >&2
        echo "       Override with AF_CP_ARCH_CHECK=0 if you know better." >&2
        exit 1
      fi
      ;;
  esac
fi

# Which service in which cluster is the CP. Resolved from the resource the stack actually owns
# (the AWS::ECS::Service physical id = arn:…:service/<cluster>/<name>). Transcribing the naming
# convention (`af-${AWS::StackName}-cp`) instead breaks silently the moment the stack is
# renamed — the force and the wait would then hit a different service and "succeed" — so the
# convention is only the last-resort fallback.
CP_ARN="$("${AWS[@]}" cloudformation describe-stack-resource --stack-name "$STACK" \
  --logical-resource-id Service --query 'StackResourceDetail.PhysicalResourceId' \
  --output text 2>/dev/null || true)"
CLUSTER=""; CP_SERVICE=""
case "$CP_ARN" in
  *:service/*/*)                       # arn:aws:ecs:<r>:<a>:service/<cluster>/<name>
    CP_SERVICE="${CP_ARN##*/}"
    rest="${CP_ARN%/*}"
    CLUSTER="${rest##*/}"
    ;;
esac
if [ -z "$CLUSTER" ]; then             # fallback: 20-platform's export + the naming convention
  PLATFORM_STACK="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$STACK" \
    --query "Stacks[0].Parameters[?ParameterKey=='PlatformStackName'].ParameterValue" --output text)"
  CLUSTER="$("${AWS[@]}" cloudformation list-exports \
    --query "Exports[?Name=='${PLATFORM_STACK}-ClusterName'].Value" --output text)"
  CP_SERVICE="af-${STACK}-cp"
fi
if [ -z "$CLUSTER" ] || [ "$CLUSTER" = "None" ] || [ -z "$CP_SERVICE" ]; then
  echo "ERROR: could not resolve the ECS cluster / CP service of stack $STACK" >&2
  exit 1
fi
echo "==> stack=$STACK cluster=$CLUSTER cp-service=$CP_SERVICE"

# --- side stacks: a failed 50-tts / 60-engines must not strand the release (#3555) --------
# 50-tts and 60-engines are optional engines that nothing on the release path imports:
# 30-ingress takes only 00-network, 10-data and 20-platform exports (the engines' URLs reach it
# as plain parameter strings), so the CP can roll forward without them. Stopping at the first
# failure instead left the CP on the old release for a problem in a side stack. A failure is
# recorded, the update goes on to 30-ingress, and the run ends non-zero with the stack named.
# Anything BEFORE the side stacks (image checks, 20-platform, the pool) still stops the run:
# those are what the CP itself depends on.
SIDE_FAILED=()
side_deploy() { # side_deploy <stack> <label> <template> [deploy args...]
  local stack="$1" label="$2" rc=0
  shift 2
  af_cfn_deploy "$stack" "$@" || rc=$?
  if [ "$rc" != 0 ]; then
    SIDE_FAILED+=("$stack ($label, exit $rc)")
    echo "WARNING: cloudformation deploy of $stack ($label) failed (exit $rc); CloudFormation" >&2
    echo "         normally rolls such an update back. Carrying on with $STACK so the CP still gets the release;" >&2
    echo "         this run will end non-zero." >&2
  fi
}

# --- 1e) the speech engine stack, when this deployment has one (ADR 0070) -------------
# Kept in step with the repo the same way 30-ingress is: a release ships template fixes,
# and a 50-tts left behind would drift silently (nothing reads its version).
#
# Safe to run against a live engine. The template omits DesiredCount, so CloudFormation
# leaves the count out of the update call — a running engine is not stopped by a stack
# update, only by a change to the task definition, which replaces the task as it should.
# Its image is pinned upstream and has nothing to do with VERSION, so no tag is overridden.
if [ -n "$TTS_STACK" ]; then
  echo "==> cloudformation deploy $TTS_STACK (50-tts, parameters unchanged)"
  if [ "$DRY" = 1 ]; then
    echo "DRY: aws cloudformation deploy --stack-name $TTS_STACK --template-file $HERE/cfn/50-tts.yaml"
  else
    side_deploy "$TTS_STACK" 50-tts "$HERE/cfn/50-tts.yaml" --no-fail-on-empty-changeset
  fi
fi

# --- 1f) the inference-engine stack, when this deployment has one (ADR 0071) ----------
# Same reasoning and the same safety: DesiredCount is absent from the template, so a stack
# update never stops an engine somebody is mid-answer with. The llama.cpp image is pinned
# upstream and unrelated to VERSION, so no tag is overridden here either.
if [ -n "$ENGINES_STACK" ]; then
  # The image BEFORE the stack — step 2 of the order at step 1. The repository was created or
  # updated there; this is the only place on the release route that fills it, because
  # engine-tools-image.yml bakes to GHCR and `standup.sh` (which copies it in) is not part of
  # a release.
  echo "==> engine tools image for $ENGINES_STACK: af-engine-tools:$ET_TAG"
  if [ -z "$ET_TAG" ]; then
    echo "ERROR: could not work out which engine tools tag $ENGINES_STACK wants (neither the live" >&2
    echo "       stack nor cfn/60-engines.yaml's Default for EngineToolsImageTag could be read)." >&2
    exit 1
  fi
  et_rc=0
  af_engine_tools_ensure "$ECR_HOST" "$ET_TAG" || et_rc=$?
  case "$et_rc" in
    0) ;;
    1)
      echo "ERROR: engine-tools:$ET_TAG is in neither ECR nor GHCR — run engine-tools-image.yml with tag=$ET_TAG first." >&2
      echo "       (On a standard release GHCR has it: the workflow is dispatched when" >&2
      echo "       deploy/aws/ecs/engine-tools/ changes. Nothing here can bake an image.)" >&2
      echo "       Deploying $ENGINES_STACK now would leave both roles' fetch containers in" >&2
      echo "       CannotPullContainerError while the service reports a steady state." >&2
      exit 1 ;;
    *)
      echo "ERROR: af-engine-tools:$ET_TAG is not in ECR and there is no crane to carry it over." >&2
      echo "       Install crane, or copy it by hand and re-run:" >&2
      echo "         crane copy $AF_GHCR_DEFAULT/engine-tools:$ET_TAG $ECR_HOST/af-engine-tools:$ET_TAG" >&2
      exit 1 ;;
  esac

  # The stale ComfyUI tag's image, before the stack for the same reason as the one above. Where
  # it cannot be carried over, the stack keeps the tag it has: that image is already in ECR and
  # still runs, while naming the new tag would leave the image role unable to pull.
  if [ "$COMFY_REPAIR" = 1 ] && [ "$COMFY_PULLED" = 1 ]; then
    echo "==> ComfyUI image for $ENGINES_STACK: af-comfyui:$COMFY_TAG"
    comfy_rc=0
    af_comfy_ensure "$ECR_HOST" "$COMFY_TAG" "$COMFY_DIGEST" || comfy_rc=$?
    if [ "$comfy_rc" != 0 ]; then
      comfy_src="$AF_GHCR_DEFAULT/comfyui:$COMFY_TAG"
      [ -n "$COMFY_DIGEST" ] && comfy_src="$AF_GHCR_DEFAULT/comfyui@$COMFY_DIGEST"
      # A pin that fails is handled like a missing image: the stack is not pointed at bytes
      # nobody vouched for, and the old tag, already in ECR, still runs.
      case "$comfy_rc" in
        1)
          if [ -n "$COMFY_DIGEST" ]; then
            # A re-bake would not bring these bytes back; the pin itself is what to check.
            echo "WARNING: $comfy_src is not in GHCR — check the --comfy-digest value." >&2
          else
            echo "WARNING: comfyui:$COMFY_TAG is in neither ECR nor GHCR — run comfyui-image.yml with tag=$COMFY_TAG." >&2
          fi ;;
        2) echo "WARNING: af-comfyui:$COMFY_TAG is not in ECR and there is no crane to carry it over." >&2 ;;
        4) echo "WARNING: af-comfyui:$COMFY_TAG in ECR could not be verified against --comfy-digest (above)." >&2 ;;
        *) echo "WARNING: copying $comfy_src into ECR failed." >&2 ;;
      esac
      echo "         $ENGINES_STACK keeps ImageComfyImageTag=$comfy_live. Once the image is there:" >&2
      echo "           crane copy $comfy_src $ECR_HOST/af-comfyui:$COMFY_TAG" >&2
      echo "         and re-run update.sh." >&2
      COMFY_REPAIR=0
    fi
  fi

  echo "==> cloudformation deploy $ENGINES_STACK (60-engines, parameters unchanged)"
  # 🔴 ONE parameter cannot be left unchanged, and this is the only path that can repair it.
  # ADR 0072 phase P6 retired `<Role>ModelS3Key`, which until then ALSO decided whether the
  # role's SERVICE existed. Passing no parameters means `<Role>Enabled` keeps its previous
  # value, and for a deployment that switched a role on by naming a key that value is `""` —
  # so this update DELETES the engine service. Not by failing: as an ordinary, successful
  # stack update, with a GPU engine and a 527-586-second cold start behind it. Measured
  # 2026-09-11: the production deployment has BOTH roles in exactly that state.
  #
  # Read off the LIVE stack because this script deliberately works without a local capture
  # (see the note at the top). standup.sh does the same translation from `params/60-engines`.
  # A deployment that has already been through P6 has no `<Role>ModelS3Key` to read, so
  # nothing is passed and the deploy is byte for byte what it was.
  eng_params=()
  for eng_role in Llm Image; do
    if [ -z "$(af_stack_param "$ENGINES_STACK" "${eng_role}Enabled")" ] &&
       [ -n "$(af_stack_param "$ENGINES_STACK" "${eng_role}ModelS3Key")" ]; then
      echo "    · ${eng_role}Enabled=true (it was implied by ${eng_role}ModelS3Key, retired in ADR 0072 P6)"
      eng_params+=("${eng_role}Enabled=true")
    fi
  done
  # 🔴 A second one-off repair, for the opposite reason: ADR 0077 RE-MEANT a parameter rather
  # than retiring it. `<Role>OfferBudgetSec` used to bound "how long this offer may wait for a
  # box before the next is tried"; the purchase answers in the call now, so it bounds "how long
  # the box that WAS bought may take to register with ECS". Every deployment that predates
  # 0.20.0 carries the old meaning's default of 180, `deploy` keeps an unnamed parameter at its
  # previous value for ever, and a registration ceiling of 180 reads as "the engine did not
  # start" rather than as a setting. standup.sh drops the same value from the CAPTURE; this is
  # the same repair on the route an existing deployment actually takes. Only the OLD DEFAULT is
  # touched - any other value is somebody's choice - and the new value is read from the
  # template so the two cannot drift.
  for eng_role in Llm Image; do
    [ "$(af_stack_param "$ENGINES_STACK" "${eng_role}OfferBudgetSec")" = "180" ] || continue
    eng_budget="$(af_cfn_param_default "$HERE/cfn/60-engines.yaml" "${eng_role}OfferBudgetSec")"
    case "$eng_budget" in ""|180) continue ;; esac
    echo "    · ${eng_role}OfferBudgetSec=$eng_budget (ADR 0077 re-meant it; 180 was the OLD meaning's default)"
    eng_params+=("${eng_role}OfferBudgetSec=$eng_budget")
  done
  # 🔴 ADR 0083 retired the stable-diffusion.cpp engine, and `ImageEngine` / `ImageImageTag` /
  # `ImageExtraArgs` went with it. Nothing is repaired here and nothing may be passed: a
  # parameter the template no longer declares is one `deploy` refuses when it is NAMED, while a
  # live stack that still carries its own value simply loses it at the next update — the same
  # way the six retired seed parameters above are lost. Which is why the override this used to
  # add (`ImageEngine=comfy`, for a stack still on `sdcpp`) had to go with the parameter: it
  # would now fail every update with "Parameters: [ImageEngine] do not exist in the template".
  # The tag repaired above has to be NAMED, or `deploy` keeps the live value and the stack
  # points at an image this update just carried into ECR for nothing.
  if [ "$ET_REPAIR" = 1 ]; then
    echo "    · EngineToolsImageTag=$ET_TAG (the old default speaks contract 1; every ingest was exiting 78)"
    eng_params+=("EngineToolsImageTag=$ET_TAG")
  fi
  if [ "$COMFY_REPAIR" = 1 ]; then
    echo "    · ImageComfyImageTag=$COMFY_TAG ($comfy_live was an earlier template default, not a choice)"
    eng_params+=("ImageComfyImageTag=$COMFY_TAG")
  fi
  eng_deploy=(--capabilities CAPABILITY_NAMED_IAM --no-fail-on-empty-changeset)
  eng_shown=""
  if [ "${#eng_params[@]}" -gt 0 ]; then
    eng_deploy+=(--parameter-overrides "${eng_params[@]}")
    eng_shown=" --parameter-overrides ${eng_params[*]}"
  fi
  if [ "$DRY" = 1 ]; then
    echo "DRY: aws cloudformation deploy --stack-name $ENGINES_STACK --template-file $HERE/cfn/60-engines.yaml$eng_shown"
  else
    side_deploy "$ENGINES_STACK" 60-engines "$HERE/cfn/60-engines.yaml" "${eng_deploy[@]}"
  fi
fi

# --- 2) CFN deploy: override ImageTag only (everything else keeps its previous value) -------
# `cloudformation deploy` keeps parameters it was not given at UsePreviousValue, so never add
# another parameter here — adding one overwrites that "previous value". EfsBackup is the one
# exception: it is a fact read from the data stack just above, so overwriting is its job.
echo "==> cloudformation deploy $STACK (ImageTag=$VERSION)"
deploy_out=""
if [ "$DRY" = 1 ]; then
  echo "DRY: aws cloudformation deploy --stack-name $STACK --template-file $TEMPLATE --capabilities CAPABILITY_NAMED_IAM --parameter-overrides ImageTag=$VERSION${EFS_BACKUP_MARKER:+ EfsBackup=$EFS_BACKUP_MARKER}${WS_OVR[*]:+ ${WS_OVR[*]}}${EGRESS_OVR[*]:+ ${EGRESS_OVR[*]}}${ARCHIVE_OVR[*]:+ ${ARCHIVE_OVR[*]}}${CATALOG_OVR[*]:+ ${CATALOG_OVR[*]}}"
else
  set +e
  # Always go through af_cfn_deploy (env.sh): it switches to S3 once a template passes 51,200
  # bytes. 30-ingress crossed that line once and every release deployment stopped dead.
  # CAPABILITY_NAMED_IAM: the stack holds a named IAM policy (CpHomeOpsManagedPolicy), and
  # without it CreateChangeSet fails with InsufficientCapabilitiesException (#1576).
  deploy_out="$(af_cfn_deploy "$STACK" "$TEMPLATE" \
    --capabilities CAPABILITY_NAMED_IAM \
    --parameter-overrides "ImageTag=$VERSION" ${EFS_BACKUP_MARKER:+"EfsBackup=$EFS_BACKUP_MARKER"} \
      ${WS_OVR[@]+"${WS_OVR[@]}"} ${EGRESS_OVR[@]+"${EGRESS_OVR[@]}"} \
      ${ARCHIVE_OVR[@]+"${ARCHIVE_OVR[@]}"} ${CATALOG_OVR[@]+"${CATALOG_OVR[@]}"} \
    --no-fail-on-empty-changeset 2>&1)"
  rc=$?
  set -e
  echo "$deploy_out"
  if [ $rc -ne 0 ]; then
    # A double failure: keep the side stack's earlier failure from being lost behind this one.
    [ "${#SIDE_FAILED[@]}" -eq 0 ] || echo "NOTE: side stack(s) also failed earlier: ${SIDE_FAILED[*]}" >&2
    exit $rc
  fi
fi
# The values that went empty above (a network or data stack that no longer has them).
if [ ${#CLEAR_INGRESS[@]} -gt 0 ]; then
  af_cfn_clear_params "$STACK" CAPABILITY_NAMED_IAM "${CLEAR_INGRESS[@]}"
fi

# --- 3) what a mutable tag's "no changes" would drop (pitfall 2) -------------
# An update re-pushed to the same tag has zero template diff, so CFN does nothing and succeeds.
# Detect that here and fall back to an ECS force-new-deployment (which re-pulls the new image).
if [ "$FORCE" = 1 ] || echo "$deploy_out" | grep -qi "No changes to deploy"; then
  echo "==> forcing a new CP deployment (mutable tag / --force): $CP_SERVICE"
  run "${AWS[@]}" ecs update-service --cluster "$CLUSTER" --service "$CP_SERVICE" \
    --force-new-deployment >/dev/null
fi

# --- 4) wait until the CP has been replaced ---------------------------------
if [ "$DRY" != 1 ]; then
  echo "==> waiting for $CP_SERVICE to stabilise (blue/green behind the ALB)"
  "${AWS[@]}" ecs wait services-stable --cluster "$CLUSTER" --services "$CP_SERVICE"
  echo "==> CP is running the new task definition"
fi

# --- 5) list the running workspaces (pitfall 3) ------------------------------
# Nothing is stopped here; this only reports who is running now.
# Leave list-services' paging to the CLI (--max-items truncates silently and then reads as
# "everyone was seen"). describe-services takes 10 at a time, so batch them. A failed read
# leaves the list short, so it is remembered (ws_enum_failed) and said with the subnet check.
ws_enum_failed=0
arns="$("${AWS[@]}" ecs list-services --cluster "$CLUSTER" --query 'serviceArns' --output text 2>/dev/null)" \
  || { arns=""; ws_enum_failed=1; }
names=""
for arn in $arns; do
  name="${arn##*/}"
  case "$name" in af-ws-*) names="$names $name" ;; esac
done
running=""
# shellcheck disable=SC2086  # word splitting is the batching
set -- $names
while [ $# -gt 0 ]; do
  batch=""
  i=0
  while [ $# -gt 0 ] && [ $i -lt 10 ]; do batch="$batch $1"; shift; i=$((i + 1)); done
  # describe-services answers 200 with failures[] (or fewer services) for some it cannot
  # describe; a batch that does not come back whole is an incomplete list, not fewer workspaces.
  # shellcheck disable=SC2086
  r="$("${AWS[@]}" ecs describe-services --cluster "$CLUSTER" --services $batch \
    --query "[length(failures), length(services), join(' ', services[?desiredCount>\`0\`].serviceName)]" \
    --output text 2>/dev/null)" || { r=""; ws_enum_failed=1; }
  IFS=$'\t' read -r nf ns got <<<"$r" || true
  if [ -n "$r" ] && { [ "$nf" != 0 ] || [ "$ns" != "$i" ]; }; then ws_enum_failed=1; fi
  running="$running ${got:-}"
done

# --- 5b) running workspaces still in a private subnet (#2763) ----------------
# A task keeps its ENI until it is stopped, so after the network grows workspace subnets the
# ones that were running stay where they were. With S3EndpointEnabled=true the endpoint policy
# refuses their own S3 requests (AccessDenied, no NAT fallback); before it, they block the switch.
ws_private=""; ws_unknown=""
if [ -n "$WS_SUBNETS" ]; then
  for n in $running; do
    t="$("${AWS[@]}" ecs list-tasks --cluster "$CLUSTER" --service-name "$n" --desired-status RUNNING \
      --query 'taskArns' --output text 2>/dev/null)" || { ws_unknown="$ws_unknown $n"; continue; }
    case "$t" in ""|None) continue ;; esac
    # One task at a time: describe-tasks answers 200 with a failures[] entry for a task it cannot
    # describe, and a task without an ENI subnet is no answer either. Both are "unknown", never
    # "moved".
    state=""
    for ta in $t; do
      r="$("${AWS[@]}" ecs describe-tasks --cluster "$CLUSTER" --tasks "$ta" \
        --query "[length(failures), length(tasks), (tasks[0].attachments[].details[?name=='subnetId'].value)[] | [0]]" \
        --output text 2>/dev/null)" || { state=unknown; break; }
      read -r nf nt s <<<"$r"
      if [ "$nf" != 0 ] || [ "$nt" != 1 ] || [ -z "$s" ] || [ "$s" = None ]; then state=unknown; break; fi
      case ",$WS_SUBNETS," in *",$s,"*) ;; *) state=private ;; esac
    done
    case "$state" in
      unknown) ws_unknown="$ws_unknown $n" ;;
      private) ws_private="$ws_private $n" ;;
    esac
  done
fi

# --- 6) the ecs-ec2 golden snapshot (the other thing an update quietly makes stale) ---------
# It seeds a new user's home. When the image moves, the af-image mismatch makes the CP fall to
# "do not use the golden, create an empty home" (ADR 0045 decision 9). Nothing breaks, but a
# new user's first start gets visibly slower and the only place it shows is the CP log — hence
# reporting it on every update.
#
# The re-bake is the CP's job by default (decision 9-1). It is still reported here because
# there are two conditions under which the automatic bake never starts:
# AF_ECS_EC2_GOLDEN_AUTOBAKE=0, and fewer than 2 free slots in the pool. Both simply do nothing,
# silently — so the message below says that, together with the fact that it always looks stale
# right after an update (it catches up within minutes).
WS_IMAGE="$ECR_HOST/af-workspace:$VERSION"
golden_stale="$("${AWS[@]}" ec2 describe-snapshots --owner-ids self \
  --filters "Name=tag:af-role,Values=golden" \
  --query "Snapshots[?Tags[?Key=='af-image'&&Value!='$WS_IMAGE']].[SnapshotId,Tags[?Key=='af-image']|[0].Value]" \
  --output text 2>/dev/null || true)"

URL="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$STACK" \
  --query "Stacks[0].Outputs[?OutputKey=='Url'].OutputValue" --output text 2>/dev/null || true)"
cat <<EOF

==> done: $STACK is on ImageTag=$VERSION${URL:+  ($URL)}

The Console (in each user's browser) shows "a new version is available" within a few minutes,
and a reload is all it takes (sessions are not interrupted).

Workspaces are NOT replaced automatically. The adapter rebuilds the task definition on every
Start, so anything running now picks this release up only when it is stopped and started again
(on a re-run of the same tag that is a forced redeploy, not a new image). Where the image did
change, the affected users get the "restart required" badge on the WS bar in their Console
(they press it themselves — stopping kills their sessions).

Note: if nobody gets the badge, 20-platform is out of date. Without ecr:BatchGetImage on
   CpTaskRole the drift check falls to "unknown" and the badge just disappears, with no error.
   Step 1a above deploys it, so this only remains when that step was skipped or handed back.
EOF
if [ -n "${running// /}" ]; then
  echo "Workspaces running now (they pick up this release on their next Start):"
  for n in $running; do echo "  - $n"; done
else
  echo "No workspaces are running (the next Start picks up the new image)."
fi

if [ -n "$WS_SUBNETS" ] && [ "$ws_enum_failed" = 1 ]; then
  echo
  echo "WARNING: the workspace services of $CLUSTER could not all be listed, so the check below for"
  echo "         workspaces still in a private subnet is incomplete. Do not take it as \"none left\";"
  echo "         re-run (--dry-run is enough) before 00-network gets S3EndpointEnabled=true."
fi
if [ -n "$WS_SUBNETS" ] && [ "$ws_enum_failed" = 0 ] && [ -z "${ws_private// /}" ] && [ -z "${ws_unknown// /}" ]; then
  echo
  echo "Still in a private subnet, not in WorkspaceSubnets ($WS_SUBNETS): none."
fi
if [ -n "${ws_private// /}" ] || [ -n "${ws_unknown// /}" ]; then
  echo
  if [ "$(af_stack_param "$NETWORK_STACK" S3EndpointEnabled)" = false ]; then
    echo "WARNING: still in a private subnet, not in WorkspaceSubnets ($WS_SUBNETS). Stop and start each"
    echo "         before 00-network gets S3EndpointEnabled=true (README \"Upgrading from v0.34.x\"):"
  else
    echo "WARNING: still in a private subnet, not in WorkspaceSubnets ($WS_SUBNETS), while $NETWORK_STACK"
    echo "         has the S3 endpoint on: their own S3 requests are refused (AccessDenied) until each"
    echo "         is stopped and started (README \"Upgrading from v0.34.x\"; rollback: S3EndpointEnabled=false):"
  fi
  for n in $ws_private; do echo "  - $n"; done
  for n in $ws_unknown; do echo "  - $n (its task could not be read; check its ENI by hand)"; done
fi

if [ "$GW_ROUTE" = false ]; then
  echo
  echo "NEXT: the Control Plane has the egress token, but $NETWORK_STACK still routes workspaces through the NAT"
  echo "      (GatewayRouteEnabled=false). When the gateway has applied its first policy, deploy 00-network"
  echo "      with GatewayRouteEnabled=true to move them (guide/operate/aws-ecs/egress-gateway.md, \"Turn it on\")."
fi

case "${AF_EFS_BACKUP_VERDICT:-}" in
  ok|skip|"") ;;
  *) echo
     echo "REMINDER: ${DATA_STACK:-the data stack} still has no confirmed daily EFS backup (see the warning at the top;"
     echo "          guide/operate/aws-ecs/backup.md, \"Turn backups on for a running deployment\")." ;;
esac

if [ -n "${golden_stale// /}" ]; then
  cat <<EOF

ecs-ec2: the golden snapshot is stale (it seeds a new user's home). The CP does not use a
   golden that does not match and creates an empty home instead, so nothing breaks, but a new
   user's FIRST START gets slower and the only place it shows is the CP log (ADR 0045
   decision 9):
$(printf '%s\n' "$golden_stale" | while IFS= read -r l; do echo "     $l"; done)
   The image it should carry now: $WS_IMAGE

   Normally the CP re-bakes it by itself within a few minutes (decision 9-1). It does not start
   when AF_ECS_EC2_GOLDEN_AUTOBAKE=0, or when the pool has fewer than 2 free slots (in both
   cases the CP log gives the reason). To bake it by hand, use bake-golden.sh.
EOF
fi

# --- side stacks that failed (see side_deploy) -----------------------------------------------
if [ "${#SIDE_FAILED[@]}" -gt 0 ]; then
  echo
  echo "FAILED: $STACK itself is updated, but these side stacks did not deploy:"
  for f in "${SIDE_FAILED[@]}"; do echo "  - $f"; done
  echo "        Read the stack events of each (aws cloudformation describe-stack-events), fix the cause,"
  echo "        then re-run update.sh."
  exit 1
fi
