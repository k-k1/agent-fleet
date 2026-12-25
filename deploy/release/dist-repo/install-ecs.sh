#!/usr/bin/env bash
# Agent Fleet — build an ECS / ecs-ec2 deployment, or a single EC2 instance running Docker
# Compose (ec2-single), or upgrade it, from AWS CloudShell.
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
# ec2-single deploys the bundle's deploy/aws/ec2-single/cfn.yaml as one stack; the instance's
# first boot reads the secrets from SSM under /agent-fleet/<stack>/ and runs install-compose.sh.
# A re-run with a newer AF_VERSION runs the release's compose update.sh on the instance through
# SSM Run Command (no SSH): a dry run first, then the upgrade, which backs up before it starts.
#
# Re-running is the way to continue and the way to upgrade:
#   - CloudShell ends idle sessions, but the stacks keep deploying on AWS. A re-run waits for a
#     stack that is still in progress and carries on from the parameter directory it wrote.
#   - With the ingress stack already up, a re-run with a newer AF_VERSION hands over to
#     update.sh. The same version prints the summary again, or, when that upgrade stopped part
#     way (update.sh exits non-zero after moving the ingress stack), runs update.sh again.
#   - A build after a teardown reuses the NAT Elastic IP the teardown kept, when the rebuild record
#     (capture-env.sh's) names it and it is still allocated and unattached; otherwise 00-network
#     allocates a new one and the output says so.
#   - master-key and cookie-secret are generated only when SSM does not have them. An existing
#     value is never overwritten: a new master-key would make every stored secret unreadable.
#
# The rest of an ECS deployment's life runs through the same file, with the same bundle download
# and checksum, the same private AWS config and the same account and region:
#
#   curl -fsSL <this script> | bash -s -- pause [--fast] [--keep-db] [--keep-nat] [--yes]   (ecs)
#   curl -fsSL <this script> | bash -s -- pause [--yes]                                      (ec2-single)
#   curl -fsSL <this script> | bash -s -- resume
#   curl -fsSL <this script> | bash -s -- teardown [--purge-retained] [--purge-secrets] [--keep-nat-eip|--release-nat-eip] [--yes]
#
# They run the bundle's pause.sh, pause.sh --up and teardown.sh. Without --yes a run prints the
# plan and stops. The account and region are printed before anything is changed; a teardown with
# a terminal also asks for the FQDN to be typed. When the rebuild record (capture-env.sh's) is
# missing, as it is once CloudShell reclaims the home directory, it is made again from the live
# stacks first. A run cut off by the CloudShell session (the waits take up to 35 minutes) is run
# again with the same command and carries on from what AWS holds; pause --fast shortens the waits.
# For ec2-single (AF_INSTALL_TARGET=ec2-single) they run the bundle's ec2-single/pause.sh and
# teardown.sh: a pause stops Compose and the instance, which keeps its volumes and its address; a
# teardown snapshots the data volume first (--no-snapshot skips it) and prints the rebuild command.
# The stack prefix and the region come from AF_INSTALL_STACK_PREFIX and AF_INSTALL_REGION as in a
# build; the target is asked (ecs by default) or taken from AF_INSTALL_TARGET.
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
#   AF_INSTALL_TARGET        ecs (default) | ec2-single
#   AF_INSTALL_REGION        region to build in (default: AWS_REGION, which CloudShell sets, or
#                            the profile's region)
#   AF_INSTALL_STACK_PREFIX  the stacks are <prefix>-network, -data, -platform, -ec2-pool and
#                            -ingress (default af-ecs). IAM role names carry the stack name and
#                            no region, so a second deployment in the same account needs a
#                            prefix of its own, and another region: the ECR repositories have
#                            fixed names, one deployment per region. ec2-single: the stack
#                            name itself (default af-single)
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
#   AF_INSTALL_OIDC_ID       oidc: provider id, upper case (ENTRA, OKTA, ...); lower case on
#                            ec2-single (entra)
#   AF_INSTALL_OIDC_ISSUER, AF_INSTALL_OIDC_CLIENT_ID, AF_INSTALL_OIDC_CLIENT_SECRET
#   AF_INSTALL_OIDC_TRUST    oidc: issuer (default) | email_verified
#   AF_INSTALL_PERSISTENCE   retain (default: the data outlives the stacks) | delete
#   AF_INSTALL_POOL          1: run workspaces on the EC2 slot pool (ecs-ec2); default 0
#   AF_INSTALL_INSTANCE_TYPE ec2-single: t3.medium | t3.large (default) | t3.xlarge | t3.2xlarge
#                            (x86_64), or t4g with the same sizes (Graviton, arm64)
#   AF_INSTALL_DATA_SNAPSHOT ec2-single: build the data volume from this snapshot (snap-...); its
#                            deployment starts with its own .env, and no secrets are written
#   AF_INSTALL_BUNDLE_REVIEWED  ec2-single: 1 lets an upgrade go on when the release changes the
#                            compose files (update.sh --bundle-reviewed); otherwise it stops
#                            before anything is changed and lists the differences
#   AF_INSTALL_MCP_CATALOG   ecs: on | off, the Control Plane's MCP catalog (ADR 0150; on when
#                            unset). An upgrade passes it to update.sh --mcp-catalog, so off takes
#                            effect with the new version, and a first build from answers writes
#                            McpCatalog to params/30-ingress; later updates keep the stack's value.
#                            ec2-single: set AF_MCP_CATALOG in the instance's .env instead
#   AF_INSTALL_YES           1: build or upgrade without the last confirmation
#   AF_INSTALL_REPLACE_SECRET  1: with fresh answers, replace an IdP client secret SSM already
#                            holds (by default it is kept, and a different given value stops)
#   AF_TTY                   read prompts from this path (testing)
#   AF_HEALTH_URL, AF_EC2_POLL_SEC, AF_EC2_HEALTH_TRIES  ec2-single: the URL to wait for, and how
#                            often and how many times to poll (testing)
#   AF_EC2_INSTALLER_URL, AF_EC2_UPDATE_URL  ec2-single: install-compose.sh for the first boot
#                            and update.sh for an upgrade from elsewhere than the release (testing
#                            an unreleased change). Public URLs only: they are readable in the
#                            stack's parameters and the Run Command's, so a URL with credentials
#                            (user:password@ or a query string) is refused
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

INSTALL_KEYS="TARGET INSTANCE_TYPE BUNDLE_REVIEWED DATA_SNAPSHOT REGION STACK_PREFIX PARAMS_DIR FQDN ZONE ADMIN ALLOWED IDP GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET OIDC_ID OIDC_ISSUER OIDC_CLIENT_ID OIDC_CLIENT_SECRET OIDC_TRUST PERSISTENCE POOL MCP_CATALOG YES REPLACE_SECRET"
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
  # MCP_CATALOG is a setting that rides along with any run, not an answer to the questions: alone,
  # it must not turn a run at a terminal into an unattended one (which then needs AF_INSTALL_YES).
  for k in $INSTALL_KEYS; do [ "$k" = MCP_CATALOG ] || [ -z "$(ans "$k")" ] || return 0; done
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
# install-compose.sh's own checks, for the answers ec2-single hands to it on the instance.
valid_compose_secret() {
  case "$1" in
    "") VMSG="must not be empty"; return 1 ;;
    *[[:space:]]*|*\$*|*\"*|*\'*|*\\*|*\`*) VMSG="must not contain spaces, quotes, \$, backquotes or backslashes (install-compose.sh refuses them)"; return 1 ;;
  esac
}
# admin_covered <admins> <allowed>: every administrator is let in by an address or domain of the
# allow list; without it the first administrator cannot sign in.
admin_covered() {
  local a dom allowed rest
  rest="$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')"
  allowed=",$(printf '%s' "$2" | tr '[:upper:]' '[:lower:]'),"
  while [ -n "$rest" ]; do
    a="${rest%%,*}"
    case "$rest" in *,*) rest="${rest#*,}" ;; *) rest="" ;; esac
    dom="${a#*@}"
    case "$allowed" in
      *",$a,"*|*",@$dom,"*|*",$dom,"*) ;;
      *) VMSG="the administrator $a is not covered by the sign-in list (add the address or @$dom)"; return 1 ;;
    esac
  done
}
valid_snapshot() { [[ "$1" =~ ^snap-[0-9a-f]+$ ]] || { VMSG="is not a snapshot ID (snap-...)"; return 1; }; }
valid_compose_oidc_id() { [[ "$1" =~ ^[a-z][a-z0-9]*$ ]] || { VMSG="lower case letters and digits, starting with a letter (entra)"; return 1; }; }
valid_trust() { case "$1" in issuer|email_verified) ;; *) VMSG="choose issuer or email_verified"; return 1 ;; esac; }
valid_persistence() { case "$1" in retain|delete) ;; *) VMSG="choose retain or delete"; return 1 ;; esac; }
valid_flag() { case "$1" in 0|1) ;; *) VMSG="must be 0 or 1"; return 1 ;; esac; }
valid_on_off() { case "$1" in on|off) ;; *) VMSG="choose on or off"; return 1 ;; esac; }
valid_target() { case "$1" in ecs|ec2-single) ;; *) VMSG="choose ecs or ec2-single"; return 1 ;; esac; }
valid_instance_type() { case "$1" in t3.medium|t3.large|t3.xlarge|t3.2xlarge|t4g.medium|t4g.large|t4g.xlarge|t4g.2xlarge) ;; *) VMSG="choose t3.medium, t3.large, t3.xlarge, t3.2xlarge, or the same size of t4g (arm64)"; return 1 ;; esac; }
# template_offers <type>: whether the bundle's template lists it under InstanceType. The script is
# newer than the bundle it may be run against, and create-stack refuses an unlisted value only
# after the secrets are written.
template_offers() {
  awk -v t="$1" '/^  [A-Za-z0-9]+:/ { inside = ($1 == "InstanceType:") }
    inside && $1 == "AllowedValues:" { sub(/[ \t]#.*/, ""); gsub(/[][,]/, " "); for (i = 2; i <= NF; i++) if ($i == t) found = 1 }
    END { exit !found }' "$CFN"
}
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

# ---- subcommand -------------------------------------------------------------
# No argument is a build or an upgrade, as before. The lifecycle flags are the deploy scripts' own;
# the destructive ones are never taken from AF_INSTALL_YES, which a build's answers file may hold.
SUBCMD="" LC_YES=0 LC_FAST=0 LC_KEEP_DB=0 LC_KEEP_NAT=0 LC_PURGE_RETAINED=0 LC_PURGE_SECRETS=0 LC_NO_SNAPSHOT=0
LC_NAT_EIP=ask   # teardown: ask (the terminal is asked, no terminal keeps) | keep | release
lifecycle_usage() {
  cat >&2 <<'EOF'
usage: install-ecs.sh                     build or upgrade (answers: see the top of this script)
       install-ecs.sh pause [--fast] [--keep-db] [--keep-nat] [--yes]
       install-ecs.sh resume
       install-ecs.sh teardown [--purge-retained] [--purge-secrets] [--keep-nat-eip|--release-nat-eip] [--no-snapshot] [--yes]
  an ec2-single deployment (AF_INSTALL_TARGET=ec2-single) takes --yes, --purge-retained, --purge-secrets
  and --no-snapshot only
  --yes             do it (without it the plan is printed and nothing is changed)
  --fast            pause: stop the slots and the engines' GPU boxes directly instead of waiting
                    for the Control Plane to put them to sleep (saves up to 35 minutes)
  --keep-db         pause: leave the database running
  --keep-nat        pause: leave the NAT gateway in place
  --purge-retained  teardown: also delete what Persistence=retain kept (final snapshot, EFS, backups)
  --purge-secrets   teardown: also delete the SSM secrets under the deployment's prefix
  --keep-nat-eip    teardown: keep the NAT gateway's Elastic IP, so a rebuild egresses from the same
                    address (the default; a terminal is asked, and no terminal keeps it)
  --release-nat-eip teardown: release it, so nothing is left unattached and billed (a rebuild takes
                    a new address)
  --no-snapshot     teardown, ec2-single: do not snapshot the data volume first (with Persistence=delete
                    the data is lost)
EOF
}
if [ $# -gt 0 ]; then
  case "$1" in
    pause|resume|teardown) SUBCMD="$1"; shift ;;
    -h|--help) lifecycle_usage; exit 0 ;;
    *) lifecycle_usage; die_usage "unknown argument '$1' (a build takes none; the subcommands are pause, resume and teardown)" ;;
  esac
  while [ $# -gt 0 ]; do
    case "$SUBCMD:$1" in
      *:-h|*:--help) lifecycle_usage; exit 0 ;;
      pause:--yes|teardown:--yes) LC_YES=1 ;;
      pause:--fast) LC_FAST=1 ;;
      pause:--keep-db) LC_KEEP_DB=1 ;;
      pause:--keep-nat) LC_KEEP_NAT=1 ;;
      teardown:--purge-retained) LC_PURGE_RETAINED=1 ;;
      teardown:--purge-secrets) LC_PURGE_SECRETS=1 ;;
      teardown:--no-snapshot) LC_NO_SNAPSHOT=1 ;;
      teardown:--keep-nat-eip)    [ "$LC_NAT_EIP" != release ] || die_usage "--keep-nat-eip and --release-nat-eip exclude each other"; LC_NAT_EIP=keep ;;
      teardown:--release-nat-eip) [ "$LC_NAT_EIP" != keep ] || die_usage "--keep-nat-eip and --release-nat-eip exclude each other"; LC_NAT_EIP=release ;;
      *) lifecycle_usage; die_usage "$SUBCMD does not take '$1'" ;;
    esac
    shift
  done
fi

# ---- mode -------------------------------------------------------------------
if [ -n "${AF_INSTALL_ANSWERS:-}" ]; then load_answers_file "$AF_INSTALL_ANSWERS"; fi
# A subcommand asks only what names the deployment: another answer left in the environment by a
# build (AF_INSTALL_YES=1, AF_INSTALL_TARGET=ecs ...) must not decide that the questions are skipped.
lifecycle_answer_given() {
  local k
  for k in REGION STACK_PREFIX; do [ -z "$(ans "$k")" ] || return 0; done
  return 1
}
if [ -n "$SUBCMD" ]; then
  # Every question has a default (the region the session runs in, af-ecs).
  if lifecycle_answer_given; then INTERACTIVE=0
  elif have_tty; then INTERACTIVE=1
  else INTERACTIVE=0; fi
elif any_answer_given; then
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
if [ -n "$SUBCMD" ]; then
  # Which kind of deployment the stack name belongs to: the two have different scripts, and their
  # stack names differ (<prefix>-ingress, <prefix>).
  # Never asked (a subcommand asks only the region and the prefix, as it always did): ecs unless
  # AF_INSTALL_TARGET=ec2-single says otherwise.
  [ -n "$(ans TARGET)" ] || set_ans TARGET ecs
  check_one TARGET valid_target
  if [ "$(ans TARGET)" = ec2-single ]; then
    [ "$LC_FAST$LC_KEEP_DB$LC_KEEP_NAT" = 000 ] && [ "$LC_NAT_EIP" = ask ] \
      || die_usage "--fast, --keep-db, --keep-nat, --keep-nat-eip and --release-nat-eip are for an ecs deployment; an ec2-single one takes --yes, --purge-retained, --purge-secrets and --no-snapshot"
  else
    [ "$LC_NO_SNAPSHOT" = 0 ] || die_usage "--no-snapshot is for an ec2-single deployment"
  fi
else
  need TARGET "what to build: ecs (ECS, several stacks) or ec2-single (one instance running Docker Compose)" ecs valid_target
fi
TARGET="$(ans TARGET)"
# ec2-single hands these URLs to the instance, where they are readable in the stack's parameters
# and the Run Command's. Checked before anything prints them, and never echoed back: the URL
# may hold the credential.
if [ "$TARGET" = ec2-single ]; then
  # The scheme in any case (curl takes HTTPS://), then no userinfo in the authority and no query.
  for u in AF_EC2_INSTALLER_URL AF_EC2_UPDATE_URL AF_DIST_URL_BASE; do
    lv="${!u:-}"; lv="${lv,,}"
    [ -n "$lv" ] || continue
    case "$lv" in https://*|http://*|file://*) ;; *) die_usage "$u is not an https, http or file URL" ;; esac
    auth="${lv#*://}"; auth="${auth%%/*}"
    [[ "$auth" != *@* ]] && [[ "$lv" != *"?"* ]] \
      || die_usage "$u carries credentials (user:password@ or a query string); it would be readable in the stack's parameters and the Run Command's. Use a public URL"
  done
  lv="" auth=""
fi
need REGION "the region to build in" "${AWS_REGION:-${AWS_DEFAULT_REGION:-$profile_region}}" valid_region
if [ "$TARGET" = ec2-single ]; then
  need STACK_PREFIX "stack name (one stack; another one for a second instance)" af-single valid_prefix
else
  need STACK_PREFIX "stack name prefix (another one for a second deployment in this account)" af-ecs valid_prefix
fi
REGION="$(ans REGION)"; PREFIX="$(ans STACK_PREFIX)"; STACK="$PREFIX-ingress"
[ "$TARGET" != ec2-single ] || STACK="$PREFIX"
[ -n "$SUBCMD" ] || [ -z "$(ans PARAMS_DIR)" ] || check_one PARAMS_DIR valid_dir
if [ -n "$(ans MCP_CATALOG)" ]; then
  check_one MCP_CATALOG valid_on_off
  [ "$TARGET" = ecs ] || die_usage "AF_INSTALL_MCP_CATALOG is for an ecs deployment; on ec2-single set AF_MCP_CATALOG in the instance's .env"
fi

# ---- release files ----------------------------------------------------------
mkdir -p "$HOME_DIR/bin"
if [ -n "${AF_ECS_SOURCE:-}" ]; then
  [ -n "$VER" ] || die_usage "AF_ECS_SOURCE needs AF_VERSION (the image tag to run)"
  if [ "$TARGET" = ec2-single ]; then
    [ -f "$AF_ECS_SOURCE/ec2-single/cfn.yaml" ] || die_usage "AF_ECS_SOURCE: no ec2-single/cfn.yaml under $AF_ECS_SOURCE (point it at a deploy/aws directory)"
  else
    [ -x "$AF_ECS_SOURCE/ecs/standup.sh" ] || die_usage "AF_ECS_SOURCE: no ecs/standup.sh under $AF_ECS_SOURCE (point it at a deploy/aws directory)"
  fi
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
  # Reused only for the source it came from: the same version from another AF_DIST_REPO or
  # AF_DIST_URL_BASE is another bundle, and its hosts install from that source.
  SRC_MARK="$HOME_DIR/agent-fleet-$VER/.af-source"
  if [ -x "$AWS_DIR/ecs/standup.sh" ] && [ "$(cat "$SRC_MARK" 2>/dev/null)" = "$BASE" ]; then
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
    printf '%s\n' "$BASE" > "$SRC_MARK"
    say "==> verified and extracted into $HOME_DIR/agent-fleet-$VER"
  fi
fi
ECS="$AWS_DIR/ecs"

# crane is for the ECS image copy; ec2-single pulls its images on the instance.
if [ "$TARGET" = ecs ] && [ -z "$SUBCMD" ] && ! command -v crane >/dev/null 2>&1; then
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
# stack_identity <stack>: its status, ID and last update time from one answer; the ID and the
# time change when it is replaced or when any parameter is, and the status says whether that is
# still going on.
stack_identity() {
  local out
  out="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$1" --query 'Stacks[0].[StackStatus,StackId,LastUpdatedTime]' --output text 2>&1)" \
    || die "cannot read stack $1: $out"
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
    sleep "${AF_STACK_POLL_SEC:-10}"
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
# record_key / record_root: where the rebuild record of $STACK lives, under the name env.sh's
# af_state_dir gives it: pause.sh and teardown.sh look for the record there. The key is the
# profile as given, so a profile name with a slash nests, as it does for capture-env.sh.
record_root() { printf '%s' "${AF_DEPLOY_STATE_DIR:-$HOME/.config/agent-fleet/deploy}"; }
record_key() {
  local key="$PROFILE.$REGION"
  [ "$STACK" = af-ecs-ingress ] || key="$key.$STACK"
  printf '%s' "$key"
}
# capture <force>: record the deployment for teardown and rebuild (capture-env.sh). It is written
# to a directory of its own and moved over the record only when complete: capture-env.sh writes
# in place, and a read that fails part way would leave a record with a file emptied. Until it
# succeeds, a marker makes the next run try again.
# It never stops the run: a failure of any step, the staging included, is a warning, and sets
# CAPTURE_FAILED=1 for a caller that cannot go on without the record (a teardown). Every step is
# checked on its own: wrapping the call in a condition would switch errexit off inside it.
CAPTURE_FAILED=0
capture() {
  local key root real tmp="" why=""
  CAPTURE_FAILED=0
  root="$(record_root)"; key="$(record_key)"; real="$root/$key"
  # A swap cut off between its two moves leaves only the old record, under .old.
  [ -e "$real" ] || [ ! -e "$real.old" ] || mv "$real.old" "$real" 2>/dev/null || true
  if [ "$1" != force ] && [ -e "$real/env" ] && [ ! -e "$CAPTURE_PENDING" ]; then return 0; fi
  : > "$CAPTURE_PENDING" 2>/dev/null || why="cannot write $CAPTURE_PENDING"
  # Staged beside the record, so that publishing it is a rename: a move across file systems is
  # a copy, and one cut off part way would leave a half record under the real name.
  if [ -z "$why" ]; then
    mkdir -p "$root" 2>/dev/null && tmp="$(mktemp -d "$root/.capture.XXXXXX" 2>/dev/null)" || tmp=""
    if [ -z "$tmp" ]; then
      why="cannot stage the record under $root"
    else
      CLEANUP+=("$tmp")
      # The old record goes in first: capture-env.sh carries its AF_DEV_DEPLOY mark over (--force).
      { mkdir -p "$tmp/$key" && { [ ! -e "$real/env" ] || cp "$real/env" "$tmp/$key/env"; }; } 2>/dev/null \
        || why="cannot stage the record under $root"
    fi
  fi
  if [ -n "$why" ]; then
    :
  elif ! AF_DEPLOY_STATE_DIR="$tmp" "$ECS/capture-env.sh" --profile "$PROFILE" --region "$REGION" --stack "$STACK" --force </dev/null >&2; then
    why="capture-env.sh failed"
  else
    why="$(capture_incomplete "$tmp/$key")" || why="the stack could not be read to check the record"
  fi
  # capture-env.sh writes env afresh. A release of the NAT Elastic IP that was chosen and did not
  # finish lives only there (teardown.sh's pending-release): dropping it would turn the next run's
  # "carry on" into a question whose default is to keep.
  # Only a teardown's capture does: a build's record is of a new deployment, whose teardown has
  # chosen nothing yet.
  if [ -z "$why" ] && [ "${2:-}" = keep-pending ] && [ -r "$real/env" ] && grep -qx 'AF_NAT_EIP_FATE=pending-release' "$real/env"; then
    grep '^AF_NAT_EIP_' "$real/env" >> "$tmp/$key/env" || why="cannot carry the pending NAT Elastic IP release into the record"
  fi
  if [ -z "$why" ]; then
    { mkdir -p "${real%/*}" && rm -rf "$real.old" && { [ ! -e "$real" ] || mv "$real" "$real.old"; } && mv "$tmp/$key" "$real" && rm -rf "$real.old" "$CAPTURE_PENDING"; } 2>/dev/null \
      || why="cannot publish the record in $real"
  fi
  if [ -n "$why" ]; then
    CAPTURE_FAILED=1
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
console_summary() {
  local fqdn="$1"
  cat <<SUMMARY

==> Console:      https://$fqdn
    Redirect URI: https://$fqdn/oauth2/callback   (register it with your IdP client if you have not)
    After the first build, sign in as the administrator. In the account menu, open Tenant settings > Operations > Members > Add member.
SUMMARY
}
summary() {
  console_summary "$1"
  cat <<SUMMARY
    Run this script again to continue an interrupted build or, with a newer AF_VERSION, to upgrade.
SUMMARY
}
# put_keys: cookie-secret and master-key under $SSM_PREFIX, generated only when SSM has none.
put_keys() {
  local s t v rc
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
}
# put_client_secret <ssm name> <answer key> <fresh 0|1> <whose> [validator]: the IdP client
# secret. A given one is stored when SSM has none, and compared with SSM when it has one.
# SECRET_PER_BUILD=1 (ec2-single): a replacement goes to a parameter of this build's own,
# <name>.b<time><random> in REPLACED_NAME, written whole before the stack exists and named in its
# parameters. The shared one is never written over: a run that loses the stack name to another,
# or is cut off after the create, cannot leave a deployment with a secret it was not built for.
SECRET_PER_BUILD=0 REPLACED_NAME=""
replace_secret() { # replace_secret <name> <value>
  if [ "$SECRET_PER_BUILD" = 1 ]; then
    REPLACED_NAME="$1.b$(date -u +%Y%m%d%H%M%S)$RANDOM"
    ssm_put "$REPLACED_NAME" "$2" false || die "SSM $REPLACED_NAME exists already; run this script again"
    say "==> stored the new client secret as $REPLACED_NAME (this build reads it from there; $1 is left as it is)"
  else
    ssm_put "$1" "$2" true; say "==> replaced $1"
  fi
}
put_client_secret() {
  local name="$1" key="$2" fresh="$3" where="$4" check="${5:-valid_secret}" given t rc stored
  given="$(ans "$key")"
  t="$(ssm_type "$name")"
  if [ -z "$t" ]; then
    need "$key" "the IdP client secret (not shown)" "" "$check" secret
    given="$(ans "$key")"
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
      replace_secret "$name" "$given"
    fi
    stored=""
  elif [ "$fresh" = 1 ] && [ "$INTERACTIVE" = 1 ]; then
    if ! ask_yes "SSM $name already holds a client secret. Is it the secret of this client?" y; then
      ask "$key" "the IdP client secret (not shown)" "" "$check" secret
      replace_secret "$name" "$(ans "$key")"
    fi
  else
    say "==> SSM $name exists; used as it is (it has to be the secret of $where)"
  fi
  given=""; set_ans "$key" ""
}
# need_zone <fqdn>: the ZONE answer; offered: the public zone of this account whose name is the
# longest suffix of the FQDN.
need_zone() {
  local fqdn="$1" zone="" zname="" zid zn priv zones
  if [ -n "$(ans ZONE)" ]; then check_one ZONE valid_zone; return 0; fi
  # Read first: a failed listing is an error, not "no zone to offer".
  zones="$("${AWS[@]}" route53 list-hosted-zones --query 'HostedZones[].[Id,Name,Config.PrivateZone]' --output text 2>&1)" \
    || die "cannot list the Route 53 hosted zones: $zones"
  while read -r zid zn priv; do
    [ "$priv" = False ] || continue
    zn="${zn%.}"
    case ".$fqdn" in *".$zn") [ "${#zn}" -le "${#zname}" ] || { zone="${zid##*/}"; zname="$zn"; } ;; esac
  done <<< "$zones"
  need ZONE "the Route 53 hosted zone ID for $fqdn${zname:+ (found: $zname)}" "$zone" valid_zone
}
# dns_conflict <fqdn> <zone name, with its trailing dot> <records, one "name<TAB>type" per line>:
# prints the type of a record at <fqdn> that the stack's A record cannot sit beside and returns 0;
# returns 1 when there is none. An A or a CNAME always collides. An NS does only below the zone's
# apex, where it is a delegation that hides the new record. The apex's own NS and SOA, and a TXT,
# MX or AAAA, sit beside an A: a zone's own name is a valid Console name.
dns_conflict() {
  local fqdn="${1,,}" zname="${2,,}" name type
  while read -r name type; do
    [ "${name,,}" = "$fqdn." ] || continue
    case "$type" in
      A|CNAME) printf '%s\n' "$type"; return 0 ;;
      NS) [ "$fqdn." = "$zname" ] || { printf 'NS\n'; return 0; } ;;
    esac
  done <<< "$3"
  return 1
}
STATE_DIR="$HOME_DIR/state"; mkdir -p "$STATE_DIR"
# An upgrade is finished when update.sh exits 0. It moves the ingress stack's ImageTag before
# its last steps, so ImageTag alone would call a half-done upgrade finished on the next run.
UPGRADING="$STATE_DIR/$ACCOUNT-$REGION-$STACK.upgrading"
CAPTURE_PENDING="$STATE_DIR/$ACCOUNT-$REGION-$STACK.capture-pending"

# The helper run_on sends: it runs as root on the instance, after a line of assignments
# (MODE VER BASE UPDATE_URL FLAGS EXPECT). It prints AF-<KEY>=<value> facts and ends with AF-END,
# so a reader can tell a whole answer from one Run Command cut short. Modes:
#   status  the installed version, the Control Plane's image tag and its /healthz on the host
#   boot    run agent-fleet-boot.service again (a first boot that did not finish), then status
#   start   docker compose up -d and wait for /healthz (an upgrade or start that stopped part way)
#   run     the target release's update.sh with FLAGS; its whole output stays in a root-only log
#           on the host, and only the steps, the verdict and the differences between the two
#           release bundles come back: a diff against the host's own files may hold secrets.
#           AF-PLAN names what it ran against; given EXPECT (the dry run's AF-PLAN), the real
#           run stops when that changed since, as the approval was for the dry run's diff.
# Exit 4: no deployment on the data volume yet; 5: the bundle does not match its SHA256SUMS;
# 6: the release has no update.sh; 7: another command of this script holds the host's lock;
# 8: there is no agent-fleet-boot.service (the user data did not run); 9: the plan changed;
# 10: cloud-init is still running, so the service may not be written yet.
# shellcheck disable=SC2016 # the helper's variables expand on the instance
EC2_HELPER='set -u
trap "echo AF-END rc=\$?" EXIT
exec 9>/run/agent-fleet-installer.lock
flock -n 9 || { echo "another agent-fleet command is running on this instance"; exit 7; }
LOGS=/var/lib/agent-fleet/logs
{ mkdir -p "$LOGS" && chmod 700 /var/lib/agent-fleet "$LOGS"; } || { echo "ERROR: cannot make $LOGS"; exit 1; }
# envv KEY: as update.sh reads .env (its envval): an optional indent and export, the last
# assignment, a quoted value unquoted, an unquoted one cut at an inline " #".
q="$(printf "\047")"
envv() {
  local v
  v="$(sed -n -E "s/^[[:space:]]*(export[[:space:]]+)?$1=//p" .env | tail -n 1)"
  v="${v#"${v%%[![:space:]]*}"}"
  case "$v" in
    \"*\"*) v="${v#\"}"; v="${v%%\"*}" ;;
    "$q"*"$q"*) v="${v#"$q"}"; v="${v%%"$q"*}" ;;
    *) v="${v%%[[:space:]]#*}"; v="${v%"${v##*[![:space:]]}"}" ;;
  esac
  printf "%s" "$v"
}
health() {
  local a
  a="$(envv CP_ADDR)"; a="${a:-127.0.0.1:8099}"
  case "$a" in :*|0.0.0.0:*) a="127.0.0.1:${a#*:}" ;; esac
  [ "$(curl -s --max-time 5 "http://$a/healthz" 2>/dev/null)" = ok ]
}
facts() {
  local tag
  echo "AF-CURRENT-VERSION=$(envv VERSION)"
  echo "AF-DOMAIN=$(envv PUBLIC_DOMAIN)"
  tag="$(docker compose ps cp --format "{{.Image}}" 2>/dev/null | head -1)"; echo "AF-CP-TAG=${tag##*:}"
  if health; then echo AF-HEALTH=ok; else echo AF-HEALTH=down; fi
}
# Recreate with the compose files the stack was started with, as update.sh does: a bare up -d
# would drop an overlay. A COMPOSE_FILE set in .env wins (compose reads it there, and an
# exported one would override it with the older list on the container).
cfiles() {
  local id cf
  [ -z "${COMPOSE_FILE:-}" ] && [ -z "$(envv COMPOSE_FILE)" ] || return 0
  id="$(docker compose ps -a -q cp 2>/dev/null | head -1)"; [ -n "$id" ] || return 0
  cf="$(docker inspect -f "{{ index .Config.Labels \"com.docker.compose.project.config_files\" }}" "$id")" || return 1
  case "$cf" in *,*) COMPOSE_FILE="${cf//,/:}"; export COMPOSE_FILE; echo "==> using the compose files the stack was started with: $COMPOSE_FILE" ;; esac
}
enter() {
  [ -f /srv/agent-fleet/current/.env ] || { echo "AF-BOOT=$(systemctl is-active agent-fleet-boot 2>/dev/null)"; return 4; }
  # -P: compose names the project after the directory; through the link it would be "current".
  cd -P /srv/agent-fleet/current
}
case "$MODE" in
  status) enter || exit; facts; exit 0 ;;
  boot)
    # The unit is written by cloud-init: it may still be on its way. Missing once cloud-init is
    # done means the user data failed.
    if ! systemctl cat agent-fleet-boot >/dev/null 2>&1; then
      echo "==> no agent-fleet-boot.service yet; waiting for cloud-init (up to 20 minutes)"
      timeout 1200 cloud-init status --wait >/dev/null 2>&1 || true
      if ! systemctl cat agent-fleet-boot >/dev/null 2>&1; then
        ci="$(cloud-init status 2>/dev/null | sed -n "s/^status: //p")"; echo "AF-CLOUD-INIT=$ci"
        case "$ci" in running|not[[:space:]]started|"") exit 10 ;; esac
        echo "AF-BOOT=missing"; exit 8
      fi
    fi
    if [ "$(systemctl is-active agent-fleet-boot 2>/dev/null)" = activating ]; then
      echo "==> the first boot is still installing; waiting for it"
      while [ "$(systemctl is-active agent-fleet-boot 2>/dev/null)" = activating ]; do sleep 10; done
    else
      echo "==> running agent-fleet-boot.service again"
      systemctl restart agent-fleet-boot || { journalctl -u agent-fleet-boot -n 30 --no-pager | grep -F "[agent-fleet]"; }
    fi
    enter || exit; facts; exit 0 ;;
  start)
    enter || exit
    cfiles || { echo "ERROR: cannot read which compose files the stack was started with (docker inspect failed)"; exit 1; }
    echo "==> docker compose up -d"
    docker compose up -d </dev/null > "$LOGS/start-$(date +%Y%m%d-%H%M%S).log" 2>&1 || { echo "ERROR: docker compose up -d failed"; exit 1; }
    for _ in $(seq 1 60); do health && break; sleep 5; done
    facts; exit 0 ;;
esac
enter || exit
facts
t="$(mktemp -d)"; trap "r=\$?; rm -rf \"$t\"; echo AF-END rc=\$r" EXIT
if [ -n "$UPDATE_URL" ]; then
  curl -fsSL --retry 3 -o "$t/update.sh" "$UPDATE_URL" || { echo "ERROR: cannot fetch update.sh"; exit 1; }
  sum="$(sha256sum < "$t/update.sh")"
else
  b="agent-fleet-$VER.tar.gz"
  curl -fsSL --retry 3 -o "$t/$b" "$BASE/v$VER/$b" && curl -fsSL --retry 3 -o "$t/SHA256SUMS" "$BASE/v$VER/SHA256SUMS" \
    || { echo "ERROR: cannot fetch the $VER bundle from $BASE"; exit 1; }
  ( cd "$t" && grep -E "  $b\$" SHA256SUMS | sha256sum -c - >/dev/null ) || { echo "ERROR: sha256 mismatch on $b"; exit 5; }
  tar xzf "$t/$b" -C "$t" "agent-fleet-$VER/update.sh" 2>/dev/null || { echo "the $VER bundle has no update.sh"; exit 6; }
  mv "$t/agent-fleet-$VER/update.sh" "$t/update.sh" || { echo "ERROR: cannot unpack update.sh"; exit 1; }
  sum="$(sha256sum < "$t/$b")"
fi
# What update.sh reviews: the compose files and .env.example against the bundle, and the keys
# .env sets (their names only; the values are secrets).
plan="$(envv VERSION):$( { cat docker-compose.yml docker-compose.macos.yml Caddyfile .env.example 2>/dev/null
  sed -n -E "s/^[[:space:]]*(export[[:space:]]+)?([A-Za-z_][A-Za-z0-9_]*)=.*/\2/p" .env | sort -u; } | sha256sum | cut -c1-16):${sum:0:16}"
echo "AF-PLAN=$plan"
if [ -n "$EXPECT" ] && [ "$EXPECT" != "$plan" ]; then
  echo "STOP: the installed version, the compose files or the $VER bundle changed since the dry run"; exit 9
fi
# A dry run leaves the host as it was: the new update.sh runs under a name of its own beside the
# one already there (update.sh works on the directory it is in).
case " $FLAGS " in *" --dry-run "*) u=./.af-dryrun-update.sh ;; *) u=./update.sh ;; esac
install -m 0755 "$t/update.sh" "$u" || { echo "ERROR: cannot write $u in $PWD"; exit 1; }
log="$LOGS/update-$VER-$(date +%Y%m%d-%H%M%S).log"
rc=0; AF_VERSION="$VER" AF_DIST_URL_BASE="$BASE" "$u" $FLAGS </dev/null > "$log" 2>&1 || rc=$?
[ "$u" = ./update.sh ] || rm -f "$u"
awk "
  /^(==>|STOP:|ERROR:|    note:|already on)/ { print; show = 0; next }
  /^--- [^ ]+: / { print; show = (\$0 ~ /\\(diff [0-9][0-9.]* -> / || \$0 ~ /key\\(s\\) new in/); next }
  show { print }
" "$log"
echo "AF-LOG=$log"
exit "$rc"'

# ---- pause / resume / teardown ----------------------------------------------
# The bundle's own scripts do the work (the order of the waits and of the deletions lives there);
# this only brings them the bundle, the profile and the stack, and makes the rebuild record that a
# teardown cannot do without.
if [ -n "$SUBCMD" ]; then
  # The scripts of the kind of deployment this is. ec2-single has no rebuild record to make: its
  # teardown snapshots the data volume and keeps its own record of what it deleted.
  if [ "$TARGET" = ec2-single ]; then LCD="$AWS_DIR/ec2-single"; lc_files="pause.sh teardown.sh"
  else LCD="$ECS"; lc_files="pause.sh teardown.sh capture-env.sh"; fi
  for f in $lc_files; do
    [ -x "$LCD/$f" ] || die "agent-fleet $VER has no executable $f; use a newer AF_VERSION"
  done
  # Sourced by the ec2-single scripts, never run.
  [ "$TARGET" != ec2-single ] || [ -r "$LCD/lib.sh" ] || die "agent-fleet $VER has no ec2-single/lib.sh; use a newer AF_VERSION"
  # A bundle from before the NAT Elastic IP choice has no such flags: its teardown.sh stops on an
  # unknown argument. Keeping is what it always did, so the flags are simply not passed; releasing
  # cannot be done by it, and that is said before anything is changed.
  NAT_FLAGS=1
  [ "$TARGET" = ecs ] || NAT_FLAGS=0
  if [ "$TARGET" = ecs ] && [ "$SUBCMD" = teardown ] && ! grep -q -e '--release-nat-eip' "$ECS/teardown.sh"; then
    NAT_FLAGS=0
    [ "$LC_NAT_EIP" != release ] || die_usage "agent-fleet $VER's teardown.sh cannot release the NAT Elastic IP; use a newer AF_VERSION. Nothing was changed"
  fi
  # crane, fetched by an earlier build, tells capture-env.sh and teardown.sh whether the images
  # can still be had from GHCR; without it the answer is always "unknown".
  [ ! -x "$HOME_DIR/bin/crane" ] || command -v crane >/dev/null 2>&1 || { PATH="$HOME_DIR/bin:$PATH"; export PATH; }
  # A teardown that was confirmed leaves this behind until teardown.sh has finished. A run that
  # finds the ingress stack gone carries on only for it: a record alone proves nothing about what
  # is deleted now (another deployment may have been built since, in this account or another).
  TEARDOWN_MARK="$STATE_DIR/$ACCOUNT-$REGION-$STACK.teardown"
  st="$(stack_status "$STACK")"
  # A deletion in flight is waited for: pause.sh and teardown.sh read a stack in DELETE_IN_PROGRESS
  # as live, and one that finishes between their reads would leave them with nothing.
  if [ "$SUBCMD" = teardown ] && [ "$st" = DELETE_IN_PROGRESS ]; then st="$(wait_settled "$STACK")"; fi
  # kind: live (a deployment to read), partial (a deletion that failed, the stacks half gone) or
  # gone (nothing live: an earlier teardown's leftovers).
  case "$st" in
    ""|REVIEW_IN_PROGRESS) kind=gone ;;
    *_IN_PROGRESS) die "$STACK is $st (a deploy or a deletion is still going on AWS); run this again once it settles" ;;
    DELETE_FAILED) kind=partial ;;
    DELETE_COMPLETE) kind=gone ;;
    *) kind=live ;;
  esac
  rec=""; [ "$TARGET" = ec2-single ] || rec="$(record_root)/$(record_key)"
  fqdn=""
  # What the confirmation is about is fixed before anything is shown: the stack as it is now (its
  # ID and last update, read ahead of its FQDN), or that it is gone.
  sid0=""
  if [ "$SUBCMD" = teardown ] && [ "$kind" != gone ]; then
    sid0="$(stack_identity "$STACK")"
    case "${sid0%%[[:space:]]*}" in *_IN_PROGRESS) die "$STACK is ${sid0%%[[:space:]]*} (a deploy started meanwhile); run this again once it settles" ;; esac
  fi
  if [ "$SUBCMD" != teardown ]; then
    case "$kind" in
      gone) die "$STACK does not exist in account $ACCOUNT, $REGION. A deployment that was torn down is built again by running this script without a subcommand" ;;
      partial) die "$STACK is $st; there is nothing to $SUBCMD" ;;
    esac
  fi
  case "$kind" in
    live|partial) fqdn="$(stack_param "$STACK" Fqdn)" ;;
    gone)
      { [ -r "$TEARDOWN_MARK" ] && { [ "$TARGET" = ec2-single ] || [ -r "$rec/params/30-ingress" ]; }; } \
        || die "nothing to tear down: $STACK is ${st:-absent} in account $ACCOUNT, $REGION, and no teardown of it is waiting to be finished here"
      fqdn="$(head -n 1 "$TEARDOWN_MARK")"
      say "==> $STACK is ${st:-gone}; carrying on with the teardown an earlier run began" ;;
  esac
  # Only what the confirmation needs: something to type, in one piece. The stack's own value is
  # taken as it is (a name in punycode, xn--p1ai, is a valid one).
  { [ -n "$fqdn" ] && [[ "$fqdn" != *[[:space:][:cntrl:]]* ]]; } || die "no usable FQDN for $STACK (${fqdn:-none}); nothing was changed"
  say "==> $SUBCMD $fqdn ($STACK) in account $ACCOUNT, region $REGION"

  # The record a rebuild needs. It is missing once CloudShell has reclaimed the home directory;
  # made again here from the live stacks, which also tells pause.sh and teardown.sh where it is. A
  # teardown makes it fresh and stops without one: the parameters are unreadable after the delete.
  # A half-deleted deployment cannot be read again: its earlier record is what there is.
  if [ "$TARGET" = ecs ]; then
    case "$SUBCMD:$kind" in
      pause:live) capture missing ;;
      teardown:live) capture force keep-pending ;;
      teardown:partial|teardown:gone)
        [ -r "$rec/params/30-ingress" ] || die "$STACK is ${st:-gone} and there is no record of it under $rec to carry on from" ;;
    esac
  fi
  [ "$SUBCMD:$CAPTURE_FAILED" != teardown:1 ] \
    || die "the rebuild record could not be made, and the parameters are unreadable once the stacks are gone. Nothing was deleted; fix the error above and run this again"

  cmd=("$LCD/pause.sh" --profile "$PROFILE" --region "$REGION" --stack "$STACK")
  case "$SUBCMD" in
    pause)
      [ "$LC_FAST" = 0 ] || cmd+=(--fast)
      [ "$LC_KEEP_DB" = 0 ] || cmd+=(--keep-db)
      [ "$LC_KEEP_NAT" = 0 ] || cmd+=(--keep-nat) ;;
    resume) cmd+=(--up) ;;
    teardown)
      cmd=("$LCD/teardown.sh" --profile "$PROFILE" --region "$REGION" --stack "$STACK")
      [ "$LC_NO_SNAPSHOT" = 0 ] || cmd+=(--no-snapshot)
      [ "$LC_PURGE_RETAINED" = 0 ] || cmd+=(--purge-retained)
      [ "$LC_PURGE_SECRETS" = 0 ] || cmd+=(--purge-secrets)
      if [ "$NAT_FLAGS" = 1 ]; then
        [ "$LC_NAT_EIP" != keep ] || cmd+=(--keep-nat-eip)
        [ "$LC_NAT_EIP" != release ] || cmd+=(--release-nat-eip)
      fi ;;
  esac

  if [ "$LC_YES" = 1 ] && [ "$SUBCMD" = teardown ]; then
    if have_tty; then
      # The inventory and the plan come first: the warnings in them (an image only ECR still
      # holds) are what the FQDN is typed against. The stack is read before and after: a run of
      # teardown.sh reads its settings afresh, and what it deletes must be what was shown.
      plan_rc=0
      plan_out="$("${cmd[@]}" </dev/null)" || plan_rc=$?
      printf '%s\n' "$plan_out"
      [ "$plan_rc" = 0 ] || { say "==> the plan could not be shown (exit $plan_rc); nothing was deleted"; exit 1; }
      say ""
      if [ "$TARGET" = ec2-single ]; then
        say "This deletes $fqdn ($STACK) in account $ACCOUNT, $REGION: the instance, its address and its DNS record. The data volume is snapshotted first unless --no-snapshot."
      else
        say "This deletes $fqdn ($STACK) in account $ACCOUNT, $REGION, and the contents of every home. It cannot be undone."
      fi
      printf 'Type the FQDN to go on: ' >&2
      if [ "$INTERACTIVE" = 1 ]; then IFS= read -r -u 3 typed || die "no answer on the terminal"
      else IFS= read -r typed < "$TTY" || die "no answer on the terminal"; fi
      [ "$typed" = "$fqdn" ] || die "'$typed' is not $fqdn; nothing was deleted"
      # The plan above names the address. teardown.sh runs with no stdin here, so it cannot ask
      # this itself; keeping is what loses nothing a rebuild wants back, and the answer for no terminal.
      # A release chosen on an earlier run that did not finish is carried on by teardown.sh itself
      # (pending-release in the record): asking again could overwrite it with "keep".
      # teardown.sh says so in its plan, having checked that the choice is for this very deployment
      # (a release chosen for an earlier one built over the same address is not carried on).
      nat_pending=0
      case "$plan_out" in *"the release chosen on the earlier run is carried on"*) nat_pending=1 ;; esac
      if [ "$LC_NAT_EIP" = ask ] && [ "$nat_pending" = 1 ]; then
        say "(the release of the NAT Elastic IP chosen on the earlier run is carried on)"
      elif [ "$LC_NAT_EIP" = ask ] && [ "$NAT_FLAGS" = 1 ]; then
        printf 'Keep the NAT gateway'"'"'s Elastic IP (the egress address), so a rebuild uses it again? [Y/n]: ' >&2
        nat_answer=""
        if [ "$INTERACTIVE" = 1 ]; then IFS= read -r -u 3 nat_answer || die "no answer on the terminal"
        else IFS= read -r nat_answer < "$TTY" || die "no answer on the terminal"; fi
        case "$nat_answer" in n|N|no|NO|No) cmd+=(--release-nat-eip) ;; *) cmd+=(--keep-nat-eip) ;; esac
      fi
    else
      say "(no terminal to ask on: --yes is taken as the confirmation)"
    fi
    # Just before the delete, whatever confirmed it (a typed name, or --yes alone): the stack is the
    # one that was read, and nothing is going on in it. A read that fails stops the run: only an
    # answer that says "does not exist" is a stack that is gone.
    if [ "$kind" = gone ]; then
      now="$(stack_status "$STACK")"
      [ -z "$now" ] || die "$STACK exists again; nothing was deleted. Run this again to see the new plan"
    else
      now="$(stack_identity "$STACK")"
      [ "$now" = "$sid0" ] \
        || die "$STACK changed while you were asked (replaced, updated or deploying); nothing was deleted. Run this again to see the new plan"
    fi
    printf '%s\n' "$fqdn" > "$TEARDOWN_MARK"
  fi
  # ec2-single: the scripts address the stack by the ID shown to the user, so a stack of the same
  # name built meanwhile is refused, and print commands that work in this shell.
  if [ "$TARGET" = ec2-single ]; then
    [ "$SUBCMD" != teardown ] || [ "$kind" = gone ] || cmd+=(--stack-id "$(printf '%s' "$sid0" | cut -f2)")
    AF_AWS_SHOWN="$AWS_SHOWN"; export AF_AWS_SHOWN
  fi
  [ "$LC_YES" = 0 ] || cmd+=(--yes)
  rc=0
  "${cmd[@]}" </dev/null || rc=$?
  if [ "$rc" != 0 ]; then
    say ""
    say "==> $SUBCMD stopped with exit $rc. Run the same command again: it carries on from what AWS holds now."
    exit "$rc"
  fi
  case "$SUBCMD" in
    pause)
      if [ "$LC_YES" = 1 ]; then say "==> paused. Run this script with resume to bring it back."
      else say "(plan only: add --yes to pause)"; fi ;;
    resume) say "==> resumed: https://$fqdn" ;;
    teardown)
      if [ "$LC_YES" = 1 ]; then
        rm -f "$TEARDOWN_MARK"
        if [ "$TARGET" = ec2-single ]; then
          if [ "$LC_NO_SNAPSHOT" = 1 ]; then say "==> torn down. No snapshot was taken (--no-snapshot)."
          else say "==> torn down. The rebuild answers and the snapshot are printed above."; fi
        else
          say "==> torn down. What a rebuild needs is recorded in $rec."
          say "    To build it again, run this script without a subcommand (it asks its questions again), or see \"Rebuild from the record in CloudShell\" in guide/operate/aws-ecs/lifecycle.md."
        fi
      else say "(plan only: add --yes to delete)"; fi ;;
  esac
  exit 0
fi

# ---- ec2-single: one instance running the Docker Compose edition -------------
# One stack (deploy/aws/ec2-single/cfn.yaml). Its first boot installs the release with
# install-compose.sh, reading the secrets from SSM under /agent-fleet/<stack>; a re-run upgrades
# it with the release's compose update.sh, through Run Command (no SSH). The stack is never
# updated: an update can replace the instance (stack-policy.json refuses that).
if [ "$TARGET" = ec2-single ]; then
  CFN="$AWS_DIR/ec2-single/cfn.yaml"; POLICY="$AWS_DIR/ec2-single/stack-policy.json"
  [ -f "$CFN" ] && [ -f "$POLICY" ] \
    || die "agent-fleet $VER predates building ec2-single with this script (no ec2-single/stack-policy.json in its bundle); choose a newer AF_VERSION"
  # update.sh moves release versions (x.y.z) only: an rc could be built and never upgraded.
  [[ "$VER" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "ec2-single installs release versions (x.y.z), not $VER"
  SSM_PREFIX="/agent-fleet/$STACK"
  POLL="${AF_EC2_POLL_SEC:-10}"
  # Both host-side scripts take the release from where this run took it (AF_DIST_REPO and
  # AF_DIST_URL_BASE included), not from their own defaults.
  INSTALLER_URL="${AF_EC2_INSTALLER_URL:-https://raw.githubusercontent.com/$REPO/main/install-compose.sh}"
  CMD_LOG="$STATE_DIR/ec2-single.$REGION.$STACK.commands"

  # ec2_health <fqdn> [tries]: wait until the Console answers ok on its public name, TLS
  # included. A redirect or an error page is not an answer. Given tries, a quiet check.
  ec2_health() {
    local url="${AF_HEALTH_URL:-https://$1/healthz}" i code body
    for i in $(seq 1 "${2:-${AF_EC2_HEALTH_TRIES:-90}}"); do
      body="$(curl -sS --max-time 10 -w '\n%{http_code}' "$url" 2>/dev/null)" || body=""
      code="${body##*$'\n'}"; body="$(printf '%s' "${body%$'\n'*}")"   # $( ) drops a trailing newline
      case "$url" in file://*) code=200 ;; esac   # testing: a file has no status
      [ "$code" = 200 ] && [ "$body" = ok ] && return 0
      [ "$i" != 1 ] || [ -n "${2:-}" ] || say "==> waiting for $url (a first boot installs Docker, pulls the images and gets a certificate: 5-15 minutes)"
      [ "$i" = "${2:-0}" ] || sleep "$POLL"
    done
    return 1
  }
  ec2_instance() {
    local id
    id="$("${AWS[@]}" cloudformation describe-stack-resource --stack-name "$STACK" --logical-resource-id Instance \
      --query StackResourceDetail.PhysicalResourceId --output text 2>&1)" || die "cannot read the instance of $STACK: $id"
    case "$id" in i-*) printf '%s' "$id" ;; *) die "$STACK has no instance ($id)" ;; esac
  }
  # ec2_agent <instance>: wait for its SSM agent to be online (Run Command goes through it).
  ec2_agent() {
    local i ping
    for i in $(seq 1 60); do
      ping="$("${AWS[@]}" ssm describe-instance-information --filters "Key=InstanceIds,Values=$1" \
        --query 'InstanceInformationList[0].PingStatus' --output text 2>&1)" || die "cannot read the SSM state of $1: $ping"
      [ "$ping" != Online ] || return 0
      [ "$i" != 1 ] || say "==> waiting for the SSM agent on $1"
      sleep "$POLL"
    done
    die "the SSM agent on $1 is not online (is the instance running, with the stack's instance profile?)"
  }
  # run_on <instance> <mode> [flags] [expect]: run the helper and wait for it. Sets RUN_RC (its exit
  # code), RUN_OUT (its output) and RUN_WHOLE (1 when the output ends with AF-END, so it was
  # read whole). The command ID is printed and recorded when it is sent: a command whose end
  # this run does not see is still running on the instance.
  run_on() {
    local id="$1" b64 d cid st="" code="" i res
    b64="$(printf 'MODE=%q VER=%q BASE=%q UPDATE_URL=%q FLAGS=%q EXPECT=%q\n%s' \
      "$2" "$VER" "$BASE" "${AF_EC2_UPDATE_URL:-}" "${3:-}" "${4:-}" "$EC2_HELPER" | base64 -w0)"
    d="$(mktemp -d)"; CLEANUP+=("$d")
    # One file per command: two commands never run each other's script. Its $ expand on the instance.
    # shellcheck disable=SC2016
    printf '{"commands":["f=$(mktemp /root/af-installer.XXXXXX) && echo %s | base64 -d > $f && bash $f; rc=$?; rm -f $f; exit $rc"],"executionTimeout":["3600"]}' "$b64" > "$d/p.json"
    cid="$("${AWS[@]}" ssm send-command --instance-ids "$id" --document-name AWS-RunShellScript \
      --comment "agent-fleet $2 $VER" --parameters "file://$d/p.json" --query Command.CommandId --output text 2>&1)" \
      || die "cannot send the command to $id: $cid"
    printf '%s %s %s %s %s\n' "$(date -u +%FT%TZ)" "$id" "$cid" "$2" "${3:-}" >> "$CMD_LOG"
    say "==> Run Command $cid on $id ($2${3:+ $3})"
    for i in $(seq 1 400); do
      sleep "$POLL"
      # Status and exit code from one answer, so they belong to the same moment.
      if ! res="$("${AWS[@]}" ssm get-command-invocation --command-id "$cid" --instance-id "$id" \
            --query '[Status,ResponseCode]' --output text 2>&1)"; then
        case "$res" in *InvocationDoesNotExist*) continue ;; esac
        die "cannot read command $cid: $res"
      fi
      read -r st code <<< "$res"
      case "$st" in Pending|InProgress|Delayed) ;; *) break ;; esac
    done
    case "$st" in
      Success|Failed) ;;
      Pending|InProgress|Delayed|"")
        die "command $cid on $id has not ended. It may still be changing the instance: follow it in the Systems Manager console (Run Command), and run this script again once it has ended" ;;
      *) die "command $cid on $id ended $st (the Systems Manager console, Run Command, has its output)" ;;
    esac
    RUN_OUT="$("${AWS[@]}" ssm get-command-invocation --command-id "$cid" --instance-id "$id" \
      --query StandardOutputContent --output text 2>&1)" || die "cannot read the output of command $cid: $RUN_OUT"
    RUN_RC="$code"; [ "$st" = Success ] || [ "$RUN_RC" != 0 ] || RUN_RC=1
    RUN_WHOLE=0
    [ "$(printf '%s\n' "$RUN_OUT" | grep '^AF-END rc=' | tail -1)" != "AF-END rc=$RUN_RC" ] || RUN_WHOLE=1
    printf '%s\n' "$RUN_OUT" | grep -v '^AF-' >&2 || true
  }
  fact() { printf '%s\n' "$RUN_OUT" | sed -n "s/^AF-$1=//p" | tail -1; }
  # ensure_installed <instance> <fqdn>: status, running the first boot again when it never
  # finished. A deployment that serves another name (a volume restored under a new one) stops.
  ensure_installed() {
    local snap d
    run_on "$1" status
    if [ "$RUN_RC" = 4 ]; then
      say "==> $1 has no deployment on its data volume yet (agent-fleet-boot: $(fact BOOT))"
      run_on "$1" boot
      [ "$RUN_RC" != 10 ] || die "cloud-init on $1 is still $(fact CLOUD-INIT) after 20 minutes, so its agent-fleet-boot.service is not written yet. Run this script again later"
      [ "$RUN_RC" != 8 ] || die "$1 has no agent-fleet-boot.service, and cloud-init is $(fact CLOUD-INIT): its user data did not run to the end. Read /var/log/cloud-init-output.log there ($AWS_SHOWN ssm start-session --target $1), then delete the stack and build it again"
      if [ "$RUN_RC" = 4 ]; then
        snap="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$STACK" \
          --query "Stacks[0].Parameters[?ParameterKey=='DataSnapshotId'].ParameterValue" --output text 2>&1)" \
          || die "cannot read DataSnapshotId of stack $STACK: $snap"
        case "$snap" in snap-*)
          die "the data volume made from $snap has no deployment at /srv/agent-fleet/current, so nothing was started (a restore never installs afresh). Open a shell ($AWS_SHOWN ssm start-session --target $1), link the compose directory (sudo ln -sfn /srv/agent-fleet/agent-fleet-<version> /srv/agent-fleet/current), run sudo systemctl restart agent-fleet-boot, then run this script again" ;;
        esac
      fi
      [ "$RUN_RC" = 0 ] || die "the first boot of $1 did not finish (exit $RUN_RC). Read its log: $AWS_SHOWN ssm start-session --target $1, then sudo journalctl -u agent-fleet-boot"
    fi
    [ "$RUN_RC" != 7 ] || die "another command of this script is running on $1 (an earlier run that lost its session?). Wait for it to end; $CMD_LOG lists the commands sent"
    [ "$RUN_RC" = 0 ] || die "cannot read the state of $1 (exit $RUN_RC)"
    d="$(fact DOMAIN)"
    [ -z "$d" ] || [ "$d" = "$2" ] || die "the deployment on $1 serves $d (PUBLIC_DOMAIN in its .env), not $2. For a restore under a new name: in a shell on it, set PUBLIC_DOMAIN=$2 and PUBLIC_BASE_URL=https://$2 in /srv/agent-fleet/current/.env (sudo), run sudo systemctl restart agent-fleet-boot, register https://$2/oauth2/callback with the IdP client, then run this script again"
  }
  ec2_summary() {
    console_summary "$1"
    cat <<SUMMARY
    A shell on the instance: $AWS_SHOWN ssm start-session --target $2
    Run this script again with a newer AF_VERSION to upgrade.
SUMMARY
  }

  status="$(wait_settled "$STACK")"
  case "$status" in
    ""|REVIEW_IN_PROGRESS) ;;
    CREATE_COMPLETE|UPDATE_COMPLETE|UPDATE_ROLLBACK_COMPLETE)
      fqdn="$(stack_param "$STACK" Fqdn)"
      # The stack name alone does not say which deployment this is: a default name given with
      # another FQDN means a new deployment, never an upgrade of this one.
      [ -z "$(ans FQDN)" ] || [ "$(ans FQDN)" = "$fqdn" ] \
        || die "stack $STACK in $REGION serves $fqdn, not $(ans FQDN). Give another stack name (AF_INSTALL_STACK_PREFIX) for a new deployment"
      id="$(ec2_instance)"
      ec2_agent "$id"
      ensure_installed "$id" "$fqdn"
      cur="$(fact CURRENT-VERSION)"; tag="$(fact CP-TAG)"; health="$(fact HEALTH)"
      [ -n "$cur" ] || die "cannot read the installed version on $id"
      if [ "$cur" = "$VER" ]; then
        # Done only when the Console answers on its public name too: the proxy can be down
        # while the Control Plane answers on the host.
        if [ "$tag" = "$VER" ] && [ "$health" = ok ]; then
          if ec2_health "$fqdn" 1; then
            say "==> $STACK already runs $VER"
            ec2_summary "$fqdn" "$id"; exit 0
          fi
          say "==> $STACK runs $VER on the host, but https://$fqdn/healthz does not answer ok; starting the stack again (the proxy included)"
        else
          # .env names VERSION but the Control Plane is not up on it: an upgrade or a start
          # that stopped part way. Start it; the backup taken before is kept as it is.
          say "==> $STACK has $VER in .env, but its Control Plane is ${tag:+on $tag, }${health:-down}; starting it again"
        fi
        run_on "$id" start
        [ "$RUN_RC" = 0 ] && [ "$(fact CP-TAG)" = "$VER" ] && [ "$(fact HEALTH)" = ok ] \
          || die "the Control Plane on $id did not come up on $VER. Look: $AWS_SHOWN ssm start-session --target $id, then cd -P /srv/agent-fleet/current && sudo docker compose logs cp"
        ec2_health "$fqdn" || die "https://$fqdn/healthz does not answer ok, though the Control Plane does on the host. Look at the proxy ($AWS_SHOWN ssm start-session --target $id, then cd -P /srv/agent-fleet/current && sudo docker compose logs caddy) and the DNS record of $fqdn"
        say "==> $STACK runs $VER"
        ec2_summary "$fqdn" "$id"; exit 0
      fi
      ! ver_gt "$cur" "$VER" || die "$STACK runs $cur, which is newer than $VER; going back means restoring a backup (guide/operate/run/backup-restore.md)"
      say "==> $STACK runs $cur; upgrading to $VER with the release's update.sh (it backs up first)"
      if [ "$(ans YES)" != 1 ]; then
        [ "$INTERACTIVE" = 1 ] || die_usage "AF_INSTALL_YES=1 is required to upgrade without a terminal"
        ask_yes "Upgrade $fqdn from $cur to $VER now?" n || { say "(nothing was changed)"; exit 0; }
      fi
      # The dry run says whether the release changes the compose files; update.sh stops on that
      # (exit 3) until someone has read the differences.
      flags=""
      run_on "$id" run --dry-run
      plan="$(fact PLAN)"
      [ "$RUN_WHOLE" = 1 ] || die "the dry run's answer was not read whole; nothing was changed. Its log is on the instance: $(fact LOG)"
      case "$RUN_RC" in
        0) ;;
        3) say "    the whole output, differences against this host's own files included: sudo cat $(fact LOG) on $id"
           if [ "$(ans BUNDLE_REVIEWED)" != 1 ]; then
             [ "$INTERACTIVE" = 1 ] || die "the $VER bundle changes the files listed above. Read the differences, then run again with AF_INSTALL_BUNDLE_REVIEWED=1"
             ask_yes "The $VER bundle changes the files above. Have you read the differences, and go on?" n || { say "(nothing was changed)"; exit 0; }
           fi
           flags=--bundle-reviewed ;;
        6) die "the $VER release has no update.sh to upgrade with; follow guide/operate/run/upgrade.md on the instance" ;;
        7) die "another command of this script is running on $id; wait for it to end ($CMD_LOG lists the commands sent)" ;;
        *) die "the dry run on $id failed (exit $RUN_RC); its summary is above, the whole log is $(fact LOG) on the instance" ;;
      esac
      # The approval was for the dry run's diff: the real run stops when that changed since.
      run_on "$id" run "$flags" "$plan"
      [ "$RUN_RC" != 9 ] || die "the installed version, the compose files or the $VER bundle on $id changed since the dry run (another upgrade, or an edit on the host); nothing was changed. Run this script again to review it afresh"
      [ "$RUN_RC" = 0 ] || die "update.sh on $id stopped (exit $RUN_RC); its summary is above, the whole log is $(fact LOG) on the instance. Fix the cause and run this script again: it starts the Control Plane again when update.sh had already moved .env to $VER"
      run_on "$id" status
      [ "$RUN_RC" = 0 ] && [ "$(fact CP-TAG)" = "$VER" ] && [ "$(fact HEALTH)" = ok ] \
        || die "update.sh finished, but the Control Plane on $id is not up on $VER; run this script again"
      ec2_health "$fqdn" || die "the upgrade finished but https://$fqdn/healthz does not answer ok"
      say "==> $STACK runs $VER"
      ec2_summary "$fqdn" "$id"; exit 0 ;;
    ROLLBACK_COMPLETE)
      sid="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$STACK" --query 'Stacks[0].StackId' --output text 2>&1)" \
        || die "cannot read stack $STACK: $sid"
      die "$STACK failed to create and was rolled back. Read its events, delete it ($AWS_SHOWN cloudformation delete-stack --stack-name $(printf %q "$sid")) and run this script again" ;;
    *)
      die "$STACK is $status; settle it in the CloudFormation console and run this script again" ;;
  esac

  # The template takes no VPC or subnet: the security group and the instance go into the region's
  # default VPC. Without one the stack rolls back at its first resource, after every question and
  # the confirmation, so it is looked for before either. An account set up with AWS Control Tower
  # has it removed in the regions Control Tower governs.
  dvpc="$("${AWS[@]}" ec2 describe-vpcs --filters Name=is-default,Values=true \
    --query 'Vpcs[0].VpcId' --output text 2>&1)" || die "cannot look for the default VPC of $REGION: $dvpc"
  case "$dvpc" in
    vpc-*) ;;
    *) die "$REGION has no default VPC, and ec2-single builds into it (an account set up with AWS Control Tower has it removed). Create it, which costs nothing:
  $AWS_SHOWN ec2 create-default-vpc
or build in a region that has one, or build ecs, which creates its own VPC. Then run this again" ;;
  esac

  # A first build. The answers become the stack's parameters, so a re-run reads them back
  # from the stack, never from a file. Every answer is checked as install-compose.sh will
  # check it on the instance, before anything is written: a refusal there comes after the
  # stack exists.
  need FQDN "the Console's DNS name, e.g. af.example.com" "" valid_fqdn
  FQDN="$(ans FQDN)"
  need_zone "$FQDN"
  ZONE="$(ans ZONE)"
  zinfo="$("${AWS[@]}" route53 get-hosted-zone --id "$ZONE" --query '[HostedZone.Name,HostedZone.Config.PrivateZone]' --output text 2>&1)" \
    || die "cannot read hosted zone $ZONE: $zinfo"
  read -r zname zpriv <<< "$zinfo"
  [ "$zpriv" = False ] || die "hosted zone $ZONE ($zname) is private; the Console's name has to be in a public zone"
  case ".$FQDN." in *".$zname") ;; *) die "$FQDN is not in the zone $zname" ;; esac
  # A record the stack's own A record cannot sit beside would roll the stack back (dns_conflict).
  # The records of one name are listed together, so the window starts at the name. It holds 100
  # records: a name with more record sets than that (routing policies) is checked only in part.
  recs="$("${AWS[@]}" route53 list-resource-record-sets --hosted-zone-id "$ZONE" --start-record-name "$FQDN" \
    --max-items 100 --query 'ResourceRecordSets[].[Name,Type]' --output text 2>&1)" || die "cannot read the records of $zname: $recs"
  if rtype="$(dns_conflict "$FQDN" "$zname" "$recs")"; then
    [ "$rtype" != NS ] || rtype="NS, a delegation"
    die "$FQDN already has a DNS record ($rtype) in $zname; choose another name"
  fi
  need ADMIN "first administrator's address(es), comma-separated" "" valid_emails
  need ALLOWED "who may sign in: addresses and/or domains, comma-separated" "$(ans ADMIN)" valid_allowed
  admin_covered "$(ans ADMIN)" "$(ans ALLOWED)" || die_usage "AF_INSTALL_ALLOWED: $VMSG"
  need IDP "sign-in provider (google or oidc)" google valid_idp
  idp_params=(IdP="$(ans IDP)")
  if [ "$(ans IDP)" = google ]; then
    need GOOGLE_CLIENT_ID "Google OAuth client ID" "" safe_value
    idp_params+=(GoogleClientId="$(ans GOOGLE_CLIENT_ID)")
    secret_name=google-client-secret secret_key=GOOGLE_CLIENT_SECRET whose="Google client $(ans GOOGLE_CLIENT_ID)"
  else
    # The compose edition names a provider in lower case (AF_OIDC_PROVIDERS=entra).
    need OIDC_ID "OIDC provider id, lower case (entra, okta)" "" valid_compose_oidc_id
    need OIDC_ISSUER "OIDC issuer URL" "" valid_issuer
    need OIDC_CLIENT_ID "OIDC client ID" "" safe_value
    need OIDC_TRUST "trust the issuer's addresses (issuer) or only verified ones (email_verified)" issuer valid_trust
    idp_params+=(OidcId="$(ans OIDC_ID)" OidcIssuer="$(ans OIDC_ISSUER)"
                 OidcClientId="$(ans OIDC_CLIENT_ID)" OidcTrust="$(ans OIDC_TRUST)")
    secret_name=oidc-client-secret secret_key=OIDC_CLIENT_SECRET whose="OIDC client $(ans OIDC_CLIENT_ID)"
  fi
  [ -z "$(ans "$secret_key")" ] || check_one "$secret_key" valid_compose_secret
  need PERSISTENCE "keep the data volume when the stack is deleted (retain) or not (delete)" retain valid_persistence
  need INSTANCE_TYPE "instance type (t3: x86_64, t4g: Graviton/arm64)" t3.large valid_instance_type
  template_offers "$(ans INSTANCE_TYPE)" \
    || die "agent-fleet $VER's template does not offer $(ans INSTANCE_TYPE); choose a newer AF_VERSION, or a t3 type"
  data_size=50 snap="$(ans DATA_SNAPSHOT)"
  if [ -n "$snap" ]; then
    check_one DATA_SNAPSHOT valid_snapshot
    ssize="$("${AWS[@]}" ec2 describe-snapshots --snapshot-ids "$snap" --query 'Snapshots[0].VolumeSize' --output text 2>&1)" \
      || die "cannot read snapshot $snap: $ssize"
    [ "$ssize" -le "$data_size" ] || data_size="$ssize"
  fi

  if [ -n "$snap" ]; then
    # The deployment on the snapshot keeps its own .env and secrets; the first boot starts it,
    # and never installs afresh: the stack gets no Version and no SSM prefix to install from.
    say "==> the data volume comes from $snap: its deployment starts with its own .env (no secrets are written)"
    boot_ver="" boot_ssm=""
  else
    # Generated keys are never overwritten, and a replaced client secret goes to a name of this
    # build's own, so everything is written before the stack exists: a run that loses the name
    # changes nothing of the winner's.
    put_keys
    SECRET_PER_BUILD=1
    put_client_secret "$SSM_PREFIX/$secret_name" "$secret_key" 1 "$whose" valid_compose_secret
    if [ -z "$REPLACED_NAME" ]; then
      # A secret SSM already held was not typed here: check it as the instance will, unprinted.
      stored="$("${AWS[@]}" ssm get-parameter --name "$SSM_PREFIX/$secret_name" --with-decryption --query Parameter.Value --output text 2>&1)" \
        || die "cannot read SSM $SSM_PREFIX/$secret_name"
      valid_compose_secret "$stored" || { stored=""; die "SSM $SSM_PREFIX/$secret_name $VMSG; replace it with AF_INSTALL_$secret_key and AF_INSTALL_REPLACE_SECRET=1"; }
      stored=""
    fi
    boot_ver="$VER" boot_ssm="$SSM_PREFIX"
    idp_params+=(ClientSecretName="$(basename "${REPLACED_NAME:-$secret_name}")")
  fi

  params=(HostedZoneId="$ZONE" Fqdn="$FQDN" Version="$boot_ver" SsmPrefix="$boot_ssm"
          AdminEmails="$(ans ADMIN)" AllowedSignIn="$(ans ALLOWED)" "${idp_params[@]}"
          Persistence="$(ans PERSISTENCE)" InstanceType="$(ans INSTANCE_TYPE)" DataVolumeSizeGb="$data_size"
          DistUrlBase="$BASE" InstallerUrl="$INSTALLER_URL")
  [ -z "$snap" ] || params+=(DataSnapshotId="$snap")
  say "==> plan: stack $STACK in $REGION, $(ans INSTANCE_TYPE), agent-fleet $VER at https://$FQDN"
  say "    data volume: ${data_size} GB${snap:+ from $snap}, Persistence=$(ans PERSISTENCE); secrets: SSM $SSM_PREFIX/*"
  if [ "$(ans YES)" != 1 ]; then
    [ "$INTERACTIVE" = 1 ] || { say "(plan only: set AF_INSTALL_YES=1 to build)"; exit 0; }
    ask_yes "Build $FQDN with agent-fleet $VER now (about 15 minutes)?" n || { say "(nothing was built; run again to continue)"; exit 0; }
  fi
  # create-stack, not deploy: a stack another run made meanwhile is refused, never updated.
  d="$(mktemp -d)"; CLEANUP+=("$d")
  {
    printf '['; sep=""
    for kv in "${params[@]}"; do
      v="${kv#*=}"; v="${v//\\/\\\\}"; v="${v//\"/\\\"}"
      printf '%s{"ParameterKey":"%s","ParameterValue":"%s"}' "$sep" "${kv%%=*}" "$v"; sep=,
    done
    printf ']'
  } > "$d/params.json"
  say "==> creating $STACK"
  # A token per build: a create that AWS accepted is the same create if the CLI sends it again.
  out="$("${AWS[@]}" cloudformation create-stack --stack-name "$STACK" --template-body "file://$CFN" \
    --parameters "file://$d/params.json" --stack-policy-body "file://$POLICY" \
    --client-request-token "agent-fleet-$(date -u +%Y%m%d%H%M%S)-$RANDOM" \
    --capabilities CAPABILITY_IAM CAPABILITY_AUTO_EXPAND --query StackId --output text 2>&1)" || {
    # The answer may be lost after AWS accepted the create (a read timeout): the stack is then
    # ours and reads this build's own secret. That secret is deleted only when the stack is
    # known not to name it; when that cannot be told, it is kept.
    created=0
    if [ -n "$REPLACED_NAME" ]; then
      if owner="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$STACK" \
            --query "Stacks[0].Parameters[?ParameterKey=='ClientSecretName'].ParameterValue" --output text 2>&1)"; then
        if [ "$owner" = "${REPLACED_NAME##*/}" ]; then created=1
        else "${AWS[@]}" ssm delete-parameter --name "$REPLACED_NAME" >/dev/null 2>&1 || true; fi
      else
        case "$owner" in
          *"does not exist"*) "${AWS[@]}" ssm delete-parameter --name "$REPLACED_NAME" >/dev/null 2>&1 || true ;;
          *) die "cannot tell whether $STACK was created ($out); $REPLACED_NAME is kept, as the stack may read it. Run this script again" ;;
        esac
      fi
    fi
    if [ "$created" = 1 ]; then
      say "==> the answer to create-stack was lost, but $STACK was created by this run; following it"
    else
      case "$out" in *AlreadyExistsException*) die "another run created $STACK meanwhile; nothing of yours was written over it. Run this script again to follow that one" ;; esac
      die "cannot create $STACK: $out. If AWS accepted it all the same, a re-run follows the stack"
    fi
  }
  "${AWS[@]}" cloudformation wait stack-create-complete --stack-name "$STACK" \
    || die "$STACK did not create; read its events in the CloudFormation console"
  id="$(ec2_instance)"
  # A restored deployment may serve another name: look at it before waiting on this one.
  if [ -z "$snap" ]; then
    ec2_health "$FQDN" || die "https://$FQDN/healthz does not answer ok yet. Run this script again to keep waiting (it finishes a first boot that stopped), or read the log on $id: $AWS_SHOWN ssm start-session --target $id, then sudo journalctl -u agent-fleet-boot"
  fi
  ec2_agent "$id"
  ensure_installed "$id" "$FQDN"
  [ -z "$snap" ] || ec2_health "$FQDN" || die "https://$FQDN/healthz does not answer ok. Read the log on $id: $AWS_SHOWN ssm start-session --target $id, then sudo journalctl -u agent-fleet-boot"
  cur="$(fact CURRENT-VERSION)"
  say "==> up: https://$FQDN (${cur:-$VER})"
  [ -z "$cur" ] || [ "$cur" = "$VER" ] || say "    the data volume's deployment runs $cur: run this script again to upgrade it to $VER"
  ec2_summary "$FQDN" "$id"
  exit 0
fi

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
    # Test readability first: the shell reports a failed `<` before a trailing `2>/dev/null` takes
    # effect, so a missing marker (the normal case) would print "No such file" on every re-run.
    if [ -r "$UPGRADING" ] && read -r pv pid < "$UPGRADING" && [ "$pid" = "$stack_id" ]; then pending="$pv"; fi
    ! ver_gt "$cur" "$VER" || die "$STACK runs $cur, which is newer than $VER; going back means restoring a backup (guide/operate/run/upgrade.md)"
    if [ "$cur" = "$VER" ] && [ "$pending" != "$VER" ]; then
      say "==> $STACK already runs $VER"
      # The answer reaches update.sh only with an upgrade. A running version that has another value
      # is switched by update.sh itself; never report success with the asked value not applied.
      if [ -n "$(ans MCP_CATALOG)" ]; then
        have_cat="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$STACK" --query "Stacks[0].Parameters[?ParameterKey=='McpCatalog'].ParameterValue" --output text 2>&1)" \
          || die "cannot read McpCatalog of stack $STACK: $have_cat"
        case "$have_cat" in ""|None) have_cat=on ;; esac
        [ "$have_cat" = "$(ans MCP_CATALOG)" ] || die "$STACK runs $VER with McpCatalog=$have_cat; AF_INSTALL_MCP_CATALOG is applied only by an upgrade. To switch it now, run: $(printf 'VERSION=%q ' "$VER")${AWS_SHOWN%%aws --profile*}$(printf '%q --profile %q --region %q --stack %q --mcp-catalog %q' "$ECS/update.sh" "$PROFILE" "$REGION" "$STACK" "$(ans MCP_CATALOG)")"
      fi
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
    # The token goes to a private DOCKER_CONFIG that cleanup removes: `crane auth login` would
    # otherwise leave it in ~/.docker/config.json, valid for 12 hours. The user's own file is
    # copied in so a GHCR login of theirs still works.
    dcfg="$(mktemp -d)"; CLEANUP+=("$dcfg"); chmod 700 "$dcfg"
    [ ! -f "${DOCKER_CONFIG:-$HOME/.docker}/config.json" ] || cp "${DOCKER_CONFIG:-$HOME/.docker}/config.json" "$dcfg/config.json"
    export DOCKER_CONFIG="$dcfg"
    "${AWS[@]}" ecr get-login-password | crane auth login "$ecr" -u AWS --password-stdin
    for img in control-plane workspace; do
      src="ghcr.io/k-k1/agent-fleet/$img"; dst="$ecr/af-$img:$VER"
      ref="$src:$VER"
      if [ "$img" = workspace ] && [ -f "$ECS/env.sh" ]; then
        ref="$(
          # shellcheck disable=SC1091
          . "$ECS/env.sh"
          if declare -F af_ecs_workspace_source >/dev/null; then
            af_ecs_workspace_source "ghcr.io/k-k1/agent-fleet" "$VER"
          else
            printf '%s\n' "$ref"
          fi
        )" || die "cannot select the ECS workspace image for $VER"
      fi
      want="$(crane digest "$ref")" || die "cannot read $ref"
      # ImageNotFoundException is the one answer that means "no such tag".
      if have="$("${AWS[@]}" ecr describe-images --repository-name "af-$img" --image-ids "imageTag=$VER" --query 'imageDetails[0].imageDigest' --output text 2>&1)"; then
        [ "$have" = "$want" ] || die "ECR af-$img:$VER is $have, but the release is $want; it was pushed some other way. Delete that tag, or push the release under it, and run again"
        say "    · af-$img:$VER is already in ECR ($want)"
      else
        case "$have" in *"(ImageNotFoundException) when calling the DescribeImages operation"*) ;; *) die "cannot read ECR af-$img:$VER: $have" ;; esac
        say "    · crane copy $src@$want (resolved from $ref)"
        crane copy "$src@$want" "$dst"
        have="$("${AWS[@]}" ecr describe-images --repository-name "af-$img" --image-ids "imageTag=$VER" --query 'imageDetails[0].imageDigest' --output text)"
        [ "$have" = "$want" ] || die "af-$img:$VER in ECR is $have after the copy, not $want"
      fi
    done
    printf '%s %s\n' "$VER" "$stack_id" > "$UPGRADING"
    # Only when asked: without it update.sh leaves McpCatalog at the stack's value.
    catalog_args=()
    [ -z "$(ans MCP_CATALOG)" ] || catalog_args=(--mcp-catalog "$(ans MCP_CATALOG)")
    VERSION="$VER" "$ECS/update.sh" --profile "$PROFILE" --region "$REGION" --stack "$STACK" ${catalog_args[@]+"${catalog_args[@]}"} </dev/null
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
# set_kv <file> <key> <value>: replace the key's line, or add it.
set_kv() {
  if grep -q "^$2=" "$1"; then
    awk -v k="$2" -v v="$3" 'index($0, k "=") == 1 { print k "=" v; next } { print }' "$1" > "$1.new" && mv "$1.new" "$1"
  else
    printf '%s=%s\n' "$2" "$3" >> "$1"
  fi
}
del_kv() { awk -v k="$2" 'index($0, k "=") != 1' "$1" > "$1.new" && mv "$1.new" "$1"; }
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
    need_zone "$fqdn"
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
    [ -z "$(ans MCP_CATALOG)" ] || set_kv "$p30" McpCatalog "$(ans MCP_CATALOG)"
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
  # The build takes McpCatalog from the directory (unset there is the template's on), so an answer
  # that differs would be dropped without a word: stop, and say which file to change.
  if [ -n "$(ans MCP_CATALOG)" ]; then
    saved="$(pval 30-ingress McpCatalog)"; : "${saved:=on}"
    [ "$(ans MCP_CATALOG)" = "$saved" ] \
      || die "AF_INSTALL_MCP_CATALOG is $(ans MCP_CATALOG), but $PDIR/params/30-ingress has McpCatalog=$saved (no line means on). Set McpCatalog=$(ans MCP_CATALOG) in that file and run again"
  fi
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

# ---- the NAT Elastic IP a teardown kept ---------------------------------------
# 00-network allocates a NAT Elastic IP when NatEipAllocationId is empty, and that address is
# Retain: it outlives the stack. The answers directory this script continues from has it empty, and
# the rebuild record (capture-env.sh's, completed by teardown.sh) is where the kept one is named,
# so without this every rebuild took one more address, left the kept one unattached and billed,
# and changed the egress IP customers allow-list.
# What 00-network is given is decided afresh on every run, from the one source that is true then:
#   - no network stack yet: the record's address, if it is still allocated and unattached;
#   - a network stack: what that stack was built with. standup.sh deploys 00-network again, and an
#     empty value on a stack built with an address would replace its NAT gateway.
# A value the operator put in the answers is theirs and stays; one this function put there is
# recognised by the marker file, which holds the value in the answers and, while a change is under
# way, the one it is changing to (written before the answers are, so a run cut off in between leaves
# nothing that looks like the operator's). An id this function wrote long ago is not remembered: an
# operator who puts it back by hand is the operator.
reuse_nat_eip() {
  local net net_st rec eip="" cur mark row ip="" assoc
  [ -z "$(ans PARAMS_DIR)" ] || return 0     # a directory the operator brought decides for itself
  net=""
  [ ! -r "$PDIR/env" ] || net="$(sed -n 's/^AF_STACK_NETWORK=//p' "$PDIR/env" | tail -1)"
  net="${net%\"}"; net="${net#\"}"; net="${net%\'}"; net="${net#\'}"
  : "${net:=af-ecs-network}"
  # Its own statement: stack_status dies on a read that fails, and inside case "$(...)" that exit
  # status would be dropped and read as "no such stack".
  net_st="$(stack_status "$net")"
  mark="$PDIR/.nat-eip-from-record"
  cur="$(pval 00-network NatEipAllocationId)"
  if [ -n "$cur" ] && ! grep -qxF -- "$cur" "$mark" 2>/dev/null; then return 0; fi
  case "$net_st" in
    ""|REVIEW_IN_PROGRESS|DELETE_COMPLETE)
      rec="$(record_root)/$(record_key)"
      [ ! -r "$rec/params/00-network" ] || eip="$(sed -n 's/^NatEipAllocationId=//p' "$rec/params/00-network" | tail -1)"
      if [ -n "$eip" ]; then
        if ! row="$("${AWS[@]}" ec2 describe-addresses --allocation-ids "$eip" --query 'Addresses[0].[PublicIp,AssociationId]' --output text 2>&1)"; then
          case "$row" in
            *"(InvalidAllocationID.NotFound)"*) say "==> the NAT Elastic IP $eip in the rebuild record has been released: 00-network allocates a new address" ;;
            *) die "cannot read the NAT Elastic IP $eip named in $rec/params/00-network: $row. A rebuild must not pick another address unnoticed: fix the access (ec2:DescribeAddresses), or delete the NatEipAllocationId line there to build with a new one" ;;
          esac
          eip=""
        else
          IFS=$'\t' read -r ip assoc <<< "$(printf '%s\n' "$row" | tail -1)"
          if [ "$assoc" != None ] && [ -n "$assoc" ]; then
            say "==> the NAT Elastic IP $ip ($eip) in the rebuild record is in use ($assoc): 00-network allocates a new address"
            eip=""
          else
            say "==> reusing the NAT Elastic IP $ip ($eip) the last teardown kept: the egress address stays the same"
          fi
        fi
      else
        say "==> no rebuild record names a NAT Elastic IP: 00-network allocates a new address"
      fi ;;
    *)
      eip="$("${AWS[@]}" cloudformation describe-stacks --stack-name "$net" --query "Stacks[0].Parameters[?ParameterKey=='NatEipAllocationId'].ParameterValue" --output text 2>&1)" \
        || die "cannot read NatEipAllocationId of stack $net: $eip"
      case "$eip" in None) eip="" ;; esac ;;
  esac
  # The marker is replaced whole and only when it was written in full: a marker cut short would make
  # an id this function wrote look like the operator's, and a stale one would be handed to CloudFormation.
  mark_write() {
    local v
    : > "$mark.new" || return 1
    for v in "$@"; do
      [ -z "$v" ] || printf '%s\n' "$v" >> "$mark.new" || return 1
    done
    mv -f "$mark.new" "$mark"
  }
  if [ "$eip" != "$cur" ]; then
    mark_write "$cur" "$eip" || die "cannot write $mark; nothing was changed"
    set_kv "$PDIR/params/00-network" NatEipAllocationId "$eip"
  fi
  # Settled: the marker names what the answers hold now, and only that.
  if [ -n "$eip" ]; then mark_write "$eip" || die "cannot write $mark"; else rm -f "$mark"; fi
}
reuse_nat_eip

# ---- the secrets SSM has to hold before the build ---------------------------
put_keys
if grep -q '^GoogleClientId=.' "$PDIR/params/30-ingress"; then
  put_client_secret "$SSM_PREFIX/google-client-secret" GOOGLE_CLIENT_SECRET "$FRESH" "the client in $PDIR"
elif grep -q '^OidcClientId=.' "$PDIR/params/30-ingress"; then
  put_client_secret "$SSM_PREFIX/oidc-client-secret" OIDC_CLIENT_SECRET "$FRESH" "the client in $PDIR"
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
