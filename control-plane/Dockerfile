# Control Plane image (P3-10 stage 1). Multi-stage, self-contained:
#   1. console  — builds the Vite + React Console into /app/console (served no-store)
#   2. build    — compiles the CP into a static binary (CGO off; modernc/sqlite is pure Go)
#   3. docs     — stages the user guide (deploy/release/stage-docs.sh)
#   4. runtime  — debian-slim + the `docker` CLI for docker-out-of-docker (DooD)
#
# Build context is the REPO ROOT (needs console/, control-plane/, guide/ and deploy/):
#   docker build -f control-plane/Dockerfile -t agent-fleet/control-plane:dev .
# or via deploy/compose/docker-compose.yml (`build.context: ../..`).
#
# DooD note: the CP shells out to `docker` (runtime.go) against the HOST daemon
# via the mounted /var/run/docker.sock — see docs/log/p3-10-packaging.md §20.3.
#
# Multi-architecture (docs/log/72). One tag, one manifest list, amd64 + arm64 — so a
# deployment can put the CP on Graviton without a second image reference. The two
# expensive stages are deliberately PINNED TO THE BUILDER'S OWN ARCHITECTURE:
#
#   - console  — its output is JavaScript and CSS. There is no such thing as an
#                arm64 `dist`, so building it twice would buy nothing and cost a
#                full emulated Vite run.
#   - build    — CGO is off, so `GOARCH=$TARGETARCH` cross-compiles natively. Go
#                needs no cross toolchain for that; emulating the compiler instead
#                would be the single most expensive thing in this file.
#
# Only the runtime stage (debian + apt) is built per target, and that is the part
# that is download-bound rather than compute-bound. ⚠️ Dropping either
# `--platform=$BUILDPLATFORM` still produces a CORRECT image — it just silently
# runs the compiler under QEMU, so the cost shows up as build minutes, not as a
# failure (docs/log/72 §72.3).
# syntax=docker/dockerfile:1

# --- 1. console (Vite + React) ----------------------------------------------
# Native on the builder: the artifact is architecture-independent (see above).
# Same Go as every go.mod `go` directive and the Workspace image's GO_VERSION: bump them together.
# Declared before the first FROM so the `build` stage's FROM line can read it.
ARG GO_VERSION=1.27.5
# go-licenses collects the linked modules' licence notices; same pin as workspace/Dockerfile
# (workspace/go-licenses-dockerfile-test.sh).
ARG GO_LICENSES_VERSION=2.0.1
FROM --platform=$BUILDPLATFORM node:22-trixie AS console
WORKDIR /src/console
COPY console/package.json console/package-lock.json ./
RUN npm ci
COPY console/ ./
# The commit the Console stamp shows as `<time> (<sha>)` (console/vite.config.js reads
# AF_BUILD_SHA). Without it the stamp has no SHA: the build context has no .git
# (.dockerignore) for vite's `git rev-parse` fallback. Declared after `npm ci` so a new
# commit does not invalidate the dependency layer.
ARG AF_BUILD_SHA=
# mermaid/marp are heavy; raise the Node heap so the prod build doesn't OOM.
RUN NODE_OPTIONS=--max-old-space-size=4096 npm run build   # -> /src/console/dist

# --- 2. control-plane (Go) ---------------------------------------------------
# go-licenses is a build-time tool only (see workspace/Dockerfile's golicenses stage).
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-trixie AS golicenses
ARG GO_LICENSES_VERSION
ENV GOTOOLCHAIN=local
RUN GOBIN=/out go install "github.com/google/go-licenses/v2@v${GO_LICENSES_VERSION}"

# Native on the builder, cross-compiling to the target: see the header.
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-trixie AS build
WORKDIR /src/control-plane
COPY control-plane/go.mod control-plane/go.sum ./
RUN go mod download
COPY control-plane/ ./
# Static binary: modernc.org/sqlite is pure Go, so CGO can stay off. Migrations
# (migrations/*.sql) are go:embed'd into the binary — no external files needed.
# VERSION stamps the binary (startup log + GET /api/version, docs/log/35 §35.6.1);
# only the release pipeline passes a real value — dev builds stay "dev".
ARG VERSION=dev
# TARGETARCH is supplied by BuildKit (amd64 / arm64) and maps 1:1 onto GOARCH. It
# is empty for a plain `docker build` on the classic builder, so fall back to the
# builder's own GOARCH rather than to a hardcoded one — an empty GOARCH would
# otherwise mean "amd64" on any host and quietly mis-build on an arm64 laptop.
ARG TARGETARCH
# disable_grpc_modules drops the gRPC transport of the GCS client (the egress archive uses
# its HTTP one): measured, -13 MB on the stripped binary.
RUN CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH:-$(go env GOARCH)}" \
    go build -trimpath -tags=disable_grpc_modules -ldflags="-s -w -X main.buildVersion=${VERSION}" -o /out/af-cp .
# The linked Go modules' licence notices, collected with the build's GOARCH and tag (they pick the
# module graph). Our own packages are left out: their licence is the product's (LICENSE, NOTICE).
# The script lives in workspace/ and is the one file of it in this context (.dockerignore).
COPY --from=golicenses /out/go-licenses /opt/go-licenses/go-licenses
COPY workspace/go-licenses-collect.sh /opt/go-licenses/collect.sh
RUN CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH:-$(go env GOARCH)}" GOFLAGS=-tags=disable_grpc_modules \
    GO_LICENSES=/opt/go-licenses/go-licenses GO_LICENSES_IGNORE=github.com/k-k1/agent-fleet \
    /opt/go-licenses/collect.sh /out/licenses .

# --- 3. the user guide -------------------------------------------------------
# The tree a workspace receives: guide/ plus the runbooks and the release history,
# staged by the same script the native tar uses. It runs here rather than before the
# build so that every way of building this file ships the guide: `docker compose up
# --build` has no hook to run a script first, and an image without the guide leaves
# the Console's user-guide button and the in-container agents with nothing to read.
# A missing guide/, runbook or release note fails the build rather than shipping a gap.
# Architecture-independent text, so native on the builder like the stages above.
#
# Only the script's inputs are copied, never deploy/ whole: a working copy can hold
# gitignored key material there (deploy/aws/ec2-single/*-key), and an intermediate
# layer is not private — release.sh's CP_CACHE_REF exports every layer with mode=max.
# The runbook list mirrors RUNBOOKS in stage-docs.sh, which fails the build if one
# listed there is not copied here.
FROM --platform=$BUILDPLATFORM debian:trixie-slim AS docs
WORKDIR /src
COPY guide/                             guide/
COPY deploy/release/stage-docs.sh       deploy/release/
COPY deploy/release/md-links.awk        deploy/release/
COPY deploy/release/notes/              deploy/release/notes/
COPY deploy/compose/README.md           deploy/compose/
COPY deploy/native/README.md            deploy/native/
COPY deploy/local/README-wsl.md         deploy/local/
COPY deploy/aws/ecs/README.md           deploy/aws/ecs/
COPY deploy/aws/ec2-single/README.md    deploy/aws/ec2-single/
COPY deploy/kubernetes/README.md        deploy/kubernetes/
RUN bash deploy/release/stage-docs.sh /out/docs

# --- 4. runtime --------------------------------------------------------------
FROM debian:trixie-slim
# Links the GHCR package to this repository (ADR 0037): the container registry
# resolves org.opencontainers.image.source to decide which repo a package belongs
# to, which is what puts the README on the package page and lets the package
# inherit the repository's access. Without it the package is orphaned.
LABEL org.opencontainers.image.source="https://github.com/k-k1/agent-fleet" \
      org.opencontainers.image.description="Agent Fleet control plane — web console for running AI coding agents as a managed fleet" \
      org.opencontainers.image.licenses="Apache-2.0"
# git provides git-http-backend (/usr/lib/git-core/git-http-backend), which the
# CP wraps to self-host tenant repos over smart-HTTP (docs/reference/internal-git-provider).
# The upgrade takes Debian security fixes for packages the base already ships: the
# debian:trixie-slim tag is refreshed only every few weeks, so without it a rebuild keeps a
# fixed CVE (zlib1g CVE-2026-85091 survived the 0.47.0 rebuild that way). --error-on=any
# fails the build when an index cannot be fetched, instead of upgrading against a partial one.
RUN apt-get update --error-on=any \
 && apt-get upgrade -y --no-install-recommends \
 && apt-get install -y --no-install-recommends ca-certificates git \
 && rm -rf /var/lib/apt/lists/*
# docker CLI (DooD). Pulled from the official docker image so it matches the
# host engine's client; pin the major to keep releases reproducible.
# ⚠️ No --platform here, unlike the two build stages above: this is a BINARY that
# has to execute inside the image, so it must follow the target, not the builder.
# BuildKit resolves an unqualified `--from=<image>` at the target platform, which
# is exactly what is wanted — pinning it to $BUILDPLATFORM would ship an amd64
# `docker` inside the arm64 image and fail with `Exec format error` at first use.
COPY --from=docker:29-cli /usr/local/bin/docker /usr/local/bin/docker
COPY --from=build         /out/af-cp            /usr/local/bin/af-cp
COPY --from=build         /out/licenses         /usr/local/share/doc/af-cp/licenses
COPY --from=console       /src/console/dist     /app/console
# The user guide, baked so the CP can stage it into each Workspace container at start
# (internal/guidestage).
COPY --from=docs          /out/docs/            /usr/local/share/agent-fleet/docs/
# HOME is set so the docker CLI has a writable config dir when the container runs
# as an arbitrary uid (compose sets user: "1000:1000"; that uid has no /etc/passwd
# home). CONSOLE_DIR points the CP at the baked-in Console assets.
ENV HOME=/tmp \
    CONSOLE_DIR=/app/console \
    CP_ADDR=127.0.0.1:8099
EXPOSE 8099
ENTRYPOINT ["/usr/local/bin/af-cp"]
