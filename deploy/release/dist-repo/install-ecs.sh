#!/usr/bin/env bash
# Agent Fleet — build an ECS / ecs-ec2 deployment, or upgrade it, from AWS CloudShell.
#
#   curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash
#
# It downloads the latest (or AF_VERSION-pinned) release bundle and verifies it against the
# release's SHA256SUMS, fetches crane (pinned, sha256-checked) when it is not on PATH, asks a
# handful of questions, puts the Control Plane's secrets in SSM, and runs the bundle's
# deploy/aws/ecs/standup.sh with the answers written as a first-build parameter directory
# (deploy/aws/ecs/example/). The order of the stacks and every check live in standup.sh; this
# script only collects answers and fetches files, so there is one implementation of the build.
#
# Re-running is the way to continue and the way to upgrade:
#   - CloudShell ends idle sessions, but the stacks keep deploying on AWS. A re-run waits for a
#     stack that is still in progress and carries on from the parameter directory it wrote.
#   - With the ingress stack already up, a re-run with a newer AF_VERSION hands over to
#     update.sh. The same version prints the summary again, or, when that upgrade stopped part
#     way (update.sh exits non-zero after moving the ingress stack), runs update.sh again.
#   - master-key and cookie-secret are generated only when SSM does not have them. An existing
#     value is never overwritten: a new master-key would make every stored secret unreadable.
#
# Answers come from the terminal (/dev/tty, so `curl | bash` can ask), from the AF_INSTALL_*
# variables below, or from a file of AF_INSTALL_*=value lines (AF_INSTALL_ANSWERS). As soon as
# one answer is given that way the run never prompts: a missing answer is an error (exit 2).
#
# env, fetch:
#   AF_VERSION         version to install (default: the latest release)
#   AF_DIST_REPO       distribution repo (default k-k1/agent-fleet-dist)
#   AF_DIST_URL_BASE   download URL base (testing and mirrors; requires AF_VERSION)
#   AF_ECS_SOURCE      a deploy/aws directory to use instead of the release bundle (trying an
#                      unreleased change; requires AF_VERSION for the image tag)
#   AF_INSTALL_HOME    where the bundle, crane and the parameter directory are kept
#                      (default ~/agent-fleet-ecs; CloudShell keeps the home directory)
#   AF_PROFILE         AWS CLI profile (default AWS_PROFILE). In CloudShell leave both unset:
#                      the console session's credentials are used through a profile named
#                      agent-fleet-cloudshell that this script writes (region only, no keys)
# env, answers:
#   AF_INSTALL_ANSWERS       file of AF_INSTALL_*=value lines (read, never sourced; a variable
#                            already set wins over the file)
#   AF_INSTALL_REGION        region to build in (default: AWS_REGION, which CloudShell sets, or
#                            the profile's region)
#   AF_INSTALL_STACK_PREFIX  the stacks are <prefix>-network, -data, -platform, -ec2-pool and
#                            -ingress (default af-ecs). IAM role names carry the stack name and
#                            no region, so a second deployment in the same account needs a
#                            prefix of its own, and another region: the ECR repositories have
#                            fixed names, one deployment per region
#   AF_INSTALL_PARAMS_DIR    a filled-in copy of deploy/aws/ecs/example/; replaces the answers
#                            below except the client secret
#   AF_INSTALL_FQDN          the Console's DNS name
#   AF_INSTALL_ZONE          its Route 53 hosted zone ID (default: the public zone in this
#                            account whose name is the longest suffix of the FQDN)
#   AF_INSTALL_ADMIN         first deployment administrator(s), comma-separated addresses
#   AF_INSTALL_ALLOWED       who may sign in: addresses and/or domains (example.com or
#                            @example.com); default: the administrator addresses
#   AF_INSTALL_IDP           google | oidc
#   AF_INSTALL_GOOGLE_CLIENT_ID, AF_INSTALL_GOOGLE_CLIENT_SECRET
#   AF_INSTALL_OIDC_ID       oidc: provider id, upper case (ENTRA, OKTA, ...)
#   AF_INSTALL_OIDC_ISSUER, AF_INSTALL_OIDC_CLIENT_ID, AF_INSTALL_OIDC_CLIENT_SECRET
#   AF_INSTALL_OIDC_TRUST    oidc: issuer (default) | email_verified
#   AF_INSTALL_PERSISTENCE   retain (default: the data outlives the stacks) | delete
#   AF_INSTALL_POOL          1: run workspaces on the EC2 slot pool (ecs-ec2); default 0
#   AF_INSTALL_YES           1: build or upgrade without the last confirmation
#   AF_INSTALL_REPLACE_SECRET  1: with fresh answers, replace an IdP client secret SSM already
#                            holds (by default it is kept, and a different given value stops)
#   AF_TTY                   read prompts from this path (testing)
# The valid_* checks are called by name, through need/check_one/ask.
# shellcheck disable=SC2329
# A trace (bash -x, or SHELLOPTS=xtrace inherited) would print the client secret and the master
# key; this script never runs traced.
{ set +x; } 2>/dev/null
set -euo pipefail
# A die inside $(...) has to stop the run too: stack_status is read that way, and an AccessDenied
# taken for "no stack" would start a first build beside a live deployment.
shopt -s inherit_errexit
# `curl | bash` reads this script from stdin while it runs, so a command that reads stdin would
# eat the rest of it. The braces make bash read the whole script before running any of it, and
# the deploy scripts get /dev/null on stdin.
{
export AWS_PAGER=""

REPO="${AF_DIST_REPO:-k-k1/agent-fleet-dist}"
DEFAULT_BASE="https://github.com/$REPO/releases/download"
BASE="${AF_DIST_URL_BASE:-$DEFAULT_BASE}"
VER="${AF_VERSION:-}"
HOME_DIR="${AF_INSTALL_HOME:-$HOME/agent-fleet-ecs}"
TTY="${AF_TTY:-/dev/tty}"
CLOUDSHELL_PROFILE=agent-fleet-cloudshell

# crane carries the images GHCR -> ECR with the multi-architecture index intact. Pinned with
# the digests of the release's checksums.txt, so a changed download is refused.
CRANE_VERSION=v0.22.1
crane_sha256() {
  case "$1" in
    x86_64) echo 0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda0 ;;
    arm64)  echo 898c0cff975f898a33e8c4580bdafb0e7c02c7faa33374e946762f97c4ab7110 ;;
  esac
}

INSTALL_KEYS="REGION STACK_PREFIX PARAMS_DIR FQDN ZONE ADMIN ALLOWED IDP GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET OIDC_ID OIDC_ISSUER OIDC_CLIENT_ID OIDC_CLIENT_SECRET OIDC_TRUST PERSISTENCE POOL YES REPLACE_SECRET"
VMSG=""
INTERACTIVE=0

# Every temporary directory is removed on any exit, a Ctrl-C or a closed session included: one of
# them holds a secret on its way to SSM.
CLEANUP=()
cleanup() { [ "${#CLEANUP[@]}" = 0 ] || rm -rf "${CLEANUP[@]}"; }
trap cleanup EXIT
trap 'exit 129' HUP; trap 'exit 130' INT; trap 'exit 143' TERM
die() { echo "ERROR: $*" >&2; exit 1; }
die_usage() { echo "ERROR: $*" >&2; exit 2; }
say() { printf '%s\n' "$*" >&2; }
have_tty() { ( : < "$TTY" ) 2>/dev/null; }
ans() { local v="AF_INSTALL_$1"; printf '%s' "${!v:-}"; }
set_ans() { printf -v "AF_INSTALL_$1" '%s' "$2"; }
# ver_gt <a> <b>: a is a later release than b. sort -V alone puts 1.2.3-rc.1 after 1.2.3; a
# pre-release comes before its release.
ver_gt() {
  local a="$1" b="$2" ab="${1%%-*}" bb="${2%%-*}"
  [ "$a" != "$b" ] || return 1
  if [ "$ab" != "$bb" ]; then [ "$(printf '%s\n%s\n' "$ab" "$bb" | sort -V | tail -1)" = "$ab" ]; return; fi
  [ "$a" = "$ab" ] && return 0     # a is the release, b a pre-release of it
  [ "$b" = "$bb" ] && return 1     # b is the release
  [ "$(printf '%s\n%s\n' "$a" "$b" | sort -V | tail -1)" = "$a" ]
}

fetch() { # fetch <url> <out>
  if command -v curl >/dev/null 2>&1; then curl -fsSL -o "$2" "$1"
  elif command -v wget >/dev/null 2>&1; then wget -qO "$2" "$1"
  else die "neither curl nor wget is available"; fi
}

# The answers file is parsed line by line, never sourced: it may hold a client secret.
load_answers_file() {
  local f="$1" line k v
  [ -r "$f" ] || die_usage "AF_INSTALL_ANSWERS: cannot read $f"
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"
    case "$line" in AF_INSTALL_[A-Z_]*=*) k="${line%%=*}"; v="${line#*=}" ;; *) continue ;; esac
    case "$v" in \"*\") v="${v#\"}"; v="${v%\"}" ;; \'*\') v="${v#\'}"; v="${v%\'}" ;; esac
    case " $INSTALL_KEYS " in *" ${k#AF_INSTALL_} "*) ;; *) die_usage "$f: unknown answer $k" ;; esac
    [ -n "${!k+x}" ] || set_ans "${k#AF_INSTALL_}" "$v"
  done < "$f"
}
any_answer_given() {
  local k
  for k in $INSTALL_KEYS; do [ -z "$(ans "$k")" ] || return 0; done
  return 1
}

# Values go into a Key=Value parameter file and onto the aws command line, so anything that
# would need quoting is refused rather than guessed at.
safe_value() {
  case "$1" in
    "") VMSG="must not be empty"; return 1 ;;
    *[[:space:]]*|*\$*|*\"*|*\'*|*\\*|*\`*|*,*) VMSG="must not contain spaces, commas, quotes, \$ or backslashes"; return 1 ;;
  esac
}
valid_secret() { case "$1" in "") VMSG="must not be empty"; return 1 ;; *[[:cntrl:]]*) VMSG="must not contain control characters"; return 1 ;; esac; }
valid_region() { [[ "$1" =~ ^[a-z]{2}(-[a-z]+)+-[0-9]+$ ]] || { VMSG="is not a region name (ap-northeast-1, us-east-1, ...)"; return 1; }; }
# At most 20 characters: <prefix>-data has to stay within 37 under Persistence=retain (its
# backup vault's name), and af-<prefix>-ec2-pool-slot within IAM's 64.
valid_prefix() { [[ "$1" =~ ^[a-z][a-z0-9-]{0,19}$ ]] && [[ "$1" != *- ]] || { VMSG="lower case letters, digits and -, at most 20, starting with a letter"; return 1; }; }
valid_fqdn() {
  [[ "$1" =~ ^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$ ]] || { VMSG="must be a DNS name in lower case, like af.example.com"; return 1; }
}
valid_zone() { [[ "$1" =~ ^Z[A-Z0-9]{5,32}$ ]] || { VMSG="must be a hosted zone ID (Z followed by letters and digits)"; return 1; }; }
valid_email() { [[ "$1" =~ ^[^@[:space:],]+@[^@[:space:],]+\.[^@[:space:],]+$ ]] || { VMSG="'$1' is not an address"; return 1; }; }
valid_emails() {
  local e IFS=,
  [ -n "$1" ] || { VMSG="must not be empty"; return 1; }
  for e in $1; do valid_email "$e" || return 1; done
}
valid_allowed() {
  local e IFS=,
  [ -n "$1" ] || { VMSG="must not be empty"; return 1; }
  for e in $1; do
    case "$e" in
      *@*@*) VMSG="'$e' is not an address or a domain"; return 1 ;;
      @*) valid_fqdn "${e#@}" || { VMSG="'$e' is not a domain"; return 1; } ;;
      *@*) valid_email "$e" || return 1 ;;
      *) valid_fqdn "$e" || { VMSG="'$e' is not a domain"; return 1; } ;;
    esac
  done
}
valid_idp() { case "$1" in google|oidc) ;; *) VMSG="choose google or oidc"; return 1 ;; esac; }
valid_oidc_id() { [[ "$1" =~ ^[A-Z][A-Z0-9_]*$ ]] || { VMSG="upper case letters, digits and _ (ENTRA, OKTA)"; return 1; }; }
valid_issuer() { safe_value "$1" || return 1; case "$1" in https://*) ;; *) VMSG="must start with https://"; return 1 ;; esac; }
valid_trust() { case "$1" in issuer|email_verified) ;; *) VMSG="choose issuer or email_verified"; return 1 ;; esac; }
valid_persistence() { case "$1" in retain|delete) ;; *) VMSG="choose retain or delete"; return 1 ;; esac; }
valid_flag() { case "$1" in 0|1) ;; *) VMSG="must be 0 or 1"; return 1 ;; esac; }
valid_dir() { [ -d "$1" ] && [ -r "$1/params/30-ingress" ] || { VMSG="'$1' is not a directory laid out like deploy/aws/ecs/example/ (no params/30-ingress)"; return 1; }; }

check_one() { # check_one <KEY> <validator>: validate a given answer
  "$2" "$(ans "$1")" || die_usage "AF_INSTALL_$1: $VMSG"
}
# ask <KEY> <prompt> <default> <validator> [secret]
ask() {
  local key="$1" prompt="$2" def="$3" check="$4" secret="${5:-}" a
  while :; do
    if [ -n "$def" ]; then printf '%s [%s]: ' "$prompt" "$def" >&2; else printf '%s: ' "$prompt" >&2; fi
    if [ "$secret" = secret ]; then
      IFS= read -rs -u 3 a || die "no answer on the terminal"; printf '\n' >&2
    else
      IFS= read -r -u 3 a || die "no answer on the terminal"
    fi
    a="${a:-$def}"
    if "$check" "$a"; then set_ans "$key" "$a"; return 0; fi
    say "  $VMSG"
  done
}
ask_yes() { # ask_yes <prompt> <default y|n>
  local a
  printf '%s [%s]: ' "$1" "$2" >&2
  IFS= read -r -u 3 a || die "no answer on the terminal"
  case "${a:-$2}" in y|Y|yes|YES) return 0 ;; *) return 1 ;; esac
}
# need <KEY> <prompt> <default> <validator> [secret]: the given answer, or ask, or fail.
need() {
  if [ -n "$(ans "$1")" ]; then check_one "$1" "$4"; return 0; fi
  if [ -n "$3" ] && [ "$INTERACTIVE" = 0 ]; then set_ans "$1" "$3"; return 0; fi
  [ "$INTERACTIVE" = 1 ] || die_usage "AF_INSTALL_$1 is required ($2)"
  ask "$@"
}

# ---- mode -------------------------------------------------------------------
if [ -n "${AF_INSTALL_ANSWERS:-}" ]; then load_answers_file "$AF_INSTALL_ANSWERS"; fi
if any_answer_given; then
  INTERACTIVE=0
elif have_tty; then
  INTERACTIVE=1
else
  die_usage "no terminal to ask on and no AF_INSTALL_* answers given (see the top of this script)"
fi
[ "$INTERACTIVE" = 0 ] || exec 3< "$TTY"

for t in aws tar; do command -v "$t" >/dev/null 2>&1 || die "$t is not installed (AWS CloudShell has everything this script needs)"; done

# ---- which credentials ------------------------------------------------------
# The deploy scripts address a deployment by profile. CloudShell has no profile: its
# credentials come from the container endpoint, which the AWS CLI still reaches when a named
# profile carries no credentials of its own (only an environment-variable credential is
# dropped once --profile is given). So the profile written here holds the region alone, in
# config files of this script's own. OWN_CONFIG says this run made them: a profile the user
# names, whatever its name, is the user's, and its files are never written.
OWN_CONFIG=0
PROFILE="${AF_PROFILE:-${AWS_PROFILE:-}}"
if [ -z "$PROFILE" ]; then
  [ -n "${AWS_CONTAINER_CREDENTIALS_FULL_URI:-}${AWS_CONTAINER_CREDENTIALS_RELATIVE_URI:-}" ] \
    || die_usage "set AF_PROFILE to the AWS CLI profile of the account to build in (outside CloudShell there is no default)"
  PROFILE="$CLOUDSHELL_PROFILE"
  # A config of this script's own, with this one profile in it: whatever ~/.aws/config holds
  # (a profile of the same name with keys or a login, in whatever header spelling) is not read.
  mkdir -p "$HOME_DIR/aws"
  : > "$HOME_DIR/aws/credentials"
  [ -e "$HOME_DIR/aws/config" ] || printf '[profile %s]\n' "$PROFILE" > "$HOME_DIR/aws/config"
  export AWS_CONFIG_FILE="$HOME_DIR/aws/config" AWS_SHARED_CREDENTIALS_FILE="$HOME_DIR/aws/credentials"
  OWN_CONFIG=1
fi
profile_region="$(aws configure get region --profile "$PROFILE" 2>/dev/null || true)"
need REGION "the region to build in" "${AWS_REGION:-${AWS_DEFAULT_REGION:-$profile_region}}" valid_region
need STACK_PREFIX "stack name prefix (another one for a second deployment in this account)" af-ecs valid_prefix
REGION="$(ans REGION)"; PREFIX="$(ans STACK_PREFIX)"; STACK="$PREFIX-ingress"
[ -z "$(ans PARAMS_DIR)" ] || check_one PARAMS_DIR valid_dir

# ---- release files ----------------------------------------------------------
mkdir -p "$HOME_DIR/bin"
if [ -n "${AF_ECS_SOURCE:-}" ]; then
  [ -n "$VER" ] || die_usage "AF_ECS_SOURCE needs AF_VERSION (the image tag to run)"
  [ -x "$AF_ECS_SOURCE/ecs/standup.sh" ] || die_usage "AF_ECS_SOURCE: no ecs/standup.sh under $AF_ECS_SOURCE (point it at a deploy/aws directory)"
  AWS_DIR="$(cd "$AF_ECS_SOURCE" && pwd)"
  say "==> using the deploy files in $AWS_DIR (AF_ECS_SOURCE), images $VER"
else
  if [ -z "$VER" ]; then
    [ "$BASE" = "$DEFAULT_BASE" ] || die "AF_VERSION is required when AF_DIST_URL_BASE is set"
    loc="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest")"
    case "${loc##*/}" in v[0-9]*) VER="${loc##*/v}" ;; *) die "cannot resolve the latest release; set AF_VERSION=<v>" ;; esac
  fi
  BUNDLE="agent-fleet-$VER.tar.gz"
  AWS_DIR="$HOME_DIR/agent-fleet-$VER/aws"
  if [ -x "$AWS_DIR/ecs/standup.sh" ]; then
    say "==> agent-fleet $VER is already in $HOME_DIR/agent-fleet-$VER"
  else
    TMP="$(mktemp -d)"; CLEANUP+=("$TMP")
    say "==> downloading agent-fleet $VER: $BASE/v$VER/$BUNDLE"
    fetch "$BASE/v$VER/$BUNDLE" "$TMP/$BUNDLE"
    fetch "$BASE/v$VER/SHA256SUMS" "$TMP/SHA256SUMS"
    grep -qE "  $BUNDLE\$" "$TMP/SHA256SUMS" || die "SHA256SUMS has no entry for $BUNDLE"
    ( cd "$TMP" && sha256sum -c --ignore-missing SHA256SUMS >/dev/null ) \
      || die "sha256 mismatch on $BUNDLE (possibly a corrupted download; run again)"
    mkdir -p "$TMP/x"
    tar xzf "$TMP/$BUNDLE" -C "$TMP/x"
    [ -x "$TMP/x/agent-fleet-$VER/aws/ecs/standup.sh" ] || die "unexpected bundle contents (aws/ecs/standup.sh is missing)"
    rm -rf "$HOME_DIR/agent-fleet-$VER"
    mv "$TMP/x/agent-fleet-$VER" "$HOME_DIR/agent-fleet-$VER"
    say "==> verified and extracted into $HOME_DIR/agent-fleet-$VER"
  fi
fi
ECS="$AWS_DIR/ecs"

if ! command -v crane >/dev/null 2>&1; then
  if [ ! -x "$HOME_DIR/bin/crane" ]; then
    arch="$(uname -m)"; case "$arch" in aarch64) arch=arm64 ;; esac
    want="$(crane_sha256 "$arch")"
    [ -n "$want" ] || die "no pinned crane for $arch; install crane on PATH and run again"
    t="$(mktemp -d)"
    fetch "https://github.com/google/go-containerregistry/releases/download/$CRANE_VERSION/go-containerregistry_Linux_$arch.tar.gz" "$t/c.tgz"
    [ "$(sha256sum "$t/c.tgz" | cut -d' ' -f1)" = "$want" ] || { rm -rf "$t"; die "crane $CRANE_VERSION download does not match its pinned sha256"; }
    tar xzf "$t/c.tgz" -C "$HOME_DIR/bin" crane
    rm -rf "$t"
    say "==> crane $CRANE_VERSION installed into $HOME_DIR/bin"
  fi
  PATH="$HOME_DIR/bin:$PATH"; export PATH
fi

# ---- who are we -------------------------------------------------------------
[ "$OWN_CONFIG" = 0 ] || aws configure set region "$REGION" --profile "$PROFILE"
# The CLI's history (cli_history = enabled) keeps every request, PutParameter's value included.
[ "$(aws configure get cli_history --profile "$PROFILE" 2>/dev/null || true)" != enabled ] \
  || die "profile $PROFILE has cli_history enabled, which would record the secrets this script puts in SSM. Turn it off (aws configure set cli_history disabled --profile $PROFILE) and run again"
AWS=(aws --profile "$PROFILE" --region "$REGION")
# The start of an aws command to print for the user's own shell. The CloudShell profile is in
# this script's own config files, which the user's shell does not have: without them the same
# profile name there would fail, or name another account.
# Every word is quoted for the shell (%q): AF_INSTALL_HOME may hold a space.
AWS_SHOWN="$(printf 'aws --profile %q --region %q' "$PROFILE" "$REGION")"
[ "$OWN_CONFIG" = 0 ] \
  || AWS_SHOWN="$(printf 'AWS_CONFIG_FILE=%q AWS_SHARED_CREDENTIALS_FILE=%q ' "$AWS_CONFIG_FILE" "$AWS_SHARED_CREDENTIALS_FILE")$AWS_SHOWN"
WHO="$("${AWS[@]}" sts get-caller-identity --query '[Account,Arn]' --output text)" \
  || die "the AWS credentials of profile $PROFILE do not work"
ACCOUNT="${WHO%%[[:space:]]*}"
say "==> account $ACCOUNT, region $REGION, as ${WHO#*[[:space:]]}"

# stack_status <stack>: its status, or nothing when it does not exist. Only CloudFormation's
# ValidationError "does not exist" means absent; any other failure stops the run, because taken
# for "no stack" it would start a first build beside a live deployment.
stack_status() {
  local out
  if out="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$1" --query 'Stacks[0].StackStatus' --output text 2>&1)"; then
    printf '%s' "$out"
  else
    case "$out" in *ValidationError*"does not exist"*) ;; *) die "cannot read stack $1: $out" ;; esac
  fi
}
# stack_param <stack> <key>: a parameter the run depends on; a failed read or an empty value stops.
stack_param() {
  local out
  out="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$1" --query "Stacks[0].Parameters[?ParameterKey=='$2'].ParameterValue" --output text 2>&1)" \
    || die "cannot read $2 of stack $1: $out"
  case "$out" in ""|None) die "stack $1 has no $2" ;; esac
  printf '%s' "$out"
}
# wait_settled <stack>: a run that was cut off left the stack deploying on AWS.
wait_settled() {
  local s i
  for i in $(seq 1 360); do
    s="$(stack_status "$1")"
    # REVIEW_IN_PROGRESS is a stack whose first change set was never executed: nothing to wait for.
    case "$s" in REVIEW_IN_PROGRESS) printf '%s' "$s"; return 0 ;; *_IN_PROGRESS) ;; *) printf '%s' "$s"; return 0 ;; esac
    [ "$i" != 1 ] || say "==> $1 is $s (an earlier run's deploy is still going on AWS); waiting for it"
    sleep 10
  done
  die "$1 is still $s after an hour; run this script again once it settles"
}
# ssm_type <name>: the parameter's type, nothing when it does not exist; any other failure stops
# (a denied or throttled read taken for "absent" would generate a key beside an existing one).
ssm_type() {
  local out
  if out="$("${AWS[@]}" ssm get-parameter --name "$1" --query Parameter.Type --output text 2>&1)"; then
    printf '%s' "$out"
  else
    case "$out" in *"(ParameterNotFound) when calling the GetParameter operation"*) ;; *) die "cannot read SSM $1: $out" ;; esac
  fi
}
# ssm_put <name> <value> <true|false>: the value goes in a file only this user can read (the AWS
# CLI takes no JSON from a pipe), never onto a command line. Overwrite false is said out loud:
# two runs racing must not replace a master key.
ssm_put() {
  local d v="$2" out
  v="${v//\\/\\\\}"; v="${v//\"/\\\"}"
  d="$(mktemp -d)"; CLEANUP+=("$d")   # mode 700
  ( umask 077; printf '{"Name":"%s","Type":"SecureString","Value":"%s","Overwrite":%s}' "$1" "$v" "$3" > "$d/p.json" )
  v=""
  if out="$("${AWS[@]}" ssm put-parameter --cli-input-json "file://$d/p.json" --query Version --output text 2>&1)"; then
    rm -rf "$d"; return 0
  fi
  rm -rf "$d"
  case "$out" in *"(ParameterAlreadyExists) when calling the PutParameter operation"*) return 3 ;; esac
  die "cannot write SSM $1: $out"
}
# ssm_secure <name>: stop unless the parameter exists as a SecureString.
ssm_secure() {
  local t; t="$(ssm_type "$1")"
  [ "$t" = SecureString ] || die "SSM $1 is ${t:-missing}, not a SecureString; fix it by hand (guide/operate/aws-ecs/install.md)"
}
# capture <force>: record the deployment for teardown and rebuild (capture-env.sh). It is written
# to a directory of its own and moved over the record only when complete: capture-env.sh writes
# in place, and a read that fails part way would leave a record with a file emptied. Until it
# succeeds, a marker makes the next run try again.
capture() {
  local key="$PROFILE.$REGION" root real tmp why=""
  [ "$STACK" = af-ecs-ingress ] || key="$key.$STACK"
  root="${AF_DEPLOY_STATE_DIR:-$HOME/.config/agent-fleet/deploy}"; real="$root/$key"
  # A swap cut off between its two moves leaves only the old record, under .old.
  [ -e "$real" ] || [ ! -e "$real.old" ] || mv "$real.old" "$real"
  if [ "$1" != force ] && [ -e "$real/env" ] && [ ! -e "$CAPTURE_PENDING" ]; then return 0; fi
  : > "$CAPTURE_PENDING"
  # Staged beside the record, so that publishing it is a rename: a move across file systems is
  # a copy, and one cut off part way would leave a half record under the real name.
  mkdir -p "$root"
  tmp="$(mktemp -d "$root/.capture.XXXXXX")"; CLEANUP+=("$tmp")
  # The old record goes in first: capture-env.sh carries its AF_DEV_DEPLOY mark over (--force).
  mkdir -p "$tmp/$key"; [ ! -r "$real/env" ] || cp "$real/env" "$tmp/$key/env"
  if ! AF_DEPLOY_STATE_DIR="$tmp" "$ECS/capture-env.sh" --profile "$PROFILE" --region "$REGION" --stack "$STACK" --force </dev/null >&2; then
    why="capture-env.sh failed"
  else
    why="$(capture_incomplete "$tmp/$key")" || why="the stack could not be read to check the record"
  fi
  if [ -z "$why" ]; then
    rm -rf "$real.old"
    [ ! -e "$real" ] || mv "$real" "$real.old"
    mv "$tmp/$key" "$real"; rm -rf "$real.old" "$CAPTURE_PENDING"
  else
    say "WARNING: the deployment was not recorded ($why); run this script again to retry (the record in $real is unchanged)"
  fi
}
# capture_incomplete <dir>: why a capture cannot rebuild this deployment, or nothing. capture-env.sh
# reads some stacks leniently (a throttled read can look like "no such stack" and skip a file),
# so its exit status alone is not proof.
capture_incomplete() {
  local d="$1" f v k opt
  for f in 00-network 10-data 20-platform 30-ingress; do
    [ -s "$d/params/$f" ] || { echo "no params/$f"; return 0; }
  done
  v="$(sed -n 's/^AF_IMAGE_TAG=//p' "$d/env" | tail -1)"
  [ "$v" = "$(stack_param "$STACK" ImageTag)" ] || { echo "AF_IMAGE_TAG=$v"; return 0; }
  # An optional stack the ingress stack points at has to be in the record as well. A value no
  # stack of this account exports (a launch template or a speech engine made elsewhere) is not
  # one: it only has to be in params/30-ingress.
  local x n
  for opt in Ec2SlotLaunchTemplate=40-ec2-pool=SlotLaunchTemplateId VoicevoxUrl=50-tts=VoicevoxUrl EnginesSsmParam=60-engines=EnginesSsmParam; do
    k="${opt%%=*}"; x="${opt##*=}"; f="${opt#*=}"; f="${f%=*}"
    v="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$STACK" --query "Stacks[0].Parameters[?ParameterKey=='$k'].ParameterValue" --output text 2>&1)" \
      || { echo "cannot read $k: $v"; return 0; }
    case "$v" in ""|None) continue ;; esac
    n="$("${AWS[@]}" cloudformation list-exports --query "Exports[?Value=='$v' && ends_with(Name,'-$x')].Name" --output text 2>&1)" \
      || { echo "cannot read the exports: $n"; return 0; }
    if [ -n "$n" ] && [ "$n" != None ]; then
      [ -s "$d/params/$f" ] || { echo "no params/$f"; return 0; }
    else
      grep -qxF "$k=$v" "$d/params/30-ingress" || { echo "$k is not in params/30-ingress"; return 0; }
    fi
  done
}
summary() {
  local fqdn="$1"
  cat <<SUMMARY

==> Console:      https://$fqdn
    Redirect URI: https://$fqdn/oauth2/callback   (register it with your IdP client if you have not)
    Run this script again to continue an interrupted build or, with a newer AF_VERSION, to upgrade.
SUMMARY
}
STATE_DIR="$HOME_DIR/state"; mkdir -p "$STATE_DIR"
# An upgrade is finished when update.sh exits 0. It moves the ingress stack's ImageTag before
# its last steps, so ImageTag alone would call a half-done upgrade finished on the next run.
UPGRADING="$STATE_DIR/$ACCOUNT-$REGION-$STACK.upgrading"
CAPTURE_PENDING="$STATE_DIR/$ACCOUNT-$REGION-$STACK.capture-pending"

# ---- an existing deployment: wait, upgrade or report ------------------------
status="$(wait_settled "$STACK")"
case "$status" in
  ""|REVIEW_IN_PROGRESS) ;;
  CREATE_COMPLETE|UPDATE_COMPLETE|UPDATE_ROLLBACK_COMPLETE|IMPORT_COMPLETE)
    cur="$(stack_param "$STACK" ImageTag)"; fqdn="$(stack_param "$STACK" Fqdn)"
    stack_id="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$STACK" --query 'Stacks[0].StackId' --output text 2>&1)" \
      || die "cannot read stack $STACK: $stack_id"
    # The marker counts only for the stack it was written for (a stack deleted and built again
    # under the same name is another deployment), and never overrides the version order.
    pending=""
    if read -r pv pid < "$UPGRADING" 2>/dev/null && [ "$pid" = "$stack_id" ]; then pending="$pv"; fi
    ! ver_gt "$cur" "$VER" || die "$STACK runs $cur, which is newer than $VER; going back means restoring a backup (guide/operate/run/upgrade.md)"
    if [ "$cur" = "$VER" ] && [ "$pending" != "$VER" ]; then
      say "==> $STACK already runs $VER"
      # A first build cut off after the ingress stack was created, or an upgrade whose capture
      # failed, has no current record yet.
      capture missing
      summary "$fqdn"; exit 0
    fi
    if [ "$pending" = "$VER" ]; then
      say "==> the upgrade of $STACK to $VER did not finish last time; running update.sh again"
    else
      say "==> $STACK runs $cur; upgrading to $VER with update.sh"
    fi
    if [ "$(ans YES)" != 1 ]; then
      [ "$INTERACTIVE" = 1 ] || die_usage "AF_INSTALL_YES=1 is required to upgrade without a terminal"
      ask_yes "Upgrade $fqdn from $cur to $VER now?" n || { say "(nothing was changed)"; exit 0; }
    fi
    # update.sh deploys a tag that is already in ECR; a release is in GHCR. The copy is pinned to
    # the digest GHCR has now, and an ECR tag of the same name is used only when it holds that
    # digest: a tag pushed by hand, or a GHCR tag moved under a running copy, is refused.
    # crane keeps the multi-architecture index (a docker pull and push would keep one).
    ecr="$ACCOUNT.dkr.ecr.$REGION.amazonaws.com"
    "${AWS[@]}" ecr get-login-password | crane auth login "$ecr" -u AWS --password-stdin
    for img in control-plane workspace; do
      src="ghcr.io/k-k1/agent-fleet/$img"; dst="$ecr/af-$img:$VER"
      want="$(crane digest "$src:$VER")" || die "cannot read $src:$VER"
      # ImageNotFoundException is the one answer that means "no such tag".
      if have="$("${AWS[@]}" ecr describe-images --repository-name "af-$img" --image-ids "imageTag=$VER" --query 'imageDetails[0].imageDigest' --output text 2>&1)"; then
        [ "$have" = "$want" ] || die "ECR af-$img:$VER is $have, but the release is $want; it was pushed some other way. Delete that tag, or push the release under it, and run again"
        say "    · af-$img:$VER is already in ECR ($want)"
      else
        case "$have" in *"(ImageNotFoundException) when calling the DescribeImages operation"*) ;; *) die "cannot read ECR af-$img:$VER: $have" ;; esac
        say "    · crane copy $src@$want"
        crane copy "$src@$want" "$dst"
        have="$("${AWS[@]}" ecr describe-images --repository-name "af-$img" --image-ids "imageTag=$VER" --query 'imageDetails[0].imageDigest' --output text)"
        [ "$have" = "$want" ] || die "af-$img:$VER in ECR is $have after the copy, not $want"
      fi
    done
    printf '%s %s\n' "$VER" "$stack_id" > "$UPGRADING"
    VERSION="$VER" "$ECS/update.sh" --profile "$PROFILE" --region "$REGION" --stack "$STACK" </dev/null
    # The rebuild record has to name the new tag: a teardown empties ECR, and a rebuild from the
    # old capture would ask for an image that is gone. The pending mark is set before the upgrade
    # marker goes, so a failed capture is retried by the next run of the same version.
    : > "$CAPTURE_PENDING"
    rm -f "$UPGRADING"
    capture force
    summary "$fqdn"; exit 0 ;;
  ROLLBACK_COMPLETE)
    # The stack ID, not the name: the printed command deletes this stack and no other.
    sid="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$STACK" --query 'Stacks[0].StackId' --output text 2>&1)" \
      || die "cannot read stack $STACK: $sid"
    die "$STACK failed to create and was rolled back. Read its events, delete it ($AWS_SHOWN cloudformation delete-stack --stack-name $(printf %q "$sid")) and run this script again" ;;
  *)
    die "$STACK is $status; settle it in the CloudFormation console and run this script again" ;;
esac
# ---- first build: the parameter directory -----------------------------------
grep -q -- '--params-dir' "$ECS/standup.sh" \
  || die "agent-fleet $VER cannot build a new deployment from this script (its standup.sh has no --params-dir); use a newer AF_VERSION"
FRESH=0
PDIR="$(ans PARAMS_DIR)"
if [ -n "$PDIR" ]; then
  PDIR="$(cd "$PDIR" && pwd)"
  say "==> building from $PDIR"
else
  # The account is in the name: answers saved for one account are never continued in another.
  PDIR="$HOME_DIR/$ACCOUNT-$REGION-$STACK"
  if [ -r "$PDIR/params/30-ingress" ]; then
    say "==> continuing the build whose answers are in $PDIR (delete it to answer again)"
  else
    need FQDN "the Console's DNS name, e.g. af.example.com" "" valid_fqdn
    fqdn="$(ans FQDN)"
    if [ -z "$(ans ZONE)" ]; then
      zone="" zname=""
      while read -r zid zn priv; do
        [ "$priv" = False ] || continue
        zn="${zn%.}"
        case ".$fqdn" in *".$zn") [ "${#zn}" -le "${#zname}" ] || { zone="${zid##*/}"; zname="$zn"; } ;; esac
      done < <("${AWS[@]}" route53 list-hosted-zones --query 'HostedZones[].[Id,Name,Config.PrivateZone]' --output text)
      need ZONE "the Route 53 hosted zone ID for $fqdn${zname:+ (found: $zname)}" "$zone" valid_zone
    else
      check_one ZONE valid_zone
    fi
    need ADMIN "first administrator's address(es), comma-separated" "" valid_emails
    need ALLOWED "who may sign in: addresses and/or domains, comma-separated" "$(ans ADMIN)" valid_allowed
    need IDP "sign-in provider (google or oidc)" google valid_idp
    if [ "$(ans IDP)" = google ]; then
      need GOOGLE_CLIENT_ID "Google OAuth client ID" "" safe_value
    else
      need OIDC_ID "OIDC provider id, upper case (ENTRA, OKTA)" "" valid_oidc_id
      need OIDC_ISSUER "OIDC issuer URL" "" valid_issuer
      need OIDC_CLIENT_ID "OIDC client ID" "" safe_value
      need OIDC_TRUST "trust the issuer's addresses (issuer) or only verified ones (email_verified)" issuer valid_trust
    fi
    need PERSISTENCE "keep EFS and RDS when the stacks are deleted (retain) or not (delete)" retain valid_persistence
    need POOL "run workspaces on the EC2 slot pool (1) or on Fargate (0)" 0 valid_flag

    mkdir -p "$PDIR.tmp"; rm -rf "${PDIR:?}.tmp"/*
    cp -R "$ECS/example/." "$PDIR.tmp/"
    rm -f "$PDIR.tmp/README.md"
    printf 'AF_STACK_NETWORK=%s-network\nAF_STACK_DATA=%s-data\nAF_STACK_PLATFORM=%s-platform\n' \
      "$PREFIX" "$PREFIX" "$PREFIX" > "$PDIR.tmp/env"
    # set_kv <file> <key> <value>: replace the key's line, or add it.
    set_kv() {
      if grep -q "^$2=" "$1"; then
        awk -v k="$2" -v v="$3" 'index($0, k "=") == 1 { print k "=" v; next } { print }' "$1" > "$1.new" && mv "$1.new" "$1"
      else
        printf '%s=%s\n' "$2" "$3" >> "$1"
      fi
    }
    del_kv() { awk -v k="$2" 'index($0, k "=") != 1' "$1" > "$1.new" && mv "$1.new" "$1"; }
    p30="$PDIR.tmp/params/30-ingress"
    set_kv "$p30" Fqdn "$fqdn"
    set_kv "$p30" HostedZoneId "$(ans ZONE)"
    set_kv "$p30" SuperAdminEmails "$(ans ADMIN)"
    emails="" domains=""
    IFS=, read -r -a allowed <<<"$(ans ALLOWED)"
    for e in "${allowed[@]}"; do
      case "$e" in @*) domains="${domains:+$domains,}${e#@}" ;; *@*) emails="${emails:+$emails,}$e" ;; *) domains="${domains:+$domains,}$e" ;; esac
    done
    if [ -n "$emails" ]; then set_kv "$p30" AllowedEmails "$emails"; else del_kv "$p30" AllowedEmails; fi
    [ -z "$domains" ] || set_kv "$p30" AllowedDomains "$domains"
    if [ "$(ans IDP)" = google ]; then
      set_kv "$p30" GoogleClientId "$(ans GOOGLE_CLIENT_ID)"
    else
      del_kv "$p30" GoogleClientId
      set_kv "$p30" OidcProviderId "$(ans OIDC_ID)"
      set_kv "$p30" OidcIssuer "$(ans OIDC_ISSUER)"
      set_kv "$p30" OidcClientId "$(ans OIDC_CLIENT_ID)"
      set_kv "$p30" OidcTrust "$(ans OIDC_TRUST)"
    fi
    set_kv "$PDIR.tmp/params/10-data" Persistence "$(ans PERSISTENCE)"
    if [ "$(ans POOL)" = 1 ]; then
      cp "$PDIR.tmp/optional/40-ec2-pool" "$PDIR.tmp/params/40-ec2-pool"
      printf 'AF_STACK_POOL=%s-ec2-pool\n' "$PREFIX" >> "$PDIR.tmp/env"
      set_kv "$p30" WsRuntime ecs-ec2
    fi
    rm -rf "$PDIR"; mv "$PDIR.tmp" "$PDIR"
    FRESH=1
    say "==> answers written to $PDIR (a re-run continues from it)"
  fi
fi

pval() { sed -n "s/^$2=//p" "$PDIR/params/$1" | tail -1; }
# The ECR repositories have fixed names, so a region holds one deployment. Checked before any
# secret is written (standup.sh checks it too, but after the secrets are in SSM), against the
# platform stack the parameter directory names.
# The env file is sourced by standup.sh: strip quotes the same way.
platform=""
[ ! -r "$PDIR/env" ] || platform="$(sed -n 's/^AF_STACK_PLATFORM=//p' "$PDIR/env" | tail -1)"
platform="${platform%\"}"; platform="${platform#\"}"; platform="${platform%\'}"; platform="${platform#\'}"
: "${platform:=af-ecs-platform}"
# Answers given for a build that continues saved ones have to be the saved ones: the build uses
# the directory, and a secret stored for another client would never sign in.
if [ "$FRESH" = 0 ]; then
  for pair in IDP= GOOGLE_CLIENT_ID=GoogleClientId OIDC_ID=OidcProviderId OIDC_ISSUER=OidcIssuer OIDC_CLIENT_ID=OidcClientId; do
    k="${pair%%=*}"; v="$(ans "$k")"
    [ -n "$v" ] || continue
    if [ "$k" = IDP ]; then
      saved=oidc; [ -z "$(pval 30-ingress GoogleClientId)" ] || saved=google
    else
      saved="$(pval 30-ingress "${pair#*=}")"
    fi
    [ "$v" = "$saved" ] || die "AF_INSTALL_$k is $v, but $PDIR has ${saved:-none}. Delete $PDIR to answer again, or give the saved value"
  done
fi
pst="$(stack_status "$platform")"
if [ -z "$pst" ] || [ "$pst" = REVIEW_IN_PROGRESS ]; then
  repos="$("${AWS[@]}" ecr describe-repositories --query 'repositories[].repositoryName' --output text 2>&1)" \
    || die "cannot read ECR in $REGION: $repos"
  # The names 20-platform gives its repositories.
  fixed="$(sed -n 's/^ *RepositoryName: *//p' "$ECS/cfn/20-platform.yaml")"
  [ -n "$fixed" ] || die "no RepositoryName in $ECS/cfn/20-platform.yaml"
  for r in $repos; do
    for f in $fixed; do
      [ "$r" != "$f" ] || die "another deployment uses $REGION (ECR repository $r exists, stack $platform is not built). The repositories have fixed names: build this one in another region"
    done
  done
else
  # A built platform serves one ingress stack. A second one beside it would run a second
  # Control Plane on the same database; the platform's exports say which ingress imports it.
  imp="$("${AWS[@]}" cloudformation list-imports --export-name "$platform-ExecRoleArn" --query Imports --output text 2>&1)" \
    || case "$imp" in *"(ValidationError) when calling the ListImports operation"*"is not imported by any stack"*) imp="" ;;
                      *) die "cannot read the imports of $platform-ExecRoleArn: $imp" ;; esac
  for i in $imp; do
    [ "$i" = "$STACK" ] || die "stack $platform already serves the ingress stack $i in $REGION. One platform serves one deployment: build this one in another region"
  done
fi
FQDN="$(pval 30-ingress Fqdn)"
SSM_PREFIX="$(pval 30-ingress SsmPrefix)"; : "${SSM_PREFIX:=/af-cp}"

# ---- the secrets SSM has to hold before the build ---------------------------
for s in cookie-secret master-key; do
  t="$(ssm_type "$SSM_PREFIX/$s")"   # assigned first: a failure inside a [ ] test would be lost
  if [ -n "$t" ]; then
    ssm_secure "$SSM_PREFIX/$s"
    say "==> SSM $SSM_PREFIX/$s exists; left as it is"
    continue
  fi
  command -v openssl >/dev/null 2>&1 || die "openssl is needed to generate $SSM_PREFIX/$s"
  v="$(openssl rand -hex 32)"
  rc=0; ssm_put "$SSM_PREFIX/$s" "$v" false || rc=$?
  if [ "$rc" = 3 ]; then ssm_secure "$SSM_PREFIX/$s"; say "==> SSM $SSM_PREFIX/$s was written by another run meanwhile; left as it is"; v=""; continue; fi
  if [ "$s" = master-key ]; then
    if [ "$INTERACTIVE" = 1 ] && [ -w "$TTY" ]; then
      # Shown on the terminal only: an unattended run's output is a log someone keeps.
      cat >> "$TTY" <<KEY
==> generated $SSM_PREFIX/master-key. It is shown this once: keep a copy in your password vault.
    Losing it makes every secret the Control Plane stores unreadable (guide/ref/deploy-decisions.md, D-09).

    $v

KEY
    else
      say "==> generated $SSM_PREFIX/master-key. Keep a copy in your password vault; read it once with"
      say "    $AWS_SHOWN ssm get-parameter --name $(printf %q "$SSM_PREFIX/master-key") --with-decryption --query Parameter.Value --output text"
    fi
  else
    say "==> generated $SSM_PREFIX/$s"
  fi
  v=""
done
client_secret_name="" client_secret_key=""
if grep -q '^GoogleClientId=.' "$PDIR/params/30-ingress"; then
  client_secret_name=google-client-secret; client_secret_key=GOOGLE_CLIENT_SECRET
elif grep -q '^OidcClientId=.' "$PDIR/params/30-ingress"; then
  client_secret_name=oidc-client-secret; client_secret_key=OIDC_CLIENT_SECRET
fi
if [ -n "$client_secret_name" ]; then
  name="$SSM_PREFIX/$client_secret_name"
  given="$(ans "$client_secret_key")"
  t="$(ssm_type "$name")"
  if [ -z "$t" ]; then
    need "$client_secret_key" "the IdP client secret (not shown)" "" valid_secret secret
    given="$(ans "$client_secret_key")"
    rc=0; ssm_put "$name" "$given" false || rc=$?
    if [ "$rc" = 0 ]; then say "==> stored $name"; else say "==> SSM $name was written by another run meanwhile"; fi
  fi
  ssm_secure "$name"
  if [ -n "$given" ]; then
    # A given secret is always compared, whether the answers are new or continued: the stored
    # one may be another client's (an earlier attempt, or another run that won the race), and
    # the build would go ahead with a pair that cannot sign in.
    stored="$("${AWS[@]}" ssm get-parameter --name "$name" --with-decryption --query Parameter.Value --output text 2>&1)" \
      || die "cannot read SSM $name: $stored"
    if [ "$stored" != "$given" ]; then
      [ "$(ans REPLACE_SECRET)" = 1 ] || die "SSM $name holds a different client secret than the one given. Set AF_INSTALL_REPLACE_SECRET=1 to replace it"
      ssm_put "$name" "$given" true; say "==> replaced $name"
    fi
    stored=""
  elif [ "$FRESH" = 1 ] && [ "$INTERACTIVE" = 1 ]; then
    if ! ask_yes "SSM $name already holds a client secret. Is it the secret of this client?" y; then
      ask "$client_secret_key" "the IdP client secret (not shown)" "" valid_secret secret
      ssm_put "$name" "$(ans "$client_secret_key")" true; say "==> replaced $name"
    fi
  else
    say "==> SSM $name exists; used as it is (it has to be the secret of the client in $PDIR)"
  fi
  given=""; set_ans "$client_secret_key" ""
fi

# ---- build ------------------------------------------------------------------
standup=("$ECS/standup.sh" --profile "$PROFILE" --region "$REGION" --stack "$STACK" --params-dir "$PDIR" --image-tag "$VER")
"${standup[@]}" </dev/null
if [ "$(ans YES)" != 1 ]; then
  [ "$INTERACTIVE" = 1 ] || { say "(plan only: set AF_INSTALL_YES=1 to build)"; exit 0; }
  ask_yes "Build $FQDN with agent-fleet $VER now (about 30 minutes)?" n || { say "(nothing was built; run again to continue)"; exit 0; }
fi
# standup.sh asks for the FQDN to be typed when stdin is a terminal; the question above was it.
"${standup[@]}" --yes </dev/null
capture force
summary "$FQDN"
exit 0
}
