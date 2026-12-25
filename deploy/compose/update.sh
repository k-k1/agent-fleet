#!/usr/bin/env bash
# Agent Fleet — upgrade a Docker Compose deployment in one command
# (guide/operate/run/upgrade.md, "Upgrade Docker Compose", executable).
#
#   ./update.sh                    # to the latest release
#   AF_VERSION=0.54.0 ./update.sh  # to a named release
#   ./update.sh --dry-run          # resolve, compare the bundle, print the plan; touch nothing
#
# What it does, in this order — everything that can refuse does so BEFORE the first thing
# that disturbs the running stack:
#   1. resolve the target version; refuse a downgrade (a schema the new release migrated
#      cannot be read by the old Control Plane, so going back means restoring a backup)
#   2. fetch the target release's compose bundle and compare its docker-compose.yml,
#      docker-compose.macos.yml, Caddyfile and .env.example keys with yours; stop on a change
#   3. pull the new images (a failed pull changes nothing)
#   4. stop the Control Plane and proxy, run backup.sh --no-stop; stop if either fails
#   5. rewrite VERSION, WS_IMAGE and the legacy Caddy opt-in as needed, `docker compose up -d`
#   6. wait for /healthz, print the running image and the workspaces still on the old one
#
# The quiesce is done here, not by backup.sh, which starts the containers again as soon as the
# archive is written: they have to stay down until `up -d` brings up the new version. Asking
# docker which proxy is running also finds one that a profile enabled on the command line, so it
# can be started again by name. Only the Control Plane and a running Caddy are stopped.
#
# Never stops a workspace: stopping kills the member's sessions, and choosing the moment
# belongs to the member (the Console shows "Restart needed").
#
# Portable to the bash 3.2 and BSD userland a Mac ships (the macOS overlay is a supported
# compose setup): no mapfile, no sed -i, no sort -V.
#
# env:
#   AF_VERSION        target version (default: latest release)
#   AF_DIST_REPO      distribution repo (default k-k1/agent-fleet-dist)
#   AF_DIST_URL_BASE  override the download URL base (mirrors, tests; requires AF_VERSION)
#   AF_UPDATE_HEALTH_TIMEOUT  seconds to wait for /healthz (default 180)
#   (backup.sh's own OUT_DIR / KEEP apply)
set -euo pipefail
# Compose names a project after the directory it runs in, so through a link to this one
# (ec2-single's `current`) the path used now can name a second project beside the running stack,
# and a `stop` there leaves the real Control Plane writing.
LINK_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HERE="$(cd -P "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$HERE"
# The cp containers compose lists here, stopped ones too, without `compose run` one-offs.
service_cp() {
  local ids id oneoff
  ids="$(docker compose ps -a -q cp)" || return 1
  for id in $ids; do
    oneoff="$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.oneoff" }}' "$id")" || return 1
    [ "$oneoff" = True ] || echo "$id"
  done
}
# The stack runs under the physical directory's name, or under the link's when it was started
# through the link: ask compose under both and work where the cp container is. A run that did
# not come through a link asks nothing. Returns 1 when it cannot be told, 2 when each name has
# its own cp, running or not.
follow_stack() {
  local here link name
  [ "$LINK_DIR" != "$HERE" ] || return 0
  # A stopped cp under one name still says a stack of its own is there.
  link="$(cd "$LINK_DIR" && service_cp)" || return 1
  # Failing under the directory's name alone is believed only when the link has the stack.
  here="$(service_cp)" || { [ -n "$link" ] || return 1; here=""; }
  if [ -n "$here" ] && [ -n "$link" ] && [ "$here" != "$link" ]; then
    echo "ERROR: $HERE and $LINK_DIR each have a Control Plane container (two Compose projects). Remove the one you do not use (docker compose -p <name> down), then run this again" >&2
    return 2
  fi
  # The link's side also when both answer with one container: the project name is set then, and
  # only relative compose paths differ, which the link resolves as it always did.
  if [ -n "$link" ]; then cd "$LINK_DIR" || return 1; here="$link"; fi
  if [ -n "$here" ]; then
    # Pinned, so that compose files recorded through the link cannot rename the project.
    name="$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.project" }}' "${here%%$'\n'*}")" || return 1
    [ -z "$name" ] || export COMPOSE_PROJECT_NAME="$name"
  fi
  [ "$PWD" = "$LINK_DIR" ] || echo "==> compose runs in $PWD: run 'docker compose' there too, not through $LINK_DIR"
}

usage() {
  cat >&2 <<'EOF'
usage: [AF_VERSION=<v>] ./update.sh [--dry-run] [--bundle-reviewed]
  --dry-run          resolve the version and compare the bundle; take no backup, change nothing
  --bundle-reviewed  go on although the new bundle differs from yours: you have read the
                     differences and applied (or decided against) them
EOF
}

DRY=0; REVIEWED=0
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run)         DRY=1 ;;
    --bundle-reviewed) REVIEWED=1 ;;
    -h|--help)         usage; exit 0 ;;
    *) echo "unknown arg: $1" >&2; usage; exit 2 ;;
  esac
  shift
done

die() { echo "ERROR: $*" >&2; exit 1; }

# A VERSION / WS_IMAGE / REGISTRY exported in the caller's shell beats .env in compose, so
# `pull` and `up` would run on a tag this script never read. .env is what it manages.
unset VERSION WS_IMAGE REGISTRY

REPO="${AF_DIST_REPO:-k-k1/agent-fleet-dist}"
DEFAULT_BASE="https://github.com/$REPO/releases/download"
BASE="${AF_DIST_URL_BASE:-$DEFAULT_BASE}"
HEALTH_TIMEOUT="${AF_UPDATE_HEALTH_TIMEOUT:-180}"

[ -f docker-compose.yml ] || die "run this from the compose directory (no docker-compose.yml next to update.sh)"
[ -f .env ] || die "no .env next to update.sh: this is not a configured deployment"
command -v docker >/dev/null 2>&1 || die "docker is not installed"
docker compose version >/dev/null 2>&1 || die "'docker compose' (v2 plugin) not found"
command -v tar >/dev/null 2>&1 || die "tar is not installed"
command -v awk >/dev/null 2>&1 || die "awk is not installed"
if command -v curl >/dev/null 2>&1; then HTTP=curl
elif command -v wget >/dev/null 2>&1; then HTTP=wget
else die "neither curl nor wget is available"; fi

# One syntax for reading, checking and rewriting .env: an optional indent, an optional
# `export`, the key, `=` (no blanks around it: the scripts read only the `KEY=value` form,
# and backup.sh reads DATA_DIR with this same rule). Value of KEY in a compose env file (default .env):
# the last assignment, with a quoted value unquoted and an unquoted one cut at an inline " #".
envval() {
  local v t
  # A file argument of `-` reads stdin (no /dev/stdin reopen, which not every system offers).
  # The expansion below is guarded: Bash 3.2 (macOS) fails an empty array under `set -u`.
  local src=("${2:-.env}"); [ "${src[0]}" != "-" ] || src=()
  v="$(sed -n -E "s/^[[:space:]]*(export[[:space:]]+)?$1=//p" ${src[@]+"${src[@]}"} | tail -n 1)" || return 1
  t="${v#"${v%%[![:space:]]*}"}"
  case "$t" in \#*) [ "$t" = "$v" ] || t="" ;; esac   # `KEY= # note` is empty, as bash read it
  v="$t"
  case "$v" in
    \"*\"*) v="${v#\"}"; v="${v%%\"*}" ;;
    \'*\'*) v="${v#\'}"; v="${v%%\'*}" ;;
    *) v="${v%%[[:space:]]#*}"; v="${v%"${v##*[![:space:]]}"}" ;;
  esac
  printf '%s' "$v"
}

# Blanks around `=` are not the `KEY=value` form the scripts read (`KEY = v` is not seen by
# envval or the rewrite below). Refuse such a line in ANY key now, before the Control Plane
# is stopped.
if awk '{ if ($0 ~ /^[ \t]*(export[ \t]+)?[A-Za-z_][A-Za-z0-9_]*([ \t]+=|=[ \t]+[^ \t#])/) bad = 1 } END { exit !bad }' .env; then
  die ".env has an assignment with blanks around '=' (for example 'KEY = value'). The scripts read only the KEY=value form: write KEY=value, then run update.sh again"
fi

# The rewrite below is line based. A quoted value that spans lines can hold a line that looks
# like VERSION=…; refuse such a .env now, before anything is touched, rather than edit it.
if ! awk -v sq="'" '{ if (match($0, /^[ \t]*(export[ \t]+)?[A-Za-z_][A-Za-z0-9_]*=/)) { v = substr($0, RLENGTH + 1); sub(/^[ \t]+/, "", v); c = substr(v, 1, 1);
       t = substr(v, 2); if (c == "\"") gsub(/\\./, "", t)
       if ((c == "\"" || c == sq) && index(t, c) == 0) bad = 1 } } END { exit bad }' .env; then
  die ".env has a quoted value that spans lines. update.sh edits .env line by line and will not touch that file: set VERSION (and WS_IMAGE) by hand as in guide/operate/run/upgrade.md"
fi

fetch() { # fetch <url> <out>
  if [ "$HTTP" = curl ]; then
    curl -fsSL --retry 3 -o "$2" "$1"
  else
    wget -qO "$2" "$1"
  fi
}

probe() { # probe <url> : print the body, fail on anything but 2xx
  if [ "$HTTP" = curl ]; then curl -fsS --max-time 5 "$1" 2>/dev/null; else wget -qO- -T 5 "$1" 2>/dev/null; fi
}

sha256_ok() { # sha256_ok <dir> <file> : the file's line in <dir>/SHA256SUMS matches
  local want got
  want="$(awk -v f="$2" '$2 == f { print $1 }' "$1/SHA256SUMS")"
  [ -n "$want" ] || return 1
  if command -v sha256sum >/dev/null 2>&1; then
    got="$(sha256sum "$1/$2" | cut -d' ' -f1)"
  else
    got="$(shasum -a 256 "$1/$2" | cut -d' ' -f1)"
  fi
  [ "$want" = "$got" ]
}

# fetch_bundle <version> <dest> : download, verify and extract agent-fleet-<v>.tar.gz so that
# <dest> holds a complete bundle. Called from conditions, where `set -e` does not reach into
# the function, so every step here checks its own status.
fetch_bundle() {
  local v="$1" dest="$2" name tmp f
  name="agent-fleet-$v.tar.gz"
  tmp="$(mktemp -d)" || return 1
  if ! fetch "$BASE/v$v/$name" "$tmp/$name" || ! fetch "$BASE/v$v/SHA256SUMS" "$tmp/SHA256SUMS"; then
    rm -rf "$tmp"; echo "cannot download $BASE/v$v/$name" >&2; return 1
  fi
  if ! sha256_ok "$tmp" "$name"; then
    rm -rf "$tmp"; echo "sha256 of $name does not match SHA256SUMS" >&2; return 1
  fi
  if ! mkdir -p "$tmp/x" || ! tar xzf "$tmp/$name" -C "$tmp/x"; then
    rm -rf "$tmp"; echo "cannot extract $name" >&2; return 1
  fi
  for f in docker-compose.yml Caddyfile .env.example backup.sh; do
    if [ ! -f "$tmp/x/agent-fleet-$v/$f" ]; then
      rm -rf "$tmp"; echo "unexpected bundle contents in $name ($f is missing)" >&2; return 1
    fi
  done
  if ! rm -rf "$dest" || ! mkdir -p "$(dirname "$dest")" || ! mv "$tmp/x/agent-fleet-$v" "$dest"; then
    rm -rf "$tmp"; echo "cannot place the extracted bundle" >&2; return 1
  fi
  rm -rf "$tmp"
}

valid_ver() { [[ "$1" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; }

ver_gt() { # ver_gt <a> <b> : a is newer than b
  local IFS=. i; local -a a b
  read -r -a a <<< "$1"; read -r -a b <<< "$2"
  for i in 0 1 2; do
    if (( 10#${a[$i]} > 10#${b[$i]} )); then return 0; fi
    if (( 10#${a[$i]} < 10#${b[$i]} )); then return 1; fi
  done
  return 1
}

# --- what is running now ----------------------------------------------------------------
# A deployment started with `-f docker-compose.yml -f docker-compose.macos.yml` must be
# recreated with the same files, or the CP comes back with Linux's network settings. Compose
# records them on the container; reuse them unless the operator set COMPOSE_FILE themselves,
# in the shell or in .env. Compose ranks an exported COMPOSE_FILE above .env's, so exporting the
# label's older list here would override the operator's current setting.
follow_stack || die "cannot tell which Compose project runs this stack: nothing was changed"
CP_ID="$(docker compose ps -a -q cp 2>/dev/null)" \
  || die "cannot list the Control Plane container (docker compose ps failed): nothing was changed"
CP_ID="${CP_ID%%$'\n'*}"
# Compose reads COMPOSE_FILE from the env files it selects: COMPOSE_ENV_FILES (comma separated,
# the last one wins), else the default .env unless COMPOSE_DISABLE_ENV_FILE is true (a Go
# ParseBool value). It accepts `KEY: value` and blanks around `=` as well as `KEY=value`
# (update.sh refuses those only in the default .env).
# Prints a compose env file without the continuation lines of a quoted multi-line value:
# compose reads those as part of that value, so a `COMPOSE_FILE: x` line in one is not a
# setting. The opener line (`KEY=` or `KEY:` form, with a quote that does not close) stays.
env_without_multiline() {
  # Read through stdin: a file name containing `=` would be taken by awk as an assignment.
  # Both quote kinds honour a backslash escape (compose-go), and the key may be any
  # `name[0]`-style text up to the first `=` or `:`; a leading UTF-8 BOM is dropped.
  # `#` is excluded from the whole key: a comment indented with a blank this filter does not
  # know (U+2003, say) must not read as a key, or its `# NOTE="x` would open a quote.
  awk -v sq="'" '
    FNR == 1 { sub(/^\357\273\277/, "") }
    inq != "" { t = $0; gsub(/\\./, "", t); if (index(t, inq) > 0) inq = ""; next }
    { print
      # compose-go also counts NBSP, NEL, VT, form feed and CR as blanks: match on a copy where they are spaces.
      m = $0; gsub(/\302\240|\302\205|[\013\014\015]/, " ", m)
      if (match(m, /^[ \t]*(export[ \t]+)?[^ \t#=:][^#=:]*[=:]/)) {
        v = substr(m, RLENGTH + 1); sub(/^[ \t]+/, "", v); c = substr(v, 1, 1); t = substr(v, 2)
        gsub(/\\./, "", t)
        if ((c == "\"" || c == sq) && index(t, c) == 0) inq = c } }' < "$1"
}
env_compose_file() {
  local files f v filtered out=""
  if [ -n "${COMPOSE_ENV_FILES:-}" ]; then
    IFS=, read -r -a files <<< "$COMPOSE_ENV_FILES"
  else
    case "${COMPOSE_DISABLE_ENV_FILE:-}" in 1|t|T|TRUE|true|True) return 0 ;; esac
    files=(.env)
  fi
  for f in "${files[@]}"; do
    [ -f "$f" ] || continue
    # Capture first: a failure inside a process substitution would not stop the script.
    filtered="$(env_without_multiline "$f")" || die "cannot read $f to look for COMPOSE_FILE: nothing was changed"
    v="$(envval COMPOSE_FILE - <<< "$filtered")" || return 1
    if [ -z "$v" ]; then
      v="$(sed -n -E 's/^[[:space:]]*(export[[:space:]]+)?COMPOSE_FILE[[:space:]]*[=:][[:space:]]*//p' <<< "$filtered" | tail -n 1)" || return 1
      v="${v%%[[:space:]]#*}"; v="${v%"${v##*[![:space:]]}"}"; v="${v#\"}"; v="${v%\"}"; v="${v#\'}"; v="${v%\'}"
    fi
    [ -z "$v" ] || out="$v"
  done
  printf '%s' "$out"
}
# Reuse the container's label only when neither the shell nor an env file sets COMPOSE_FILE.
# A function with a local keeps the lookup's result out of the global namespace: an exported
# ENV_CF that a compose file interpolates must not change between `compose ps` and `up`.
# A failed read must stop the run: inside $(...) a die would only end the subshell.
reuse_label_wanted() {
  local env_cf
  [ -z "${COMPOSE_FILE:-}" ] || return 1
  env_cf="$(env_compose_file)" || exit 1
  [ -z "$env_cf" ]
}
if reuse_label_wanted && [ -n "$CP_ID" ]; then
  cf="$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.project.config_files" }}' "$CP_ID" 2>/dev/null)" \
    || die "cannot read which compose files the Control Plane container was started with (docker inspect failed). Recreating it blind could drop an overlay: try again, or set COMPOSE_FILE=<the files, colon separated> yourself"
  case "$cf" in
    *,*)
      missing=""; joined=""
      IFS=, read -r -a cfa <<< "$cf"
      for f in "${cfa[@]}"; do
        if [ -f "$f" ]; then joined="${joined:+$joined:}$f"; else missing="$missing $f"; fi
      done
      [ -z "$missing" ] || die "the stack was started with the compose files $cf, but${missing} no longer exists. Recreating it from the base file alone would drop the overlay (on a Mac, its network settings). Put the file(s) back, or set COMPOSE_FILE=<the files, colon separated> yourself and run update.sh again"
      export COMPOSE_FILE="$joined"; echo "==> using the compose files the stack was started with: $joined" ;;
  esac
fi
# backup.sh archives the DATA_DIR in .env. Compose lets a DATA_DIR exported in the shell beat
# it, so the CP can be running on one directory while the backup captures another one.
ENV_DATA_DIR="$(envval DATA_DIR)"
[ -n "$ENV_DATA_DIR" ] || die "DATA_DIR is not set in .env, and backup.sh needs it"
norm_dir_slash() { local d="$1"; while [ "${#d}" -gt 1 ] && [ "${d%/}" != "$d" ]; do d="${d%/}"; done; printf '%s' "$d"; }
# tar in backup.sh is given DATA_DIR itself and does not follow a symlink: the archive would
# hold the link and none of the data.
if [ -L "$(norm_dir_slash "$ENV_DATA_DIR")" ]; then
  die "DATA_DIR=$ENV_DATA_DIR is a symlink: backup.sh would archive the link, not the data behind it. Point DATA_DIR at the real directory (and the same path in the compose bind) before upgrading"
fi
# The same directory under two spellings (a trailing slash, /srv/./x, a symlink) compares equal.
norm_dir() {
  local d="$1" r
  if r="$(cd "$d" 2>/dev/null && pwd -P)"; then printf '%s' "$r"; return; fi
  while [ "${#d}" -gt 1 ] && [ "${d%/}" != "$d" ]; do d="${d%/}"; done
  printf '%s' "$d"
}
if [ -n "${DATA_DIR:-}" ] && [ "$(norm_dir "$DATA_DIR")" != "$(norm_dir "$ENV_DATA_DIR")" ]; then
  die "DATA_DIR in your shell ($DATA_DIR) differs from .env ($ENV_DATA_DIR). backup.sh archives .env's, compose runs the shell's: unset it (or make them equal) and run update.sh again"
fi
if [ -n "$CP_ID" ]; then
  mounts="$(docker inspect -f '{{range .Mounts}}{{println .Source}}{{end}}' "$CP_ID" 2>/dev/null)" \
    || die "cannot read the Control Plane's mounts (docker inspect failed), so the backup's DATA_DIR cannot be checked against the live one: nothing was changed"
  found=0
  while IFS= read -r m; do
    if [ -n "$m" ] && [ "$(norm_dir "$m")" = "$(norm_dir "$ENV_DATA_DIR")" ]; then found=1; fi
  done <<< "$mounts"
  [ "$found" = 1 ] || die "the Control Plane's data is not mounted from DATA_DIR=$ENV_DATA_DIR of .env, so backup.sh would archive a different directory from the live one. Settle which DATA_DIR is right before upgrading"
  # The directory the CP actually writes to is its WS_DATA (compose sets it from DATA_DIR; an
  # overlay can point it elsewhere while the DATA_DIR bind stays).
  cpenv="$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$CP_ID" 2>/dev/null)" \
    || die "cannot read the Control Plane's environment (docker inspect failed): nothing was changed"
  ws_data="$(printf '%s\n' "$cpenv" | sed -n 's/^WS_DATA=//p' | tail -n 1)"
  if [ -n "$ws_data" ] && [ "$(norm_dir "$ws_data")" != "$(norm_dir "$ENV_DATA_DIR")" ]; then
    die "the Control Plane writes its data to WS_DATA=$ws_data but .env's DATA_DIR is $ENV_DATA_DIR, so backup.sh would archive a different directory from the live one. Settle which is right before upgrading"
  fi
fi
running_image() { docker compose ps cp --format '{{.Image}}' 2>/dev/null | head -n 1 || true; }

# --- 1. the versions -----------------------------------------------------------------
CUR="$(envval VERSION)"
valid_ver "$CUR" || die "VERSION in .env is '${CUR:-unset}', not a release version (x.y.z). This is a deployment built from source (or hand-edited); update.sh only moves release installs. Update the checkout and rebuild instead (guide/operate/run/upgrade.md)"

RUN_IMG="$(running_image)"; RUN_TAG="${RUN_IMG##*:}"
if valid_ver "$RUN_TAG" && [ "$RUN_TAG" != "$CUR" ]; then
  die "the Control Plane is running $RUN_IMG but .env says VERSION=$CUR. Settle which one is right before upgrading, since update.sh would otherwise decide an upgrade or a downgrade from the wrong one. If an earlier update.sh run stopped before 'docker compose up -d' finished, run it and look at 'docker compose logs cp'; if the stack was started with another VERSION on purpose, put that VERSION in .env"
fi

NEW="${AF_VERSION:-}"
if [ -z "$NEW" ]; then
  [ "$BASE" = "$DEFAULT_BASE" ] || die "AF_VERSION is required when AF_DIST_URL_BASE is set"
  if [ "$HTTP" = curl ]; then
    loc="$(curl -fsSLI --retry 3 -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest")" \
      || die "cannot reach https://github.com/$REPO/releases/latest. Set AF_VERSION=<v> explicitly"
    tag="${loc##*/}"
  else
    tag="$(wget -qO- "https://api.github.com/repos/$REPO/releases/latest" \
      | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p')"
    tag="${tag%%$'\n'*}"   # first match; no `head -1`, which SIGPIPEs the writer under pipefail (#5828)
  fi
  case "$tag" in
    v[0-9]*) NEW="${tag#v}" ;;
    *) die "cannot resolve the latest release (tag=$tag). Set AF_VERSION=<v> explicitly" ;;
  esac
fi
NEW="${NEW#v}"
valid_ver "$NEW" || die "AF_VERSION=$NEW is not a release version (x.y.z; a leading v is fine)"

if [ "$NEW" = "$CUR" ]; then
  if [ -z "$RUN_IMG" ] || [ "$RUN_TAG" != "$CUR" ]; then
    echo "NOTE: .env already says VERSION=$CUR but the Control Plane is not running that image" >&2
    echo "      (running: ${RUN_IMG:-nothing}). An earlier update.sh run probably stopped before" >&2
    echo "      'docker compose up -d' finished. Run it, and look at 'docker compose logs cp':" >&2
    echo "      ${COMPOSE_FILE:+COMPOSE_FILE=$COMPOSE_FILE }docker compose up -d" >&2
    exit 1
  fi
  echo "already on $CUR: nothing to do"
  exit 0
fi
if ver_gt "$CUR" "$NEW"; then
  die "$NEW is older than the installed $CUR. Going back is not an upgrade: a schema the newer release migrated cannot be read by the older Control Plane. Restore a backup taken before the upgrade (guide/operate/run/backup-restore.md)"
fi
echo "==> upgrading $CUR -> $NEW"

# --- 2. the bundle ---------------------------------------------------------------------
WORK="$(mktemp -d)"
# Whatever ends the run while the services are stopped for the backup (a failure, Ctrl-C),
# starts them again. QUIESCED is cleared just before `up -d` takes over.
QUIESCED=0; ENV_CAND=""; STOP_SVCS="cp"
cleanup() {
  local rc=$?
  if [ "$QUIESCED" = 1 ]; then
    echo "==> starting the stopped services again ($STOP_SVCS)" >&2
    # shellcheck disable=SC2086
    docker compose start $STOP_SVCS >/dev/null 2>&1 || echo "WARNING: could not start $STOP_SVCS: run 'docker compose up -d'" >&2
  fi
  rm -rf "$WORK"
  [ -z "$ENV_CAND" ] || rm -f "$ENV_CAND"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
NEWDIR="$WORK/new"; OLDDIR="$WORK/old"

echo "==> fetching the $NEW compose bundle"
fetch_bundle "$NEW" "$NEWDIR" || die "cannot fetch the $NEW bundle (set AF_DIST_URL_BASE for a mirror)"
HAVE_OLD=1
if ! fetch_bundle "$CUR" "$OLDDIR" >/dev/null 2>&1; then
  HAVE_OLD=0
  echo "    note: the $CUR bundle is not available, so your own edits cannot be told apart from" >&2
  echo "          the release's changes: every difference from the new bundle is listed, and new" >&2
  echo "          .env.example keys are judged against the .env.example next to this script" >&2
fi

CHANGED=()
# bundle_file_changed <name> : true when the release changed <name> and yours does not match
# the new one yet. A file you already brought to the new state, or one the release left
# alone (whatever you did to it), is not a stop.
bundle_file_changed() {
  local f="$1" mine="$HERE/$1" new="$NEWDIR/$1"
  if [ ! -f "$new" ]; then
    if [ -f "$mine" ]; then echo; echo "--- $f: not in the $NEW bundle (yours would stay as it is)"; return 0; fi
    return 1
  fi
  if [ -f "$mine" ] && cmp -s "$mine" "$new"; then return 1; fi
  if [ "$HAVE_OLD" = 1 ] && [ -f "$OLDDIR/$f" ] && cmp -s "$OLDDIR/$f" "$new"; then return 1; fi
  if [ "$HAVE_OLD" = 1 ] && [ -f "$OLDDIR/$f" ]; then
    echo; echo "--- $f: changed in $NEW (diff $CUR -> $NEW)"
    diff -u --label "$f ($CUR)" --label "$f ($NEW)" "$OLDDIR/$f" "$new" || true
  elif [ -f "$mine" ]; then
    echo; echo "--- $f: differs from the $NEW bundle (diff yours -> $NEW)"
    diff -u --label "$f (yours)" --label "$f ($NEW)" "$mine" "$new" || true
  else
    echo; echo "--- $f: new in $NEW bundle"
  fi
  return 0
}
for f in docker-compose.yml docker-compose.macos.yml Caddyfile; do
  if bundle_file_changed "$f"; then CHANGED+=("$f"); fi
done

# .env.example: VERSION / REGISTRY / WS_IMAGE are stamped per release, so they are not a
# difference. What matters is a key the release added: a setting you have not seen.
# example_keys lists the keys a template names, commented out or not; env_keys only the keys
# a .env actually sets (a commented line in .env is a setting you do not have).
example_keys() { sed -n 's/^#\{0,1\} \{0,1\}\([A-Z][A-Z0-9_]*\)=.*/\1/p' "$1" | grep -vE '^(VERSION|REGISTRY|WS_IMAGE)$' | sort -u || true; }
env_keys() { sed -n -E 's/^[[:space:]]*(export[[:space:]]+)?([A-Za-z_][A-Za-z0-9_]*)=.*/\2/p' "$1" | sort -u || true; }
BASE_EXAMPLE=""
if [ "$HAVE_OLD" = 1 ] && [ -f "$OLDDIR/.env.example" ]; then BASE_EXAMPLE="$OLDDIR/.env.example"
elif [ -f "$HERE/.env.example" ]; then BASE_EXAMPLE="$HERE/.env.example"; fi
if [ -f "$NEWDIR/.env.example" ] && [ -n "$BASE_EXAMPLE" ]; then
  example_keys "$NEWDIR/.env.example" > "$WORK/keys.new"
  { example_keys "$BASE_EXAMPLE"; env_keys .env; } | sort -u > "$WORK/keys.have"
  ADDED=()
  while IFS= read -r k; do
    if [ -n "$k" ]; then ADDED+=("$k"); fi
  done < <(comm -23 "$WORK/keys.new" "$WORK/keys.have")
  if [ "${#ADDED[@]}" -gt 0 ]; then
    CHANGED+=(".env.example")
    echo; echo "--- .env.example: ${#ADDED[@]} key(s) new in $NEW (see the comments above each in the new .env.example)"
    for k in "${ADDED[@]}"; do grep -m1 -E "^#? ?$k=" "$NEWDIR/.env.example" || true; done
  fi
fi

# The scripts are yours to replace, not to be reviewed: say which ones moved.
SCRIPTS_MOVED=()
for f in update.sh backup.sh restore.sh load-images.sh; do
  if [ -f "$NEWDIR/$f" ] && [ -f "$HERE/$f" ] && ! cmp -s "$HERE/$f" "$NEWDIR/$f"; then SCRIPTS_MOVED+=("$f"); fi
done

if [ "${#CHANGED[@]}" -gt 0 ] && [ "$REVIEWED" = 0 ]; then
  echo
  echo "STOP: the $NEW bundle changes ${CHANGED[*]}. Nothing was backed up, pulled or restarted." >&2
  if [ "$DRY" = 0 ]; then
    KEPT="$HERE/.update/agent-fleet-$NEW"
    rm -rf "$KEPT"; mkdir -p "$(dirname "$KEPT")"; cp -R "$NEWDIR" "$KEPT"
    echo "      The new bundle is in $KEPT" >&2
  fi
  echo "      Apply the changes to your files (your .env and any edits of yours stay yours), then run" >&2
  echo "      AF_VERSION=$NEW ./update.sh --bundle-reviewed" >&2
  exit 3
fi
[ "${#CHANGED[@]}" -eq 0 ] || echo "==> bundle differences acknowledged (--bundle-reviewed): ${CHANGED[*]}"

# --- the image names --------------------------------------------------------------------
REGISTRY_V="$(envval REGISTRY)"
WS_CUR="$(envval WS_IMAGE)"
WS_NEW=""
if [ -n "$REGISTRY_V" ] && [ "$WS_CUR" = "$REGISTRY_V/workspace:$CUR" ]; then
  WS_NEW="$REGISTRY_V/workspace:$NEW"
fi

# The services to quiesce: the CP, and the proxy when one is running in this project. Asking
# docker for the running container (rather than reading the compose file) also finds a proxy
# that a profile enabled on the command line, which `up -d` without that profile would not
# bring back; it is started again by name below.
STOP_SVCS="cp"; PROXY_UP=0
PROJECT=""
if [ -n "$CP_ID" ]; then
  PROJECT="$(docker inspect -f '{{ index .Config.Labels "com.docker.compose.project" }}' "$CP_ID" 2>/dev/null)" \
    || die "cannot read the compose project of the Control Plane container: nothing was changed"
fi
if [ -n "$PROJECT" ]; then
  PROXY_ID="$(docker ps -q --filter "label=com.docker.compose.project=$PROJECT" --filter "label=com.docker.compose.service=caddy" 2>/dev/null)" \
    || die "cannot list the project's running containers: nothing was changed"
  if [ -n "$PROXY_ID" ]; then STOP_SVCS="cp caddy"; PROXY_UP=1; fi
fi
CADDY_OPT_IN=0
if [ "$PROXY_UP" = 1 ]; then
  # An explicit assignment, including an empty one, is the operator's choice.
  rc=0
  grep -Eq '^[[:space:]]*(export[[:space:]]+)?COMPOSE_PROFILES=' .env || rc=$?
  case "$rc" in
    1) CADDY_OPT_IN=1 ;;
    0) ;;
    *) die "cannot read COMPOSE_PROFILES in .env: nothing was changed" ;;
  esac
fi

echo "==> plan"
echo "    VERSION   $CUR -> $NEW"
[ "$CADDY_OPT_IN" = 0 ] || echo "    COMPOSE_PROFILES  unset -> caddy (the bundled proxy was running)"
if [ -n "$WS_NEW" ]; then
  echo "    WS_IMAGE  $WS_CUR -> $WS_NEW"
else
  echo "    WS_IMAGE  ${WS_CUR:-unset}: not the shipped workspace image of $CUR, left alone."
  echo "              Point it at the image you want your members to get (and pull or build it) yourself."
fi
echo "    then: pull, stop $STOP_SVCS, backup, rewrite .env, docker compose up -d"
if [ "$DRY" = 1 ]; then
  echo "==> --dry-run: nothing was backed up, pulled or changed"
  exit 0
fi

# --- 3. pull ------------------------------------------------------------------------------
# The new version comes from the environment (it beats .env), so a pull that fails leaves
# .env, and the running stack, exactly as they were. Pulling before the stop keeps the
# Control Plane's downtime to the backup and the restart.
echo "==> pulling the control plane and proxy images ($NEW)"
VERSION="$NEW" docker compose pull || die "docker compose pull failed: .env and the running stack are unchanged"
if [ "$PROXY_UP" = 1 ]; then
  # A proxy enabled by a profile is not in the pull above; fetch it now, before anything is
  # stopped, so a registry failure cannot leave the proxy down.
  VERSION="$NEW" docker compose pull caddy || die "docker compose pull caddy failed: .env and the running stack are unchanged"
fi
if [ -n "$WS_NEW" ]; then
  echo "==> pulling the workspace image ($WS_NEW)"
  docker pull "$WS_NEW" || die "docker pull $WS_NEW failed: .env and the running stack are unchanged"
fi

# --- 4. the new .env, prepared while nothing is stopped ------------------------------------
# A candidate next to .env (same mode, so the secrets stay private) that is read back and then
# moved over .env in one rename: a failed write can neither leave .env cut short nor leave the
# Control Plane stopped without its settings.
set_env() { # set_env <in> <out> <KEY> <value> : replace every KEY= line; the value goes through the environment, not sed
  AF_SET_VAL="$4" awk -v k="$3" '{ if (match($0, "^[ \t]*(export[ \t]+)?" k "=")) print k "=" ENVIRON["AF_SET_VAL"]; else print }' "$1" > "$2"
}
set_env .env "$WORK/env.1" VERSION "$NEW" || die "could not prepare the new .env: nothing was changed"
if [ -n "$WS_NEW" ]; then set_env "$WORK/env.1" "$WORK/env.2" WS_IMAGE "$WS_NEW" || die "could not prepare the new .env: nothing was changed"
else cp "$WORK/env.1" "$WORK/env.2"; fi
ENV_CAND="$HERE/.env.update.$$"
cp -p .env "$ENV_CAND" && cat "$WORK/env.2" > "$ENV_CAND" || die "could not write $ENV_CAND (disk full?): nothing was changed"
if [ "$CADDY_OPT_IN" = 1 ]; then
  printf '%s\n' 'COMPOSE_PROFILES=caddy' >> "$ENV_CAND" || die "could not add COMPOSE_PROFILES: nothing was changed"
fi
if [ "$(envval VERSION "$ENV_CAND")" != "$NEW" ] || { [ -n "$WS_NEW" ] && [ "$(envval WS_IMAGE "$ENV_CAND")" != "$WS_NEW" ]; } \
   || { [ "$CADDY_OPT_IN" = 1 ] && [ "$(envval COMPOSE_PROFILES "$ENV_CAND")" != caddy ]; } \
   || [ "$(wc -l < "$ENV_CAND")" -ne "$(( $(awk 'END {print NR}' .env) + CADDY_OPT_IN ))" ]; then
  die "the rewritten .env did not read back as expected: nothing was changed. Set VERSION=$NEW${WS_NEW:+ and WS_IMAGE=$WS_NEW} by hand, then docker compose up -d"
fi

# --- 5. quiesce, backup, swap .env, up ------------------------------------------------------
echo "==> stopping $STOP_SVCS for a consistent backup (workspaces stay up)"
QUIESCED=1
# shellcheck disable=SC2086 # STOP_SVCS is a list of service names
docker compose stop $STOP_SVCS || die "could not stop $STOP_SVCS. A backup of a running database is not consistent, so nothing was backed up or changed"
echo "==> backup (backup.sh --no-stop)"
if ! bash "$HERE/backup.sh" --no-stop | tee "$WORK/backup.out"; then
  die "backup failed: nothing else was changed. Fix it and run update.sh again"
fi
ARCHIVE="$(sed -n 's/^==> done: [^ ]*  //p' "$WORK/backup.out" | tail -n 1)"

mv "$ENV_CAND" .env || die "could not replace .env: the old .env is kept and the candidate is discarded, nothing else was changed"
ENV_CAND=""
echo "==> .env: VERSION=$NEW${WS_NEW:+, WS_IMAGE=$WS_NEW}"
[ "$CADDY_OPT_IN" = 0 ] || echo "    set COMPOSE_PROFILES=caddy to keep the bundled proxy enabled"
QUIESCED=0
UP_CMD="${COMPOSE_FILE:+COMPOSE_FILE=$COMPOSE_FILE }docker compose up -d"

echo "==> docker compose up -d"
VERSION="$NEW" docker compose up -d \
  || die "docker compose up -d failed. .env already says $NEW; fix the cause and run '$UP_CMD'.${ARCHIVE:+ The backup taken before the upgrade: $ARCHIVE}"
if [ "$PROXY_UP" = 1 ]; then
  # Naming the service enables its profile, so a proxy that was started with --profile comes back.
  VERSION="$NEW" docker compose up -d caddy \
    || die "docker compose up -d caddy failed: the Control Plane is up but the proxy is not. Fix the cause and run '${COMPOSE_FILE:+COMPOSE_FILE=$COMPOSE_FILE }docker compose up -d caddy'"
fi

# --- 6. healthz, version, workspaces ------------------------------------------------------
CP_ADDR="$(envval CP_ADDR)"; CP_ADDR="${CP_ADDR:-127.0.0.1:8099}"
case "$CP_ADDR" in :*|0.0.0.0:*) CP_ADDR="127.0.0.1:${CP_ADDR#*:}" ;; esac
echo "==> waiting for http://$CP_ADDR/healthz (up to ${HEALTH_TIMEOUT}s)"
deadline=$(( $(date +%s) + HEALTH_TIMEOUT )); healthy=0
while [ "$(date +%s)" -lt "$deadline" ]; do
  if [ "$(probe "http://$CP_ADDR/healthz" || true)" = "ok" ]; then healthy=1; break; fi
  sleep 3
done
if [ "$healthy" = 0 ]; then
  echo "ERROR: the Control Plane did not answer /healthz within ${HEALTH_TIMEOUT}s." >&2
  echo "       Look: docker compose logs cp" >&2
  [ -z "$ARCHIVE" ] || echo "       The backup taken before the upgrade: $ARCHIVE (restore.sh)" >&2
  exit 1
fi
RUN_IMG="$(running_image)"
echo "==> healthy. control plane image: ${RUN_IMG:-unknown}"
if [ "${RUN_IMG##*:}" != "$NEW" ]; then
  echo "ERROR: the Control Plane is up but not on $NEW (a compose override or an exported VERSION may pin the old tag)." >&2
  echo "       .env says $NEW. Look at 'docker compose config' and 'docker compose ps'.${ARCHIVE:+ The backup: $ARCHIVE}" >&2
  exit 1
fi
[ -z "$ARCHIVE" ] || echo "    backup taken before the upgrade: $ARCHIVE"

WS=()
while IFS= read -r line; do
  if [ -n "$line" ]; then WS+=("$line"); fi
done < <(docker ps --filter 'name=^af-ws-' --format '{{.Names}} {{.Image}}' 2>/dev/null || true)
if [ "${#WS[@]}" -gt 0 ]; then
  echo "==> running workspaces (not touched):"
  printf '    %s\n' "${WS[@]}"
  echo "    They keep their image until their members stop and start them (the Console shows"
  echo "    \"Restart needed\"), or until automatic image refresh restarts them when idle."
else
  echo "==> no workspace is running"
fi

if [ "${#SCRIPTS_MOVED[@]}" -gt 0 ]; then
  echo "==> the $NEW bundle has newer ${SCRIPTS_MOVED[*]}; copy them over yours when convenient:"
  echo "    (the bundle: $BASE/v$NEW/agent-fleet-$NEW.tar.gz)"
fi
rm -rf "$HERE/.update/agent-fleet-$NEW"
rmdir "$HERE/.update" 2>/dev/null || true
echo "==> done: $CUR -> $NEW"
