# Makefile — the repository's quality gates behind one command.
#
# Nothing here invents a check: every target is a step ci.yml, docs.yml or
# .githooks/pre-commit already runs. The reason the file exists is AGENTS.md "Before a
# push" — that list used to mean reproducing the workflows by hand, and a hand copy
# drifts the moment one of them changes. When you add a gate to a workflow, add it here
# in the same change.
#
#   make help        list the targets and what each one costs
#   make ci-quick    the scoped set AGENTS.md asks for before a push (minutes)
#   make ci          the whole local mirror of CI (the Go suites dominate the wall time)
#
# Out of scope on purpose: the workflows that spend an external LLM quota (e2e.yml and
# the *-contract.yml ones), the image builds, and the nightly whole-module -race runs.
# CONTRIBUTING "Commits & PRs" is the authority on that split.
#
# A gate that could not run has not passed, so no target reports a missing tool as a
# skip: each one fails, naming the tool. The targets that need something a laptop or a
# Workspace may not have (gitleaks, chromium, the npm registry, a real Postgres,
# kube-apiserver, a published CLI) are grouped under "opt-in" and are left out of `ci`,
# which lists at the end exactly which of them it did not run.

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
# scripts/secret-scan.sh takes the binary's location rather than its name; its own
# default (/tmp/gitleaks) is where .github/actions/install-gitleaks puts it.
GITLEAKS ?= gitleaks

# The repository's own scripts (vet-build-tags.sh, scan-forbidden.sh, memoryx-shard-smoke.sh,
# the model-id lint) call `go` by name, so a GO= that names a path — CONTRIBUTING says the
# dev host keeps Go at $HOME/.local/go/bin — has to reach them through PATH and not only
# through the recipes below.
GO_BIN := $(shell command -v $(GO) 2>/dev/null)
ifeq ($(GO_BIN),)
GO_BIN := $(wildcard $(GO))
endif
ifneq ($(GO_BIN),)
export PATH := $(patsubst %/,%,$(dir $(GO_BIN))):$(PATH)
endif

# ---------------------------------------------------------------------------
# What "the tree" is. The Go modules are separate (docs/build/10 §10.4), so these lists
# are the one place the per-module gates below agree on.
# ---------------------------------------------------------------------------
GO_MODULES         := control-plane workspace/agent memengine e2e deploy/release/scan scripts/model-id-lint
# The modules with a buildable package. e2e/ is not one: every file in it is a build-tagged
# test, so `go build ./...` there matches no packages and `go vet ./...` exits 1 with "no
# packages to vet". gofmt is file-based and still covers it, and `vet` below gives e2e the
# `-tags e2e` its own workflow uses.
GO_CODE_MODULES    := control-plane workspace/agent memengine deploy/release/scan scripts/model-id-lint
# The two product modules ci.yml gates on gofmt / vet / build / test. e2e/ is not tested
# here either: its tests need a running Control Plane, which is e2e.yml's job and spends
# image build time.
GO_PRODUCT_MODULES := control-plane workspace/agent
# Dependency-free modules with no go.sum, so `go test` there is seconds (ci.yml sets
# `cache: false` for the same reason).
GO_TOOL_MODULES    := memengine deploy/release/scan scripts/model-id-lint

# The product root packages take 400-557 s in CI and internal/memoryx issues ~16,500 real
# git processes, so the timeout CI passes stays (AGENTS.md "Running the Go tests").
GO_TEST_TIMEOUT ?= 20m
# Empty by default. The suites build packages in parallel and exhaust memory on a shared
# host: `make ci GO_TEST_ARGS="-p 2"` when it is busy.
GO_TEST_ARGS ?=

# The build tags workspace/agent's tagged files carry (ci.yml's workspace-agent job).
AGENT_BUILD_TAGS := contract contract_live contract_manual

# ci.yml's go-race matrix, scoped on purpose: whole modules under -race are the nightly's
# job (go-race-nightly.yml), not a PR's.
RACE_AGENT_PKGS := ./internal/memoryx/ ./internal/sessionx/ ./internal/memreview/ ./internal/agents/opencode/
RACE_CP_PKGS    := ./internal/runtime/ ./internal/mcpsrv/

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
# OUTPUT is the verdict; every module is checked before failing, so one run names the
# whole tree instead of one module per run.
define gofmt_gate
	failed=
	for d in $(1); do
	  o=$$(cd $$d && gofmt -l .)
	  if [ -n "$$o" ]; then echo "gofmt needed in $$d:"; echo "$$o"; failed=1; fi
	done
	[ -z "$$failed" ] && exit 0
	echo
	echo "gofmt is a hard gate (CONTRIBUTING, \"Ground rules\"): go build, go vet and"
	echo "go test passing is not enough. Fix it with 'make fmt'."
	exit 1
endef

# One console npm script. The working directory is not optional: from the repository root
# npx fetches a different vitest and vite.config.js stays inert, so the DOM tests fail
# with "document is not defined" (AGENTS.md "Running the Console tests").
npm_console = (cd $(CONSOLE) && $(NPM) $(1))

.PHONY: help tools hooks pre-commit \
	fmt fmt-check \
	vet build test test-cp test-agent test-tools test-structural race race-full \
	console console-deps console-lint console-test console-build console-audit console-browser \
	docs model-id-lint forbidden migration-versions ci-changes shell-syntax deploy-tests workspace-tests \
	ci-quick ci \
	secrets postgres-test k8s-tests confluence-golden

##@ Meta

help: ## Show this help
	@awk 'BEGIN { FS = ":.*##" ; printf "\nUsage: make \033[36m<target>\033[0m\n" } \
	  /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5); next } \
	  /^[a-zA-Z0-9_.-]+:[^=]*##/ { printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2 } \
	  END { print "" }' $(MAKEFILE_LIST)

tools: ## Report which toolchains the gates can run with
	@# The label stays the tool's short name: GO= may be a path, and the column is a list.
	@for t in go npm python3 git gitleaks chromium; do \
	  case $$t in go) c="$(GO)" ;; npm) c="$(NPM)" ;; python3) c="$(PYTHON)" ;; *) c="$$t" ;; esac; \
	  if p="$$(command -v "$$c" 2>/dev/null)"; then printf '  %-12s %s\n' "$$t" "$$p"; \
	  else printf '  %-12s MISSING\n' "$$t"; fi; \
	done
	@# gofmt ships inside the Go toolchain, so it is not on PATH on its own.
	@gofmt_bin="$$(command -v gofmt 2>/dev/null || true)"
	@if [ -z "$${gofmt_bin}" ] && command -v $(GO) >/dev/null 2>&1; then \
	  gofmt_bin="$$(($(GO) env GOROOT)/bin/gofmt)"; \
	fi
	@if [ -n "$${gofmt_bin}" ] && [ -x "$${gofmt_bin}" ]; then printf '  %-12s %s\n' gofmt "$${gofmt_bin}"; \
	else printf '  %-12s MISSING (ships with the Go toolchain)\n' gofmt; fi

hooks: ## Install the git hooks (once per clone; worktrees share it)
	@git config core.hooksPath .githooks
	@echo "installed core.hooksPath=.githooks (pre-commit, pre-push)"

pre-commit: ## Run .githooks/pre-commit over the staged content (forbidden tokens + gitleaks)
	@exec .githooks/pre-commit

##@ Format

fmt: ## Rewrite every Go file with gofmt
	@$(call require,$(GO),install Go, or point GO= at it)
	@for d in $(GO_MODULES); do (cd $$d && gofmt -w .); done
	@$(MAKE) --no-print-directory fmt-check

fmt-check: ## The gofmt gate ci.yml runs per module (red on a single unformatted file)
	@$(call require,$(GO),install Go, or point GO= at it)
	$(call gofmt_gate,$(GO_MODULES))

##@ Go

vet: ## go vet ./... per module, plus the build-tagged files
	@$(call require,$(GO),install Go, or point GO= at it)
	@for d in $(GO_CODE_MODULES); do echo "== $$d"; (cd $$d && $(GO) vet ./...); done
	# e2e/ is all build-tagged tests, so it needs the tag e2e.yml vets it with.
	(cd e2e && $(GO) vet -tags e2e ./...)
	# Build-tagged files are outside the default build, so no loop above reaches them:
	# ci.yml measured an unused import in tagged code leaving every gate and six jobs
	# green while only `go vet -tags contract` went red. control-plane has no tagged
	# files, and passing no tag declares "there should be none" — the check goes red the
	# moment one appears, which is the whole reason it exists.
	(cd control-plane && ../scripts/vet-build-tags.sh)
	(cd workspace/agent && ../../scripts/vet-build-tags.sh $(AGENT_BUILD_TAGS))

build: ## go build ./... per module, and the linux/arm64 cross-compile CI does
	@$(call require,$(GO),install Go, or point GO= at it)
	@for d in $(GO_CODE_MODULES); do echo "== $$d"; (cd $$d && $(GO) build ./...); done
	# A host build only proves the host's architecture: unix.Stat_t is a different struct
	# per architecture, so syscall code compiles here and fails on Graviton (ci.yml,
	# docs/log/70 §70.9). Both product binaries ship to arm64 slots, so both are built.
	@for d in $(GO_PRODUCT_MODULES); do \
	  echo "== $$d (linux/arm64)"; \
	  (cd $$d && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build ./...); \
	done

test: test-cp test-agent test-tools ## go test in every module (see the three below)

test-cp: ## The Control Plane suite (the slow one: 400-557 s in CI)
	@$(call require,$(GO),install Go, or point GO= at it)
	(cd control-plane && $(GO) test $(GO_TEST_ARGS) -timeout $(GO_TEST_TIMEOUT) ./...)

test-agent: ## The Workspace agent suite, then the memoryx shard runner's own smoke test
	@$(call require,$(GO),install Go, or point GO= at it)
	(cd workspace/agent && $(GO) test $(GO_TEST_ARGS) -timeout $(GO_TEST_TIMEOUT) ./...)
	# The sharded runner's own tests cannot catch a runner that swallows a failing child,
	# so this checks it from outside (ci.yml's workspace-agent job).
	./scripts/memoryx-shard-smoke.sh

test-tools: ## The dependency-free modules: memengine, the release scanner, the model-id lint
	@$(call require,$(GO),install Go, or point GO= at it)
	@for d in $(GO_TOOL_MODULES); do echo "== $$d"; (cd $$d && $(GO) test ./...); done

test-structural: ## The golden / contract / catalog tests AGENTS.md lists before a push
	@$(call require,$(GO),install Go, or point GO= at it)
	# A change far from a golden can still break it, so these run with the rest.
	(cd workspace/agent && $(GO) test -count=1 -run TestEveryStateStoreIsInEntries ./internal/statemig/)
	(cd control-plane && $(GO) test -count=1 -run 'TestWireMapGolden|TestMainFilesAllowlist' .)
	# The route catalog and the test-binary guard live in the agent's root package. The
	# route table goes red when routes change, so a `-run` on the root package would
	# otherwise skip it.
	(cd workspace/agent && $(GO) test -count=1 -run 'TestWireMapGolden|TestMainFilesAllowlist|TestRouteCatalogSnapshot|TestEveryTestBinaryIsGuarded|TestRouteTableGolden' .)

race: ## ci.yml's go-race matrix, on the goroutine-heavy packages of both modules
	@$(call require,$(GO),install Go, or point GO= at it)
	(cd workspace/agent && $(GO) test -race -p 2 -count=1 -timeout $(GO_TEST_TIMEOUT) $(RACE_AGENT_PKGS))
	(cd control-plane && $(GO) test -race -p 2 -count=1 -timeout $(GO_TEST_TIMEOUT) $(RACE_CP_PKGS))

race-full: ## go-race-nightly.yml's scope: whole modules (an hour or more; for chasing a flake)
	@$(call require,$(GO),install Go, or point GO= at it)
	(cd workspace/agent && $(GO) test -race -p 2 -count=1 -timeout 120m ./...)
	(cd control-plane && $(GO) test -race -p 2 -count=1 -timeout 120m ./...)

##@ Console

console-deps: ## Share the parent clone's console/node_modules, or install it
	@$(call require,$(NPM),install Node 22 (nvm), or point NPM= at it)
	# The marker file npm writes, not the directory: node_modules may be a dangling
	# symlink left by a stop (AGENTS.md), which satisfies neither of those tests.
	@if [ -e $(CONSOLE)/node_modules/.package-lock.json ]; then echo "console/node_modules: present"; exit 0; fi
	@if [ -L $(CONSOLE)/node_modules ]; then rm -f $(CONSOLE)/node_modules; fi
	@if [ -f $(PARENT_CONSOLE)/package-lock.json ] \
	  && cmp -s $(CONSOLE)/package-lock.json $(PARENT_CONSOLE)/package-lock.json \
	  && [ -e $(PARENT_CONSOLE)/node_modules/.package-lock.json ]; then
	  # `ln -sfT` is not optional: node_modules may already be a symlink, and a plain
	  # `ln -s` would create the link inside that directory and still exit 0.
	  ln -sfT $(PARENT_CONSOLE)/node_modules $(CONSOLE)/node_modules
	  echo "console/node_modules: shared from $(PARENT_CONSOLE)"
	else
	  echo "console/node_modules: npm ci (the parent clone's tree does not match)"
	  (cd $(CONSOLE) && $(NPM) ci --prefer-offline)
	fi

console-lint: console-deps ## typecheck, oxlint, the i18n lint, the model-id lint, the css-dup ceiling
	$(call npm_console,run typecheck)
	$(call npm_console,run lint)
	$(call npm_console,run i18n:lint)
	$(call npm_console,run models:lint)
	$(call npm_console,run css:dup:ci)

console-test: console-deps ## vitest, both projects (node by default, dom through *.dom.test.tsx)
	$(call npm_console,test)

console-build: console-deps ## The production build — one half of "the bar for submitting"
	$(call npm_console,run build)

console-audit: console-deps ## npm audit, shipped dependencies only, high and above
	$(call npm_console,audit --omit=dev --audit-level=high)

console: console-lint console-test console-build ## ci.yml's console job, minus the audit and the browser checks

##@ Repository checks

docs: ## docs.yml: the docs-check regressions, docs-check.py, and staging the shipped docs
	@$(call require,$(PYTHON),install python3)
	# CI runs two of these five files; all five guard the documentation tooling, so the
	# local run is the superset.
	$(PYTHON) -m unittest discover -s scripts -p 'test_*.py'
	$(PYTHON) scripts/docs-check.py
	# stage-docs.sh fails on a release note whose link would be dead in the staged copy,
	# and on a ledger version without notes; without this step that first surfaces when a
	# Control Plane image is built (docs.yml).
	@stage="$$(mktemp -d)"; trap 'rm -rf "$$stage"' EXIT; deploy/release/stage-docs.sh "$$stage"
	./deploy/local/stage-docs-test.sh

model-id-lint: ## No model-id-shaped literal in either product module outside modelfallback
	@$(call require,$(GO),install Go, or point GO= at it)
	# Its own module, like the release scanner, so it scans both product modules at once,
	# and its tests carry the positive and the negative control (ci.yml).
	(cd scripts/model-id-lint && $(GO) vet ./... && $(GO) test ./... && $(GO) run .)

forbidden: ## The forbidden-token scanner over the tracked tree (ci.yml's release-scan job)
	@$(call require,$(GO),install Go, or point GO= at it)
	# A git archive, not the working directory: reading the tree directly picks up
	# unreachable pre-rewrite objects and reports them as false positives (ci.yml). It is
	# therefore HEAD that gets scanned — what you are about to *stage* is the pre-commit
	# hook's job, and `make pre-commit` runs it.
	@tmp="$$(mktemp -d)/src.tar"; git archive --format=tar HEAD > "$$tmp"
	@deploy/release/scan-forbidden.sh "$$tmp"

migration-versions: ## Self-test of scripts/migration-versions.sh (reads a pinned commit of main)
	@./scripts/migration-versions-test.sh

ci-changes: ## Self-test of scripts/ci-changes.sh, the PR path classifier
	@./scripts/ci-changes-test.sh

shell-syntax: ## bash -n over every tracked shell script
	@n=0; fail=0
	@for f in $$(git ls-files '*.sh'); do \
	  n=$$((n+1)); \
	  if ! err=$$(bash -n "$$f" 2>&1); then echo "syntax: $$f"; echo "$$err" | sed 's/^/    /'; fail=1; fi; \
	done
	@echo "shell-syntax: $$n files checked"
	@[ "$$fail" = 0 ] || exit 1

deploy-tests: ## Every deployment script test (ci.yml's deploy-scripts job names a subset)
	@# Discovered rather than listed: ci.yml names ~40 of these, and a hand copy of that
	@# list is exactly what drifts. Two of them belong to release-gate / publish-dist
	@# rather than to ci.yml. All of them run against stubs, with no network.
	@#
	@# Every script runs even after one fails, and the target names the failures at the
	@# end. A step in ci.yml stops the job at the first red one; fifty scripts behind one
	@# target that hides forty-nine results behind the first are not a gate.
	@n=0; failed=
	@for f in deploy/local/*-test.sh deploy/aws/ecs/*-test.sh deploy/local/*-test.py; do \
	  [ -f "$$f" ] || continue; n=$$((n+1)); echo "== $$f"; \
	  case "$$f" in *.py) "$(PYTHON)" "$$f" ;; *) bash "$$f" ;; esac || failed="$$failed $$f"; \
	done
	@# The workspace egress policy is generated: a hand edit that lets one block cover a
	@# node address reopens every node to workspaces (ADR 0106 addendum, #1578).
	@echo "== deploy/kubernetes/egress-blocks.py"
	@$(PYTHON) ./deploy/kubernetes/egress-blocks.py || failed="$$failed deploy/kubernetes/egress-blocks.py"
	@# Every CLI is listed once, in workspace/agent/internal/climanifest/cli-manifest.psv;
	@# this is what fails when a name that only a workflow or a Dockerfile can hold stops
	@# matching it (--tables reads no network).
	@echo "== deploy/local/cli-drift-check.sh --tables"
	@./deploy/local/cli-drift-check.sh --tables || failed="$$failed deploy/local/cli-drift-check.sh"
	@echo "deploy-tests: $$n script tests"
	@if [ -n "$$failed" ]; then \
	  echo; echo "deploy-tests: FAILED:"; \
	  for f in $$failed; do echo "  $$f"; done; \
	  exit 1; \
	fi

workspace-tests: ## The workspace script gates (ci.yml's workspace-agent job)
	@# entrypoint.sh is not Go, but what dies when it breaks is the Workspace this job
	@# guards. Each check below is a regression against a shape that really failed once;
	@# the reason is in the script's own header.
	@bash -n workspace/entrypoint.sh
	@./deploy/local/keep-relocate-test.sh
	@bash -n workspace/entrypoint-boot-install-test.sh
	@./workspace/entrypoint-boot-install-test.sh
	@bash -n workspace/entrypoint-boot-status-test.sh
	@./workspace/entrypoint-boot-status-test.sh
	@bash -n workspace/dockerfile-fontconfig-cache-test.sh
	@./workspace/dockerfile-fontconfig-cache-test.sh
	@bash -n workspace/af-arch-repair.sh
	@./workspace/af-arch-repair-test.sh
	@# The auth wrappers are where a token meets an exec: what the real binary is given,
	@# that nothing reaches argv or output, and that a helper failure leaves the CLI
	@# running without injected auth.
	@bash -n workspace/bkt-auth-wrapper.sh
	@./workspace/bkt-auth-wrapper-test.sh
	@bash -n workspace/jira-auth-wrapper.sh
	@./workspace/jira-auth-wrapper-test.sh
	@bash -n workspace/confluence-auth-wrapper.sh
	@./workspace/confluence-auth-wrapper-test.sh

##@ Composites

ci-quick: fmt-check vet test-structural pre-commit ## What AGENTS.md asks for before a push
	@echo
	@echo "ci-quick: passed. Scope a suite with GO_TEST_ARGS, for example"
	@echo "  make test-cp GO_TEST_ARGS='-count=1 -run TestMemo'"
	@echo "and the rest of the gates with 'make ci'."

ci: fmt-check vet ci-changes migration-versions shell-syntax docs model-id-lint forbidden build test console deploy-tests workspace-tests ## The whole local mirror of CI
	@echo
	@echo "ci: the gates above passed. 'ci' does NOT run these — each needs something"
	@echo "this machine may not have, and none of them is green by default:"
	@echo "  make secrets          gitleaks over the history (needs gitleaks)"
	@echo "  make console-audit    npm audit against the registry (needs network)"
	@echo "  make console-browser  the two real-browser checks (needs chromium)"
	@echo "  make race             ci.yml's go-race matrix (minutes)"
	@echo "  make postgres-test    the Postgres-gated migration tests (AF_TEST_DATABASE_URL)"
	@echo "  make k8s-tests        the kubernetes adapter against envtest"
	@echo
	@echo "Hosted CI is still the authority; 'make ci' is the per-commit check."

##@ Opt-in

secrets: ## ci.yml's secret-scan job: the scan controls, the hook controls, then the history
	@# gitleaks-hooks-test.sh looks the binary up on PATH and prints SKIP when it is
	@# absent, which is why ci.yml asserts the last output line is "ok" rather than
	@# trusting the exit status. Both need it reachable, so its directory joins PATH.
	@gbin="$$(command -v "$(GITLEAKS)" 2>/dev/null || true)"
	@if [ -z "$$gbin" ]; then \
	  echo "secrets: needs gitleaks (GITLEAKS='$(GITLEAKS)'); install it, or set GITLEAKS=/path/to/gitleaks" >&2; exit 127; \
	fi
	@export GITLEAKS="$$gbin" PATH="$$(dirname "$$gbin"):$$PATH"
	@./scripts/secret-scan-test.sh
	@./scripts/secret-sweep-issue-test.sh
	@./scripts/secret-sweep-test.sh
	@out="$$(./scripts/gitleaks-hooks-test.sh)"; echo "$$out"
	@[ "$$(printf '%s\n' "$$out" | tail -n 1)" = ok ] || { echo "secrets: the hook controls did not end in ok"; exit 1; }
	@# `all`, as a push to main gets: every ref. On a pull request ci.yml scans `pr`.
	@./scripts/secret-scan.sh all

console-browser: console-deps ## pdf:check and doc:check in a real browser (needs chromium)
	@# The only place that covers what jsdom cannot measure in principle: pdf:check looks
	@# at canvas pixels and at the serving of the bundled assets, doc:check at the WASM
	@# actually initialising and converting OOXML (docs/log/82).
	@SHOTS_NO_SANDBOX=1 $(call npm_console,run pdf:check)
	@SHOTS_NO_SANDBOX=1 $(call npm_console,run doc:check)

postgres-test: ## The Postgres-gated migration and dialect tests (the criterion is 4 PASS, 0 SKIP)
	@$(call require,$(GO),install Go, or point GO= at it)
	@if [ -z "$${AF_TEST_DATABASE_URL:-}" ]; then \
	  echo "postgres-test: set AF_TEST_DATABASE_URL (in a Workspace: af-db url)" >&2; exit 127; \
	fi
	# -count=1 defeats the test cache: a cached `ok` proves nothing (docs/build/10 §10.4).
	(cd control-plane && $(GO) test -count=1 -run 'TestPostgres|TestSchemaDialectParity' ./...)

k8s-tests: ## The kubernetes adapter against a real control plane (installs the envtest binaries)
	@$(call require,$(GO),install Go, or point GO= at it)
	@# Without these the envtest cases skip, and the controller timing, the `restricted`
	@# admission and the CP's RBAC would never be checked anywhere (ci.yml). The script is
	@# idempotent and installs into ~/.local; the tests find it there by default.
	@./deploy/local/k8s-test-binaries.sh
	(cd control-plane && AF_K8S_TEST_REQUIRED=1 $(GO) test -count=1 -v -run 'TestKubernetesEnv' ./internal/runtime/)

confluence-golden: ## The pinned confluence-cli's Markdown goldens (installs that CLI)
	@# The pinned CLI converts Markdown for every page an agent writes, with nothing of
	@# ours in between, so a bump that leaves `**` literal next to Japanese or Korean
	@# fails only here (ci.yml's workspace-agent job).
	@v="$$(sed -n 's/^ARG CONFLUENCE_CLI_VERSION=//p' workspace/Dockerfile)"
	@[ -n "$$v" ] || { echo "confluence-golden: no CONFLUENCE_CLI_VERSION in workspace/Dockerfile" >&2; exit 1; }
	@prefix="$$(mktemp -d)/confluence-cli"
	@$(NPM) install -g --prefix "$$prefix" "confluence-cli@$$v"
	@AF_CONFLUENCE_REAL="$$prefix/bin/confluence" ./workspace/confluence-convert-golden-test.sh