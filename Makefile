# Makefile — the repository's quality gates.
#
# What a gate runs is written here and nowhere else: ci.yml and docs.yml set up the
# toolchains and services and then call these targets. Add or change a gate here, not as a
# command in one of those workflows.
#
#   make help        list the targets
#   make ci-quick    the scoped set AGENTS.md asks for before a push
#   make ci          the main gates in one run (the Go suites dominate the wall time)
#
# A green `make ci` does not guarantee a green CI: it ends by naming what it did not run.
# The workflows that spend an external LLM quota (e2e.yml and the *-contract.yml ones),
# the image builds and the nightly whole-module -race runs are not here at all.
#
# A target that lacks a toolchain fails and names it. The one exception is the git hook
# behind `pre-commit`, which warns and passes without gitleaks.

# Make 3.81 (the one macOS ships) ignores .SHELLFLAGS and .ONESHELL, so a failure inside a
# recipe's loop would be swallowed.
ifeq ($(filter oneshell,$(.FEATURES)),)
$(error GNU make 3.82 or newer is required (on macOS: brew install make, then use gmake))
endif

# bash, resolved from PATH with a fallback. .SHELLFLAGS below needs pipefail, and the
# .ONESHELL below needs a shell that is really bash: GNU make 4.4 will not exec
# `SHELL := /usr/bin/env bash` in that mode. Override with `make SHELL=/path/to/bash`.
SHELL := $(shell command -v bash 2>/dev/null || echo /bin/bash)
# -e and pipefail on every recipe. Two ways a red gate reads green here, both measured
# (AGENTS.md "Verifying your own work"): `gofmt -l` exits 0 while listing the unformatted
# files, and `cmd | tail` returns tail's status.
.SHELLFLAGS := -eu -o pipefail -c
# One shell for a whole recipe, so a counter or an `export` on one line reaches the next
# and multi-line loops work. Targets that must not rely on that wrap the change in a
# subshell — most of them do, so that a `cd` cannot leak into the next target.
.ONESHELL:

.DEFAULT_GOAL := help

# ---------------------------------------------------------------------------
# Tools. Override on the command line: `make ci GO=$HOME/.local/go/bin/go`.
# ---------------------------------------------------------------------------
GO     ?= go
NPM    ?= npm
PYTHON ?= python3
# The secret scans take the binary's location rather than its name; CI points this at the
# path .github/actions/install-gitleaks writes.
GITLEAKS ?= gitleaks

# Recipes `cd` into modules, so a GO= given as a relative path is made absolute.
ifneq ($(findstring /,$(GO)),)
override GO := $(abspath $(GO))
endif

# The repository's own scripts (vet-build-tags.sh, scan-forbidden.sh, memoryx-shard-smoke.sh)
# call `go` by name, so a GO= that names a path has to reach them through PATH too.
GO_BIN := $(shell command -v $(GO) 2>/dev/null)
ifeq ($(GO_BIN),)
GO_BIN := $(wildcard $(GO))
endif
ifneq ($(GO_BIN),)
export PATH := $(patsubst %/,%,$(dir $(GO_BIN))):$(PATH)
endif

# ---------------------------------------------------------------------------
# The Go modules are separate (docs/build/10 §10.4). MODULES scopes the Go targets, which
# is how each CI job runs only its own module: `make vet MODULES=memengine`.
# ---------------------------------------------------------------------------
GO_MODULES := control-plane workspace/agent memengine deploy/release/scan scripts/model-id-lint e2e
MODULES ?= $(GO_MODULES)
# A mistyped or empty list would leave the loops below with nothing to do, and so green.
ifeq ($(strip $(MODULES)),)
$(error MODULES is empty)
endif
ifneq ($(filter-out $(GO_MODULES),$(MODULES)),)
$(error unknown MODULES: $(filter-out $(GO_MODULES),$(MODULES)))
endif
# e2e/ holds nothing but build-tagged tests: `go build ./...` there matches no packages,
# and its tests need a running Control Plane (e2e.yml).
CODE_MODULES = $(filter-out e2e,$(MODULES))
# The modules that ship binaries.
PRODUCT_MODULES = $(filter control-plane workspace/agent,$(MODULES))

# The product root packages take 400-557 s in CI and internal/memoryx issues ~16,500 real
# git processes, hence the timeout (AGENTS.md "Running the Go tests").
GO_TEST_TIMEOUT ?= 20m
# Empty by default. The suites build packages in parallel and exhaust memory on a shared
# host: `make ci GO_TEST_ARGS="-p 2"` when it is busy.
GO_TEST_ARGS ?=

# The build tags workspace/agent's tagged files carry (ci.yml's workspace-agent job).
AGENT_BUILD_TAGS := contract contract_live contract_manual

# The packages with background goroutines, scoped to what fits a pull request: whole
# modules under -race are the nightly's job (go-race-nightly.yml). Measured -race -p 2 on a
# loaded 8-core host: memoryx 271 s, sessionx 183 s, mcpsrv 302 s.
RACE_PKGS_workspace/agent := ./internal/memoryx/ ./internal/sessionx/ ./internal/memreview/ ./internal/agents/opencode/
RACE_PKGS_control-plane   := ./internal/runtime/ ./internal/mcpsrv/

CONSOLE := console
# AGENTS.md: console/node_modules is ~350 MB per worktree and sessions usually get one
# worktree each, so a worktree whose lockfile matches the parent clone's shares its tree.
PARENT_CONSOLE ?= $(HOME)/repos/agent-fleet/console

# ---------------------------------------------------------------------------
# Helpers.
# ---------------------------------------------------------------------------

# $(1) the command, $(2) what to do when it is missing. Fails the target rather than
# turning the gate it belongs to into a skip.
require = command -v $(1) >/dev/null 2>&1 || { echo "$@: needs $(1), which is not on PATH ($(2))" >&2; exit 127; }

# $(1) the directories. gofmt -l lists the unformatted files and still exits 0, so the
# OUTPUT is the verdict; every module is checked before failing. gofmt is taken from
# GOROOT because it need not be on PATH beside `go`.
define gofmt_gate
	failed=
	for d in $(1); do
	  root=$$(cd $$d && $(GO) env GOROOT)
	  o=$$(cd $$d && "$$root/bin/gofmt" -l .)
	  if [ -n "$$o" ]; then echo "gofmt needed in $$d:"; echo "$$o"; failed=1; fi
	done
	[ -z "$$failed" ] && exit 0
	echo
	echo "gofmt is a hard gate (CONTRIBUTING, \"Ground rules\"). Fix it with 'make fmt'."
	exit 1
endef

# $(1) a list of test files, $(2) the patterns they must match, $(3) files run elsewhere.
# The lists are written out so that deleting or renaming a gate turns it red; this adds the
# other half, red for a test file that nobody listed.
require_listed = $(if $(filter-out $(1) $(3),$(wildcard $(2))),$(error $@: not listed in the Makefile: $(filter-out $(1) $(3),$(wildcard $(2))))) \
	for f in $(1); do [ -f "$$f" ] || { echo "$@: listed but missing: $$f" >&2; exit 1; }; done

# $(1) a node_modules directory. True when npm's record of that tree agrees with this
# checkout's lockfile (version and integrity) and the recorded packages are on disk;
# platform-specific optional packages may be absent.
tree_matches = node -e 'const fs = require("fs"), path = require("path"); \
	const [lock, tree] = process.argv.slice(1); \
	const read = (f) => JSON.parse(fs.readFileSync(f, "utf8")).packages; \
	const l = read(lock), h = read(path.join(tree, ".package-lock.json")); \
	const bad = Object.keys(h).some((k) => !l[k] || l[k].version !== h[k].version || l[k].integrity !== h[k].integrity || \
	    !fs.existsSync(path.join(tree, "..", k, "package.json"))) || \
	  Object.keys(l).some((k) => k && !l[k].optional && !h[k]); \
	process.exit(bad ? 1 : 0)' $(CONSOLE)/package-lock.json $(1) 2>/dev/null

# One console npm script. The working directory is not optional: from the repository root
# npx fetches a different vitest and vite.config.js stays inert, so the DOM tests fail
# with "document is not defined" (AGENTS.md "Running the Console tests").
npm_console = (cd $(CONSOLE) && $(NPM) $(1))

# Recipes share one memory-constrained machine, and the console targets share node_modules.
.NOTPARALLEL:

.PHONY: help tools hooks pre-commit \
	fmt fmt-check \
	vet vet-tags build build-arm64 test test-cp test-agent memoryx-smoke test-structural race race-full k8s-tests postgres-test \
	console console-install console-deps console-lint console-typecheck console-oxlint console-i18n console-models console-css-dup console-test console-build console-audit console-browser console-pdf-check console-doc-check \
	docs docs-tests docs-check docs-check-strict docs-stage docs-stage-test \
	model-id-lint forbidden migration-versions ci-changes shell-syntax deploy-tests workspace-tests confluence-golden \
	secrets secret-controls secret-hook-controls secret-history \
	ci-quick ci

##@ Meta

help: ## Show this help
	@awk 'BEGIN { FS = ":.*##" ; printf "\nUsage: make \033[36m<target>\033[0m\n" } \
	  /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5); next } \
	  /^[a-zA-Z0-9_.-]+:[^=]*##/ { printf "  \033[36m%-22s\033[0m %s\n", $$1, $$2 } \
	  END { print "" }' $(MAKEFILE_LIST)

tools: ## Report which toolchains the gates can run with
	@for t in go npm python3 git gitleaks chromium; do
	  case $$t in go) c="$(GO)" ;; npm) c="$(NPM)" ;; python3) c="$(PYTHON)" ;; gitleaks) c="$(GITLEAKS)" ;; *) c="$$t" ;; esac
	  if p="$$(command -v "$$c" 2>/dev/null)"; then printf '  %-12s %s\n' "$$t" "$$p"
	  else printf '  %-12s MISSING\n' "$$t"; fi
	done
	if command -v $(GO) >/dev/null 2>&1 && g="$$($(GO) env GOROOT)/bin/gofmt" && [ -x "$$g" ]; then
	  printf '  %-12s %s\n' gofmt "$$g"
	else
	  printf '  %-12s MISSING (ships with the Go toolchain)\n' gofmt
	fi

hooks: ## Install the git hooks (once per clone; worktrees share it)
	@git config core.hooksPath .githooks
	echo "installed core.hooksPath=.githooks (pre-commit, pre-push)"

pre-commit: ## Run .githooks/pre-commit over the staged content
	@exec .githooks/pre-commit

##@ Go (MODULES= scopes these)

fmt: ## Rewrite the Go files with gofmt
	@$(call require,$(GO),install Go or point GO= at it)
	for d in $(MODULES); do
	  root=$$(cd $$d && $(GO) env GOROOT)
	  (cd $$d && "$$root/bin/gofmt" -w .)
	done

fmt-check: ## The gofmt gate: red on a single unformatted file
	@$(call require,$(GO),install Go or point GO= at it)
	$(call gofmt_gate,$(MODULES))

vet: ## go vet ./...
	@$(call require,$(GO),install Go or point GO= at it)
	for d in $(MODULES); do
	  echo "== $$d"
	  # e2e/ is all build-tagged tests, so it needs the tag e2e.yml vets it with.
	  if [ $$d = e2e ]; then (cd $$d && $(GO) vet -tags e2e ./...)
	  else (cd $$d && $(GO) vet ./...); fi
	done

# Build-tagged files are outside the default build, so no gate above reaches them: an
# unused import in tagged code leaves every one green. control-plane has no tagged files,
# and passing no tag declares "there should be none", so this goes red as soon as one
# appears. Do not turn that into "add the tag when one shows up".
vet-tags: ## go vet over the build-tagged files of the product modules
	@$(call require,$(GO),install Go or point GO= at it)
	for d in $(PRODUCT_MODULES); do
	  case $$d in
	    control-plane) (cd control-plane && ../scripts/vet-build-tags.sh) ;;
	    workspace/agent) (cd workspace/agent && ../../scripts/vet-build-tags.sh $(AGENT_BUILD_TAGS)) ;;
	  esac
	done

build: ## go build ./...
	@$(call require,$(GO),install Go or point GO= at it)
	for d in $(CODE_MODULES); do echo "== $$d"; (cd $$d && $(GO) build ./...); done

# A host build only proves the host's architecture. unix.Stat_t is a different struct per
# architecture (Blksize is int64 on amd64 and int32 on arm64), so code touching syscall
# structs can compile here and fail on Graviton (docs/log/70 §70.9). Both product binaries
# ship to arm64 slots. CGO_ENABLED=0 matches how the images build them.
build-arm64: ## Cross-compile the product modules for linux/arm64
	@$(call require,$(GO),install Go or point GO= at it)
	for d in $(PRODUCT_MODULES); do
	  echo "== $$d (linux/arm64)"
	  (cd $$d && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build ./...)
	done

# -timeout: the control-plane root package alone takes 400-557 s on main, close to go
# test's default 10 minutes, and memoryx stretches to minutes on a loaded host.
test: ## go test ./... (the control-plane suite is the slow one)
	@$(call require,$(GO),install Go or point GO= at it)
	for d in $(CODE_MODULES); do
	  echo "== $$d"
	  (cd $$d && $(GO) test $(GO_TEST_ARGS) -timeout $(GO_TEST_TIMEOUT) ./...)
	done

test-cp: ## The Control Plane suite only
	@$(MAKE) --no-print-directory test MODULES=control-plane

test-agent: ## The Workspace agent suite and the memoryx shard smoke
	@$(MAKE) --no-print-directory test memoryx-smoke MODULES=workspace/agent

# The sharded runner's own tests cannot catch a runner that swallows a failing child, so
# this checks it from outside.
memoryx-smoke: ## The memoryx shard runner's smoke test
	@$(call require,$(GO),install Go or point GO= at it)
	(cd workspace/agent && ../../scripts/memoryx-shard-smoke.sh)

test-structural: ## The golden / contract / catalog tests AGENTS.md lists before a push
	@$(call require,$(GO),install Go or point GO= at it)
	(cd workspace/agent && $(GO) test -count=1 -run TestEveryStateStoreIsInEntries ./internal/statemig/)
	(cd control-plane && $(GO) test -count=1 -run 'TestWireMapGolden|TestMainFilesAllowlist|TestRouteTableGolden' .)
	(cd workspace/agent && $(GO) test -count=1 -run 'TestWireMapGolden|TestMainFilesAllowlist|TestRouteCatalogSnapshot|TestEveryTestBinaryIsGuarded|TestRouteTableGolden' .)

race: ## go test -race on the goroutine-heavy packages of the product modules
	@$(call require,$(GO),install Go or point GO= at it)
	$(if $(strip $(PRODUCT_MODULES)),,$(error race needs a product module in MODULES))
	$(foreach m,$(PRODUCT_MODULES),(cd $(m) && $(GO) test -race -p 2 -count=1 -timeout $(GO_TEST_TIMEOUT) $(RACE_PKGS_$(m)))
	)

race-full: ## Whole product modules under -race (an hour or more; for chasing a flake)
	@$(call require,$(GO),install Go or point GO= at it)
	for d in $(PRODUCT_MODULES); do (cd $$d && $(GO) test -race -p 2 -count=1 -timeout 120m ./...); done

# The envtest cases skip without kube-apiserver, etcd and kube-controller-manager, so
# `test` does not run them. This installs the pinned binaries and makes their absence a
# failure: otherwise the controller timing, the `restricted` admission and the CP's RBAC
# are never checked.
k8s-tests: ## The kubernetes adapter against a real control plane (installs the envtest binaries)
	@$(call require,$(GO),install Go or point GO= at it)
	./deploy/local/k8s-test-binaries.sh
	(cd control-plane && AF_K8S_TEST_REQUIRED=1 $(GO) test -count=1 -v -run 'TestKubernetesEnv' ./internal/runtime/)

# A quick subset for local use. CI instead runs the whole control-plane suite with a
# database, which `AF_TEST_DATABASE_URL=… make test-cp` reproduces.
postgres-test: ## The Postgres migration and dialect tests (AF_TEST_DATABASE_URL)
	@$(call require,$(GO),install Go or point GO= at it)
	if [ -z "$${AF_TEST_DATABASE_URL:-}" ]; then
	  echo "postgres-test: set AF_TEST_DATABASE_URL (in a Workspace: af-db url)" >&2; exit 127
	fi
	# -count=1 defeats the test cache: a cached `ok` proves nothing (docs/build/10 §10.4).
	(cd control-plane && $(GO) test -count=1 -run 'TestPostgres|TestSchemaDialectParity' ./...)

##@ Console

console-install: ## npm ci in console/
	@$(call require,$(NPM),install Node 22 or point NPM= at it)
	# Never `npm ci` through a shared link: it empties the other clone's tree.
	if [ -L $(CONSOLE)/node_modules ]; then rm -f $(CONSOLE)/node_modules; fi
	(cd $(CONSOLE) && $(NPM) ci --prefer-offline)

console-deps: ## Make console/node_modules match the lockfile (share the parent clone's, or install)
	@$(call require,$(NPM),install Node 22 or point NPM= at it)
	nm=$(CONSOLE)/node_modules
	shared=$(PARENT_CONSOLE)/node_modules
	# Sharing also needs identical lockfiles (AGENTS.md).
	shareable() { cmp -s $(CONSOLE)/package-lock.json $(PARENT_CONSOLE)/package-lock.json && $(call tree_matches,"$$shared"); }
	# -ef, not the link's text: a relative link to the parent is the same shared tree.
	if [ -L $$nm ] && [ $$nm -ef "$$shared" ]; then
	  if shareable; then echo "$$nm: shared from $(PARENT_CONSOLE)"; exit 0; fi
	elif $(call tree_matches,$$nm); then
	  echo "$$nm: matches the lockfile"; exit 0
	fi
	# A link here is stale or dangling. -f without a trailing slash removes only the link.
	if [ -L $$nm ]; then rm -f $$nm; fi
	if [ ! -e $$nm ] && shareable; then
	  ln -s "$$shared" $$nm
	  echo "$$nm: shared from $(PARENT_CONSOLE)"
	else
	  (cd $(CONSOLE) && $(NPM) ci --prefer-offline)
	fi

console-typecheck: console-deps ## tsc
	$(call npm_console,run typecheck)

# rules-of-hooks only (oxlint, since typescript-eslint cannot load TypeScript 7): a hook
# below an early return blacks out the whole Console.
console-oxlint: console-deps ## oxlint
	$(call npm_console,run lint)

console-i18n: console-deps ## The i18n lint
	$(call npm_console,run i18n:lint)

# The Go half is model-id-lint; both read scripts/model-id-lint/patterns.txt.
console-models: console-deps ## No model id outside src/lib/modelFallbacks.ts
	$(call npm_console,run models:lint)

# A ceiling, not zero (ADR 0124 Phase 0): a new class name defined in a second stylesheet
# fails; a fall never does.
console-css-dup: console-deps ## The css duplicate ceiling
	$(call npm_console,run css:dup:ci)

console-lint: console-typecheck console-oxlint console-i18n console-models console-css-dup ## All of the above

console-test: console-deps ## vitest, both projects
	$(call npm_console,test)

console-build: console-deps ## The production build
	$(call npm_console,run build)

console-audit: console-deps ## npm audit, shipped dependencies only, high and above
	$(call npm_console,audit --omit=dev --audit-level=high)

# What jsdom cannot measure: pdf:check looks at canvas pixels and the serving of the
# bundled assets, doc:check at the WASM initialising and converting OOXML (docs/log/82).
# Where Chromium cannot use its sandbox (CI runners), set SHOTS_NO_SANDBOX=1.
console-pdf-check: console-deps ## The PDF viewer in a real browser (needs chromium)
	$(call npm_console,run pdf:check)

console-doc-check: console-deps ## The document viewer in a real browser (needs chromium)
	$(call npm_console,run doc:check)

console-browser: console-pdf-check console-doc-check ## Both real-browser checks

console: console-lint console-test console-build ## Lint, test and build the Console

##@ Docs

DOCS_TESTS := \
	scripts/test_catalog_diff_check.py \
	scripts/test_docs_check.py \
	scripts/test_ja_notation_normalize.py \
	scripts/test_ja_term_tools.py \
	scripts/test_workspace_image.py

docs-tests: ## The regression tests of the documentation and image tooling
	@$(call require,$(PYTHON),install python3)
	$(call require_listed,$(DOCS_TESTS),scripts/test_*.py)
	for f in $(DOCS_TESTS); do $(PYTHON) -m unittest discover -s scripts -p "$${f##*/}"; done

docs-check: ## The structural conventions of docs/ (docs/CONVENTIONS.md)
	@$(call require,$(PYTHON),install python3)
	$(PYTHON) scripts/docs-check.py

docs-check-strict: ## The warn-level checks too (informational)
	@$(call require,$(PYTHON),install python3)
	$(PYTHON) scripts/docs-check.py --strict

# Builds the shipped tree the way the image builds do: stage-docs.sh fails on a release
# note whose link would be dead in the staged copy and on a ledger version without notes,
# which would otherwise first surface when a Control Plane image is built.
docs-stage: ## Stage the shipped docs into a temporary directory
	@stage="$$(mktemp -d)"; trap 'rm -rf "$$stage"' EXIT
	deploy/release/stage-docs.sh "$$stage"

# The staging rewrites prose links only; a link inside code must ship as written.
docs-stage-test: ## The stage-docs / pin-md-links regression
	@deploy/local/stage-docs-test.sh

docs: docs-tests docs-check docs-stage docs-stage-test ## What docs.yml gates on

##@ Repository checks

# Its own module, so it scans both product modules at once; its tests carry the positive
# and negative controls.
model-id-lint: ## No model-id literal in the product Go code outside modelfallback
	@$(call require,$(GO),install Go or point GO= at it)
	(cd scripts/model-id-lint && $(GO) run .)

# A git archive, not the working directory: reading the tree directly picks up unreachable
# pre-rewrite objects and reports them as false positives. So HEAD is what gets scanned;
# what you are about to commit is the pre-commit hook's job.
forbidden: ## The forbidden-token scanner over the tracked tree at HEAD
	@$(call require,$(GO),install Go or point GO= at it)
	tmp="$$(mktemp -d)"; trap 'rm -rf "$$tmp"' EXIT
	git archive --format=tar HEAD > "$$tmp/src.tar"
	deploy/release/scan-forbidden.sh "$$tmp/src.tar"

migration-versions: ## Self-test of scripts/migration-versions.sh (needs the full history)
	@./scripts/migration-versions-test.sh

ci-changes: ## Self-test of scripts/ci-changes.sh, the PR path classifier
	@./scripts/ci-changes-test.sh

shell-syntax: ## bash -n over every tracked shell script
	@n=0; fail=0
	# Assigned first: a failing `git` inside `for … in $(…)` would check nothing and pass.
	files="$$(git ls-files '*.sh')"
	[ -n "$$files" ] || { echo "shell-syntax: no shell scripts found" >&2; exit 1; }
	for f in $$files; do
	  n=$$((n+1))
	  if ! err=$$(bash -n "$$f" 2>&1); then echo "syntax: $$f"; echo "$$err" | sed 's/^/    /'; fail=1; fi
	done
	echo "shell-syntax: $$n files checked"
	[ "$$fail" = 0 ] || exit 1

# The deployment scripts run in full only against real AWS / GCP, so these cover the
# branches reachable with the cloud CLIs stubbed, plus offline template checks; why each one
# exists is in its header. Every one runs even after a failure, and the failures are named
# at the end. Run as `./x`, so a lost execute bit fails too.
DEPLOY_TESTS := \
	deploy/aws/ecs/capture-restore-test.sh \
	deploy/local/apt-pin-bump-test.sh \
	deploy/local/apt-pin-check-test.sh \
	deploy/local/cfn-alb-attributes-test.py \
	deploy/local/cfn-ascii-test.sh \
	deploy/local/cfn-cp-data-efs-test.py \
	deploy/local/cfn-cp-ec2-scope-test.py \
	deploy/local/cfn-cp-kms-scope-test.py \
	deploy/local/cfn-cp-settings-env-test.py \
	deploy/local/cfn-cp-tag-fence-test.py \
	deploy/local/cfn-efs-policy-test.py \
	deploy/local/cfn-egress-archive-test.py \
	deploy/local/cfn-egress-gateway-test.py \
	deploy/local/cfn-exec-role-split-test.py \
	deploy/local/cfn-iam-policy-size-test.py \
	deploy/local/cfn-mcp-env-test.py \
	deploy/local/cfn-network-upgrade-test.py \
	deploy/local/cfn-pause-save-test.py \
	deploy/local/cfn-provided-routes-test.py \
	deploy/local/cfn-s3-endpoint-test.py \
	deploy/local/cfn-template-size-test.py \
	deploy/local/cfn-workspace-dek-test.py \
	deploy/local/claude-route-overrides-stub-test.sh \
	deploy/local/cli-drift-stub-test.sh \
	deploy/local/cli-drift-warn-stub-test.sh \
	deploy/local/cli-fragment-check-stub-test.sh \
	deploy/local/cli-manifest-stub-test.sh \
	deploy/local/cli-pin-bump-stub-test.sh \
	deploy/local/comfyui-lan-stub-test.sh \
	deploy/local/compose-backup-stub-test.sh \
	deploy/local/compose-update-stub-test.sh \
	deploy/local/dev-deploy-stub-test.sh \
	deploy/local/dist-stub-test.sh \
	deploy/local/dockerfile-comment-lang-test.sh \
	deploy/local/ecs-lifecycle-stub-test.sh \
	deploy/local/efs-backup-check-stub-test.sh \
	deploy/local/engine-sidecar-test.sh \
	deploy/local/gke-pause-stub-test.sh \
	deploy/local/harness-teardown-stub-test.sh \
	deploy/local/ingest-fetch-test.sh \
	deploy/local/install-ecs-stub-test.sh \
	deploy/local/macos-acceptance-stub-test.sh \
	deploy/local/opencode-drop-v1-test.sh \
	deploy/local/release-build-sha-stub-test.sh \
	deploy/local/release-ecr-stub-test.sh \
	deploy/local/release-gate-check-stub-test.sh \
	deploy/local/republish-stub-test.sh \
	deploy/local/set-kiro-ci-auth-stub-test.sh \
	deploy/local/vuln-scan-report-test.sh

deploy-tests: ## Every deployment script test
	@$(call require_listed,$(DEPLOY_TESTS),deploy/local/*-test.sh deploy/aws/ecs/*-test.sh deploy/local/*-test.py,deploy/local/stage-docs-test.sh deploy/local/keep-relocate-test.sh)
	failed=
	run() { name=$$1; shift; echo "== $$name"; "$$@" || failed="$$failed $$name"; }
	for f in $(DEPLOY_TESTS); do
	  case "$$f" in *.py) run $$f $(PYTHON) "$$f" ;; *) run $$f "./$$f" ;; esac
	done
	# The workspace egress policy is generated: a hand edit that lets one block cover a
	# node address reopens every node to workspaces (ADR 0106).
	run egress-blocks $(PYTHON) deploy/kubernetes/egress-blocks.py
	# Fails when a CLI name that only a workflow, the Dockerfile or Go source can hold stops
	# matching cli-manifest.psv (no network).
	run cli-drift-tables ./deploy/local/cli-drift-check.sh --tables
	if [ -n "$$failed" ]; then
	  echo; echo "deploy-tests: FAILED:"
	  for f in $$failed; do echo "  $$f"; done
	  exit 1
	fi

# Not Go, but what dies when these break is the Workspace: the boot path, and the auth
# wrappers where a token meets an exec. The golden test needs the real CLI, so it is
# confluence-golden's.
WORKSPACE_TESTS := \
	workspace/af-arch-repair-test.sh \
	workspace/bkt-auth-wrapper-test.sh \
	workspace/confluence-auth-wrapper-test.sh \
	workspace/dockerfile-fontconfig-cache-test.sh \
	workspace/entrypoint-boot-install-test.sh \
	workspace/entrypoint-boot-status-test.sh \
	workspace/jira-auth-wrapper-test.sh

workspace-tests: ## The workspace shell script gates
	@$(call require_listed,$(WORKSPACE_TESTS),workspace/*-test.sh,workspace/confluence-convert-golden-test.sh)
	for f in workspace/entrypoint.sh workspace/*-wrapper.sh workspace/af-arch-repair.sh $(WORKSPACE_TESTS); do bash -n "$$f"; done
	./deploy/local/keep-relocate-test.sh
	for f in $(WORKSPACE_TESTS); do echo "== $$f"; "./$$f"; done

# The pinned CLI converts Markdown for every page an agent writes, with nothing of ours in
# between: a bump that leaves `**` literal next to Japanese or Korean fails only here.
confluence-golden: ## The pinned confluence-cli's Markdown goldens (installs that CLI)
	@$(call require,$(NPM),install Node 22 or point NPM= at it)
	v="$$(sed -n 's/^ARG CONFLUENCE_CLI_VERSION=//p' workspace/Dockerfile)"
	[ -n "$$v" ] || { echo "confluence-golden: no CONFLUENCE_CLI_VERSION in workspace/Dockerfile" >&2; exit 1; }
	prefix="$$(mktemp -d)"; trap 'rm -rf "$$prefix"' EXIT
	$(NPM) install -g --prefix "$$prefix" "confluence-cli@$$v"
	AF_CONFLUENCE_REAL="$$prefix/bin/confluence" ./workspace/confluence-convert-golden-test.sh

##@ Secrets (need gitleaks)

# Which refs the history scan covers: `pr` (what HEAD reaches) or `all` (scripts/secret-scan.sh).
SECRET_SCOPE ?= all

# Resolves GITLEAKS to a path and puts its directory on PATH, where the hooks look it up.
use_gitleaks = gbin="$$(command -v "$(GITLEAKS)" 2>/dev/null || true)"; \
	[ -n "$$gbin" ] || { echo "$@: needs gitleaks (GITLEAKS='$(GITLEAKS)')" >&2; exit 127; }; \
	export GITLEAKS="$$gbin" PATH="$$(dirname "$$gbin"):$$PATH"

secret-controls: ## The controls of the secret scan and sweep scripts
	@$(use_gitleaks)
	./scripts/secret-scan-test.sh
	./scripts/secret-sweep-issue-test.sh
	./scripts/secret-sweep-test.sh

# The script prints SKIP and exits 0 without gitleaks, so the last line has to be "ok".
secret-hook-controls: ## The controls of the git hooks' gitleaks half
	@$(use_gitleaks)
	out="$$(./scripts/gitleaks-hooks-test.sh)"; echo "$$out"
	[ "$$(printf '%s\n' "$$out" | tail -n 1)" = ok ] || { echo "$@: the output did not end in ok" >&2; exit 1; }

secret-history: ## gitleaks over the git history (SECRET_SCOPE=pr|all)
	@$(use_gitleaks)
	./scripts/secret-scan.sh "$(SECRET_SCOPE)"

secrets: secret-controls secret-hook-controls secret-history ## All three

##@ Composites

ci-quick: fmt-check vet vet-tags test-structural pre-commit ## What AGENTS.md asks for before a push
	@echo
	echo "ci-quick: passed. Scope a suite with, for example,"
	echo "  make test-cp GO_TEST_ARGS='-count=1 -run TestMemo'"

ci: fmt-check vet vet-tags ci-changes migration-versions shell-syntax docs model-id-lint forbidden build build-arm64 test memoryx-smoke console deploy-tests workspace-tests ## The main gates in one run
	@echo
	echo "ci: the gates above passed. CI also runs these, which 'ci' does NOT:"
	echo "  make secrets            gitleaks controls and history (needs gitleaks)"
	echo "  make console-audit      npm audit (needs the npm registry)"
	echo "  make console-browser    the real-browser checks (needs chromium)"
	echo "  make confluence-golden  the pinned confluence-cli (needs the npm registry)"
	echo "  make race               go test -race on the goroutine-heavy packages"
	echo "  make k8s-tests          the kubernetes adapter against envtest"
	echo "and the control-plane suite with a database: set AF_TEST_DATABASE_URL, or its"
	echo "Postgres tests skip."
