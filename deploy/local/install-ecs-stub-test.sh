#!/usr/bin/env bash
# Stub test for deploy/release/dist-repo/install-ecs.sh (the CloudShell entry point of an ECS
# build). A fake release (file://) carries the repository's real deploy/aws/ecs/example/ and
# recording stand-ins for standup.sh, update.sh and capture-env.sh; aws and crane are stubs on
# PATH. Nothing reaches AWS or the network.
#
#   deploy/local/install-ecs-stub-test.sh
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
INSTALL="$ROOT/deploy/release/dist-repo/install-ecs.sh"
W="$(mktemp -d)"; trap 'rm -rf "$W"' EXIT
LOG="$W/log"; export STUB_LOG="$LOG"
STATE="$W/aws-state"; mkdir -p "$STATE"; export STUB_STATE="$STATE"

fail() { echo "NG: $1"; echo "--- log ---"; cat "$LOG" 2>/dev/null || true; exit 1; }
has() { grep -qF -- "$1" "$LOG" || fail "expected in the log: $1"; }
hasnt() { ! grep -qF -- "$1" "$LOG" || fail "not expected in the log: $1"; }
VER=9.9.9

# ---- the fake release -------------------------------------------------------
mk_release() { # mk_release <dir> <version>
  local d="$1" v="$2" b="$1/stage/agent-fleet-$2/aws/ecs"
  mkdir -p "$b" "$d/v$v"
  cp -R "$ROOT/deploy/aws/ecs/example" "$b/example"
  for s in standup.sh update.sh capture-env.sh; do
    cat > "$b/$s" <<'EOF'
#!/usr/bin/env bash
# a recording stand-in; standup.sh's real one takes --params-dir
printf '%s VERSION=%s stdin=%s %s\n' "$(basename "$0")" "${VERSION:-}" "$([ -t 0 ] && echo tty || echo redirected)" "$*" >> "$STUB_LOG"
[ "${STUB_STANDUP_FAIL:-0}" != 1 ] || [ "$(basename "$0")" != standup.sh ] || exit 1
EOF
    chmod +x "$b/$s"
  done
  ( cd "$d/stage" && tar czf "$d/v$v/agent-fleet-$v.tar.gz" "agent-fleet-$v" )
  ( cd "$d/v$v" && sha256sum "agent-fleet-$v.tar.gz" > SHA256SUMS )
}
mk_release "$W/rel" "$VER"

# ---- stubs ------------------------------------------------------------------
mkdir -p "$W/bin"
cat > "$W/bin/aws" <<'EOF'
#!/usr/bin/env bash
# The ingress stack exists when $STUB_STATE/stack holds its ImageTag. SSM parameters are files.
echo "aws $*" >> "$STUB_LOG"
args="$*"
# STUB_EAT_STDIN=1: a command that reads its stdin, as the script's own source under curl | bash.
[ "${STUB_EAT_STDIN:-0}" != 1 ] || [[ "$args" == *put-parameter* ]] || cat > /dev/null
case "$args" in
  *"configure get"*) [ -z "${STUB_PROFILE_KEY:-}" ] || { [[ "$args" == *" $STUB_PROFILE_KEY "* ]] && echo set; }; exit 0 ;;
  *"configure set"*) exit 0 ;;
  *"sts get-caller-identity"*) printf '123456789012\tarn:aws:sts::123456789012:assumed-role/x/y\n' ;;
  *"cloudformation describe-stacks"*)
    [ -z "${STUB_CFN_ERROR:-}" ] || { echo "$STUB_CFN_ERROR" >&2; exit 255; }
    if [ ! -s "$STUB_STATE/stack" ]; then
      echo "An error occurred (ValidationError) when calling the DescribeStacks operation: Stack with id x does not exist" >&2; exit 255
    fi
    case "$args" in
      *StackStatus*) echo "${STUB_STATUS:-UPDATE_COMPLETE}" ;;
      *"'ImageTag'"*) cat "$STUB_STATE/stack" ;;
      *"'Fqdn'"*) echo af.example.test ;;
    esac ;;
  *"route53 list-hosted-zones"*)
    printf '/hostedzone/ZPRIV1\texample.test.\tTrue\n/hostedzone/ZOTHER1\tother.test.\tFalse\n/hostedzone/ZEXAMPLE1\texample.test.\tFalse\n' ;;
  *"ssm get-parameter --name "*)
    n="${args#*--name }"; n="${n%% *}"
    [ -e "$STUB_STATE/ssm${n//\//_}" ] || { echo "ParameterNotFound" >&2; exit 254; } ;;
  *"ssm put-parameter --cli-input-json file:///dev/stdin"*)
    j="$(cat)"; n="$(printf '%s' "$j" | sed -n 's/.*"Name":"\([^"]*\)".*/\1/p')"
    printf '%s' "$j" > "$STUB_STATE/ssm${n//\//_}" ;;
  *"ecr get-login-password"*) echo pw ;;
  *"ecr describe-images"*) exit 254 ;;
  *) echo "unexpected aws call: $args" >&2; exit 99 ;;
esac
EOF
cat > "$W/bin/crane" <<'EOF'
#!/usr/bin/env bash
[ "$1" != auth ] || cat >/dev/null
echo "crane $*" >> "$STUB_LOG"
EOF
chmod +x "$W/bin/aws" "$W/bin/crane"
export PATH="$W/bin:$PATH"

# Every run starts from a clean environment: only what a case names is set.
run() { # run <name> [VAR=value ...]: run the installer, output in $W/out.<name>
  local name="$1"; shift
  : > "$LOG"
  env -i HOME="$W/home" PATH="$PATH" STUB_LOG="$LOG" STUB_STATE="$STATE" \
    AF_VERSION="$VER" AF_DIST_URL_BASE="file://$W/rel" AF_TTY="$W/no-tty" \
    AWS_CONTAINER_CREDENTIALS_FULL_URI=http://127.0.0.1:1/creds AWS_REGION=ap-northeast-3 \
    "$@" bash "$INSTALL" > "$W/out.$name" 2>&1
}
# shellcheck disable=SC2054 # the commas are inside one value
ANSWERS=(AF_INSTALL_FQDN=af.example.test AF_INSTALL_ADMIN=a@example.test
         AF_INSTALL_ALLOWED=a@example.test,b@example.test,@corp.example.test
         AF_INSTALL_GOOGLE_CLIENT_ID=gid.apps AF_INSTALL_GOOGLE_CLIENT_SECRET='s3cr"et\x'
         AF_INSTALL_STACK_PREFIX=afb)
PDIR="$W/home/agent-fleet-ecs/ap-northeast-3-afb-ingress"
mkdir -p "$W/home"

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
  [ -e "$STATE/ssm_af-cp_$s" ] || fail "SSM /af-cp/$s was not written"
done
grep -qF '"Value":"s3cr\"et\\x"' "$STATE/ssm_af-cp_google-client-secret" || fail "the client secret was not JSON-escaped"
! grep -q 's3cr' "$LOG" || fail "the client secret reached a command line"
mk="$(sed -n 's/.*"Value":"\([0-9a-f]*\)".*/\1/p' "$STATE/ssm_af-cp_master-key")"
[ "${#mk}" = 64 ] || fail "master-key is not 32 random bytes in hex"
grep -q "$mk" "$W/out.plan" || fail "the generated master key was not shown once"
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
[ ! -e "$PDIR/README.md" ] || fail "README.md copied into the parameter directory"
# 2b, the mutation for the next case: the build continues from the directory, not the answers.
cp "$PDIR/params/30-ingress" "$W/30-ingress.saved"
mk_before="$(cat "$STATE/ssm_af-cp_master-key")"

echo "== 3: AF_INSTALL_YES=1 builds; the directory and the SSM values are kept =="
run build AF_INSTALL_YES=1 AF_INSTALL_STACK_PREFIX=afb || { cat "$W/out.build"; fail "the build run failed"; }
has "standup.sh VERSION= stdin=redirected --profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress --params-dir $PDIR --image-tag $VER --yes"
has "capture-env.sh VERSION= stdin=redirected --profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress"
hasnt "ssm put-parameter"
[ "$(cat "$STATE/ssm_af-cp_master-key")" = "$mk_before" ] || fail "master-key was overwritten"
grep -q "continuing the build" "$W/out.build" || fail "the re-run did not say it continues"
cmp -s "$PDIR/params/30-ingress" "$W/30-ingress.saved" || fail "the re-run rewrote the answers"

echo "== 4: a pool, and an OIDC provider =="
run pool AF_INSTALL_STACK_PREFIX=afp AF_INSTALL_FQDN=af2.other.test AF_INSTALL_ADMIN=a@example.test \
  AF_INSTALL_IDP=oidc AF_INSTALL_OIDC_ID=ENTRA AF_INSTALL_OIDC_ISSUER=https://login.example.test/t/v2.0 \
  AF_INSTALL_OIDC_CLIENT_ID=cid AF_INSTALL_OIDC_CLIENT_SECRET=osecret AF_INSTALL_POOL=1 AF_INSTALL_PERSISTENCE=delete \
  || { cat "$W/out.pool"; fail "the pool run failed"; }
P2="$W/home/agent-fleet-ecs/ap-northeast-3-afp-ingress"
[ -r "$P2/params/40-ec2-pool" ] || fail "no params/40-ec2-pool with AF_INSTALL_POOL=1"
grep -qx 'AF_STACK_POOL=afp-ec2-pool' "$P2/env" || fail "the pool stack was not named from the prefix"
grep -qx 'WsRuntime=ecs-ec2' "$P2/params/30-ingress" || fail "WsRuntime=ecs-ec2 missing with a pool"
grep -qx 'HostedZoneId=ZOTHER1' "$P2/params/30-ingress" || fail "the zone of other.test was not picked"
grep -qx 'OidcProviderId=ENTRA' "$P2/params/30-ingress" || fail "OidcProviderId"
! grep -q '^GoogleClientId=' "$P2/params/30-ingress" || fail "GoogleClientId left in an OIDC build"
grep -qx 'AllowedEmails=a@example.test' "$P2/params/30-ingress" || fail "ALLOWED did not default to ADMIN"
grep -qx 'Persistence=delete' "$P2/params/10-data" || fail "Persistence=delete"
[ -e "$STATE/ssm_af-cp_oidc-client-secret" ] || fail "the OIDC secret was not stored"
! grep -rn '^[^#]*<fill-in' "$P2" || fail "an OIDC directory still has a <fill-in>"

echo "== 5: the stack runs this version: report, build nothing =="
echo "$VER" > "$STATE/stack"
run same AF_INSTALL_STACK_PREFIX=afb || { cat "$W/out.same"; fail "the same-version run failed"; }
hasnt "standup.sh"; hasnt "update.sh"
has "capture-env.sh"
grep -q "already runs $VER" "$W/out.same" || fail "the same version was not reported"

echo "== 5b: read from stdin (curl | bash): a command that reads stdin cannot eat the script =="
run_piped() { : > "$LOG"; env -i HOME="$W/home" PATH="$PATH" STUB_LOG="$LOG" STUB_STATE="$STATE" \
  AF_VERSION="$VER" AF_DIST_URL_BASE="file://$W/rel" AF_TTY="$W/no-tty" STUB_EAT_STDIN=1 \
  AWS_CONTAINER_CREDENTIALS_FULL_URI=http://127.0.0.1:1/creds AWS_REGION=ap-northeast-3 \
  AF_INSTALL_STACK_PREFIX=afb bash < "$INSTALL" > "$W/out.piped" 2>&1; }
run_piped || { cat "$W/out.piped"; fail "the piped run failed"; }
grep -q "Redirect URI: https://af.example.test/oauth2/callback" "$W/out.piped" || { cat "$W/out.piped"; fail "the piped run stopped before its summary"; }

echo "== 6: an older version: crane copy, then update.sh (only with AF_INSTALL_YES=1) =="
echo 9.9.8 > "$STATE/stack"
rc=0; run upg-no AF_INSTALL_STACK_PREFIX=afb || rc=$?
[ "$rc" = 2 ] || fail "an upgrade without AF_INSTALL_YES and no terminal did not exit 2 ($rc)"
hasnt "update.sh"
run upg AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 || { cat "$W/out.upg"; fail "the upgrade failed"; }
has "crane copy ghcr.io/k-k1/agent-fleet/control-plane:$VER 123456789012.dkr.ecr.ap-northeast-3.amazonaws.com/af-control-plane:$VER"
has "crane copy ghcr.io/k-k1/agent-fleet/workspace:$VER 123456789012.dkr.ecr.ap-northeast-3.amazonaws.com/af-workspace:$VER"
has "update.sh VERSION=$VER stdin=redirected --profile agent-fleet-cloudshell --region ap-northeast-3 --stack afb-ingress"
hasnt "standup.sh"
grep -n "crane copy" "$LOG" | head -1 | cut -d: -f1 > "$W/l1"; grep -n "update.sh" "$LOG" | cut -d: -f1 > "$W/l2"
[ "$(cat "$W/l1")" -lt "$(cat "$W/l2")" ] || fail "update.sh ran before the images were in ECR"

echo "== 7: a newer version than the one asked for: refuse =="
echo 10.0.0 > "$STATE/stack"
rc=0; run newer AF_INSTALL_STACK_PREFIX=afb AF_INSTALL_YES=1 || rc=$?
[ "$rc" = 1 ] || fail "a downgrade was not refused ($rc)"
hasnt "update.sh"
rm -f "$STATE/stack"

echo "== 8: a stack in ROLLBACK_COMPLETE, and an unreadable stack, stop the run =="
echo "$VER" > "$STATE/stack"
rc=0; run rb AF_INSTALL_STACK_PREFIX=afb STUB_STATUS=ROLLBACK_COMPLETE || rc=$?
{ [ "$rc" = 1 ] && grep -q "delete-stack" "$W/out.rb"; } || fail "ROLLBACK_COMPLETE was not stopped with the way out"
rm -f "$STATE/stack"
rc=0; run denied AF_INSTALL_STACK_PREFIX=afb STUB_CFN_ERROR="AccessDenied: not authorized" || rc=$?
{ [ "$rc" = 1 ] && grep -q "cannot read stack afb-ingress" "$W/out.denied"; } || fail "an AccessDenied was taken for 'no stack'"
hasnt "standup.sh"

echo "== 9: the download is checked =="
cp "$W/rel/v$VER/SHA256SUMS" "$W/sums.saved"
echo "0000000000000000000000000000000000000000000000000000000000000000  agent-fleet-$VER.tar.gz" > "$W/rel/v$VER/SHA256SUMS"
rm -rf "$W/home/agent-fleet-ecs/agent-fleet-$VER"
rc=0; run sum AF_INSTALL_STACK_PREFIX=afb || rc=$?
{ [ "$rc" = 1 ] && grep -q "sha256 mismatch" "$W/out.sum"; } || fail "a bundle that does not match SHA256SUMS was used"
[ ! -e "$W/home/agent-fleet-ecs/agent-fleet-$VER" ] || fail "an unverified bundle was extracted"
cp "$W/sums.saved" "$W/rel/v$VER/SHA256SUMS"

echo "== 10: profile handling and answer checks =="
rc=0; run noprof AWS_CONTAINER_CREDENTIALS_FULL_URI= AF_INSTALL_STACK_PREFIX=afb || rc=$?
{ [ "$rc" = 2 ] && grep -q "set AF_PROFILE" "$W/out.noprof"; } || fail "outside CloudShell with no AF_PROFILE was not refused"
run prof AWS_CONTAINER_CREDENTIALS_FULL_URI= AF_PROFILE=mine AF_INSTALL_STACK_PREFIX=afb || { cat "$W/out.prof"; fail "AF_PROFILE run failed"; }
has "aws --profile mine --region ap-northeast-3 sts get-caller-identity"
hasnt "configure set"
rc=0; run clash STUB_PROFILE_KEY=role_arn AF_INSTALL_STACK_PREFIX=afb || rc=$?
{ [ "$rc" = 1 ] && grep -q "sets role_arn" "$W/out.clash"; } || fail "a user's own agent-fleet-cloudshell profile was overwritten"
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

echo "OK: install-ecs stub test passed"
