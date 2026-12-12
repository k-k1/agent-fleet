#!/usr/bin/env bash
# Agent Fleet — installer for the Docker Compose edition (docs/log/35 §35.4.2).
#
#   curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-compose.sh | bash
#
# It downloads the latest (or AF_VERSION-pinned) compose bundle, verifies it against
# the release's SHA256SUMS, extracts it into ./agent-fleet-<v>/, pulls the images
# from the registry (ADR 0037), then writes .env from a handful of answers: it
# generates AF_MASTER_KEY and AF_COOKIE_SECRET, looks up DOCKER_GID, creates DATA_DIR
# owned by uid 1000 and, if you say so, runs `docker compose up -d` and waits for
# /healthz. An existing .env is never touched, so re-running is safe.
#
# Answers come from the terminal (/dev/tty, so `curl | bash` can ask), or from the
# AF_INSTALL_* variables below, or from a file of AF_INSTALL_*=value lines
# (AF_INSTALL_ANSWERS). As soon as one answer is given by variable or file, even an empty
# one, the run never prompts: a missing, empty required or invalid answer is an error
# (exit 2) raised before any network access. With no answer and no terminal only the
# bundle is fetched, as before.
#
# env, fetch:
#   AF_VERSION        version to install (default: latest release)
#   AF_DEST           directory to extract into (default: current directory)
#   AF_DIST_REPO      distribution repo (default k-k1/agent-fleet-dist)
#   AF_DIST_URL_BASE  override the download URL base (for testing/mirrors;
#                     requires AF_VERSION)
#   AF_SKIP_PULL=1    do not `docker compose pull` after extracting (images are
#                     pulled by `docker compose up` anyway)
#   AF_SKIP_CONFIG=1  fetch only: do not write .env (macOS never does either)
#   AF_OS             uname -s value (default: this machine's; for testing)
# env, answers (the .env key each one fills is in brackets):
#   AF_INSTALL_ANSWERS        file of AF_INSTALL_*=value lines (read, never sourced;
#                             a variable already set wins over the file)
#   AF_INSTALL_DOMAIN         required. The Console's DNS name [PUBLIC_DOMAIN, PUBLIC_BASE_URL]
#   AF_INSTALL_TLS            caddy (default) | external (proxy or tunnel) [COMPOSE_PROFILES]
#   AF_INSTALL_IDP            required. google | oidc | none (none: add the IdP to .env by hand)
#   AF_INSTALL_GOOGLE_CLIENT_ID, AF_INSTALL_GOOGLE_CLIENT_SECRET
#                             google [GOOGLE_OAUTH_CLIENT_ID, GOOGLE_OAUTH_CLIENT_SECRET]
#   AF_INSTALL_OIDC_ID        oidc: a short lowercase name, e.g. entra [AF_OIDC_PROVIDERS]
#   AF_INSTALL_OIDC_ISSUER, AF_INSTALL_OIDC_CLIENT_ID, AF_INSTALL_OIDC_CLIENT_SECRET
#                             oidc [AF_OIDC_<ID>_ISSUER, _CLIENT_ID, _CLIENT_SECRET]
#   AF_INSTALL_OIDC_TRUST     oidc: email_verified | issuer [AF_OIDC_<ID>_TRUST]
#   AF_INSTALL_ADMIN          required. First administrator(s), comma-separated [SUPER_ADMIN_EMAILS]
#   AF_INSTALL_ALLOWED        who may sign in: comma-separated addresses, or domains
#                             written example.com or @example.com (default: the
#                             administrator addresses) [AF_OAUTH_ALLOWED_EMAILS / _DOMAINS]
#   AF_INSTALL_PROVISION      invite (default) | auto [AF_PROVISION]
#   AF_INSTALL_DATA_DIR       plain absolute path, not under /tmp (default: the .env.example
#                             value) [DATA_DIR]
#   AF_INSTALL_DOCKER_GID     default: the host docker group, else the socket's group [DOCKER_GID]
#   AF_INSTALL_MASTER_KEY, AF_INSTALL_COOKIE_SECRET
#                             default: generated (32 random bytes, base64). The generated
#                             master key is printed once. [AF_MASTER_KEY, AF_COOKIE_SECRET]
#   AF_INSTALL_UP             1: run `docker compose up -d` and wait for /healthz
#                             (default 0; ignored with IDP=none, when DATA_DIR could not be
#                             created, and when .env already exists)
#   AF_INSTALL_HEALTH_TIMEOUT seconds to wait for /healthz (default 120)
#   AF_TTY, AF_HEALTH_URL     read prompts from this path / probe this URL (for testing)
# shellcheck disable=SC2329 # the valid_* checks are called through a variable (ask, check_one)
set -euo pipefail

REPO="${AF_DIST_REPO:-k-k1/agent-fleet-dist}"
DEFAULT_BASE="https://github.com/$REPO/releases/download"
BASE="${AF_DIST_URL_BASE:-$DEFAULT_BASE}"
DEST="${AF_DEST:-$PWD}"
VER="${AF_VERSION:-}"
PULL_IMAGES="${AF_SKIP_PULL:+0}"; PULL_IMAGES="${PULL_IMAGES:-1}"

die() { echo "ERROR: $*" >&2; exit 1; }

OS="${AF_OS:-$(uname -s)}"
case "$OS" in
  Linux) ;;
  # Checked with colima, OrbStack and Docker Desktop (#2961). It needs the overlay.
  Darwin) echo "NOTE: on macOS, follow the guide page guide/operate/compose/macos.md (single user, Apple Silicon)" >&2 ;;
  *) die "the Compose edition runs on a Linux Docker host or a Mac with Apple Silicon" ;;
esac
command -v docker >/dev/null 2>&1 \
  || die "docker is not installed (need Docker Engine + the compose plugin)"
docker compose version >/dev/null 2>&1 </dev/null \
  || echo "WARNING: 'docker compose' (v2 plugin) not found — install it before 'docker compose up'" >&2

fetch() { # fetch <url> <out>
  if command -v curl >/dev/null 2>&1; then
    curl -fSL -o "$2" "$1"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$2" "$1"
  else
    die "neither curl nor wget is available"
  fi
}

# ---- answers -> .env ---------------------------------------------------------
# bash 3.2 (macOS) compatible: no associative arrays, no ${v,,}.
INSTALL_KEYS="DOMAIN TLS IDP GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET OIDC_ID OIDC_ISSUER OIDC_CLIENT_ID OIDC_CLIENT_SECRET OIDC_TRUST ADMIN ALLOWED PROVISION DATA_DIR DOCKER_GID MASTER_KEY COOKIE_SECRET UP HEALTH_TIMEOUT"
TTY="${AF_TTY:-/dev/tty}"
VMSG=""

die_usage() { echo "ERROR: $*" >&2; exit 2; }
say() { printf '%s\n' "$*" >&2; }
have_tty() { ( : < "$TTY" ) 2>/dev/null; }
ans() { local v="AF_INSTALL_$1"; printf '%s' "${!v:-}"; } # ans <KEY>: the answer given so far
set_ans() { printf -v "AF_INSTALL_$1" '%s' "$2"; }

# The answers file is parsed line by line, never sourced: it may sit next to secrets.
load_answers_file() {
  local f="$1" line k v
  [ -r "$f" ] || die_usage "AF_INSTALL_ANSWERS: cannot read $f"
  while IFS= read -r line || [ -n "$line" ]; do
    line="${line%$'\r'}"
    case "$line" in
      AF_INSTALL_[A-Z_]*=*) k="${line%%=*}"; v="${line#*=}" ;;
      *) continue ;;
    esac
    case "$v" in
      \"*\") v="${v#\"}"; v="${v%\"}" ;;
      \'*\') v="${v#\'}"; v="${v%\'}" ;;
    esac
    case " $INSTALL_KEYS " in
      *" ${k#AF_INSTALL_} "*) ;;
      *) die_usage "$f: unknown answer $k" ;;
    esac
    # a variable that is set (even empty) wins over the file
    [ -n "${!k+x}" ] || set_ans "${k#AF_INSTALL_}" "$v"
  done < "$f"
}

# Set counts, not non-empty: a caller whose variable expanded to nothing must get an error,
# not a prompt or a run that only fetches.
any_answer_given() {
  local k v
  for k in $INSTALL_KEYS; do # the wait time is a tuning knob, not an answer
    v="AF_INSTALL_$k"
    [ "$k" = HEALTH_TIMEOUT ] || [ -z "${!v+x}" ] || return 0
  done
  return 1
}

# Values land in an env file that docker compose interpolates, so refuse what would
# need quoting instead of guessing how compose reads it.
safe_value() {
  case "$1" in
    "") VMSG="must not be empty"; return 1 ;;
    *[[:space:]]*|*\$*|*\"*|*\'*|*\\*|*\`*)
      VMSG="must not contain spaces, quotes, \$ or backslashes (put such a value in .env by hand)"; return 1 ;;
  esac
}
valid_domain() {
  local re='^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?\.[A-Za-z]{2,}$'
  [[ "$1" =~ $re ]] || { VMSG="must be a DNS name such as af.example.com"; return 1; }
}
valid_email() {
  local re='^[^@[:space:],]+@[^@[:space:],]+\.[^@[:space:],]+$'
  [[ "$1" =~ $re ]] && safe_value "$1"
}
valid_emails() { # comma-separated addresses
  local e rest="$1"
  [ -n "$rest" ] || { VMSG="must not be empty"; return 1; }
  while [ -n "$rest" ]; do
    e="${rest%%,*}"
    case "$rest" in *,*) rest="${rest#*,}" ;; *) rest="" ;; esac
    valid_email "$e" || { VMSG="'$e' is not an email address"; return 1; }
  done
}
valid_allowed() { # addresses and/or domains (example.com, @example.com)
  local e rest="$1" dre='^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?\.[A-Za-z]{2,}$'
  [ -n "$rest" ] || { VMSG="must not be empty"; return 1; }
  while [ -n "$rest" ]; do
    e="${rest%%,*}"
    case "$rest" in *,*) rest="${rest#*,}" ;; *) rest="" ;; esac
    case "$e" in
      @*) [[ "${e#@}" =~ $dre ]] || { VMSG="'$e' is not a domain"; return 1; } ;;
      *@*) valid_email "$e" || { VMSG="'$e' is not an email address"; return 1; } ;;
      *) [[ "$e" =~ $dre ]] || { VMSG="'$e' is neither an email address nor a domain"; return 1; } ;;
    esac
  done
}
# admin_allowed <admins> <allowed>: every administrator is let in by an address or domain
# of the allow list. Without it the first administrator cannot sign in on a new install.
# The whole address compares case-insensitively because the Control Plane lower-cases
# sign-in addresses; if that rule changes, change this with it. nocasematch also folds
# non-ASCII letters (under a UTF-8 locale), which tr does not.
admin_allowed() {
  local a rest allowed dom
  rest="$1"; allowed=",$2,"
  shopt -s nocasematch
  while [ -n "$rest" ]; do
    a="${rest%%,*}"
    case "$rest" in *,*) rest="${rest#*,}" ;; *) rest="" ;; esac
    dom="${a#*@}"
    case "$allowed" in
      *",$a,"*|*",@$dom,"*|*",$dom,"*) ;;
      *) VMSG="the administrator $a is not covered by the sign-in list (add the address or @${dom})"
        shopt -u nocasematch; return 1 ;;
    esac
  done
  shopt -u nocasematch
}
valid_secs() { # 1..3600, read as decimal (a leading 0 is not octal)
  case "$1" in ""|*[!0-9]*) VMSG="must be a number of seconds (1-3600)"; return 1 ;; esac
  if [ "${#1}" -gt 4 ] || [ $((10#$1)) -lt 1 ] || [ $((10#$1)) -gt 3600 ]; then
    VMSG="must be a number of seconds (1-3600)"; return 1
  fi
}
# key_stats <value>: "<bytes> <minimum> <distinct bytes>" of the key material, read as the
# Control Plane reads it (control-plane/internal/keycheck, change them together): hex first,
# else base64 (standard or URL alphabet, padded or not), else the text itself. The value
# goes through the environment so that it never shows in a process list.
key_stats() {
  V="$1" LC_ALL=C awk '
    BEGIN {
      s = ENVIRON["V"]; n = length(s)
      body = s; sub(/=+$/, "", body); m = length(body); pad = n - m
      digits = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
      need = 32
      if (n % 2 == 0 && s !~ /[^0-9A-Fa-f]/) {
        for (i = 1; i < n; i += 2) b[++len] = tolower(substr(s, i, 2))
      } else if ((body !~ /[^A-Za-z0-9+\/]/ || body !~ /[^A-Za-z0-9_-]/) &&
                 (pad ? n % 4 == 0 && pad <= 2 : m % 4 != 1)) {
        for (i = 1; i <= m; i++) {
          c = substr(body, i, 1)
          x = index(digits, c) - 1
          if (x < 0) x = (c == "+" || c == "-") ? 62 : 63
          acc = acc * 64 + x; bits += 6
          if (bits >= 8) { bits -= 8; d = 2 ^ bits; b[++len] = int(acc / d); acc = acc % d }
        }
      } else {
        for (i = 1; i <= n; i++) b[++len] = substr(s, i, 1)
        need = 43
      }
      for (i = 1; i <= len; i++) if (!(b[i] in seen)) { seen[b[i]] = 1; distinct++ }
      print len + 0, need, distinct + 0
    }'
}
# The Control Plane refuses to start (AUTH other than dev) on a key under 32 bytes (43
# characters when it is neither hex nor base64) or with fewer than 8 distinct bytes.
valid_secret_key() {
  local stats len need distinct
  safe_value "$1" || return 1
  stats="$(key_stats "$1")" || stats=""
  read -r len need distinct <<< "$stats" || true
  [ -n "$distinct" ] || { VMSG="could not be checked (awk failed)"; return 1; }
  [ "$len" -ge "$need" ] || { VMSG="must be at least 32 bytes (43+ base64 characters or 64+ hex digits: head -c 32 /dev/urandom | base64)"; return 1; }
  [ "$distinct" -ge 8 ] || { VMSG="is a repeated pattern"; return 1; }
}
valid_idp() { case "$1" in google|oidc|none) ;; *) VMSG="choose google, oidc or none"; return 1 ;; esac; }
valid_oidc_id() {
  local re='^[a-z][a-z0-9]*$'
  [[ "$1" =~ $re ]] || { VMSG="use lowercase letters and digits, starting with a letter (e.g. entra)"; return 1; }
}
valid_trust() { case "$1" in email_verified|issuer) ;; *) VMSG="choose email_verified or issuer"; return 1 ;; esac; }
valid_issuer() { safe_value "$1" || return 1; case "$1" in https://*) ;; *) VMSG="must start with https://"; return 1 ;; esac; }
valid_provision() { case "$1" in invite|auto) ;; *) VMSG="choose invite or auto"; return 1 ;; esac; }
valid_gid() { case "$1" in ""|*[!0-9]*) VMSG="must be a number"; return 1 ;; esac; }
valid_flag() { case "$1" in 0|1) ;; *) VMSG="must be 0 or 1"; return 1 ;; esac; }
valid_data_dir() {
  local real d tail
  safe_value "$1" || return 1
  case "$1" in
    *..*|*:*|*//*|*/./*|*/.) VMSG="must be a plain absolute path (no .., ':' or empty components)"; return 1 ;;
    /tmp|/tmp/*) VMSG="must not be under /tmp (it is wiped on reboot)"; return 1 ;;
    /) VMSG="must not be the root directory"; return 1 ;;
    /*) ;;
    *) VMSG="must be an absolute path"; return 1 ;;
  esac
  # a symlink on the way must not lead into /tmp or the root either
  # Resolve the deepest directory that exists (the part still to be created holds no
  # symlinks), then add the rest back. A failure to resolve is a refusal.
  d="$1"; tail=""
  while [ ! -d "$d" ]; do tail="/$(basename "$d")$tail"; d="$(dirname "$d")"; done
  real="$(cd -P "$d" 2>/dev/null && pwd -P)" || real=""
  [ -n "$real" ] || { VMSG="cannot be resolved"; return 1; }
  [ "$real" != / ] || real=""
  real="$real$tail"
  case "$real" in
    ""|/tmp|/tmp/*) VMSG="resolves to ${real:-/}, which is not a place for data"; return 1 ;;
  esac
}

check_one() { # check_one <KEY> <validator>: validate a given answer
  local v; v="$(ans "$1")"
  "$2" "$v" || die_usage "AF_INSTALL_$1: $VMSG"
}
valid_tls() {
  case "$1" in caddy|external) return 0 ;; esac
  VMSG="choose caddy or external"
  return 1
}
check_env_answers() {
  local idp k allowed
  [ -n "$(ans DOMAIN)" ] || die_usage "AF_INSTALL_DOMAIN is required (the Console's DNS name)"
  check_one DOMAIN valid_domain
  [ -z "$(ans TLS)" ] || check_one TLS valid_tls
  idp="$(ans IDP)"
  [ -n "$idp" ] || die_usage "AF_INSTALL_IDP is required (google, oidc or none)"
  check_one IDP valid_idp
  case "$idp" in
    google)
      for k in GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET; do
        [ -n "$(ans "$k")" ] || die_usage "AF_INSTALL_$k is required with AF_INSTALL_IDP=google"
        check_one "$k" safe_value
      done ;;
    oidc)
      for k in OIDC_ID OIDC_ISSUER OIDC_CLIENT_ID OIDC_CLIENT_SECRET OIDC_TRUST; do
        [ -n "$(ans "$k")" ] || die_usage "AF_INSTALL_$k is required with AF_INSTALL_IDP=oidc"
      done
      check_one OIDC_ID valid_oidc_id
      check_one OIDC_ISSUER valid_issuer
      check_one OIDC_CLIENT_ID safe_value
      check_one OIDC_CLIENT_SECRET safe_value
      check_one OIDC_TRUST valid_trust ;;
  esac
  [ -n "$(ans ADMIN)" ] || die_usage "AF_INSTALL_ADMIN is required (the first administrator's address)"
  check_one ADMIN valid_emails
  [ -z "$(ans ALLOWED)" ] || check_one ALLOWED valid_allowed
  allowed="$(ans ALLOWED)"; [ -n "$allowed" ] || allowed="$(ans ADMIN)"
  admin_allowed "$(ans ADMIN)" "$allowed" || die_usage "AF_INSTALL_ALLOWED: $VMSG"
  [ -z "$(ans PROVISION)" ] || check_one PROVISION valid_provision
  [ -z "$(ans DATA_DIR)" ] || check_one DATA_DIR valid_data_dir
  [ -z "$(ans DOCKER_GID)" ] || check_one DOCKER_GID valid_gid
  [ -z "$(ans MASTER_KEY)" ] || check_one MASTER_KEY valid_secret_key
  [ -z "$(ans COOKIE_SECRET)" ] || check_one COOKIE_SECRET valid_secret_key
  [ -z "$(ans HEALTH_TIMEOUT)" ] || check_one HEALTH_TIMEOUT valid_secs
  [ -z "$(ans UP)" ] || check_one UP valid_flag
  return 0
}

# ask <KEY> <prompt> <default> <validator> [secret]: prompt on the terminal until the answer is valid.
ask() {
  local key="$1" prompt="$2" def="$3" check="$4" secret="${5:-}" a
  while :; do
    if [ -n "$def" ]; then printf '%s [%s]: ' "$prompt" "$def" >&2; else printf '%s: ' "$prompt" >&2; fi
    if [ "$secret" = secret ]; then
      IFS= read -rs -u 3 a || die "no answer on the terminal"
      printf '\n' >&2
    else
      IFS= read -r -u 3 a || die "no answer on the terminal"
    fi
    a="${a:-$def}"
    if "$check" "$a"; then set_ans "$key" "$a"; return 0; fi
    say "  $VMSG"
  done
}
ask_yes() { # ask_yes <prompt> <default y|n>: 0 for yes
  local a
  printf '%s [%s]: ' "$1" "$2" >&2
  IFS= read -r -u 3 a || die "no answer on the terminal"
  case "${a:-$2}" in y|Y|yes|YES) return 0 ;; *) return 1 ;; esac
}

ask_answers() {
  local def
  say ""
  say "A few questions to write .env (Enter keeps the value in brackets)."
  ask DOMAIN "Console's DNS name" "" valid_domain
  ask TLS "Where should HTTPS terminate: caddy (bundled) or external (proxy or tunnel)?" caddy valid_tls
  if [ "$(ans TLS)" = caddy ]; then
    say "  For Let's Encrypt, point the domain's A/AAAA record at this host."
  fi
  say "  Register this redirect URI at your IdP: https://$(ans DOMAIN)/oauth2/callback"
  ask IDP "Sign-in provider: google, oidc (Entra ID, Okta, Keycloak, ...) or none" google valid_idp
  case "$(ans IDP)" in
    google)
      ask GOOGLE_CLIENT_ID "Google OAuth client ID" "" safe_value
      ask GOOGLE_CLIENT_SECRET "Google OAuth client secret (not echoed)" "" safe_value secret ;;
    oidc)
      ask OIDC_ID "Short name for this IdP (lowercase)" entra valid_oidc_id
      ask OIDC_ISSUER "Issuer URL" "" valid_issuer
      ask OIDC_CLIENT_ID "Client ID" "" safe_value
      ask OIDC_CLIENT_SECRET "Client secret (not echoed)" "" safe_value secret
      ask OIDC_TRUST "Trust the email by email_verified or issuer (Entra ID: issuer)" email_verified valid_trust ;;
  esac
  ask ADMIN "First administrator's email (comma-separated for more)" "" valid_emails
  def="$(ans ADMIN)"
  while :; do
    ask ALLOWED "Who may sign in: addresses or domains, comma-separated" "$def" valid_allowed
    admin_allowed "$(ans ADMIN)" "$(ans ALLOWED)" && break
    say "  $VMSG"
  done
  ask PROVISION "Anyone else: invite (admin adds them) or auto" invite valid_provision
  def="$(sed -n 's/^DATA_DIR=//p' "$TARGET/.env.example" | head -1)"
  ask DATA_DIR "Data directory (absolute path; hard to change later)" "$def" valid_data_dir
}

# set_kv <file> <KEY> <VALUE>: the first "KEY=" or "#KEY=" line becomes KEY=VALUE (the
# comments around it stay); a key the template does not have is appended.
set_kv() {
  K="$2" V="$3" awk '
    BEGIN { k = ENVIRON["K"]; v = ENVIRON["V"]; done = 0 }
    !done && ($0 ~ ("^#?" k "=")) { print k "=" v; done = 1; next }
    { print }
    END { if (!done) print k "=" v }
  ' "$1" > "$1.new" && mv "$1.new" "$1"
}

# A secret is only ever stored after it was generated successfully and is long enough.
gen_secret() { # gen_secret <KEY>
  local v
  v="$(head -c 32 /dev/urandom | base64 | tr -d '\n')" || v=""
  valid_secret_key "$v" || die "could not generate $1 (head/base64 failed): $VMSG"
  set_ans "$1" "$v"
}

default_docker_gid() {
  local g=""
  g="$(getent group docker 2>/dev/null | cut -d: -f3)" || g=""
  [ -n "$g" ] || g="$(stat -c %g /var/run/docker.sock 2>/dev/null)" || g=""
  printf '%s' "$g"
}

# DATA_DIR must be writable by uid 1000, the user the CP runs as. sudo is asked
# for only when the plain mkdir/chown cannot do it.
make_data_dir() {
  local d="$1" sudo_cmd="sudo"
  if mkdir -p "$d" 2>/dev/null && chown 1000:1000 "$d" 2>/dev/null; then return 0; fi
  command -v sudo >/dev/null 2>&1 || return 1
  [ "$INTERACTIVE" = 1 ] || sudo_cmd="sudo -n"
  say "==> creating $d with sudo (owner 1000:1000)"
  # shellcheck disable=SC2086 # sudo_cmd is "sudo" or "sudo -n"
  $sudo_cmd mkdir -p "$d" && $sudo_cmd chown 1000:1000 "$d"
}

probe() { # probe <url> <seconds>: print the body, quietly; a failed or timed-out request fails
  if command -v curl >/dev/null 2>&1; then curl -fsS -m "$2" "$1" 2>/dev/null
  else wget -qO- -T "$2" -t 1 "$1" 2>/dev/null; fi
}

# Write $TARGET/.env from the answers. Never overwrites: the final write is O_EXCL.
write_env() {
  local f idp id uid_key dom allowed allowed_dom="" allowed_mail="" e rest
  local provision gid data
  # Built beside its destination (same filesystem, mode 600 from the first byte), then
  # published with a hard link: it fails when .env exists and never leaves a half-written
  # .env behind, whatever interrupts the build.
  ENV_DIR="$(mktemp -d "$TARGET/.env.XXXXXX")" || die "cannot create a work directory in $TARGET"
  trap 'rm -rf "$TMP" "${ENV_DIR:-}"' EXIT
  f="$ENV_DIR/env"
  umask 077 # every file below holds secrets: set_kv's rewrites stay mode 600 too
  cp "$TARGET/.env.example" "$f"
  MASTER_GENERATED=0
  [ -n "$(ans MASTER_KEY)" ] || { gen_secret MASTER_KEY; MASTER_GENERATED=1; }
  [ -n "$(ans COOKIE_SECRET)" ] || gen_secret COOKIE_SECRET
  dom="$(ans DOMAIN)"
  set_kv "$f" PUBLIC_DOMAIN "$dom"
  set_kv "$f" PUBLIC_BASE_URL "https://$dom"
  set_kv "$f" COMPOSE_PROFILES "$TLS_PROFILE"
  set_kv "$f" AF_MASTER_KEY "$(ans MASTER_KEY)"
  set_kv "$f" AF_COOKIE_SECRET "$(ans COOKIE_SECRET)"
  gid="$(ans DOCKER_GID)"; [ -n "$gid" ] || gid="$(default_docker_gid)"
  if [ -n "$gid" ]; then set_kv "$f" DOCKER_GID "$gid"
  else say "WARNING: could not find the docker group — set DOCKER_GID in .env (getent group docker | cut -d: -f3)"; fi
  data="$(ans DATA_DIR)"; [ -n "$data" ] || data="$(sed -n 's/^DATA_DIR=//p' "$f" | head -1)"
  # the template's own default gets the same checks as an answer (nothing is published yet)
  valid_data_dir "$data" || die "DATA_DIR $data: $VMSG (set AF_INSTALL_DATA_DIR)"
  set_kv "$f" DATA_DIR "$data"
  idp="$(ans IDP)"
  case "$idp" in
    google)
      set_kv "$f" GOOGLE_OAUTH_CLIENT_ID "$(ans GOOGLE_CLIENT_ID)"
      set_kv "$f" GOOGLE_OAUTH_CLIENT_SECRET "$(ans GOOGLE_CLIENT_SECRET)" ;;
    oidc)
      id="$(ans OIDC_ID)"
      uid_key="$(printf '%s' "$id" | tr '[:lower:]' '[:upper:]')"
      set_kv "$f" AF_OIDC_PROVIDERS "$id"
      set_kv "$f" "AF_OIDC_${uid_key}_ISSUER" "$(ans OIDC_ISSUER)"
      set_kv "$f" "AF_OIDC_${uid_key}_CLIENT_ID" "$(ans OIDC_CLIENT_ID)"
      set_kv "$f" "AF_OIDC_${uid_key}_CLIENT_SECRET" "$(ans OIDC_CLIENT_SECRET)"
      set_kv "$f" "AF_OIDC_${uid_key}_TRUST" "$(ans OIDC_TRUST)" ;;
  esac
  set_kv "$f" SUPER_ADMIN_EMAILS "$(ans ADMIN)"
  allowed="$(ans ALLOWED)"; [ -n "$allowed" ] || allowed="$(ans ADMIN)"
  rest="$allowed"
  while [ -n "$rest" ]; do
    e="${rest%%,*}"
    case "$rest" in *,*) rest="${rest#*,}" ;; *) rest="" ;; esac
    case "$e" in
      @*) allowed_dom="${allowed_dom:+$allowed_dom,}${e#@}" ;;
      *@*) allowed_mail="${allowed_mail:+$allowed_mail,}$e" ;;
      *) allowed_dom="${allowed_dom:+$allowed_dom,}$e" ;;
    esac
  done
  # The template ships a placeholder domain; an empty value is "none".
  set_kv "$f" AF_OAUTH_ALLOWED_DOMAINS "$allowed_dom"
  [ -z "$allowed_mail" ] || set_kv "$f" AF_OAUTH_ALLOWED_EMAILS "$allowed_mail"
  provision="$(ans PROVISION)"; [ -n "$provision" ] || provision=invite
  set_kv "$f" AF_PROVISION "$provision"
  # -T (this path runs on Linux only): without it a directory, or a link to one, that took
  # the name would receive the file inside it and ln would report success.
  ln -T -- "$f" "$TARGET/.env" 2>/dev/null \
    || die "could not create $TARGET/.env (it appeared while the installer ran, or the directory is read-only) — nothing was overwritten"
  rm -rf "$ENV_DIR"
  DATA_DIR_VALUE="$data"
}

show_master_key() {
  cat >&2 <<EOF

  ┌─ AF_MASTER_KEY — shown this once ───────────────────────────────────────────
  │  $(ans MASTER_KEY)
  └─────────────────────────────────────────────────────────────────────────────
  Put it in a password vault now, apart from the data and the backups. It is also
  in $TARGET/.env, but losing it makes every stored credential unreadable and a
  restore needs the same key.
EOF
  if [ "$INTERACTIVE" = 1 ]; then
    printf '  Press Enter once it is stored... ' >&2
    IFS= read -r -u 3 _ || true
  fi
}

start_stack() {
  local addr url timeout end left body
  say "==> docker compose up -d"
  ( cd "$TARGET" && COMPOSE_PROFILES="$TLS_PROFILE" docker compose up -d < /dev/null ) || { say "ERROR: docker compose up failed"; return 1; }
  addr="$(sed -n 's/^CP_ADDR=//p' "$TARGET/.env" | head -1)"
  url="${AF_HEALTH_URL:-http://${addr:-127.0.0.1:8099}/healthz}"
  timeout="$(ans HEALTH_TIMEOUT)"; timeout=$((10#${timeout:-120}))
  say "==> waiting for $url (up to ${timeout}s)"
  end=$((SECONDS + timeout))
  left=$timeout
  while [ "$left" -gt 0 ]; do # probe and sleep are cut to the time left, so the limit holds
    if body="$(probe "$url" $((left < 3 ? left : 3)))" && [ "$body" = ok ]; then return 0; fi
    left=$((end - SECONDS))
    [ "$left" -gt 0 ] || break
    sleep $((left < 2 ? left : 2))
    left=$((end - SECONDS))
  done
  say "ERROR: the Control Plane did not answer ok at $url — see: cd $TARGET && docker compose logs cp"
  return 1
}

# What to do about .env, decided before anything touches the network so a missing or
# bad answer fails fast:  env (answers given) | ask (a terminal) | skip (fetch only);
# once the target directory is known an existing .env turns it into keep.
CONFIG=skip
INTERACTIVE=0
if [ "${AF_SKIP_CONFIG:-}" = 1 ]; then
  :
elif [ -n "$VER" ] && [ -e "$DEST/agent-fleet-$VER/.env" ]; then
  CONFIG=keep # a pinned version names its directory now: an existing .env needs no answers
elif [ "$OS" = Darwin ]; then
  : # the Mac setup has its own values (overlay, DOCKER_GID, DATA_DIR): macos.md
else
  if [ -n "${AF_INSTALL_ANSWERS:-}" ]; then load_answers_file "$AF_INSTALL_ANSWERS"; fi
  if any_answer_given; then
    CONFIG='env'
    check_env_answers
  elif have_tty; then
    CONFIG=ask
  fi
  # the wait time matters only to a run that writes .env and may start it
  [ "$CONFIG" = skip ] || [ -z "$(ans HEALTH_TIMEOUT)" ] || check_one HEALTH_TIMEOUT valid_secs
fi

# Resolve the latest version from the releases/latest redirect target tag
# (does not depend on the API rate limit).
if [ -z "$VER" ]; then
  [ "$BASE" = "$DEFAULT_BASE" ] || die "AF_VERSION is required when AF_DIST_URL_BASE is set"
  if command -v curl >/dev/null 2>&1; then
    loc="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest")"
    tag="${loc##*/}"
  else
    tag="$(wget -qO- "https://api.github.com/repos/$REPO/releases/latest" \
      | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1)"
  fi
  case "$tag" in
    v[0-9]*) VER="${tag#v}" ;;
    *) die "cannot resolve the latest release (tag=$tag). Set AF_VERSION=<v> explicitly" ;;
  esac
fi

BUNDLE="agent-fleet-$VER.tar.gz"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
TARGET="$DEST/agent-fleet-$VER"

# An existing .env wins over every answer; a terminal is read through one descriptor
# (the script itself may be the pipe on stdin).
if [ "$CONFIG" != skip ] && [ -e "$TARGET/.env" ]; then
  CONFIG=keep
elif [ "$CONFIG" = ask ]; then
  INTERACTIVE=1
  exec 3< "$TTY"
fi

echo "==> downloading agent-fleet $VER (compose bundle): $BASE/v$VER/$BUNDLE"
fetch "$BASE/v$VER/$BUNDLE" "$TMP/$BUNDLE"
fetch "$BASE/v$VER/SHA256SUMS" "$TMP/SHA256SUMS"

echo "==> verifying (sha256)"
grep -qE "  $BUNDLE\$" "$TMP/SHA256SUMS" \
  || die "SHA256SUMS has no entry for $BUNDLE"
if command -v sha256sum >/dev/null 2>&1; then
  ( cd "$TMP" && sha256sum -c --ignore-missing SHA256SUMS >/dev/null ) \
    || die "sha256 mismatch (possibly a corrupted download — please retry)"
else
  # macOS ships shasum, not sha256sum; compare the one line this bundle owns.
  want="$(awk -v f="$BUNDLE" '$2 == f { print $1 }' "$TMP/SHA256SUMS")"
  got="$(shasum -a 256 "$TMP/$BUNDLE" | cut -d' ' -f1)"
  if [ -z "$want" ] || [ "$want" != "$got" ]; then
    die "sha256 mismatch (possibly a corrupted download — please retry)"
  fi
fi

if [ -e "$TARGET" ]; then
  echo "==> $TARGET already exists — leaving it in place"
else
  echo "==> extracting -> $TARGET"
  mkdir -p "$TMP/x"
  tar xzf "$TMP/$BUNDLE" -C "$TMP/x"
  [ -f "$TMP/x/agent-fleet-$VER/docker-compose.yml" ] \
    || die "unexpected bundle contents (docker-compose.yml is missing)"
  mkdir -p "$DEST"
  mv "$TMP/x/agent-fleet-$VER" "$TARGET"
fi

TLS_PROFILE=caddy
if [ "$CONFIG" = ask ]; then ask_answers; fi
if [ "$CONFIG" = ask ] || [ "$CONFIG" = env ]; then
  if [ "$(ans TLS)" = external ]; then
    # The installer can fetch older releases whose Caddy service is unconditional.
    grep -qxF 'COMPOSE_PROFILES=caddy' "$TARGET/.env.example" \
      || die "this release does not support disabling Caddy through .env. Choose a newer release for AF_INSTALL_TLS=external"
    TLS_PROFILE=""
  fi
fi

# ADR 0037: images come from the registry the bundle's .env.example points at.
# Pulling here is a convenience and a connectivity check; `docker compose up`
# would pull anyway. A failure is not fatal — the operator still has to edit .env
# before bringing anything up, and may be pointing at a mirror.
if [ "$PULL_IMAGES" = 1 ]; then
  ok=1
  echo "==> pulling images (docker compose pull)"
  (
    cd "$TARGET" || exit 1
    if [ "$CONFIG" = ask ] || [ "$CONFIG" = env ]; then export COMPOSE_PROFILES="$TLS_PROFILE"; fi
    docker compose --env-file .env.example pull < /dev/null
  ) || ok=0
  # The workspace image is not a compose service (the CP launches it per user with
  # `docker run`), so `compose pull` skips it. Fetch it here too, otherwise the
  # first person to press Start pays for the whole download.
  ws="$(sed -n 's/^WS_IMAGE=//p' "$TARGET/.env.example" | head -1)"
  if [ -n "$ws" ]; then
    echo "==> pulling the workspace image ($ws)"
    docker pull "$ws" < /dev/null || ok=0
  fi
  if [ "$ok" = 0 ]; then
    echo "    note: a pull failed — check registry access, or set REGISTRY in .env to a" >&2
    echo "          mirror. Hosts that cannot reach any registry can build the images" >&2
    echo "          from source (deploy/compose/release.sh --save) and docker load them." >&2
  fi
fi

DATA_OK=1
STARTED=0
FAILED=0
case "$CONFIG" in
  ask|env)
    echo "==> writing $TARGET/.env"
    write_env
    [ "$MASTER_GENERATED" = 0 ] || show_master_key
    if ! make_data_dir "$DATA_DIR_VALUE"; then
      DATA_OK=0
      say "WARNING: could not create $DATA_DIR_VALUE owned by uid 1000. Run:"
      say "  sudo mkdir -p $DATA_DIR_VALUE && sudo chown 1000:1000 $DATA_DIR_VALUE"
    fi
    want_up=0
    if [ "$(ans IDP)" = none ]; then
      say "NOTE: no sign-in provider yet — add one to .env (guide/operate/signin/overview.md) before starting."
    elif [ "$DATA_OK" = 0 ]; then
      [ "$(ans UP)" != 1 ] || FAILED=1
    elif [ "$CONFIG" = ask ]; then
      ! ask_yes "Start it now with docker compose up -d?" y || want_up=1
    else
      [ "$(ans UP)" != 1 ] || want_up=1
    fi
    if [ "$want_up" = 1 ]; then
      if start_stack; then STARTED=1; else FAILED=1; fi
    fi ;;
  keep)
    echo "==> $TARGET/.env already exists — not touched" ;;
esac

if [ "$STARTED" = 1 ]; then
  cat <<EOF

Agent Fleet $VER is running (healthz answers ok).
  Console:  https://$(ans DOMAIN)
  Sign in with $(ans ADMIN) — the first administrator.
  Logs:     cd $TARGET && docker compose logs -f cp
EOF
elif [ "$CONFIG" = ask ] || [ "$CONFIG" = env ] || [ "$CONFIG" = keep ]; then
  UP_FILES=""
  [ "$OS" != Darwin ] || UP_FILES="-f docker-compose.yml -f docker-compose.macos.yml" # see macos.md
  cat <<EOF

.env is in place. Start it:
  cd $TARGET
  docker compose $UP_FILES up -d
  docker compose logs -f cp
Then sign in at https://<PUBLIC_DOMAIN> with an address in SUPER_ADMIN_EMAILS.
EOF
else
  # a fetch-only rerun may find a configured .env: copying the template over it would lose it
  ENV_EXISTS=0
  if [ -e "$TARGET/.env" ] || [ -L "$TARGET/.env" ]; then ENV_EXISTS=1; fi
  COPY_STEP="cp .env.example .env"
  [ "$ENV_EXISTS" = 0 ] || COPY_STEP="# .env already exists: keep it, check the values below"
  cat <<EOF

Next steps (.env was not written):
  cd agent-fleet-$VER
  $COPY_STEP
  # macOS: use the values in guide/operate/compose/macos.md and start with
  #   docker compose -f docker-compose.yml -f docker-compose.macos.yml up -d
  # fill in .env: AF_MASTER_KEY / AF_COOKIE_SECRET / DOCKER_GID /
  #   PUBLIC_DOMAIN / PUBLIC_BASE_URL / SUPER_ADMIN_EMAILS / DATA_DIR
  #   Set COMPOSE_PROFILES= if a proxy or tunnel terminates TLS, or for local macOS.
  #   and the login IdP: GOOGLE_OAUTH_* and/or AF_OIDC_PROVIDERS + AF_OIDC_<ID>_*
  #   (Entra ID / Okta / Keycloak / Auth0 / Cognito / GitLab), and/or GitHub via
  #   AF_GITHUB_ALLOWED_ORGS + GITHUB_OAUTH_CLIENT_ID/_SECRET
  #   plus AF_OAUTH_ALLOWED_DOMAINS (or _EMAILS) so your first administrator can
  #   sign in — after that, people invited in the Admin panel get in without it
  # the git-provider "Connect with OAuth" buttons are NOT set here: a tenant
  #   administrator registers the app in the Console (Tenant settings ->
  #   Integrations -> Git provider OAuth). Token paste works without it.
  docker compose up -d
  docker compose logs -f cp
EOF
  [ "$ENV_EXISTS" = 1 ] || cat <<EOF

To have this script write .env for you, run it on a terminal, or give the answers
as AF_INSTALL_* variables (see the header of install-compose.sh).
EOF
fi

cat <<EOF

The procedures (TLS/domain, backup/restore, upgrades) are in the operator guide:
  https://github.com/k-k1/agent-fleet/tree/main/guide/operate
(also in the Console's user guide once it runs). The extracted README.md indexes them.
EOF
exit "$FAILED"
