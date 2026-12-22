#!/usr/bin/env bash
# Agent Fleet — build a versioned on-prem release bundle (maintainers).
#
# Produces, under ${DIST_DIR:-./dist}/ (A/B/D of docs/log/35 §35.2):
#   agent-fleet-<VERSION>/           ... bundle dir (the deploy surface below)
#   agent-fleet-<VERSION>.tar.gz     ... A: compose deploy surface + aws/ (ec2-single,
#                                       ecs cfn, release-ecr) + LICENSE/NOTICE
#   agent-fleet-images-<VERSION>.tar.gz ... B (with --save): docker save (CP+Workspace,
#                                       for air-gap; an artifact independent of A)
#   SHA256SUMS                       ... D: checksums of the above
#
# Images are tagged ${REGISTRY}/agent-fleet/{control-plane,workspace}:${VERSION}.
# Distribution variants (docs/log/35 §35.4.1/§35.4.3): by default
#   - workspace is lean (BAKE_AGENT_CLIS=0; agent CLIs are pin-installed at start).
#     The fully-baked internal build must be requested with BAKE_AGENT_CLIS=1.
#   - CP docs are the user guide (guide/), staged by the image build itself — the
#     developer documentation, the decision records and the frozen work journals
#     are never shipped (ADR 0064).
#
#   VERSION=1.0.0 deploy/compose/release.sh            # build images + bundle (A+D)
#   VERSION=1.0.0 deploy/compose/release.sh --push     # + push images to $REGISTRY (ADR 0037)
#   VERSION=1.0.0 deploy/compose/release.sh --save     # + local docker save tar (self-help
#                                                      #   for hosts that cannot reach a
#                                                      #   registry; not a released artifact)
#   VERSION=1.0.0 deploy/compose/release.sh --no-build # bundle only (images exist)
#   BAKE_AGENT_CLIS=1 VERSION=... deploy/compose/release.sh   # fully baked (internal use)
#   WS_PLATFORMS=linux/amd64,linux/arm64 VERSION=... ... --push  # multi-arch workspace
#                                                      #   image (docs/log/70 §70.9). Implies
#                                                      #   --push: buildx cannot load a
#                                                      #   manifest list locally.
#   CP_PLATFORMS=linux/amd64,linux/arm64 VERSION=... ... --push  # same, for the control
#                                                      #   plane image (docs/log/72). Also
#                                                      #   implies --push.
#   VERSION=... deploy/compose/release.sh --push --only cp   # build/push ONE image only
#                                                      #   (dev images for real-machine
#                                                      #   verification — docs/log/72 §72.6)
#   WS_CACHE_REF=ghcr.io/<owner>/<repo>/buildcache:workspace ... --push  # reuse/refresh a
#                                                      #   buildx registry cache (CP_CACHE_REF
#                                                      #   likewise). Empty by default — a
#                                                      #   RELEASE is never built from a cache.
#
# Normally invoked via deploy/release/build.sh, the single entry point (docs/log/35 §35.6.2).
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"

VERSION="${VERSION:?set VERSION=<tag> (e.g. VERSION=1.0.0)}"
# Image refs match docker-compose.yml (${REGISTRY}/control-plane) and the
# WS_IMAGE the CP launches (${REGISTRY}/workspace).
REGISTRY="${REGISTRY:-agent-fleet}"
# The commit the CP image's Console stamp and the Workspace's login banner show (Dockerfile ARG
# AF_BUILD_SHA). Empty when not in a git checkout: both then carry the build time or date alone.
AF_BUILD_SHA="${AF_BUILD_SHA:-$(git -C "$ROOT" rev-parse --short HEAD 2>/dev/null || true)}"
CP_IMAGE="$REGISTRY/control-plane:$VERSION"
WS_IMAGE="$REGISTRY/workspace:$VERSION"
WS_ECS_IMAGE="$WS_IMAGE-ecs"
PUBLISH_ECS_WORKSPACE="${PUBLISH_ECS_WORKSPACE:-0}"
# Distribution default is lean (no baked CLIs). BAKE_AGENT_CLIS=1 restores the
# fully-baked build.
BAKE_AGENT_CLIS="${BAKE_AGENT_CLIS:-0}"
# Size-driven knob, independent of the licence-driven one above: 0 skips chromium /
# CJK fonts / Go / awscli / the ops MCP servers and installs only the runtime
# libraries the on-demand chromium needs. The native lean rootfs is the real consumer
# (deploy/release/build.sh sets it), and until now that was the ONLY place this branch
# was ever built — so nothing in CI exercised it and a change that breaks only that
# branch shipped green. Exposed here so dev-image.yml can bake it on demand
# (docs/decisions/0068 決定 7; the Debian 13 move broke exactly this branch via the
# t64 package renames). Default 1 = unchanged behaviour for every existing caller.
BAKE_OPTIONAL_TOOLS="${BAKE_OPTIONAL_TOOLS:-1}"
# Which CPU architectures the WORKSPACE image is built for (docs/log/70 §70.9). Empty =
# the host's, which is what every release so far has published. Set to
# "linux/amd64,linux/arm64" to publish one tag holding both — ECS and docker then pull
# whichever matches the box, and the CP needs no second image reference.
WS_PLATFORMS="${WS_PLATFORMS:-}"
# Same, for the CONTROL PLANE image (docs/log/72). Independent of WS_PLATFORMS on
# purpose: the two images answer different questions. The workspace image needs
# arm64 because a slot can be Graviton; the CP image needs it because an operator
# may want to run the Fargate service itself on ARM64. A deployment can want
# either, both, or neither.
CP_PLATFORMS="${CP_PLATFORMS:-}"

# --- build cache (opt-in, empty for every release path) ----------------------
# A buildx registry cache, named by the caller. Empty = no --cache-from/--cache-to at
# all, i.e. byte-for-byte the behaviour every release has had: a release is built from
# a clean runner on purpose, and nothing it ships should depend on a mutable cache blob
# somebody else's run wrote.
#
# The caller that wants this is the DEV image path (dev-image.yml → dev-deploy.sh). There,
# a bake is a cold build every single time, so the arm64 leg re-runs apt / chromium / uv /
# awscli / gh under QEMU even when the only thing that changed is workspace/agent — which,
# per the layer order in workspace/Dockerfile, is copied in at the very END. Handing those
# runs a cache turns the usual dev deploy into "re-run the last two layers".
#
# ⚠️ mode=max is load-bearing: the default (mode=min) exports only the final stage's
# layers, so the `agentbuild` stage — the one that has to re-run — would never be a cache
# hit. image-manifest/oci-mediatypes are what GHCR accepts as a cache artifact.
CP_CACHE_REF="${CP_CACHE_REF:-}"
WS_CACHE_REF="${WS_CACHE_REF:-}"
cache_args() {  # $1 = cache ref ("" -> no args); prints nothing when unset
  [ -n "${1:-}" ] || return 0
  printf '%s\n' \
    "--cache-from" "type=registry,ref=$1" \
    "--cache-to" "type=registry,ref=$1,mode=max,image-manifest=true,oci-mediatypes=true"
}

# Which of the two images to build/push. Default `both` = every release ever made.
# `cp` / `ws` exist for the dev-image path (docs/log/72 §72.6): verifying ONE image on a
# real deployment should not pay for rebuilding the other, and for the workspace image
# that difference is ~12 minutes of QEMU. ⚠️ It changes only what is BUILT — the bundle
# below still pins both refs, because the deployment consumes them as a pair
# (ImageTag is shared, ADR 0045 決定 8).
ONLY=both
DO_BUILD=1; DO_SAVE=0; DO_PUSH=0
while [ $# -gt 0 ]; do
  case "$1" in
    --no-build) DO_BUILD=0 ;;
    --save)     DO_SAVE=1 ;;
    --push)     DO_PUSH=1 ;;
    --only)     ONLY="${2:?--only needs cp|ws|both}"; shift ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
  shift
done
case "$ONLY" in
  cp|ws|both) ;;
  *) echo "ERROR: --only takes cp, ws or both (got '$ONLY')" >&2; exit 2 ;;
esac
want_cp() { [ "$ONLY" = both ] || [ "$ONLY" = cp ]; }
want_ws() { [ "$ONLY" = both ] || [ "$ONLY" = ws ]; }

build_workspace() {
  local image="$1" languages="$2" cache_ref="$3"
  local args=(
    -t "$image"
    --build-arg "VERSION=$VERSION"
    --build-arg "AF_BUILD_SHA=$AF_BUILD_SHA"
    --build-arg "BAKE_AGENT_CLIS=$BAKE_AGENT_CLIS"
    --build-arg "BAKE_OPTIONAL_TOOLS=$BAKE_OPTIONAL_TOOLS"
    --build-arg "BAKE_LANGUAGE_TOOLCHAINS=$languages"
  )
  if [ -n "$WS_PLATFORMS" ]; then
    local ws_cache=()
    mapfile -t ws_cache < <(cache_args "$cache_ref")
    docker buildx build --platform "$WS_PLATFORMS" --push --provenance=false \
      "${args[@]}" ${ws_cache[@]+"${ws_cache[@]}"} "$ROOT/workspace"
  else
    docker build "${args[@]}" "$ROOT/workspace"
  fi
}

DIST="${DIST_DIR:-$HERE/dist}"
OUT="$DIST/agent-fleet-$VERSION"
rm -rf "$OUT"; mkdir -p "$OUT"

if [ "$DO_BUILD" = 1 ]; then
  # Same rule as the workspace image below: a multi-platform build produces a
  # manifest LIST, which buildx can only push. ⚠️ Both Dockerfiles pin their compiling
  # stages to $BUILDPLATFORM and cross-compile (docs/log/72 §72.3 for the CP's console
  # and Go stages; the workspace's `agentbuild` was brought in line later), so the second
  # architecture costs an emulated `apt-get install` and nothing else — do not
  # "simplify" that away.
  if ! want_cp; then
    echo "==> skip $CP_IMAGE (--only $ONLY)"
  elif [ -n "$CP_PLATFORMS" ]; then
    if [ "$DO_PUSH" != 1 ]; then
      echo "ERROR: CP_PLATFORMS needs --push (a manifest list cannot be loaded into the local docker)" >&2
      exit 1
    fi
    echo "==> buildx $CP_IMAGE (platforms=$CP_PLATFORMS, context=repo root${CP_CACHE_REF:+, cache=$CP_CACHE_REF}) -> pushed"
    mapfile -t cp_cache < <(cache_args "$CP_CACHE_REF")
    docker buildx build --platform "$CP_PLATFORMS" --push \
      -f "$ROOT/control-plane/Dockerfile" -t "$CP_IMAGE" \
      --build-arg "VERSION=$VERSION" \
      --build-arg "AF_BUILD_SHA=$AF_BUILD_SHA" \
      --provenance=false \
      ${cp_cache[@]+"${cp_cache[@]}"} \
      "$ROOT"
  else
    echo "==> build $CP_IMAGE (context=repo root)"
    docker build -f "$ROOT/control-plane/Dockerfile" -t "$CP_IMAGE" \
      --build-arg "VERSION=$VERSION" \
      --build-arg "AF_BUILD_SHA=$AF_BUILD_SHA" \
      "$ROOT"
  fi
  # The workspace image needs a second CPU architecture for its own reason: on the
  # ecs-ec2 runtime a slot can be Graviton (docs/log/70). That is a different question from
  # CP_PLATFORMS above (which architecture the CP's own Fargate task runs on, docs/log/72),
  # which is why the two are separate switches. WS_PLATFORMS is empty by default, so a
  # plain build is byte-for-byte what it has always been.
  #
  # ⚠️ A multi-platform build produces a manifest LIST, and buildx cannot `--load` one
  # into the local docker — it can only push it. So this path implies --push, and the
  # docker push below is skipped for the workspace image (it is already in the
  # registry, under the same tag, as an index).
  if ! want_ws; then
    echo "==> skip $WS_IMAGE (--only $ONLY)"
  else
    if [ -n "$WS_PLATFORMS" ] && [ "$DO_PUSH" != 1 ]; then
      echo "ERROR: WS_PLATFORMS needs --push (a manifest list cannot be loaded into the local docker)" >&2
      exit 1
    fi
    echo "==> build $WS_IMAGE (BAKE_AGENT_CLIS=$BAKE_AGENT_CLIS, BAKE_OPTIONAL_TOOLS=$BAKE_OPTIONAL_TOOLS)"
    build_workspace "$WS_IMAGE" 1 "$WS_CACHE_REF"
    if [ "$PUBLISH_ECS_WORKSPACE" = 1 ]; then
      echo "==> build $WS_ECS_IMAGE"
      build_workspace "$WS_ECS_IMAGE" 0 "${WS_CACHE_REF:+$WS_CACHE_REF-ecs}"
    fi
  fi
fi

echo "==> assemble deploy surface -> $OUT"
cp "$HERE/docker-compose.yml" "$HERE/docker-compose.macos.yml" "$HERE/Caddyfile" "$HERE/.env.example" \
   "$HERE/backup.sh" "$HERE/restore.sh" "$HERE/load-images.sh" "$HERE/update.sh" \
   "$HERE/README.md" "$ROOT/LICENSE" "$ROOT/NOTICE" "$OUT/"
# AWS deploy surface (docs/log/35 §35.2 A): ec2-single cfn + ecs cfn/ + runbooks.
# Explicitly strip local key material (gitignored) so it cannot slip into the bundle.
cp -R "$ROOT/deploy/aws" "$OUT/aws"
rm -f "$OUT"/aws/ec2-single/*-key "$OUT"/aws/ec2-single/*-key.pub "$OUT"/aws/ec2-single/*.pem
# Pin the bundle to this VERSION so `compose up` uses the released images by
# default (operators still override REGISTRY/VERSION in their .env).
sed -i "s/^VERSION=.*/VERSION=$VERSION/; s#^REGISTRY=.*#REGISTRY=$REGISTRY#; s#^WS_IMAGE=.*#WS_IMAGE=$WS_IMAGE#" "$OUT/.env.example"
# The READMEs index guide pages that are not in the bundle: pin every link that does not
# resolve inside it to the release tag (main for a non-release VERSION such as dev).
case "$VERSION" in [0-9]*.[0-9]*.[0-9]*) DOCS_REF="v$VERSION" ;; *) DOCS_REF=main ;; esac
md_specs=("README.md:deploy/compose/README.md")
while IFS= read -r -d "" m; do
  md_specs+=("${m#"$OUT"/}:deploy/${m#"$OUT"/}")
done < <(find "$OUT/aws" -name "*.md" -print0)
bash "$ROOT/deploy/release/pin-md-links.sh" pin "$OUT" "$DOCS_REF" - "${md_specs[@]}"

# ADR 0037: images are distributed through a registry. The save tar stays as a
# self-help path for hosts that cannot reach one — it is no longer published.
if [ "$DO_PUSH" = 1 ]; then
  echo "==> docker push $CP_IMAGE + $WS_IMAGE"
  case "$REGISTRY" in
    */*) ;;
    *) echo "ERROR: --push needs REGISTRY to be a real registry path (got '$REGISTRY')" >&2; exit 1 ;;
  esac
  if ! want_cp; then
    :
  elif [ -n "$CP_PLATFORMS" ]; then
    echo "    ($CP_IMAGE was pushed by buildx as a manifest list)"
  else
    docker push "$CP_IMAGE"
  fi
  if ! want_ws; then
    :
  elif [ -n "$WS_PLATFORMS" ]; then
    echo "    ($WS_IMAGE was pushed by buildx as a manifest list)"
  else
    docker push "$WS_IMAGE"
    if [ "$PUBLISH_ECS_WORKSPACE" = 1 ]; then
      docker push "$WS_ECS_IMAGE"
    fi
  fi
fi

if [ "$DO_SAVE" = 1 ]; then
  # ⚠️ A manifest list is not in the local docker at all, so there is nothing to save.
  # The air-gap tar stays single-architecture (the host's) on purpose — it is a
  # hand-off for one machine, not a distribution channel (ADR 0037).
  if [ -n "$WS_PLATFORMS" ] || [ -n "$CP_PLATFORMS" ]; then
    echo "ERROR: --save cannot be combined with WS_PLATFORMS/CP_PLATFORMS (a manifest list is never loaded locally)" >&2
    exit 1
  fi
  if [ "$ONLY" != both ]; then
    echo "ERROR: --save needs both images (got --only $ONLY)" >&2
    exit 1
  fi
  images=("$CP_IMAGE" "$WS_IMAGE")
  if [ "$PUBLISH_ECS_WORKSPACE" = 1 ]; then images+=("$WS_ECS_IMAGE"); fi
  echo "==> docker save (local hand-off) ${images[*]}"
  docker save "${images[@]}" | gzip > "$DIST/agent-fleet-images-$VERSION.tar.gz"
fi

echo "==> tar bundle"
tar -czf "$DIST/agent-fleet-$VERSION.tar.gz" -C "$DIST" "agent-fleet-$VERSION"
# Check the links where a reader meets them: in the unpacked archive.
chk="$(mktemp -d)"
tar -xzf "$DIST/agent-fleet-$VERSION.tar.gz" -C "$chk"
bash "$ROOT/deploy/release/pin-md-links.sh" check "$chk/agent-fleet-$VERSION"
rm -rf "$chk"

echo "==> SHA256SUMS"
(
  cd "$DIST"
  rm -f SHA256SUMS
  sums=("agent-fleet-$VERSION.tar.gz")
  [ "$DO_SAVE" = 1 ] && sums+=("agent-fleet-images-$VERSION.tar.gz")
  sha256sum "${sums[@]}" > SHA256SUMS
)

echo "==> done:"
echo "   bundle dir: $OUT"
echo "   bundle tar: $DIST/agent-fleet-$VERSION.tar.gz  ($(du -h "$DIST/agent-fleet-$VERSION.tar.gz" | cut -f1))"
[ "$DO_SAVE" = 1 ] && echo "   images tar: $DIST/agent-fleet-images-$VERSION.tar.gz  ($(du -h "$DIST/agent-fleet-images-$VERSION.tar.gz" | cut -f1))"
echo "   checksums:  $DIST/SHA256SUMS"
echo
if [ "$DO_PUSH" = 1 ]; then
  echo "next: images are in \$REGISTRY — publish the bundle, and make sure the"
  echo "      packages are public (a first push creates them private)."
else
  echo "next: re-run with --push to publish the images to \$REGISTRY ($REGISTRY),"
  echo "      or hand off an images tar with --save (load-images.sh on the target)."
fi
