#!/usr/bin/env bash
# Stub end-to-end test for release-ecr.sh (docs/log/35 §35.7.3 gate g).
# Uses no real AWS/docker: PATH-prepended fake aws / fake docker pin down the call
# set and the assembled ECR URIs. Runs both in CI (release-gate.yml ecs-gate) and
# locally (no docker needed).
# Note: `get-login-password | docker login` runs both sides of the pipe concurrently,
# so log order is nondeterministic — order asserts are limited to meaningful
# dependencies (repo check -> push, load -> tag).
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
SCRIPT="$ROOT/deploy/aws/ecs/release-ecr.sh"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
STUB="$WORK/bin"; LOG="$WORK/calls.log"
mkdir -p "$STUB"

# fake aws: records each call and returns a canned response per subcommand.
# STUB_REPOS_MISSING=1 makes describe-repositories fail (for the negative path).
# STUB_ENGINES=1 gives the deployment an engines stack, which is what puts the third image —
# af-engine-tools — in the ledger. Without it the step must not happen at all (cases 1 and 2
# assert the exact call set, so they are that control).
cat > "$STUB/aws" <<'FAKE'
#!/usr/bin/env bash
echo "aws $*" >> "$STUB_LOG"
case "$*" in
  *"sts get-caller-identity"*) echo "123456789012" ;;
  *"describe-stacks"*EnginesSsmParam*)
    [ "${STUB_ENGINES:-0}" = 1 ] && echo "/af-ws/engines" || echo "" ;;
  *"list-exports"*EnginesSsmParam*) echo "t-engines-EnginesSsmParam" ;;
  *"describe-stacks"*EngineToolsImageTag*) echo "${STUB_ET_WANT-2026-09-11}" ;;
  *"ecr describe-images"*af-engine-tools*) [ "${STUB_ET_IN_ECR:-0}" = 1 ] || exit 254 ;;
  *"ecr describe-repositories"*)
    if [ "${STUB_REPOS_MISSING:-0}" = 1 ]; then
      echo "RepositoryNotFoundException" >&2; exit 254
    fi ;;
  *"ecr get-login-password"*) echo "stub-token" ;;
esac
FAKE
# fake docker: record only. login consumes stdin (--password-stdin).
cat > "$STUB/docker" <<'FAKE'
#!/usr/bin/env bash
echo "docker $*" >> "$STUB_LOG"
if [ "$1" = login ]; then cat >/dev/null; fi
if [[ "$*" == "image inspect "*-ecs ]] && [ "${STUB_NO_ECS_LOCAL:-0}" = 1 ]; then exit 1; fi
# Where the login / push would write its token: a private dir, never the real ~/.docker.
case "$1" in login|push) echo "${DOCKER_CONFIG:-$HOME/.docker}" >> "$STUB_LOG.dockercfg" ;; esac
FAKE
# fake crane: the engine tools image never passes through the local docker (it is baked to GHCR
# by engine-tools-image.yml), so it travels registry-to-registry. `manifest` is how "is it in
# GHCR" is asked, and it has to be able to say no.
cat > "$STUB/crane" <<'FAKE'
#!/usr/bin/env bash
echo "crane $*" >> "$STUB_LOG"
case "$1" in
  manifest)
    case "$2" in
      */workspace:*-ecs)
        case "${STUB_ECS_REGISTRY:-present}" in
          absent) echo 'MANIFEST_UNKNOWN' >&2; exit 1 ;;
          denied) echo 'DENIED' >&2; exit 1 ;;
        esac ;;
      *) [ "${STUB_ET_IN_GHCR:-1}" = 1 ] || exit 1 ;;
    esac
    echo '{"manifests":[]}' ;;
  auth)
    cat >/dev/null
    # Like the real one, the token goes to $DOCKER_CONFIG (default ~/.docker). Kept out of the
    # call log, whose exact content cases 1-4 assert.
    d="${DOCKER_CONFIG:-$HOME/.docker}"; mkdir -p "$d"
    if [ -f "$d/config.json" ] && grep -q sentinel-ghcr "$d/config.json"; then echo seen-sentinel >> "${STUB_LOGIN_LOG:-/dev/null}"; fi
    echo '{"auths":{"ecr":{}}}' > "$d/config.json"
    echo "dir=$d" >> "${STUB_LOGIN_LOG:-/dev/null}"
    echo "login-args=$*" >> "${STUB_LOGIN_LOG:-/dev/null}" ;;
esac
FAKE
chmod +x "$STUB/aws" "$STUB/docker" "$STUB/crane"
export PATH="$STUB:$PATH" STUB_LOG="$LOG"

fail() { echo "NG: $1"; echo "--- full log ---"; cat "$LOG"; exit 1; }
# Exact match on the call set, order-insensitive (absorbs the pipe-concurrency nondeterminism)
expect_set() { # expect_set <expected-file>
  diff <(LC_ALL=C sort "$1") <(LC_ALL=C sort "$LOG") || fail "call set mismatch"
}
lineno() { grep -nF -- "$1" "$LOG" | head -1 | cut -d: -f1; }
expect_order() { # expect_order <earlier> <later>
  local a b; a="$(lineno "$1")"; b="$(lineno "$2")"
  [ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ] || fail "order: '$1' must precede '$2'"
}

echo "== case 1: normal push (account via sts) =="
: > "$LOG"
VERSION=1.2.3 "$SCRIPT" --profile p1 --region ap-northeast-1 > "$WORK/out1.txt"
H="123456789012.dkr.ecr.ap-northeast-1.amazonaws.com"
cat > "$WORK/want1" <<EOF
aws --profile p1 --region ap-northeast-1 sts get-caller-identity --query Account --output text
aws --profile p1 --region ap-northeast-1 ecr describe-repositories --repository-names af-control-plane af-workspace
aws --profile p1 --region ap-northeast-1 ecr get-login-password
docker login --username AWS --password-stdin $H
docker image inspect agent-fleet/control-plane:1.2.3
docker tag agent-fleet/control-plane:1.2.3 $H/af-control-plane:1.2.3
docker push $H/af-control-plane:1.2.3
docker image inspect agent-fleet/workspace:1.2.3-ecs
docker tag agent-fleet/workspace:1.2.3-ecs $H/af-workspace:1.2.3
docker push $H/af-workspace:1.2.3
aws --profile p1 --region ap-northeast-1 cloudformation describe-stacks --stack-name af-ecs-ingress --query Stacks[0].Parameters[?ParameterKey=='EnginesSsmParam'].ParameterValue --output text
aws --profile p1 --region ap-northeast-1 cloudformation describe-stacks --stack-name af-ecs-platform --query Stacks[0].Outputs[?OutputKey=='CfnTemplatesBucket'].OutputValue --output text
EOF
expect_set "$WORK/want1"
expect_order "ecr describe-repositories" "docker tag agent-fleet/control-plane:1.2.3"
# The printed next step is copied as is: without the capability it stops at CreateChangeSet
# with InsufficientCapabilitiesException (30-ingress holds a named IAM policy, #1576).
grep -q -- "--template-file cfn/30-ingress.yaml --capabilities CAPABILITY_NAMED_IAM" "$WORK/out1.txt" \
  || { cat "$WORK/out1.txt"; fail "the printed ingress deploy lacks CAPABILITY_NAMED_IAM"; }
# The inspect is a pre-flight guard: a multi-arch build never loads locally, and without
# it `docker tag` fails with "No such image", which reads like a failed build.
expect_order "docker image inspect agent-fleet/control-plane:1.2.3" "docker tag agent-fleet/control-plane:1.2.3"
expect_order "docker login" "docker push $H/af-control-plane:1.2.3"
expect_order "docker tag agent-fleet/control-plane:1.2.3" "docker push $H/af-control-plane:1.2.3"
grep -q "ImageTag=1.2.3" "$WORK/out1.txt" || fail "next-step hint missing"
# docker login/push ran under one private DOCKER_CONFIG that is gone after exit (#5940)
[ "$(sort -u "$LOG.dockercfg" | wc -l)" = 1 ] || fail "login/push did not share one DOCKER_CONFIG"
cfg="$(head -1 "$LOG.dockercfg")"
[ "$cfg" != "$HOME/.docker" ] || fail "docker login used the real ~/.docker"
[ ! -e "$cfg" ] || fail "private DOCKER_CONFIG left behind: $cfg"
echo "ok"

echo "== case 1b: ECS variant is copied from the registry when absent locally =="
: > "$LOG"
VERSION=1.2.3 STUB_NO_ECS_LOCAL=1 "$SCRIPT" --profile p1 --region ap-northeast-1 > /dev/null
grep -Fxq "crane copy ghcr.io/k-k1/agent-fleet/workspace:1.2.3-ecs $H/af-workspace:1.2.3" "$LOG" \
  || fail "the ECS workspace variant was not copied"
: > "$LOG"
VERSION=1.2.3 STUB_NO_ECS_LOCAL=1 STUB_ECS_REGISTRY=absent "$SCRIPT" --profile p1 --region ap-northeast-1 > /dev/null
grep -Fxq "docker tag agent-fleet/workspace:1.2.3 $H/af-workspace:1.2.3" "$LOG" \
  || fail "the older local workspace image was not used"
: > "$LOG"
if VERSION=1.2.3 STUB_NO_ECS_LOCAL=1 STUB_ECS_REGISTRY=denied "$SCRIPT" --profile p1 --region ap-northeast-1 > /dev/null 2> "$WORK/denied"; then
  fail "registry error accepted as an older release"
fi
grep -Fxq DENIED "$WORK/denied" || fail "registry error was hidden"
if grep -Fq "docker tag agent-fleet/workspace:" "$LOG"; then fail "wrong workspace image pushed"; fi
echo "ok"

echo "== case 2: --account + --images-tar (air-gap B; no sts) =="
: > "$LOG"
touch "$WORK/images.tar.gz"
VERSION=2.0.0 STUB_NO_ECS_LOCAL=1 "$SCRIPT" --profile p2 --region us-east-1 --account 000011112222 \
  --images-tar "$WORK/images.tar.gz" > /dev/null
H2="000011112222.dkr.ecr.us-east-1.amazonaws.com"
cat > "$WORK/want2" <<EOF
aws --profile p2 --region us-east-1 ecr describe-repositories --repository-names af-control-plane af-workspace
aws --profile p2 --region us-east-1 ecr get-login-password
docker login --username AWS --password-stdin $H2
docker load -i $WORK/images.tar.gz
docker image inspect agent-fleet/control-plane:2.0.0
docker tag agent-fleet/control-plane:2.0.0 $H2/af-control-plane:2.0.0
docker push $H2/af-control-plane:2.0.0
docker image inspect agent-fleet/workspace:2.0.0-ecs
docker image inspect agent-fleet/workspace:2.0.0
docker tag agent-fleet/workspace:2.0.0 $H2/af-workspace:2.0.0
docker push $H2/af-workspace:2.0.0
aws --profile p2 --region us-east-1 cloudformation describe-stacks --stack-name af-ecs-ingress --query Stacks[0].Parameters[?ParameterKey=='EnginesSsmParam'].ParameterValue --output text
aws --profile p2 --region us-east-1 cloudformation describe-stacks --stack-name af-ecs-platform --query Stacks[0].Outputs[?OutputKey=='CfnTemplatesBucket'].OutputValue --output text
EOF
expect_set "$WORK/want2"
expect_order "docker load" "docker tag agent-fleet/control-plane:2.0.0"
echo "ok"

echo "== case 2b: an air-gap archive with both workspace variants selects the ECS image =="
: > "$LOG"
VERSION=2.0.0 "$SCRIPT" --profile p2 --region us-east-1 --account 000011112222 \
  --images-tar "$WORK/images.tar.gz" > /dev/null
expect_order "docker load" "docker tag agent-fleet/workspace:2.0.0-ecs $H2/af-workspace:2.0.0"
if grep -Eq '^crane |^docker tag agent-fleet/workspace:2\.0\.0 ' "$LOG"; then
  fail "the air-gap push used the registry or the Compose image"
fi
echo "ok"

echo "== case 3: repos missing -> fail with 20-platform guidance, no push =="
: > "$LOG"
rc=0
VERSION=1.2.3 STUB_REPOS_MISSING=1 "$SCRIPT" --profile p1 --region ap-northeast-1 \
  > /dev/null 2> "$WORK/err3.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1, got $rc"
grep -q "20-platform" "$WORK/err3.txt" || { cat "$WORK/err3.txt"; fail "guidance missing"; }
if grep -q "docker push" "$LOG"; then fail "pushed despite missing repos"; fi
echo "ok"

echo "== case 4: a deployment with engines also gets the engine tools image =="
#
# The third image in the ledger, and the only one that does not travel through the local docker:
# `af-engine-tools` is baked to GHCR by engine-tools-image.yml, never built here and never part
# of a distribution, so it is carried registry-to-registry. It is in THIS script because this is
# the step of a release that fills ECR — 60-engines names a tag that nothing else on the release
# route would put there, and a task definition pointing at an image nobody copied does not fail
# until the engine tries to start.
: > "$LOG"
VERSION=1.2.3 STUB_ENGINES=1 "$SCRIPT" --profile p1 --region ap-northeast-1 --stack t-ingress \
  > "$WORK/out4.txt"
cat > "$WORK/want4" <<EOF
aws --profile p1 --region ap-northeast-1 sts get-caller-identity --query Account --output text
aws --profile p1 --region ap-northeast-1 ecr describe-repositories --repository-names af-control-plane af-workspace
aws --profile p1 --region ap-northeast-1 ecr get-login-password
docker login --username AWS --password-stdin $H
docker image inspect agent-fleet/control-plane:1.2.3
docker tag agent-fleet/control-plane:1.2.3 $H/af-control-plane:1.2.3
docker push $H/af-control-plane:1.2.3
docker image inspect agent-fleet/workspace:1.2.3-ecs
docker tag agent-fleet/workspace:1.2.3-ecs $H/af-workspace:1.2.3
docker push $H/af-workspace:1.2.3
aws --profile p1 --region ap-northeast-1 cloudformation describe-stacks --stack-name t-ingress --query Stacks[0].Parameters[?ParameterKey=='EnginesSsmParam'].ParameterValue --output text
aws --profile p1 --region ap-northeast-1 cloudformation list-exports --query Exports[?Value=='/af-ws/engines'&&ends_with(Name,'-EnginesSsmParam')].Name --output text
aws --profile p1 --region ap-northeast-1 cloudformation describe-stacks --stack-name t-engines --query Stacks[0].Parameters[?ParameterKey=='EngineToolsImageTag'].ParameterValue --output text
aws --profile p1 --region ap-northeast-1 ecr describe-repositories --repository-names af-engine-tools
aws --profile p1 --region ap-northeast-1 ecr describe-images --repository-name af-engine-tools --image-ids imageTag=2026-09-11
crane manifest ghcr.io/k-k1/agent-fleet/engine-tools:2026-09-11
aws --profile p1 --region ap-northeast-1 ecr get-login-password
crane auth login $H -u AWS --password-stdin
crane copy ghcr.io/k-k1/agent-fleet/engine-tools:2026-09-11 $H/af-engine-tools:2026-09-11
aws --profile p1 --region ap-northeast-1 cloudformation describe-stacks --stack-name af-ecs-platform --query Stacks[0].Outputs[?OutputKey=='CfnTemplatesBucket'].OutputValue --output text
EOF
expect_set "$WORK/want4"
# The repository is 20-platform's, and it is checked before anything is copied into it — the
# same rule the two release images follow (never create one out of band).
expect_order "ecr describe-repositories --repository-names af-engine-tools" \
             "crane copy ghcr.io/k-k1/agent-fleet/engine-tools:2026-09-11"
# And ECR is asked first: a tag that is already there is not pulled again on every release.
expect_order "ecr describe-images --repository-name af-engine-tools" \
             "crane manifest ghcr.io/k-k1/agent-fleet/engine-tools:2026-09-11"
echo "ok"

echo "== case 5: the tag is in neither ECR nor GHCR -> stop, and say which workflow makes it =="
# Nothing on the release route may bake an image, so this is the one thing this step cannot fix
# by itself. It has to say so in a line, rather than copy nothing and report success.
: > "$LOG"
rc=0
VERSION=1.2.3 STUB_ENGINES=1 STUB_ET_IN_GHCR=0 "$SCRIPT" --profile p1 --region ap-northeast-1 \
  --stack t-ingress > /dev/null 2> "$WORK/err5.txt" || rc=$?
[ "$rc" = 1 ] || fail "expected exit 1, got $rc"
grep -q "engine-tools-image.yml" "$WORK/err5.txt" || { cat "$WORK/err5.txt"; fail "guidance missing"; }
if grep -q "crane copy" "$LOG"; then fail "copied something that is in neither registry"; fi
echo "ok"

echo "== case 6: a tag already in ECR is not copied again =="
: > "$LOG"
VERSION=1.2.3 STUB_ENGINES=1 STUB_ET_IN_ECR=1 "$SCRIPT" --profile p1 --region ap-northeast-1 \
  --stack t-ingress > "$WORK/out6.txt"
if grep -q "crane copy" "$LOG"; then fail "re-copied an image that is already in ECR"; fi
if grep -q "crane manifest" "$LOG"; then fail "asked GHCR about an image that is already in ECR"; fi
grep -q "already in ECR" "$WORK/out6.txt" || fail "it did not say why it copied nothing"
echo "ok"

echo "== case 7: the ECR login lives in a private DOCKER_CONFIG that is gone after the run =="
# The user's ~/.docker/config.json must neither gain the ECR token nor be lost to the copy: a
# GHCR login of theirs has to reach the private directory.
HOME7="$WORK/home7"; mkdir -p "$HOME7/.docker"
echo '{"auths":{"ghcr.io":{"auth":"sentinel-ghcr"}}}' > "$HOME7/.docker/config.json"
cp "$HOME7/.docker/config.json" "$WORK/home7.before"
LL7="$WORK/login7.log"; : > "$LL7"
HOME="$HOME7" STUB_LOGIN_LOG="$LL7" VERSION=1.2.3 STUB_ENGINES=1 "$SCRIPT" --profile p1 \
  --region ap-northeast-1 --stack t-ingress > "$WORK/out7.txt"
cmp -s "$HOME7/.docker/config.json" "$WORK/home7.before" || fail "the user's ~/.docker/config.json was changed"
d7="$(sed -n 's/^dir=//p' "$LL7" | head -1)"
[ -n "$d7" ] || fail "crane never logged in"
[ "$d7" != "$HOME7/.docker" ] && [ ! -e "$d7" ] || fail "the private login directory $d7 was not removed"
grep -q seen-sentinel "$LL7" || fail "the user's config.json was not copied into the private directory"
echo "ok"

echo "== case 8: an EXIT trap the caller already owns still runs, and the directory is removed too =="
LL8="$WORK/login8.log"; : > "$LL8"
HOME="$HOME7" STUB_LOGIN_LOG="$LL8" bash -c '
  trap "echo caller-trap-ran >> \"$STUB_LOGIN_LOG\"" EXIT
  AWS=(aws); AF_DRY=0
  . "$1/deploy/aws/ecs/env.sh"
  af_ecr_login host.example
  af_ecr_login host.example   # a second call reuses the directory
' _ "$ROOT" > "$WORK/out8.txt" 2>&1 || { cat "$WORK/out8.txt"; fail "the sourced login failed"; }
grep -q caller-trap-ran "$LL8" || fail "the caller's EXIT trap was replaced"
[ "$(grep -c '^dir=' "$LL8")" = 2 ] || fail "expected two logins"
[ "$(grep -c 'login-args=auth login host.example -u AWS' "$LL8")" = 2 ] || fail "a login went to the wrong host (positional parameters clobbered)"
[ "$(sort -u <(sed -n 's/^dir=//p' "$LL8") | wc -l)" = 1 ] || fail "the second login made a new directory"
d8="$(sed -n 's/^dir=//p' "$LL8" | head -1)"
[ ! -e "$d8" ] || fail "the private login directory was left behind under a caller's EXIT trap"
echo "ok"

echo "== case 9: the private copy keeps GHCR auth and contexts, takes ECR off any shared store, and fails loudly =="
SRC9="$WORK/src9"; mkdir -p "$SRC9/contexts/meta"
echo '{"auths":{"ghcr.io":{"auth":"sentinel-ghcr"}},"credsStore":"shared","currentContext":"c1"}' > "$SRC9/config.json"
out9="$(DOCKER_CONFIG="$SRC9" bash -c '
  set -euo pipefail
  . "$1/deploy/aws/ecs/env.sh"
  af_docker_config_private host.example
  jq -r ".auths[\"ghcr.io\"].auth, .credHelpers[\"host.example\"], .credsStore, .currentContext" "$DOCKER_CONFIG/config.json"
  [ -d "$DOCKER_CONFIG/contexts/meta" ] && echo ctx-ok
' _ "$ROOT")" || fail "case 9: private copy failed"
[ "$out9" = "$(printf 'sentinel-ghcr\n\nshared\nc1\nctx-ok')" ] || fail "case 9: unexpected copy: $out9"
# null credHelpers and a relative DOCKER_CONFIG (the contexts link must not dangle)
echo '{"auths":{"ghcr.io":{"auth":"sentinel-ghcr"}},"credHelpers":null}' > "$SRC9/config.json"
out9b="$(cd "$WORK" && CDPATH=. DOCKER_CONFIG=src9 bash -c '
  set -euo pipefail
  . "$1/deploy/aws/ecs/env.sh"
  af_docker_config_private host.example
  jq -r ".credHelpers[\"host.example\"] // \"unset\"" "$DOCKER_CONFIG/config.json"
  [ -d "$DOCKER_CONFIG/contexts/meta" ] && echo ctx-ok
' _ "$ROOT")" || fail "case 9: null credHelpers / relative config failed"
[ "$out9b" = "$(printf '\nctx-ok')" ] || fail "case 9: unexpected: $out9b"
echo '{bad json' > "$SRC9/config.json"
if DOCKER_CONFIG="$SRC9" bash -c '. "$1/deploy/aws/ecs/env.sh"; af_docker_config_private host.example || exit 7' _ "$ROOT" >/dev/null 2>&1; then
  fail "case 9: a failed copy must not go on to log in"
fi
echo "ok"

echo "== release-ecr stub test OK =="
