#!/usr/bin/env bash
# Stub end-to-end test for the deployment lifecycle scripts
# (standup.sh / teardown.sh / pause.sh — docs/log/73).
#
# It uses neither real AWS nor docker. Fake `aws` / `crane` / `curl` on PATH record the
# calls and pin down their order. What is guarded here is not "things get deleted" but the
# order in which they get deleted — every breakage actually measured was an ordering one:
#
#   - start cleaning up before stopping the CP and the running CP recreates what you delete
#   - terminating a slot does not remove its home EBS volume (that needs a separate delete)
#   - delete the stacks all at once and, while an importer is still around, the exporting
#     stack's deletion is cancelled silently, leaving the wait loop spinning while you
#     believe it was deleted
#   - on the way up, the image has to go in after 20 (which creates the ECR) and the pool
#     has to be created before 30, whose parameters must receive that launch template's new
#     physical ID, or the slots never come up again
#
# And the last case is a test for doing nothing: a teardown without `--yes` must not emit a
# single write.
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
ECS="$ROOT/deploy/aws/ecs"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
STUB="$WORK/bin"; LOG="$WORK/calls.log"
mkdir -p "$STUB"

# --- fake capture (standing in for what capture-env.sh writes). Named <profile>.<region>. ---
export AF_DEPLOY_STATE_DIR="$WORK/state"
STATE="$AF_DEPLOY_STATE_DIR/p.ap-northeast-1.t-ingress"
mkdir -p "$STATE/params"
cat > "$STATE/env" <<'EOF'
AF_FQDN=af.example.test
AF_STACK_NETWORK=t-network
AF_STACK_DATA=t-data
AF_STACK_PLATFORM=t-platform
AF_STACK_POOL=t-pool
AF_STACK_INGRESS=t-ingress
AF_WS_RUNTIME=ecs-ec2
AF_PERSISTENCE=delete
AF_IMAGE_TAG=9.9.9-dev-test
AF_DEV_DEPLOY=1
EOF
# A second one: a deployment with Persistence=retain (profile p2). The retain path can only
# be walked here.
STATE2="$AF_DEPLOY_STATE_DIR/p2.ap-northeast-1.t-ingress"
mkdir -p "$STATE2/params"
sed 's/^AF_PERSISTENCE=delete$/AF_PERSISTENCE=retain/' "$STATE/env" > "$STATE2/env" 2>/dev/null || true

echo "VpcCidr=10.20.0.0/16"       > "$STATE/params/00-network"
echo "Persistence=delete"         > "$STATE/params/10-data"
echo "NetworkStackName=t-network" > "$STATE/params/20-platform"
echo "SlotRootVolumeGiB=100"      > "$STATE/params/40-ec2-pool"
cat > "$STATE/params/30-ingress" <<'EOF'
Fqdn=af.example.test
HostedZoneId=ZTEST
SsmPrefix=/af-cp
GoogleClientId=gid
ImageTag=0.0.0-old
Ec2SlotLaunchTemplate=lt-OLD
Ec2SlotAmiArm64=
CpArch=x86_64
BitbucketOauthKey=must-not-be-printed
EOF
cp -a "$STATE/params/." "$STATE2/params/"
sed -i 's/^AF_PERSISTENCE=delete$/AF_PERSISTENCE=retain/' "$STATE2/env"

# A third one (profile p3): the same deployment with speech opted in (ADR 0070). Note what
# opts it in — the presence of params/50-tts, with no AF_STACK_TTS in the env. That is the
# path a deployment turning speech on for the FIRST time takes, and the one where a wrong
# default stack name would go unnoticed.
STATE3="$AF_DEPLOY_STATE_DIR/p3.ap-northeast-1.t-ingress"
mkdir -p "$STATE3/params"
cp -a "$STATE/params/." "$STATE3/params/"
cp "$STATE/env" "$STATE3/env"
echo "ServiceConnectNamespace=af.internal" > "$STATE3/params/50-tts"

# A fourth (profile p4): self-hosted inference opted in (ADR 0071), the same way — the
# presence of params/60-engines, with no AF_STACK_ENGINES in the env.
STATE4="$AF_DEPLOY_STATE_DIR/p4.ap-northeast-1.t-ingress"
mkdir -p "$STATE4/params"
cp -a "$STATE/params/." "$STATE4/params/"
cp "$STATE/env" "$STATE4/env"
printf 'ServiceConnectNamespace=af.internal\nLlmEnabled=true\nImageEnabled=true\n' > "$STATE4/params/60-engines"

# A fifth (profile p5): a data stack name one character past what its EFS backup vault name
# leaves room for (37), and retain only in params/10-data — the value the deploy passes —
# while the recorded persistence still says delete.
STATE5="$AF_DEPLOY_STATE_DIR/p5.ap-northeast-1.t-ingress"
mkdir -p "$STATE5/params"
cp -a "$STATE/params/." "$STATE5/params/"
sed -e 's/^AF_PERSISTENCE=delete$/AF_PERSISTENCE=retain/' \
    -e 's/^AF_STACK_DATA=t-data$/AF_STACK_DATA=t-data-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/' "$STATE/env" > "$STATE5/env"
echo "Persistence=retain" > "$STATE5/params/10-data"

export AF_TAG_GRACE_SEC=0   # pause.sh --up waits this long after clearing the af-paused tag
# The egress gateway's polls (readiness, drain, Workspace tasks): no sleeping in between.
export AF_GATEWAY_POLL_SEC=0

# --- fake aws. Answers queries in the same shape the real one does ----------
cat > "$STUB/aws" <<'FAKE'
#!/usr/bin/env bash
[ -n "${STUB_INNER:-}" ] || echo "aws $*" >> "$STUB_LOG"
args="$*"
# The network stack is gone once its deletion was waited for (STUB_NETWORK_GONE=1: from the start,
# a re-run). STUB_NET_RECHECK_FAIL=1: reading it then is throttled, which is not "gone".
if [[ "$args" == *"cloudformation describe-stacks --stack-name t-network"* ]]; then
  if [ "${STUB_NETWORK_GONE:-0}" = 1 ] || grep -q "cloudformation wait stack-delete-complete --stack-name t-network" "$STUB_LOG"; then
    [ "${STUB_NET_RECHECK_FAIL:-0}" != 1 ] || [ "${STUB_NETWORK_GONE:-0}" = 1 ] || { echo "An error occurred (Throttling) when calling the DescribeStacks operation: Rate exceeded" >&2; exit 254; }
    echo "An error occurred (ValidationError) when calling the DescribeStacks operation: Stack with id t-network does not exist" >&2; exit 254
  fi
fi
# A stack's status (af_stack_status) follows the stack's existence as the plain describe-stacks
# below answers it, and a stack that is not there fails the way the real CLI does: absence is
# only ever read from that message. STUB_STACK_STATUS=<stack>=<status> sets one stack's status.
if [ -z "${STUB_INNER:-}" ] && [[ "$args" == *"cloudformation describe-stacks --stack-name "*" --query Stacks[0].StackStatus --output text" ]]; then
  sfx=" --query Stacks[0].StackStatus --output text"; base="${args%"$sfx"}"
  # shellcheck disable=SC2086 # the arguments are words without spaces
  if STUB_INNER=1 "$0" $base > /dev/null 2>&1; then
    name="${base##* }"
    # STUB_NET_RACE=<file>: t-network is complete when first read and being updated from then on.
    if [ -n "${STUB_NET_RACE:-}" ] && [ "$name" = t-network ]; then
      if [ ! -e "$STUB_NET_RACE" ]; then : > "$STUB_NET_RACE"; echo CREATE_COMPLETE; else echo UPDATE_IN_PROGRESS; fi
      exit 0
    fi
    case "${STUB_STACK_STATUS:-}" in "$name="*) echo "${STUB_STACK_STATUS#*=}" ;; *) echo CREATE_COMPLETE ;; esac
    exit 0
  fi
  echo "An error occurred (ValidationError) when calling the DescribeStacks operation: Stack with id ${base##* } does not exist" >&2
  exit 254
fi
# The CP is gone for the stub once its desired 0 was written and, with STUB_CP_TASK=stopping(-stopped),
# its task has been read as STOPPED: late resources appear only then.
cp_gone() {
  grep -q "af-t-ingress-cp --desired-count 0" "$STUB_LOG" || return 1
  case "${STUB_CP_TASK:-none}" in stopping|stopping-stopped) ;; *) return 0 ;; esac
  [ "$(grep -c "describe-tasks.*cptask1.*lastStatus" "$STUB_LOG")" -ge 2 ]
}
# af_cfn_clear_params (env.sh) reads every value back after its change set. A stack's live value
# is "None" once such a change set ran on it, unless STUB_CLEAR_STICKS=1 (CloudFormation kept
# the value, the way `deploy --parameter-overrides Key=` did in the #2763 rehearsal), and
# STUB_READBACK_FAIL=1 makes the read after it fail (Throttling) instead.
live() { # live <stack> <value>
  if grep -q "execute-change-set --stack-name $1 --change-set-name af-clear-" "$STUB_LOG"; then
    [ "${STUB_READBACK_FAIL:-0}" = 1 ] && { echo "An error occurred (Throttling)" >&2; exit 254; }
  fi
  if [ "${STUB_CLEAR_STICKS:-0}" != 1 ] && grep -q "execute-change-set --stack-name $1 --change-set-name af-clear-" "$STUB_LOG"; then
    echo None
  else
    echo "$2"
  fi
}
# One Parameter of describe-stacks / describe-change-set as the CLI prints it (--output json):
# jparam <key> <ParameterValue as JSON> [UsePreviousValue] [ResolvedValue as JSON]. Called once
# per parameter; the list brackets come from jparam_open / jparam_close in extra_params.
JP_N=0
jparam() {
  [ "$JP_N" = 0 ] && echo "["; [ "$JP_N" -gt 0 ] && echo "    ,"
  JP_N=$((JP_N + 1))
  echo "    {"
  echo "        \"ParameterKey\": \"$1\","
  [ -n "${3:-}" ] && echo "        \"UsePreviousValue\": $3,"
  [ -n "${4:-}" ] && echo "        \"ResolvedValue\": $4,"
  echo "        \"ParameterValue\": $2"
  echo "    }"
}
# Extra parameters, by knob: STUB_PW (NoEcho AdminPassword: prev | mask), STUB_SSM (SSM-typed
# GatewayAmiId: same | changed | missing), STUB_NONE (live-none | cs-none: the string "None"
# against empty), STUB_SPECIAL=1 (a value with spaces | ( ) , and an equal resolved value).
# They are in the stack's key list too, so the change set built by the script names them.
extra_params() { # extra_params live|cs
  local side="$1"
  case "${STUB_PW:-}" in
    prev) [ "$side" = cs ] && jparam AdminPassword '"****"' true || jparam AdminPassword '"****"' ;;
    mask) [ "$side" = cs ] && jparam AdminPassword '"****"' false || jparam AdminPassword '"****"' ;;
  esac
  if [ -n "${STUB_SSM:-}" ]; then
    if [ "$side" = live ]; then jparam GatewayAmiId '"/aws/service/ami"' "" '"ami-111"'
    else case "$STUB_SSM" in
      same) jparam GatewayAmiId '"/aws/service/ami"' true '"ami-111"' ;;
      plain-changed) jparam GatewayAmiId '"/aws/service/ami"' false '"ami-222"' ;;
      changed) jparam GatewayAmiId '"/aws/service/ami"' true '"ami-222"' ;;
      missing) jparam GatewayAmiId '"/aws/service/ami"' true ;;
    esac; fi
  fi
  if [ "${STUB_SECRET_DIFF:-0}" = 1 ]; then
    if [ "$side" = cs ]; then jparam BitbucketOauthKey '"REVIEW_NEW_SECRET"' false '"REVIEW_NEW_SECRET"'
    else jparam BitbucketOauthKey '"REVIEW_OLD_SECRET"' "" '"REVIEW_OLD_SECRET"'; fi
  fi
  case "${STUB_NONE:-}" in
    live-none) [ "$side" = cs ] && jparam Foo '""' false || jparam Foo '"None"' ;;
    cs-none) [ "$side" = cs ] && jparam Foo '"None"' false || jparam Foo '""' ;;
  esac
  if [ "${STUB_SPECIAL:-0}" = 1 ]; then
    jparam Ec2SlotTypes '"standard|Standard (Intel)|x86_64|m7i.large:8192:2,b"' false '"standard|Standard (Intel)|x86_64|m7i.large:8192:2,b"'
  fi
  [ "$JP_N" = 0 ] && echo "[" ; echo "]"
}
case "$args" in
  *"sts get-caller-identity"*) echo "123456789012" ;;
  # case 8 (a first build): the default ingress stack does not exist yet, so nothing is live and
  # standup.sh reads its parameters from --params-dir. Every other stack answers "exists", as it
  # does everywhere else in this file.
  # It exists from the moment its deploy was issued (standup.sh reads parameters back after it).
  *"cloudformation describe-stacks --stack-name af-ecs-ingress")
    [ "${STUB_INGRESS_EXISTS:-0}" = 1 ] || grep -q "cloudformation deploy --stack-name af-ecs-ingress" "$STUB_LOG" || exit 1 ;;
  # The Default of the template the stack runs, before the ParameterKey branches below match its query (JSON: null = no Default). STUB_LIVE_DEFAULT unset
  # is "", none is no Default, anything else that value.
  *"cloudformation get-template-summary"*)
    case "${STUB_LIVE_DEFAULT-}" in "") echo '""' ;; none) echo null ;; blank) echo '" "' ;; *) echo "\"$STUB_LIVE_DEFAULT\"" ;; esac ;;
  # STUB_POOL_DEPLOY_FAIL=1: the slot pool's stack update fails (a rollback, a refused
  # capability). update.sh must then leave 20-platform untouched.
  *"cloudformation deploy --stack-name t-pool"*)
    if [ "${STUB_POOL_DEPLOY_FAIL:-0}" = 1 ]; then
      echo "Failed to create/update the stack. Status: UPDATE_ROLLBACK_COMPLETE" >&2; exit 255
    fi ;;
  # STUB_ENGINES_DEPLOY_FAIL=1: the 60-engines update fails and rolls back (#3555: its Cloud Map
  # services had vanished). update.sh must still reach 30-ingress, then exit non-zero.
  *"cloudformation deploy --stack-name af-ecs-engines"*)
    if [ "${STUB_ENGINES_DEPLOY_FAIL:-0}" = 1 ]; then
      echo "Failed to create/update the stack. Status: UPDATE_ROLLBACK_COMPLETE" >&2; exit 255
    fi ;;
  *"cloudformation deploy --stack-name af-ecs-tts"*)
    if [ "${STUB_TTS_DEPLOY_FAIL:-0}" = 1 ]; then
      echo "Failed to create/update the stack. Status: UPDATE_ROLLBACK_COMPLETE" >&2; exit 255
    fi ;;
  *"cloudformation list-exports"*"SlotLaunchTemplateId"*)
    case "${STUB_POOL_EXPORT:-ok}" in
      fail) echo "An error occurred (AccessDenied) when calling the ListExports operation" >&2; exit 254 ;;
      none) echo "" ;;
      *)    echo "t-pool-SlotLaunchTemplateId" ;;
    esac ;;
  # How update.sh finds the engine stack: the ingress stack's EnginesSsmParam, then the export
  # that carries the same value. Answer the generic list-exports here and update.sh never sees
  # an engine stack at all, so the P6 gate below cannot be tested. Behind a flag because
  # standup.sh reads the same pair: resolve an engine stack for a profile whose capture has no
  # params/60-engines and its preflight refuses to build at all.
  *"cloudformation list-exports"*"EnginesSsmParam"*)
    [ "${STUB_ENGINES_LIVE:-0}" = 1 ] && echo "af-ecs-engines-EnginesSsmParam" || echo "" ;;
  # How update.sh finds the speech stack: the export whose value is 30-ingress's VoicevoxUrl.
  *"cloudformation list-exports"*"-VoicevoxUrl"*)
    [ "${STUB_TTS_LIVE:-0}" = 1 ] && echo "af-ecs-tts-VoicevoxUrl" || echo "" ;;
  *"cloudformation list-exports"*) echo "t-cluster" ;;
  # The EFS backup facts efs-backup-check.sh reads. STUB_VAULT: unset = a data stack without the
  # vault output (pre-0.26.0), ok = vault and a plan selecting fs-1, noplan = vault but the
  # plan selects another file system, fail = every one of these reads errors.
  *"Outputs[?OutputKey=='EfsBackupVaultName']"*)
    case "${STUB_VAULT:-}" in fail) exit 1 ;; ok|noplan) echo "t-data-efs-1" ;; *) echo "None" ;; esac ;;
  # The network stack's identity: STUB_NET_ID, as a stack built later has another one.
  *"describe-stacks --stack-name t-network"*"Stacks[0].StackId"*)
    [ "${STUB_NET_ID_FAIL:-0}" != 1 ] || { echo "An error occurred (Throttling) when calling the DescribeStacks operation: Rate exceeded" >&2; exit 254; }
    echo "${STUB_NET_ID:-arn:aws:cloudformation:ap-northeast-1:111122223333:stack/t-network/net-1}" ;;
  *"Stacks[0].StackId"*) echo "arn:aws:cloudformation:ap-northeast-1:111122223333:stack/t-data/u" ;;
  *"logical-resource-id EfsBackupPlan"*) echo "plan-1" ;;
  *"backup list-backup-selections"*) echo "sel-1" ;;
  *"backup get-backup-selection"*"length(NotResources"*) printf '0\t0\t0\n' ;;
  *"backup get-backup-selection"*"BackupSelection.Resources"*)
    [ "${STUB_VAULT:-}" = noplan ] && echo "arn:aws:elasticfilesystem:ap-northeast-1:111122223333:file-system/fs-other" \
      || printf 'arn:aws:elasticfilesystem:ap-northeast-1:111122223333:file-system/fs-1\tarn:aws:elasticfilesystem:ap-northeast-1:111122223333:file-system/fs-cp\n' ;;
  # 00-network's GatewayEni (EgressRoute=gateway), before the database lookup below.
  *"logical-resource-id GatewayEni"*) echo "eni-gw" ;;
  *"--profile p2"*"describe-stack-resource"*) echo "t-db" ;;
  *"describe-stack-resource"*) echo "None" ;;
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='EfsId']"*) [ "${STUB_NO_EFS_ID:-0}" = 1 ] || echo "fs-1" ;;
  # 10-data's HomeOpsEfsRoleArn (EFS file-system policy). STUB_NO_HOME_ROLE=1 = a data stack older than it.
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='HomeOpsEfsRoleArn']"*)
    [ "${STUB_NO_HOME_ROLE:-0}" = 1 ] || echo "arn:aws:iam::111122223333:role/t-data-HomeOpsEfsRole-X" ;;
  # 10-data's HomeOpsSgId / EfsSgId (#3903). STUB_NO_HOME_SG=1 = a data stack older than them.
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='HomeOpsSgId']"*)
    [ "${STUB_NO_HOME_SG:-0}" = 1 ] || echo "sg-homeops" ;;
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='EfsSgId']"*)
    [ "${STUB_NO_HOME_SG:-0}" = 1 ] || echo "sg-efs" ;;
  # 10-data's CpDataEfsId (the CP's own data root, #4089). STUB_NO_CP_DATA=1 = a data stack older than it.
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='CpDataEfsId']"*)
    [ "${STUB_NO_CP_DATA:-0}" = 1 ] || echo "fs-cp" ;;
  # 00-network's workspace subnets (#2716). Unset = a network stack older than them.
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='WorkspaceSubnets']"*)
    [ "${STUB_WS_SUBNETS_FAIL:-0}" = 1 ] && { echo "An error occurred (Throttling)" >&2; exit 254; }
    echo "${STUB_WS_SUBNETS:-None}" ;;
  # 00-network's egress gateway outputs (EgressRoute=gateway, #2717). Unset = nat-gateway.
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='EgressProxyAddr']"*) echo "${STUB_EGRESS_ADDR:-None}" ;;
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='EgressTokenSecretArn']"*) echo "${STUB_EGRESS_SECRET:-None}" ;;
  # 10-data's egress archive bucket (#2732). Unset = no bucket.
  # STUB_ARCHIVE_FAIL=1: the read itself fails (network, permissions), unlike an absent output.
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='EgressArchiveBucket']"*)
    [ "${STUB_ARCHIVE_FAIL:-0}" = 1 ] && { echo "An error occurred (Throttling)" >&2; exit 254; }
    echo "${STUB_ARCHIVE:-None}" ;;
  # The retained archive bucket after a teardown: present only when the case says so.
  *"s3api head-bucket"*) [ "${STUB_BUCKET_EXISTS:-0}" = 1 ] || exit 254 ;;
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='SlotLaunchTemplateId']"*) echo "${STUB_POOL_LT_OUTPUT:-lt-NEW}" ;;
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='CfnTemplatesBucket']"*) echo "t-cfn-bucket" ;;
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='SlotAmiIdArm64']"*) echo "None" ;;
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='Url']"*) echo "https://af.example.test" ;;
  # --- the speech-engine stack (50-tts). Its existence probe must be able to say "no":
  # standup scales a NEWLY CREATED service to 0 and must leave an existing one alone, so a
  # fake that always answers "the stack is there" would make that branch untestable.
  *"cloudformation describe-stacks --stack-name af-ecs-tts") [ "${STUB_TTS_EXISTS:-0}" = 1 ] || exit 1 ;;
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='TtsEcsService']"*) echo "af-af-ecs-tts-voicevox" ;;
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='VoicevoxUrl']"*) echo "http://voicevox.af.internal:50021" ;;
  *"ParameterKey=='EngineImageTag'"*) echo "cpu-ubuntu24.04-0.25.2" ;;
  # --- the inference-engine stack (60-engines, ADR 0071). Same shape as 50-tts above: the
  # existence probe has to be able to say "no", or the "scale a NEWLY created service to 0"
  # branch cannot be tested — and an engine left at desired 1 is $1.26/hour, ten times the
  # speech engine's.
  *"cloudformation describe-stacks --stack-name af-ecs-engines") [ "${STUB_ENGINES_EXISTS:-0}" = 1 ] || exit 1 ;;
  # STUB_PLATFORM_ABSENT=1: no 20-platform stack in this region yet (a first build).
  *"cloudformation describe-stacks --stack-name af-ecs-platform") [ "${STUB_PLATFORM_ABSENT:-0}" = 1 ] && exit 1; echo "STACK" ;;
  # ADR 0083's migration guard (update.sh, before touching 20-platform): whether the LIVE
  # 60-engines stack still imports the export 20-platform's new template drops. Default "no
  # importer" is the state every deployment reaches once its own 60-engines has been updated
  # once; the flag simulates a deployment still on the pre-ADR-0083 template.
  *"cloudformation list-imports"*"EcrSdcppUri"*)
    [ "${STUB_ENGINES_IMPORTS_SDCPP:-0}" = 1 ] && echo "af-ecs-engines" || echo "None" ;;
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='EnginesSsmParam']"*) echo "/af-ws/engines" ;;
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='LlmServiceName']"*) echo "af-af-ecs-engines-llm" ;;
  *"cloudformation describe-stacks"*"Outputs[?OutputKey=='ImageServiceName']"*) echo "af-af-ecs-engines-image" ;;
  *"ParameterKey=='LlmImageTag'"*) echo "server-cuda" ;;
  # The engine tools tag the LIVE stack asks for. Settable to empty on purpose: that is the
  # state of every stack on the update that INTRODUCES the parameter, and then the value the
  # stack is about to take is cfn/60-engines.yaml's own Default. The default answer here is a
  # tag that is NEITHER the template's Default nor the stale one 3i-7 repairs, so the ordinary
  # cases below show the LIVE value being honoured rather than agreeing by coincidence.
  *"ParameterKey=='EngineToolsImageTag'"*) echo "${STUB_ET_WANT-2026-09-16}" ;;
  # The ComfyUI tag the LIVE stack asks for. The default answer is a tag no template ever
  # shipped, i.e. somebody's choice, which update.sh must leave alone; 3i-9 sets the stale one.
  *"ParameterKey=='ImageComfyImageTag'"*) echo "${STUB_COMFY_WANT-v0.36.0}" ;;
  *"ParameterKey=='LlmApiKeySsmParam'"*) echo "/af-ws/engine-llm-key" ;;
  # `<Role>OfferBudgetSec` on the LIVE stack. 180 is the OLD meaning's default (a per-offer
  # purchase clock); since ADR 0077 the parameter bounds the box's ECS registration instead and
  # the template's default is 300. The flag has to be able to say "already 300", or the branch
  # that leaves a migrated deployment alone cannot be tested.
  *"ParameterKey=='LlmOfferBudgetSec'"*|*"ParameterKey=='ImageOfferBudgetSec'"*)
    [ "${STUB_ENGINES_OLD_BUDGET:-0}" = 1 ] && echo "180" || echo "300" ;;
  *"ParameterKey=='EnginesSsmParam'"*)
    [ "${STUB_ENGINES_LIVE:-0}" = 1 ] && echo "/af-ws/engines" || echo "" ;;
  # A LIVE engine stack from before ADR 0072 P6: both roles were switched on by naming a model
  # key, and `<Role>Enabled` was never set. This is the state the production deployment was
  # measured in on 2026-09-11, and the one an update silently deletes both roles from.
  # STUB_ENGINES_PRE_P6 unset = a stack already through P6: the key is not a parameter any more.
  # STUB_ENGINES_IMAGE_ON = a stack through P6 that runs the image role, i.e. one that pulls
  # af-comfyui. Left unset the role is off (or implied by a pre-P6 key, as above).
  *"ParameterKey=='LlmEnabled'"*) echo "" ;;
  *"ParameterKey=='ImageEnabled'"*) [ "${STUB_ENGINES_IMAGE_ON:-0}" = 1 ] && echo "true" || echo "" ;;
  *"ParameterKey=='LlmModelS3Key'"*)
    [ "${STUB_ENGINES_PRE_P6:-0}" = 1 ] && echo "llm/model.gguf" || echo "" ;;
  *"ParameterKey=='ImageModelS3Key'"*)
    [ "${STUB_ENGINES_PRE_P6:-0}" = 1 ] && echo "image/checkpoints/sd_xl_base_1.0.safetensors" || echo "" ;;
  # For capture-env.sh: the parameter and output listings (join form). NatEipAllocationId
  # reproduces exactly the shape that was hit for real — empty as a parameter, but with a
  # real value in the outputs.
  # The stack name appears before --query. Get the glob order wrong and everything falls
  # through to the catch-all branch below, and the test lies in the shape of "nothing
  # happens".
  # The egress gateway's address (#2728) has the same shape: created by the stack, so empty as
  # parameters and real in the outputs.
  # teardown.sh: the NAT gateway's Elastic IP (the network stack's output). Opt-in: STUB_NAT_EIP
  # = owned | foreign | gone | denied makes 00-network name eipalloc-REAL; STUB_NAT_OUT=none hides
  # the output (the stack is gone and only the capture names it).
  *"t-network"*"Outputs[?OutputKey=='NatEipAllocationId']"*)
    if [ "${STUB_NAT_OUT:-}" = error ]; then echo "An error occurred (Throttling) when calling the DescribeStacks operation" >&2; exit 254; fi
    if [ -n "${STUB_NAT_EIP:-}" ] && [ "${STUB_NAT_OUT:-}" != none ]; then echo eipalloc-REAL; else echo ""; fi ;;
  *"t-network"*"Parameters[].join"*) printf 'VpcCidr=10.20.0.0/16\nNatEipAllocationId=\nGatewayEipAllocationId=\nGatewayEipAddress=\n' ;;
  *"t-network"*"Outputs[].join"*)    printf 'NatEipAllocationId=eipalloc-REAL\nVpcId=vpc-1\nGatewayEipAllocationId=eipalloc-GW\nGatewayEipAddress=203.0.113.7\n' ;;
  *"Parameters[].join"*)             printf 'Fqdn=af.example.test\n' ;;
  *"Outputs[].join"*)                printf '\n' ;;
  # pause.sh: whether 00-network's NAT gateway is on, and whether 10-data carries the re-stop Lambda.
  *"ParameterKey=='NatEnabled'"*) echo "${STUB_NAT_ENABLED:-true}" ;;
  # #2716: unset = a network / ingress stack older than the S3 endpoint switch / workspace subnets.
  *"ParameterKey=='S3EndpointEnabled'"*) echo "${STUB_S3EP:-None}" ;;
  *"ParameterKey=='WorkspaceSubnets'"*) live t-ingress "${STUB_ING_WS:-None}" ;;
  *"ParameterKey=='EgressRoute'"*) echo "${STUB_EGRESS_ROUTE:-None}" ;;
  # Unset = a gateway stack older than the switch (its gateway is on).
  *"ParameterKey=='GatewayEnabled'"*) echo "${STUB_GW_ENABLED:-None}" ;;
  # Unset = the route follows EgressRoute (a stack older than GatewayRouteEnabled, or the default "true").
  *"ParameterKey=='GatewayRouteEnabled'"*) echo "${STUB_GW_ROUTE:-None}" ;;
  *"ParameterKey=='EgressTokenSecretArn'"*) live t-ingress "${STUB_ING_EGRESS:-None}" ;;
  *"ParameterKey=='EgressProxyAddr'"*) live t-ingress "${STUB_ING_EGRESS_ADDR:-${STUB_ING_EGRESS:+10.20.0.50:3128}}" ;;
  *"--stack-name t-platform"*"ParameterKey=='EgressArchiveBucket'"*) live t-platform "${STUB_PLAT_ARCHIVE:-None}" ;;
  *"ParameterKey=='EgressArchiveBucket'"*) live t-ingress "${STUB_ING_ARCHIVE:-None}" ;;
  # The clearing change set: every parameter of the stack, then the change set itself.
  *"Stacks[0].Parameters[].ParameterKey"*)
    printf 'ImageTag\tWorkspaceSubnets\tEgressProxyAddr\tEgressTokenSecretArn\tEgressArchiveBucket\tFqdn'
    [ -n "${STUB_PW:-}" ] && printf '\tAdminPassword'
    [ -n "${STUB_SSM:-}" ] && printf '\tGatewayAmiId'
    [ -n "${STUB_NONE:-}" ] && printf '\tFoo'
    [ "${STUB_SECRET_DIFF:-0}" = 1 ] && printf '\tBitbucketOauthKey'
    [ "${STUB_SPECIAL:-0}" = 1 ] && printf '\tEc2SlotTypes'
    echo ;;
  # The clearing change set's state is read off the log: built by create-change-set, gone after
  # delete-change-set. STUB_CS_FAIL=1: it ends FAILED ("didn't contain changes"); STUB_CS_STATUS /
  # STUB_CS_EXEC override Status / ExecutionStatus.
  *"cloudformation execute-change-set"*)
    [ "${STUB_EXEC_FAIL:-0}" = 1 ] && { echo "An error occurred (InvalidChangeSetStatus) when calling the ExecuteChangeSet operation" >&2; exit 254; }
    : ;;
  *"cloudformation wait change-set-create-complete"*)
    [ "${STUB_CS_FAIL:-0}" = 1 ] && { echo "Waiter ChangeSetCreateComplete failed: Waiter encountered a terminal failure state" >&2; exit 255; }
    : ;;
  *"cloudformation describe-stacks"*"Stacks[0].Parameters --output json"*)
    jparam ImageTag '"9.9.9"'
    jparam WorkspaceSubnets "\"${STUB_ING_WS:-}\""
    jparam EgressProxyAddr "\"${STUB_ING_EGRESS_ADDR:-${STUB_ING_EGRESS:+10.20.0.50:3128}}\""
    jparam EgressTokenSecretArn "\"${STUB_ING_EGRESS:-}\""
    jparam EgressArchiveBucket "\"${STUB_ING_ARCHIVE:-}\""
    jparam Fqdn '"af.example.test"'
    extra_params live ;;
  *"cloudformation describe-change-set"*"af-clear-"*)
    cs="$(sed -n 's/.*--change-set-name \([^ ]*\).*/\1/p' <<<"$args" | head -1)"
    if ! grep -q "create-change-set .*--change-set-name $cs " "$STUB_LOG" \
      || grep -qE "delete-change-set .*--change-set-name $cs\$" "$STUB_LOG"; then
      echo "An error occurred (ValidationError) when calling the DescribeChangeSet operation: ChangeSet [$cs] does not exist" >&2; exit 254
    fi
    case "$args" in
      *StatusReason*) echo "The submitted information didn't contain changes. Submit different information to create a change set." ;;
      *"[Status,ExecutionStatus]"*) printf '%s\t%s\n' "${STUB_CS_STATUS:-CREATE_COMPLETE}" "${STUB_CS_EXEC:-AVAILABLE}" ;;
      # Parameters as the change set holds them: the ones it was given with UsePreviousValue
      # (the cleared keys are left out). STUB_CS_DIFF=<key> sets that key to a new value.
      *"Parameters --output json"*)
        csl="$(grep "create-change-set .*--change-set-name $cs " "$STUB_LOG" | head -1)"
        for k in ImageTag WorkspaceSubnets EgressProxyAddr EgressTokenSecretArn EgressArchiveBucket Fqdn; do
          case "$csl" in *"\"ParameterKey\":\"$k\""*)
            if [ "${STUB_CS_DIFF:-}" = "$k" ]; then jparam "$k" '"something-else"' false
            else jparam "$k" null true; fi ;;
          esac
        done
        extra_params cs ;;
      # 30-ingress's real logical IDs: the new TaskDef revision is replaced, and Service follows it.
      *) printf 'Modify\tTaskDef\tTrue\nModify\tService\tFalse\n' ;;
    esac ;;
  *"Outputs[?OutputKey=='RdsRestopFunction']"*) echo "${STUB_RESTOP:-}" ;;
  *"ParameterKey=='Fqdn'"*) echo "af.example.test" ;;
  *"ParameterKey=='NetworkStackName'"*) echo "t-network" ;;
  *"--profile p4"*"ParameterKey=='DataStackName'"*) if [ "${STUB_INGRESS_UNREADABLE:-0}" = 1 ]; then echo "An error occurred (Throttling)" >&2; exit 254; fi; echo "t-data" ;;
  *"--profile p5"*"ParameterKey=='DataStackName'"*) echo "t-data-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" ;;
  *"ParameterKey=='DataStackName'"*) echo "t-data" ;;
  *"ParameterKey=='PlatformStackName'"*) echo "t-platform" ;;
  *"ParameterKey=='WsRuntime'"*) echo "${STUB_WS_RUNTIME:-ecs-ec2}" ;;
  *"ParameterKey=='ImageTag'"*) echo "9.9.9-dev-test" ;;
  *"--profile p2"*"ParameterKey=='Persistence'"*) echo "retain" ;;
  *"ParameterKey=='Persistence'"*) echo "delete" ;;
  *"ParameterKey=='CpArch'"*) echo "x86_64" ;;
  *"ParameterKey=='Ec2SlotLaunchTemplate'"*) echo "lt-OLD" ;;
  *"ParameterKey=='SsmPrefix'"*) if [ "${STUB_SSM_PREFIX_UNREADABLE:-0}" = 1 ]; then echo "An error occurred (Throttling)" >&2; exit 254; fi; echo "${STUB_SSM_PREFIX:-/af-cp}" ;;
  *"ParameterKey=='HostedZoneId'"*) echo "ZTEST" ;;
  *"ParameterKey=='Ec2SlotSleepSec'"*) echo "900" ;;
  # --- 20-platform through a change set (update.sh step 1a). `deploy --no-execute-changeset`
  # answers with the review command, and the ARN inside it is the only handle to what it built;
  # describe-change-set is then what says whether anything is REPLACED. Both knobs default to
  # the ordinary case (there are changes, nothing is replaced).
  *"cloudformation deploy"*"--no-execute-changeset"*)
    if [ "${STUB_PLATFORM_CHANGES:-1}" = 0 ]; then
      echo "No changes to deploy. Stack t-platform is up to date"
    else
      echo "Waiting for changeset to be created.."
      echo "Changeset created successfully. Run the following command to review changes:"
      echo "aws cloudformation describe-change-set --change-set-name arn:aws:cloudformation:ap-northeast-1:123456789012:changeSet/awscli-cloudformation-package-deploy-1/abcd"
    fi ;;
  *"cloudformation describe-change-set"*)
    printf 'Add\tEcrEngineTools\tNone\n'
    printf 'Modify\tCpTaskRole\tFalse\n'
    [ "${STUB_PLATFORM_REPLACE:-0}" = 1 ] && printf 'Modify\tEcrControlPlane\tTrue\n'
    : ;;
  *"cloudformation describe-stacks"*) echo "STACK" ;;
  *"ecs list-services"*)
    [ "${STUB_LIST_SERVICES_FAIL:-0}" = 1 ] && { echo "An error occurred (Throttling)" >&2; exit 254; }
    echo "arn:aws:ecs:x:1:service/t-cluster/af-ws-alice"
    # STUB_GOLDEN=service: a bake's seed service exists.
    [ "${STUB_GOLDEN:-0}" = service ] && echo "arn:aws:ecs:x:1:service/t-cluster/af-ws-af-golden-af-golden-seed"
    # STUB_GOLDEN=lookalike: services that merely start like a bake (running, but not one).
    if [ "${STUB_GOLDEN:-0}" = lookalike ]; then
      echo "arn:aws:ecs:x:1:service/t-cluster/af-ws-af-golden-af-golden-seed-extra"
      echo "arn:aws:ecs:x:1:service/t-cluster/af-ws-af-golden-af-golden-other"
    fi
    # STUB_GOLDEN=arm: the arm64 probe.
    [ "${STUB_GOLDEN:-0}" = arm ] && echo "arn:aws:ecs:x:1:service/t-cluster/af-ws-af-golden-af-golden-probe-arm64"
    : ;;
  # --status's golden-bake read: golden services with runningCount>0 (STUB_GOLDEN=service: desired
  # 0, running 1). Before the CP-stop wait's runningCount branch below, which would swallow it.
  *"ecs describe-services"*"[length(failures), join("*"runningCount>"*)
    # One response carries failures[] AND the rows (STUB_WS_FAILURES=1: failures non-empty even
    # though the service is listed).
    case "${STUB_GOLDEN:-0}" in
      service) names="af-ws-af-golden-af-golden-seed" ;;
      arm) names="af-ws-af-golden-af-golden-probe-arm64" ;;
      lookalike) names="af-ws-af-golden-af-golden-seed-extra af-ws-af-golden-af-golden-other" ;;
      *) names="" ;;
    esac
    printf '%s\t%s\n' "${STUB_WS_FAILURES:-0}" "$names" ;;
  # Do not confuse the runningCount query (waiting for the CP to stop) with the listing of
  # services whose desired count is > 0. Return a name for the former and the wait loop
  # spins for five minutes.
  *"ecs describe-services"*"runningCount"*) echo "0" ;;
  # The sweep's checked reads, one flat list each (a dict or nested list would print labels in
  # the real CLI's text output). STUB_WS_FAILURES=1: a service describe-services could not return.
  *"ecs describe-services"*"--query failures[].arn"*)
    [ "${STUB_WS_FAILURES:-0}" = 1 ] && echo "arn:aws:ecs:x:1:service/t-cluster/af-ws-alice" || echo "None" ;;
  # update.sh's listing: [failures, services, names above desired 0]. STUB_SVC_FAILURES=1 answers
  # 200 with the service in failures[]; STUB_SVC_PARTIAL=1 answers 200 with it simply missing.
  *"ecs describe-services"*"length(failures), length(services)"*)
    if [ "${STUB_SVC_FAILURES:-0}" = 1 ]; then printf '1\t0\t\n'
    elif [ "${STUB_SVC_PARTIAL:-0}" = 1 ]; then printf '0\t0\t\n'
    elif [ "${STUB_WS_DESIRED0:-0}" = 1 ]; then printf '0\t1\t\n'
    else printf '0\t1\taf-ws-alice\n'; fi ;;
  # pause.sh asks which engine / speech services are above desired 0. Answer the generic
  # branch below and a Workspace name comes back as an "engine service" — the sweep would then
  # scale a Workspace down and report it as an engine.
  *"ecs describe-services"*"af-af-ecs-engines-"*)
    [ "${STUB_ENGINE_SVC_UP:-0}" = 1 ] && echo "af-af-ecs-engines-image" || echo "" ;;
  # STUB_WS_DESIRED0=1: every workspace service is already at desired 0 (stopped by its user a
  # moment ago, or by an earlier pause cut short), while its task may still be running.
  # STUB_WS_LATE=1: no workspace is above 0 until the CP has been stopped — what a golden bake
  # does when it raises its probe service while the CP is still going down.
  *"ecs describe-services"*)
    if [ "${STUB_WS_LATE:-0}" = 1 ]; then
      cp_gone && echo "af-ws-probe" || echo ""
    else [ "${STUB_WS_DESIRED0:-0}" = 1 ] && echo "" || echo "af-ws-alice"; fi ;;
  *"ecs list-container-instances"*) echo "arn:aws:ecs:x:1:container-instance/ci-1" ;;
  *"ecs list-task-definitions"*) echo "arn:aws:ecs:x:1:task-definition/af-ws-alice:1" ;;
  # The engines' GPU boxes (af-role=engine-*), before the slot branch that answers everything.
  # STUB_ENGINE_BOXES=late: a box that exists only once the CP has been stopped — the one the
  # final sweep exists for, bought between the wait and the CP's own stop.
  *"ec2 describe-instances"*"af-role,Values=engine-"*)
    case "${STUB_ENGINE_BOXES:-0}" in
      1) echo "i-gpu" ;;
      late) grep -q "af-t-ingress-cp --desired-count 0" "$STUB_LOG" && echo "i-late" || echo "" ;;
      *) echo "" ;;
    esac ;;
  *"ec2 describe-instances"*)
    [ "${STUB_SLOTS_FAIL:-0}" = 1 ] && { echo "An error occurred (RequestLimitExceeded)" >&2; exit 254; }
    if [ "${STUB_SLOTS_LATE:-0}" = 1 ]; then
      cp_gone && echo "i-late-slot" || echo ""
    elif [ "${STUB_NO_SLOTS:-0}" = 1 ]; then echo ""; else echo "i-1"; fi ;;
  # The egress gateway's interface and its checks through SSM. STUB_GW_ATTACH= (empty) is an
  # interface no instance has attached. STUB_GW_PROBE is what the readiness check answers;
  # "model" is a gateway whose agent gets its first policy only once the CP is up (the log is
  # the clock). STUB_GW_DRAIN is the drain's answer: drained, pending (never), or late (pending
  # on the first ask, a CP report that failed once).
  *"ec2 describe-network-interfaces"*)
    [ "${STUB_ENI_FAIL:-0}" = 1 ] && { echo "An error occurred (UnauthorizedOperation)" >&2; exit 254; }
    printf '%s\n' "${STUB_GW_ATTACH-attached	i-gw}" ;;
  *"ssm send-command"*"egress gateway drain"*) echo "cmd-drain" ;;
  *"ssm send-command"*) echo "cmd-probe" ;;
  *"ssm get-command-invocation --command-id cmd-drain"*)
    case "${STUB_GW_DRAIN:-drained}" in
      pending) printf 'Success\taf-gw-pending 120 bytes not yet accepted by the CP\n' ;;
      late) [ "$(grep -c "get-command-invocation --command-id cmd-drain" "$STUB_LOG")" -ge 2 ] \
              && printf 'Success\taf-gw-drained\n' || printf 'Success\taf-gw-pending 120 bytes\n' ;;
      *) printf 'Success\taf-gw-drained\n' ;;
    esac ;;
  *"ssm get-command-invocation"*)
    probe="${STUB_GW_PROBE:-af-gw-ready}"
    if [ "$probe" = model ]; then
      grep -q "af-t-ingress-cp --desired-count 1" "$STUB_LOG" && probe=af-gw-ready || probe=af-gw-up
    fi
    printf 'Success\t%s\n' "$probe" ;;
  # Workspace tasks still alive (pause.sh before it stops the egress gateway). One task of a
  # workspace service; STUB_WS_TASKS: gone (default), stuck, late (alive on the first look),
  # fail (the read is refused).
  # STUB_CP_TASK=stopping: the CP service's task is STOPPING for one read, then STOPPED;
  # stopping-stopped: the same, listed only under desired status STOPPED (what real ECS does
  # once desired 0 is written);
  # stuck: it never stops; fail: it cannot be read. Unset: the CP service has no task.
  # STUB_CP_SERVICE=gone / inactive / nocluster: the CP service (or its cluster) is already
  # deleted, as on a teardown re-run from the middle;
  # throttle: setting desired 0 fails for another reason, so the CP may still be up.
  *"ecs update-service --cluster t-cluster --service af-t-ingress-cp --desired-count 0"*)
    case "${STUB_CP_SERVICE:-up}" in
      gone) echo "An error occurred (ServiceNotFoundException) when calling the UpdateService operation: Service not found." >&2; exit 254 ;;
      inactive) echo "An error occurred (ServiceNotActiveException) when calling the UpdateService operation: Service was not ACTIVE." >&2; exit 254 ;;
      nocluster) echo "An error occurred (ClusterNotFoundException) when calling the UpdateService operation: Cluster not found." >&2; exit 254 ;;
      throttle) echo "An error occurred (ThrottlingException) when calling the UpdateService operation: Rate exceeded" >&2; exit 254 ;;
    esac ;;
  *"ecs list-tasks"*"--service-name af-t-ingress-cp"*"--desired-status RUNNING"*)
    case "${STUB_CP_TASK:-none}" in
      none|stopping-stopped) echo "None" ;;
      fail) echo "An error occurred (Throttling)" >&2; exit 254 ;;
      *) echo "arn:aws:ecs:x:1:task/t-cluster/cptask1" ;;
    esac ;;
  *"ecs list-tasks"*"--service-name af-t-ingress-cp"*)
    [ "${STUB_CP_TASK:-none}" = stopping-stopped ] && echo "arn:aws:ecs:x:1:task/t-cluster/cptask1" || echo "None" ;;
  *"ecs describe-tasks"*"cptask1"*"failures[].arn"*) echo "None" ;;
  *"ecs describe-tasks"*"cptask1"*)
    case "${STUB_CP_TASK:-none}" in
      stopping|stopping-stopped) [ "$(grep -c "describe-tasks.*cptask1.*lastStatus" "$STUB_LOG")" -ge 2 ] && echo "None" || echo "arn:aws:ecs:x:1:task/t-cluster/cptask1" ;;
      *) echo "arn:aws:ecs:x:1:task/t-cluster/cptask1" ;;
    esac ;;
  *"ecs list-tasks"*"--desired-status RUNNING"*) echo "arn:aws:ecs:x:1:task/t-cluster/t1" ;;
  *"ecs list-tasks"*) echo "None" ;;
  # --status's golden-bake read of the tasks ws_tasks_alive found. STUB_GOLDEN=task: one of them
  # belongs to the seed's service, which no longer exists.
  *"ecs describe-tasks"*"tasks[].group"*)
    # STUB_GOLDEN_TASK_FAILED=1: only this call (not ws_tasks_alive's) answers with a failure.
    case "${STUB_GOLDEN:-0}" in
      task) rows="service:af-ws-af-golden-af-golden-probe" ;;
      armtask) rows="service:af-ws-af-golden-af-golden-seed-arm64" ;;
      lookalike) rows="service:af-ws-af-golden-af-golden-seed-extra service:af-ws-af-golden-af-golden-other" ;;
      *) rows="" ;;
    esac
    printf '%s\t%s\n' "${STUB_GOLDEN_TASK_FAILED:-0}" "$rows" ;;
  # update.sh's closing hint: the subnet of each running workspace task's ENI.
  # [failures, tasks, subnet]. STUB_TASK_FAILURES=1: answered 200 with the task in failures[].
  *"ecs describe-tasks"*"subnetId"*)
    [ "${STUB_TASK_SUBNET_FAIL:-0}" = 1 ] && exit 254
    if [ "${STUB_TASK_FAILURES:-0}" = 1 ]; then printf '1\t0\tNone\n'
    else printf '0\t1\t%s\n' "${STUB_TASK_SUBNET:-subnet-priv0}"; fi ;;
  *"ecs describe-tasks"*)
    # ws_tasks_alive's read: [length(failures), tasks]. STUB_TASK_FAILED=1: failures non-empty.
    case "${STUB_WS_TASKS:-gone}" in
      stuck) rows="arn:aws:ecs:x:1:task/t-cluster/t1" ;;
      late) [ "$(grep -c "ecs describe-tasks" "$STUB_LOG")" -ge 2 ] && rows="" || rows="arn:aws:ecs:x:1:task/t-cluster/t1" ;;
      fail) echo "An error occurred (AccessDeniedException) when calling the DescribeTasks operation" >&2; exit 254 ;;
      *) rows="" ;;
    esac
    printf '%s\t%s\n' "${STUB_TASK_FAILED:-0}" "$rows" ;;
  # The workspace egress address handed back to standup.sh (#2728): its address and the
  # interface holding it. STUB_GW_EIP: free (default), elsewhere (another interface), gone.
  # teardown.sh asks for the tags too: the address, its association, and the logical ID and stack
  # CloudFormation stamped on it ("None" where a tag is missing, as --output text prints it).
  *"ec2 describe-addresses"*"aws:cloudformation:logical-id"*)
    case "${STUB_NAT_EIP:-owned}" in
      gone) echo "An error occurred (InvalidAllocationID.NotFound) when calling the DescribeAddresses operation: The allocation ID 'eipalloc-REAL' does not exist" >&2; exit 254 ;;
      denied) echo "An error occurred (UnauthorizedOperation) when calling the DescribeAddresses operation: not authorized" >&2; exit 254 ;;
      foreign) printf '203.0.113.5\tNone\tNone\tNone\n' ;;
      *) assoc=None
         # STUB_NAT_ATTACHED_AFTER=1: someone attached it elsewhere once the network stack was gone.
         if [ "${STUB_NAT_ATTACHED_AFTER:-0}" = 1 ] && grep -q "cloudformation wait stack-delete-complete --stack-name t-network" "$STUB_LOG"; then assoc=eipassoc-9; fi
         printf '203.0.113.5\t%s\tNatEip\tt-network\n' "$assoc" ;;
    esac ;;
  *"ec2 release-address"*)
    [ "${STUB_NAT_RELEASE:-ok}" != fail ] || { echo "An error occurred (AuthFailure) when calling the ReleaseAddress operation: not allowed" >&2; exit 254; }
    # fail-once: refused the first time (STUB_NAT_ONCE names the file that remembers it).
    if [ "${STUB_NAT_RELEASE:-ok}" = fail-once ] && [ ! -e "$STUB_NAT_ONCE" ]; then
      : > "$STUB_NAT_ONCE"; echo "An error occurred (AuthFailure) when calling the ReleaseAddress operation: not allowed" >&2; exit 254
    fi ;;
  *"ec2 describe-addresses --allocation-ids"*)
    case "${STUB_GW_EIP:-free}" in
      gone) echo "An error occurred (InvalidAllocationID.NotFound)" >&2; exit 254 ;;
      elsewhere) printf '203.0.113.7\teni-other\n' ;;
      *) printf '203.0.113.7\tNone\n' ;;
    esac ;;
  *"ec2 describe-volumes"*) echo "vol-1" ;;
  *"ec2 describe-snapshots"*) echo "snap-1" ;;
  *"efs describe-access-points"*) echo "fsap-1" ;;
  # STUB_SSM_PREFIX puts the CP secrets inside /af-ws/ (#4894): the /af-ws/ sweep then lists
  # them next to a workspace key and an engine active set, and the SsmPrefix listing of 6b
  # finds the same two secrets.
  *"ssm describe-parameters"*"Values=/af-ws/ "*)
    case "${STUB_SSM_PREFIX:-}" in
      # /af-ws/cpx/stale only shares a name prefix with /af-ws/cp and is not its subtree.
      /af-ws/*) printf '/af-ws/alice\t/af-ws/cpx/stale\t%s/cookie-secret\t%s/master-key\n' "$STUB_SSM_PREFIX" "$STUB_SSM_PREFIX" ;;
      /af-ws) printf '/af-ws/alice\t/af-ws/engines/llm/active\t%s/cookie-secret\t%s/master-key\n' "$STUB_SSM_PREFIX" "$STUB_SSM_PREFIX" ;;
      *) echo "/af-ws/alice" ;;
    esac ;;
  *"ssm describe-parameters"*"Values=${STUB_SSM_PREFIX:-/af-cp}/ "*)
    printf '%s/cookie-secret\t%s/master-key\n' "${STUB_SSM_PREFIX:-/af-cp}" "${STUB_SSM_PREFIX:-/af-cp}" ;;
  *"ssm describe-parameters"*) echo "/af-ws/alice" ;;
  # af-engine-tools has its own knob, separate from the release images: the case that matters
  # is "the release tag IS in ECR and this one is not", which is exactly what happened on the
  # deployment (nothing had ever copied it there).
  *"ecr describe-images"*af-engine-tools*) [ "${STUB_ET_IN_ECR:-0}" = 1 ] || exit 1 ;;
  # af-llamacpp also has its own knob: the case that matters for --llm-digest is "the tag is
  # ALREADY in ECR" (a repeat stand-up — the common case once the repository is no longer
  # empty), which never reaches the crane copy branch at all.
  # af-comfyui follows STUB_ECR_HAS unless told otherwise, so standup's cases are unchanged; the
  # update cases need "the release images are there and the new ComfyUI tag is not".
  *"ecr describe-images"*af-comfyui*) [ "${STUB_COMFY_IN_ECR:-${STUB_ECR_HAS:-0}}" = 1 ] || exit 1 ;;
  *"ecr describe-images"*af-llamacpp*) [ "${STUB_LLM_IN_ECR:-0}" = 1 ] || exit 1 ;;
  *"ecr describe-images"*)
    # After a teardown the ECR is empty. Forces standup down the crane copy path.
    [ "${STUB_ECR_HAS:-0}" = 1 ] || exit 1 ;;
  # The engine's own --api-key is the one secret standup CREATES rather than merely checks
  # for (it is machine-generated; an operator cannot usefully choose it). So the probe has to
  # be able to answer "not there" — otherwise the generate branch is never exercised, and a
  # real stand-up would fail at the engine task with a ResourceNotFoundException that reads
  # as a broken stack.
  *"ssm get-parameter --name /af-ws/engine-llm-key"*) [ "${STUB_ENGINE_KEY_EXISTS:-0}" = 1 ] || exit 1 ;;
  *"ssm get-parameter --name /af-cp/github-client-secret"*) [ "${STUB_NO_GH_KEY:-0}" = 1 ] && exit 1; echo ok ;;
  *"ssm get-parameter --name /af-cp/comfy-api-key"*) [ "${STUB_NO_COMFY_KEY:-0}" = 1 ] && exit 1; echo ok ;;
  *"ssm get-parameter --name /af-cp/web-push-vapid-key"*) [ "${STUB_NO_PUSH_KEY:-0}" = 1 ] && exit 1; echo ok ;;
  # The two keys are read with --with-decryption for their length only (standup.sh).
  *"ssm get-parameter --name /af-cp/master-key --with-decryption"*) echo "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff" ;;
  *"ssm get-parameter --name /af-cp/cookie-secret --with-decryption"*) echo "fake-short-cookie-value" ;;
  *"ssm get-parameter"*) echo "ok" ;;
  # A deployment's own roles exist only when a test names one (STUB_IAM_ROLE): the first-build
  # preflight reads an af-<stack>-* role without its stack as another deployment's.
  # STUB_IAM_DENIED=1: IAM reads are refused, which must stop the build rather than pass as "no role".
  *"iam get-role --role-name af-"*|*"iam get-instance-profile --instance-profile-name af-"*)
    [ "${STUB_IAM_DENIED:-0}" != 1 ] || { echo "An error occurred (AccessDenied) when calling the GetRole operation" >&2; exit 254; }
    if [ -n "${STUB_IAM_ROLE:-}" ] && [[ "$*" == *"-name $STUB_IAM_ROLE "* ]]; then echo "arn:aws:iam::1:role/$STUB_IAM_ROLE"; exit 0; fi
    echo "An error occurred (NoSuchEntity) when calling the GetRole operation: not found" >&2; exit 254 ;;
  # STUB_ECR_REPOS: the repositories in this region (another deployment's, for the test).
  *"ecr describe-repositories"*) echo "${STUB_ECR_REPOS:-}" ;;
  # STUB_STACK_OWNS: the IAM names a built stack lists among its resources.
  *"cloudformation list-stack-resources"*) echo "${STUB_STACK_OWNS:-}" ;;
  # STUB_PLATFORM_IMPORTERS: the ingress stacks that import the platform's exports.
  *"cloudformation list-imports"*)
    [ -n "${STUB_PLATFORM_IMPORTERS:-}" ] && { echo "$STUB_PLATFORM_IMPORTERS"; exit 0; }
    echo "An error occurred (ValidationError) when calling the ListImports operation: Export 'x' is not imported by any stack." >&2; exit 254 ;;
  *"iam get-role"*) echo "ok" ;;
  *"route53 get-hosted-zone"*) echo "ok" ;;
  *"route53 list-resource-record-sets"*) printf '_abc.af.example.test.\t300\tval.acm-validations.aws.\n' ;;
  *"logs describe-log-groups"*) echo "" ;;
  *"ecs list-clusters"*) echo "" ;;
  *"rds describe-db-snapshots"*) echo "t-data-snapshot-db-xyz" ;;
  # pause.sh reads one instance's status; teardown's listing below must keep answering "gone".
  *"rds describe-db-instances --db-instance-identifier"*"DBInstanceArn"*)
    [ "${STUB_DB_ARN_FAIL:-0}" = 1 ] && exit 254
    echo "arn:aws:rds:ap-northeast-1:123456789012:db:t-db" ;;
  # A database that was stopped answers 'available' once a start has been issued (the log is
  # the fake's clock): pause.sh --up reads it again after the CP is up.
  *"rds describe-db-instances --db-instance-identifier"*"DBInstanceStatus"*)
    if [ "${STUB_DB_STATUS:-available}" = stopped ] && grep -q "rds start-db-instance" "$STUB_LOG"; then
      echo available
    else
      echo "${STUB_DB_STATUS:-available}"
    fi ;;
  *"rds describe-db-instances"*) echo "" ;;
  # The listing teardown reads every file system through: rows of (id, stack-name tag, logical-id
  # tag), an empty string where a tag is missing (the query joins them). It answers raw rows, so
  # the selection of the right stack is teardown's own and is tested.
  # STUB_EARLIER_EFS=1: two earlier retain cycles left fs-old1 and fs-old2 behind, next to the live
  # stack's fs-1 / fs-cp, and decoys that belong to nobody here: fs-other1 (stack t-data2, a name
  # that merely starts like ours), fs-other2 (no tags), fs-other3 (stack af-t-data), fs-other4
  # (stack t-data reused by an unrelated app: logical ID Archive), fs-other5 (the text None).
  # Each is listed until teardown deletes it. STUB_LIVE_EFS_GONE=1: the live stack's own two went
  # with its stack (Persistence=delete). STUB_EFS_LIST_FAIL=1: the listing is refused.
  *"efs describe-file-systems"*"aws:cloudformation:logical-id"*)
    [ "${STUB_EFS_LIST_FAIL:-0}" != 1 ] || { echo "An error occurred (AccessDeniedException) when calling the DescribeFileSystems operation: denied" >&2; exit 254; }
    [ "${STUB_EARLIER_EFS:-0}" = 1 ] || exit 0
    for row in "fs-1|t-data|FileSystem" "fs-cp|t-data|CpDataFileSystem" "fs-old1|t-data|FileSystem" "fs-old2|t-data|CpDataFileSystem" \
      "fs-other1|t-data2|FileSystem" "fs-other2||" "fs-other3|af-t-data|FileSystem" "fs-other4|t-data|Archive" "fs-other5|None|FileSystem"; do
      fs="${row%%|*}"
      case "$fs" in fs-1|fs-cp) [ "${STUB_LIVE_EFS_GONE:-0}" != 1 ] || continue ;; esac
      grep -q "efs delete-file-system --file-system-id $fs\$" "$STUB_LOG" || printf '%s\n' "$row" | tr '|' '\t'
    done ;;
  # A lookup by ID. STUB_EFS_ID_MODE: unset = exists-and-empty answer; gone = every ID is
  # FileSystemNotFound; mixed = fs-1 is refused (AccessDenied) and fs-cp is not found; warn = fs-1
  # exists and the CLI also prints a warning on stderr, fs-cp is not found.
  *"efs describe-file-systems --file-system-id"*)
    case "${STUB_EFS_ID_MODE:-}" in
      gone) echo "An error occurred (FileSystemNotFound) when calling the DescribeFileSystems operation: gone" >&2; exit 254 ;;
      mixed) case "$args" in *"--file-system-id fs-1 "*) echo "An error occurred (AccessDeniedException) when calling the DescribeFileSystems operation: role FileSystemNotFoundReadRole is not allowed" >&2 ;;
                              *) echo "An error occurred (FileSystemNotFound) when calling the DescribeFileSystems operation: gone" >&2 ;; esac; exit 254 ;;
      warn) case "$args" in *"--file-system-id fs-1 "*) echo "WARNING: this CLI version is old" >&2; echo "fs-1" ;;
                            *) echo "An error occurred (FileSystemNotFound) when calling the DescribeFileSystems operation: gone" >&2; exit 254 ;; esac ;;
      *) echo "" ;;
    esac ;;
  *"efs describe-file-systems"*) echo "" ;;   # checking after deletion, so empty
  # One vault a retain period left, found by the "<data stack>-efs-" prefix whatever the
  # deployment's persistence is now; gone once teardown has deleted it. STUB_VAULT_ABSENT is
  # a retain deployment from before 10-data declared backups.
  # Only the query filtered to this deployment's prefix sees its vault; anything broader
  # also sees another deployment's, which teardown must never empty.
  *"backup list-backup-vaults"*"starts_with(BackupVaultName,'t-data-efs-')"*)
    [ "${STUB_VAULT_ABSENT:-0}" = 1 ] || grep -q "backup delete-backup-vault" "$STUB_LOG" \
      || echo "t-data-efs-1a2b3c4d" ;;
  *"backup list-backup-vaults"*) printf 't-data-efs-1a2b3c4d\tother-data-efs-deadbeef\n' ;;
  # The vault holds a point until teardown deletes it. Keep answering "one point" after
  # that and the wait for the vault to empty spins for five minutes. STUB_RP_STUCK is a
  # point that will not go (a backup job still running).
  *"backup list-recovery-points-by-backup-vault"*)
    { [ "${STUB_RP_STUCK:-0}" != 1 ] && grep -q "backup delete-recovery-point" "$STUB_LOG"; } \
      || echo "arn:aws:backup:ap-northeast-1:123456789012:recovery-point:rp-1" ;;
esac
FAKE
cat > "$STUB/crane" <<'FAKE'
#!/usr/bin/env bash
echo "crane $*" >> "$STUB_LOG"
case "$1" in
  # Return a two-architecture index (the shape of a released CP image). Return only one and
  # the --cp-arch arm64 path fails preflight, so what comes after it is never exercised.
  manifest)
    # "is it in GHCR" is asked through the manifest. engine-tools has to be able to answer no:
    # nothing on the release route may bake an image, so that answer is where update.sh stops.
    case "$*" in
      *engine-tools*) [ "${STUB_ET_IN_GHCR:-1}" = 1 ] || exit 1 ;;
      *comfyui*) [ "${STUB_COMFY_IN_GHCR:-1}" = 1 ] || exit 1 ;;
    esac
    echo '{"manifests":[{"platform":{"architecture":"amd64","os":"linux"}},{"platform":{"architecture":"arm64","os":"linux"}}]}' ;;
  auth) cat >/dev/null ;;
  # standup.sh reads this back after every llm / ComfyUI copy to record what actually landed in
  # ECR. af-comfyui has its own knobs so a ComfyUI pin can be tested with the llm read-back fine.
  digest)
    case "$*" in
      *af-comfyui*)
        [ "${STUB_COMFY_DIGEST_FAILS:-0}" = 1 ] && exit 1
        echo "sha256:${STUB_COMFY_DIGEST:-fake000000000000000000000000000000000000000000000000000000000}" ;;
      *)
        [ "${STUB_CRANE_DIGEST_FAILS:-0}" = 1 ] && exit 1
        echo "sha256:${STUB_CRANE_DIGEST:-fake000000000000000000000000000000000000000000000000000000000}" ;;
    esac ;;
esac
FAKE
cat > "$STUB/curl" <<'FAKE'
#!/usr/bin/env bash
echo "curl $*" >> "$STUB_LOG"
echo 200
FAKE
chmod +x "$STUB/aws" "$STUB/crane" "$STUB/curl"
export PATH="$STUB:$PATH" STUB_LOG="$LOG"

fail() { echo "NG: $1"; echo "--- log ---"; cat "$LOG"; exit 1; }
# Under `set -o pipefail` a grep that finds nothing fails the whole pipeline, and set -e
# then kills the script before the assertion is reported. Finding nothing is valid input
# here, so swallow it explicitly.
lineno() { local n; n="$(grep -nF -- "$1" "$LOG" | head -1 | cut -d: -f1)" || true; echo "$n"; }
lineno_last() { local n; n="$(grep -nF -- "$1" "$LOG" | tail -1 | cut -d: -f1)" || true; echo "$n"; }
has() { grep -qF -- "$1" "$LOG" || fail "missing: $1"; }
hasnt() { ! grep -qF -- "$1" "$LOG" || fail "must not happen: $1"; }
order() { # order <earlier> <later>
  local a b; a="$(lineno "$1")"; b="$(lineno "$2")"
  [ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ] || fail "order: '$1' must precede '$2' (a=${a:-?} b=${b:-?})"
}
# For when the same call appears twice (the enumeration at plan time, and the re-enumeration
# after the CP has stopped). Seeing that the last occurrence comes later is what shows the
# re-enumeration really ran.
order_again() { # order_again <earlier> <repeated-later>
  local a b; a="$(lineno "$1")"; b="$(lineno_last "$2")"
  [ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ] || fail "order: '$2' must be re-read after '$1' (a=${a:-?} b=${b:-?})"
}

# Every deploy of a template that holds IAM resources must carry the capability, or
# CreateChangeSet refuses it (InsufficientCapabilitiesException) - on real AWS only, which is
# how 30-ingress went on being deployed without one after it gained an IAM policy (#1576).
# A template that names a role or policy needs CAPABILITY_NAMED_IAM, any other CAPABILITY_IAM.
iam_caps() {
  local line tpl n=0
  while IFS= read -r line; do
    tpl="$(printf '%s\n' "$line" | sed -n 's/.*--template-file \([^ ]*\).*/\1/p')"
    [ -n "$tpl" ] && [ -r "$tpl" ] || continue
    grep -q 'Type: AWS::IAM::' "$tpl" || continue
    n=$((n + 1))
    if grep -qE '^ +(RoleName|ManagedPolicyName|InstanceProfileName|PolicyName):' "$tpl"; then
      case "$line" in *CAPABILITY_NAMED_IAM*) ;; *) fail "IAM template deployed without CAPABILITY_NAMED_IAM: $line" ;; esac
    else
      case "$line" in *CAPABILITY_IAM*|*CAPABILITY_NAMED_IAM*) ;; *) fail "IAM template deployed without CAPABILITY_IAM: $line" ;; esac
    fi
  done < <(grep -F "cloudformation deploy " "$LOG" || true)
  [ "$n" -gt 0 ] || fail "iam_caps: no deploy of a template with IAM resources in the log (the check saw nothing)"
}

echo "== case 1: teardown without --yes touches nothing =="
: > "$LOG"
"$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress > "$WORK/out1" </dev/null
hasnt "delete-stack"
hasnt "delete-service"
hasnt "terminate-instances"
hasnt "delete-volume"
hasnt "update-service"
grep -q "cannot be undone" "$WORK/out1" || fail "the plan did not say what it would do"

echo "== case 2: teardown order =="
: > "$LOG"
"$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out2" </dev/null
# 1. Stopping the CP comes first. A running CP recreates things as fast as you delete them.
order "ecs update-service --cluster t-cluster --service af-t-ingress-cp --desired-count 0" \
      "ecs delete-service --cluster t-cluster --service arn:aws:ecs:x:1:service/t-cluster/af-ws-alice"
# 2. Delete the slots, then the home volumes (terminate does not remove them)
order "ec2 terminate-instances" "ec2 delete-volume --volume-id vol-1"
# 3. EFS access points, then the data-layer stack (10-data stalls if they go second)
order "efs delete-access-point" "cloudformation delete-stack --stack-name t-data"
# 4. Stacks in reverse order, and one at a time, waiting before moving on
order "cloudformation delete-stack --stack-name t-ingress" "cloudformation wait stack-delete-complete --stack-name t-ingress"
order "cloudformation wait stack-delete-complete --stack-name t-ingress" "cloudformation delete-stack --stack-name t-pool"
order "cloudformation wait stack-delete-complete --stack-name t-pool" "cloudformation delete-stack --stack-name t-platform"
order "cloudformation wait stack-delete-complete --stack-name t-platform" "cloudformation delete-stack --stack-name t-data"
order "cloudformation wait stack-delete-complete --stack-name t-data" "cloudformation delete-stack --stack-name t-network"
# 5. Re-count the leftovers only after confirming the CP has stopped (mid-teardown the CP can
#    rebake the golden image and wake slots, and terminating from the list taken before it ran
#    leaves orphans)
order_again "ecs update-service --cluster t-cluster --service af-t-ingress-cp --desired-count 0" \
            "ec2 describe-instances"
# 6. persistence=delete deletes no backups, but a vault left from a retain period is named in
#    the plan and counted in the sweep instead of vanishing from view.
hasnt "backup delete-"
grep -q "vault t-data-efs-1a2b3c4d .* is kept — persistence=delete" "$WORK/out2" || fail "the plan did not name the leftover vault and how to delete it"
grep -q "efs backup vaults *1" "$WORK/out2" || fail "the sweep did not count the leftover vault"
# 6. By default secrets are kept (so it can be stood up again in the same account)
has "ssm delete-parameter --name /af-ws/alice"
hasnt "ssm delete-parameter --name /af-cp"
# 7. ACM's validation CNAME is sent back with the TTL and value matching exactly
has '"TTL":300'
has "val.acm-validations.aws."

echo "== case 2-nat: the NAT gateway's Elastic IP is kept or released as chosen, and the capture says which =="
# NatEip is Retain, so the stack delete never frees the address. Teardown names it, keeps it by
# default (a rebuild reuses it), releases it after the network stack on request, and records the
# outcome in the capture, because the capture is what a rebuild reads.
cp -a "$STATE/params/00-network" "$WORK/00-network.keep"; cp -a "$STATE/env" "$WORK/env.keep"
nat_reset() { cp -a "$WORK/00-network.keep" "$STATE/params/00-network"; cp -a "$WORK/env.keep" "$STATE/env"; : > "$LOG"; }
td_nat() { # td_nat <out> [VAR=value ...] -- <extra teardown args>
  local out="$1"; shift; local envs=()
  while [ "$1" != -- ]; do envs+=("$1"); shift; done; shift
  env "${envs[@]}" "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress "$@" > "$WORK/$out" 2>&1 </dev/null
}
cap_param() { sed -n 's/^NatEipAllocationId=//p' "$STATE/params/00-network" | tail -1; }
cap_fate() { sed -n 's/^AF_NAT_EIP_FATE=//p' "$STATE/env" | tail -1; }
# A plan names the address and what will happen, and writes nothing.
nat_reset; td_nat out2n0 STUB_NAT_EIP=owned -- || fail "the plan failed"
grep -q "nat eip *: 203.0.113.5 (eipalloc-REAL) is kept" "$WORK/out2n0" || fail "the plan did not name the kept address"
hasnt "release-address"; [ -z "$(cap_param)" ] || fail "a plan wrote the capture"
# No terminal, --yes: kept (the answer that loses nothing a rebuild wants back).
nat_reset; td_nat out2n1 STUB_NAT_EIP=owned -- --yes || { cat "$WORK/out2n1"; fail "teardown failed"; }
hasnt "release-address"
[ "$(cap_param)" = eipalloc-REAL ] || fail "the capture does not name the kept address: '$(cap_param)'"
[ "$(cap_fate)" = kept ] || fail "the capture does not say the address was kept: '$(cap_fate)'"
grep -q "AF_NAT_EIP_ADDRESS=203.0.113.5" "$STATE/env" || fail "the capture does not name the address itself"
grep -q "nat eip: 203.0.113.5 (eipalloc-REAL) is KEPT" "$WORK/out2n1" || fail "the summary did not name the kept address"
# --release-nat-eip: after the network stack, and the capture stops naming it.
nat_reset; td_nat out2n2 STUB_NAT_EIP=owned -- --yes --release-nat-eip || { cat "$WORK/out2n2"; fail "teardown --release-nat-eip failed"; }
order "cloudformation wait stack-delete-complete --stack-name t-network" "ec2 release-address --allocation-id eipalloc-REAL"
[ -z "$(cap_param)" ] || fail "a released address is still named by the capture: '$(cap_param)'"
[ "$(cap_fate)" = released ] || fail "the capture does not say the address was released"
grep -q "nat eip: 203.0.113.5 (eipalloc-REAL) was RELEASED" "$WORK/out2n2" || fail "the summary did not say it was released"
# An address 00-network did not allocate (handed in as NatEipAllocationId) is never released.
nat_reset; td_nat out2n3 STUB_NAT_EIP=foreign -- --yes --release-nat-eip || fail "teardown with a foreign address failed"
hasnt "release-address"
grep -q "was not allocated by t-network, so it is left alone" "$WORK/out2n3" || fail "a foreign address was not said to be left alone"
[ "$(cap_param)" = eipalloc-REAL ] || fail "the capture lost the foreign address"
# A release that fails leaves the address, and the capture keeps naming it: a rebuild reuses it.
# The run ends in failure (so a wrapper keeps its resume marker), and the same command without the
# flag finishes it: the choice was written down before anything was deleted.
rm -f "$WORK/nat-once"; nat_reset; rc=0
td_nat out2n4 STUB_NAT_EIP=owned STUB_NAT_RELEASE=fail-once STUB_NAT_ONCE="$WORK/nat-once" -- --yes --release-nat-eip || rc=$?
[ "$rc" = 1 ] || fail "a release that failed ended in success ($rc)"
has "ec2 release-address --allocation-id eipalloc-REAL"
grep -q "not released:" "$WORK/out2n4" || fail "a failed release was not reported"
{ [ "$(cap_param)" = eipalloc-REAL ] && [ "$(cap_fate)" = pending-release ]; } || fail "a failed release was recorded as kept or released: '$(cap_fate)'"
: > "$LOG"; rc=0
td_nat out2n4b STUB_NAT_EIP=owned STUB_NAT_RELEASE=fail-once STUB_NAT_ONCE="$WORK/nat-once" STUB_NETWORK_GONE=1 -- --yes || rc=$?
[ "$rc" = 0 ] || { cat "$WORK/out2n4b"; fail "the same command did not finish the release ($rc)"; }
grep -q "the release chosen on the earlier run is carried on" "$WORK/out2n4b" || fail "the earlier choice was not picked up"
has "ec2 release-address --allocation-id eipalloc-REAL"; hasnt "delete-stack --stack-name t-network"
{ [ -z "$(cap_param)" ] && [ "$(cap_fate)" = released ]; } || fail "the finished release was not recorded"
# Not safe to release: the network stack cannot be read (a throttled read is not "gone"), or the
# address was attached elsewhere after the stack went. Nothing is released, and the run fails.
nat_reset; rc=0; td_nat out2n4c STUB_NAT_EIP=owned STUB_NET_RECHECK_FAIL=1 -- --yes --release-nat-eip || rc=$?
[ "$rc" = 1 ] || fail "a throttled network stack read ended in success ($rc)"
hasnt "release-address"; [ "$(cap_fate)" = pending-release ] || fail "a throttled read was recorded as done"
nat_reset; rc=0; td_nat out2n4d STUB_NAT_EIP=owned STUB_NAT_ATTACHED_AFTER=1 -- --yes --release-nat-eip || rc=$?
[ "$rc" = 1 ] || fail "an address attached elsewhere ended in success ($rc)"
hasnt "release-address"; grep -q "is attached to something now (eipassoc-9)" "$WORK/out2n4d" || fail "the attachment was not said"
# The capture cannot be written: the choice cannot be remembered, so nothing is deleted.
nat_reset; chmod a-w "$STATE"; rc=0
td_nat out2n4e STUB_NAT_EIP=owned -- --yes --release-nat-eip || rc=$?
chmod u+w "$STATE"
[ "$rc" = 1 ] || fail "an unwritable capture did not stop the teardown ($rc)"
hasnt "delete-stack"; grep -q "could not record the choice to release" "$WORK/out2n4e" || fail "the unwritable capture was not reported"
# Already released by hand: said so, and the capture stops naming an address that is gone.
nat_reset; echo "NatEipAllocationId=eipalloc-REAL" >> "$STATE/params/00-network"
td_nat out2n5 STUB_NAT_EIP=gone -- --yes || fail "teardown with a released address failed"
hasnt "release-address"
grep -q "eipalloc-REAL is already released" "$WORK/out2n5" || fail "a released address was not said"
[ -z "$(cap_param)" ] || fail "the capture still names a released address"
# A lookup that fails is not 'released': the address is left alone and the run goes on.
nat_reset; td_nat out2n6 STUB_NAT_EIP=denied -- --yes || fail "an unreadable address stopped the teardown"
hasnt "release-address"
grep -q "could not read the NAT Elastic IP eipalloc-REAL" "$WORK/out2n6" || fail "an unreadable address was not reported"
# ... unless a release was asked for: that is not done, and the run says so by failing.
nat_reset; rc=0; td_nat out2n6b STUB_NAT_EIP=denied -- --yes --release-nat-eip || rc=$?
[ "$rc" = 1 ] || fail "a release that could not even look ended in success ($rc)"
hasnt "release-address"
# The stack's own output cannot be read: not "no address", and not a reason to look elsewhere.
nat_reset; echo "NatEipAllocationId=eipalloc-REAL" >> "$STATE/params/00-network"
td_nat out2n6c STUB_NAT_EIP=owned STUB_NAT_OUT=error -- --yes --release-nat-eip > /dev/null || true
hasnt "release-address"
grep -q "could not read the NatEipAllocationId output" "$WORK/out2n6c" || fail "an unreadable output was not reported"
# A network stack that exists and names no address (a change of it is under way) is not "gone": the
# capture's older address is not acted on, and a release that was asked for stops before anything is deleted.
nat_reset; echo "NatEipAllocationId=eipalloc-REAL" >> "$STATE/params/00-network"; rc=0
td_nat out2n6d STUB_NAT_EIP=owned STUB_NAT_OUT=none -- --yes --release-nat-eip || rc=$?
[ "$rc" = 1 ] || fail "a release against an unsettled network stack went on ($rc)"
hasnt "delete-stack"; hasnt "release-address"
nat_reset; echo "NatEipAllocationId=eipalloc-REAL" >> "$STATE/params/00-network"
td_nat out2n6e STUB_NAT_EIP=owned STUB_NAT_OUT=none -- --yes || fail "keeping with an unsettled network stack failed"
hasnt "release-address"
# A pending release belongs to the address it was chosen for. With the capture's parameter empty,
# a re-run after the network stack is gone finishes it from the env's own record ...
nat_reset; printf 'AF_NAT_EIP_FATE=pending-release\nAF_NAT_EIP_ALLOCATION=eipalloc-REAL\nAF_NAT_EIP_ADDRESS=203.0.113.5\n' >> "$STATE/env"
td_nat out2n11 STUB_NAT_EIP=owned STUB_NETWORK_GONE=1 -- --yes || { cat "$WORK/out2n11"; fail "a pending release was not finished from the env"; }
has "ec2 release-address --allocation-id eipalloc-REAL"
[ "$(cap_fate)" = released ] || fail "the finished release was not recorded: '$(cap_fate)'"
# ... but not for another address: what the stack names now is not what was agreed to be released.
NETNOW="arn:aws:cloudformation:ap-northeast-1:111122223333:stack/t-network/net-1"
nat_reset; printf 'AF_NAT_EIP_FATE=pending-release\nAF_NAT_EIP_ALLOCATION=eipalloc-OLD\nAF_NAT_EIP_NETWORK_ID=%s\n' "$NETNOW" >> "$STATE/env"
td_nat out2n12 STUB_NAT_EIP=owned -- --yes || fail "a stale pending release stopped the teardown"
hasnt "release-address"
grep -q "chose to release eipalloc-OLD, which is not the address this deployment has now" "$WORK/out2n12" || fail "a stale choice was not said to be dropped"
# ... nor for the same address under another network stack: a deployment built over a kept address
# is not torn down by what an earlier teardown of it chose, and the question is asked as usual.
nat_reset; printf 'AF_NAT_EIP_FATE=pending-release\nAF_NAT_EIP_ALLOCATION=eipalloc-REAL\nAF_NAT_EIP_NETWORK_ID=arn:aws:cloudformation:ap-northeast-1:111122223333:stack/t-network/old\n' >> "$STATE/env"
td_nat out2n12b STUB_NAT_EIP=owned -- --yes || fail "a pending release of an earlier deployment stopped the teardown"
hasnt "release-address"
grep -q "for another network stack" "$WORK/out2n12b" || fail "a choice for another stack was not said to be dropped"
grep -q "nat eip *: 203.0.113.5 (eipalloc-REAL) is kept" "$WORK/out2n12b" || fail "the plan did not keep an address chosen for another stack"
[ "$(cap_fate)" = kept ] || fail "the address of another generation was not kept: '$(cap_fate)'"
# The plan of the real one, for the same deployment, says that it carries the release on.
nat_reset; printf 'AF_NAT_EIP_FATE=pending-release\nAF_NAT_EIP_ALLOCATION=eipalloc-REAL\nAF_NAT_EIP_NETWORK_ID=%s\n' "$NETNOW" >> "$STATE/env"
td_nat out2n12c STUB_NAT_EIP=owned -- || fail "the plan of a pending release failed"
grep -q "the release chosen on the earlier run is carried on" "$WORK/out2n12c" || fail "the plan did not say the release is carried on"
# The network stack is going away and its output cannot be read yet: that is not "another" and not
# "keep" either. Nothing is deleted and the run says to come back.
td_nat out2n12d STUB_NAT_EIP=owned STUB_STACK_STATUS=t-network=DELETE_IN_PROGRESS -- --yes && fail "a pending release against a stack being deleted went on"
hasnt "delete-stack"; hasnt "release-address"
grep -q "what t-network holds is not settled" "$WORK/out2n12d" || fail "the wait was not said"
# Keeping: the id is in the capture before anything is deleted, so a write that fails stops the run
# early instead of leaving a record a re-run cannot repair.
nat_reset; chmod a-r "$STATE/params/00-network"; rc=0
td_nat out2n12e STUB_NAT_EIP=owned -- --yes || rc=$?
chmod u+r "$STATE/params/00-network"
{ [ "$rc" = 1 ] && grep -q "could not record the kept NAT Elastic IP" "$WORK/out2n12e"; } || fail "a failed write of the kept address went on ($rc)"
hasnt "delete-stack"
# The choice made for the address the network stack named wins over an older one the parameter
# still holds, when the run is taken up again after that stack is gone.
nat_reset; echo "NatEipAllocationId=eipalloc-OLD" >> "$STATE/params/00-network"
printf 'AF_NAT_EIP_FATE=pending-release\nAF_NAT_EIP_ALLOCATION=eipalloc-REAL\nAF_NAT_EIP_NETWORK_ID=%s\n' "$NETNOW" >> "$STATE/env"
td_nat out2n12f STUB_NAT_EIP=owned STUB_NETWORK_GONE=1 -- --yes || { cat "$WORK/out2n12f"; fail "the resume with an older parameter failed"; }
has "ec2 release-address --allocation-id eipalloc-REAL"; hasnt "release-address --allocation-id eipalloc-OLD"
# A capture without params/00-network cannot name what is kept: stop before deleting.
nat_reset; rm -f "$STATE/params/00-network"; rc=0
td_nat out2n12g STUB_NAT_EIP=owned -- --yes || rc=$?
[ "$rc" = 1 ] || fail "a capture without params/00-network went on ($rc)"
hasnt "delete-stack"
# The address could not be looked at, but the stack named it: it is the one that is kept, and it
# is in the capture before anything goes. Likewise for an address that is not 00-network's own
# with --release-nat-eip, which is kept all the same.
nat_reset; td_nat out2n12h STUB_NAT_EIP=denied -- --yes || fail "keeping an address that could not be looked at failed"
[ "$(cap_param)" = eipalloc-REAL ] || fail "the kept address was not recorded: '$(cap_param)'"
nat_reset; td_nat out2n12i STUB_NAT_EIP=foreign -- --yes --release-nat-eip || fail "a foreign address with --release-nat-eip failed"
[ "$(cap_param)" = eipalloc-REAL ] || fail "a foreign address released by flag was not recorded as kept"
# An explicit keep is what the plan says, even with a release pending.
nat_reset; printf 'AF_NAT_EIP_FATE=pending-release\nAF_NAT_EIP_ALLOCATION=eipalloc-REAL\nAF_NAT_EIP_NETWORK_ID=%s\n' "$NETNOW" >> "$STATE/env"
td_nat out2n12j STUB_NAT_EIP=owned -- --keep-nat-eip || fail "the plan with an explicit keep failed"
! grep -q "carried on" "$WORK/out2n12j" || fail "the plan said it carries a release on although keep was asked"
grep -q "nat eip *: 203.0.113.5 (eipalloc-REAL) is kept" "$WORK/out2n12j" || fail "the plan did not say it keeps"
# Only the network stack's identity cannot be read: the address it names is still the one kept, and
# is recorded before anything is deleted. With a release pending, the identity is what is needed.
nat_reset; td_nat out2n13a STUB_NAT_EIP=owned STUB_NET_ID_FAIL=1 -- --yes || { cat "$WORK/out2n13a"; fail "a failed identity read stopped a plain keep"; }
[ "$(cap_param)" = eipalloc-REAL ] || fail "the kept address was not recorded: '$(cap_param)'"
nat_reset; printf 'AF_NAT_EIP_FATE=pending-release\nAF_NAT_EIP_ALLOCATION=eipalloc-REAL\nAF_NAT_EIP_NETWORK_ID=%s\n' "$NETNOW" >> "$STATE/env"; rc=0
td_nat out2n13b STUB_NAT_EIP=owned STUB_NET_ID_FAIL=1 -- --yes || rc=$?
[ "$rc" = 1 ] || fail "a pending release went on without its stack's identity ($rc)"
hasnt "delete-stack"; hasnt "release-address"
# The output cannot be read and the capture names nothing: stop, the kept address could not be recorded.
nat_reset; rc=0; td_nat out2n13c STUB_NAT_EIP=owned STUB_NAT_OUT=error -- --yes || rc=$?
[ "$rc" = 1 ] || fail "a keep that could not record its address went on ($rc)"
hasnt "delete-stack"
# The network stack names no address and the capture names none either. Complete: an older template,
# nothing to record, the teardown goes on. Being updated, whether seen at once or only on a second read
# (an update that began between the two), it waits: the address would be left allocated and unrecorded.
nat_reset; td_nat out2n14a STUB_NAT_EIP=owned STUB_NAT_OUT=none -- --yes || { cat "$WORK/out2n14a"; fail "an older template without the output stopped the teardown"; }
has "delete-stack --stack-name t-network"; hasnt "release-address"
nat_reset; rc=0; td_nat out2n14b STUB_NAT_EIP=owned STUB_NAT_OUT=none STUB_STACK_STATUS=t-network=UPDATE_IN_PROGRESS -- --yes || rc=$?
{ [ "$rc" = 1 ] && grep -q "names no NAT Elastic IP yet" "$WORK/out2n14b"; } || { cat "$WORK/out2n14b"; fail "an updating network stack with no address went on ($rc)"; }
hasnt "delete-stack"
rm -f "$WORK/net-race"; nat_reset; rc=0; td_nat out2n14c STUB_NAT_EIP=owned STUB_NAT_OUT=none STUB_NET_RACE="$WORK/net-race" -- --yes || rc=$?
{ [ "$rc" = 1 ] && grep -q "names no NAT Elastic IP yet" "$WORK/out2n14c"; } || { cat "$WORK/out2n14c"; fail "an update that began between the reads went on ($rc)"; }
hasnt "delete-stack"
# A stack being deleted will name nothing, and a re-run of a cut-off deletion is not held up by that.
nat_reset; td_nat out2n14d STUB_NAT_EIP=owned STUB_NAT_OUT=none STUB_STACK_STATUS=t-network=DELETE_IN_PROGRESS -- --yes || { cat "$WORK/out2n14d"; fail "a network stack being deleted stopped the teardown"; }
# A stack whose first change set never ran holds nothing and never settles: it must stay deletable.
nat_reset; td_nat out2n14e STUB_NAT_EIP=owned STUB_NAT_OUT=none STUB_STACK_STATUS=t-network=REVIEW_IN_PROGRESS -- --yes || { cat "$WORK/out2n14e"; fail "a network stack in REVIEW_IN_PROGRESS stopped the teardown"; }
has "delete-stack --stack-name t-network"
# A capture that names the address is enough to go on, however the stack is changing (seen at once or on the second read).
nat_reset; echo "NatEipAllocationId=eipalloc-REAL" >> "$STATE/params/00-network"
td_nat out2n14f STUB_NAT_EIP=owned STUB_NAT_OUT=none STUB_STACK_STATUS=t-network=UPDATE_IN_PROGRESS -- --yes || { cat "$WORK/out2n14f"; fail "an updating network stack whose capture names the address stopped the teardown"; }
has "delete-stack --stack-name t-network"
rm -f "$WORK/net-race"; nat_reset; echo "NatEipAllocationId=eipalloc-REAL" >> "$STATE/params/00-network"
td_nat out2n14g STUB_NAT_EIP=owned STUB_NAT_OUT=none STUB_NET_RACE="$WORK/net-race" -- --yes || { cat "$WORK/out2n14g"; fail "an update that began between the reads stopped a teardown whose capture names the address"; }
has "delete-stack --stack-name t-network"
# A parameter file whose last line has no newline: the key is added on a line of its own.
nat_reset; printf 'VpcCidr=10.20.0.0/16' > "$STATE/params/00-network"
td_nat out2n13d STUB_NAT_EIP=owned -- --yes || fail "the keep with an unterminated parameter file failed"
grep -qx 'VpcCidr=10.20.0.0/16' "$STATE/params/00-network" || fail "the last parameter was damaged: $(tr '\n' '|' < "$STATE/params/00-network")"
[ "$(cap_param)" = eipalloc-REAL ] || fail "the kept address was not on a line of its own"
# A write that fails while the new lines are added is a failure of the rewrite (the ones before it
# were not the only thing that could go wrong).
: > "$WORK/empty.env"
gen_src="$(sed -n '/^gen_env() {/,/^}/p' "$ECS/teardown.sh")"; rc=0
( eval "$gen_src"; gen_env K v "$WORK/empty.env" > /dev/full ) 2>/dev/null || rc=$?
[ "$rc" != 0 ] || fail "gen_env reported success for a line it could not write"
# A capture that cannot be read is not rewritten from what could be read of it.
nat_reset; chmod a-r "$STATE/env"; rc=0
td_nat out2n13 STUB_NAT_EIP=owned -- --yes --release-nat-eip || rc=$?
chmod u+r "$STATE/env"
[ "$rc" != 0 ] || fail "an unreadable capture did not stop the teardown"
hasnt "delete-stack"
cmp -s "$STATE/env" "$WORK/env.keep" || fail "an unreadable capture was rewritten"
# A parameter file that cannot be read is not replaced by the one line written to it: the release
# is done, the run says the record is not, and what was there stays.
nat_reset; chmod a-r "$STATE/params/00-network"; rc=0
td_nat out2n14 STUB_NAT_EIP=owned -- --yes --release-nat-eip || rc=$?
chmod u+r "$STATE/params/00-network"
{ [ "$rc" = 1 ] && grep -q "could not write NatEipAllocationId" "$WORK/out2n14"; } || { cat "$WORK/out2n14"; fail "a failed rewrite of the parameters ended in success ($rc)"; }
cmp -s "$STATE/params/00-network" "$WORK/00-network.keep" || fail "an unreadable parameter file was replaced"
# A re-run after the network stack is gone reads the address from the capture.
nat_reset; echo "NatEipAllocationId=eipalloc-REAL" >> "$STATE/params/00-network"
td_nat out2n7 STUB_NAT_EIP=owned STUB_NETWORK_GONE=1 -- --yes --release-nat-eip || { cat "$WORK/out2n7"; fail "the re-run failed"; }
has "ec2 release-address --allocation-id eipalloc-REAL"; hasnt "delete-stack --stack-name t-network"
# --dry-run prints the release and writes nothing.
nat_reset; echo "NatEipAllocationId=eipalloc-REAL" >> "$STATE/params/00-network"
td_nat out2n8 STUB_NAT_EIP=owned -- --yes --release-nat-eip --dry-run || fail "--dry-run failed"
grep -q "DRY: ec2 release-address --allocation-id eipalloc-REAL" "$WORK/out2n8" || fail "--dry-run did not show the release"
hasnt "ec2 release-address --allocation-id eipalloc-REAL"
[ -z "$(cap_fate)" ] || fail "--dry-run wrote the capture"
# Both flags at once are refused before anything is read.
nat_reset; rc=0; td_nat out2n9 STUB_NAT_EIP=owned -- --yes --keep-nat-eip --release-nat-eip || rc=$?
[ "$rc" = 2 ] || fail "both flags were accepted ($rc)"
hasnt "delete-stack"
# With a terminal and --yes the run asks after the FQDN: "n" releases, an empty answer keeps.
cat > "$WORK/pty-td.py" <<'PYEOF'
import os, pty, select, sys, time
answers = dict(a.split("=", 1) for a in sys.argv[1].split(",")); cmd = sys.argv[2:]
pid, fd = pty.fork()
if pid == 0:
    os.execvp(cmd[0], cmd)
out = b""; seen = set(); deadline = time.time() + 60
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.5)
    if not r:
        continue
    try:
        chunk = os.read(fd, 4096)
    except OSError:
        break
    if not chunk:
        break
    out += chunk
    for key, ans in answers.items():
        if key not in seen and out.rstrip().endswith(key.encode() + b":"):
            seen.add(key); time.sleep(0.2); os.write(fd, ans.encode() + b"\n")
if time.time() >= deadline:
    os.kill(pid, 9); os.waitpid(pid, 0)
    sys.stdout.buffer.write(out + b"\n[pty-td: timed out waiting for the child]\n")
    sys.exit(124)
_, status = os.waitpid(pid, 0)
sys.stdout.buffer.write(out)
sys.exit(os.waitstatus_to_exitcode(status))
PYEOF
for ans in n ""; do
  nat_reset
  STUB_NAT_EIP=owned python3 -I "$WORK/pty-td.py" "(af.example.test)=af.example.test,[Y/n]=$ans" \
    "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out2n10" 2>&1 \
    || { cat "$WORK/out2n10"; fail "the run on a terminal failed (answer '$ans')"; }
  grep -q "keep the NAT Elastic IP 203.0.113.5" "$WORK/out2n10" || fail "the terminal was not asked about the address"
  if [ "$ans" = n ]; then
    has "ec2 release-address --allocation-id eipalloc-REAL"; [ "$(cap_fate)" = released ] || fail "n did not release"
  else
    hasnt "release-address"; [ "$(cap_fate)" = kept ] || fail "an empty answer did not keep"
  fi
done
nat_reset

echo "== case 2-cpwait: teardown counts the residue only once the CP's task is STOPPED =="
# runningCount reads 0 as soon as the task starts stopping, and the stopping CP still raised a
# slot after the count (measured). With STUB_CP_TASK=stopping the late slot exists only once the
# task has been read as STOPPED, so a count taken earlier misses it.
# stopping-stopped lists the task only under desired STOPPED, the way ECS does after desired 0.
for task in stopping stopping-stopped; do
  : > "$LOG"
  STUB_CP_TASK=$task STUB_SLOTS_LATE=1 \
    "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out2w" </dev/null
  [ "$(grep -c "describe-tasks.*cptask1.*lastStatus" "$LOG")" -ge 2 ] || fail "$task: teardown did not read the CP's task until STOPPED"
  order_again "cptask1 --query tasks[?lastStatus" "ec2 describe-instances"
  has "ec2 terminate-instances --instance-ids i-late-slot"
done
# Setting desired 0 failed for a reason other than the service being gone: still waited on.
: > "$LOG"
STUB_CP_SERVICE=throttle STUB_CP_TASK=stopping STUB_SLOTS_LATE=1 \
  "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out2w1" 2>&1 </dev/null
has "ec2 terminate-instances --instance-ids i-late-slot"
grep -q "could not set af-t-ingress-cp to desired 0" "$WORK/out2w1" || fail "a failed desired 0 was not reported: $(tail -3 "$WORK/out2w1")"
# A task that never stops, or one that cannot be read: the cleanup still runs (a re-run needs
# it to), but the run fails and says to re-run once the CP has stopped.
for knob in STUB_CP_TASK=stuck STUB_CP_TASK=fail; do
  : > "$LOG"
  if env "$knob" AF_CP_TASK_WAIT_SEC=0 \
       "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out2w2" 2>&1 </dev/null; then
    fail "$knob: teardown reported success without a confirmed-stopped CP"
  fi
  grep -q "could not confirm that the CP's task is STOPPED" "$WORK/out2w2" || fail "$knob: no warning at step 1: $(tail -3 "$WORK/out2w2")"
  grep -q "re-run: deploy/aws/ecs/teardown.sh --profile p --region ap-northeast-1 --stack t-ingress --yes" "$WORK/out2w2" \
    || fail "$knob: the failed run did not say how to re-run: $(tail -3 "$WORK/out2w2")"
  has "cloudformation delete-stack --stack-name t-network"
done
# A re-run after the CP service (or the cluster) is gone has no task to wait for and succeeds.
for svc in gone inactive nocluster; do
  : > "$LOG"
  STUB_CP_SERVICE=$svc STUB_CP_TASK=stuck AF_CP_TASK_WAIT_SEC=0 \
    "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out2w3" 2>&1 </dev/null \
    || fail "$svc: teardown failed after the CP service was already gone: $(tail -3 "$WORK/out2w3")"
  hasnt "list-tasks --cluster t-cluster --service-name af-t-ingress-cp"
  grep -q "no CP service left to stop" "$WORK/out2w3" || fail "$svc: a gone CP service was not reported: $(tail -3 "$WORK/out2w3")"
done
# --dry-run writes nothing, so there is no stop to wait for.
: > "$LOG"
STUB_CP_TASK=stuck AF_CP_TASK_WAIT_SEC=0 \
  "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --dry-run > "$WORK/out2w4" 2>&1 </dev/null \
  || fail "a dry run failed on the CP wait: $(tail -3 "$WORK/out2w4")"
hasnt "list-tasks --cluster t-cluster --service-name af-t-ingress-cp"

echo "== case 2a: an SsmPrefix inside /af-ws/ survives the sweep unless --purge-secrets (#4894) =="
# The default prefix: --purge-secrets deletes /af-cp/*, and without it case 2 above showed
# none of it goes.
: > "$LOG"
"$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --purge-secrets > "$WORK/out2a0" </dev/null
has "ssm delete-parameter --name /af-cp/cookie-secret"
has "ssm delete-parameter --name /af-cp/master-key"
# A prefix below /af-ws/: the rest of /af-ws/ is swept, the secrets are not.
: > "$LOG"
STUB_SSM_PREFIX=/af-ws/cp "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out2a1" </dev/null
has "ssm delete-parameter --name /af-ws/alice"
has "ssm delete-parameter --name /af-ws/cpx/stale"
hasnt "ssm delete-parameter --name /af-ws/cp/"
grep -q "keeping /af-ws/cp/\* (2) inside /af-ws/" "$WORK/out2a1" || fail "the sweep did not say it kept the SsmPrefix subtree"
grep -q "kept: .*/af-ws/cp/\*" "$WORK/out2a1" || fail "the summary did not name the kept SsmPrefix"
: > "$LOG"
STUB_SSM_PREFIX=/af-ws/cp "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --purge-secrets > "$WORK/out2a2" </dev/null
has "ssm delete-parameter --name /af-ws/alice"
has "ssm delete-parameter --name /af-ws/cp/cookie-secret"
has "ssm delete-parameter --name /af-ws/cp/master-key"
# SsmPrefix=/af-ws itself: everything under it is the secrets' subtree, so nothing is swept
# and the operator is told what that leaves behind.
: > "$LOG"
STUB_SSM_PREFIX=/af-ws "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out2a4" </dev/null
hasnt "ssm delete-parameter --name /af-ws/"
grep -q "SsmPrefix is /af-ws itself" "$WORK/out2a4" || fail "SsmPrefix=/af-ws kept the whole sweep without saying so"
: > "$LOG"
STUB_SSM_PREFIX=/af-ws "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --purge-secrets > "$WORK/out2a5" </dev/null
has "ssm delete-parameter --name /af-ws/alice"
has "ssm delete-parameter --name /af-ws/engines/llm/active"
has "ssm delete-parameter --name /af-ws/master-key"
# The live SsmPrefix cannot be read: the capture's value is used, and with no value in the
# capture either nothing under /af-ws/ is swept on the /af-cp guess.
cp "$STATE/params/30-ingress" "$WORK/30-ingress.orig"
sed -i 's|^SsmPrefix=.*|SsmPrefix=/af-ws/cp|' "$STATE/params/30-ingress"
: > "$LOG"
STUB_SSM_PREFIX=/af-ws/cp STUB_SSM_PREFIX_UNREADABLE=1 \
  "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out2a6" </dev/null
has "ssm delete-parameter --name /af-ws/alice"
hasnt "ssm delete-parameter --name /af-ws/cp/"
sed -i '/^SsmPrefix=/d' "$STATE/params/30-ingress"
: > "$LOG"
STUB_SSM_PREFIX=/af-ws/cp STUB_SSM_PREFIX_UNREADABLE=1 \
  "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out2a7" </dev/null
hasnt "ssm delete-parameter --name /af-ws/"
grep -q "SsmPrefix could not be read" "$WORK/out2a7" || fail "an unread SsmPrefix kept /af-ws/ without saying why"
: > "$LOG"
STUB_SSM_PREFIX=/af-ws/cp STUB_SSM_PREFIX_UNREADABLE=1 \
  "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --purge-secrets > "$WORK/out2a8" </dev/null
has "ssm delete-parameter --name /af-ws/cp/cookie-secret"
cp "$WORK/30-ingress.orig" "$STATE/params/30-ingress"

echo "== case 2b: standup refuses a retain data stack name its backup vault cannot carry =="
: > "$LOG"
if "$ECS/standup.sh" --profile p5 --region ap-northeast-1 --stack t-ingress > "$WORK/out2b" 2>&1 </dev/null; then
  fail "standup accepted a 38-character data stack name under retain"
fi
grep -q "must be at most 37" "$WORK/out2b" || fail "standup did not say why the data stack name was refused"
hasnt "cloudformation deploy"

echo "== case 3: standup order and the launch template hand-off =="
: > "$LOG"
"$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out3" </dev/null
# A too-short stored key is flagged without printing it; a long one is not (#3499).
grep -q "cookie-secret is shorter than 32 bytes" "$WORK/out3" || fail "standup did not flag the short cookie secret"
! grep -q "master-key is shorter" "$WORK/out3" || fail "standup flagged a 32-byte master key"
! grep -qF -e "fake-short-cookie-value" -e "00112233445566778899aabb" "$WORK/out3" || fail "standup printed a stored key value"
order "cloudformation deploy --stack-name t-network" "cloudformation deploy --stack-name t-data"
order "cloudformation deploy --stack-name t-data" "cloudformation deploy --stack-name t-platform"
# 20 creates the ECR. The image goes in after that, and before 30.
order "cloudformation deploy --stack-name t-platform" "crane copy ghcr.io/k-k1/agent-fleet/control-plane:9.9.9-dev-test"
order "crane copy ghcr.io/k-k1/agent-fleet/workspace:9.9.9-dev-test-ecs" "cloudformation deploy --stack-name t-pool"
order "cloudformation deploy --stack-name t-pool" "cloudformation deploy --stack-name t-ingress"
# Get a capability wrong and it is refused immediately
grep -q "deploy --stack-name t-data .*CAPABILITY_AUTO_EXPAND" "$LOG" || fail "10-data needs CAPABILITY_AUTO_EXPAND"
grep -q "deploy --stack-name t-data .*CAPABILITY_IAM" "$LOG" || fail "10-data needs CAPABILITY_IAM (the EFS backup role)"
grep -q "deploy --stack-name t-platform .*CAPABILITY_NAMED_IAM" "$LOG" || fail "20-platform needs CAPABILITY_NAMED_IAM"
grep -q "deploy --stack-name t-pool .*CAPABILITY_NAMED_IAM" "$LOG" || fail "40-ec2-pool needs CAPABILITY_NAMED_IAM"
grep -q "deploy --stack-name t-pool .*DataStackName=t-data" "$LOG" || fail "standup.sh did not name this deployment's data stack to 40-ec2-pool (the slots' NFS rule)"
# The rebuilt pool's *new* launch template has to reach 30. Leave the old value in and both
# CFN and the CP succeed while the slots alone never come up again.
grep -q "deploy --stack-name t-ingress .*Ec2SlotLaunchTemplate=lt-NEW" "$LOG" || fail "30-ingress got a stale launch template"
hasnt "Ec2SlotLaunchTemplate=lt-OLD"
grep -q "deploy --stack-name t-ingress .*ImageTag=9.9.9-dev-test" "$LOG" || fail "30-ingress did not get the deployed tag"
grep -q "deploy --stack-name t-ingress .*CAPABILITY_NAMED_IAM" "$LOG" || fail "30-ingress needs CAPABILITY_NAMED_IAM (its home-ops policy)"
iam_caps
# Speech is opt-in and this capture did not opt in, so nothing about it may happen. This is
# also the control for case 3f below: without it, a 50-tts step that never ran and a 50-tts
# step that ran for everyone would look the same.
hasnt "deploy --stack-name af-ecs-tts"
hasnt "TtsEcsService="
hasnt "AF_VOICEVOX_URL"
hasnt "voicevox_engine"
# The same control for the inference engines: they are opt-in too, and a GPU box that
# appears because a template exists in the repo is $918/month.
hasnt "deploy --stack-name af-ecs-engines"
hasnt "EnginesSsmParam="
hasnt "ggml-org/llama.cpp"
# Does the flag reach the value that is actually passed? Passing the check and then standing
# up on the default value is something that really happened.
: > "$LOG"
"$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --cp-arch arm64 > /dev/null </dev/null
grep -q "deploy --stack-name t-ingress .*CpArch=arm64" "$LOG" || fail "--cp-arch did not reach the CFN parameters"
if grep -q "deploy --stack-name t-ingress .*CpArch=x86_64" "$LOG"; then fail "the captured CpArch overrode the flag"; fi

echo "== case 3f: the speech engine is built between the pool and ingress (ADR 0070) =="
#
# 50-tts is optional and deployed LATE, and both facts are what make the order fragile:
#
#   - after 20-platform, because it imports the cluster, the exec role and the namespace;
#   - BEFORE 30-ingress, because 30-ingress is handed its two outputs. Slip it after and the
#     stack deploys perfectly while the CP never learns where the engine is — the feature
#     just silently stays on Polly, which is exactly what ADR 0070 found had been true since
#     ADR 0013;
#   - the image can only be copied in AFTER the stack exists, since 50-tts owns the ECR
#     repository;
#   - and the freshly created service must be scaled to 0. CloudFormation starts a new
#     service at desired 1 (the template omits DesiredCount on purpose so that later updates
#     leave the count alone), so forgetting this leaves a $0.12/hour engine running that
#     nobody asked for.
: > "$LOG"
"$ECS/standup.sh" --profile p3 --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out3f" </dev/null
order "cloudformation deploy --stack-name t-pool" "cloudformation deploy --stack-name af-ecs-tts"
order "cloudformation deploy --stack-name af-ecs-tts" "cloudformation deploy --stack-name t-ingress"
# The image goes in BEFORE the stack, not after. CloudFormation blocks on ECS service
# stabilisation, so a service created against an empty repository leaves the stack in
# CREATE_IN_PROGRESS repeating CannotPullContainerError — and no later step can rescue it,
# because the deploy never returns. Measured on the first real stand-up of this template;
# the repository is a 20-platform resource so that this ordering is possible at all.
order "crane copy docker.io/voicevox/voicevox_engine:cpu-ubuntu24.04-0.25.2" "cloudformation deploy --stack-name af-ecs-tts"
order "cloudformation deploy --stack-name t-platform" "crane copy docker.io/voicevox/voicevox_engine:cpu-ubuntu24.04-0.25.2"
has "ecs update-service --cluster t-cluster --service af-af-ecs-tts-voicevox --desired-count 0"
order "cloudformation deploy --stack-name af-ecs-tts" "ecs update-service --cluster t-cluster --service af-af-ecs-tts-voicevox --desired-count 0"
# The values 30-ingress is given come from the stack's outputs, not from the capture.
grep -q "deploy --stack-name t-ingress .*TtsEcsService=af-af-ecs-tts-voicevox" "$LOG" \
  || fail "30-ingress did not get the engine's service name (the CP would never drive it)"
grep -q "deploy --stack-name t-ingress .*VoicevoxUrl=http://voicevox.af.internal:50021" "$LOG" \
  || fail "30-ingress did not get the engine's URL (the CP would keep its 127.0.0.1 default)"
# An engine that is already there is somebody's running engine. Re-running a stand-up from
# the middle must not stop it.
: > "$LOG"
STUB_TTS_EXISTS=1 "$ECS/standup.sh" --profile p3 --region ap-northeast-1 --stack t-ingress --yes > /dev/null </dev/null
hasnt "--service af-af-ecs-tts-voicevox --desired-count 0"

echo "== case 3g: the inference engines are built between speech and ingress (ADR 0071) =="
#
# The same ordering trap as 50-tts, with a more expensive failure at the end of it:
#
#   - after 20-platform (it imports the cluster, the exec role, the namespace and the
#     af-llamacpp repository) and BEFORE 30-ingress (which is handed EnginesSsmParam —
#     slip it after and everything deploys while the CP never learns the engine exists);
#   - the image goes into ECR BEFORE the stack, for the CloudFormation-stabilisation reason
#     50-tts documents above, and for a measured one: GHCR through the NAT is 12-14 MB/s;
#   - the engine's own --api-key is generated into SSM if it is not there, because the task
#     cannot start without it and the failure reads as a broken stack, not a missing secret;
#   - and the freshly created service must be scaled to 0.
: > "$LOG"
"$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out3g" 2>&1 </dev/null || { cat "$WORK/out3g"; fail "standup for p4 failed"; }
order "cloudformation deploy --stack-name t-pool" "cloudformation deploy --stack-name af-ecs-engines"
order "cloudformation deploy --stack-name af-ecs-engines" "cloudformation deploy --stack-name t-ingress"
order "crane copy ghcr.io/ggml-org/llama.cpp:server-cuda" "cloudformation deploy --stack-name af-ecs-engines"
order "cloudformation deploy --stack-name t-platform" "crane copy ghcr.io/ggml-org/llama.cpp:server-cuda"
grep -q "deploy --stack-name af-ecs-engines .*CAPABILITY_NAMED_IAM" "$LOG" \
  || fail "60-engines creates named IAM roles and needs CAPABILITY_NAMED_IAM"
has "ssm put-parameter --cli-input-json"
has "ecs update-service --cluster t-cluster --service af-af-ecs-engines-llm --desired-count 0"
order "cloudformation deploy --stack-name af-ecs-engines" "ecs update-service --cluster t-cluster --service af-af-ecs-engines-llm --desired-count 0"
# The image role (ADR 0071 P1, ComfyUI since ADR 0083) is the same shape, with two differences
# that are easy to get wrong: its image comes from a different upstream, and it has NO
# generated key at all (ComfyUI has no authentication option — the security group is the whole
# of it).
order "crane copy ghcr.io/k-k1/agent-fleet/comfyui:v0.37.0" "cloudformation deploy --stack-name af-ecs-engines"
has "ecs update-service --cluster t-cluster --service af-af-ecs-engines-image --desired-count 0"
grep -q "deploy --stack-name t-ingress .*EnginesSsmParam=/af-ws/engines" "$LOG" \
  || fail "30-ingress did not get the engine table's SSM name (the gateway would 404)"
# ⚠️ The key is machine-generated and must never reach an argument. An argv is in
# /proc/<pid>/cmdline for anything on the host to read, and it lands in every shell trace and
# command log that happens to be on — which is exactly how this check first fired.
if grep -qE "put-parameter .*--value [A-Za-z0-9]{20,}" "$LOG"; then fail "the generated engine key was passed as an argument"; fi
# An engine that already exists is somebody's running engine — and a GPU one, so stopping it
# mid-answer also throws away a nine-minute cold start.
: > "$LOG"
STUB_ENGINES_EXISTS=1 STUB_ENGINE_KEY_EXISTS=1 "$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes > /dev/null </dev/null
hasnt "--service af-af-ecs-engines-llm --desired-count 0"
hasnt "--service af-af-ecs-engines-image --desired-count 0"
# And a key that is already there is never rotated: the CP is holding the old value, and
# replacing it under a running engine locks the gateway out of it.
hasnt "ssm put-parameter"
# A deployment that runs only an LLM must not pay for an image it will never start.
# The condition is the same one that decides whether the service exists at all — without
# ImageEnabled 60-engines creates no image service, so there is nothing to pull.
: > "$LOG"
printf 'ServiceConnectNamespace=af.internal\nLlmEnabled=true\n' > "$STATE4/params/60-engines"
"$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes > /dev/null </dev/null
hasnt "crane copy ghcr.io/k-k1/agent-fleet/comfyui"
has "crane copy ghcr.io/ggml-org/llama.cpp:server-cuda"
# Every llm copy reads the digest back from ECR afterwards, so what actually landed is in the
# stand-up's own output even when nobody pinned one on purpose (the tag is a moving target
# otherwise — docs/log/99 §12.3).
has "crane digest 123456789012.dkr.ecr.ap-northeast-1.amazonaws.com/af-llamacpp:server-cuda"

echo "== case 3g-2: --llm-digest pins the crane copy source, not the destination tag =="
# LlmImageTag (and so 60-engines' `!Ref LlmImageTag`) must not move — only WHICH content that
# ECR tag holds. Passing the check and then standing up on the floating tag anyway is exactly
# the failure mode this flag exists to close.
: > "$LOG"
PIN="sha256:1111111111111111111111111111111111111111111111111111111111111111"
PIN_HEX="${PIN#sha256:}"
# The fake crane digest echoes back what THIS copy actually put in ECR, matching the requested
# pin — this run's copy really did fetch it, so the read-back must agree.
STUB_CRANE_DIGEST="$PIN_HEX" "$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes --llm-digest "$PIN" \
  > "$WORK/out3g2" 2>&1 </dev/null || { cat "$WORK/out3g2"; fail "standup with --llm-digest failed"; }
has "crane copy ghcr.io/ggml-org/llama.cpp@$PIN 123456789012.dkr.ecr.ap-northeast-1.amazonaws.com/af-llamacpp:server-cuda"
hasnt "crane copy ghcr.io/ggml-org/llama.cpp:server-cuda"
has "crane digest 123456789012.dkr.ecr.ap-northeast-1.amazonaws.com/af-llamacpp:server-cuda"
# A malformed digest is refused before anything is built, not handed to crane to fail on.
"$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes --llm-digest not-a-digest \
  >/dev/null 2>"$WORK/out3g2.err" </dev/null && fail "a malformed --llm-digest was accepted"
grep -q -- "--llm-digest" "$WORK/out3g2.err" || fail "the malformed --llm-digest was not explained"

echo "== case 3g-3: a repeat stand-up (image already in ECR) still records the digest =="
# The common case once af-llamacpp is no longer empty: the crane copy above never runs, so the
# digest read-back has to happen on THIS branch too, not just after a fresh copy.
: > "$LOG"
STUB_LLM_IN_ECR=1 STUB_CRANE_DIGEST="$PIN_HEX" \
  "$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes \
  > "$WORK/out3g3" 2>&1 </dev/null || { cat "$WORK/out3g3"; fail "standup failed with the image already in ECR"; }
hasnt "crane copy ghcr.io/ggml-org/llama.cpp"
has "crane digest 123456789012.dkr.ecr.ap-northeast-1.amazonaws.com/af-llamacpp:server-cuda"
has "cloudformation deploy --stack-name af-ecs-engines"

echo "== case 3g-4: --llm-digest matching what is already in ECR passes silently =="
: > "$LOG"
STUB_LLM_IN_ECR=1 STUB_CRANE_DIGEST="$PIN_HEX" \
  "$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes --llm-digest "$PIN" \
  > "$WORK/out3g4" 2>&1 </dev/null || { cat "$WORK/out3g4"; fail "standup refused a --llm-digest that matched what was already in ECR"; }
hasnt "crane copy ghcr.io/ggml-org/llama.cpp"
has "cloudformation deploy --stack-name af-ecs-engines"

echo "== case 3g-5: 🔴 --llm-digest that does not match an image already in ECR must fail loudly, not silently no-op =="
# This is the case the flag exists for, and the one a check placed only in the crane-copy branch
# cannot see: a repeat stand-up whose af-llamacpp:server-cuda was copied before this pin was ever
# chosen. The copy above never runs (STUB_LLM_IN_ECR=1), so if verification only lived inside
# that branch, --llm-digest would silently do nothing here and 60-engines would deploy believing
# an image is pinned when it is not — worse than not pinning at all.
: > "$LOG"
OTHER_DIGEST="sha256:2222222222222222222222222222222222222222222222222222222222222222"
STUB_LLM_IN_ECR=1 STUB_CRANE_DIGEST="${OTHER_DIGEST#sha256:}" \
  "$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes --llm-digest "$PIN" \
  >"$WORK/out3g5.out" 2>"$WORK/out3g5.err" </dev/null \
  && fail "a --llm-digest mismatch against what is already in ECR was silently accepted"
grep -q -- "--llm-digest" "$WORK/out3g5.err" || fail "the digest mismatch was not explained"
hasnt "cloudformation deploy --stack-name af-ecs-engines"

echo "== case 3g-6: a failed digest read-back is explained differently from a real mismatch =="
# "Could not read the digest" (ECR auth lapsed, a transient read failure) is not evidence the pin
# is wrong, and must not tell an operator to delete/retag ECR over a read that never happened —
# that is the wrong fix for this failure and could throw away a perfectly good pin.
: > "$LOG"
STUB_LLM_IN_ECR=1 STUB_CRANE_DIGEST_FAILS=1 \
  "$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes --llm-digest "$PIN" \
  >"$WORK/out3g6.out" 2>"$WORK/out3g6.err" </dev/null \
  && fail "a failed digest read-back with --llm-digest set was silently accepted"
hasnt "cloudformation deploy --stack-name af-ecs-engines"
grep -q "could not be read back" "$WORK/out3g6.err" || fail "an unreadable digest was not explained as unreadable"
grep -q -- "most likely copied before this pin was chosen" "$WORK/out3g6.err" \
  && fail "an unreadable digest was explained with the real-mismatch wording (misdirects to delete/retag ECR)"
diff <(sort -u "$WORK/out3g5.err") <(sort -u "$WORK/out3g6.err") >/dev/null \
  && fail "an unreadable digest produced the exact same message as a real mismatch"

echo "== case 3g-7: --comfy-digest pins the ComfyUI copy source, not the destination tag =="
# ImageComfyImageTag looks like a version, but re-dispatching comfyui-image.yml with the same tag
# overwrites it in GHCR, so the tag alone does not say which bytes a stand-up copies.
COMFY_DST="123456789012.dkr.ecr.ap-northeast-1.amazonaws.com/af-comfyui:v0.37.0"
printf 'ServiceConnectNamespace=af.internal\nImageEnabled=true\n' > "$STATE4/params/60-engines"
: > "$LOG"
"$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes > /dev/null </dev/null \
  || fail "standup with only the image role failed"
has "crane copy ghcr.io/k-k1/agent-fleet/comfyui:v0.37.0 $COMFY_DST"
# Unpinned, the read-back still runs, so the output says what was copied.
has "crane digest $COMFY_DST"
: > "$LOG"
STUB_COMFY_DIGEST="$PIN_HEX" "$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes --comfy-digest "$PIN" \
  > "$WORK/out3g7" 2>&1 </dev/null || { cat "$WORK/out3g7"; fail "standup with --comfy-digest failed"; }
has "crane copy ghcr.io/k-k1/agent-fleet/comfyui@$PIN $COMFY_DST"
hasnt "crane copy ghcr.io/k-k1/agent-fleet/comfyui:"
has "crane digest $COMFY_DST"
has "cloudformation deploy --stack-name af-ecs-engines"
"$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes --comfy-digest not-a-digest \
  >/dev/null 2>"$WORK/out3g7.err" </dev/null && fail "a malformed --comfy-digest was accepted"
grep -q -- "--comfy-digest" "$WORK/out3g7.err" || fail "the malformed --comfy-digest was not explained"

echo "== case 3g-8: 🔴 --comfy-digest is checked against an image already in ECR =="
# A repeat stand-up never reaches the copy, so the pin has to be verified on that branch too.
: > "$LOG"
STUB_COMFY_IN_ECR=1 STUB_COMFY_DIGEST="$PIN_HEX" \
  "$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes --comfy-digest "$PIN" \
  > "$WORK/out3g8" 2>&1 </dev/null || { cat "$WORK/out3g8"; fail "standup refused a --comfy-digest that matched what was already in ECR"; }
hasnt "crane copy ghcr.io/k-k1/agent-fleet/comfyui"
has "cloudformation deploy --stack-name af-ecs-engines"
: > "$LOG"
STUB_COMFY_IN_ECR=1 STUB_COMFY_DIGEST="${OTHER_DIGEST#sha256:}" \
  "$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes --comfy-digest "$PIN" \
  >"$WORK/out3g8.out" 2>"$WORK/out3g8.err" </dev/null \
  && fail "a --comfy-digest mismatch against what is already in ECR was silently accepted"
grep -q -- "--comfy-digest" "$WORK/out3g8.err" || fail "the ComfyUI digest mismatch was not explained"
grep -q "af-comfyui:v0.37.0 in ECR" "$WORK/out3g8.err" || fail "the ComfyUI digest mismatch did not name af-comfyui"
hasnt "cloudformation deploy --stack-name af-ecs-engines"

echo "== case 3g-9: an unreadable ComfyUI digest is explained as unreadable =="
: > "$LOG"
STUB_COMFY_IN_ECR=1 STUB_COMFY_DIGEST_FAILS=1 \
  "$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes --comfy-digest "$PIN" \
  >"$WORK/out3g9.out" 2>"$WORK/out3g9.err" </dev/null \
  && fail "a failed ComfyUI digest read-back with --comfy-digest set was silently accepted"
hasnt "cloudformation deploy --stack-name af-ecs-engines"
grep -q "could not be read back" "$WORK/out3g9.err" || fail "an unreadable ComfyUI digest was not explained as unreadable"
grep -q -- "most likely copied before this pin was chosen" "$WORK/out3g9.err" \
  && fail "an unreadable ComfyUI digest was explained with the real-mismatch wording"
# Without a pin, an unreadable digest must not fail a copy that already succeeded.
: > "$LOG"
STUB_COMFY_DIGEST_FAILS=1 "$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes \
  > "$WORK/out3g9b" 2>&1 </dev/null || { cat "$WORK/out3g9b"; fail "an unpinned stand-up failed on an unreadable ComfyUI digest"; }
has "cloudformation deploy --stack-name af-ecs-engines"

# A capture taken before ADR 0072 phase P6 names a model key and says nothing about Enabled,
# because until P6 the key ALSO decided whether the role's service existed. Two things have to
# happen at once here, and either one alone is an outage:
#
#   - the retired parameters must not reach `deploy`, which refuses a key the template does not
#     declare ("Parameters: [LlmModelS3Key] do not exist in the template");
#   - what they implied must be carried over as `<role>Enabled=true`. Drop them without that and
#     the roles fall to the template default, i.e. a plain stack update DELETES a running engine
#     service — silently, with a nine-minute cold start and a GPU box behind it.
: > "$LOG"
printf 'ServiceConnectNamespace=af.internal\nLlmModelS3Key=llm/model.gguf\nImageModelS3Key=image/checkpoints/sd_xl_base_1.0.safetensors\nImageImageTag=master-cuda\n' > "$STATE4/params/60-engines"
"$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes > /dev/null </dev/null
if grep -qE "deploy --stack-name af-ecs-engines .*(LlmModelS3Key|LlmModelIds|LlmContextTokens|LlmMaxOutputTokens|ImageModelS3Key|ImageModelIds)=" "$LOG"; then
  fail "a parameter retired in ADR 0072 P6 was passed to deploy (the CLI refuses it)"
fi
# ImageImageTag was retired separately, by ADR 0083 — a capture from before that still names
# it, and `deploy` refuses it the same way as the six above.
if grep -qE "deploy --stack-name af-ecs-engines .*ImageImageTag=" "$LOG"; then
  fail "ImageImageTag, retired in ADR 0083, was passed to deploy (the CLI refuses it)"
fi
grep -q "deploy --stack-name af-ecs-engines .*LlmEnabled=true" "$LOG" \
  || fail "the llm role implied by LlmModelS3Key was not carried over (the update would delete it)"
grep -q "deploy --stack-name af-ecs-engines .*ImageEnabled=true" "$LOG" \
  || fail "the image role implied by ImageModelS3Key was not carried over"
# And the image is read the same way, so the role is never created against an empty ECR
# repository — the stabilisation trap the ordering above exists for.
has "crane copy ghcr.io/k-k1/agent-fleet/comfyui"
printf 'ServiceConnectNamespace=af.internal\nLlmEnabled=true\nImageEnabled=true\n' > "$STATE4/params/60-engines"

# 🔴 `ImageEngine` is gone from the template (ADR 0083 retired the engine it chose; the
# parameter outlived its last `!If` by a release), so a captured value of ANY spelling has to be
# dropped rather than only the retired one: `deploy` refuses a key the template does not
# declare, which makes `comfy` as fatal as `sdcpp`. Both are asked, so a conditional drop that
# only knew about `sdcpp` fails this.
for stale_engine in sdcpp comfy; do
  : > "$LOG"
  printf 'ServiceConnectNamespace=af.internal\nLlmEnabled=true\nImageEnabled=true\nImageEngine=%s\n' \
    "$stale_engine" > "$STATE4/params/60-engines"
  "$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes > /dev/null </dev/null
  if grep -qE "deploy --stack-name af-ecs-engines .*ImageEngine=" "$LOG"; then
    fail "a captured ImageEngine=$stale_engine reached deploy (the template no longer declares it)"
  fi
done
printf 'ServiceConnectNamespace=af.internal\nLlmEnabled=true\nImageEnabled=true\n' > "$STATE4/params/60-engines"

# How the image role's box is bought is an OFFER now (ADR 0075), and the offers are a captured
# parameter like any other: a path that quietly dropped ImageOffers would put the deployment
# back on plain on-demand while the capture says otherwise, and nothing would say so.
: > "$LOG"
printf 'ServiceConnectNamespace=af.internal\nLlmEnabled=true\nImageEnabled=true\nImageOffers=spot3|Spot|22000|g6.xlarge|4-8|15000-65536|1.57|spot\n' > "$STATE4/params/60-engines"
"$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes > /dev/null </dev/null
grep -q "deploy --stack-name af-ecs-engines .*ImageOffers=" "$LOG" \
  || fail "ImageOffers did not reach the deploy (the box would never be tried on Spot)"

# 🔴 And the parameter it REPLACES must not: ImageCapacityOptionType is gone from the template,
# and `cloudformation deploy` refuses a key it is given and does not know, so a capture holding
# the old line would fail the stand-up outright rather than deploy without it.
: > "$LOG"
printf 'ServiceConnectNamespace=af.internal\nLlmEnabled=true\nImageEnabled=true\nImageCapacityOptionType=SPOT\n' > "$STATE4/params/60-engines"
"$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes > /dev/null </dev/null
if grep -q "deploy --stack-name af-ecs-engines .*ImageCapacityOptionType=" "$LOG"; then
  fail "a parameter retired in ADR 0075 was passed to deploy (the CLI refuses it)"
fi
printf 'ServiceConnectNamespace=af.internal\nLlmEnabled=true\nImageEnabled=true\n' > "$STATE4/params/60-engines"

# 🔴 Same again for the Managed Instances requirement block, retired in ADR 0077 (the offer's
# own type set is the requirement now). A deployment that has been running since ADR 0071 has
# every one of these in its capture, and one of them reaching `deploy` stops the stand-up.
: > "$LOG"
printf 'ServiceConnectNamespace=af.internal\nLlmEnabled=true\nImageEnabled=true\nLlmAllowedInstanceTypes=g6.xlarge,g5.xlarge\nLlmAcceleratorMemMinMiB=21000\nLlmVCpuMin=4\nLlmVCpuMax=8\nLlmMemMinMiB=15000\nLlmMemMaxMiB=65536\nLlmUseLocalStorage=true\nLlmScaleInAfter=-2\nImageAllowedInstanceTypes=g6.xlarge\nImageUseLocalStorage=true\nLlmStorageGiB=120\n' > "$STATE4/params/60-engines"
"$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes > /dev/null </dev/null
if grep -qE "deploy --stack-name af-ecs-engines .*(AllowedInstanceTypes|AcceleratorMemMinMiB|VCpuMin|VCpuMax|MemMinMiB|MemMaxMiB|UseLocalStorage|ScaleInAfter)=" "$LOG"; then
  fail "a parameter retired in ADR 0077 was passed to deploy (the CLI refuses it)"
fi
# ...and the one that survived the cull must still get through: <Role>StorageGiB stayed and
# changed meaning (the box's root volume), so dropping it with its neighbours would silently
# put every deployment back on the AMI's 30 GiB default.
grep -q "deploy --stack-name af-ecs-engines .*LlmStorageGiB=120" "$LOG" \
  || fail "LlmStorageGiB was dropped with the ADR 0077 parameters (it sizes the root volume now)"
printf 'ServiceConnectNamespace=af.internal\nLlmEnabled=true\nImageEnabled=true\n' > "$STATE4/params/60-engines"

# 🔴 And the parameter ADR 0077 RE-MEANT is dropped only when it still holds the OLD default.
# `<Role>OfferBudgetSec` stopped bounding "how long to wait for this offer's box" and started
# bounding "how long the box that was bought may take to register"; a captured 180 is the old
# meaning's default and would silently halve the new ceiling, while a value somebody chose must
# survive a stand-up like any other.
: > "$LOG"
printf 'ServiceConnectNamespace=af.internal\nLlmEnabled=true\nImageEnabled=true\nLlmOfferBudgetSec=180\nImageOfferBudgetSec=600\n' > "$STATE4/params/60-engines"
"$ECS/standup.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --yes > /dev/null </dev/null
if grep -q "deploy --stack-name af-ecs-engines .*LlmOfferBudgetSec=" "$LOG"; then
  fail "a captured LlmOfferBudgetSec=180 was passed on (it means something else since ADR 0077)"
fi
grep -q "deploy --stack-name af-ecs-engines .*ImageOfferBudgetSec=600" "$LOG" \
  || fail "a chosen ImageOfferBudgetSec was dropped (only the old DEFAULT may be dropped)"
printf 'ServiceConnectNamespace=af.internal\nLlmEnabled=true\nImageEnabled=true\n' > "$STATE4/params/60-engines"

# 🔴 The box is the Control Plane's to buy now (ADR 0077): one launch template per role, the
# role's name written into the ECS agent's attributes, and the service placed by that attribute.
# Each of the three is load-bearing on its own - a template without the attribute gives a box
# nothing will be placed on, and a service without the constraint places the engine on a slot.
for role in llm image; do
  grep -q "LaunchTemplateName: !Sub \"af-\${AWS::StackName}-engine-$role\"" "$ECS/cfn/60-engines.yaml" \
    || fail "the $role role has no launch template (the CP has nothing to buy a box from)"
  grep -q "ECS_INSTANCE_ATTRIBUTES={\"af-role\":\"engine-$role\"}" "$ECS/cfn/60-engines.yaml" \
    || fail "the $role launch template does not write af-role into /etc/ecs/ecs.config"
  grep -q "attribute:af-role == engine-$role" "$ECS/cfn/60-engines.yaml" \
    || fail "the $role service lost its placement constraint (it could land on a slot)"
done
grep -q "ImageId: resolve:ssm:/aws/service/ecs/optimized-ami/amazon-linux-2023/gpu/recommended/image_id" \
  "$ECS/cfn/60-engines.yaml" \
  || fail "the engine AMI is no longer EC2's resolve:ssm: on the public GPU parameter (ADR 0077 decision 7)"
# 🔴 ...and the caller of CreateFleet has to be able to READ that parameter. Measured in ADR 0077's
# P0 run: without ssm:GetParameters the call fails top-level with SsmAccessDenied, naming neither
# the action nor the parameter - i.e. an engine that never starts and a message nobody can act on.
grep -q "parameter/aws/service/ecs/optimized-ami/\*" "$ECS/cfn/60-engines.yaml" \
  || fail "CpIngestPolicy cannot read the AMI parameter (CreateFleet fails with SsmAccessDenied)"
# 🔴 The instance store carries the models (Docker's data-root moves, the anonymous volume
# follows), and losing this line is a start that is merely SLOW - about 2x, measured under
# Managed Instances. Nothing else would report it.
[ "$(grep -c "awk '/Instance Storage/" "$ECS/cfn/60-engines.yaml")" = 2 ] \
  || fail "a launch template stopped putting Docker's data-root on the instance store (ADR 0077 open question 8)"
if grep -q "AWS::ECS::CapacityProvider" "$ECS/cfn/60-engines.yaml"; then
  fail "60-engines still creates a capacity provider (ADR 0077 removed all three)"
fi
if grep -q "MANAGED_INSTANCES" "$ECS/cfn/60-engines.yaml"; then
  fail "a task definition still requires MANAGED_INSTANCES (it cannot be placed on an EC2 box)"
fi

echo "== case 3g-efs: standup hands the EFS backup state of the data stack to 30-ingress =="
# Only a confirmed verdict is written. An unreadable stack must not be turned into "missing"
# (a false banner), and must not overwrite an earlier value either: nothing is passed.
efs_standup() { # <profile> [VAR=val ...] -> $WORK/out3e
  local prof="$1"; shift
  : > "$LOG"
  env "$@" "$ECS/standup.sh" --profile "$prof" --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out3e" 2>&1 </dev/null \
    || { cat "$WORK/out3e"; fail "standup for $prof failed"; }
}
efs_standup p2 STUB_VAULT=ok
grep -q "deploy --stack-name t-ingress .*EfsBackup=present" "$LOG" || fail "retain + vault + plan did not give EfsBackup=present"
efs_standup p2
grep -q "deploy --stack-name t-ingress .*EfsBackup=missing" "$LOG" || fail "retain without a vault did not give EfsBackup=missing"
efs_standup p2 STUB_VAULT=noplan
grep -q "deploy --stack-name t-ingress .*EfsBackup=missing" "$LOG" || fail "a plan selecting another file system did not give EfsBackup=missing"
# ...including a value the capture itself holds: it is a snapshot, and the live stack may have moved on.
for stale in present missing; do
  echo "EfsBackup=$stale" >> "$STATE2/params/30-ingress"
  efs_standup p2 STUB_VAULT=fail
  if grep -q "deploy --stack-name t-ingress .*EfsBackup=" "$LOG"; then fail "an unreadable data stack still passed the captured EfsBackup=$stale"; fi
  sed -i '/^EfsBackup=/d' "$STATE2/params/30-ingress"
done
efs_standup p
grep -q "deploy --stack-name t-ingress .*EfsBackup=off" "$LOG" || fail "Persistence=delete did not give EfsBackup=off"

echo "== case 3h: update.sh carries a pre-P6 role over instead of deleting it =="
#
# update.sh redeploys 60-engines on every release and passes NO parameters, which is normally
# the safe thing: CloudFormation keeps every parameter at its previous value. ADR 0072 phase P6
# turned that into a hazard. `<Role>ModelS3Key` used to decide whether the role's SERVICE
# existed, and it is gone; a deployment that switched a role on by naming a key has
# `<Role>Enabled` empty, so "keep the previous value" now means NO SERVICE. The failure mode is
# the bad one: the update SUCCEEDS and the engine is deleted. Measured 2026-09-11 - the
# production deployment has both roles in exactly that state.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 STUB_ENGINES_PRE_P6=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3h" 2>&1 \
  || { cat "$WORK/out3h"; fail "update.sh failed against a pre-P6 engine stack"; }
# The slot pool rides every release too: its user data carries ECS_AWSVPC_BLOCK_IMDS, and a
# pool left on an old template launches every future slot without it.
grep -q "deploy --stack-name t-pool .*40-ec2-pool.yaml.*CAPABILITY_NAMED_IAM" "$LOG" \
  || fail "update.sh did not redeploy the slot pool (new slots would miss the IMDS block)"
grep -q "deploy --stack-name t-pool .*--parameter-overrides DataStackName=t-data" "$LOG" \
  || fail "update.sh did not name this deployment's data stack to 40-ec2-pool (the slots' NFS rule)"
grep -q "deploy --stack-name af-ecs-engines .*--parameter-overrides LlmEnabled=true ImageEnabled=true" "$LOG" \
  || fail "update.sh did not carry the roles over (this update would delete both engine services)"
grep -q "LlmEnabled=true (it was implied by LlmModelS3Key" "$WORK/out3h" \
  || fail "the translation happened without saying so (an operator cannot see what changed)"
# The retired parameters themselves must never be passed: the template no longer declares them
# and `deploy` refuses a key it does not know.
if grep -qE "deploy --stack-name af-ecs-engines .*(LlmModelS3Key|ImageModelS3Key|LlmModelIds)=" "$LOG"; then
  fail "update.sh passed a parameter retired in ADR 0072 P6"
fi
# And 30-ingress still gets ImageTag and nothing else - the engine gate must not leak into the
# call the comment above it says never to add a parameter to. The one exception is EfsBackup,
# the data stack's backup state for the Console's warning (the stub's data stack is
# Persistence=delete, so "off").
grep -q "deploy --stack-name t-ingress .*--parameter-overrides ImageTag=9.9.9-dev-test EfsBackup=off --no-fail" "$LOG" \
  || fail "the ingress deploy overrides something besides ImageTag and EfsBackup"
grep -q "deploy --stack-name t-ingress .*CAPABILITY_NAMED_IAM" "$LOG" \
  || fail "update.sh deploys 30-ingress without CAPABILITY_NAMED_IAM (InsufficientCapabilitiesException)"
iam_caps

# A deployment already through P6 has no model key to read, and then this is byte for byte the
# update it always was. Without this the gate could pass by always sending the parameter, which
# would overwrite an administrator who deliberately switched a role OFF.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3h2" 2>&1 \
  || { cat "$WORK/out3h2"; fail "update.sh failed against a post-P6 engine stack"; }
grep -q "deploy --stack-name af-ecs-engines" "$LOG" || fail "60-engines was not deployed at all"
if grep -q "deploy --stack-name af-ecs-engines .*--parameter-overrides" "$LOG"; then
  fail "a post-P6 stack was given parameters it does not need"
fi

# A side stack that fails and rolls back (#3555) must not strand the CP on the old release:
# 30-ingress is still deployed, the run ends non-zero, and the summary names the stack.
# side_case <out> <stack> <label> VAR=val...: one failing side stack.
side_case() {
  local out="$1" stack="$2" label="$3" rc=0; shift 3
  : > "$LOG"
  env VERSION=9.9.9-dev-test STUB_ECR_HAS=1 "$@" \
    "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/$out" 2>&1 || rc=$?
  [ "$rc" != 0 ] || { cat "$WORK/$out"; fail "update.sh exited 0 although $stack failed"; }
  has "deploy --stack-name $stack"
  has "deploy --stack-name t-ingress"
  order "deploy --stack-name $stack" "deploy --stack-name t-ingress"
  if ! grep -q "FAILED: .*side stacks did not deploy" "$WORK/$out" || ! grep -q "$stack ($label" "$WORK/$out"; then
    cat "$WORK/$out"; fail "the summary does not name the failed side stack $stack"
  fi
}
side_case out3s af-ecs-engines 60-engines STUB_ENGINES_LIVE=1 STUB_ENGINES_DEPLOY_FAIL=1
side_case out3s2 af-ecs-tts 50-tts STUB_TTS_LIVE=1 STUB_TTS_DEPLOY_FAIL=1

# --dry-run has to SHOW the translation. An operator reads the plan to decide whether to run it,
# and "Enabled is about to be set" is the one thing in this deploy worth reading.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 STUB_ENGINES_PRE_P6=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --dry-run > "$WORK/out3h3" 2>&1 \
  || { cat "$WORK/out3h3"; fail "update.sh --dry-run failed"; }
grep -q "DRY: aws cloudformation deploy --stack-name af-ecs-engines .*--parameter-overrides LlmEnabled=true ImageEnabled=true" "$WORK/out3h3" \
  || fail "--dry-run did not show the planned translation"
hasnt "cloudformation deploy --stack-name af-ecs-engines --template-file"   # nothing was run

echo "== case 3h-home: update.sh stops before anything runs when 10-data lacks HomeOpsEfsRoleArn / CpDataEfsId / HomeOpsSgId or cannot be found =="
for knob in STUB_NO_HOME_ROLE STUB_NO_CP_DATA STUB_NO_HOME_SG STUB_INGRESS_UNREADABLE; do
  : > "$LOG"
  if env "$knob=1" VERSION=9.9.9-dev-test STUB_ECR_HAS=1 \
    "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3hh" 2>&1; then
    cat "$WORK/out3hh"; fail "update.sh went on with $knob=1"
  fi
  grep -q "Nothing was changed\|nothing was changed" "$WORK/out3hh" || { cat "$WORK/out3hh"; fail "$knob: no diagnosis"; }
  hasnt "cloudformation deploy"   # 20-platform and 30-ingress untouched
done

echo "== case 3h-ws: update.sh and standup.sh hand 00-network's workspace subnets to 30-ingress (#2716) =="
# A fact of the network stack, passed on every run; a network stack without the output passes
# nothing (the case above pins that byte for byte) and says so.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_WS_SUBNETS=subnet-0a,subnet-0b \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3hw" 2>&1 \
  || { cat "$WORK/out3hw"; fail "update.sh failed with workspace subnets"; }
grep -q "describe-stacks --stack-name t-network .*OutputKey=='WorkspaceSubnets'" "$LOG" \
  || fail "update.sh did not read the workspace subnets from the ingress stack's NetworkStackName"
grep -q "deploy --stack-name t-ingress .*--parameter-overrides ImageTag=9.9.9-dev-test EfsBackup=off WorkspaceSubnets=subnet-0a,subnet-0b --no-fail" "$LOG" \
  || fail "update.sh did not pass WorkspaceSubnets to 30-ingress"
grep -q "has no WorkspaceSubnets output" "$WORK/out3h" \
  || fail "update.sh against a network stack without workspace subnets did not say so"
efs_standup p STUB_WS_SUBNETS=subnet-0a,subnet-0b
grep -q "deploy --stack-name t-ingress .*WorkspaceSubnets=subnet-0a,subnet-0b" "$LOG" \
  || fail "standup.sh did not pass the network stack's WorkspaceSubnets to 30-ingress"
# A live network stack without S3EndpointEnabled may still run workspaces in its private subnets:
# standup must not switch the endpoint on for it; one that has the switch keeps its value.
grep -q "deploy --stack-name t-network .*S3EndpointEnabled=false" "$LOG" \
  || fail "standup.sh switched the S3 endpoint on for a live network stack older than the switch"
efs_standup p STUB_S3EP=true
if grep -q "S3EndpointEnabled=" "$LOG"; then fail "standup.sh overrode a live S3EndpointEnabled"; fi
# The capture's value is a snapshot of old subnet ids; it must never reach the deploy.
echo "WorkspaceSubnets=subnet-stale" >> "$STATE/params/30-ingress"
efs_standup p
if grep -q "WorkspaceSubnets=subnet-stale" "$LOG"; then fail "standup.sh passed the captured WorkspaceSubnets"; fi
sed -i '/^WorkspaceSubnets=/d' "$STATE/params/30-ingress"

echo "== case 3h-egress: the egress gateway's address and token secret reach 30-ingress (#2717) =="
SECRET_ARN="arn:aws:secretsmanager:ap-northeast-1:123456789012:secret:af-t-network-egress-token-eni-1-AbCdEf"
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_EGRESS_ADDR=10.20.0.50:3128 STUB_EGRESS_SECRET="$SECRET_ARN" \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3he" 2>&1 \
  || { cat "$WORK/out3he"; fail "update.sh failed with an egress gateway"; }
grep -q "deploy --stack-name t-ingress .*EgressProxyAddr=10.20.0.50:3128 EgressTokenSecretArn=$SECRET_ARN" "$LOG" \
  || fail "update.sh did not pass the egress gateway's address and secret to 30-ingress"
# Back on nat-gateway: the network has no outputs, the ingress stack still has the secret -> cleared.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ING_EGRESS="$SECRET_ARN" \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3he2" 2>&1 \
  || { cat "$WORK/out3he2"; fail "update.sh failed clearing the egress gateway"; }
grep -q "deploy --stack-name t-ingress .*EgressProxyAddr= EgressTokenSecretArn= " "$LOG" \
  || fail "update.sh did not clear the egress parameters after a switch back to nat-gateway"
efs_standup p STUB_EGRESS_ADDR=10.20.0.50:3128 STUB_EGRESS_SECRET="$SECRET_ARN"
grep -q "deploy --stack-name t-ingress .*EgressProxyAddr=10.20.0.50:3128.*EgressTokenSecretArn=$SECRET_ARN" "$LOG" \
  || fail "standup.sh did not pass the egress gateway's outputs to 30-ingress"
grep -q "runs the egress gateway" "$WORK/out3e" || fail "standup.sh did not warn about the egress gateway"
grep -q "pause.sh refuses" "$WORK/out3e" && fail "standup.sh still says pause.sh refuses the gateway (#2729)"
# It waits for the gateway's first policy once the CP is up, and says when it has none.
order "cloudformation deploy --stack-name t-ingress" "ssm send-command --instance-ids i-gw"
grep -q "first policy applied" "$WORK/out3e" || fail "standup.sh did not report the egress gateway ready"
efs_standup p STUB_EGRESS_ADDR=10.20.0.50:3128 STUB_EGRESS_SECRET="$SECRET_ARN" STUB_GW_PROBE=af-gw-up AF_GATEWAY_WAIT_SEC=0
grep -q "the egress gateway is not ready" "$WORK/out3e" || fail "standup.sh did not warn about a gateway without a policy"
echo "EgressTokenSecretArn=arn:stale" >> "$STATE/params/30-ingress"
efs_standup p
if grep -q "EgressTokenSecretArn=arn:stale" "$LOG"; then fail "standup.sh passed the captured EgressTokenSecretArn"; fi
sed -i '/^EgressTokenSecretArn=/d' "$STATE/params/30-ingress"

echo "== case 3h-archive: the egress archive bucket reaches 20-platform and 30-ingress (#2732) =="
ARCH_B="t-data-egress-archive-123456789012-ap-northeast-1"
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3ha0" 2>&1 \
  || { cat "$WORK/out3ha0"; fail "update.sh failed without an archive bucket"; }
if grep "deploy --stack-name" "$LOG" | grep -q "EgressArchiveBucket"; then
  fail "update.sh passed EgressArchiveBucket on a stack that has no archive"
fi
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ARCHIVE=$ARCH_B \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3ha1" 2>&1 \
  || { cat "$WORK/out3ha1"; fail "update.sh failed with an archive bucket"; }
grep -q "deploy --stack-name t-ingress .*--parameter-overrides ImageTag=9.9.9-dev-test .*EgressArchiveBucket=$ARCH_B --no-fail" "$LOG" \
  || fail "update.sh did not pass the data stack's archive bucket to 30-ingress"
grep -q "deploy --stack-name t-platform .*--parameter-overrides EgressArchiveBucket=$ARCH_B" "$LOG" \
  || fail "update.sh did not pass the data stack's archive bucket to 20-platform's change set"
order "deploy --stack-name t-platform" "deploy --stack-name t-ingress"
# Bucket gone from 10-data while both stacks still name one: both are cleared, not left dangling.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ING_ARCHIVE=$ARCH_B STUB_PLAT_ARCHIVE=$ARCH_B \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3ha2" 2>&1 \
  || { cat "$WORK/out3ha2"; fail "update.sh failed clearing the archive bucket"; }
grep -q "deploy --stack-name t-ingress .*EgressArchiveBucket= --no-fail" "$LOG" \
  || fail "update.sh did not clear EgressArchiveBucket on 30-ingress"
grep -qE "deploy --stack-name t-platform .*--parameter-overrides EgressArchiveBucket=( |$)" "$LOG" \
  || fail "update.sh did not clear EgressArchiveBucket on 20-platform"
# standup.sh: the output of the data stack it just deployed, never the capture.
echo "EgressArchiveBucket=stale-bucket" >> "$STATE/params/30-ingress"
echo "EgressArchiveBucket=stale-bucket" >> "$STATE/params/20-platform"
efs_standup p STUB_ARCHIVE=$ARCH_B
grep -q "deploy --stack-name t-platform .*EgressArchiveBucket=$ARCH_B" "$LOG" \
  || fail "standup.sh did not pass the archive bucket to 20-platform"
grep -q "deploy --stack-name t-ingress .*EgressArchiveBucket=$ARCH_B" "$LOG" \
  || fail "standup.sh did not pass the archive bucket to 30-ingress"
order "deploy --stack-name t-platform" "deploy --stack-name t-ingress"
efs_standup p
if grep -q "stale-bucket" "$LOG"; then fail "standup.sh passed the captured EgressArchiveBucket"; fi
sed -i '/^EgressArchiveBucket=/d' "$STATE/params/30-ingress" "$STATE/params/20-platform"

# A failed read of the output is not "no bucket": nothing may be deployed, or the next purge
# deletes events with the archive switched off.
: > "$LOG"
if VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ARCHIVE_FAIL=1 STUB_ING_ARCHIVE=$ARCH_B STUB_PLAT_ARCHIVE=$ARCH_B \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3ha3" 2>&1; then
  fail "update.sh went on after the archive output could not be read"
fi
if grep -q "deploy --stack-name t-ingress\|deploy --stack-name t-platform" "$LOG"; then
  fail "update.sh deployed after the archive output could not be read"
fi
: > "$LOG"
if env STUB_ARCHIVE_FAIL=1 "$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out3ha4" 2>&1 </dev/null; then
  fail "standup.sh went on after the archive output could not be read"
fi
if grep -q "deploy --stack-name t-platform\|deploy --stack-name t-ingress" "$LOG"; then
  fail "standup.sh deployed 20-platform / 30-ingress after the archive output could not be read"
fi
# No bucket any more: an omitted parameter would keep the previous value, so it is named empty.
efs_standup p
grep -qE "deploy --stack-name t-platform .*EgressArchiveBucket=( |$)" "$LOG" \
  || fail "standup.sh did not clear 20-platform's EgressArchiveBucket explicitly"
grep -qE "deploy --stack-name t-ingress .*EgressArchiveBucket=( |$)" "$LOG" \
  || fail "standup.sh did not clear 30-ingress's EgressArchiveBucket explicitly"
# A capture with EgressArchive=create and the retained bucket still there: reuse, never a second create.
echo "EgressArchive=create" >> "$STATE/params/10-data"
efs_standup p STUB_BUCKET_EXISTS=1
grep -q "deploy --stack-name t-data .*EgressArchive=existing" "$LOG" \
  || fail "standup.sh did not reuse the retained archive bucket"
efs_standup p
grep -q "deploy --stack-name t-data .*EgressArchive=create" "$LOG" \
  || fail "standup.sh changed EgressArchive=create although no bucket survived"
sed -i '/^EgressArchive=/d' "$STATE/params/10-data"

echo "== case 3h-clear: an empty value is cleared through a change set, never by deploy alone (#2763) =="
# `deploy --parameter-overrides Key=` kept the old value on a live stack. Whatever empties a
# parameter is followed by af_cfn_clear_params: a change set on the previous template that
# leaves the key out (Default "") and keeps everything else at UsePreviousValue, then a read-back.
upd() { # upd <out> [VAR=val ...]: update.sh on p4; fails the test when it fails
  local out="$1"; shift
  : > "$LOG"
  env VERSION=9.9.9-dev-test STUB_ECR_HAS=1 "$@" "$ECS/update.sh" --profile p4 --region ap-northeast-1 \
    --stack t-ingress > "$WORK/$out" 2>&1 || { cat "$WORK/$out"; fail "update.sh failed ($out)"; }
}
cs_line() { grep "create-change-set --stack-name $1 --change-set-name af-clear-" "$LOG" || true; }
# The switch TO the gateway (#4399): workspaces must not be routed through it before the CP holds
# its token. update.sh cannot stop a 00-network deploy that already moved the route, but it says so.
echo "== case 4i-egress-order: update.sh and the order of the gateway switch (#4399) =="
GWENV="STUB_EGRESS_ADDR=10.20.0.50:3128 STUB_EGRESS_SECRET=$SECRET_ARN"
# shellcheck disable=SC2086
upd outo1 $GWENV
grep -q "WARNING: t-network already routes workspaces through the egress gateway" "$WORK/outo1" \
  || fail "update.sh did not warn that the route moved before the CP held the token"
# shellcheck disable=SC2086
upd outo2 $GWENV STUB_GW_ROUTE=false
if grep -q "already routes workspaces" "$WORK/outo2"; then fail "update.sh warned although the route is still on the NAT"; fi
grep -q "NEXT: the Control Plane has the egress token" "$WORK/outo2" \
  || fail "update.sh did not name the second step (GatewayRouteEnabled=true)"
# shellcheck disable=SC2086
upd outo3 $GWENV STUB_ING_EGRESS="$SECRET_ARN"
if grep -q "already routes workspaces" "$WORK/outo3"; then fail "update.sh warned although the CP already holds the token"; fi
if grep -q "NEXT: the Control Plane" "$WORK/outo3"; then fail "update.sh asked for GatewayRouteEnabled=true while the route is already on"; fi
upd outo4
if grep -qE "already routes workspaces|NEXT: the Control Plane" "$WORK/outo4"; then fail "update.sh talked about the gateway on a nat-gateway deployment"; fi

# The switch back to nat-gateway: the ingress stack still has the gateway's secret.
upd outc1 STUB_ING_EGRESS="$SECRET_ARN"
l="$(cs_line t-ingress)"
[ -n "$l" ] || fail "update.sh did not clear EgressProxyAddr / EgressTokenSecretArn through a change set"
case "$l" in *--use-previous-template*) ;; *) fail "the clearing change set does not keep the template: $l" ;; esac
case "$l" in *'"ParameterKey":"EgressProxyAddr"'*|*'"ParameterKey":"EgressTokenSecretArn"'*)
  fail "the clearing change set names the keys it clears (their Default must apply): $l" ;; esac
case "$l" in *'{"ParameterKey":"ImageTag","UsePreviousValue":true}'*) ;; *)
  fail "the clearing change set does not keep the other parameters: $l" ;; esac
order "cloudformation deploy --stack-name t-ingress" "create-change-set --stack-name t-ingress"
order "create-change-set --stack-name t-ingress" "execute-change-set --stack-name t-ingress --change-set-name af-clear-"
order "execute-change-set --stack-name t-ingress --change-set-name af-clear-" "wait stack-update-complete --stack-name t-ingress"
grep -q "t-ingress: EgressProxyAddr EgressTokenSecretArn now empty" "$WORK/outc1" \
  || fail "update.sh did not confirm the cleared egress parameters"
# Nothing to clear: no change set at all.
upd outc2
[ -z "$(cs_line t-ingress)$(cs_line t-platform)" ] || fail "update.sh built a clearing change set with nothing to clear"
# CloudFormation keeps the value anyway: the read-back stops the run.
: > "$LOG"
if env VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ING_EGRESS="$SECRET_ARN" STUB_CLEAR_STICKS=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/outc3" 2>&1; then
  fail "update.sh succeeded although EgressTokenSecretArn was not cleared"
fi
grep -q "EgressProxyAddr of t-ingress is still" "$WORK/outc3" || fail "update.sh did not say which value stayed"
# 00-network back on a template without workspace subnets: the ids the CP holds are gone.
upd outc4 STUB_ING_WS=subnet-0a,subnet-0b
grep -q "deploy --stack-name t-ingress .*WorkspaceSubnets= " "$LOG" || fail "update.sh did not pass WorkspaceSubnets empty"
cs_line t-ingress | grep -q '"ParameterKey":"EgressProxyAddr","UsePreviousValue":true' \
  || fail "update.sh did not clear WorkspaceSubnets through a change set (or cleared more)"
cs_line t-ingress | grep -q '"ParameterKey":"WorkspaceSubnets"' && fail "the clearing change set kept WorkspaceSubnets"
# ... unless the network stack could not be read: then nothing is deployed.
: > "$LOG"
if env VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ING_WS=subnet-0a STUB_WS_SUBNETS_FAIL=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/outc5" 2>&1; then
  fail "update.sh went on after the WorkspaceSubnets output could not be read"
fi
if grep -q "deploy --stack-name t-ingress\|create-change-set" "$LOG"; then
  fail "update.sh deployed after the WorkspaceSubnets output could not be read"
fi
# The archive bucket gone from 10-data: both 20-platform and 30-ingress are cleared.
upd outc6 STUB_ING_ARCHIVE=$ARCH_B STUB_PLAT_ARCHIVE=$ARCH_B
[ -n "$(cs_line t-platform)" ] || fail "update.sh did not clear 20-platform's EgressArchiveBucket"
[ -n "$(cs_line t-ingress)" ] || fail "update.sh did not clear 30-ingress's EgressArchiveBucket"
grep -q "create-change-set --stack-name t-platform .*--capabilities CAPABILITY_NAMED_IAM" "$LOG" \
  || fail "the 20-platform clearing change set lacks CAPABILITY_NAMED_IAM"
# --dry-run says what it would clear and builds nothing.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ING_EGRESS="$SECRET_ARN" "$ECS/update.sh" --profile p4 \
  --region ap-northeast-1 --stack t-ingress --dry-run > "$WORK/outc7" 2>&1 || { cat "$WORK/outc7"; fail "update.sh --dry-run failed"; }
grep -q "DRY: clear EgressProxyAddr EgressTokenSecretArn on t-ingress" "$WORK/outc7" || fail "update.sh --dry-run did not show the clear"
hasnt "create-change-set"
# standup.sh against a live ingress stack with stale subnets and a network without them.
efs_standup p STUB_ING_WS=subnet-stale
cs_line t-ingress | grep -q 'af-clear-' || fail "standup.sh did not clear a live WorkspaceSubnets"
# clear-params.sh is the same step for an operator (README, "Back to the NAT gateway"), gated on
# the change set: the default builds it, shows it and executes nothing.
cp4() { "$ECS/clear-params.sh" --profile p4 --region ap-northeast-1 --stack t-ingress "$@"; }
: > "$LOG"
STUB_ING_EGRESS="$SECRET_ARN" cp4 EgressProxyAddr EgressTokenSecretArn > "$WORK/outc8" 2>&1 \
  || { cat "$WORK/outc8"; fail "clear-params.sh failed"; }
[ -n "$(cs_line t-ingress)" ] || fail "clear-params.sh built no change set"
hasnt "execute-change-set"
hasnt "delete-change-set"
hasnt "wait stack-update-complete"
grep -q "Modify TaskDef" "$WORK/outc8" || { cat "$WORK/outc8"; fail "clear-params.sh did not print the TaskDef change"; }
grep -q "Modify Service" "$WORK/outc8" || { cat "$WORK/outc8"; fail "clear-params.sh did not print the Service change"; }
grep -q "parameter EgressProxyAddr: '10.20.0.50:3128' -> (empty)" "$WORK/outc8" \
  || { cat "$WORK/outc8"; fail "clear-params.sh did not print which key goes to empty"; }
grep -q "parameter EgressTokenSecretArn: '\*\*\*' -> (empty)" "$WORK/outc8" \
  || { cat "$WORK/outc8"; fail "clear-params.sh did not print (masked) the second key"; }
grep -q "4 others unchanged" "$WORK/outc8" || { cat "$WORK/outc8"; fail "clear-params.sh did not say the rest is unchanged"; }
cs_name="$(sed -n 's/.*--change-set-name \(af-clear-[0-9]*\) .*/\1/p' <<<"$(cs_line t-ingress)" | head -1)"
grep -q -- "--execute $cs_name EgressProxyAddr EgressTokenSecretArn" "$WORK/outc8" \
  || { cat "$WORK/outc8"; fail "clear-params.sh did not print the command that executes the change set"; }
# --execute runs exactly that change set (the log of the build above is kept), then reads back.
STUB_ING_EGRESS="$SECRET_ARN" cp4 --execute "$cs_name" EgressProxyAddr EgressTokenSecretArn > "$WORK/outc8x" 2>&1 \
  || { cat "$WORK/outc8x"; fail "clear-params.sh --execute of its own change set failed"; }
has "execute-change-set --stack-name t-ingress --change-set-name $cs_name"
order "describe-change-set --stack-name t-ingress --change-set-name $cs_name --query Parameters" "execute-change-set --stack-name t-ingress"
grep -q "t-ingress: EgressProxyAddr EgressTokenSecretArn now empty" "$WORK/outc8x" || fail "--execute did not read the keys back"
# --execute refuses a change set that does not exist (nothing to delete), is not ours, or is
# not exactly the clear; one of ours that did not start is deleted, one that is running is not.
: > "$LOG"
if STUB_ING_EGRESS="$SECRET_ARN" cp4 --execute af-clear-1 EgressProxyAddr > "$WORK/outc8y" 2>&1; then
  fail "clear-params.sh --execute accepted a change set that does not exist"
fi
hasnt "execute-change-set"
hasnt "delete-change-set"
case "$(cat "$WORK/outc8y")" in *"nothing was executed"*) ;; *) cat "$WORK/outc8y"; fail "--execute (missing) did not say nothing ran" ;; esac
if STUB_ING_EGRESS="$SECRET_ARN" cp4 --execute "not-ours" EgressProxyAddr > "$WORK/outc8y" 2>&1; then
  fail "clear-params.sh --execute accepted a change set it did not build"
fi
hasnt "execute-change-set"
hasnt "delete-change-set"
build_cs() { # a kept change set for both keys; its name in cs_name
  : > "$LOG"
  env STUB_ING_EGRESS="$SECRET_ARN" "$ECS/clear-params.sh" --profile p4 --region ap-northeast-1 \
    --stack t-ingress EgressProxyAddr EgressTokenSecretArn > "$WORK/outc8" 2>&1 || { cat "$WORK/outc8"; fail "clear-params.sh (build) failed"; }
  cs_name="$(sed -n 's/.*--change-set-name \(af-clear-[0-9]*\) .*/\1/p' <<<"$(cs_line t-ingress)" | head -1)"
}
refuse() { # refuse <deleted|kept> <message part> [VAR=val ...] -- <key>...: --execute must refuse, then delete or not
  local want="$1" msg="$2"; shift 2
  local envs=()
  while [ "$1" != -- ]; do envs+=("$1"); shift; done; shift
  if env STUB_ING_EGRESS="$SECRET_ARN" ${envs[@]+"${envs[@]}"} "$ECS/clear-params.sh" --profile p4 --region ap-northeast-1 \
    --stack t-ingress --execute "$cs_name" "$@" > "$WORK/outc8y" 2>&1; then
    fail "clear-params.sh --execute accepted a change set it must refuse ($msg)"
  fi
  hasnt "execute-change-set"
  grep -qF -- "$msg" "$WORK/outc8y" || { cat "$WORK/outc8y"; fail "--execute did not say '$msg'"; }
  if [ "$want" = deleted ]; then has "delete-change-set --stack-name t-ingress --change-set-name $cs_name"
  else hasnt "delete-change-set"; fi
}
build_cs
refuse deleted "not CREATE_COMPLETE/AVAILABLE" STUB_CS_STATUS=FAILED -- EgressProxyAddr EgressTokenSecretArn
build_cs
refuse kept "not CREATE_COMPLETE/AVAILABLE" STUB_CS_EXEC=EXECUTE_COMPLETE -- EgressProxyAddr EgressTokenSecretArn
# Built for two keys, executed with one: the change set would also clear the other. Refused, deleted.
build_cs
refuse deleted "EgressTokenSecretArn (cleared, but not asked for)" -- EgressProxyAddr
# A change set that also changes another parameter is not a clear.
build_cs
refuse deleted "ImageTag" STUB_CS_DIFF=ImageTag -- EgressProxyAddr EgressTokenSecretArn
# A change set whose execution cannot start (the API refuses) is deleted too.
build_cs
if STUB_ING_EGRESS="$SECRET_ARN" STUB_EXEC_FAIL=1 cp4 --execute "$cs_name" EgressProxyAddr EgressTokenSecretArn > "$WORK/outc8y" 2>&1; then
  fail "clear-params.sh --execute went on after execute-change-set failed"
fi
has "delete-change-set --stack-name t-ingress --change-set-name $cs_name"
# What the change set shows cannot be taken as proof (#2772 review): a masked NoEcho value is
# equal to every other mask, so it passes only as UsePreviousValue=true; an SSM-typed value is
# a key, so what it resolves to must be the same; "None" is a string, not an absent value.
build_cs
refuse deleted "AdminPassword (a masked value" STUB_PW=mask -- EgressProxyAddr EgressTokenSecretArn
build_cs
STUB_ING_EGRESS="$SECRET_ARN" STUB_PW=prev cp4 --execute "$cs_name" EgressProxyAddr EgressTokenSecretArn > "$WORK/outc8y" 2>&1 \
  || { cat "$WORK/outc8y"; fail "--execute refused a masked parameter kept with UsePreviousValue=true"; }
build_cs
refuse deleted "GatewayAmiId (resolves to" STUB_SSM=changed -- EgressProxyAddr EgressTokenSecretArn
build_cs
refuse deleted "GatewayAmiId (" STUB_SSM=plain-changed -- EgressProxyAddr EgressTokenSecretArn
build_cs
refuse deleted "GatewayAmiId (resolves to" STUB_SSM=missing -- EgressProxyAddr EgressTokenSecretArn
build_cs
STUB_ING_EGRESS="$SECRET_ARN" STUB_SSM=same cp4 --execute "$cs_name" EgressProxyAddr EgressTokenSecretArn > "$WORK/outc8y" 2>&1 \
  || { cat "$WORK/outc8y"; fail "--execute refused an SSM parameter that resolves to the same value"; }
build_cs
refuse deleted "Foo (" STUB_NONE=live-none -- EgressProxyAddr EgressTokenSecretArn
build_cs
refuse deleted "Foo (" STUB_NONE=cs-none -- EgressProxyAddr EgressTokenSecretArn
# A refused change that touches a credential-named parameter says which one, never its values.
build_cs
refuse deleted "BitbucketOauthKey (*** -> ***)" STUB_SECRET_DIFF=1 -- EgressProxyAddr EgressTokenSecretArn
grep -q "REVIEW_OLD_SECRET\|REVIEW_NEW_SECRET" "$WORK/outc8y" && fail "--execute printed a credential's value in its refusal"
# Values with spaces, | ( ) and commas compare as they are.
build_cs
STUB_ING_EGRESS="$SECRET_ARN" STUB_SPECIAL=1 cp4 --execute "$cs_name" EgressProxyAddr EgressTokenSecretArn > "$WORK/outc8y" 2>&1 \
  || { cat "$WORK/outc8y"; fail "--execute refused a parameter whose value has spaces, |, ( ) and commas"; }
# --yes: build, show, execute, read back.
: > "$LOG"
STUB_ING_EGRESS="$SECRET_ARN" cp4 --yes EgressProxyAddr EgressTokenSecretArn > "$WORK/outc8z" 2>&1 \
  || { cat "$WORK/outc8z"; fail "clear-params.sh --yes failed"; }
order "create-change-set --stack-name t-ingress" "describe-change-set --stack-name t-ingress"
order "describe-change-set --stack-name t-ingress" "execute-change-set --stack-name t-ingress"
order "execute-change-set --stack-name t-ingress" "wait stack-update-complete --stack-name t-ingress"
grep -q "t-ingress: EgressProxyAddr EgressTokenSecretArn now empty" "$WORK/outc8z" || fail "--yes did not read the keys back"
grep -q "parameter EgressProxyAddr:" "$WORK/outc8z" || fail "--yes did not print the change set before executing"
# --dry-run: build, show, delete; the stack is untouched.
: > "$LOG"
STUB_ING_EGRESS="$SECRET_ARN" cp4 --dry-run EgressProxyAddr EgressTokenSecretArn > "$WORK/outc8d" 2>&1 \
  || { cat "$WORK/outc8d"; fail "clear-params.sh --dry-run failed"; }
[ -n "$(cs_line t-ingress)" ] || fail "clear-params.sh --dry-run built no change set"
hasnt "execute-change-set"
order "create-change-set --stack-name t-ingress" "delete-change-set --stack-name t-ingress --change-set-name af-clear-"
grep -q "parameter EgressProxyAddr:" "$WORK/outc8d" || fail "--dry-run did not print the change set"
# A change set that FAILED ("didn't contain changes") is reported and deleted, in every mode.
for m in "" "--yes" "--dry-run"; do
  : > "$LOG"
  # shellcheck disable=SC2086
  if STUB_ING_EGRESS="$SECRET_ARN" STUB_CS_FAIL=1 cp4 $m EgressProxyAddr > "$WORK/outc8f" 2>&1; then
    fail "clear-params.sh $m succeeded with a change set that failed to build"
  fi
  grep -q "didn't contain changes" "$WORK/outc8f" || { cat "$WORK/outc8f"; fail "clear-params.sh $m did not report why the change set failed"; }
  has "delete-change-set --stack-name t-ingress --change-set-name af-clear-"
  hasnt "execute-change-set"
done
# Nothing to clear: no change set in any mode.
for m in "" "--yes" "--dry-run"; do
  : > "$LOG"
  # shellcheck disable=SC2086
  cp4 $m EgressProxyAddr > "$WORK/outc8n" 2>&1 || fail "clear-params.sh $m failed with nothing to clear"
  hasnt "create-change-set"
done
# The modes exclude each other.
if cp4 --yes --dry-run EgressProxyAddr > "$WORK/outc8n" 2>&1; then fail "clear-params.sh took --yes and --dry-run together"; fi
# The template the stack RUNS decides, before anything changes: a Default that is not "" (or
# none at all) is refused, whatever the local template says.
for d in subnet-other none blank; do
  : > "$LOG"
  if STUB_ING_EGRESS="$SECRET_ARN" STUB_LIVE_DEFAULT=$d "$ECS/clear-params.sh" --profile p4 \
    --region ap-northeast-1 --stack t-ingress EgressProxyAddr > "$WORK/outc9" 2>&1; then
    fail "clear-params.sh cleared a parameter whose live Default is '$d'"
  fi
  grep -q "get-template-summary --stack-name t-ingress" "$LOG" || fail "clear-params.sh did not read the live template's Default"
  grep -q "Default is" "$WORK/outc9" || { cat "$WORK/outc9"; fail "clear-params.sh did not say why it refused ($d)"; }
  hasnt "create-change-set"
done
# The same refusal in a dry run, which must not announce a clear either.
if STUB_ING_EGRESS="$SECRET_ARN" STUB_LIVE_DEFAULT=blank "$ECS/clear-params.sh" --profile p4 \
  --region ap-northeast-1 --stack t-ingress --dry-run EgressProxyAddr > "$WORK/outc9" 2>&1; then
  fail "clear-params.sh --dry-run accepted a Default of blanks"
fi
grep -q "DRY: clear" "$WORK/outc9" && fail "clear-params.sh --dry-run announced clearing to a Default of blanks"
# A read-back that fails after the change set ran is a failure, not "now empty".
: > "$LOG"
if STUB_ING_EGRESS="$SECRET_ARN" STUB_READBACK_FAIL=1 "$ECS/clear-params.sh" --profile p4 \
  --region ap-northeast-1 --stack t-ingress --yes EgressProxyAddr EgressTokenSecretArn > "$WORK/outc10" 2>&1; then
  fail "clear-params.sh succeeded although the value could not be read back"
fi
grep -q "could not be read back" "$WORK/outc10" || { cat "$WORK/outc10"; fail "clear-params.sh did not say the read-back failed"; }
grep -q "now empty" "$WORK/outc10" && fail "clear-params.sh reported 'now empty' without reading it back"

echo "== case 3h-move: update.sh on the way to the workspace subnets (#2763) =="
# A network without the subnets: the NOTE names the upgrade page and the trap of the default deploy.
upd outm1
grep -q 'Upgrade from v0.34.x' "$WORK/outm1" || fail "the NOTE does not point at the upgrade block"
grep -q 'S3EndpointEnabled defaults to true' "$WORK/outm1" || fail "the NOTE does not warn about the default deploy"
grep -q 'Still in a private subnet' "$WORK/outm1" && fail "update.sh listed private-subnet workspaces with no workspace subnets"
grep -qi ': none\.$' "$WORK/outm1" && fail "update.sh said none with no workspace subnets to check against"
# Subnets in use, the endpoint still off, alice's task in a private subnet: listed, step 4 waits.
upd outm2 STUB_WS_SUBNETS=subnet-0a,subnet-0b STUB_S3EP=false
grep -q '^WARNING: still in a private subnet, not in WorkspaceSubnets (subnet-0a,subnet-0b)' "$WORK/outm2" \
  || { cat "$WORK/outm2"; fail "update.sh did not start the private-subnet list with WARNING: (endpoint off)"; }
grep -qi ': none\.$' "$WORK/outm2" && fail "update.sh said none while a workspace is in a private subnet"
grep -qx '  - af-ws-alice' "$WORK/outm2" || fail "update.sh did not name af-ws-alice"
grep -q "ecs list-tasks --cluster .* --service-name af-ws-alice --desired-status RUNNING" "$LOG" \
  || fail "update.sh did not look up the workspace's running task"
# The endpoint already on: the same list is a warning.
upd outm3 STUB_WS_SUBNETS=subnet-0a,subnet-0b STUB_S3EP=true
grep -q '^WARNING: still in a private subnet' "$WORK/outm3" || fail "update.sh did not warn with the endpoint on"
grep -qi ': none\.$' "$WORK/outm3" && fail "update.sh said none while a workspace is in a private subnet (endpoint on)"
# Moved: nothing listed.
upd outm4 STUB_WS_SUBNETS=subnet-0a,subnet-0b STUB_S3EP=false STUB_TASK_SUBNET=subnet-0b
grep -q '^  - af-ws-alice$' "$WORK/outm4" || fail "update.sh did not list the running workspace"
grep -q 'WARNING: still in a private subnet' "$WORK/outm4" && fail "update.sh listed a workspace that is in a workspace subnet"
grep -qx 'Still in a private subnet, not in WorkspaceSubnets (subnet-0a,subnet-0b): none.' "$WORK/outm4" \
  || { cat "$WORK/outm4"; fail "update.sh did not say that none is left in a private subnet"; }
# The old-image list is true for a forced redeploy of the same tag too.
grep -q 'Workspaces running now (they pick up this release on their next Start):' "$WORK/outm4" \
  || fail "update.sh's running list still claims the old image"
grep -q 'old image' "$WORK/outm4" && fail "update.sh still talks about the old image"
# A task that cannot be read is said so, not taken as moved.
upd outm5 STUB_WS_SUBNETS=subnet-0a,subnet-0b STUB_S3EP=false STUB_TASK_SUBNET_FAIL=1
grep -q 'af-ws-alice (its task could not be read' "$WORK/outm5" || fail "update.sh took an unreadable task as moved"
# 200 with the task in failures[], or no subnet in the answer: unknown too.
upd outm6 STUB_WS_SUBNETS=subnet-0a,subnet-0b STUB_S3EP=false STUB_TASK_FAILURES=1
grep -q 'af-ws-alice (its task could not be read' "$WORK/outm6" || fail "update.sh took a task in failures[] as moved"
upd outm7 STUB_WS_SUBNETS=subnet-0a,subnet-0b STUB_S3EP=false STUB_TASK_SUBNET=None
grep -q 'af-ws-alice (its task could not be read' "$WORK/outm7" || fail "update.sh took a task without a subnet as moved"
# The services could not be listed: said, never "nothing left".
upd outm8 STUB_WS_SUBNETS=subnet-0a,subnet-0b STUB_S3EP=false STUB_LIST_SERVICES_FAIL=1
grep -q 'could not all be listed' "$WORK/outm8" || fail "update.sh hid a failed service listing"
grep -qi ': none\.$' "$WORK/outm8" && fail "update.sh said none after a failed service listing"
for k in STUB_SVC_FAILURES STUB_SVC_PARTIAL; do
  upd outm9 STUB_WS_SUBNETS=subnet-0a,subnet-0b STUB_S3EP=false $k=1
  grep -q 'could not all be listed' "$WORK/outm9" || fail "update.sh took describe-services' $k answer as complete"
  grep -qi ': none\.$' "$WORK/outm9" && fail "update.sh said none after an incomplete listing ($k)"
done
grep -q 'could not all be listed' "$WORK/outm2" && fail "update.sh called a complete service listing incomplete"

echo "== case 3h-pool: update.sh never skips the slot pool on ecs-ec2 without saying so =="
#
# The pool's user data carries ECS_AWSVPC_BLOCK_IMDS. A lookup that fails (no
# cloudformation:ListExports) or finds nothing must stop the update, not read as "no pool".
for mode in fail none; do
  : > "$LOG"
  if VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_POOL_EXPORT=$mode \
    "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3hp" 2>&1; then
    cat "$WORK/out3hp"; fail "update.sh succeeded on ecs-ec2 with the pool lookup '$mode'"
  fi
  grep -q "slot pool stack (40-ec2-pool)" "$WORK/out3hp" || { cat "$WORK/out3hp"; fail "pool lookup '$mode': no explanation"; }
  hasnt "deploy --stack-name t-ingress"
done
# The explicit override, checked against the launch template it must own.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_POOL_EXPORT=fail STUB_POOL_LT_OUTPUT=lt-OLD \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --pool-stack t-pool > "$WORK/out3hp" 2>&1 \
  || { cat "$WORK/out3hp"; fail "update.sh --pool-stack failed"; }
grep -q "deploy --stack-name t-pool .*40-ec2-pool.yaml" "$LOG" || fail "--pool-stack did not deploy the named pool"
: > "$LOG"
if VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_POOL_EXPORT=fail STUB_POOL_LT_OUTPUT=lt-OTHER \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --pool-stack t-pool > "$WORK/out3hp" 2>&1; then
  fail "update.sh accepted a --pool-stack that owns another launch template"
fi
grep -q "owns launch template 'lt-OTHER'" "$WORK/out3hp" || { cat "$WORK/out3hp"; fail "wrong --pool-stack: no explanation"; }
# Fargate has no pool: the same failing lookup is never made and the update goes through.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_POOL_EXPORT=fail STUB_WS_RUNTIME=ecs \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3hp" 2>&1 \
  || { cat "$WORK/out3hp"; fail "update.sh failed on a Fargate deployment without a pool"; }
hasnt "40-ec2-pool.yaml"
grep -q "deploy --stack-name t-ingress" "$LOG" || fail "the Fargate update did not deploy 30-ingress"
iam_caps

echo "== case 3h-2: update.sh repairs an OfferBudgetSec left on the OLD meaning's default =="
#
# ADR 0077 re-meant the parameter instead of retiring it: 180 used to be "how long this offer may
# wait for a box" and now means "how long the box that WAS bought may take to register with ECS".
# `cloudformation deploy` keeps an unnamed parameter at its previous value for ever, and
# standup.sh's drop only reaches a deployment that is REBUILT from its capture — so without this
# every deployment that updates in place keeps a registration ceiling shorter than the one the
# ADR chose, and the symptom is an engine that "does not start".
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 STUB_ENGINES_OLD_BUDGET=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3h2" 2>&1 \
  || { cat "$WORK/out3h2"; fail "update.sh failed against an engine stack on the old budget"; }
grep -q "deploy --stack-name af-ecs-engines .*LlmOfferBudgetSec=300" "$LOG" \
  || fail "update.sh left LlmOfferBudgetSec at the old meaning's 180"
grep -q "deploy --stack-name af-ecs-engines .*ImageOfferBudgetSec=300" "$LOG" \
  || fail "update.sh left ImageOfferBudgetSec at the old meaning's 180"
# And a deployment that is already on the new default is not given the parameter at all — an
# override is what stops `deploy` from keeping a value somebody chose later.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3h3" 2>&1 \
  || { cat "$WORK/out3h3"; fail "update.sh failed against a migrated engine stack"; }
if grep -q "deploy --stack-name af-ecs-engines .*OfferBudgetSec=" "$LOG"; then
  fail "update.sh overrode an OfferBudgetSec that was not the old default"
fi

echo "== case 3h-3: update.sh refuses to update 20-platform while 60-engines still imports EcrSdcppUri (ADR 0083) =="
#
# ADR 0083 decision 9's order is 60-engines FIRST (drops the import), 20-platform SECOND (drops
# the export) — the opposite of update.sh's usual 20-platform-first order (case 3i below, a
# DIFFERENT reason: a NEW repository must exist before 60-engines references it). A deployment
# whose 60-engines is still on the pre-ADR-0083 template is still importing EcrSdcppUri, so
# running 20-platform first would try to delete an export CloudFormation refuses to let go
# while it is in use. The change set itself looks clean (a deletion, not a Replacement), so
# nothing catches it until `execute-change-set` runs and the stack update rolls back — an
# opaque CFN error rather than a named fix. The guard has to stop BEFORE that, with nothing
# touched.
: > "$LOG"
if VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 STUB_ENGINES_IMPORTS_SDCPP=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3h3a" 2>&1; then
  cat "$WORK/out3h3a"; fail "update.sh must refuse when 60-engines still imports EcrSdcppUri"
fi
grep -q "Update 60-engines to the current template FIRST" "$WORK/out3h3a" \
  || { cat "$WORK/out3h3a"; fail "the refusal did not name the fix (an operator would read a raw CFN rollback instead)"; }
hasnt "cloudformation deploy --stack-name t-platform"   # nothing was touched, not even a plan
hasnt "cloudformation execute-change-set"

# The ordinary case (no live importer, the state every deployment is in once its own 60-engines
# has been updated once) must be unaffected — the guard is a preflight, not a new requirement.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3h3b" 2>&1 \
  || { cat "$WORK/out3h3b"; fail "update.sh failed with no live EcrSdcppUri importer"; }
has "cloudformation deploy --stack-name t-platform"

echo "== case 3i: update.sh does repository -> image -> stack, in that order =="
#
# 🔴 ECR REPOSITORY (20-platform) -> IMAGE (crane copy) -> STACK (60-engines). 0.19.0 moved the
# engine's fetch and ingest steps into `af-engine-tools`, and the only thing that ever copied
# that image into ECR was `standup.sh` — which a release does not go through. What the hardware
# lane found on 2026-09-11, before it deployed: GHCR and ECR both empty, and 20-platform (which
# owns the repository) not updated either. Run in that state, 60-engines deploys perfectly and
# both roles' fetch containers plus the ingest task sit in CannotPullContainerError while the
# service reports a steady state. It took three hand-run steps that existed in no script.
#
# The order is the whole assertion, so it is checked as an order and not as a call set.
ET_DEFAULT="$(sed -n '/^  EngineToolsImageTag:$/,/^  [A-Za-z]/p' "$ECS/cfn/60-engines.yaml" \
  | sed -n 's/^ *Default: *//p' | head -1 | tr -d '"')"
[ -n "$ET_DEFAULT" ] || fail "cfn/60-engines.yaml declares no Default for EngineToolsImageTag"
ET_GHCR="crane copy ghcr.io/k-k1/agent-fleet/engine-tools:2026-09-16"
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i" 2>&1 \
  || { cat "$WORK/out3i"; fail "update.sh failed while carrying the engine tools image over"; }
order "cloudformation deploy --stack-name t-platform" "cloudformation execute-change-set"
order "cloudformation execute-change-set" "$ET_GHCR"   # the repository exists only after this
order "$ET_GHCR" "cloudformation deploy --stack-name af-ecs-engines"
# And the change set is READ OUT before it is executed — an unreviewed update to the stack that
# owns the repositories, the cluster and the task roles is not something a release does.
grep -q "· Add EcrEngineTools" "$WORK/out3i" || fail "the 20-platform change set was executed without showing it"
order "cloudformation describe-change-set" "cloudformation execute-change-set"

echo "== case 3i-pool: the slot pool goes in BEFORE 20-platform, and its failure stops the update =="
#
# 40-ec2-pool carries the CP's iam:PassRole for the slot role; 20-platform's template no longer
# grants any. 20-platform first would leave every slot grow on AccessDenied whenever the
# update stops between the two (a missing image, a refused change set, a pool rollback).
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3ip" 2>&1 \
  || { cat "$WORK/out3ip"; fail "update.sh failed on the ordinary ecs-ec2 path"; }
order "cloudformation deploy --stack-name t-pool" "cloudformation deploy --stack-name t-platform"
order "cloudformation deploy --stack-name t-pool" "cloudformation execute-change-set"
# The pool's deploy failing: 20-platform is neither change-setted nor executed, and nothing
# after it runs, so the live 20-platform keeps whatever PassRole it had.
: > "$LOG"
rc=0
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 STUB_POOL_DEPLOY_FAIL=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3ip2" 2>&1 || rc=$?
[ "$rc" != 0 ] || { cat "$WORK/out3ip2"; fail "update.sh carried on after the slot pool's deploy failed"; }
has "cloudformation deploy --stack-name t-pool"
hasnt "cloudformation deploy --stack-name t-platform"
hasnt "cloudformation execute-change-set"
hasnt "cloudformation deploy --stack-name t-ingress"
# A missing release image stops the update after the pool and 20-platform: the pool's grant is
# already in place by then (the order above), so the slot grow survives that stop too.
: > "$LOG"
rc=0
VERSION=9.9.9-dev-test STUB_ECR_HAS=0 STUB_ENGINES_LIVE=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3ip3" 2>&1 || rc=$?
[ "$rc" != 0 ] || { cat "$WORK/out3ip3"; fail "update.sh carried on with the release image missing"; }
grep -q "not in ECR" "$WORK/out3ip3" || { cat "$WORK/out3ip3"; fail "the missing image was not the stop"; }
has "cloudformation deploy --stack-name t-pool"
hasnt "cloudformation deploy --stack-name t-ingress"

echo "== case 3i-2: a tag that is already in ECR is not copied again =="
# The control for the case above. A step that copies on every run passes 3i and is still wrong:
# it pulls an image that is already there on every release, and teaches the reader that the
# copy means nothing.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 STUB_ET_IN_ECR=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i2" 2>&1 \
  || { cat "$WORK/out3i2"; fail "update.sh failed with the engine tools image already in ECR"; }
hasnt "crane copy ghcr.io/k-k1/agent-fleet/engine-tools"
grep -q "af-engine-tools:2026-09-16 is already in ECR" "$WORK/out3i2" \
  || fail "it did not say why it copied nothing"
has "cloudformation deploy --stack-name af-ecs-engines"
# A live tag that is somebody's choice is left alone — the control for 3i-7's repair.
hasnt "EngineToolsImageTag="

echo "== case 3i-3: GHCR has not got it either -- stop, and deploy nothing =="
# Nothing on the release route may bake an image (engine-tools-image.yml is dispatched by hand
# or by dev-deploy.sh), so this is where it has to stop. Stopping BEFORE 60-engines is the
# point: deploying it here is what produces a steady-state service that cannot pull.
: > "$LOG"
rc=0
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 STUB_ET_IN_GHCR=0 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i3" 2>&1 || rc=$?
[ "$rc" != 0 ] || fail "update.sh carried on with no engine tools image anywhere"
grep -q "engine-tools-image.yml" "$WORK/out3i3" || fail "it did not say how to produce the image"
hasnt "cloudformation deploy --stack-name af-ecs-engines"
hasnt "cloudformation deploy --stack-name t-ingress"

echo "== case 3i-4: on the update that INTRODUCES the parameter, the template's Default is used =="
# The live stack has no EngineToolsImageTag to read on the release that adds it, and the value
# it is about to take is the new template's Default. Read only the live stack and the copy is
# either skipped or made under an empty tag — either way the stack comes up pointing at nothing.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 STUB_ET_WANT="" \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i4" 2>&1 \
  || { cat "$WORK/out3i4"; fail "update.sh failed against a stack without the parameter"; }
has "crane copy ghcr.io/k-k1/agent-fleet/engine-tools:$ET_DEFAULT"

echo "== case 3i-8: the stale first Default is repaired instead of carried for ever =="
# 🔴 `2026-09-11` was this parameter's first Default and names an image speaking contract 1,
# while the template has asked for a newer number since 0.21.0 — every ingest on such a stack
# exits 78 before fetching a byte. A live stack records the resolved default, so `deploy` keeps
# it for ever unless the value is NAMED. Both halves are the assertion: the copy carries the new
# tag over, and the stack is told to use it. Copy the new tag without naming it and the stack
# goes on pointing at the broken one; name it without copying and the task cannot pull.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 STUB_ET_WANT=2026-09-11 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i8" 2>&1 \
  || { cat "$WORK/out3i8"; fail "update.sh failed against a stack on the stale default"; }
has "crane copy ghcr.io/k-k1/agent-fleet/engine-tools:$ET_DEFAULT"
hasnt "crane copy ghcr.io/k-k1/agent-fleet/engine-tools:2026-09-11"
has "EngineToolsImageTag=$ET_DEFAULT"
order "crane copy ghcr.io/k-k1/agent-fleet/engine-tools:$ET_DEFAULT" \
  "cloudformation deploy --stack-name af-ecs-engines"
grep -q "exiting 78" "$WORK/out3i8" || fail "the repair did not say what it was repairing"

echo "== case 3i-9: a stack still on an earlier ComfyUI Default is moved to the current one =="
# A live stack records the resolved Default, so `deploy` keeps the ComfyUI tag of whichever
# release created it; 0.23.0 had to ship a hand-run command for exactly that. update.sh moves a
# stack on an earlier Default and leaves any other value alone. Copy and name are one repair:
# name the tag without copying it and the image role cannot pull.
COMFY_DEFAULT="$(sed -n '/^  ImageComfyImageTag:$/,/^  [A-Za-z]/p' "$ECS/cfn/60-engines.yaml" \
  | sed -n 's/^ *Default: *//p' | head -1 | tr -d '"')"
[ -n "$COMFY_DEFAULT" ] || fail "cfn/60-engines.yaml declares no Default for ImageComfyImageTag"
COMFY_STALE="$(sed -n 's/^COMFY_STALE_DEFAULTS="\(.*\)"$/\1/p' "$ECS/update.sh")"
[ -n "$COMFY_STALE" ] || fail "update.sh lists no earlier ImageComfyImageTag defaults"
# The rule that keeps the list honest: whoever moves the Default appends the old one, and never
# lists the current one (that would name the Default on every release and override nothing).
case " $COMFY_STALE " in
  *" $COMFY_DEFAULT "*) fail "COMFY_STALE_DEFAULTS lists the current Default $COMFY_DEFAULT" ;;
esac
COMFY_OLD="${COMFY_STALE##* }"
COMFY_GHCR="crane copy ghcr.io/k-k1/agent-fleet/comfyui:$COMFY_DEFAULT"

echo "   3i-9a: image role on — copied, then named"
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_COMFY_IN_ECR=0 STUB_ENGINES_LIVE=1 STUB_ENGINES_IMAGE_ON=1 \
  STUB_COMFY_WANT="$COMFY_OLD" \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i9a" 2>&1 \
  || { cat "$WORK/out3i9a"; fail "update.sh failed against a stack on an earlier ComfyUI Default"; }
has "$COMFY_GHCR"
has "ImageComfyImageTag=$COMFY_DEFAULT"
order "$COMFY_GHCR" "cloudformation deploy --stack-name af-ecs-engines"
grep -q "ImageComfyImageTag=$COMFY_DEFAULT ($COMFY_OLD was an earlier template default" "$WORK/out3i9a" \
  || fail "the repair did not say what it was repairing"
# Unpinned, the digest that landed is still read back and printed, so the output says what the
# stack is about to run.
COMFY_ECR="123456789012.dkr.ecr.ap-northeast-1.amazonaws.com/af-comfyui:$COMFY_DEFAULT"
has "crane digest $COMFY_ECR"
grep -q "af-comfyui:$COMFY_DEFAULT digest: sha256:" "$WORK/out3i9a" || fail "the landed ComfyUI digest was not printed"

echo "   3i-9b: image role off — named, nothing copied"
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_COMFY_IN_ECR=0 STUB_ENGINES_LIVE=1 \
  STUB_COMFY_WANT="$COMFY_OLD" \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i9b" 2>&1 \
  || { cat "$WORK/out3i9b"; fail "update.sh failed against an LLM-only stack on an earlier ComfyUI Default"; }
hasnt "crane copy ghcr.io/k-k1/agent-fleet/comfyui"
has "ImageComfyImageTag=$COMFY_DEFAULT"

echo "   3i-9c: a chosen tag, and the current one, are left alone"
for want in v0.36.0 "$COMFY_DEFAULT"; do
  : > "$LOG"
  VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_COMFY_IN_ECR=0 STUB_ENGINES_LIVE=1 STUB_ENGINES_IMAGE_ON=1 \
    STUB_COMFY_WANT="$want" \
    "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i9c" 2>&1 \
    || { cat "$WORK/out3i9c"; fail "update.sh failed against a stack on ImageComfyImageTag=$want"; }
  hasnt "crane copy ghcr.io/k-k1/agent-fleet/comfyui"
  hasnt "ImageComfyImageTag="
done

echo "   3i-9d: already in ECR — named, not copied again"
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_COMFY_IN_ECR=1 STUB_ENGINES_LIVE=1 STUB_ENGINES_IMAGE_ON=1 \
  STUB_COMFY_WANT="$COMFY_OLD" \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i9d" 2>&1 \
  || { cat "$WORK/out3i9d"; fail "update.sh failed with the new ComfyUI image already in ECR"; }
hasnt "crane copy ghcr.io/k-k1/agent-fleet/comfyui"
has "ImageComfyImageTag=$COMFY_DEFAULT"

echo "   3i-9e: the new image is nowhere — warned, tag kept, release goes on"
# The old tag still runs, so this is no reason to stop the release; naming the new tag with no
# image behind it would be (the image role could not pull).
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_COMFY_IN_ECR=0 STUB_COMFY_IN_GHCR=0 STUB_ENGINES_LIVE=1 \
  STUB_ENGINES_IMAGE_ON=1 STUB_COMFY_WANT="$COMFY_OLD" \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i9e" 2>&1 \
  || { cat "$WORK/out3i9e"; fail "update.sh stopped the release over a missing ComfyUI image"; }
grep -q "comfyui-image.yml" "$WORK/out3i9e" || fail "it did not say how to produce the image"
hasnt "crane copy ghcr.io/k-k1/agent-fleet/comfyui"
hasnt "ImageComfyImageTag="
has "cloudformation deploy --stack-name af-ecs-engines"
has "cloudformation deploy --stack-name t-ingress"

echo "   3i-9f: --comfy-digest pins the copy source; the destination is still the tag"
# comfyui-image.yml re-dispatched with an existing tag overwrites it in GHCR, so the tag alone
# does not say which bytes this repair copies. Same contract as standup.sh --comfy-digest (3g-7).
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_COMFY_IN_ECR=0 STUB_ENGINES_LIVE=1 STUB_ENGINES_IMAGE_ON=1 \
  STUB_COMFY_WANT="$COMFY_OLD" STUB_COMFY_DIGEST="$PIN_HEX" \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --comfy-digest "$PIN" \
  > "$WORK/out3i9f" 2>&1 || { cat "$WORK/out3i9f"; fail "update.sh with a matching --comfy-digest failed"; }
has "crane manifest ghcr.io/k-k1/agent-fleet/comfyui@$PIN"
has "crane copy ghcr.io/k-k1/agent-fleet/comfyui@$PIN $COMFY_ECR"
hasnt "crane copy ghcr.io/k-k1/agent-fleet/comfyui:"
order "crane copy ghcr.io/k-k1/agent-fleet/comfyui@$PIN" "crane digest $COMFY_ECR"
order "crane digest $COMFY_ECR" "cloudformation deploy --stack-name af-ecs-engines"
has "ImageComfyImageTag=$COMFY_DEFAULT"

echo "   3i-9g: 🔴 a pin that does not match what is already in ECR — tag kept, release goes on"
# The repeat-run branch never reaches the copy, so the pin has to be checked there too. Naming the
# tag anyway would point the image role at bytes nobody vouched for; the old tag still runs.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_COMFY_IN_ECR=1 STUB_ENGINES_LIVE=1 STUB_ENGINES_IMAGE_ON=1 \
  STUB_COMFY_WANT="$COMFY_OLD" STUB_COMFY_DIGEST="${OTHER_DIGEST#sha256:}" \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --comfy-digest "$PIN" \
  > "$WORK/out3i9g" 2>&1 || { cat "$WORK/out3i9g"; fail "update.sh stopped the release over a ComfyUI pin mismatch"; }
hasnt "crane copy ghcr.io/k-k1/agent-fleet/comfyui"
has "crane digest $COMFY_ECR"
hasnt "ImageComfyImageTag="
grep -q "most likely copied before this pin was chosen" "$WORK/out3i9g" || fail "the ComfyUI pin mismatch was not explained"
grep -q "keeps ImageComfyImageTag=$COMFY_OLD" "$WORK/out3i9g" || fail "it did not say the stack keeps its tag"
grep -q "comfyui@$PIN" "$WORK/out3i9g" || fail "the hand-run copy it suggests dropped the pin"
has "cloudformation deploy --stack-name af-ecs-engines"
has "cloudformation deploy --stack-name t-ingress"

echo "   3i-9h: a pinned read-back that fails is explained as unreadable, and the tag is kept"
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_COMFY_IN_ECR=0 STUB_ENGINES_LIVE=1 STUB_ENGINES_IMAGE_ON=1 \
  STUB_COMFY_WANT="$COMFY_OLD" STUB_COMFY_DIGEST_FAILS=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --comfy-digest "$PIN" \
  > "$WORK/out3i9h" 2>&1 || { cat "$WORK/out3i9h"; fail "update.sh stopped the release over an unreadable ComfyUI digest"; }
hasnt "ImageComfyImageTag="
grep -q "could not be read back" "$WORK/out3i9h" || fail "an unreadable ComfyUI digest was not explained as unreadable"
grep -q "most likely copied before this pin was chosen" "$WORK/out3i9h" \
  && fail "an unreadable ComfyUI digest was explained with the real-mismatch wording"
# Unpinned, the same failed read must not undo a copy that succeeded.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_COMFY_IN_ECR=0 STUB_ENGINES_LIVE=1 STUB_ENGINES_IMAGE_ON=1 \
  STUB_COMFY_WANT="$COMFY_OLD" STUB_COMFY_DIGEST_FAILS=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i9h2" 2>&1 \
  || { cat "$WORK/out3i9h2"; fail "an unpinned update failed on an unreadable ComfyUI digest"; }
has "ImageComfyImageTag=$COMFY_DEFAULT"

echo "   3i-9i: a pinned digest GHCR has not got points at the pin, not at a re-bake"
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_COMFY_IN_ECR=0 STUB_COMFY_IN_GHCR=0 STUB_ENGINES_LIVE=1 \
  STUB_ENGINES_IMAGE_ON=1 STUB_COMFY_WANT="$COMFY_OLD" \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --comfy-digest "$PIN" \
  > "$WORK/out3i9i" 2>&1 || { cat "$WORK/out3i9i"; fail "update.sh stopped the release over a pin absent from GHCR"; }
grep -q "check the --comfy-digest value" "$WORK/out3i9i" || fail "a pin absent from GHCR was not blamed on the pin"
hasnt "crane copy ghcr.io/k-k1/agent-fleet/comfyui"
hasnt "ImageComfyImageTag="

echo "   3i-9j: a pin with nothing to pin is said to be ignored; a malformed one is refused"
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_COMFY_IN_ECR=0 STUB_ENGINES_LIVE=1 STUB_ENGINES_IMAGE_ON=1 \
  STUB_COMFY_WANT="$COMFY_DEFAULT" \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --comfy-digest "$PIN" \
  > "$WORK/out3i9j" 2>&1 || { cat "$WORK/out3i9j"; fail "update.sh failed with an unused --comfy-digest"; }
grep -q -- "--comfy-digest is ignored" "$WORK/out3i9j" || fail "an unused --comfy-digest was dropped silently"
hasnt "crane copy ghcr.io/k-k1/agent-fleet/comfyui"
: > "$LOG"
rc=0
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --comfy-digest not-a-digest \
  >/dev/null 2>"$WORK/out3i9j.err" || rc=$?
[ "$rc" = 2 ] || fail "a malformed --comfy-digest was not refused with exit 2 (got $rc)"
grep -q -- "--comfy-digest wants" "$WORK/out3i9j.err" || fail "the malformed --comfy-digest was not explained"
hasnt "cloudformation"

echo "== case 3i-5: a 20-platform change set that REPLACES something is handed back =="
# Replacing an ECR repository throws its images away and replacing a role breaks every task
# that names it. Neither is something a release does on its own, and the refusal has to come
# before anything else runs.
: > "$LOG"
rc=0
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 STUB_PLATFORM_REPLACE=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i5" 2>&1 || rc=$?
[ "$rc" != 0 ] || fail "update.sh executed a change set that replaces a resource"
grep -q "EcrControlPlane" "$WORK/out3i5" || fail "it did not name what would be replaced"
hasnt "cloudformation execute-change-set"
hasnt "crane copy ghcr.io/k-k1/agent-fleet/engine-tools"
hasnt "cloudformation deploy --stack-name af-ecs-engines"

echo "== case 3i-6: 20-platform is deployed only on the round where something moved =="
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 STUB_PLATFORM_CHANGES=0 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress > "$WORK/out3i6" 2>&1 \
  || { cat "$WORK/out3i6"; fail "update.sh failed on an empty 20-platform change set"; }
hasnt "cloudformation execute-change-set"
grep -q "nothing moved in 20-platform" "$WORK/out3i6" || fail "an empty change set was not reported"
# The rest of the release is unaffected by it.
has "cloudformation deploy --stack-name af-ecs-engines"
has "cloudformation deploy --stack-name t-ingress"

echo "== case 3i-7: --dry-run shows the order and the plan, and runs none of it =="
# 🔴 Assert on the OUTPUT here, not on the call log: a dry run executes nothing, so an
# assertion on the log passes just as happily for a step that decided to do nothing at all.
: > "$LOG"
VERSION=9.9.9-dev-test STUB_ECR_HAS=1 STUB_ENGINES_LIVE=1 \
  "$ECS/update.sh" --profile p4 --region ap-northeast-1 --stack t-ingress --dry-run > "$WORK/out3i7" 2>&1 \
  || { cat "$WORK/out3i7"; fail "update.sh --dry-run failed"; }
grep -q "1. t-platform (20-platform" "$WORK/out3i7" || fail "the plan did not name 20-platform first"
grep -q "4. af-engine-tools:2026-09-16 into ECR, then af-ecs-engines" "$WORK/out3i7" \
  || fail "the plan did not show the image going in before the engines stack"
grep -q "DRY: crane copy ghcr.io/k-k1/agent-fleet/engine-tools:2026-09-16" "$WORK/out3i7" \
  || fail "the dry run did not show the copy it would make"
hasnt "cloudformation execute-change-set"
hasnt "crane copy ghcr.io/k-k1/agent-fleet/engine-tools"

echo "== case 3b: a template over 51,200 bytes is handed over via S3 =="
#
# Without this it happens all over again. The moment 30-ingress.yaml went over 51,200 bytes,
# every path that deploys it stopped (standup and update both call the same
# `cloudformation deploy --template-file`). The AWS CLI refuses on file size before it calls
# the API, so the symptom surfaces as a CLI error, not a CFN one. And because teardown →
# rebuild had never been run end to end, the path that *creates* ingress had not run once in
# nearly three months (docs/log/73 §73.7.2).
#
# The decision is made on size, not on the name. Fatten one template and check that
# --s3-bucket appears only then.
: > "$LOG"
FATCFN="$WORK/cfn"; mkdir -p "$FATCFN"; cp "$ECS"/cfn/*.yaml "$FATCFN"/
python3 - "$FATCFN/30-ingress.yaml" <<'PYEOF'
import sys
p = sys.argv[1]
with open(p, "a") as f:
    f.write("\n# pad " + "x" * 60000 + "\n")
PYEOF
[ "$(wc -c < "$FATCFN/30-ingress.yaml")" -gt 51200 ] || fail "the padding had no effect"
[ "$(wc -c < "$FATCFN/00-network.yaml")" -le 51200 ] || fail "00-network is large too (the premise no longer holds)"
AF_STANDUP_CFN_DIR="$FATCFN" "$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out3b" </dev/null
grep -q "deploy --stack-name t-ingress .*--s3-bucket t-cfn-bucket" "$LOG" \
  || fail "the large 30-ingress was passed without --s3-bucket (the same incident again)"
# Small templates keep going the old way (routing them through S3 needs extra permissions and
# extra cleanup)
if grep -q "deploy --stack-name t-network .*--s3-bucket" "$LOG"; then
  fail "even small templates are being routed through S3"
fi

echo "== case 3b-2: the shipped templates stay inside 51,200 bytes =="
#
# case 3b covers the fallback -- hand it over through S3 once it is too big. This checks the
# step before that: not going over in the first place. The S3 route needs 20-platform's
# bucket, depends on the teardown order, and the CLI's error leaves nothing in CFN's events.
# Stay inside the wall and none of that applies.
#
# It fails rather than warns. 30-ingress grew silently to 54,681 bytes and nobody noticed
# until a stand-up three months later. The job here is to make the change that fattens it
# fail on the spot, so moving the limit has to be deliberate and shows up in the diff.
# Long prose belongs in cfn/PARAMETERS.md: a YAML comment counts toward the body exactly
# like a Description, so "move it to a #" saves nothing.
CFN_MAX=51200
for t in "$ECS"/cfn/*.yaml; do
  # 30-ingress is deployed after 20-platform's bucket exists and keeps its own, larger budget in
  # cfn-cp-settings-env-test.py (#3550); case 3b proves it goes through S3 past 51,200.
  [ "$(basename "$t")" = 30-ingress.yaml ] && continue
  sz="$(wc -c < "$t" | tr -d ' ')"
  if [ "$sz" -gt "$CFN_MAX" ]; then
    echo "NG: $(basename "$t") is $sz bytes > $CFN_MAX -- move the prose into cfn/PARAMETERS.md"
    exit 1
  fi
done

echo "== case 3b-3: a secret switch that is on needs its SSM parameter before anything is created =="
# 30-ingress wires AF_COMFY_API_KEY only when ComfyApiKey=on, and a Secrets entry whose parameter
# does not exist stops the CP task from starting -- after 00-20 are already up.
cp "$STATE/params/30-ingress" "$WORK/params-30-saved"
echo "ComfyApiKey=on" >> "$STATE/params/30-ingress"
: > "$LOG"
if STUB_NO_COMFY_KEY=1 "$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes \
     > "$WORK/out3b3" 2>&1 </dev/null; then
  fail "standup went on although ComfyApiKey=on and the SSM parameter is missing"
fi
grep -q "no SSM /af-cp/comfy-api-key (ComfyApiKey=on)" "$WORK/out3b3" \
  || fail "the missing secret was not named: $(tail -3 "$WORK/out3b3")"
hasnt "cloudformation deploy --stack-name t-network"
: > "$LOG"
"$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out3b3b" 2>&1 </dev/null \
  || fail "ComfyApiKey=on with the SSM parameter present was refused: $(tail -3 "$WORK/out3b3b")"
grep -q "deploy --stack-name t-ingress .*ComfyApiKey=on" "$LOG" || fail "ComfyApiKey=on did not reach 30-ingress"
# GitHub: the dedicated sign-in App replaces github-client-secret, so standup must not demand it
# then -- but must when the switch is off (the template injects it for GithubAllowedOrgs).
printf 'GithubAllowedOrgs=example-org\n' >> "$STATE/params/30-ingress"
: > "$LOG"
if STUB_NO_GH_KEY=1 "$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes \
     > "$WORK/out3b4" 2>&1 </dev/null; then
  fail "standup went on although GithubAllowedOrgs is set and github-client-secret is missing"
fi
grep -q "no SSM /af-cp/github-client-secret" "$WORK/out3b4" || fail "the missing github-client-secret was not named"
printf 'GithubLoginSecret=on\n' >> "$STATE/params/30-ingress"
: > "$LOG"
STUB_NO_GH_KEY=1 "$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out3b5" 2>&1 </dev/null \
  || fail "GithubLoginSecret=on was refused for the missing legacy github-client-secret: $(tail -3 "$WORK/out3b5")"
cp "$WORK/params-30-saved" "$STATE/params/30-ingress"
# Web Push (#4883): the switch needs its VAPID key in SSM and a usable contact.
printf 'WebPush=on\nWebPushSubject=mailto:ops@example.com\n' >> "$STATE/params/30-ingress"
: > "$LOG"
if STUB_NO_PUSH_KEY=1 "$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes \
     > "$WORK/out3b6" 2>&1 </dev/null; then
  fail "standup went on although WebPush=on and the SSM parameter is missing"
fi
grep -q "no SSM /af-cp/web-push-vapid-key (WebPush=on)" "$WORK/out3b6" \
  || fail "the missing VAPID key was not named: $(tail -3 "$WORK/out3b6")"
hasnt "cloudformation deploy --stack-name t-network"
: > "$LOG"
"$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out3b7" 2>&1 </dev/null \
  || fail "WebPush=on with the key and a contact was refused: $(tail -3 "$WORK/out3b7")"
grep -q "deploy --stack-name t-ingress .*WebPush=on" "$LOG" || fail "WebPush=on did not reach 30-ingress"
grep -q "deploy --stack-name t-ingress .*WebPushSubject=mailto:ops@example.com" "$LOG" \
  || fail "WebPushSubject did not reach 30-ingress with WebPush=on (the template's Rule would refuse it)"
# A contact the CP would reject (pushsrv.validSubject) is refused up front, before anything is built.
for bad in ops@example.com mailto:bogus mailto: "mailto:a b@example.com" "mailto:a@example.com,broken" https:// https:///missing-host https://example.com:invalid http://example.com; do
  cp "$WORK/params-30-saved" "$STATE/params/30-ingress"
  printf 'WebPush=on\nWebPushSubject=%s\n' "$bad" >> "$STATE/params/30-ingress"
  : > "$LOG"
  if "$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes \
       > "$WORK/out3b8" 2>&1 </dev/null; then
    fail "standup went on although WebPushSubject '$bad' is not a contact the CP accepts"
  fi
  grep -q "WebPush=on needs WebPushSubject" "$WORK/out3b8" || fail "the bad contact '$bad' was not named: $(tail -3 "$WORK/out3b8")"
  hasnt "cloudformation deploy --stack-name t-network"
done
# Contacts the CP accepts go through: an https URL (any case of the scheme, with a port), and
# surrounding blanks (the CP trims them).
for good in "https://example.com:8443/contact" "HTTPS://example.com" " mailto:ops@example.com "; do
  cp "$WORK/params-30-saved" "$STATE/params/30-ingress"
  printf 'WebPush=on\nWebPushSubject=%s\n' "$good" >> "$STATE/params/30-ingress"
  : > "$LOG"
  "$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out3b8" 2>&1 </dev/null \
    || fail "WebPushSubject '$good' was refused: $(tail -3 "$WORK/out3b8")"
  grep -qF "WebPushSubject=$good" "$LOG" || fail "WebPushSubject '$good' did not reach 30-ingress"
done
# With the switch off the key is not needed and the knobs are not looked at.
cp "$WORK/params-30-saved" "$STATE/params/30-ingress"
printf 'WebPush=off\nWebPushSubject=junk\n' >> "$STATE/params/30-ingress"
: > "$LOG"
STUB_NO_PUSH_KEY=1 "$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out3b9" 2>&1 </dev/null \
  || fail "WebPush=off was refused for the missing VAPID key or the contact: $(tail -3 "$WORK/out3b9")"
cp "$WORK/params-30-saved" "$STATE/params/30-ingress"

echo "== case 3c: teardown empties the bucket before deleting 20-platform =="
# CFN cannot delete a bucket that still has contents. Skip this and 20-platform stops at
# DELETE_FAILED, so the teardown dies half way -- and the next stand-up again goes unproven.
: > "$LOG"
"$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out3c" </dev/null
order "s3 rm s3://t-cfn-bucket --recursive" "cloudformation delete-stack --stack-name t-platform"

echo "== case 3d: capture does not drop values that exist only in the outputs =="
#
# An empty parameter can be the mark of a branch that says "create it yourself", and the id
# of the thing created then exists only on the output side. Copy the parameters alone and the
# stand-up picks "create" again from the same empty value, orphaning the previous resource
# (a Retain'd EIP) — the egress address a customer put on their allow-list silently changes.
# This was hit for real on a full pass against a live deployment.
: > "$LOG"
CAPOUT="$WORK/capture"; rm -rf "$CAPOUT"
AF_DEPLOY_STATE_DIR="$CAPOUT" "$ECS/capture-env.sh" --profile p --region ap-northeast-1 --stack t-ingress > "$WORK/out3d" </dev/null
CAPFILE="$CAPOUT/p.ap-northeast-1.t-ingress/params/00-network"
[ -r "$CAPFILE" ] || fail "capture did not write 00-network"
grep -q "^NatEipAllocationId=eipalloc-REAL$" "$CAPFILE" \
  || fail "the empty parameter was not filled in from the output (the stand-up would orphan the EIP): $(grep NatEip "$CAPFILE" || echo '<no such line>')"
# Outputs that are not parameters must not be copied across (CFN rejects parameters it does not know)
if grep -q "^VpcId=" "$CAPFILE"; then fail "an output that is not a parameter was copied into the capture"; fi
{ grep -q "^GatewayEipAllocationId=eipalloc-GW$" "$CAPFILE" && grep -q "^GatewayEipAddress=203.0.113.7$" "$CAPFILE"; } \
  || fail "the workspace egress address was not captured from the outputs (a rebuild would allocate a new one): $(grep GatewayEip "$CAPFILE" || echo '<no such line>')"

echo "== case 3e: the preflight required-parameter check does not miss because of formatting =="
#
# This check (matching the capture against the templates) is the kind that shows nothing when
# it misses, and it did count on a hardcoded 2-space / 4-space indent. Feed it a template
# written differently and it finds 0 required parameters, so the whole point — "say what is
# missing before standing anything up" — silently disappears. It is the same shape as "a path
# that never runs can be broken without anyone knowing", so make it run here.
#
# Two runs:
#   3e-1 a template that differs only in depth -> it must still report the missing required parameter
#   3e-2 a template with the section present but nothing readable -> it must say it found nothing
: > "$LOG"
IDCFN="$WORK/cfn-indent"; mkdir -p "$IDCFN"; cp "$ECS"/cfn/*.yaml "$IDCFN"/
# 4-space indentation. `Fqdn` has no Default, so it is required, and the capture (VpcCidr only) lacks it.
cat > "$IDCFN/00-network.yaml" <<'YEOF'
AWSTemplateFormatVersion: '2010-09-09'
Description: a template written with 4-space indentation (a hardcoded depth reads none of it)
Parameters:
    VpcCidr:
        Type: String
        Default: 10.20.0.0/16
    ReindentProbe:
        Type: String
        Description: >-
            Has no Default, so it is required. The capture does not have it, so preflight should say so
Resources:
    Vpc:
        Type: AWS::EC2::VPC
        Properties:
            CidrBlock: !Ref VpcCidr
YEOF
if AF_STANDUP_CFN_DIR="$IDCFN" "$ECS/standup.sh" --profile p --region ap-northeast-1 \
     --stack t-ingress --yes > "$WORK/out3e1" 2>&1 </dev/null; then
  fail "a differently indented template let a missing required parameter through (the check is a no-op)"
fi
grep -q "required parameter ReindentProbe is missing" "$WORK/out3e1" \
  || fail "the reason for the missing parameter was not printed: $(tail -3 "$WORK/out3e1")"
# It must not have started standing anything up (the value of this check is that it stops before 00-20 are created)
hasnt "cloudformation deploy --stack-name t-network"

# 3e-2: the section is present but not one entry is readable (flow style). Do not pass quietly on "0 required".
: > "$LOG"
cat > "$IDCFN/00-network.yaml" <<'YEOF'
AWSTemplateFormatVersion: '2010-09-09'
Parameters: { VpcCidr: { Type: String, Default: 10.20.0.0/16 } }
Resources:
  Vpc:
    Type: AWS::EC2::VPC
YEOF
if AF_STANDUP_CFN_DIR="$IDCFN" "$ECS/standup.sh" --profile p --region ap-northeast-1 \
     --stack t-ingress --yes > "$WORK/out3e2" 2>&1 </dev/null; then
  fail "preflight passed although it could not read a single entry under Parameters: (the no-op is invisible)"
fi
grep -q "read no Parameters: at all" "$WORK/out3e2" \
  || fail "it did not declare that it read nothing: $(tail -3 "$WORK/out3e2")"
hasnt "cloudformation deploy --stack-name t-network"

echo "== case 4: pause stops the control plane LAST =="
: > "$LOG"
"$ECS/pause.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4" </dev/null
order "ecs update-service --cluster t-cluster --service af-ws-alice --desired-count 0" "ec2 stop-instances"
order "ec2 stop-instances" "ecs update-service --cluster t-cluster --service af-t-ingress-cp --desired-count 0"
# No engine stack, no box, no database here: none of the new steps may fire.
hasnt "ec2 terminate-instances"
hasnt "rds stop-db-instance"

CP_DOWN="ecs update-service --cluster t-cluster --service af-t-ingress-cp --desired-count 0"
CP_UP="ecs update-service --cluster t-cluster --service af-t-ingress-cp --desired-count 1"

echo "== case 4b: --fast ends the engine boxes and the helper services, and sweeps again after the CP =="
: > "$LOG"
STUB_ENGINES_LIVE=1 STUB_ENGINE_BOXES=1 STUB_ENGINE_SVC_UP=1 \
  "$ECS/pause.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4b" </dev/null
order "ecs update-service --cluster t-cluster --service af-af-ecs-engines-image --desired-count 0" "$CP_DOWN"
order "ec2 terminate-instances --instance-ids i-gpu" "$CP_DOWN"
# The sweep: asked again once the CP is gone (a static stub still answers i-gpu, so the
# last terminate lands after the CP stop).
order_again "$CP_DOWN" "ec2 terminate-instances --instance-ids i-gpu"
# Engine boxes are terminated, never stopped: stop-instances belongs to the slots alone.
hasnt "ec2 stop-instances --instance-ids i-gpu"

echo "== case 4c: a box bought between the wait and the CP stop is ended by the sweep =="
: > "$LOG"
STUB_NO_SLOTS=1 STUB_ENGINE_BOXES=late \
  "$ECS/pause.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out4c" </dev/null
order "$CP_DOWN" "ec2 terminate-instances --instance-ids i-late"
grep -q "no CP left to end them" "$WORK/out4c" || fail "the sweep did not say why it terminated: $(tail -3 "$WORK/out4c")"

echo "== case 4c2: a workspace and slot that came back during the CP stop are re-stopped =="
for mode in --fast ""; do
  : > "$LOG"
  STUB_WS_LATE=1 STUB_SLOTS_LATE=1 \
    "$ECS/pause.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes $mode > "$WORK/out4c2" </dev/null
  order "$CP_DOWN" "ecs update-service --cluster t-cluster --service af-ws-probe --desired-count 0"
  order "$CP_DOWN" "ec2 stop-instances --instance-ids i-late-slot"
  grep -q "a workspace came back" "$WORK/out4c2" || fail "the re-check did not say what it re-stopped ($mode): $(tail -3 "$WORK/out4c2")"
done
echo "== case 4c2b: the sweep waits until the CP's task is STOPPED, not just until desired 0 settles =="
: > "$LOG"
STUB_CP_TASK=stopping STUB_WS_LATE=1 STUB_SLOTS_LATE=1 \
  "$ECS/pause.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4c2b" </dev/null
[ "$(grep -c "describe-tasks.*cptask1.*lastStatus" "$LOG")" -ge 2 ] || fail "the CP's task was not read until STOPPED"
a="$(lineno_last "cptask1 --query tasks[?lastStatus")"; b="$(lineno "service af-ws-probe --desired-count 0")"
[ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ] || fail "the sweep ran before the CP's task was STOPPED"
order "cptask1 --query tasks[?lastStatus" "ec2 stop-instances --instance-ids i-late-slot"
for knob in STUB_CP_TASK=stuck STUB_CP_TASK=fail; do
  : > "$LOG"
  if env "$knob" AF_CP_TASK_WAIT_SEC=0 \
       "$ECS/pause.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4c2c" 2>&1 </dev/null; then
    fail "$knob: pause reported success without a confirmed-stopped CP"
  fi
  grep -q "could not confirm that the CP's task is STOPPED" "$WORK/out4c2c" || fail "$knob: no explanation: $(tail -3 "$WORK/out4c2c")"
done
echo "== case 4c2d: an unreadable sweep fails the run instead of printing paused =="
for knob in STUB_LIST_SERVICES_FAIL=1 STUB_WS_FAILURES=1 STUB_SLOTS_FAIL=1; do
  : > "$LOG"
  if env "$knob" "$ECS/pause.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4c2d" 2>&1 </dev/null; then
    fail "$knob: an unreadable post-CP sweep still ended in success"
  fi
  grep -q "could not read the" "$WORK/out4c2d" || fail "$knob: no ERROR: $(tail -3 "$WORK/out4c2d")"
  # The rest of the cleanup still ran.
  has "$CP_DOWN"
done
echo "== case 4c3: nothing came back, nothing is re-stopped =="
: > "$LOG"
STUB_WS_DESIRED0=1 STUB_NO_SLOTS=1 \
  "$ECS/pause.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4c3" </dev/null
grep -q "came back" "$WORK/out4c3" && fail "a quiet pause claimed something came back"
hasnt "ecs update-service --cluster t-cluster --service af-ws-"

echo "== case 4d: the database stops AFTER the control plane, and only when it is running =="
: > "$LOG"
"$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4d" </dev/null
order "$CP_DOWN" "rds stop-db-instance --db-instance-identifier t-db"
: > "$LOG"
STUB_DB_STATUS=stopped \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4d2" </dev/null
hasnt "rds stop-db-instance"   # stopping a stopped instance is refused by RDS
: > "$LOG"
"$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast --keep-db > "$WORK/out4d3" </dev/null
hasnt "rds stop-db-instance"
grep -q "kept running" "$WORK/out4d3" || fail "--keep-db did not say the database is still billing"

echo "== case 4e: --up starts the database and waits for it BEFORE the control plane =="
: > "$LOG"
STUB_DB_STATUS=stopped \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4e" </dev/null
order "rds start-db-instance --db-instance-identifier t-db" "$CP_UP"
order "rds wait db-instance-available --db-instance-identifier t-db" "$CP_UP"
: > "$LOG"
"$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4e2" </dev/null
hasnt "rds start-db-instance"   # already available: nothing to start
has "$CP_UP"

echo "== case 4f: --status flags RDS's 7-day restart and a box with no CP =="
: > "$LOG"
STUB_ENGINE_BOXES=1 \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4f" </dev/null
grep -q "restarts a" "$WORK/out4f" || fail "status did not flag a running database under a paused CP"
grep -q "no control plane to end them" "$WORK/out4f" || fail "status did not flag a GPU box with no CP"
hasnt "update-service"; hasnt "terminate-instances"; hasnt "stop-db-instance"   # status changes nothing

echo "== case 4g: without --yes, pause writes nothing =="
: > "$LOG"
STUB_ENGINES_LIVE=1 STUB_ENGINE_BOXES=1 STUB_ENGINE_SVC_UP=1 \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --fast > "$WORK/out4g" </dev/null
hasnt "update-service"; hasnt "terminate-instances"; hasnt "stop-instances"; hasnt "stop-db-instance"
grep -q "database stopped" "$WORK/out4g" || fail "the plan did not mention the database step"
grep -q "NAT gateway deleted" "$WORK/out4g" || fail "the plan did not mention the NAT step"
hasnt "cloudformation deploy"; hasnt "add-tags-to-resource"

NAT_DEL="cloudformation deploy --stack-name t-network"

echo "== case 4h: the NAT gateway goes LAST (after the CP, the sweep and the database), through the stack =="
: > "$LOG"
"$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4h" </dev/null
order "$CP_DOWN" "rds add-tags-to-resource"
order "rds add-tags-to-resource" "rds stop-db-instance --db-instance-identifier t-db"   # tagged before it can be force-started
order "rds stop-db-instance --db-instance-identifier t-db" "$NAT_DEL"
has "NatEnabled=false"
has "rds add-tags-to-resource --resource-name arn:aws:rds:ap-northeast-1:123456789012:db:t-db --tags Key=af-paused,Value=true"
hasnt "delete-nat-gateway"   # never by hand: the stack would keep a dead physical id
: > "$LOG"
STUB_DB_STATUS=stopped \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4h2" </dev/null
has "rds add-tags-to-resource"   # a database that is already stopped is tagged all the same

echo "== case 4i: --keep-nat, and a NAT that is already gone, leave the network stack alone =="
: > "$LOG"
"$ECS/pause.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --fast --keep-nat > "$WORK/out4i" </dev/null
hasnt "$NAT_DEL"
grep -q "NAT (kept" "$WORK/out4i" || fail "--keep-nat did not say the gateway is still billing"
: > "$LOG"
STUB_NAT_ENABLED=false \
  "$ECS/pause.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4i2" </dev/null
hasnt "$NAT_DEL"
: > "$LOG"
"$ECS/pause.sh" --profile p --region ap-northeast-1 --stack t-ingress --fast --dry-run --yes > "$WORK/out4i3" </dev/null
hasnt "cloudformation deploy"
grep -q "DRY: cloudformation deploy --stack-name t-network .*NatEnabled=false" "$WORK/out4i3" || fail "dry-run did not print the NAT step"

echo "== case 4j: --up brings the NAT back FIRST, and takes the tag off before it starts the database =="
: > "$LOG"
STUB_NAT_ENABLED=false STUB_DB_STATUS=stopped \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4j" </dev/null
order "$NAT_DEL" "rds remove-tags-from-resource"
order "rds remove-tags-from-resource" "rds start-db-instance --db-instance-identifier t-db"
order "rds start-db-instance --db-instance-identifier t-db" "$CP_UP"
has "NatEnabled=true"
has "--tag-keys af-paused"
: > "$LOG"
"$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4j2" </dev/null
hasnt "$NAT_DEL"   # the gateway is already there: nothing to recreate

echo "== case 4j-ws: pause/--up on a network stack older than #2716 never switches the S3 endpoint on =="
# The checkout's 00-network adds the workspace subnets and S3Endpoint; the endpoint's policy would
# refuse the own S3 of every workspace still in a private subnet, so an old stack gets "false".
: > "$LOG"
STUB_NAT_ENABLED=false \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4jw" 2>&1 </dev/null
grep -q "$NAT_DEL .*NatEnabled=true S3EndpointEnabled=false" "$LOG" \
  || fail "--up on a stack without S3EndpointEnabled did not pass S3EndpointEnabled=false"
: > "$LOG"
"$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4jw2" 2>&1 </dev/null
grep -q "$NAT_DEL .*NatEnabled=false S3EndpointEnabled=false" "$LOG" \
  || fail "pause on a stack without S3EndpointEnabled did not pass S3EndpointEnabled=false"
# A stack that already has the switch keeps its value: the operator's step, not pause.sh's.
: > "$LOG"
STUB_NAT_ENABLED=false STUB_S3EP=true \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4jw3" 2>&1 </dev/null
has "NatEnabled=true"
if grep -q "S3EndpointEnabled=" "$LOG"; then fail "--up overrode an existing S3EndpointEnabled"; fi
# --up says so, before the CP is back, when the CP is not using the network's workspace subnets.
grep -q "WARNING: .* has workspace subnets" "$WORK/out4jw" && fail "warned without workspace subnets in the network"
: > "$LOG"
STUB_WS_SUBNETS=subnet-0a,subnet-0b STUB_S3EP=true \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4jw4" 2>&1 </dev/null
grep -q "WARNING: t-network has workspace subnets (subnet-0a,subnet-0b) that the CP is not using" "$WORK/out4jw4" \
  || { cat "$WORK/out4jw4"; fail "--up did not warn that the CP lacks the workspace subnets"; }
grep -q "The S3 endpoint is ON" "$WORK/out4jw4" || fail "--up did not say the endpoint refuses workspace S3"
: > "$LOG"
STUB_WS_SUBNETS=subnet-0a,subnet-0b STUB_ING_WS=subnet-0a,subnet-0b STUB_S3EP=true \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4jw5" 2>&1 </dev/null
if grep -q "WARNING: .* has workspace subnets" "$WORK/out4jw5"; then fail "warned although the CP uses the workspace subnets"; fi

echo "== case 4j-egress: pause stops the egress gateway after the Workspaces and before the CP (#2729) =="
GW_DOWN="--parameter-overrides GatewayEnabled=false"
: > "$LOG"
STUB_EGRESS_ROUTE=gateway \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4je" 2>&1 </dev/null \
  || { cat "$WORK/out4je"; fail "pause.sh failed on a stack with EgressRoute=gateway"; }
order "ecs update-service --cluster t-cluster --service af-ws-alice --desired-count 0" "ecs describe-tasks"
order "ecs describe-tasks" "ssm send-command --instance-ids i-gw"
grep -q "ssm send-command .*egress gateway drain" "$LOG" || fail "pause.sh did not drain the gateway"
order "get-command-invocation --command-id cmd-drain" "$GW_DOWN"
order "$GW_DOWN" "$CP_DOWN"
grep -q "$NAT_DEL .*--capabilities CAPABILITY_IAM $GW_DOWN" "$LOG" || fail "the gateway was not stopped through the network stack"
# The NAT still goes last, in its own deploy that leaves the gateway switch alone.
order "$CP_DOWN" "--parameter-overrides NatEnabled=false"
grep "NatEnabled=false" "$LOG" | grep -q "GatewayEnabled" && fail "the NAT deploy touched GatewayEnabled"
# Never the interface or the address: they are the route target and the egress address.
hasnt "release-address"; hasnt "disassociate-address"; hasnt "delete-network-interface"; hasnt "detach-network-interface"
hasnt "autoscaling "   # through the stack only, or the next deploy scales it back

echo "== case 4j-egress-scripts: what the gateway runs: applied (not just written) policy, and the drain =="
# The two scripts env.sh sends through SSM, run here with fake systemctl / journalctl and their
# paths moved under $GW. Python is the real one (the drain reads xattrs and state.json).
GW="$WORK/gw"; mkdir -p "$GW/bin" "$GW/lib" "$GW/log" "$GW/run"
gw_script() { # gw_script PROBE|DRAIN -> the script with its paths under $GW
  # shellcheck disable=SC1091  # only the two variables are read
  ( . "$ECS/env.sh"; eval "printf '%s\n' \"\$AF_GATEWAY_$1\"" ) |
    sed -e "s#/var/lib/af-egress-agent#$GW/lib#g" -e "s#/var/log/squid#$GW/log#g" -e "s#/run/#$GW/run/#g"
}
# Squid's state is a file: stop creates it (GW_STOP=fail fails, GW_STOP=noop leaves Squid
# running), start removes it.
cat > "$GW/bin/systemctl" <<'FAKE'
#!/usr/bin/env bash
echo "systemctl $*" >> "$GW_LOG"
case "$1" in
  is-active) [ "${*: -1}" = squid ] && [ -e "$GW_STATE/squid-stopped" ] && exit 3
             [ "${GW_ACTIVE:-1}" = 1 ] ;;
  stop) case "${GW_STOP:-ok}" in
          fail) echo "injected stop failure" >&2; exit 1 ;;
          noop) ;;
          *) touch "$GW_STATE/squid-stopped" ;;
        esac ;;
  start) rm -f "$GW_STATE/squid-stopped" ;;
  show) echo "${GW_INV:-inv-now}" ;;
esac
FAKE
cat > "$GW/bin/journalctl" <<'FAKE'
#!/usr/bin/env bash
for a in "$@"; do case "$a" in _SYSTEMD_INVOCATION_ID=*) cat "$GW_JOURNAL/${a#*=}" 2>/dev/null ;; esac; done
FAKE
chmod +x "$GW/bin/systemctl" "$GW/bin/journalctl"
mkdir -p "$GW/journal"
gw_run() { GW_LOG="$GW/calls" GW_JOURNAL="$GW/journal" GW_STATE="$GW/run" PATH="$GW/bin:$PATH" bash -c "$(gw_script "$1")"; }
MODE_AGENT='# Generated by control-plane egress-agent. Do not edit: the next policy change overwrites it.
# mode: enforce'
# Journal lines as `journalctl -o short-unix` prints them; the files' mtimes are set to match.
jl() { echo "$1 ip-10-20-0-5 af-cp[812]: 2026/10/25 09:00:00 egress-agent: $2"; }
policy_at() { # policy_at <unix time> [bootstrap]: the two policy files, last written then
  if [ "${2:-}" = bootstrap ]; then printf '# bootstrap: closed until the first policy\nhttp_access deny all\n' > "$GW/lib/af-mode.conf"
  else printf '%s\n' "$MODE_AGENT" > "$GW/lib/af-mode.conf"; fi
  echo .example.com > "$GW/lib/af-allow.txt"
  touch -d "@$1" "$GW/lib/af-mode.conf" "$GW/lib/af-allow.txt"
}
APPLIED='policy applied (enforce)'
policy_at 1000 bootstrap; jl 1100 "$APPLIED" > "$GW/journal/inv-now"
[ "$(gw_run PROBE)" = af-gw-up ] || fail "probe: the bootstrap mode file read as ready"
policy_at 1000; : > "$GW/journal/inv-now"; jl 1100 "$APPLIED" > "$GW/journal/inv-old"
[ "$(gw_run PROBE)" = af-gw-up ] || fail "probe: a policy applied by an earlier run of the agent read as ready"
jl 1100 'policy not updated, keeping the last one that worked: reload: exit status 1' > "$GW/journal/inv-now"
[ "$(gw_run PROBE)" = af-gw-up ] || fail "probe: a written policy whose reload failed read as ready"
jl 1100 "$APPLIED" > "$GW/journal/inv-now"
[ "$(gw_run PROBE)" = af-gw-ready ] || fail "probe: an applied policy did not read as ready"
# Started while the CP was down: the policy on disk (written by an earlier run) reloaded; the CP
# later answers with the same policy, so no "policy applied" ever follows. Ready all the same.
{ jl 1100 'reloaded Squid with the policy on disk (enforce)'
  jl 1130 'policy not updated, keeping the last one that worked: dial tcp: connection refused'; } > "$GW/journal/inv-now"
[ "$(gw_run PROBE)" = af-gw-ready ] || fail "probe: a policy reloaded from disk in this run (CP answers the same) did not read as ready"
# A new instance: the bootstrap files reloaded from disk while the CP was down, then the CP's
# policy written and its reload failed, or not run yet. Squid still has the bootstrap policy.
policy_at 1150; { jl 1100 'reloaded Squid with the policy on disk (log-only)'
  jl 1160 'policy not updated, keeping the last one that worked: reload: exit status 1'; } > "$GW/journal/inv-now"
[ "$(gw_run PROBE)" = af-gw-up ] || fail "probe: a bootstrap reload followed by a failed reload of the CP's policy read as ready"
jl 1100 'reloaded Squid with the policy on disk (log-only)' > "$GW/journal/inv-now"
[ "$(gw_run PROBE)" = af-gw-up ] || fail "probe: a bootstrap reload with the CP's policy written but not yet reloaded read as ready"
jl 1170 "$APPLIED" >> "$GW/journal/inv-now"
[ "$(gw_run PROBE)" = af-gw-ready ] || fail "probe: the CP's policy reloaded after it was written did not read as ready"
# Only the allow file changed (same mode): its write counts too.
touch -d @1200 "$GW/lib/af-allow.txt"
[ "$(gw_run PROBE)" = af-gw-up ] || fail "probe: an allow file written after the last reload read as ready"
policy_at 1000; jl 1100 "$APPLIED" > "$GW/journal/inv-now"
[ "$(GW_ACTIVE=0 gw_run PROBE)" = af-gw-starting ] || fail "probe: stopped services did not read as starting"
: > "$GW/calls"; touch "$GW/run/af-egress-drained"
gw_run PROBE > /dev/null
grep -q "systemctl start squid" "$GW/calls" && [ ! -e "$GW/run/af-egress-drained" ] \
  || fail "probe: Squid stopped by a drain was not started again"
: > "$GW/calls"; gw_run PROBE > /dev/null
grep -q "systemctl start" "$GW/calls" && fail "probe: started Squid without the drain's marker (a booting box would run the default config)"
# The drain: the log against the committed offsets, by generation id.
printf 'a\nbb\n' > "$GW/log/af-egress.log"; printf 'old\n' > "$GW/log/af-egress.log.0"
python3 -c "import os,sys; os.setxattr(sys.argv[1],'user.af-egress.gen',b'g1'); os.setxattr(sys.argv[2],'user.af-egress.gen',b'g0')" \
  "$GW/log/af-egress.log" "$GW/log/af-egress.log.0" || fail "drain: this filesystem has no user xattrs (the check cannot run)"
echo '{"offsets":{"g1":2,"g0":4}}' > "$GW/lib/state.json"
: > "$GW/calls"
gw_run DRAIN | grep -q '^af-gw-pending 3 ' || fail "drain: a log line the CP has not accepted read as drained"
grep -q "systemctl stop squid" "$GW/calls" && [ -e "$GW/run/af-egress-drained" ] || fail "drain: Squid was not stopped behind its marker"
echo '{"offsets":{"g1":5}}' > "$GW/lib/state.json"
gw_run DRAIN | grep -q '^af-gw-pending 4 ' || fail "drain: an unshipped rotated log read as drained"
echo '{"offsets":{"g1":5,"g0":4}}' > "$GW/lib/state.json"
[ "$(gw_run DRAIN)" = af-gw-drained ] || fail "drain: a fully accepted log did not read as drained"
# A Squid that did not stop has no final log, however much of it was accepted.
rm -f "$GW/run/squid-stopped"
out="$(GW_STOP=fail gw_run DRAIN 2>/dev/null)"
case "$out" in af-gw-error*) ;; *) fail "drain: a failed Squid stop read as '$out'" ;; esac
out="$(GW_STOP=noop gw_run DRAIN)"
case "$out" in af-gw-error*) ;; *) fail "drain: a Squid still running read as '$out'" ;; esac
rm -f "$GW/run/af-egress-drained" "$GW/run/squid-stopped"; chmod 0555 "$GW/run"
out="$(gw_run DRAIN 2>/dev/null)"; chmod 0755 "$GW/run"
[ "$out" = 'af-gw-error: cannot write the drain marker' ] || fail "drain: an unwritable marker read as '$out'"
rm "$GW/lib/state.json"
gw_run DRAIN | grep -q '^af-gw-pending' || fail "drain: no state file read as drained"

echo "== case 4j-egress-drain: nothing unconfirmed is destroyed: tasks, task reads and the log =="
# A workspace already at desired 0 (no service to stop) whose task is still up is waited for.
: > "$LOG"
STUB_EGRESS_ROUTE=gateway STUB_WS_DESIRED0=1 STUB_WS_TASKS=late \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4jd" 2>&1 </dev/null \
  || { cat "$WORK/out4jd"; fail "pause.sh failed waiting for a desired-0 workspace task"; }
hasnt "ecs update-service --cluster t-cluster --service af-ws-alice"
[ "$(grep -c "ecs describe-tasks" "$LOG")" -ge 2 ] || fail "the desired-0 task was not waited for"
order_again "ecs describe-tasks" "$GW_DOWN"
# A task that stays, a task read that is refused, a log the CP has not accepted: the gateway
# and the CP are both left running, and the run fails.
for knob in STUB_WS_TASKS=stuck STUB_WS_TASKS=fail STUB_ENI_FAIL=1 STUB_GW_DRAIN=pending; do
  : > "$LOG"
  if env STUB_EGRESS_ROUTE=gateway "$knob" AF_WS_TASK_WAIT_SEC=0 AF_GATEWAY_DRAIN_SEC=0 \
       "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4jd2" 2>&1 </dev/null; then
    fail "pause.sh exited 0 with $knob"
  fi
  hasnt "GatewayEnabled="; hasnt "$CP_DOWN"; hasnt "NatEnabled=false"
  grep -q "left running" "$WORK/out4jd2" || fail "$knob: pause.sh did not say the gateway and the CP were left running"
done
grep -q "not accepted all of the egress gateway's log" "$WORK/out4jd2" || fail "the drain failure did not say why"
# A report that failed once (the agent backs off) is waited out, not given up on.
: > "$LOG"
STUB_EGRESS_ROUTE=gateway STUB_GW_DRAIN=late \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4jd3" 2>&1 </dev/null \
  || { cat "$WORK/out4jd3"; fail "pause.sh gave up on a drain that completes on the second look"; }
order_again "get-command-invocation --command-id cmd-drain" "$GW_DOWN"
: > "$LOG"
STUB_EGRESS_ROUTE=gateway STUB_GW_ENABLED=false \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4je2" 2>&1 </dev/null
hasnt "GatewayEnabled="   # already stopped
: > "$LOG"
STUB_EGRESS_ROUTE=gateway \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --fast > "$WORK/out4je3" 2>&1 </dev/null
grep -q "engines idle -> egress gateway stopped -> CP desired 0" "$WORK/out4je3" || fail "the plan did not show the gateway step"
hasnt "cloudformation deploy"
: > "$LOG"
STUB_EGRESS_ROUTE=gateway \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast --dry-run > "$WORK/out4je4" 2>&1 </dev/null
grep -q "DRY: cloudformation deploy --stack-name t-network .*GatewayEnabled=false" "$WORK/out4je4" || fail "dry-run did not print the gateway step"
hasnt "cloudformation deploy"

echo "== case 4j-egress2: --up starts the gateway with the NAT and waits for it before and after the CP =="
: > "$LOG"
STUB_EGRESS_ROUTE=gateway STUB_GW_ENABLED=false STUB_NAT_ENABLED=false STUB_GW_PROBE=model \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4je5" 2>&1 </dev/null \
  || { cat "$WORK/out4je5"; fail "pause.sh --up failed on a stack with EgressRoute=gateway"; }
grep -q "$NAT_DEL .*--parameter-overrides NatEnabled=true GatewayEnabled=true" "$LOG" \
  || fail "--up did not start the NAT and the gateway in one network deploy"
order "GatewayEnabled=true" "ssm send-command --instance-ids i-gw"
order "ssm send-command --instance-ids i-gw" "$CP_UP"   # up before any workspace can start
order_again "$CP_UP" "ssm send-command --instance-ids i-gw"   # and its first policy after the CP
grep -q "first policy from the control plane" "$WORK/out4je5" || fail "--up did not say it waits for the first policy"
# A gateway that is already on is still waited for (an earlier --up may have stopped half way).
: > "$LOG"
STUB_EGRESS_ROUTE=gateway \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4je6" 2>&1 </dev/null
hasnt "$NAT_DEL"
order "ssm send-command --instance-ids i-gw" "$CP_UP"
# An interface nobody attaches: the CP stays down.
: > "$LOG"
if STUB_EGRESS_ROUTE=gateway STUB_GW_ENABLED=false STUB_GW_ATTACH='' AF_GATEWAY_WAIT_SEC=0 \
     "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4je7" 2>&1 </dev/null; then
  fail "--up exited 0 although the gateway never attached its interface"
fi
hasnt "$CP_UP"
grep -q "eni-gw is not attached" "$WORK/out4je7" || fail "--up did not say what it last saw of the gateway"
# Up, but no policy once the CP is there: a failure, after the CP.
: > "$LOG"
if STUB_EGRESS_ROUTE=gateway STUB_GW_PROBE=af-gw-up AF_GATEWAY_WAIT_SEC=0 \
     "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4je8" 2>&1 </dev/null; then
  fail "--up exited 0 although the gateway never got a policy"
fi
has "$CP_UP"
grep -q "has no policy from it" "$WORK/out4je8" || fail "--up did not say the gateway has no policy"
# Squid or the agent not running is not "up".
: > "$LOG"
if STUB_EGRESS_ROUTE=gateway STUB_GW_PROBE=af-gw-starting AF_GATEWAY_WAIT_SEC=0 \
     "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4je9" 2>&1 </dev/null; then
  fail "--up exited 0 although Squid / the agent were not running"
fi
hasnt "$CP_UP"

echo "== case 4j-egress3: --status shows the gateway; a stack without one is paused exactly as before =="
: > "$LOG"
STUB_EGRESS_ROUTE=gateway \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4je10" 2>&1 </dev/null
grep -q "egress gateway: on (i-gw)" "$WORK/out4je10" || fail "status did not show the running gateway"
grep -q "the egress gateway is on while the control plane is paused" "$WORK/out4je10" || fail "status did not flag a gateway left on"
hasnt "cloudformation deploy"; hasnt "ssm send-command"
: > "$LOG"
STUB_EGRESS_ROUTE=gateway STUB_GW_ENABLED=false \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4je11" 2>&1 </dev/null
grep -q "egress gateway: stopped" "$WORK/out4je11" || fail "status did not show the stopped gateway"
: > "$LOG"
"$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4je12" 2>&1 </dev/null
grep -q "egress gateway" "$WORK/out4je12" && fail "status showed a gateway on a stack without one"
for mode in --fast --up; do
  : > "$LOG"
  STUB_NAT_ENABLED=false STUB_GW_ENABLED=false \
    "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes "$mode" > "$WORK/out4je13" 2>&1 </dev/null
  hasnt "GatewayEnabled="; hasnt "ssm send-command"; hasnt "describe-network-interfaces"; hasnt "ecs describe-tasks"
done

echo "== case 4k: --status shows the NAT, and names the re-stop Lambda when the stack has one =="
: > "$LOG"
STUB_NAT_ENABLED=false STUB_RESTOP=t-data-RestopFunction-1 \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4k" </dev/null
grep -q "nat gateway   : deleted" "$WORK/out4k" || fail "status did not say the NAT is deleted"
grep -q "re-stop Lambda t-data-RestopFunction-1" "$WORK/out4k" || fail "status did not name the re-stop Lambda"
hasnt "cloudformation deploy"; hasnt "add-tags-to-resource"

echo "== case 4k2: --status shows a golden bake that workspaces-up cannot see =="
: > "$LOG"
"$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4k2a" 2>&1 </dev/null
grep -q "golden bake   : (none)" "$WORK/out4k2a" || fail "status did not say no golden bake is running"
: > "$LOG"
STUB_GOLDEN=service \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4k2b" 2>&1 </dev/null \
  || fail "status exited non-zero with a golden service running"
grep -q "golden bake   : .*af-ws-af-golden-af-golden-seed (service running)" "$WORK/out4k2b" || fail "status did not show the golden seed service"
grep -q "workspaces up : af-ws-alice *$" "$WORK/out4k2b" || fail "the workspaces-up line changed"
: > "$LOG"
STUB_GOLDEN=task STUB_WS_TASKS=stuck \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4k2c" 2>&1 </dev/null \
  || fail "status exited non-zero with a golden task alive"
grep -q "golden bake   : .*af-ws-af-golden-af-golden-probe (task not STOPPED)" "$WORK/out4k2c" || fail "status did not show the golden task"
: > "$LOG"
STUB_WS_TASKS=fail \
  "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4k2d" 2>&1 </dev/null \
  || fail "status exited non-zero when the tasks could not be read"
grep -q "golden bake   : (cannot tell" "$WORK/out4k2d" || fail "an unreadable task list was reported as none"
for g in arm; do
  : > "$LOG"
  STUB_GOLDEN=$g "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4k2e" 2>&1 </dev/null
  grep -q "golden bake   : .*af-ws-af-golden-af-golden-probe-arm64 (service running)" "$WORK/out4k2e" || fail "status missed the arm64 probe service"
done
: > "$LOG"
STUB_GOLDEN=armtask STUB_WS_TASKS=stuck "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4k2f" 2>&1 </dev/null
grep -q "golden bake   : .*af-ws-af-golden-af-golden-seed-arm64 (task not STOPPED)" "$WORK/out4k2f" || fail "status missed the arm64 seed task"
: > "$LOG"
STUB_GOLDEN=lookalike STUB_WS_TASKS=stuck "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4k2g" 2>&1 </dev/null
grep -q "golden bake   : (none)" "$WORK/out4k2g" || fail "status named a service or task that only starts like a bake"
: > "$LOG"
STUB_GOLDEN=service STUB_WS_FAILURES=1 "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4k2h" 2>&1 </dev/null
grep -q "golden bake   : (cannot tell" "$WORK/out4k2h" || fail "a service in failures[] was reported as not running"
: > "$LOG"
STUB_GOLDEN=task STUB_WS_TASKS=stuck STUB_TASK_FAILED=1 "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4k2i" 2>&1 </dev/null
grep -q "golden bake   : (cannot tell" "$WORK/out4k2i" || fail "a task in failures[] was reported as stopped"
# failures[] reaches only the second describe (the golden tasks'): the first one's answer must
# not be trusted on its own.
: > "$LOG"
STUB_GOLDEN=task STUB_WS_TASKS=stuck STUB_GOLDEN_TASK_FAILED=1 "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --status > "$WORK/out4k2j" 2>&1 </dev/null
grep -q "golden bake   : (cannot tell" "$WORK/out4k2j" || fail "a failure that came only with the second describe was dropped"
hasnt "update-service"; hasnt "stop-instances"

echo "== case 4l: a capture taken while paused (NatEnabled=false) still stands up WITH a NAT =="
STATE6="$AF_DEPLOY_STATE_DIR/p6.ap-northeast-1.t-ingress"
mkdir -p "$STATE6/params"
cp -a "$STATE/params/." "$STATE6/params/"
cp "$STATE/env" "$STATE6/env"
echo "NatEnabled=false" >> "$STATE6/params/00-network"
: > "$LOG"
"$ECS/standup.sh" --profile p6 --region ap-northeast-1 --stack t-ingress --yes --dry-run > "$WORK/out4l" </dev/null
grep -q "NatEnabled=true" "$WORK/out4l" || fail "standup did not force NatEnabled=true"
if grep -q "NatEnabled=false" "$WORK/out4l"; then fail "standup passed the captured NatEnabled=false on"; fi
# The same for a capture taken with the egress gateway stopped.
echo "GatewayEnabled=false" >> "$STATE6/params/00-network"
: > "$LOG"
"$ECS/standup.sh" --profile p6 --region ap-northeast-1 --stack t-ingress --yes --dry-run > "$WORK/out4l2" </dev/null
grep -q "GatewayEnabled=true" "$WORK/out4l2" || fail "standup did not force GatewayEnabled=true"
if grep -q "GatewayEnabled=false" "$WORK/out4l2"; then fail "standup passed the captured GatewayEnabled=false on"; fi
# And for a capture taken between the two halves of the gateway switch (#4399).
echo "GatewayRouteEnabled=false" >> "$STATE6/params/00-network"
: > "$LOG"
"$ECS/standup.sh" --profile p6 --region ap-northeast-1 --stack t-ingress --yes --dry-run > "$WORK/out4l3" </dev/null
grep -q "GatewayRouteEnabled=true" "$WORK/out4l3" || fail "standup did not force GatewayRouteEnabled=true"
if grep -q "GatewayRouteEnabled=false" "$WORK/out4l3"; then fail "standup passed the captured GatewayRouteEnabled=false on"; fi

echo "== case 4l-eip: a handed-back workspace egress address is checked before anything is built (#2728) =="
STATE7="$AF_DEPLOY_STATE_DIR/p7.ap-northeast-1.t-ingress"
mkdir -p "$STATE7/params"
cp -a "$STATE/params/." "$STATE7/params/"
cp "$STATE/env" "$STATE7/env"
printf 'EgressRoute=gateway\nGatewayEipAllocationId=eipalloc-GW\nGatewayEipAddress=203.0.113.7\n' >> "$STATE7/params/00-network"
: > "$LOG"
"$ECS/standup.sh" --profile p7 --region ap-northeast-1 --stack t-ingress --yes --dry-run > "$WORK/out4le" 2>&1 </dev/null \
  || { cat "$WORK/out4le"; fail "standup refused a free, matching workspace egress address"; }
has "ec2 describe-addresses --allocation-ids eipalloc-GW"
{ grep -q "GatewayEipAllocationId=eipalloc-GW" "$WORK/out4le" && grep -q "GatewayEipAddress=203.0.113.7" "$WORK/out4le"; } \
  || fail "standup did not hand the captured workspace egress address back to 00-network"
for knob in STUB_GW_EIP=gone STUB_GW_EIP=elsewhere; do
  : > "$LOG"
  if env "$knob" "$ECS/standup.sh" --profile p7 --region ap-northeast-1 --stack t-ingress --yes --dry-run > "$WORK/out4le2" 2>&1 </dev/null; then
    fail "standup passed preflight with $knob"
  fi
  hasnt "cloudformation deploy"
done
grep -q "associated with eni-other" "$WORK/out4le2" || fail "standup did not say where the address is held"
sed -i 's/^GatewayEipAddress=.*/GatewayEipAddress=198.51.100.9/' "$STATE7/params/00-network"
: > "$LOG"
if "$ECS/standup.sh" --profile p7 --region ap-northeast-1 --stack t-ingress --yes --dry-run > "$WORK/out4le3" 2>&1 </dev/null; then
  fail "standup passed preflight with an address that is not the allocation's"
fi
grep -q "GatewayEipAddress '198.51.100.9' is not the address of eipalloc-GW (203.0.113.7)" "$WORK/out4le3" \
  || fail "standup did not say the captured address does not match"
# Back on nat-gateway (or a capture from before EgressRoute) the stack does not use the address,
# which may have been released since: no lookup, and the rebuild goes on.
for route in EgressRoute=nat-gateway ""; do
  sed -i -e '/^EgressRoute=/d' -e 's/^GatewayEipAddress=.*/GatewayEipAddress=203.0.113.7/' "$STATE7/params/00-network"
  [ -z "$route" ] || echo "$route" >> "$STATE7/params/00-network"
  : > "$LOG"
  STUB_GW_EIP=gone "$ECS/standup.sh" --profile p7 --region ap-northeast-1 --stack t-ingress --yes --dry-run > "$WORK/out4le4" 2>&1 </dev/null \
    || { cat "$WORK/out4le4"; fail "standup refused a NAT-only rebuild over a released gateway address (${route:-no EgressRoute})"; }
  hasnt "describe-addresses"
done
# Without the parameter (every capture so far) nothing is looked up.
: > "$LOG"
"$ECS/standup.sh" --profile p6 --region ap-northeast-1 --stack t-ingress --yes --dry-run > /dev/null 2>&1 </dev/null
hasnt "describe-addresses"

echo "== case 4m: a tag that cannot be written is an error, not a quiet success =="
: > "$LOG"
if STUB_DB_ARN_FAIL=1 "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast > "$WORK/out4m" 2>&1 </dev/null; then
  fail "pause exited 0 although the af-paused tag could not be set"
fi
has "rds stop-db-instance --db-instance-identifier t-db"   # the bill comes first
has "$NAT_DEL"                                            # and the rest of the pause still ran
grep -q "was not set" "$WORK/out4m" || fail "the failure did not say the tag was not set"
grep -q "not be stopped again" "$WORK/out4m" || fail "the failure did not say what is now unprotected"
: > "$LOG"
if STUB_DB_ARN_FAIL=1 STUB_DB_STATUS=stopped "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4m2" 2>&1 </dev/null; then
  fail "--up exited 0 although the af-paused tag could not be removed"
fi
hasnt "rds start-db-instance"
hasnt "$CP_UP"
: > "$LOG"
if STUB_DB_ARN_FAIL=1 "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast --keep-db > "$WORK/out4m3" 2>&1 </dev/null; then
  fail "--keep-db exited 0 although the af-paused tag could not be removed"
fi
grep -q "was not removed" "$WORK/out4m3" || fail "the clear failure did not say the tag was not removed"
grep -q -- "pause.sh --keep-db again" "$WORK/out4m3" || fail "the clear failure did not keep --keep-db in the rerun hint"
echo "== case 4m4: --up fails loudly when the database is not available once the CP is up =="
: > "$LOG"
if STUB_DB_STATUS=backing-up "$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4m4" 2>&1 </dev/null; then
  fail "--up exited 0 with the database not available"
fi

echo "== case 4n: --keep-db takes an old af-paused marker off; --up reads the status only after the tag is gone =="
: > "$LOG"
"$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --fast --keep-db > "$WORK/out4n" </dev/null
has "rds remove-tags-from-resource"
hasnt "rds add-tags-to-resource"
hasnt "rds stop-db-instance"
: > "$LOG"
"$ECS/pause.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --up > "$WORK/out4n2" </dev/null
order "rds remove-tags-from-resource" "DBInstanceStatus"

echo "== case 5: nothing prints a secret-looking parameter =="
: > "$LOG"
"$ECS/standup.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --dry-run > "$WORK/out5" </dev/null
if grep -q "must-not-be-printed" "$WORK/out5"; then fail "a secret-looking parameter value was printed"; fi
grep -q "BitbucketOauthKey=\*\*\*" "$WORK/out5" || fail "the masked form is missing"

echo "== case 6: retain — deletion protection comes off, but what was retained stays =="
: > "$LOG"
"$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out6" </dev/null
# Deletion protection comes off before the stack delete (leave it on and delete-stack fails there)
order "rds modify-db-instance --db-instance-identifier t-db --no-deletion-protection" \
      "cloudformation delete-stack --stack-name t-data"
# Do not touch what retain kept
hasnt "rds delete-db-snapshot"
hasnt "efs delete-file-system"
hasnt "backup delete-recovery-point"
hasnt "backup delete-backup-vault"
grep -q "retain" "$WORK/out6" || fail "it did not say that retain kept things"
grep -q "vault t-data-efs-1a2b3c4d (1 recovery points) is kept" "$WORK/out6" || fail "it did not say that retain kept the EFS backup vault"

echo "== case 7: retain + --purge-retained — delete everything, and confirm it is gone =="
: > "$LOG"
"$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --purge-retained > "$WORK/out7" </dev/null
# Deletion happens only after every stack is gone (do it earlier and delete-stack recreates
# the final snapshot, or holds on to it)
order "cloudformation wait stack-delete-complete --stack-name t-network" "rds delete-db-snapshot"
order "cloudformation wait stack-delete-complete --stack-name t-network" "efs delete-file-system"
has "rds delete-db-snapshot --db-snapshot-identifier t-data-snapshot-db-xyz"
has "efs delete-file-system --file-system-id fs-1"
# The Control Plane's own file system (CpDataEfsId, #4089) follows Persistence the same way.
has "efs delete-file-system --file-system-id fs-cp"
# The sweep looks the real resources up again and counts them (nothing is left behind silently)
order "efs delete-file-system" "efs describe-file-systems --file-system-id fs-1"
order "efs delete-file-system --file-system-id fs-cp" "efs describe-file-systems --file-system-id fs-cp"
# The vault refuses deletion while it holds a recovery point, so the points go first, and
# the vault is found by its prefix even though 10-data is already gone.
order "cloudformation wait stack-delete-complete --stack-name t-network" "backup delete-recovery-point"
has "backup delete-recovery-point --backup-vault-name t-data-efs-1a2b3c4d --recovery-point-arn arn:aws:backup:ap-northeast-1:123456789012:recovery-point:rp-1"
order "backup delete-recovery-point" "backup delete-backup-vault --backup-vault-name t-data-efs-1a2b3c4d"
order_again "backup delete-backup-vault" "backup list-backup-vaults"
grep -q "efs backup vaults *0" "$WORK/out7" || fail "the sweep did not re-count the vaults"
# The prefix is the only thing that keeps another deployment's backups out of the purge.
hasnt "--backup-vault-name other-"

echo "== case 7b: retain from before the EFS backups — no vault, nothing to delete =="
: > "$LOG"
STUB_VAULT_ABSENT=1 \
  "$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --purge-retained > "$WORK/out7b" </dev/null
has "backup list-backup-vaults"
hasnt "backup delete-recovery-point"
hasnt "backup delete-backup-vault"

echo "== case 7c: --dry-run --purge-retained prints the backup deletions and makes none =="
: > "$LOG"
"$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --purge-retained --dry-run > "$WORK/out7c" </dev/null
hasnt "backup delete-"
grep -q "DRY: backup delete-recovery-point --backup-vault-name t-data-efs-1a2b3c4d" "$WORK/out7c" \
  || fail "dry-run did not print the recovery-point deletion"
grep -q "DRY: backup delete-backup-vault --backup-vault-name t-data-efs-1a2b3c4d" "$WORK/out7c" \
  || fail "dry-run did not print the vault deletion"

echo "== case 7d: a recovery point that will not go is reported, not waited on forever =="
: > "$LOG"
STUB_RP_STUCK=1 AF_VAULT_WAIT_TRIES=2 AF_VAULT_WAIT_SEC=0 \
  "$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --purge-retained > "$WORK/out7d" </dev/null
grep -q "1 recovery points still in t-data-efs-1a2b3c4d" "$WORK/out7d" || fail "a stuck recovery point went unreported"

echo "== case 7e: retain — file systems an earlier teardown kept are planned and counted, not deleted (#5877) =="
: > "$LOG"
STUB_EARLIER_EFS=1 \
  "$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out7e" </dev/null
hasnt "efs delete-file-system"
# The plan names every file system of this stack, the live stack's first and then the earlier cycles'
# (never the decoys: other stacks, no tags, a reused stack name with another logical ID, the text None).
grep -q "EFS fs-1 fs-cp fs-old1 fs-old2 are kept" "$WORK/out7e" || fail "the plan did not name exactly this stack's file systems"
# The sweep counted the earlier ones too, not the live stack's two alone, and not the decoys.
grep -q "efs (kept by retain) *4$" "$WORK/out7e" || fail "the sweep did not count exactly the four file systems kept by retain"
# Found by CloudFormation's own tags, never by a Name.
has "aws:cloudformation:stack-name"
has "aws:cloudformation:logical-id"
# A response may leave Tags out altogether; join() of that is a type error, so rows without Tags go first.
has "FileSystems[?Tags].["
! grep -F "efs describe-file-systems" "$LOG" | grep -qF "Name" || fail "an EFS lookup used a Name"

echo "== case 7f: retain + --purge-retained — the earlier file systems go too, the decoys never, the sweep says 0 only when they are gone (#5877) =="
: > "$LOG"
STUB_EARLIER_EFS=1 \
  "$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --purge-retained > "$WORK/out7f" </dev/null
for fs in fs-1 fs-cp fs-old1 fs-old2; do
  order "cloudformation wait stack-delete-complete --stack-name t-network" "efs delete-file-system --file-system-id $fs"
done
# Another stack's file system, an untagged one, a stack whose name only starts like ours, a reused
# stack name with another logical ID: all stay.
hasnt "--file-system-id fs-other"
grep -q "efs filesystems *0$" "$WORK/out7f" || fail "the sweep did not report 0 after every file system of this stack was deleted"
# With --dry-run nothing is deleted, so the sweep must still see all four rather than say 0.
: > "$LOG"
STUB_EARLIER_EFS=1 \
  "$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --purge-retained --dry-run > "$WORK/out7g" </dev/null
hasnt "efs delete-file-system"
grep -q "DRY: efs delete-file-system --file-system-id fs-old1" "$WORK/out7g" || fail "dry-run did not print the earlier file system's deletion"
grep -q "efs filesystems *4$" "$WORK/out7g" || fail "the dry-run sweep did not count the file systems still there"

echo "== case 7i: a rerun after the stack is gone (no EfsId, no CpDataEfsId) still finds them by tag (#5877) =="
: > "$LOG"
STUB_EARLIER_EFS=1 STUB_NO_EFS_ID=1 STUB_NO_CP_DATA=1 \
  "$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --purge-retained > "$WORK/out7i" </dev/null
for fs in fs-1 fs-cp fs-old1 fs-old2; do has "efs delete-file-system --file-system-id $fs"; done
hasnt "--file-system-id fs-other"

echo "== case 7j: a failed EFS listing is not an empty one (#5877) =="
: > "$LOG"
rc=0
STUB_EARLIER_EFS=1 STUB_EFS_LIST_FAIL=1 \
  "$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes --purge-retained > "$WORK/out7j" 2>&1 </dev/null || rc=$?
[ "$rc" != 0 ] || fail "--purge-retained went on without being able to list the file systems"
grep -q "refusing --purge-retained without the EFS list" "$WORK/out7j" || fail "the refusal did not say why"
hasnt "delete-stack"
hasnt "efs delete-file-system"
# Without the purge the run goes on, says the plan is incomplete, and the sweep, whose listing fails
# too while every known ID is "not found", shows the count as unknown rather than 0.
: > "$LOG"
STUB_EARLIER_EFS=1 STUB_EFS_LIST_FAIL=1 STUB_EFS_ID_MODE=gone \
  "$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out7k" 2>&1 </dev/null
grep -q "could not list the EFS file systems" "$WORK/out7k" || fail "the incomplete plan was not announced"
grep -q "efs (kept by retain) *unknown (0 confirmed" "$WORK/out7k" || fail "the sweep printed a number for a count it could not verify"

echo "== case 7l: a lookup by ID tells 'not found' from 'could not look', and ignores stderr (#5877) =="
: > "$LOG"
STUB_EFS_ID_MODE=mixed \
  "$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out7l" 2>&1 </dev/null
# fs-1 was refused, and its message even contains the word FileSystemNotFound (a role name): not
# confirmed, not gone, count unknown. fs-cp was really not found (gone).
grep -q "efs (kept by retain) *unknown (0 confirmed there, could not check: fs-1;" "$WORK/out7l" || fail "a refused lookup was taken for a deleted or a confirmed file system"
: > "$LOG"
STUB_EFS_ID_MODE=warn \
  "$ECS/teardown.sh" --profile p2 --region ap-northeast-1 --stack t-ingress --yes > "$WORK/out7m" 2>&1 </dev/null
# One real file system plus a CLI warning on stderr: one, not two, and nothing unknown.
grep -q "efs (kept by retain) *1$" "$WORK/out7m" || fail "a CLI warning on stderr was counted as a file system"

echo "== case 7n: the real EFS query on raw responses — Tags left out, empty, the text None (#5877) =="
# The stub returns rows already shaped by the query, so it cannot catch a type error in the query
# itself. Where the jmespath module exists, run the query teardown.sh sends on raw responses.
if python3 -c 'import jmespath' 2>/dev/null; then
  python3 - "$ECS/teardown.sh" <<'PY' || fail "the EFS query failed or selected the wrong rows on raw responses"
import re, sys, jmespath
m = re.search(r'--query "(FileSystems\[\?Tags\]\.\[[^"]*)"', open(sys.argv[1]).read())
assert m, "query not found"
tag = lambda k, v: {"Key": k, "Value": v}
resp = {"FileSystems": [
  {"FileSystemId": "fs-a", "Tags": [tag("aws:cloudformation:stack-name", "t-data"), tag("aws:cloudformation:logical-id", "FileSystem")]},
  {"FileSystemId": "fs-notags"},
  {"FileSystemId": "fs-empty", "Tags": []},
  {"FileSystemId": "fs-none", "Tags": [tag("aws:cloudformation:stack-name", "None"), tag("aws:cloudformation:logical-id", "FileSystem")]},
  {"FileSystemId": "fs-nameonly", "Tags": [tag("Name", "af-t-data-efs")]},
]}
rows = jmespath.search(m.group(1), resp)
assert rows == [["fs-a", "t-data", "FileSystem"], ["fs-none", "None", "FileSystem"], ["fs-nameonly", "", ""]], rows
PY
else
  echo "    (skipped: python3 has no jmespath module)"
fi

echo "== case 7h: persistence=delete — an earlier retain period's file systems are named and counted, never deleted (#5877) =="
: > "$LOG"
STUB_EARLIER_EFS=1 STUB_LIVE_EFS_GONE=1 \
  "$ECS/teardown.sh" --profile p --region ap-northeast-1 --stack t-ingress --yes --purge-retained > "$WORK/out7h" </dev/null
hasnt "efs delete-file-system"
grep -q "efs kept *: fs-old1 fs-old2 .*persistence=delete" "$WORK/out7h" || fail "the plan did not name the earlier file systems and how to delete them"
grep -q "efs filesystems *2$" "$WORK/out7h" || fail "the sweep did not count the earlier file systems"

echo "== case 8: a first build from deploy/aws/ecs/example/ (#5743) =="
# The examples are the only parameter set a first build has, so they are held to what the
# templates declare: a key CloudFormation does not know is refused by `deploy` after 00-20 are
# already built, and a parameter without a Default must be given. Both are read from the
# template's Parameters: section only (a resource of the same name elsewhere does not count).
tpl_params() { # tpl_params <template> <declared|required> — one name per line
  awk -v want="$2" '
    /^[A-Za-z]/ { inp = ($0 ~ /^Parameters:/); next }
    !inp { next }
    /^[[:space:]]*(#|$)/ { next }
    { match($0, /^ */); w = RLENGTH; key = substr($0, w + 1)
      if (key !~ /^[A-Za-z0-9_]+:/) next
      sub(/:.*$/, "", key)
      if (!ind) ind = w
      if (w == ind) { name = key; decl[name] = 1; req[name] = 1 }
      else if (key == "Default" && name != "") delete req[name] }
    END { if (want == "required") { for (k in req) print k } else { for (k in decl) print k } }' "$1"
}
ex_check() { # ex_check <dir> — every Key= is a declared parameter, and every required one is given
  local f slug key bad=0 keys
  for f in "$1"/params/* "$1"/optional/*; do
    [ -f "$f" ] || continue
    slug="$(basename "$f")"
    keys="$(grep -v '^[[:space:]]*#' "$f" | grep -v '^[[:space:]]*$' || true)"
    # Every line is Key=Value: a line without the = reaches `deploy` as a malformed override.
    if [ -n "$keys" ] && printf '%s\n' "$keys" | grep -vq '^[A-Za-z0-9_][A-Za-z0-9_]*='; then
      echo "    $slug has a line that is not Key=Value" >&2; bad=1
    fi
    keys="$(printf '%s\n' "$keys" | sed 's/=.*//')"
    while IFS= read -r key; do
      [ -n "$key" ] || continue
      tpl_params "$ECS/cfn/$slug.yaml" declared | grep -qx "$key" || { echo "    $slug declares no parameter $key" >&2; bad=1; }
    done <<<"$keys"
    while IFS= read -r key; do
      [ -n "$key" ] || continue
      printf '%s\n' "$keys" | grep -qx "$key" || { echo "    $slug has no required parameter $key" >&2; bad=1; }
    done < <(tpl_params "$ECS/cfn/$slug.yaml" required)
  done
  return $bad
}
ex_check "$ECS/example" || fail "an example file disagrees with its template's parameters"
# Positive controls: the check has to catch what it exists for. Cluster is a RESOURCE of
# 20-platform, not a parameter, so a whole-file grep would let it through.
mkdir -p "$WORK/bad/params"
echo "Cluster=foo" > "$WORK/bad/params/20-platform"
! ex_check "$WORK/bad" 2>/dev/null || fail "ex_check passed a key that is a resource and not a parameter (the check is blind)"
echo "Persistence=delete" > "$WORK/bad/params/30-ingress"
echo "LlmEnabled" > "$WORK/bad/params/60-engines"
bad_out="$(ex_check "$WORK/bad" 2>&1 || true)"   # not a pipe into grep -q: SIGPIPE + pipefail would fail it
case "$bad_out" in *"30-ingress has no required parameter Fqdn"*) ;; *) fail "ex_check missed a required parameter";; esac
case "$bad_out" in *"60-engines has a line that is not Key=Value"*) ;; *) fail "ex_check missed a line without =";; esac

# 8a: the files as the repository ships them are not buildable: every <fill-in> is named, and
# nothing is deployed (with --yes too).
: > "$LOG"
if "$ECS/standup.sh" --profile pn --region ap-northeast-1 --yes \
     --params-dir "$ECS/example" --image-tag 9.9.9-dev-test > "$WORK/out8a" 2>&1 </dev/null; then
  fail "standup built from the example as shipped, <fill-in> and all"
fi
for k in Fqdn HostedZoneId AllowedEmails SuperAdminEmails GoogleClientId; do
  grep -q "30-ingress: $k=<fill-in" "$WORK/out8a" || fail "the refusal did not name $k"
done
hasnt "cloudformation deploy"
# A comment line is never read, so a <fill-in> inside one (the Oidc* samples) does not stop the build.
! grep -q "30-ingress: # " "$WORK/out8a" || fail "a comment line was counted as an unfilled value"
# An unfilled env is named too (env is sourced as shell, so it has to be read first).
mkdir -p "$WORK/envfill/params"; cp "$ECS"/example/params/* "$WORK/envfill/params/"
echo 'AF_STACK_NETWORK=<fill-in: a name>' > "$WORK/envfill/env"
if "$ECS/standup.sh" --profile pn --region ap-northeast-1 --params-dir "$WORK/envfill" --image-tag 9.9.9-dev-test > "$WORK/out8a2" 2>&1 </dev/null; then
  fail "standup accepted an env with a <fill-in>"
fi
grep -q "env: AF_STACK_NETWORK=<fill-in" "$WORK/out8a2" || fail "an unfilled env was not named"
# --image-tag is required with --params-dir, whatever the shell holds.
if AF_IMAGE_TAG=0.0.0-from-the-shell "$ECS/standup.sh" --profile pn --region ap-northeast-1 --params-dir "$ECS/example" > "$WORK/out8a3" 2>&1 </dev/null; then
  fail "a --params-dir build ran on AF_IMAGE_TAG from the shell"
fi
grep -q "needs --image-tag" "$WORK/out8a3" || fail "the missing --image-tag was not named"

# 8b: filled in, it builds in order, with the names from the parameters, the tag from the command line.
cp -r "$ECS/example" "$WORK/first"
sed -i -e 's|^Fqdn=.*|Fqdn=af.example.test|' -e 's|^HostedZoneId=.*|HostedZoneId=ZTEST|' \
  -e 's|^AllowedEmails=.*|AllowedEmails=a@example.test|' -e 's|^SuperAdminEmails=.*|SuperAdminEmails=a@example.test|' \
  -e 's|^GoogleClientId=.*|GoogleClientId=gid|' "$WORK/first/params/30-ingress"
# An indented comment is a comment: neither a fill-in nor a parameter handed to CloudFormation.
printf '  # a note <fill-in: not a value>\n\n' >> "$WORK/first/params/10-data"
cp -r "$WORK/first" "$WORK/first.orig"
: > "$LOG"
AF_IMAGE_TAG=0.0.0-from-the-shell "$ECS/standup.sh" --profile pn --region ap-northeast-1 --yes \
  --params-dir "$WORK/first" --image-tag 9.9.9-dev-test > "$WORK/out8b" 2>&1 </dev/null \
  || { cat "$WORK/out8b"; fail "standup could not build from the filled-in example"; }
grep -q "standup plan: af.example.test" "$WORK/out8b" || fail "the plan did not name the Console from params/30-ingress (a first build has no env AF_FQDN)"
order "cloudformation deploy --stack-name af-ecs-network" "cloudformation deploy --stack-name af-ecs-data"
order "cloudformation deploy --stack-name af-ecs-data" "cloudformation deploy --stack-name af-ecs-platform"
order "cloudformation deploy --stack-name af-ecs-platform" "crane copy ghcr.io/k-k1/agent-fleet/control-plane:9.9.9-dev-test"
order "crane copy ghcr.io/k-k1/agent-fleet/workspace:9.9.9-dev-test-ecs" "cloudformation deploy --stack-name af-ecs-ingress"
grep -q "deploy --stack-name af-ecs-ingress .*Fqdn=af.example.test" "$LOG" || fail "30-ingress did not get the filled-in Fqdn"
grep -q "deploy --stack-name af-ecs-ingress .*ImageTag=9.9.9-dev-test" "$LOG" || fail "30-ingress did not get --image-tag"
hasnt "0.0.0-from-the-shell"
hasnt "a note"
hasnt "cloudformation deploy --stack-name af-ecs-ec2-pool"
hasnt "cloudformation deploy --stack-name af-ecs-tts"
hasnt "cloudformation deploy --stack-name af-ecs-engines"
# Nothing was written into the directory it read, and no captured state was made.
[ ! -e "$AF_DEPLOY_STATE_DIR/pn.ap-northeast-1" ] || fail "a --params-dir build wrote captured state"
diff -r "$WORK/first" "$WORK/first.orig" > /dev/null || fail "standup.sh edited the directory it read"

# 8b1: IAM names are account-wide. A role af-<stack>-<suffix> with no such stack in this region
# is another deployment's (the same stack names in another region): stop before 00 is built,
# and name the variables that rename the stacks.
: > "$LOG"
if STUB_IAM_ROLE=af-af-ecs-platform-ws-task STUB_PLATFORM_ABSENT=1 "$ECS/standup.sh" --profile pn --region ap-northeast-1 --yes \
    --params-dir "$WORK/first.orig" --image-tag 9.9.9-dev-test > "$WORK/out8b1" 2>&1 </dev/null; then
  fail "standup built beside an IAM role of the same name from another region"
fi
grep -q "IAM role af-af-ecs-platform-ws-task already exists" "$WORK/out8b1" || fail "the IAM collision was not named"
grep -q "AF_STACK_PLATFORM" "$WORK/out8b1" || fail "the IAM refusal did not say how to rename"
hasnt "cloudformation deploy"

# 8b1b: an IAM read that is refused stops the build: it is not "no such role".
: > "$LOG"
if STUB_IAM_DENIED=1 STUB_PLATFORM_ABSENT=1 "$ECS/standup.sh" --profile pn --region ap-northeast-1 --yes \
    --params-dir "$WORK/first.orig" --image-tag 9.9.9-dev-test > "$WORK/out8b1b" 2>&1 </dev/null; then
  fail "standup built although IAM could not be read"
fi
grep -q "cannot read IAM role af-af-ecs-platform-cp-task" "$WORK/out8b1b" || fail "the refused IAM read was not named"
hasnt "cloudformation deploy"
# 8b1c: ECR repository names are fixed, so a second deployment in one region stops before 00.
: > "$LOG"
if STUB_ECR_REPOS="unrelated af-workspace" STUB_PLATFORM_ABSENT=1 "$ECS/standup.sh" --profile pn --region ap-northeast-1 --yes \
    --params-dir "$WORK/first.orig" --image-tag 9.9.9-dev-test > "$WORK/out8b1c" 2>&1 </dev/null; then
  fail "standup built beside another deployment's ECR repositories"
fi
grep -q "ECR repository af-workspace already exists" "$WORK/out8b1c" || fail "the ECR collision was not named"
hasnt "cloudformation deploy"
# 8b1f: a role of the name exists and the platform stack of that name is built here: it is this
# deployment's only when that stack lists it, as a role. A stack of the same name that does not
# (another template, the role is another region's, or what it holds under the name is an
# instance profile) is no proof of ownership.
: > "$LOG"
if STUB_IAM_ROLE=af-af-ecs-platform-ws-task STUB_STACK_OWNS="AWS::IAM::Role=af-af-ecs-platform-exec AWS::IAM::InstanceProfile=af-af-ecs-platform-ws-task" "$ECS/standup.sh" --profile pn --region ap-northeast-1 \
    --params-dir "$WORK/first.orig" --image-tag 9.9.9-dev-test > "$WORK/out8b1f" 2>&1 </dev/null; then
  fail "standup passed a role its built stack does not own"
fi
grep -q "IAM role af-af-ecs-platform-ws-task already exists, but stack af-ecs-platform in ap-northeast-1 does not own it" "$WORK/out8b1f" \
  || { cat "$WORK/out8b1f"; fail "the foreign role was not named"; }
: > "$LOG"
STUB_IAM_ROLE=af-af-ecs-platform-ws-task STUB_STACK_OWNS="AWS::IAM::Role=af-af-ecs-platform-exec	AWS::IAM::Role=af-af-ecs-platform-ws-task" "$ECS/standup.sh" --profile pn --region ap-northeast-1 \
    --params-dir "$WORK/first.orig" --image-tag 9.9.9-dev-test > "$WORK/out8b1g" 2>&1 </dev/null || true
! grep -q "IAM role" "$WORK/out8b1g" || { cat "$WORK/out8b1g"; fail "a role its own stack lists was refused"; }
grep -q "list-stack-resources --stack-name af-ecs-platform" "$LOG" || fail "ownership was not read from the stack"
# 8b1h: a built platform that already serves another ingress stack is not built beside.
: > "$LOG"
if STUB_PLATFORM_IMPORTERS="other-ingress" "$ECS/standup.sh" --profile pn --region ap-northeast-1 \
    --params-dir "$WORK/first.orig" --image-tag 9.9.9-dev-test > "$WORK/out8b1h" 2>&1 </dev/null; then
  fail "standup planned a second ingress on a platform that serves one"
fi
grep -q "already serves the ingress stack other-ingress" "$WORK/out8b1h" || { cat "$WORK/out8b1h"; fail "the shared platform was not named"; }
# 8b1d: an ingress stack in REVIEW_IN_PROGRESS (its first change set never ran: the run was cut
# off) is not a live deployment, so the first build can start again.
: > "$LOG"
STUB_INGRESS_EXISTS=1 STUB_STACK_STATUS=af-ecs-ingress=REVIEW_IN_PROGRESS "$ECS/standup.sh" --profile pn --region ap-northeast-1 \
  --params-dir "$WORK/first.orig" --image-tag 9.9.9-dev-test > "$WORK/out8b1d" 2>&1 </dev/null \
  || { cat "$WORK/out8b1d"; fail "a REVIEW_IN_PROGRESS ingress stack was taken for a live deployment"; }
grep -q "standup plan: af.example.test" "$WORK/out8b1d" || fail "the plan of a resumed first build did not come from the parameters"
# 8b1e: a stack still deploying after the wait stops the run instead of deploying over it.
: > "$LOG"
if AF_CFN_WAIT_TRIES=2 AF_CFN_WAIT_SEC=0 STUB_STACK_STATUS=af-ecs-network=UPDATE_IN_PROGRESS "$ECS/standup.sh" --profile pn --region ap-northeast-1 --yes \
    --params-dir "$WORK/first.orig" --image-tag 9.9.9-dev-test > "$WORK/out8b1e" 2>&1 </dev/null; then
  fail "standup deployed over a stack still in progress"
fi
grep -q "af-ecs-network is still UPDATE_IN_PROGRESS" "$WORK/out8b1e" || { cat "$WORK/out8b1e"; fail "the stack still in progress was not named"; }
hasnt "cloudformation deploy --stack-name af-ecs-network"

# 8b2: a key given twice is refused although everything else is filled in: the preflight reads
# the first value, CloudFormation takes the last (WsRuntime=ecs then ecs-ec2 would pass the pool
# check as ecs and deploy ecs-ec2 with no launch template). The directory is named params on
# purpose: env must not be mistaken for a params file.
mkdir -p "$WORK/dup/params"; cp -r "$WORK/first.orig/." "$WORK/dup/params/"
printf 'WsRuntime=ecs\nWsRuntime=ecs-ec2\n' >> "$WORK/dup/params/params/30-ingress"
: > "$LOG"
if "$ECS/standup.sh" --profile pn --region ap-northeast-1 --yes --params-dir "$WORK/dup/params" --image-tag 9.9.9-dev-test > "$WORK/out8b2" 2>&1 </dev/null; then
  fail "standup accepted a key given twice"
fi
grep -q "30-ingress: WsRuntime is given more than once" "$WORK/out8b2" || fail "the repeated key was not named"
! grep -q "<fill-in" "$WORK/out8b2" || fail "the duplicate check ran on a file that was not filled in (it would pass without the check)"
hasnt "cloudformation deploy"
# env is shell and may assign twice: a directory called params does not make it a params file.
printf 'AF_STACK_DATA=af-ecs-data\nAF_STACK_DATA=af-ecs-data\n' >> "$WORK/dup/params/env"
rm "$WORK/dup/params/params/30-ingress"; cp "$WORK/first.orig/params/30-ingress" "$WORK/dup/params/params/30-ingress"
"$ECS/standup.sh" --profile pn --region ap-northeast-1 --params-dir "$WORK/dup/params" --image-tag 9.9.9-dev-test > "$WORK/out8b3" 2>&1 </dev/null \
  || { cat "$WORK/out8b3"; fail "an env assigning a name twice was refused as a params file"; }

# 8c: the pool is turned on by its file, and its launch template reaches 30-ingress. EC2 slots
# without the file would deploy a Control Plane that cannot start, so that is refused first.
echo "WsRuntime=ecs-ec2" >> "$WORK/first/params/30-ingress"
: > "$LOG"
if "$ECS/standup.sh" --profile pn --region ap-northeast-1 --yes --params-dir "$WORK/first" --image-tag 9.9.9-dev-test > "$WORK/out8c0" 2>&1 </dev/null; then
  fail "standup accepted WsRuntime=ecs-ec2 with no pool file"
fi
grep -q "WsRuntime=ecs-ec2 but there is no params/40-ec2-pool" "$WORK/out8c0" || fail "the missing pool file was not named"
hasnt "cloudformation deploy"
cp "$ECS/example/optional/40-ec2-pool" "$WORK/first/params/40-ec2-pool"
: > "$LOG"
"$ECS/standup.sh" --profile pn --region ap-northeast-1 --yes \
  --params-dir "$WORK/first" --image-tag 9.9.9-dev-test > "$WORK/out8c" 2>&1 </dev/null \
  || { cat "$WORK/out8c"; fail "standup could not build a first deployment with the pool file"; }
order "crane copy ghcr.io/k-k1/agent-fleet/workspace:9.9.9-dev-test-ecs" "cloudformation deploy --stack-name af-ecs-ec2-pool"
order "cloudformation deploy --stack-name af-ecs-ec2-pool" "cloudformation deploy --stack-name af-ecs-ingress"
grep -q "deploy --stack-name af-ecs-ingress .*WsRuntime=ecs-ec2" "$LOG" || fail "30-ingress did not get WsRuntime=ecs-ec2"
grep -q "deploy --stack-name af-ecs-ingress .*Ec2SlotLaunchTemplate=lt-NEW" "$LOG" || fail "30-ingress did not get the pool's launch template"
grep -q "deploy --stack-name af-ecs-ec2-pool .*DataStackName=af-ecs-data" "$LOG" || fail "the pool was not given the data stack"

# 8d: speech and the engines on a first build: their images, with the tags the templates ask
# for (not a copy of them kept in standup.sh), go in before their stacks.
cp "$ECS/example/optional/50-tts" "$WORK/first/params/50-tts"
cp "$ECS/example/optional/60-engines" "$WORK/first/params/60-engines"
: > "$LOG"
"$ECS/standup.sh" --profile pn --region ap-northeast-1 --yes \
  --params-dir "$WORK/first" --image-tag 9.9.9-dev-test > "$WORK/out8d" 2>&1 </dev/null \
  || { cat "$WORK/out8d"; fail "standup could not build a first deployment with speech and engines"; }
# The Default as a YAML scalar: quotes and a trailing comment are not part of the tag.
et_want="$(awk '/^  EngineToolsImageTag:$/ { f = 1; next } f && /^  [A-Za-z0-9]+:/ { exit } f && /^    Default:/ { sub(/^    Default: */, ""); sub(/[[:space:]]+#.*$/, ""); gsub(/["\047]/, ""); print; exit }' "$ECS/cfn/60-engines.yaml")"
[ -n "$et_want" ] || fail "could not read EngineToolsImageTag's Default from 60-engines.yaml"
order "crane copy ghcr.io/k-k1/agent-fleet/engine-tools:$et_want" "cloudformation deploy --stack-name af-ecs-engines"
order "crane copy docker.io/voicevox/voicevox_engine:" "cloudformation deploy --stack-name af-ecs-tts"
order "cloudformation deploy --stack-name af-ecs-tts" "cloudformation deploy --stack-name af-ecs-engines"
order "cloudformation deploy --stack-name af-ecs-engines" "cloudformation deploy --stack-name af-ecs-ingress"

# 8e: a stack renamed in env reaches the stacks that import it, with nothing repeated in params.
rm "$WORK/first/params/40-ec2-pool" "$WORK/first/params/50-tts" "$WORK/first/params/60-engines"
sed -i '/^WsRuntime=/d' "$WORK/first/params/30-ingress"
sed -i 's|^AF_STACK_NETWORK=.*|AF_STACK_NETWORK=renamed-network|' "$WORK/first/env"
: > "$LOG"
"$ECS/standup.sh" --profile pn --region ap-northeast-1 --yes \
  --params-dir "$WORK/first" --image-tag 9.9.9-dev-test > "$WORK/out8e" 2>&1 </dev/null \
  || { cat "$WORK/out8e"; fail "standup could not build with a renamed network stack"; }
has "cloudformation deploy --stack-name renamed-network"
for st in af-ecs-data af-ecs-platform af-ecs-ingress; do
  grep -q "deploy --stack-name $st .*NetworkStackName=renamed-network" "$LOG" || fail "$st was not told the network stack is renamed-network"
done

# 8f: the ingress stack env names must be the one --stack names (env is sourced after it).
echo 'AF_STACK_INGRESS=some-other-ingress' >> "$WORK/first/env"
: > "$LOG"
if "$ECS/standup.sh" --profile pn --region ap-northeast-1 --yes --params-dir "$WORK/first" --image-tag 9.9.9-dev-test > "$WORK/out8f" 2>&1 </dev/null; then
  fail "standup let env replace --stack"
fi
grep -q "names the ingress stack some-other-ingress but --stack is af-ecs-ingress" "$WORK/out8f" || fail "the --stack conflict was not named"
hasnt "cloudformation deploy"

# 8f2: an ingress stack that already exists is not a first build (t-ingress is live in this stub).
: > "$LOG"
if "$ECS/standup.sh" --profile pn --region ap-northeast-1 --stack t-ingress --yes --params-dir "$WORK/first.orig" --image-tag 9.9.9-dev-test > "$WORK/out8f2" 2>&1 </dev/null; then
  fail "standup applied --params-dir to a live ingress stack"
fi
grep -q "already exists" "$WORK/out8f2" || fail "the live ingress was not named"
hasnt "cloudformation deploy"

# 8g: a CAPTURE with a stale params/40-ec2-pool and an empty AF_STACK_POOL does not get a pool
# back (capture-env.sh leaves the old file behind after a re-capture without one).
STATE6="$AF_DEPLOY_STATE_DIR/p6.ap-northeast-1"
mkdir -p "$STATE6/params"; cp "$WORK/first.orig/params/"* "$STATE6/params/"
cp "$ECS/example/optional/40-ec2-pool" "$STATE6/params/40-ec2-pool"
printf 'AF_FQDN=af.example.test\nAF_STACK_POOL=\n' > "$STATE6/env"
: > "$LOG"
"$ECS/standup.sh" --profile p6 --region ap-northeast-1 --yes --image-tag 9.9.9-dev-test > "$WORK/out8g" 2>&1 </dev/null \
  || { cat "$WORK/out8g"; fail "standup could not rebuild from a capture with a stale pool file"; }
hasnt "cloudformation deploy --stack-name af-ecs-ec2-pool"

# 8h: no --params-dir and nothing captured still stops at once, and says where a first build starts.
: > "$LOG"
if "$ECS/standup.sh" --profile pnone --region ap-northeast-1 > "$WORK/out8h" 2>&1 </dev/null; then
  fail "standup ran with nothing captured and no --params-dir"
fi
grep -q "copy deploy/aws/ecs/example/" "$WORK/out8h" || fail "the refusal did not point at the example"

echo "OK: deployment lifecycle stub test passed"
