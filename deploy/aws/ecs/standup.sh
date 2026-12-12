#!/usr/bin/env bash
# Agent Fleet — stand a deployment up / rebuild it (the executable form of the order in
# guide/operate/aws-ecs/overview.md, "Deploy order").
#
#   deploy/aws/ecs/standup.sh --profile <p> --region <r>          # plan and preflight (default)
#   deploy/aws/ecs/standup.sh --profile <p> --region <r> --yes    # execute
#
# Builds from the environment `capture-env.sh` wrote (the stack names and the full set of
# parameters passed to each stack), in the order
# `00 -> 10 -> 20 -> (images into ECR) -> 40 -> 50 -> 30`. The reverse of teardown.sh.
# 40 (the EC2 slot pool) and 50 (the speech engine) are both optional, and 50 comes before
# 30 because 30 is handed its outputs.
#
# ## What it will not come up without
#
#  1. Order and capabilities. Each stack imports the previous one's exports, so the order
#     is fixed. `10-data` declares `Transform: AWS::LanguageExtensions` and so needs
#     CAPABILITY_AUTO_EXPAND, plus CAPABILITY_IAM for the EFS backup role it creates under
#     Persistence=retain; `20-platform`, `40-ec2-pool`, `60-engines` and `30-ingress`
#     create named IAM roles or policies and so need CAPABILITY_NAMED_IAM (without them
#     the call is refused immediately).
#  2. ECR starts empty. The ECR repositories are 20-platform resources with
#     `EmptyOnDelete: true`, so a teardown took the images with them. Put them back with
#     `crane copy` after 20 and before 30 (`docker pull`+`push` flattens the index down to
#     a single architecture).
#  3. Two of the captured parameters cannot be reused as they are. `Ec2SlotLaunchTemplate`
#     and `Ec2SlotAmiArm64` are physical IDs the pool layer created, and a rebuild gives
#     them different values; override them with the new 40 outputs. Miss this and CFN
#     succeeds, the CP starts, and only the slots never come up again — they point at a
#     launch template that no longer exists.
#  4. The secrets are not in the stacks. The SSM SecureStrings (cookie-secret, master-key,
#     the IdP client secret) are not CFN parameters, so they are not in the environment
#     file either. Check only that they exist, and stop before building if they do not:
#     30 coming up while the CP cannot offer a login is the hardest breakage to read.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=deploy/aws/ecs/env.sh
. "$HERE/env.sh"
# shellcheck source=deploy/aws/ecs/efs-backup-check.sh
. "$HERE/efs-backup-check.sh"

usage() {
  cat >&2 <<'EOF'
usage: standup.sh --profile <p> --region <r> [--yes] [--image-tag <tag>] [--cp-arch <a>]
                  [--from <prefix>] [--params-dir <dir>] [--dry-run]
  --profile    aws cli profile (this is how a deployment is addressed)
  --region     region to build it in
  --stack      ingress stack name (default af-ecs-ingress)
  --yes        actually deploy (without it: preflight + plan only)
  --image-tag  image tag to run (default: the captured AF_IMAGE_TAG; a first build has none,
               so it is required there)
  --params-dir read env and params/<stack> from this directory instead of the captured state:
               a first build, from a filled-in copy of deploy/aws/ecs/example/. Nothing is
               written there. Run capture-env.sh once the deployment is up
  --cp-arch    x86_64 | arm64 — which architecture the Control Plane's own task runs on
               (default: the captured CpArch). ⚠️ arm64 needs a CP image that is a
               two-architecture index at this tag; the check below refuses the pair
  --from       registry to copy the images from (default ghcr.io/k-k1/agent-fleet)
  --tts-from   registry to copy the VOICEVOX engine image from
               (default docker.io/voicevox/voicevox_engine; only used when 50-tts is deployed)
  --llm-from   registry to copy the llama.cpp server image from
               (default ghcr.io/ggml-org/llama.cpp; only used when 60-engines is deployed)
  --llm-digest pin the llama.cpp copy to this upstream digest (sha256:<64 hex>) instead of
               whatever --llm-from:LlmImageTag resolves to right now. Optional; leave unset
               and the copy is byte-for-byte what it always was — see PARAMETERS-60-engines.md
               "LlmImageTag" for why this exists and how to choose one.
  --comfy-digest pin the ComfyUI copy to this digest of --from/comfyui (sha256:<64 hex>)
               instead of whatever ImageComfyImageTag resolves to right now. Optional, same
               contract as --llm-digest; only used when the image role is on
  --dry-run    print every write instead of making it
EOF
}

PROFILE=""; REGION=""; STACK="af-ecs-ingress"; AF_YES=0; AF_DRY=0; TAG=""; CP_ARCH_ARG=""
PARAMS_DIR=""
FROM="ghcr.io/k-k1/agent-fleet"
TTS_ENGINE_FROM="docker.io/voicevox/voicevox_engine"
LLM_ENGINE_FROM="ghcr.io/ggml-org/llama.cpp"
LLM_ENGINE_DIGEST=""
COMFY_DIGEST=""
while [ $# -gt 0 ]; do
  case "$1" in
    --profile)   PROFILE="${2:?--profile needs a value}"; shift ;;
    --region)    REGION="${2:?--region needs a value}"; shift ;;
    --stack)     STACK="${2:?--stack needs a value}"; shift ;;
    --yes)       AF_YES=1 ;;
    --image-tag) TAG="${2:?--image-tag needs a value}"; shift ;;
    --params-dir) PARAMS_DIR="${2:?--params-dir needs a directory}"; shift ;;
    --cp-arch)   CP_ARCH_ARG="${2:?--cp-arch needs x86_64|arm64}"; shift ;;
    --from)      FROM="${2:?--from needs a value}"; shift ;;
    --tts-from)  TTS_ENGINE_FROM="${2:?--tts-from needs a value}"; shift ;;
    --llm-from)  LLM_ENGINE_FROM="${2:?--llm-from needs a value}"; shift ;;
    --llm-digest) LLM_ENGINE_DIGEST="${2:?--llm-digest needs a sha256:<64 hex> value}"; shift ;;
    --comfy-digest) COMFY_DIGEST="${2:?--comfy-digest needs a sha256:<64 hex> value}"; shift ;;
    --dry-run)   AF_DRY=1 ;;
    -h|--help)   usage; exit 0 ;;
    *) echo "unknown arg: $1" >&2; usage; exit 2 ;;
  esac
  shift
done
if [ -z "$PROFILE" ] || [ -z "$REGION" ]; then usage; exit 2; fi
if [ -n "$LLM_ENGINE_DIGEST" ] && ! [[ "$LLM_ENGINE_DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "--llm-digest wants sha256:<64 lowercase hex characters> (got '$LLM_ENGINE_DIGEST')" >&2
  exit 2
fi
if [ -n "$COMFY_DIGEST" ] && ! [[ "$COMFY_DIGEST" =~ ^sha256:[0-9a-f]{64}$ ]]; then
  echo "--comfy-digest wants sha256:<64 lowercase hex characters> (got '$COMFY_DIGEST')" >&2
  exit 2
fi
if [ -n "$PARAMS_DIR" ]; then
  [ -d "$PARAMS_DIR" ] || { echo "ERROR: --params-dir $PARAMS_DIR is not a directory" >&2; exit 2; }
  PARAMS_DIR="$(CDPATH='' cd -- "$PARAMS_DIR" && pwd)"
  # A first build has no recorded tag, and an AF_IMAGE_TAG left in the shell must not stand in
  # for the one the operator means.
  [ -n "$TAG" ] || { echo "ERROR: a build from --params-dir needs --image-tag <release version>" >&2; exit 2; }
  # A fill-in file (deploy/aws/ecs/example/) carries <fill-in: ...> where only the operator
  # knows the value. Deploying one fails in CloudFormation after 00-20 are already built, and
  # env is sourced as shell by af_env_init, so this reads the files first. Comment lines are
  # not read by anything, so they are not counted.
  unfilled=0
  for f in "$PARAMS_DIR/env" "$PARAMS_DIR"/params/*; do
    [ -f "$f" ] || continue
    while IFS= read -r line; do
      echo "    ✗ $(basename "$f"): $line  (replace the <fill-in: ...> part with your value)" >&2
      unfilled=1
    done < <(grep -v '^[[:space:]]*#' "$f" | grep -F '<fill-in' || true)
    # A key given twice: CloudFormation takes the last, and the preflight reads the first
    # (WsRuntime=ecs then WsRuntime=ecs-ec2 would pass the pool check as ecs and deploy ecs-ec2).
    [ "$f" != "$PARAMS_DIR/env" ] || continue
    while IFS= read -r line; do
      echo "    ✗ $(basename "$f"): $line is given more than once (keep one)" >&2
      unfilled=1
    done < <(grep -v '^[[:space:]]*#' "$f" | grep '^[A-Za-z0-9_][A-Za-z0-9_]*=' | sed 's/=.*//' | sort | uniq -d || true)
  done
  if [ "$unfilled" = 1 ]; then
    echo "ERROR: $PARAMS_DIR still has values to fill in (above)." >&2
    exit 1
  fi
fi
export AF_YES AF_DRY
af_env_init "$PROFILE" "$REGION" "$STACK" "$PARAMS_DIR"
# A first build is for a deployment that does not exist. With the ingress stack already there,
# af_env_init takes the live stack names and never reads env, so a hand-written set would be
# applied to a running deployment (a Persistence=delete over a retained one, for instance).
if [ -n "$PARAMS_DIR" ] && [ "$AF_LIVE" = 1 ]; then
  echo "ERROR: the ingress stack $STACK already exists in $AF_PROFILE/$AF_REGION; --params-dir builds a deployment that is not there yet." >&2
  echo "       To rebuild or move an existing one, run capture-env.sh and standup.sh without --params-dir." >&2
  exit 1
fi
# env is sourced after the argument is read, so a stack name in it can replace --stack, and
# the deploy would then update another ingress than the one checked above.
if [ -n "$PARAMS_DIR" ] && [ "$AF_STACK_INGRESS" != "$STACK" ]; then
  echo "ERROR: $PARAMS_DIR/env names the ingress stack $AF_STACK_INGRESS but --stack is $STACK; leave AF_STACK_INGRESS out of env and name it with --stack" >&2
  exit 1
fi
if [ ! -r "$AF_ENV_DIR/params/30-ingress" ]; then
  if [ -n "$PARAMS_DIR" ]; then
    echo "ERROR: no $AF_ENV_DIR/params/30-ingress — --params-dir wants a directory laid out like deploy/aws/ecs/example/" >&2
    exit 1
  fi
  echo "ERROR: nothing captured in $AF_ENV_DIR — building needs to know what to pass:" >&2
  echo "         deploy/aws/ecs/capture-env.sh --profile $PROFILE --region $REGION   # while the deployment is still alive" >&2
  echo "       the templates are in the repo, but the parameters passed to them exist only inside the deployment." >&2
  echo "       a first build, with nothing captured yet: copy deploy/aws/ecs/example/, fill it in, and pass it with --params-dir" >&2
  exit 1
fi
# A first build has no env file, so the Console's name comes from the parameters.
: "${AF_FQDN:=$(af_read_one_param 30-ingress Fqdn)}"
: "${TAG:=${AF_IMAGE_TAG:-}}"
[ -n "$TAG" ] || { echo "ERROR: no image tag (env has no AF_IMAGE_TAG; pass --image-tag)" >&2; exit 2; }
# CFN_DIR is overridable so the test (deploy/local/ecs-lifecycle-stub-test.sh) can swap in
# its own templates. The 51,200-byte branch is decided by size, so unless a padded template
# is fed through it far enough to see --s3-bucket actually appear, that path rots unrun
# again.
CFN_DIR="${AF_STANDUP_CFN_DIR:-$HERE/cfn}"

# Speech is opt-in (ADR 0070): 50-tts is deployed only when this deployment asked for it.
# Having captured parameters for it IS the request — the same shape as the pool layer,
# where AF_STACK_POOL decides. A deployment turning speech on for the first time has
# nothing captured, so writing the file is how it opts in (README §Speech).
if [ -z "${AF_STACK_TTS:-}" ] && [ -r "$(af_params_file 50-tts)" ]; then
  AF_STACK_TTS=af-ecs-tts
fi

# Self-hosted inference is opt-in the same way (ADR 0071): captured parameters for
# 60-engines ARE the request. A GPU box is $1.26/hour while it is up, so nothing about this
# stack happens because a template exists in the repo.
if [ -z "${AF_STACK_ENGINES:-}" ] && [ -r "$(af_params_file 60-engines)" ]; then
  AF_STACK_ENGINES=af-ecs-engines
fi

# The slot pool is the same for a first build (--params-dir): its file is the request. A capture
# is not read that way: capture-env.sh leaves an old params/40-ec2-pool behind when a pool was
# removed and the deployment re-captured, and env's empty AF_STACK_POOL is what says "no pool".
if [ -n "$PARAMS_DIR" ] && [ -z "${AF_STACK_POOL:-}" ] && [ -r "$(af_params_file 40-ec2-pool)" ]; then
  AF_STACK_POOL=af-ecs-ec2-pool
fi

echo "==> standup plan: ${AF_FQDN:-<from the captured parameters>} (profile=$AF_PROFILE region=$AF_REGION)"
echo "    order : $AF_STACK_NETWORK → $AF_STACK_DATA → $AF_STACK_PLATFORM → images:$TAG${AF_STACK_POOL:+ → $AF_STACK_POOL}${AF_STACK_TTS:+ → $AF_STACK_TTS}${AF_STACK_ENGINES:+ → $AF_STACK_ENGINES} → $AF_STACK_INGRESS"

# --- 0) preflight (finding out mid-build is the most expensive way) ----------
fail=0
say_missing() { echo "    ✗ $1"; fail=1; }

for slug in 00-network 10-data 20-platform 30-ingress; do
  [ -r "$(af_params_file "$slug")" ] || say_missing "no params/$slug (was capture-env.sh ever run?)"
done
[ -z "$AF_STACK_POOL" ] || [ -r "$(af_params_file 40-ec2-pool)" ] || say_missing "AF_STACK_POOL=$AF_STACK_POOL but there is no params/40-ec2-pool"
[ -z "$AF_STACK_TTS" ] || [ -r "$(af_params_file 50-tts)" ] || say_missing "AF_STACK_TTS=$AF_STACK_TTS but there is no params/50-tts"
[ -z "${AF_STACK_ENGINES:-}" ] || [ -r "$(af_params_file 60-engines)" ] || say_missing "AF_STACK_ENGINES=$AF_STACK_ENGINES but there is no params/60-engines"
# 10-data's EFS backup vault is "<stack>-efs-<8 hex>" and AWS stops vault names at 50, so a
# longer data stack name rolls 10-data back — and only under retain, so a delete trial run
# passes with the same name. params/10-data is what the deploy passes, so it counts even
# when the recorded AF_PERSISTENCE disagrees.
data_retain=0
[ "$AF_PERSISTENCE" = retain ] && data_retain=1
grep -qx 'Persistence=retain' "$(af_params_file 10-data)" 2>/dev/null && data_retain=1
[ "$data_retain" = 0 ] || [ "${#AF_STACK_DATA}" -le 37 ] \
  || say_missing "data stack name $AF_STACK_DATA is ${#AF_STACK_DATA} characters; under Persistence=retain it must be at most 37 (its EFS backup vault name stops at 50)"

# The ECS service-linked role. A new account does not have it, and creating the cluster
# with a Service Connect default namespace then fails with "ECS Service Linked Role is not
# ready". Creating it is idempotent.
if ! "${AWS[@]}" iam get-role --role-name AWSServiceRoleForECS >/dev/null 2>&1; then
  echo "    · creating AWSServiceRoleForECS (once per account)"
  af_run "${AWS[@]}" iam create-service-linked-role --aws-service-name ecs.amazonaws.com >/dev/null 2>&1 || true
fi

# The EC2 Fleet service-linked role, for the engine boxes the Control Plane buys itself
# (ADR 0077 decision 10). AWS asks for it; ADR 0077's P0 run then got three CreateFleet calls
# through an account that did not have it (none of them launched an instance, so a LAUNCHING
# call on an account with neither this nor AWSServiceRoleForEC2Spot is still unmeasured).
# Cheap insurance, created here with the ECS one rather than found out on a GPU. Not an
# AWS::IAM::ServiceLinkedRole in a template: a role that already exists fails the stack - and
# the error from a second create is InvalidInput, not EntityAlreadyExists, so the `|| true`
# below is what handles it rather than a code match.
if ! "${AWS[@]}" iam get-role --role-name AWSServiceRoleForEC2Fleet >/dev/null 2>&1; then
  echo "    · creating AWSServiceRoleForEC2Fleet (once per account)"
  af_run "${AWS[@]}" iam create-service-linked-role --aws-service-name ec2fleet.amazonaws.com >/dev/null 2>&1 || true
fi

# IAM names are account-wide while stacks are regional: 20-platform names its roles
# af-<stack>-cp-task and so on with no region in them. A second deployment in another region
# under the same stack names gets as far as 20-platform and rolls back on "already exists",
# with 00 and 10 already built. A role that exists is this deployment's only when the stack of
# that name in this region lists it among its resources: the name alone also fits a stack of the
# same name built from another template, or one in another region. A read that fails is a stop,
# never "no role".
inlist() { local w; for w in $2; do [ "$w" = "$1" ] && return 0; done; return 1; } # inlist <word> <words>
iam_taken() { # iam_taken <role|instance-profile> <name>: 0 taken, 1 free, 2 unreadable
  local out
  if out="$("${AWS[@]}" iam "get-$1" "--$1-name" "$2" --query 'Arn' --output text 2>&1)"; then return 0; fi
  case "$out" in *NoSuchEntity*) return 1 ;; esac
  say_missing "cannot read IAM $1 $2: $out"
  return 2
}
for pair in "$AF_STACK_PLATFORM:role/cp-task role/exec role/ws-exec role/ws-task" "${AF_STACK_POOL:+$AF_STACK_POOL:role/slot}" \
            "${AF_STACK_ENGINES:+$AF_STACK_ENGINES:role/engine role/engine-task role/ingest-task instance-profile/engine}"; do
  [ -n "$pair" ] || continue
  st="${pair%%:*}"
  if ! st_status="$(af_stack_status "$st")"; then
    say_missing "cannot tell whether stack $st exists in $AF_REGION (above)"; continue
  fi
  owned=""
  if [ -n "$st_status" ] && [ "$st_status" != REVIEW_IN_PROGRESS ]; then
    if ! owned="$("${AWS[@]}" cloudformation list-stack-resources --stack-name "$st" \
          --query "StackResourceSummaries[?(ResourceType=='AWS::IAM::Role' || ResourceType=='AWS::IAM::InstanceProfile') && PhysicalResourceId].join('=',[ResourceType,PhysicalResourceId])" \
          --output text 2>&1)"; then
      say_missing "cannot list the resources of stack $st: $owned"; continue
    fi
  fi
  for item in ${pair#*:}; do
    name="af-$st-${item#*/}"
    rc=0; iam_taken "${item%%/*}" "$name" || rc=$?
    [ "$rc" != 2 ] || break
    [ "$rc" = 0 ] || continue
    # Type and name together: 60-engines gives a role and an instance profile the same name.
    case "${item%%/*}" in role) type=AWS::IAM::Role ;; *) type=AWS::IAM::InstanceProfile ;; esac
    ! inlist "$type=$name" "$owned" || continue
    say_missing "IAM ${item%%/*} $name already exists, but stack $st in $AF_REGION does not own it: another deployment of this account uses the name. IAM names are account-wide; give this one other stack names (env: AF_STACK_NETWORK, AF_STACK_DATA, AF_STACK_PLATFORM, AF_STACK_POOL, and --stack)"
    break
  done
done
# ECR repository names are fixed (20-platform's RepositoryName lines) and regional: one
# deployment per region. Another one's repositories make 20-platform roll back on "already
# exists" after 00 and 10. Any one of them left over counts, not only af-control-plane.
if [ "$AF_LIVE" != 1 ]; then
  if ! st_status="$(af_stack_status "$AF_STACK_PLATFORM")"; then
    say_missing "cannot tell whether stack $AF_STACK_PLATFORM exists in $AF_REGION (above)"
  elif [ -z "$st_status" ] || [ "$st_status" = REVIEW_IN_PROGRESS ]; then
    fixed="$(sed -n 's/^ *RepositoryName: *//p' "$HERE/cfn/20-platform.yaml")"
    if ! repos="$("${AWS[@]}" ecr describe-repositories --query 'repositories[].repositoryName' --output text 2>&1)"; then
      say_missing "cannot read ECR in $AF_REGION: $repos"
    else
      for r in $repos; do
        inlist "$r" "$fixed" || continue
        say_missing "ECR repository $r already exists in $AF_REGION, but stack $AF_STACK_PLATFORM is not built: another deployment uses this region. The repositories have fixed names, so build this one in another region"
        break
      done
    fi
  else
    # A built platform serves one ingress stack; a second one would run a second Control Plane
    # on the same database. Its exports say which ingress imports it.
    if ! imp="$("${AWS[@]}" cloudformation list-imports --export-name "$AF_STACK_PLATFORM-ExecRoleArn" --query Imports --output text 2>&1)"; then
      case "$imp" in
        *"(ValidationError) when calling the ListImports operation"*"is not imported by any stack"*) imp="" ;;
        *) say_missing "cannot read the imports of $AF_STACK_PLATFORM-ExecRoleArn: $imp"; imp="" ;;
      esac
    fi
    for i in $imp; do
      [ "$i" = "$AF_STACK_INGRESS" ] && continue
      say_missing "stack $AF_STACK_PLATFORM already serves the ingress stack $i in $AF_REGION: one platform serves one deployment"
      break
    done
  fi
fi

af_read_params 30-ingress
p30() { local p; for p in ${AF_PARAMS[@]+"${AF_PARAMS[@]}"}; do case "$p" in "$1"=*) echo "${p#*=}"; return ;; esac; done; }
SSM_PREFIX="$(p30 SsmPrefix)"; : "${SSM_PREFIX:=/af-cp}"
HOSTED_ZONE="$(p30 HostedZoneId)"
CP_ARCH="${CP_ARCH_ARG:-$(p30 CpArch)}"; : "${CP_ARCH:=x86_64}"
case "$CP_ARCH" in x86_64|arm64) ;; *) echo "--cp-arch takes x86_64|arm64 (got '$CP_ARCH')" >&2; exit 2 ;; esac

# WsRuntime=ecs-ec2 runs workspaces on the slot pool, and 30-ingress refuses to start the Control
# Plane without a launch template. A first build gets it from the pool stack it builds, so the
# pool file has to be there (or an explicit Ec2SlotLaunchTemplate for a pool built elsewhere).
if [ -n "$PARAMS_DIR" ] && [ "$(p30 WsRuntime)" = ecs-ec2 ] && [ -z "$AF_STACK_POOL" ] && [ -z "$(p30 Ec2SlotLaunchTemplate)" ]; then
  say_missing "WsRuntime=ecs-ec2 but there is no params/40-ec2-pool (copy optional/40-ec2-pool into params/) and no Ec2SlotLaunchTemplate"
fi

have_ssm() { "${AWS[@]}" ssm get-parameter --name "$1" --query 'Parameter.Name' --output text >/dev/null 2>&1; }
# have_ssm never reads a value. The two keys are the exception, and only for their length:
# key_too_short decrypts into a shell variable, tests it and prints nothing about it (no value,
# no length, no digest). Nothing may echo it or run under `set -x` while it is held.
key_too_short() {
  local v n d
  { set +x; } 2>/dev/null
  v="$("${AWS[@]}" ssm get-parameter --name "$1" --with-decryption --query 'Parameter.Value' --output text 2>/dev/null)" || return 2
  v="${v//[[:space:]]/}"
  if [ $(( ${#v} % 2 )) -eq 0 ] && [[ "$v" =~ ^[0-9a-fA-F]+$ ]]; then
    n=$(( ${#v} / 2 ))                       # hex: one byte per two digits
  elif [[ "$v" =~ ^[A-Za-z0-9+/_-]+=*$ ]]; then
    v="${v%%=*}"; n=$(( ${#v} * 3 / 4 ))     # base64 (std or url, padded or not)
  else
    n=$(( ${#v} * 3 / 4 ))                   # raw string: 43 characters count as 32 bytes
  fi
  # keycheck also refuses a value with fewer than 8 distinct bytes (a repeated placeholder).
  # Characters stand in for bytes here; the count is printed nowhere.
  d=$(printf '%s' "$v" | fold -w1 | sort -u | wc -l)
  v=""
  [ "$n" -lt 32 ] || [ "$d" -lt 8 ]
}
# The same rule the Control Plane applies at start-up (control-plane/internal/keycheck), minus
# its exact byte count. The CP refuses to start on such a value; this only warns, so a stand-up
# can still finish and the operator sees the problem before the first task does.
for s in cookie-secret master-key; do
  if ! have_ssm "$SSM_PREFIX/$s"; then
    say_missing "no SSM $SSM_PREFIX/$s (guide/operate/aws-ecs/install.md, step 1 of starting the Control Plane)"
    continue
  fi
  key_too_short "$SSM_PREFIX/$s" && rc=0 || rc=$?
  case "$rc" in
    0) echo "    ⚠ SSM $SSM_PREFIX/$s is shorter than 32 bytes of key material: the Control Plane will refuse to start with it; generate a new one (guide/operate/secure/deployment-keys.md)" ;;
    2) echo "    ⚠ SSM $SSM_PREFIX/$s could not be read to check its length (needs ssm:GetParameter and kms:Decrypt)" ;;
  esac
done
[ -z "$(p30 GoogleClientId)" ] || have_ssm "$SSM_PREFIX/google-client-secret" || say_missing "no SSM $SSM_PREFIX/google-client-secret (GoogleClientId is set)"
[ -z "$(p30 OidcClientId)" ]   || have_ssm "$SSM_PREFIX/oidc-client-secret"   || say_missing "no SSM $SSM_PREFIX/oidc-client-secret (OidcClientId is set)"
# github-client-secret is injected (30-ingress GithubLegacySecret) while GithubAllowedOrgs is set and the
# dedicated sign-in App switch is off; GithubClientId alone was the older trigger and still is one.
if [ "$(p30 GithubLoginSecret)" != on ] && { [ -n "$(p30 GithubClientId)" ] || [ -n "$(p30 GithubAllowedOrgs)" ]; }; then
  have_ssm "$SSM_PREFIX/github-client-secret" || say_missing "no SSM $SSM_PREFIX/github-client-secret (GithubClientId or GithubAllowedOrgs is set)"
fi
# Each optional secret has its own switch (30-ingress): a Secrets entry for a parameter that
# does not exist stops the CP task from starting.
for sw in GithubLoginSecret:github-login-client-secret ComfyApiKey:comfy-api-key RemoteEngineToken:remote-engine-token WebPush:web-push-vapid-key; do
  [ "$(p30 "${sw%%:*}")" != on ] || have_ssm "$SSM_PREFIX/${sw#*:}" || say_missing "no SSM $SSM_PREFIX/${sw#*:} (${sw%%:*}=on)"
done
# WebPush=on also needs a contact the CP accepts (the template's Rule only refuses an empty
# one). This is a format precheck that mirrors pushsrv.validSubject (mailto:<one plain address>, or
# an https URL with a host and an optional numeric port, after trimming), not the CP's own parser:
# a value it still rejects leaves Web Push off, with a log warning, after the deploy went through.
if [ "$(p30 WebPush)" = on ]; then
  push_subject="$(p30 WebPushSubject)"
  push_subject="${push_subject#"${push_subject%%[![:space:]]*}"}"; push_subject="${push_subject%"${push_subject##*[![:space:]]}"}"
  push_mail='^mailto:[^][:space:]@,;:<>()"\\]+@[^][:space:]@,;:<>()"\\]+$'
  push_https='^[Hh][Tt][Tt][Pp][Ss]://([^][/?#[:space:]@]+@)?([A-Za-z0-9._-]+|\[[0-9A-Fa-f:.]+\])(:[0-9]*)?([/?#][^[:space:]]*)?$'
  [[ "$push_subject" =~ $push_mail || "$push_subject" =~ $push_https ]] \
    || say_missing "WebPush=on needs WebPushSubject as mailto:<address> or https://<host>[:<port>] (got '$(p30 WebPushSubject)')"
fi

if [ -n "$HOSTED_ZONE" ]; then
  "${AWS[@]}" route53 get-hosted-zone --id "$HOSTED_ZONE" >/dev/null 2>&1 \
    || say_missing "cannot look up hosted zone $HOSTED_ZONE (the ACM DNS validation and the alias go in there)"
fi
command -v crane >/dev/null || say_missing "no crane (needed to carry GHCR -> ECR with the index intact)"

# The workspace egress address handed back (00-network GatewayEipAllocationId, #2728): it must
# still exist, be the address captured with it (the ALB admits the gateway by that address), and
# be held by nothing but this deployment's own gateway interface, or the association fails
# half-way through the network stack. Only when the gateway is built (EgressRoute=gateway; the
# template's default is nat-gateway): otherwise the stack does not use the address, which may
# since have been released, and must not stop a NAT-only rebuild.
gw_alloc="$(af_read_one_param 00-network GatewayEipAllocationId)"
if [ -n "$gw_alloc" ] && [ "$(af_read_one_param 00-network EgressRoute)" = gateway ]; then
  gw_addr="$(af_read_one_param 00-network GatewayEipAddress)"
  gw_got="$("${AWS[@]}" ec2 describe-addresses --allocation-ids "$gw_alloc" \
    --query 'Addresses[0].[PublicIp,NetworkInterfaceId]' --output text 2>/dev/null || true)"
  read -r gw_ip gw_ni <<<"$gw_got" || true
  case "${gw_ip:-None}" in
    None) say_missing "GatewayEipAllocationId $gw_alloc is not an address in $AF_PROFILE/$AF_REGION (guide/operate/aws-ecs/egress-gateway.md)" ;;
    "$gw_addr") ;;
    *) say_missing "GatewayEipAddress '$gw_addr' is not the address of $gw_alloc ($gw_ip)" ;;
  esac
  case "${gw_ni:-None}" in
    None|"$(af_gateway_eni "$AF_STACK_NETWORK")") ;;
    *) say_missing "$gw_alloc ($gw_ip) is associated with $gw_ni, not this deployment's gateway interface" ;;
  esac
fi

# Do the captured parameters still fit the templates as they are now?
#
# Without this, CFN refuses with "missing required parameter" only after 00-20 are already
# built — the exact hole this preflight exists to close, since finding out mid-build is the
# most expensive way. A capture is from the day the deployment was photographed and the
# templates keep growing after it. Only a parameter with no Default is required.
#
# The counting must not hard-code the indent depth. Reading "2 spaces = parameter name /
# 4 spaces = Default" picks up nothing from a template written differently and passes
# silently with "0 required" — a check that misfires where no one can see it, the same
# shape as #307 ("a path that is never run is broken without anyone finding out"). So take
# the depth of the first key inside the Parameters: section as the depth of a parameter
# name, and read anything deeper as one of its attributes. And when the section exists but
# nothing could be read, say so as an anomaly — that is distinguishable from a genuine
# "0 required" where every parameter has a Default.
for slug in 00-network 10-data 20-platform 30-ingress 40-ec2-pool 50-tts 60-engines; do
  f="$(af_params_file "$slug")"; t="$CFN_DIR/$slug.yaml"
  if [ ! -r "$f" ] || [ ! -r "$t" ]; then continue; fi
  missing=""; has_section=0; parsed=0
  while read -r kind a b; do
    case "$kind" in
      req)  missing="$missing $a" ;;
      stat) has_section="$a"; parsed="$b" ;;
    esac
  done < <(awk '
    # Top-level keys decide entry to and exit from the section (skip all but Parameters:).
    /^[A-Za-z]/          { inp = ($0 ~ /^Parameters:/); if (inp) sect = 1; name = ""; ind = 0; next }
    !inp                 { next }
    /^[[:space:]]*(#|$)/ { next }
    {
      match($0, /^ */); w = RLENGTH
      key = substr($0, w + 1)
      if (key !~ /^[A-Za-z0-9_]+:/) next      # list items and block-scalar bodies
      sub(/:.*$/, "", key)
      if (!ind) ind = w                       # depth of the first key = depth of a name
      if (w == ind) { name = key; req[name] = 1; total++ }
      else if (key == "Default" && name != "") delete req[name]
    }
    END {
      for (k in req) print "req " k
      print "stat " sect+0 " " total+0
    }
  ' "$t")
  # The two messages below stay Japanese: ecs-lifecycle-stub-test.sh asserts them verbatim
  # ("read no Parameters: at all", "required parameter <name> is missing"), which is how it
  # proves the check is not misfiring. Translate one and its case passes blind.
  if [ "$has_section" = 1 ] && [ "$parsed" -eq 0 ]; then
    say_missing "read no Parameters: at all from $slug.yaml (this check is firing blind: either the template is written differently now or this awk is stale)"
    continue
  fi
  for k in $missing; do
    grep -q "^$k=" "$f" || say_missing "required parameter $k is missing from params/$slug (the template is newer than the capture)"
  done
done

# A template over 51,200 bytes has to go through S3 (af_cfn_deploy switches by itself).
# All that is said here is which ones will need it — the bucket can only be looked up once
# 20-platform is built, so it not existing yet is normal. af_cfn_deploy measures the size
# every time, so no future template can grow past the limit and fail silently.
for t in "$CFN_DIR"/*.yaml; do
  sz="$(wc -c < "$t" | tr -d ' ')"
  [ "$sz" -gt "$AF_CFN_TEMPLATE_MAX" ] && echo "    · $(basename "$t") is $sz bytes > $AF_CFN_TEMPLATE_MAX — passed via S3 (20-platform's CfnTemplatesBucket)"
done

# Are both images available at that tag? Without this check the build stops after 00-20
# with "workspace is not in GHCR", and there is a real path that gets there: on a round
# where dev-deploy does not bake workspace it only re-tags inside ECR, so that dev tag's
# workspace never exists in GHCR — and once a teardown takes ECR with it, the image exists
# nowhere at all.
workspace_source=""
if [ "$AF_DRY" != 1 ] && command -v crane >/dev/null; then
  for pair in "control-plane=af-control-plane" "workspace=af-workspace"; do
    if "${AWS[@]}" ecr describe-images --repository-name "${pair#*=}" --image-ids "imageTag=$TAG" >/dev/null 2>&1; then
      continue    # already in ECR (a rebuild re-run from the middle)
    fi
    src="$FROM/${pair%%=*}:$TAG"
    if [ "${pair%%=*}" = workspace ]; then
      workspace_source="$(af_ecs_workspace_source "$FROM" "$TAG")" \
        || say_missing "cannot resolve the ECS workspace source image for $TAG"
      src="$workspace_source"
    fi
    crane manifest "$src" >/dev/null 2>&1 \
      || say_missing "no $src (in neither ECR nor GHCR). Bake dev-image.yml with image=both, or pass a tag that has both to --image-tag"
  done
fi

# A declared arm64 slot class needs both an arm64 AMI and an arm64 workspace image. With
# either missing CFN still succeeds and only the symptom shows up later (without the AMI
# the CP refuses to start; without the image the arm slots cannot pull). Fail only on
# proof — never stop the build merely because the image's architecture was unreadable.
case "$(p30 Ec2SlotTypes)" in
  *"|arm64|"*)
    [ -n "$(p30 Ec2SlotAmiArm64)" ] || say_missing "Ec2SlotTypes declares an arm64 class but Ec2SlotAmiArm64 is empty (the CP will refuse to start)"
    if [ "$AF_DRY" != 1 ] && command -v crane >/dev/null; then
      ws_manifest="$(crane manifest "${workspace_source:-$FROM/workspace:$TAG-ecs}" 2>/dev/null || true)"
      case "$ws_manifest" in
        "") ;;                       # unreadable (not in GHCR — the check above already said so)
        *'"manifests"'*)             # an index: the architectures are readable, so this can be asserted
          ws_archs="$(printf '%s' "$ws_manifest" | tr ',' '\n' \
            | sed -n 's/.*"architecture"[[:space:]]*:[[:space:]]*"\([a-z0-9_]*\)".*/\1/p' | sort -u | tr '\n' ' ')"
          case " $ws_archs " in
            *" arm64 "*) ;;
            *) say_missing "Ec2SlotTypes declares an arm64 class but workspace:$TAG only has ${ws_archs}(the arm slots cannot pull the image)" ;;
          esac ;;
        *)                           # a single manifest: only one architecture. A single
                                     # build on this path is the build host's amd64 (same
                                     # judgement as update.sh)
          say_missing "Ec2SlotTypes declares an arm64 class but workspace:$TAG is a single manifest (the arm slots cannot pull the image). Drop the arm class, or use a tag baked for both architectures" ;;
      esac
    fi
    ;;
esac

if [ "$fail" = 1 ]; then
  echo ""
  echo "ERROR: preconditions are missing. Clear the ✗ above first." >&2
  exit 1
fi
echo "    ✓ preflight"

if ! af_confirm "stand this deployment up (${AF_FQDN:-?}, image $TAG)"; then
  echo ""
  echo "(nothing was done. Add --yes to execute)"
  exit 0
fi

# --- 1-3) the static foundation ----------------------------------------------
# wire_stack_names <template> — a first build (--params-dir) is hand-written, so the stacks it
# imports from are named by env and not by a *StackName parameter that has to be repeated in
# every file: a rename in env alone would otherwise build 10-data against the template's
# default network. A capture carries the names it was deployed with and is left alone.
wire_stack_names() {
  [ -n "$PARAMS_DIR" ] || return 0
  local pair key
  for pair in "NetworkStackName:$AF_STACK_NETWORK" "PlatformStackName:$AF_STACK_PLATFORM" "DataStackName:$AF_STACK_DATA"; do
    key="${pair%%:*}"
    grep -q "^  $key:" "$CFN_DIR/$1" || continue
    af_param_override "$key" "${pair#*:}"
  done
}

deploy_stack() {  # deploy_stack <stack> <template> <slug> [capability...]
  local stack="$1" tpl="$2" slug="$3"; shift 3
  af_read_params "$slug"
  wire_stack_names "$tpl"
  # A capture taken while pause.sh had the NAT gateway deleted records NatEnabled=false. A
  # stand-up builds the deployment for use, so the gateway is always on (the template of a
  # release that predates the parameter does not declare it, hence the grep).
  if [ "$slug" = 00-network ] && grep -q '^  NatEnabled:' "$CFN_DIR/$tpl"; then
    af_param_override NatEnabled true
  fi
  # The same for the egress gateway pause.sh scaled to zero (GatewayEnabled=false).
  if [ "$slug" = 00-network ] && grep -q '^  GatewayEnabled:' "$CFN_DIR/$tpl"; then
    af_param_override GatewayEnabled true
  fi
  # A stand-up has no workspace to cut off, so the route goes straight to the gateway even when
  # the capture was taken between the two halves of the switch (GatewayRouteEnabled=false, #4399).
  if [ "$slug" = 00-network ] && grep -q '^  GatewayRouteEnabled:' "$CFN_DIR/$tpl"; then
    af_param_override GatewayRouteEnabled true
  fi
  # A LIVE network stack older than the S3 endpoint switch (#2716) may still have workspaces in
  # its private subnets, whose own S3 the endpoint's policy would refuse: it gets "false", and
  # switching it on stays the migration's last step (README, NAT bullet). A new stack, or a
  # capture that names the switch, keeps the template default / the captured value.
  if [ "$slug" = 00-network ] && grep -q '^  S3EndpointEnabled:' "$CFN_DIR/$tpl" &&
     ! printf '%s\n' ${AF_PARAMS[@]+"${AF_PARAMS[@]}"} | grep -q '^S3EndpointEnabled=' &&
     af_stack_exists "$stack" && [ -z "$(af_stack_param "$stack" S3EndpointEnabled)" ]; then
    af_param_override S3EndpointEnabled false
  fi
  # The slots' NFS rule goes on this deployment's data stack, whatever the capture says.
  if [ "$slug" = 40-ec2-pool ] && grep -q '^  DataStackName:' "$CFN_DIR/$tpl"; then
    af_param_override DataStackName "$AF_STACK_DATA"
  fi
  if [ "$slug" = 20-platform ] && grep -q '^  EgressArchiveBucket:' "$CFN_DIR/$tpl"; then
    # Always named, empty included: an omitted parameter keeps its previous value, and an old
    # grant would outlive a bucket that is gone.
    af_param_override EgressArchiveBucket "${AF_ARCHIVE_BUCKET:-}"
  fi
  # A capture with EgressArchive=create from before a teardown: the retained bucket is still
  # there and a second create of the same name fails. Reuse it (existing) unless this very
  # stack already manages it.
  if [ "$slug" = 10-data ] && [ "$AF_DRY" != 1 ] && printf '%s\n' ${AF_PARAMS[@]+"${AF_PARAMS[@]}"} | grep -qx 'EgressArchive=create' &&
     ! { af_stack_exists "$stack" && [ "$(af_stack_param "$stack" EgressArchive)" = create ]; }; then
    arch_acct="$("${AWS[@]}" sts get-caller-identity --query Account --output text)"
    if "${AWS[@]}" s3api head-bucket --bucket "af-${stack}-egress-archive-${arch_acct}-${AF_REGION}" >/dev/null 2>&1; then
      echo "    · the archive bucket of $stack survived the teardown: EgressArchive=existing (the data is kept)"
      af_param_override EgressArchive existing
    fi
  fi
  local caps=()
  [ $# -gt 0 ] && caps=(--capabilities "$@")
  echo "==> deploy $stack ($slug)"
  # A dry-run is there to show what would be passed, so print the values masked: handing
  # the raw array to af_run leaves values like BitbucketOauthKey on the terminal and in
  # the logs.
  if [ "$AF_DRY" = 1 ]; then
    echo "DRY: cloudformation deploy --stack-name $stack --template-file $CFN_DIR/$tpl ${caps[*]+${caps[*]}} \\"
    echo "     --parameter-overrides $(af_params_masked | tr '\n' ' ')"
    return 0
  fi
  af_cfn_deploy "$stack" "$CFN_DIR/$tpl" \
    ${caps[@]+"${caps[@]}"} \
    --parameter-overrides ${AF_PARAMS[@]+"${AF_PARAMS[@]}"} \
    --no-fail-on-empty-changeset
  # The empty EgressArchiveBucket above is not trusted to clear a live stack's grant (#2763).
  if [ "$slug" = 20-platform ] && [ -z "${AF_ARCHIVE_BUCKET:-}" ] && grep -q '^  EgressArchiveBucket:' "$CFN_DIR/$tpl"; then
    af_cfn_clear_params "$stack" CAPABILITY_NAMED_IAM EgressArchiveBucket
  fi
}

deploy_stack "$AF_STACK_NETWORK"  00-network.yaml  00-network     CAPABILITY_IAM
deploy_stack "$AF_STACK_DATA"     10-data.yaml     10-data     CAPABILITY_AUTO_EXPAND CAPABILITY_IAM
# The egress archive bucket (#2732) is a fact of the data stack just deployed, so 20-platform's
# grant and 30-ingress's URL both follow its output, never the capture (a rebuilt data stack
# has a new bucket, or none). The deploy_stack call reads this variable for 20-platform only.
AF_ARCHIVE_BUCKET=""
if [ "$AF_DRY" != 1 ]; then
  if ! AF_ARCHIVE_BUCKET="$(af_stack_output_strict "$AF_STACK_DATA" EgressArchiveBucket)"; then
    echo "ERROR: could not read the EgressArchiveBucket output of $AF_STACK_DATA; stopping so that a" >&2
    echo "       transient failure cannot switch the egress archive off. Re-run." >&2
    exit 1
  fi
fi
deploy_stack "$AF_STACK_PLATFORM" 20-platform.yaml 20-platform CAPABILITY_NAMED_IAM

# tpl_default <slug> <Parameter> — the Default a template declares for a parameter (empty when
# it has none). An image tag a params file leaves out is the template's, and the template is
# what the deployed task definitions will ask ECR for: a copy of a tag written here by hand goes
# stale the day the template moves (engine-tools did: 2026-09-11 here, 2026-09-18 there).
tpl_default() {
  awk -v n="$2" '
    $0 == "  " n ":" { f = 1; next }
    f && /^  [A-Za-z0-9]+:/ { exit }
    f && /^    Default:/ { sub(/^    Default: */, ""); sub(/[[:space:]]+#.*$/, ""); gsub(/["\047]/, ""); print; exit }
  ' "$CFN_DIR/$1.yaml" 2>/dev/null
}

# --- 4) images (ECR starts out empty) ----------------------------------------
ACCOUNT="$("${AWS[@]}" sts get-caller-identity --query Account --output text)"
ECR_HOST="$ACCOUNT.dkr.ecr.$AF_REGION.amazonaws.com"
echo "==> images $TAG -> $ECR_HOST"
if [ "$AF_DRY" != 1 ]; then
  af_ecr_login "$ECR_HOST"
fi
for pair in "control-plane=af-control-plane" "workspace=af-workspace"; do
  src="$FROM/${pair%%=*}:$TAG"; dst="$ECR_HOST/${pair#*=}:$TAG"
  if "${AWS[@]}" ecr describe-images --repository-name "${pair#*=}" --image-ids "imageTag=$TAG" >/dev/null 2>&1; then
    echo "    · ${pair#*=}:$TAG is already in ECR"
  else
    if [ "${pair%%=*}" = workspace ]; then
      if [ "$AF_DRY" = 1 ]; then
        echo "    · workspace source will fall back to $src if the registry has no ECS variant"
        src="$src-ecs"
      else
        src="${workspace_source:-$(af_ecs_workspace_source "$FROM" "$TAG")}"
      fi
    fi
    echo "    · crane copy $src"
    af_run crane copy "$src" "$dst"
  fi
done
# The speech engine's image, when this deployment has speech (ADR 0070 decision 14). It is
# pinned upstream and has nothing to do with $TAG, and it is copied HERE — in the images
# step, before 50-tts — because that stack's service cannot start without it and
# CloudFormation blocks on ECS service stabilisation: create the service against an empty
# repository and the stack sits in CREATE_IN_PROGRESS repeating CannotPullContainerError,
# with no way for a later step to rescue it (measured 2026-09-06). The repository is a
# 20-platform resource for exactly that reason.
if [ -n "$AF_STACK_TTS" ]; then
  tts_tag="$(af_read_one_param 50-tts EngineImageTag)"
  : "${tts_tag:=$(tpl_default 50-tts EngineImageTag)}"; : "${tts_tag:=cpu-ubuntu24.04-0.25.2}"
  if "${AWS[@]}" ecr describe-images --repository-name af-voicevox \
      --image-ids "imageTag=$tts_tag" >/dev/null 2>&1; then
    echo "    · af-voicevox:$tts_tag is already in ECR"
  else
    echo "    · crane copy $TTS_ENGINE_FROM:$tts_tag (about 2 GB, both architectures)"
    af_run crane copy "$TTS_ENGINE_FROM:$tts_tag" "$ECR_HOST/af-voicevox:$tts_tag"
  fi
fi
# The llama.cpp server image, when this deployment runs its own inference (ADR 0071). Here
# for the same CloudFormation reason as the speech engine — 60-engines blocks on service
# stabilisation and cannot rescue an empty repository — and for a measured one on top:
# GHCR through this NAT runs at 12-14 MB/s, which put 178 seconds of a 527-second cold start
# into the pull. Once it is in ECR the pull is in-region.
if [ -n "${AF_STACK_ENGINES:-}" ]; then
  # The engine tools image: the fetch sidecar and the two ingest steps, which used to be shell
  # inline in 60-engines.yaml. Copied whenever engines are deployed at all, because BOTH roles
  # and the ingest task pull it - and before the stack, for the usual reason (a service that
  # cannot pull leaves CREATE_IN_PROGRESS with no way back).
  #
  # 🔴 The tag and the template are bound by a contract number: a task started against an image
  # that speaks a different one exits 78 and says so, rather than running the previous release's
  # script under a service that reports a steady state.
  tools_tag="$(af_read_one_param 60-engines EngineToolsImageTag)"
  : "${tools_tag:=$(tpl_default 60-engines EngineToolsImageTag)}"; : "${tools_tag:=2026-09-11}"
  if "${AWS[@]}" ecr describe-images --repository-name af-engine-tools \
      --image-ids "imageTag=$tools_tag" >/dev/null 2>&1; then
    echo "    · af-engine-tools:$tools_tag is already in ECR"
  else
    echo "    · crane copy $FROM/engine-tools:$tools_tag"
    af_run crane copy "$FROM/engine-tools:$tools_tag" "$ECR_HOST/af-engine-tools:$tools_tag"
  fi
  llm_tag="$(af_read_one_param 60-engines LlmImageTag)"
  : "${llm_tag:=$(tpl_default 60-engines LlmImageTag)}"; : "${llm_tag:=server-cuda}"
  if "${AWS[@]}" ecr describe-images --repository-name af-llamacpp \
      --image-ids "imageTag=$llm_tag" >/dev/null 2>&1; then
    echo "    · af-llamacpp:$llm_tag is already in ECR"
  else
    # $LLM_ENGINE_FROM:$llm_tag (server-cuda) is a FLOATING upstream tag, and tool-call
    # parsing for chat models runs entirely inside llama-server (docs/log/99 §12.3 measured
    # this from the outside: this repo only relays `tool_calls`) - so a re-copy months apart
    # can silently change which models parse, with zero diff on this side. --llm-digest pins
    # WHAT gets copied without touching LlmImageTag or the destination tag: 60-engines' `!Ref
    # LlmImageTag` is unaffected either way, only which bytes that ECR tag names. Leave it
    # unset and this line is byte-for-byte what it always was.
    # PARAMETERS-60-engines.md "LlmImageTag" has the how-to and the last measured build_info.
    llm_src="$LLM_ENGINE_FROM:$llm_tag"
    [ -n "$LLM_ENGINE_DIGEST" ] && llm_src="$LLM_ENGINE_FROM@$LLM_ENGINE_DIGEST"
    echo "    · crane copy $llm_src (about 2.5 GB)"
    af_run crane copy "$llm_src" "$ECR_HOST/af-llamacpp:$llm_tag"
  fi
  # Record what is ACTUALLY in af-llamacpp:$llm_tag now, whichever branch above ran, and refuse a
  # --llm-digest that does not match it (af_ecr_pin_verify says why both halves are needed).
  af_ecr_pin_verify --llm-digest "$ECR_HOST" af-llamacpp "$llm_tag" "$LLM_ENGINE_DIGEST" || exit 1
  # The ComfyUI image, for the `image` role (ADR 0072 decision 4, phase P2; the earlier
  # stable-diffusion.cpp engine was retired by ADR 0083 decision 1 — nothing runs `sdcpp`
  # anymore). Copied ONLY when that role exists, which since ADR 0072 phase P6 is what
  # ImageEnabled alone says: a deployment that only wants an LLM should not spend minutes
  # copying an image it will never run. When the role IS on, this runs before the stack — the
  # ordering that matters, because a service that cannot pull leaves CREATE_IN_PROGRESS with no
  # way back.
  # Read the same way the deploy below translates a pre-P6 capture (`ImageModelS3Key` implied
  # the role): read it any other way and the role is created with no image in ECR to pull.
  image_on="$(af_read_one_param 60-engines ImageEnabled)"
  if [ -z "$image_on" ] && [ -n "$(af_read_one_param 60-engines ImageModelS3Key)" ]; then
    image_on=true
  fi
  if [ "$image_on" = true ]; then
    # Our OWN build (ADR 0072 decision 4, phase P2), baked by comfyui-image.yml to the same
    # GHCR namespace as control-plane/workspace — not a third-party crane copy like the two
    # engines above.
    #
    # The fallback has to be the same tag as 60-engines.yaml's own Default, which in turn
    # follows the Dockerfile's COMFYUI_REF: a capture written before this parameter existed
    # gets the tag the template would have given it, and never a tag nobody baked.
    comfy_tag="$(af_read_one_param 60-engines ImageComfyImageTag)"
    : "${comfy_tag:=$(tpl_default 60-engines ImageComfyImageTag)}"; : "${comfy_tag:=v0.37.0}"
    if "${AWS[@]}" ecr describe-images --repository-name af-comfyui \
        --image-ids "imageTag=$comfy_tag" >/dev/null 2>&1; then
      echo "    · af-comfyui:$comfy_tag is already in ECR"
    else
      # A version-looking tag is still a mutable one: re-dispatching comfyui-image.yml with the
      # same tag overwrites it in GHCR. --comfy-digest pins which bytes this copy fetches, and
      # only that — the destination tag, and so ImageComfyImageTag, stay what they were.
      comfy_src="$FROM/comfyui:$comfy_tag"
      [ -n "$COMFY_DIGEST" ] && comfy_src="$FROM/comfyui@$COMFY_DIGEST"
      echo "    · crane copy $comfy_src"
      af_run crane copy "$comfy_src" "$ECR_HOST/af-comfyui:$comfy_tag"
    fi
    af_ecr_pin_verify --comfy-digest "$ECR_HOST" af-comfyui "$comfy_tag" "$COMFY_DIGEST" || exit 1
  fi
fi

# Do CpArch and the CP image's architecture match? A mismatch is not even a
# CannotPullContainerError: the task simply cannot be placed, desired=1 / running=0, with
# no pull error logged at all. Same discipline as update.sh — fail only on proof.
if [ "$AF_DRY" != 1 ]; then
  want=amd64; [ "$CP_ARCH" = arm64 ] && want=arm64
  archs="$(crane manifest "$ECR_HOST/af-control-plane:$TAG" 2>/dev/null \
    | tr ',' '\n' | sed -n 's/.*"architecture"[[:space:]]*:[[:space:]]*"\([a-z0-9_]*\)".*/\1/p' | sort -u | tr '\n' ' ')"
  case " $archs " in
    *" $want "*) echo "    ✓ af-control-plane:$TAG covers $want (CpArch=$CP_ARCH)" ;;
    "  ")        echo "    · af-control-plane:$TAG is a single manifest — assuming the build host's amd64"
                 [ "$want" = arm64 ] && { echo "ERROR: CpArch=arm64 but the image is single-arch" >&2; exit 1; } ;;
    *)           echo "ERROR: CpArch=$CP_ARCH needs '$want' and the image has: $archs" >&2; exit 1 ;;
  esac
fi

# --- 5) the pool layer (ecs-ec2 only) ----------------------------------------
if [ -n "$AF_STACK_POOL" ]; then
  deploy_stack "$AF_STACK_POOL" 40-ec2-pool.yaml 40-ec2-pool CAPABILITY_NAMED_IAM
fi

# --- 5b) the speech engine (optional, ADR 0070) ------------------------------
#
# Deployed BEFORE 30-ingress, because 30-ingress is handed this stack's two outputs. It
# imports 00-network and 20-platform only, so it does not close a cycle.
if [ -n "$AF_STACK_TTS" ]; then
  tts_existed=0
  af_stack_exists "$AF_STACK_TTS" && tts_existed=1
  af_read_params 50-tts
  # Three parameters are facts this script already knows, and getting them wrong is
  # invisible: a mistyped namespace NAME deploys cleanly and leaves the CP pointing at a
  # name that never resolves (the engine reads as permanently down, Polly reads forever).
  # So derive them rather than trusting a capture taken under other stack names.
  af_param_override NetworkStackName "$AF_STACK_NETWORK"
  af_param_override PlatformStackName "$AF_STACK_PLATFORM"
  ns="$(af_read_one_param 20-platform ServiceConnectNamespace)"
  [ -z "$ns" ] || af_param_override ServiceConnectNamespace "$ns"
  echo "==> deploy $AF_STACK_TTS (50-tts)"
  if [ "$AF_DRY" = 1 ]; then
    echo "DRY: cloudformation deploy --stack-name $AF_STACK_TTS --template-file $CFN_DIR/50-tts.yaml \\"
    echo "     --parameter-overrides $(af_params_masked | tr '\n' ' ')"
  else
    af_cfn_deploy "$AF_STACK_TTS" "$CFN_DIR/50-tts.yaml" \
      --parameter-overrides ${AF_PARAMS[@]+"${AF_PARAMS[@]}"} \
      --no-fail-on-empty-changeset
  fi

  TTS_SERVICE="$(af_stack_output "$AF_STACK_TTS" TtsEcsService)"
  TTS_URL="$(af_stack_output "$AF_STACK_TTS" VoicevoxUrl)"

  # ⚠️ Scale to 0 only when this run CREATED the service. CloudFormation starts a new
  # service at desired 1 (the schema's documented default for an absent DesiredCount, which
  # 50-tts relies on so that later updates leave the count alone), and an engine nobody
  # asked for costs $0.12/hour. But a stand-up re-run from the middle must not stop an
  # engine somebody is listening to.
  if [ "$tts_existed" = 0 ] && [ -n "$TTS_SERVICE" ]; then
    echo "    · scaling $TTS_SERVICE to 0 (the engine is started on demand)"
    af_run "${AWS[@]}" ecs update-service --cluster "$(af_cluster)" \
      --service "$TTS_SERVICE" --desired-count 0 >/dev/null
  fi
fi

# --- 5c) the inference engines (optional, ADR 0071) --------------------------
#
# Also BEFORE 30-ingress, which is handed this stack's EnginesSsmParam output. It imports
# 00-network and 20-platform only.
#
# ⚠️ It owns the cluster's capacity-provider associations, and that list is REPLACED rather
# than added to. Only one stack in a deployment may do that — take the measurement harness
# down first (deploy/aws/ecs/harness/probe-managed-instances.sh down).
if [ -n "${AF_STACK_ENGINES:-}" ]; then
  ENGINES_LLM_BEFORE=""; ENGINES_IMAGE_BEFORE=""
  if af_stack_exists "$AF_STACK_ENGINES"; then
    # Which engine services existed BEFORE this run. Asked here rather than after the deploy
    # because that is the only moment the answer is knowable, and it is what decides whether
    # a service may be scaled to 0 below: a role staged on this run is new even though the
    # stack is not (the two-pass stand-up makes that the normal case, and the image role can
    # be added to a deployment that has been running the llm role for months).
    ENGINES_LLM_BEFORE="$(af_stack_output "$AF_STACK_ENGINES" LlmServiceName)"
    ENGINES_IMAGE_BEFORE="$(af_stack_output "$AF_STACK_ENGINES" ImageServiceName)"
  fi
  af_read_params 60-engines
  # Derived, not trusted from a capture taken under other stack names — the same reasoning
  # as 50-tts: a mistyped namespace deploys cleanly and leaves the CP pointing at a name
  # that never resolves, and the engine then reads as permanently failing to start.
  af_param_override NetworkStackName "$AF_STACK_NETWORK"
  af_param_override PlatformStackName "$AF_STACK_PLATFORM"
  ns="$(af_read_one_param 20-platform ServiceConnectNamespace)"
  [ -z "$ns" ] || af_param_override ServiceConnectNamespace "$ns"

  # The engine's own API key (ADR 0071 decision 4d). Machine-generated with no human input,
  # so it is CREATED here rather than merely checked for like the login secrets: an operator
  # cannot usefully choose it, and a missing one would stop the task from starting with
  # "ResourceNotFoundException" from the exec role's SSM read — which reads as a broken
  # stack. Written only when absent, so a re-run never rotates a key the CP is holding.
  llm_key_param="$(af_read_one_param 60-engines LlmApiKeySsmParam)"
  : "${llm_key_param:=/af-ws/engine-llm-key}"
  if [ -n "$llm_key_param" ] && ! have_ssm "$llm_key_param"; then
    echo "    · creating SSM SecureString $llm_key_param (the engine's --api-key)"
    if [ "$AF_DRY" != 1 ]; then
      # Through a file, never `--value <secret>`: an argument is in /proc/<pid>/cmdline for
      # anything on the host to read, and it lands in any shell trace or command log that
      # happens to be on. The file is 0600 in a private temp dir and removed straight after.
      key_json="$(mktemp -d)/put.json"
      ( umask 077; printf '{"Name":"%s","Type":"SecureString","Value":"%s","Overwrite":false}\n' \
          "$llm_key_param" "$(head -c 32 /dev/urandom | base64 | tr -d '=+/' | cut -c1-40)" > "$key_json" )
      "${AWS[@]}" ssm put-parameter --cli-input-json "file://$key_json" >/dev/null
      rm -rf "$(dirname "$key_json")"
    fi
  fi

  # Retired when the Hugging Face token became a Console registration (ADR 0072 phase P5):
  # the stack creates the secret itself now. A capture taken before that still carries the
  # line, and `deploy` refuses a parameter the template does not declare.
  af_param_drop HfTokenSecretArn

  # The seed parameters, retired in ADR 0072 phase P6 — the catalogue is the declaration and
  # the panel is where a model is registered.
  #
  # 🔴 `<role>ModelS3Key` was not only a seed: until P6 it also decided whether the role's
  # SERVICE existed (`HasLlmModel`), so a capture that switched a role on by naming a key and
  # left `<role>Enabled` empty would come back from this stand-up with the role DELETED — a
  # plain stack update, silently. Translate it into the switch that decides that now, then
  # drop. Deployments updated by any other route need the same line by hand, which is what
  # the upgrade note in cfn/PARAMETERS-60-engines.md says.
  for af_role in Llm Image; do
    if [ -n "$(af_read_one_param 60-engines "${af_role}ModelS3Key")" ] \
       && [ -z "$(af_read_one_param 60-engines "${af_role}Enabled")" ]; then
      echo "    · ${af_role}Enabled=true (it was implied by ${af_role}ModelS3Key, retired in ADR 0072 P6)"
      af_param_override "${af_role}Enabled" true
    fi
  done
  af_param_drop LlmModelS3Key
  af_param_drop LlmModelIds
  af_param_drop LlmContextTokens
  af_param_drop LlmMaxOutputTokens
  af_param_drop ImageModelS3Key
  af_param_drop ImageModelIds

  # Retired in ADR 0083: the stable-diffusion.cpp engine is gone, and with it the two
  # parameters that only ever meant something for it. `deploy` refuses a parameter the
  # template does not declare, same as the seed parameters above.
  af_param_drop ImageImageTag
  af_param_drop ImageExtraArgs
  # 🔴 And the choice itself, dropped whatever it says. It was narrowed to `AllowedValues:
  # [comfy]` while `sdcpp` was being retired and then had no `!If` left to read it, so the
  # template declares it no more — and `deploy` refuses a key the template does not declare,
  # which makes `comfy` as fatal here as `sdcpp` was. The image role runs ComfyUI; nothing
  # chooses.
  af_param_drop ImageEngine

  # Retired in ADR 0075: the purchase option is not a switch on one provider any more, it is the
  # `buy` field of an offer against two providers that both stand. A capture taken before that
  # still carries the line, and `deploy` refuses a parameter the template does not declare.
  # 🔴 Dropping it is right for a STAND-UP (a new stack has no provider to collide with). An
  # existing stack sitting on SPOT needed a two-update migration to reach the ADR 0075 template
  # (which no release carries); to 0.20.0 it does not - ADR 0077 deletes every provider, so no
  # name is asked for twice.
  af_param_drop ImageCapacityOptionType

  # Retired in ADR 0077: the box is bought with EC2 Fleet from the offer's own type set, so the
  # Managed Instances requirement block has nothing left to describe. `<Role>StorageGiB` is NOT
  # in this list - it stays and now sizes the box's root volume, which is why a capture keeps
  # its value instead of falling back to the default.
  for af_role in Llm Image; do
    for af_key in AllowedInstanceTypes AcceleratorMemMinMiB VCpuMin VCpuMax MemMinMiB MemMaxMiB \
                  UseLocalStorage ScaleInAfter; do
      af_param_drop "${af_role}${af_key}"
    done
  done

  # ADR 0077 RE-MEANT one parameter instead of retiring it, which the drops above cannot express.
  # `<Role>OfferBudgetSec` used to bound "how long this offer may wait for a box before the next
  # one is tried"; the purchase answers in the call now, so it bounds "how long the box that WAS
  # bought may take to register with ECS". The old default of 180 was eight minutes of slack for
  # a wait that no longer exists and is thin for the one that does (the Control Plane's own
  # default is 300), so a capture still carrying the OLD DEFAULT is dropped and falls to the
  # template's new one. Any other value is left alone - a deliberate 180 cannot be told apart
  # from a stale one, which is why this says on stdout what it did.
  for af_role in Llm Image; do
    if [ "$(af_read_one_param 60-engines "${af_role}OfferBudgetSec")" = "180" ]; then
      echo "    · dropping ${af_role}OfferBudgetSec=180 (ADR 0077 re-meant it; taking the template's 300)"
      af_param_drop "${af_role}OfferBudgetSec"
    fi
  done

  echo "==> deploy $AF_STACK_ENGINES (60-engines)"
  if [ "$AF_DRY" = 1 ]; then
    echo "DRY: cloudformation deploy --stack-name $AF_STACK_ENGINES --template-file $CFN_DIR/60-engines.yaml \\"
    echo "     --parameter-overrides $(af_params_masked | tr '\n' ' ')"
  else
    af_cfn_deploy "$AF_STACK_ENGINES" "$CFN_DIR/60-engines.yaml" \
      --capabilities CAPABILITY_NAMED_IAM \
      --parameter-overrides ${AF_PARAMS[@]+"${AF_PARAMS[@]}"} \
      --no-fail-on-empty-changeset
  fi

  ENGINES_PARAM="$(af_stack_output "$AF_STACK_ENGINES" EnginesSsmParam)"
  ENGINES_LLM_SERVICE="$(af_stack_output "$AF_STACK_ENGINES" LlmServiceName)"
  ENGINES_IMAGE_SERVICE="$(af_stack_output "$AF_STACK_ENGINES" ImageServiceName)"

  # Same rule as the speech engine, and a costlier one to get wrong: CloudFormation starts a
  # new service at desired 1, and an idle g6.xlarge is $1.26/hour. Only when this run created
  # it, so a stand-up re-run cannot stop an engine somebody is waiting on.
  #
  # Both roles, tested per SERVICE rather than per stack: "-" is what the stack outputs for a
  # role with no model staged, so a role that appears in this run's outputs and not in the
  # ones read before the deploy is a service CloudFormation just created at desired 1. The
  # two-pass stand-up makes that the normal case for the first model, and adding the image
  # role to a deployment that has been running the llm role for months is the same shape.
  for pair in "$ENGINES_LLM_BEFORE|$ENGINES_LLM_SERVICE" "$ENGINES_IMAGE_BEFORE|$ENGINES_IMAGE_SERVICE"; do
    before="${pair%%|*}"; now="${pair#*|}"
    case "$now" in ""|"-") continue ;; esac
    case "$before" in ""|"-") ;; *) continue ;; esac
    echo "    · scaling $now to 0 (the engine is started on demand)"
    af_run "${AWS[@]}" ecs update-service --cluster "$(af_cluster)" \
      --service "$now" --desired-count 0 >/dev/null
  done
fi

# --- 6) ingress (parameters holding physical IDs get the new outputs) --------
af_read_params 30-ingress
wire_stack_names 30-ingress.yaml
af_param_override ImageTag "$TAG"
# EFS backup state for the Console's warning: the same verdict update.sh reaches (vault AND a
# plan selecting the file system), read from the data stack this run just deployed. A failed
# or unevaluable read gives no marker and nothing is overridden, so it can neither raise nor
# clear the warning.
# The capture's EfsBackup is a snapshot of a derived fact, not an input: drop it, or an unknown
# verdict would still pass the stale value and overwrite what update.sh recorded since.
af_param_drop EfsBackup
if [ "$AF_DRY" != 1 ]; then
  af_efs_backup_check "$AF_STACK_DATA" "$AF_PROFILE" "$AF_REGION"
  data_marker="$(af_efs_backup_marker "$AF_EFS_BACKUP_VERDICT" || true)"
  [ -z "$data_marker" ] || af_param_override EfsBackup "$data_marker"
fi
# Speech: pass the engine's real service name and DNS name, or nothing at all. Read from
# the stack's outputs rather than the capture for the same reason as the launch template —
# a rebuilt stack produces new values, and a stale one here is a CP that drives a service
# that no longer exists.
if [ -n "$AF_STACK_TTS" ]; then
  [ -z "${TTS_SERVICE:-}" ] || af_param_override TtsEcsService "$TTS_SERVICE"
  [ -z "${TTS_URL:-}" ] || af_param_override VoicevoxUrl "$TTS_URL"
fi
# Engines: one parameter, the SSM name the CP reads its engine table from (ADR 0071
# decision 8).
if [ -n "${AF_STACK_ENGINES:-}" ]; then
  [ -z "${ENGINES_PARAM:-}" ] || af_param_override EnginesSsmParam "$ENGINES_PARAM"
fi
# A flag has to move the value that is actually passed, not just what gets checked. Forget
# this and `--cp-arch arm64` becomes the worst kind of success: it verifies that arm64
# would work and then builds x86_64 (measured — the CP that came up had runtimePlatform
# x86_64). Some captures have no CpArch line at all, so the override has to add it.
af_param_override CpArch "$CP_ARCH"
# Workspace subnets (#2716): a rebuilt 00-network has new subnet ids, so the output, never the
# capture. A network stack without the output passes nothing (workspaces in the private subnets).
# What comes out empty here while a live 30-ingress still holds a value is cleared after its
# deploy (ING_CLEAR, af_cfn_clear_params): leaving it out keeps the old value, and passing it
# empty did not clear it in the #2763 rehearsal. So these reads must not swallow a failure.
ING_CLEAR=()
network_output() {  # <output>
  af_stack_output_strict "$AF_STACK_NETWORK" "$1" || {
    echo "ERROR: could not read the $1 output of $AF_STACK_NETWORK; stopping so that a transient" >&2
    echo "       failure cannot clear it on $AF_STACK_INGRESS. Re-run." >&2
    exit 1
  }
}
af_param_drop WorkspaceSubnets
if [ "$AF_DRY" != 1 ]; then
  ws_subnets="$(network_output WorkspaceSubnets)"
  if [ -n "$ws_subnets" ]; then af_param_override WorkspaceSubnets "$ws_subnets"; else ING_CLEAR+=(WorkspaceSubnets); fi
fi
# The egress gateway's proxy address and token secret (EgressRoute=gateway): outputs, never the
# capture (a rebuilt network has a new interface and a new secret). Empty = no gateway.
af_param_drop EgressProxyAddr
af_param_drop EgressTokenSecretArn
if [ "$AF_DRY" != 1 ]; then
  eg_secret="$(network_output EgressTokenSecretArn)"
  [ -n "$eg_secret" ] || ING_CLEAR+=(EgressProxyAddr EgressTokenSecretArn)
  if [ -n "$eg_secret" ]; then
    af_param_override EgressProxyAddr "$(af_stack_output "$AF_STACK_NETWORK" EgressProxyAddr)"
    af_param_override EgressTokenSecretArn "$eg_secret"
    echo "WARNING: $AF_STACK_NETWORK runs the egress gateway (EgressRoute=gateway). Workspaces egress" >&2
    echo "         from its own address, not the NAT gateway's (#2728)." >&2
  fi
fi
# The egress archive bucket (#2732): the data stack's output, never the capture. Empty = off.
af_param_override EgressArchiveBucket "${AF_ARCHIVE_BUCKET:-}"
[ "$AF_DRY" = 1 ] || [ -n "${AF_ARCHIVE_BUCKET:-}" ] || ING_CLEAR+=(EgressArchiveBucket)
if [ -n "$AF_STACK_POOL" ] && [ "$AF_DRY" != 1 ]; then
  lt="$(af_stack_output "$AF_STACK_POOL" SlotLaunchTemplateId)"
  ami="$(af_stack_output "$AF_STACK_POOL" SlotAmiIdArm64)"
  [ -n "$lt" ] || { echo "ERROR: $AF_STACK_POOL has no SlotLaunchTemplateId output" >&2; exit 1; }
  echo "==> slot launch template: $lt${ami:+ / arm64 ami $ami}"
  af_param_override Ec2SlotLaunchTemplate "$lt"
  # Never override with an empty value. The arm64 AMI does not necessarily come from the
  # pool layer: deployments exist where it is passed straight to 30 (40's SlotAmiIdArm64
  # is empty while 30's Ec2SlotAmiArm64 holds an ami-…). Overwriting with an empty value
  # leaves a declared arm64 class with no arm64 AMI, and the CP refuses to start
  # (runtime_ecs_ec2_pool.go: "refuses to start when a declared arm64 class has no launch
  # template to run on"). Keep the captured value instead.
  if [ -n "$ami" ]; then
    af_param_override Ec2SlotAmiArm64 "$ami"
  else
    echo "    · $AF_STACK_POOL outputs no arm64 AMI — keeping the captured Ec2SlotAmiArm64"
  fi
fi
echo "==> deploy $AF_STACK_INGRESS (30-ingress)"
if [ "$AF_DRY" = 1 ]; then
  echo "DRY: cloudformation deploy --stack-name $AF_STACK_INGRESS --template-file $CFN_DIR/30-ingress.yaml --capabilities CAPABILITY_NAMED_IAM \\"
  echo "     --parameter-overrides $(af_params_masked | tr '\n' ' ')"
else
  af_cfn_deploy "$AF_STACK_INGRESS" "$CFN_DIR/30-ingress.yaml" \
    --capabilities CAPABILITY_NAMED_IAM \
    --parameter-overrides ${AF_PARAMS[@]+"${AF_PARAMS[@]}"} \
    --no-fail-on-empty-changeset
  if [ ${#ING_CLEAR[@]} -gt 0 ]; then
    af_cfn_clear_params "$AF_STACK_INGRESS" CAPABILITY_NAMED_IAM "${ING_CLEAR[@]}"
  fi
fi

# --- 7) did it come up? ------------------------------------------------------
URL="$(af_stack_output "$AF_STACK_INGRESS" Url)"
if [ "$AF_DRY" != 1 ]; then
  echo "==> healthz"
  for _ in $(seq 1 30); do
    code="$(curl -s -o /dev/null -w '%{http_code}' "https://$AF_FQDN/healthz" || true)"
    [ "$code" = 200 ] && { echo "    ✓ https://$AF_FQDN/healthz 200"; break; }
    sleep 10
  done
  [ "${code:-}" = 200 ] || cat >&2 <<EOF
⚠️  /healthz is not returning 200 yet. Most likely, in order:
    - ACM DNS validation and DNS propagation (a few minutes the first time)
    - the CP task cannot be placed (CpArch vs the image architecture — unlikely if the check above passed)
    - the CP is stuck at startup: aws logs tail /af/$AF_STACK_INGRESS/cp --follow
EOF
  # The egress gateway refuses every workspace connection until its agent has a first policy,
  # which it can only fetch from the CP that just came up.
  if [ -n "${eg_secret:-}" ]; then
    echo "==> egress gateway"
    if af_gateway_wait "$AF_STACK_NETWORK" ready; then
      echo "    ✓ interface attached, Squid and the agent running, first policy applied"
    else
      echo "⚠️  the egress gateway is not ready: workspaces have no egress until it is." >&2
      echo "    On the instance: /var/log/af-egress-gateway.log, journalctl -u af-egress-agent (guide/operate/aws-ecs/egress-gateway.md)." >&2
    fi
  fi
fi

cat <<EOF

==> up: ${URL:-https://$AF_FQDN}  (ImageTag=$TAG)
    what matters next:
      - there is no golden yet. A new user's first launch is merely slow, not broken (the CP bakes one itself)
      - the cost allocation tags are not discovered by AWS until one Workspace has been raised (guide/operate/aws-ecs/install.md, "Split spend per member")
      - for a dev deployment update with deploy/aws/ecs/dev-deploy.sh from now on; for a release, update.sh
EOF
