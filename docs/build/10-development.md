---
audience: "someone building this repository for the first time"
source_of_truth: "the code and the CI definitions"
---

# 10. Development — building, reflecting a change, testing, conventions

English | [日本語](10-development.ja.md)

## 10.1 Repository layout (responsibilities only)

| Directory | Responsibility |
|---|---|
| `console/` | The browser SPA (React + Vite + zustand). The CP serves its build output, `console/dist`, as static files |
| `control-plane/` | The Control Plane (Go, its own module). Migrations are embedded and applied at start |
| `workspace/` | The workspace image (Dockerfile, entrypoint, the opencode plugin, the workspace notes) plus `workspace/agent/`, the agent as a separate Go module |
| `deploy/` | The deployment layer (`local` / `compose` / `aws` / `native`) and the release tooling (`release/`). The runbooks are the READMEs there ([09](09-deploy.md)) |
| `e2e/` | Fleet end-to-end tests (a separate Go module, standard library only) — the CP against real containers (§10.4) |
| `console-e2e/` | Console UI end-to-end tests (Playwright) — browser through CP to a real container (§10.4) |
| `guide/` · `docs/` | The user guide that ships inside every container, and the developer documentation. The norms for both are [CONVENTIONS](../CONVENTIONS.md) |
| `scripts/` | Repository checks: `docs-check.py` (links, front matter, the `guide/ref` tables), `vet-build-tags.sh` and `model-id-lint/` (model ids outside the fallback registry) |

The file-level map is [90-code-map](90-code-map.md).

## 10.2 What to do to see a change

**The key fact: a new image only takes effect on Stop → Start.** `docker run` does
nothing to a container that is already running; on the docker runtime, Start removes
the container and runs it again, so the swap is guaranteed. The home directory
(logins, connections, repositories) is a bind mount there and is unaffected by an image
update. When the image a Start would use differs from the one a workspace is running,
the Console shows a **Restart needed** badge (`control-plane/internal/runtime/stale.go`).

| What you changed | What it takes |
|---|---|
| Console (`console/src`) | `npm --prefix console run build` (or `run dev`, which is `vite build --watch`) → **reload the browser**. The CP reads `console/dist` from disk, and its caching headers ([05 §5.4](05-api.md#54-cross-cutting-rules)) let a reload pick up the new build, so the CP does not need restarting |
| The CP's Go | rebuild and restart the CP (`restart-cp.sh`). No image rebuild |
| The agent's Go, or anything in the image | rebuild the image (`run-dev.sh`) → each user does **Stop → Start** from the Console. The CP never force-swaps a running workspace. Under `native` there is no image: `run-dev.sh native` rebuilds the agent binary instead |
| The pinned version of an agent CLI, `rtk`, `gh` or Go | follow the runbook in §10.2.1 |
| Anything the entrypoint applies (seeded config, timezone…) | Stop → Start only; no rebuild |
| The shared JVM (docker runtime) | delete the shared directory and re-provision it (`deploy/local/provision-jvm.sh`, which skips a directory that already holds JDKs) |

### 10.2.1 Bumping a pinned tool — the standard procedure

Follow this when raising the version of `rtk`, `gh` or Go, or an agent CLI by hand. For
the agent CLIs the usual route is the bump PR that §10.2.2 opens automatically; steps 1–3
below are what it does for you, and steps 4 onward still apply to it. Every version
is a build argument in `workspace/Dockerfile`, because an unpinned `npm install -g`
hits the Docker layer cache and **a rebuild does not actually raise the version**. How
the pins reach a workspace — baked into the image, or boot-installed from the version
manifest `versions.json` on the default lean image — is
[04 §4.9](04-agent.md#49-the-workspace-image-and-its-entrypoint).

1. **Check what latest is.** `deploy/local/cli-drift-check.sh [cli]` prints the pin and
   the published latest for every agent CLI and `rtk`, reading the same release sources
   as CI. For `gh`, its releases page. For Go, raise `GO_VERSION` in
   `workspace/Dockerfile`, `control-plane/Dockerfile` and `deploy/release/native/Dockerfile.afcp`
   together with the `go` directive of every `go.mod` (`git grep -n -E '^go 1\.'`; the
   `liveproject` testdata is exempt) — if you are not raising all of them, leave it.
2. **Bump the build argument** in `workspace/Dockerfile`. The CLIs that ship as
   binaries (agy, cursor, kiro, muse) also pin a sha256 per architecture; the comment
   above each argument says how to get them. Changing an argument reliably breaks the
   cache, so `--no-cache` is unnecessary.
3. **Commit and push** — a small diff, with a message that follows
   [CONTRIBUTING](../../CONTRIBUTING.md#commits--prs).
4. **Wait for the end-to-end workflow to go green.** `e2e.yml` does **not** run on a
   push (only on PRs to main that change the image inputs, a nightly cron and manual dispatch), so start it on your
   branch yourself: `gh workflow run e2e.yml --ref <branch>`. It builds the image with
   the CLIs baked in (`BAKE_AGENT_CLIS=1`) and verifies L1 (**the installed versions
   equal the pins**, for the tools §10.3 names), L2 (fleet connectivity) and L3 (Console UI). **Do not proceed
   while it is red.**
5. **(Larger bumps) run that CLI's contract** (below). Each CLI has its own workflow
   and inputs, so run only the one you need. The ones that take real turns spend that
   CLI's subscription quota. Both `live` inputs default to false. On `e2e.yml`, `live`
   is L4, a headless claude turn. On `codex-contract.yml`, it is Tier 2 (the workflow
   records roughly 45k tokens per run, measured). Neither draws the TUI, so state
   detection is the contract workflows' job, not L4's.
   The cursor, copilot and kiro contracts also end with a `caps drift probes` step: the
   interrupt, fork-at and model-override probes (`workspace/agent/caps_probe.go`) hold each
   kind's declared `Caps` against what the real CLI does. They derive the expectation from
   `Caps()` and fail as `DRIFT` in either direction (declared but broken, or declared
   `false` but working). The step is **advisory** for now: a DRIFT or probe error does not
   fail the job and writes no red-contract row or watcher `red` marker; it raises a
   `::warning::` annotation, a job summary and an advisory row in the kind's update issue
   (`cli-contract-report.sh advisory`, which keeps that issue open while the pin is current).
   A later passing run clears the row. Declare a cap `false` only after a probe has seen it
   fail. See "Promoting the caps drift probes" below.
   The model-override probe reports `PROBE-ERROR`, not `DRIFT`, when the CLI itself said it
   would not launch any of the models tried (copilot: `Model "X" from --model flag is not
   available`, an account or plan limit); a CLI that quietly runs another model is still
   `DRIFT`. It also waits up to 15 s for the CLI's own store to record the model.
6. **Reflect it on the host** with `run-dev.sh`. The image smoke test (L1) runs right
   after the build. On the default lean image it checks that `versions.json` carries
   the new pins and that no CLI is baked in; with `BAKE_AGENT_CLIS=1` it also checks
   the installed versions.
7. **Reflect it in each workspace**: every user does **Stop → Start** from the Console.
   On a lean image, while self-update is off, the entrypoint moves the boot-installed
   CLIs to the new pin in `~/.local` at a start the member makes (it needs the network;
   a failure is retried at the next start). With self-update on they stay on latest
   (see the note below). kiro and muse are installed on demand instead, and follow the pin through
   their own installers ([04 §4.9](04-agent.md#49-the-workspace-image-and-its-entrypoint)).
   Home and repositories survive.
8. **(Optional) confirm** from **Settings → Toolchains → Tool versions**, which shows
   the effective, image and pinned versions side by side.

**Promoting the caps drift probes to blocking.** The probe logic has not yet run against
real CLIs, and a false positive (strict model-name matching, the Escape racing a turn that
ends by itself) would write the watcher's `red` marker, which for copilot stops it
re-dispatching that version. So the `caps drift probes` step of `cursor-`, `copilot-` and
`kiro-contract.yml` runs with `continue-on-error`. The one switch is the repository
variable `CAPS_PROBES_BLOCKING`: set it to `true` (Settings → Variables, or
`gh variable set CAPS_PROBES_BLOCKING --body true`) and a DRIFT fails the job and is
reported as a red contract like any other. Unset it to go back. Before promoting, dispatch
each of the three workflows with `cli_version=latest` and record, per kind: that the
probes pass on a healthy CLI; the observed outcome of each probe against the declared
`Caps()` (a DRIFT you confirm by hand is a real finding, not a reason to wait); and that two
runs in a row give the same result, which shows the Escape race and the model-name match are
stable. Put the run URLs and outcomes in the PR or issue that flips the variable.

Two notes:

- **A nightly scheduled run** of `e2e.yml` (04:00 JST, against main) catches
  upstream CLI and base-image breakage even when nothing in this repository changed. If
  it goes red, suspect upstream and use steps 4–5 to isolate.
- To move a single member forward without rebuilding, there is an opt-in self-update: a
  tenant setting allows it, and the member turns it on per workspace under Settings →
  Toolchains. A start the member makes then installs latest into `~/.local`; an
  unattended start (a scheduled run's wake) skips the update and keeps what is
  installed. Turning it off and doing Stop → Start returns the workspace to the pin.

**Is the thing that tells you to bump still running?** `cli-release-watch.yml` is what
notices a public version moved, and the version its contract last passed is the `tested`
state in the tracking issue. A `tested` that stops moving reads identically whether
upstream went quiet or the job fell over — on 2026-09-09 it was the latter, and it took
until the next morning to notice. So **Settings → Toolchains** carries one line under
the tool-version table: `Upstream release watch: last clean run <relative time>`. It
warns only when the watcher named a source it could not read, or has had no clean run
for 48 hours. The CP reads the issue anonymously once an hour and caches it
(`control-plane/cli_release_watch.go`); where it cannot reach GitHub the line is absent
rather than either reassuring or alarming. **When the line warns, step 1 above is not
enough** — the drift check says what latest is, but the watcher is what would have
dispatched the contract, and nothing is being tested while it is down.

### 10.2.2 Automated agent-CLI bumps (`cli-pin-bump.yml`)

`cli-pin-bump.yml` keeps **one** pull request against `main`, on the fixed branch
`automation/cli-pin-bump`, that raises every agent-CLI pin whose new version has already
passed its contract. Every contract dispatches it when it finishes (a `pin-bump` job holding
the only `actions: write`), it runs every 2 hours (odd hours) as a backstop, and on dispatch.
It is not triggered by `workflow_run`: the watcher dispatches the contracts with
`GITHUB_TOKEN`, and a run started that way fires no `workflow_run`
([#3783](https://github.com/k-k1/agent-fleet/issues/3783)); GitHub also delivered the
2-hourly cron only 3-4 times a day. The decision and the edit are `deploy/local/cli-pin-bump.sh`;
`deploy/local/cli-pin-bump-stub-test.sh` pins them.

- **Which kinds move.** A kind is bumped only when its pin differs from the public latest
  **and** the release-state issue records `tested` for exactly that latest. Every
  contract records `tested` only after a passing `latest` run, never for a pinned-version
  run. For claude that contract is `claude-tui-contract.yml`, which drives the real TUI
  against the footer and spinner detection that
  `workspace/agent/internal/tmuxx/testdata/footers/SOURCE.txt` documents. Every drifting
  kind that is left out is listed in the PR body with the reason. The gate is equality,
  not a version comparison, so a kind that publishes again before its bump is merged
  drops out of the PR until its contract passes on the new latest (the watcher dispatches
  it the same day). When nothing is left to bump, an open bump PR is closed with the
  reason. The state issue is public, so only markers written by a workflow
  (`github-actions`) or by an owner, member or collaborator count, and only in the issue
  the workflows opened; anyone else's `tested` comment is ignored.
- **`pr-gated` tools.** A watch-only manifest row (no contract) flagged `pr-gated` moves to
  its latest with no `tested`: the gate is this PR's own CI (`e2e.yml` builds the image and
  L1 checks the installed versions against the pins, and the regular suites run), and a
  person still merges. A tool with extra pins needs an explicit recipe for them, enforced
  by `TestPRGatedRowsHaveRecipesForExtraPins`. Pair the flag with `major-manual` when a new
  major needs a hand bump (while the major is 0, a new minor counts as one).
  Only a plain `x.y.z` is taken; anything else stays
  a hand bump. Because that CI builds amd64 only, `cli-pin-bump.sh` first checks that every
  per-architecture download the Dockerfile makes for the new version exists (a recipe per
  tool in `assets_ready`, with short limits and no retry; for `glab` also exactly one line
  per asset name in the release's `checksums.txt`, counted as the build counts them; a flagged
  tool without a recipe is left at its pin). `bkt` is built from source and downloads no asset;
  instead the script reads the tag's commit (`git ls-remote`) into `BKT_COMMIT`. A probe that cannot tell (timeout, 5xx) leaves
  the row like an unreadable source; a 404 means the asset is not there yet. L1 asks the
  `aws` and `mcp-grafana` binaries themselves for their version. Today: `awscli`, `gh`,
  `bkt`, `glab`, `confluence`, `gcloud`, `mcp_grafana`. For `gcloud`, the script downloads and hashes
  both versioned archives and generates `gcloud_commands.txt.gz` from the x86_64 archive
  (`TestGCloudCommandsMatchPin`). The script also regenerates both editions of the workspace
  image reference from the updated Dockerfile. For `awscli` the workflow regenerates
  `workspace/agent/internal/cloudruns/aws_commands.txt.gz` from the new release
  (`TestAWSCommandsMatchPin`) and commits it with the Dockerfile; its manifest locator
  watches `2.*` tags only, so an aws-cli 3 would not be seen at all. A `pr-gated` row whose
  release source could not be read stays at its pin for that run without holding the
  contract kinds' bump, and an open PR that carries it is not closed over it.
- **Checksums** come from the sources the Dockerfile comments name: agy's per-arch
  manifests (both archives are downloaded, checked against the manifest's sha512 and
  hashed to sha256; the release build id comes from the manifest URL); kiro's stable
  manifest and muse's versioned release manifest, where the x86_64 download must hash to
  the published value; cursor publishes none, so both tarballs are hashed as downloaded.
  A mismatch, a value that is not a sha256, or a manifest that has moved on to another
  version leaves that kind at its pin. A source or download that could not be read is
  different: the run then leaves the branch and the PR as they are until a complete
  run, so a network blip never drops a kind or closes the PR. The npm kinds have no
  checksum.
- **Upstream message fragments.** For every drifting kind that has rows in
  `deploy/local/cli-message-fragments.txt` (today: claude's TUI footer fragments and
  auth-failure wording), `cli-fragment-check.sh` unpacks the pinned and the latest npm
  package and `grep -F`s each fragment. A fragment found in the pinned package and absent
  from the latest is named in the PR body and in a row of the kind's update issue
  (`Red contracts`); it never holds the bump back, because it says "look here", not "broken".
  A fragment that is also absent from the pinned package (assembled by string
  concatenation, escaped or encoded in the bundle) is listed as *unverifiable* instead of
  passing. A checker that could not run (download, unpack, nothing found even in the pinned
  package) sets `fragment_error=true`, is written into the PR body, and fails the workflow's
  last step after the PR is opened. Add a row when new code starts matching on upstream text;
  `cli-fragment-check-stub-test.sh` proves a missing fragment is reported and a present one
  passes. Binary-only CLIs (agy, cursor, kiro, muse) need an unpack recipe first.
- **The edit** touches only the bumped kinds' `ARG` lines, is checked line by line
  before it replaces the file, and a second run changes nothing.
- **claude's `routeOverrides`.** `TestRouteOverridesCoverTheCLIsLists` fails whenever the
  claude pin differs from `routeOverridesFrom`. `deploy/local/claude-route-overrides.sh`
  runs `strings` over the linux-x64 binaries of `routeOverridesFrom` and the new pin and
  compares the provider, endpoint and credential variable names. Identical: it moves
  `routeOverridesFrom` in the same commit and the PR can go green. Different, or a binary
  it could not read: it edits nothing, the test stays red, and the PR body lists the names
  to sort by hand. A name that does not choose a provider, endpoint or credential goes into
  `deploy/local/claude-route-overrides.reviewed` (`NAME<TAB>reason`) in a PR to `main`; the next
  run counts a name added in the pin that the list holds as unchanged and moves
  `routeOverridesFrom` itself. Never put that decision on the bump branch: every other CLI that
  passes its contract makes `cli-pin-bump.yml` rebuild the branch from `main` and force-push it.
  A name that does choose one goes into `routeOverrides`.
  `claude-route-overrides-stub-test.sh` pins this.
- **The PR** carries the evidence table — each kind's `pin → latest`, a link to the
  contract run that recorded `tested` (`cli-release-state.sh` writes the run URL into the
  marker comment), and where the checksums came from. The branch is force-updated only
  when the Dockerfile edit changes. Nothing merges it: review it, wait for CI and follow
  §10.2.1 from step 4. The body carries `Closes #N` for the update issue of each bumped
  CLI that has one (below), so merging it closes them. Closing it without merging declines
  that exact edit (recognised by an id in the body, even after the branch is deleted) until
  a version changes.

**The update issues: one per CLI, open only while a person has something to do.**
`cli-drift.yml` keeps them with `deploy/local/cli-update-issues.sh` (label `cli-drift`,
title `<kind> CLI: <next step>`). The title and the first line of the body are the next
step, as a command where there is one, and every path ends in a PR that closes the issue.
The usual case opens nothing: a CLI moves, the watcher runs its contract, and the bump PR
above is the whole interaction. An issue opens only for:

| Title | Why a person is needed | Closed by |
|---|---|---|
| `kiro CLI: run the contract on <v>` (cursor too) | the credential rotates, so the watcher never runs the contract; refresh the secret if it fails at sign-in | the bump PR that follows a pass |
| `<kind> CLI: verify <v> (no CI credential)` | claude, copilot or agy with no contract secret: register it and run the contract, or probe the release by hand in Terminal (CLI) | the bump PR, or a hand bump |
| `<kind> CLI: contract failed on <v>` | the contract is red on latest (its row and run are in the issue's `Red contracts` section; `deploy/local/cli-contract-report.sh`) | the bump PR once the fixed contract passes |
| `<kind> CLI: contract fails on main` | the contract failed its last 2 runs on `main` whatever the version: the harness or its secret is broken | itself, once the contract passes and the pin is current |
| `<kind> CLI: upstream message fragments gone in <v>` | the new release no longer contains text Agent Fleet matches on (named in the `Red contracts` section); check the code that matches it, fix it and the registry | the bump PR, or a newer release |
| `<tool> CLI: bump the pin to <v>` (`rtk`, `jira`, `gitleaks`, `go`, `cloudwatch_mcp`, `aws_mcp_proxy`; also a `pr-gated` tool outside its bump rules) | a watch-only manifest row: it has a release source but no contract, so no `tested` to gate on; bump it by hand (§10.2.1). A `pr-gated` release within its bump rules goes into the bump PR, and an issue already open is retitled `merge the pin bump` | the hand-bump PR |

An open issue follows its CLI: once latest passes, the same issue is retitled
`<kind> CLI: merge the pin bump to <v>` and names the bump PR. It closes itself, with a
comment, when the pin equals latest and no contract is red, or when a newer release
replaced a red one on a CLI the watcher runs unattended. `deploy/local/cli-drift-stub-test.sh`
pins these decisions.

**The token (one-time setup, by a repository admin).** A push or PR made with
`GITHUB_TOKEN` starts no other workflow, so the bump PR's CI would never run. The job
therefore pushes and opens the PR with the Actions secret **`CLI_PIN_BUMP_TOKEN`**, and
fails with an error naming it when it has something to push and the secret is missing.
Create a **fine-grained personal access token** with *Repository access* limited to this
repository and the permissions **Contents: Read and write** and **Pull requests: Read and
write** (nothing else). A GitHub App with the same two permissions, installed on this
repository only, works too, but its tokens last an hour, so it needs a token-minting step
(`actions/create-github-app-token`) in front of the push instead of a stored secret.

Save it under **Settings → Secrets and variables → Actions → New repository secret** as
`CLI_PIN_BUMP_TOKEN`. A PAT expires; when it does, the job goes red with the same
message. A CLI that passed its contract opens no update issue (the bump PR is meant to be
the whole interaction), so while the token is broken that red `cli-pin-bump` run is the
only signal; an update issue that was already open keeps waiting for the PR.

## 10.3 What the start scripts do (`deploy/local/`)

- **`run-dev.sh`** — the **single entry point**, with subcommands. It prepares the
  workspace runtime (the shared JDKs, the workspace image and its smoke test), builds
  the Console, builds the CP, and starts the CP as a host process. It sources the
  git-ignored `deploy/local/oauth.env` when present (template:
  [`oauth.env.example`](../../deploy/local/oauth.env.example)), so authentication and
  crypto settings reach the CP; without it you get a plain dev start. The image is
  lean unless you set `BAKE_AGENT_CLIS=1`; `WS_SMOKE=0` skips the smoke test.

  | Subcommand | What it does |
  |---|---|
  | (none) / `local` | the development default, Docker runtime |
  | `wsl` | a WSL preset (Docker and cgroup preflight, `AUTH=dev` fixed) |
  | `native` | containerless, no Docker (single user — [ref/deploy-targets](../../guide/ref/deploy-targets.md)). Builds the agent on the host and hands it over |
  | `reset [--all] [--yes]` | wipe local data: by default the dev user's workspace only (the DB and shared JDKs are kept); `--all` wipes the whole data directory. Refuses while the CP is running, and cleans up the leftovers of both runtimes before deleting |

  ⚠️ With no subcommand, the env value `AF_RUNTIME` decides, and `AF_RUNTIME=wsl` is
  an alias for *containerless* — a different thing from the `wsl` subcommand (a
  Docker preset). Prefer the subcommand; the two are easy to confuse.

- **`restart-cp.sh`** — the light path: rebuild only the Console and the CP, swap the
  running CP process in place, and wait for `/healthz`. **It does not rebuild the
  workspace image.** `SKIP_CONSOLE=1` limits it to the Go side. It reproduces
  `run-dev.sh`'s environment, and requires `oauth.env` to exist.
- **`e2e-smoke.sh`** — the image smoke test (L1), run with `docker run` against a
  built image. On a baked image it checks that the installed claude, opencode, codex,
  copilot, cursor, kiro, muse, agy and rtk match the Dockerfile's pins (that is, the
  cache is not stale), as do Go, `gh` and Chromium on every image. agy is asked through
  the same `OPENSSL_ia32cap` mask the Agent uses when the host has no RDRAND, and rtk
  may instead be absent with an `rtk-unavailable` marker (arm64). On a lean
  image it checks that no CLI is baked in. Either way it checks `versions.json` against
  the pins and that the image's own files (the agent, the entrypoint, the policy
  `CLAUDE.md` and the like) are present. `run-dev.sh` runs it after
  every build; `deploy/local/e2e-smoke.sh [image]` runs it alone.

Host-specific practice (PATH, docker group membership and so on) is each host's own
business and is not recorded here.

## 10.4 Testing

The product is **two Go modules**, run separately (`e2e/` and the release scanner in
`deploy/release/scan/` are modules of their own, as is `ssh-helper/`, the Workspace SSH
`ProxyCommand` that runs on the developer's device; test it with `make test MODULES=ssh-helper`):

```bash
(cd control-plane   && go test ./...)
(cd workspace/agent && go test -timeout 20m ./...)
```

- CI also runs the race detector: `ci.yml`'s `go-race` job on the goroutine-heavy packages
  of both modules (the packages are listed in its matrix), and `go-race-nightly.yml` on whole
  modules. Locally: `go test -race -p 2 -timeout 20m ./internal/memoryx/` (about 2 minutes).
  `make race` also leaves the translated SQLite library uninstrumented (`RACE_FLAGS` in the
  Makefile); for a store-backed package pass the same `-gcflags`, or it takes about three times as long.
- `workspace/agent/internal/memoryx` is exec-bound: ~384 tests issue ~16,500 real `git`
  processes, 88 % of them from the code under test. The tests cannot use `t.Parallel`
  (`t.Setenv` of HOME / `CLAUDE_CONFIG_DIR`, shared package globals such as
  `AgentMemoryEnabled`), so the package's `TestMain` runs them in up to `min(4, GOMAXPROCS)`
  child processes of the test binary instead (`internal/testshard`); each
  child has its own environment, globals, HOME and sessions dir, and its output is replayed in one piece, so
  `go test -json` still sees one test at a time. `AF_TEST_SHARDS=N` sets the count, and `1`
  is the plain serial run. Without it, and outside CI, the runs on one host share three children
  beyond each run's first, as locks in `/tmp/af-test-shards-<uid>` (`internal/testshard/slots.go`). Coverage, profiles, `-test.list`, fuzzing, benchmarks and a
  subtest `-run` / `-skip` pattern always run serially. A child passes only when it exits 0
  after its tests returned, and dies with the parent. `scripts/test-shard-smoke.sh` (CI's
  `workspace-agent` job) checks from outside that a failing child fails the run. Measured (#3102): 26 s sharded vs 90 s serial on
  an idle host, 82 s vs 208 s at load ~11, `-race` 132 s vs 303 s at load 9–12. A busy host
  can still stretch it several-fold, so the `-timeout 20m` above stays. The production side
  of the git exec count is #3255. `workspace/agent/internal/sessionx` and
  `workspace/agent/internal/agents/opencode` run through the same runner, because their tests
  mostly wait and cannot use `t.Parallel` either (#7151).
- The CP side carries many `httptest`-based smoke tests (audit, egress, the internal
  git smart-HTTP and LFS, among others). The Postgres tests skip themselves unless
  `AF_TEST_DATABASE_URL` is set, and CI does not set it.
- ⚠️ **When you add a migration, run it once against a real Postgres** — why is
  [06 §6.5](06-data.md#65-migration-practice). The `-run` pattern below matches four
  tests (`TestPostgresStore`, `TestPostgresPasswordRotation`,
  `TestPostgresDeleteCascade`, `TestSchemaDialectParity`). In a Workspace, `af-db`
  handles install, init and start, and the completion criterion is 4 PASS, 0 SKIP:

```bash
# In a Workspace (af-db available):
(cd control-plane && \
  AF_TEST_DATABASE_URL="$(af-db url)" go test -count=1 \
  -run 'TestPostgres|TestSchemaDialectParity' ./...)
af-db down    # stop it before the next heavy build
```

  `af-db` uses scram-sha-256 authentication, so `TestPostgresPasswordRotation` runs
  (it skips on a server that uses trust auth). `-count=1` defeats the test cache — a
  cached `ok` proves nothing. Outside a Workspace, point `AF_TEST_DATABASE_URL` at any
  disposable Postgres you run yourself. On a shared host, a unix socket avoids port
  collisions. With trust auth, expect 3 PASS and 1 SKIP.

  The tests never touch the tables of the database in the URL. A test that needs a migrated
  store takes a database of its own from `storetest.MigratedPostgres` (`migratedPostgres`
  inside `internal/store`): the migrations run once per test binary, on a template database,
  and each test gets a clone of it. The role in the URL therefore needs `CREATEDB`. A test of
  the migrations themselves takes an empty, uniquely named schema from `pgtest.Schema`
  (`control-plane/internal/pgtest`), whose connections have `search_path` set to it alone.
  Both are dropped when the test ends, and a failed drop fails the test. So overlapping runs —
  two sessions on one database, or `go test ./...` running packages in parallel — cannot drop
  each other's tables. A new Postgres test goes through one of these helpers rather than
  reading `AF_TEST_DATABASE_URL` itself, and the URL must not set `search_path`. A package
  that uses the clones calls `storetest.Cleanup` in its `TestMain`, which drops the template;
  a run that is killed leaves it behind, named `aftdb_<pid>_<random>`.

- **Console**, from the repository root:

```bash
npm --prefix console test
npm --prefix console run build
```

  The `build` script raises the Node heap itself. The split into a `node` and a `dom`
  test project, and why the tests must run with `console/` as the working directory,
  are in [AGENTS.md](../../AGENTS.md#running-the-console-tests).

- **The bar for submitting** — clean `gofmt`, clean `go vet` and a clean
  `npm run build` — and the pre-commit hook that runs the forbidden-token scan on what
  you stage are in [CONTRIBUTING](../../CONTRIBUTING.md#ground-rules). **`gofmt` is a
  hard gate**: `ci.yml` fails on a single unformatted file, even when `go build`,
  `go vet` and `go test` pass.

- **CI** — `ci.yml` runs on every push to and PR against `main`, in
  independent jobs:

  | Job | What it checks |
  |---|---|
  | `control-plane`, `workspace-agent` | `gofmt -l`, `go vet`, `go build` (also cross-compiled for arm64), `go test`, and `go vet` over the build-tagged files. The agent job also syntax-checks `entrypoint.sh` |
  | `console` | typecheck, lint, the i18n lint, the model-id lint, vitest, two real-browser checks (`pdf:check`, `doc:check`) and the production build |
  | `deploy-scripts` | the deployment scripts and the release watcher's decisions against stubbed `aws` / `npm` / `curl` / `gh`, and that the CloudFormation templates are ASCII-only |
  | `go-licenses` | the Go modules linked into af-cp (both builds), workspace-agent and af-ssh-helper (six platforms) against the licence allowlist `workspace/go-licenses-allowlist.txt` (GPL and AGPL are forbidden, every id not on it fails), and that the helper's release build writes its `NOTICES` file. The CLIs built from source into the Workspace image are checked on the image in `e2e.yml`. `make go-licenses` runs it locally (needs go-licenses) |
  | `secret-scan` | credential leaks: what a PR's merge commit reaches on a PR, every ref on a push to `main` (below) |
  | `release-scan` | the forbidden-token gate over the tracked tree — the same scanner the pre-commit hook runs over staged content |
  | `model-id-lint` | no model-id-shaped string literal in either Go module outside `workspace/agent/internal/modelfallback`; `// model-id-lint:allow <reason>` marks one that chooses no model |
  | `migration-versions` | sets the `migration-version` commit status on every open PR into `main`: failure when a migration the PR adds takes a version `main` already holds (compared as the runner reads it, so `95_x` and `0095_y` collide), shares its version with another new file of the same PR, or has no readable version. This job is the script's self-test; the status is posted by `migration-version.yml`, which has no cancel-in-progress, on the PR's own events (including a retarget to `main`) and again for every open PR on each push to `main`. `scripts/migration-versions.sh` |

  To make it a required check on `main`, require the context **`migration-version`**
  (the commit status, not the `migration-versions` job or the `migration-version.yml` workflow's `publish` job), source GitHub Actions. It judges
  each PR against `main` only, never against another open PR: two open PRs that take
  the same number both stay green until the first merges, and the push that merge makes
  turns the second red. A fork PR's token is read-only, so its PR is checked without a
  status and stays unmergeable until the next push to `main`, or until a maintainer runs
  `gh workflow run migration-version.yml --ref main`. The same manual run re-posts every open PR's
  status after an outage or a broken job.

  On a pull request, the `changes` job skips the build and test jobs when every changed
  path is inert: `docs/`, `guide/`, the release notes and the changelogs generated from them, the
  top-level `*.md` files and the docs checker. The list and the reasons are in
  `scripts/ci-changes.sh`. The secret and forbidden-token scans and `docs.yml` still run.
  The Go and Console tests that read `docs/` or `guide/` run in `docs.yml`'s
  `docs-against-code` job on every pull request (`make docs-code-tests`): name such a Go test
  `TestRepoDocs*`, and list a Console one in `DOCS_CONSOLE_TESTS` in the `Makefile`.
  Pushes to `main` always run every job.

  `docs.yml` runs `scripts/docs-check.py` on the same triggers. The end-to-end
  workflow is separate because building images is heavy. Upstream CLI breakage is a
  third system (below). The workflows that bake images (for example the workspace
  image for a development deployment, and the engine images) and `publish-dist.yml`
  run on dispatch only; `release-gate.yml` runs on dispatch, and on a push that changes
  it on the packaging branch (see
  [deploy/release/notes](../../deploy/release/notes/README.md)).

  `image-vuln-scan.yml` (weekly, and after each `publish-dist`) scans the latest published images
  and keeps one tracking issue; how that issue becomes a patch release is
  [94](94-patch-release.md).

  Both `release-gate.yml` and `publish-dist.yml` also list the open `cli-drift` issues as
  warnings and in the job summary (`deploy/release/cli-drift-warn.sh`). It only warns: drift is
  the steady state, so it never fails a release, and a failed listing is itself a warning.

### End to end: image smoke, fleet, UI, real API

Four layers. **L1** is the image smoke test (§10.3, seconds). **L2** is `e2e/` (a Go
module, standard library only). **L3** is `console-e2e/` (Playwright). **L4**
(`e2e/live_test.go`) uses real credentials and is manual only.

- **L2** starts the CP headless, and through the public API alone starts a workspace,
  creates a **shell session**, types into it, reads the effect back through the
  filesystem API, and stops — against a real container. Being a shell session, it needs
  **no LLM credentials**.
- **L2, multi-member** (`e2e/members_test.go`) runs the CP with `AUTH=proxy`, so a test
  acts as any member by setting `X-Forwarded-Email`; a super_admin identity creates a
  tenant of the test's own and invites the members, and every request carries
  `X-AF-Tenant`. Each member gets a real workspace container, and a git remote both of
  them can reach is served by the test process (`git http-backend`, no credentials) on
  the docker bridge gateway. `TestMemberHandoff` drives ADR 0057's handover on it: the
  push gate, share, offer, the recipient's inbox and notification while both workspaces
  are stopped, the launch from the offer (its HEAD is the offer's `head_sha`), accept,
  decline and unshare → expired. `e2e/limit_board_test.go` checks what other members see
  on the limit board: `TestLimitBoardVisibility` (no docker) feeds it through the
  Console's usage-observation post, and `TestLimitBoardReaperPull` through the reaper's
  read of a running workspace whose claude capture is written inside the container, with
  the sweep shortened to 2 s in that test's CP only. The member inbox's acceptance
  (docs/log/130) runs on the same harness: `e2e/inbox_test.go` uses the inbox routes only
  and needs no docker (except `TestInboxMemberRemoval`, whose workspace destroy goes
  through the runtime); `e2e/inbox_workspace_test.go` needs a member's workspace. They
  read the CP's SQLite database read-only through `python3`, restart the CP where only
  start-up does something (the purge), and start the CP's workspace-only listener on the
  bridge gateway (`cpReachableEnv`) so the workspace's memo tools reach the CP. The
  file's doc comment says how to add another scenario; `TestGitRemote` and
  `TestMemberFleetSetup` cover the harness without docker.
- **L3** opens the Console in a real browser, opens a session, types into xterm, and
  observes the effect through the filesystem API — because xterm draws to a canvas and
  the characters cannot be read from the DOM. It needs a built `console/dist`, and uses
  `/usr/bin/chromium` unless `E2E_CHROMIUM_PATH` names another.
- **L4** runs `claude -p` inside a shell session to confirm the claude CLI can actually
  talk to Anthropic. It runs only when `E2E_ANTHROPIC_API_KEY` (metered) or
  `E2E_CLAUDE_OAUTH_TOKEN` (a `claude setup-token` token, subscription quota) is set.
  **It consumes billing or subscription quota, so it is never on an automatic
  trigger.**

```bash
cd e2e && WS_IMAGE=agent-fleet/workspace:dev go test -v -tags e2e -timeout 15m ./...
cd console-e2e && npm ci && npx playwright test
```

- `e2e.yml` runs on PRs to main that change the Workspace image inputs (`workspace/`,
  minus test-only files) or the harness (`e2e/`, `console-e2e/`, `deploy/local/e2e-smoke.sh`,
  the workflow itself), a nightly cron against main, and manual dispatch — **never on a
  push**. A PR touching only `control-plane/` or `console/` does not run it (L2/L3 build
  those from source, so they are not image inputs); such a break is caught by the
  nightly run, with `ci.yml` as the PR-time guard. Its jobs are `e2e` (L1 → L2) and `ui-e2e`
  (L3, which uploads traces and the CP log on failure), in parallel, and `live-smoke`
  (L4), only on dispatch with `live`. Its image build passes no platform argument, so
  it covers **amd64 only**: the arm64 assets (the per-arch sha256 pins for agy, cursor,
  kiro and muse) are not build-verified there.
- Missing prerequisites (docker, a built image, and for L3 `console/dist`) cause a
  skip; CI sets `E2E_REQUIRE=1`, which turns that into a failure.
- Safe to run on a development host with a live fleet: each layer uses a separate
  development user (`e2e`, `e2e-ui`, `e2e-live`; the multi-member tests a random tenant
  slug that scopes every container and network), ports are allocated dynamically, and
  teardown is built in. **One at a time** on a memory-constrained host.

### Kubernetes live harness (`AF_K8S_LIVE`)

Only someone changing the `kubernetes` adapter runs it; an operator never needs it, so it is not in the guide.

ADR 0106 decision 10's live harness runs the adapter against a cluster stood up by
[Build on GKE](../../guide/operate/kubernetes/gke.md), from a developer's machine: `TestKubernetesLive*` in `control-plane/internal/runtime/runtime_kubernetes_live_test.go`.
It is skipped (and says so) unless `AF_K8S_LIVE=1`. It creates workspaces named `live-…` with
real disks in the workspace namespace and removes each one when its test ends, by Destroy and
then by `kubectl` for anything left; it checks on Google Cloud that the disks are gone too.

The adapter runs with **the CP's own RBAC**: a short-lived token of the `af-cp` service account,
so a permission missing from `cp-rbac.yaml` fails the run (the harness also checks that the token
cannot list nodes). The harness's own checks, its cleanup and what stands for someone else (a
pod deleted behind the CP's back, the runbook's operator) use `kubectl` with your kubeconfig.

```bash
# with the shell variables of guide/operate/kubernetes/gke.md (LOCATION is the cluster's own
# location: the region, or the zone of a zonal cluster) and kubectl pointed at it (step 3)
W=$(mktemp -d); umask 077
kubectl -n "$PREFIX-cp" create token af-cp --duration=1h > "$W/cp-token"
kubectl config view --raw --minify -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 -d > "$W/ca.crt"
export AF_K8S_LIVE=1
export AF_K8S_LIVE_SERVER=$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
export AF_K8S_LIVE_CA_FILE=$W/ca.crt AF_K8S_LIVE_TOKEN_FILE=$W/cp-token
export AF_K8S_NAMESPACE=$PREFIX-ws AF_K8S_STORAGE_CLASS=$PREFIX-workspace AF_K8S_SERVICE_ACCOUNT=af-workspace
export AF_K8S_WORKSPACE_IMAGE=<the image of cp.env>
export AF_K8S_NODE_SELECTOR=agent-fleet.io/pool=workspace AF_K8S_HOME_GIB=10 AF_K8S_STATE_GIB=5
export AF_K8S_LIVE_GCE_PROJECT=$PROJECT                     # optional: check the disks on Google Cloud
# decision 7's probes: the deployment's own addresses (host:port, comma-separated)
export AF_K8S_LIVE_PROBE_OPEN=af-cp-internal.$PREFIX-cp.svc:8098
export AF_K8S_LIVE_PROBE_CLOSED=af-cp.$PREFIX-cp.svc:8099,<Cloud SQL private IP>:5432,<an unused node-range address>:22
cd control-plane
go test -count=1 -run 'TestKubernetesLive(Lifecycle|StartStopRaces|NetworkProbes)' -v -timeout 50m ./internal/runtime/
go test -count=1 -run 'TestKubernetesLive(HomeWipes|EraseHomeRestart|DestroyRestart)' -v -timeout 50m ./internal/runtime/
```

Before it acts, the harness checks that `kubectl`'s current context names the same API server and
CA as `AF_K8S_LIVE_SERVER` and `AF_K8S_LIVE_CA_FILE`, and pins every call to that context. Each
command has its own time limit, so a hung step fails the test and its cleanup runs; `go test`'s
own `-timeout` does not run cleanups, so keep it well above the run, and if it ever fires, do the
check below by hand.

The token lives an hour, and so does a Google Cloud access token behind `kubectl`: run the
scenarios in groups, as above, minting a fresh token for each. Each group takes 5–15 minutes.
A scenario whose race or window was not observed in a run (a Stop that met no pod being created,
an erase that finished before the restart) fails as `INCONCLUSIVE` rather than passing.

The network probes expect every node's ports closed, the pod's own node included, and
`AF_K8S_LIVE_PROBE_INTERNET` (default `1.1.1.1:443`) open as the control.

Two scenarios act on nodes and need `AF_K8S_LIVE_DISRUPTIVE=1` as well. Run them only where no
member's session can be cut. Both need the workspace pool to be able to add a node: on Google
Cloud a node's boot disk (`workspace_boot_disk_gb`) counts against the region's `SSD_TOTAL_GB`
quota with `pd-balanced`, and a scale-up refused by the quota leaves the harness's pod pending
(the autoscaler's `FailedScaleUp` event says so). `AF_K8S_LIVE_GUARD_POD=<namespace>/<pod>`
names a pod the scenario must leave alone, such as a member's workspace on the nodes it
cordons: the test fails if its UID, node or restart count changes.

- `TestKubernetesLivePlannedUpgrade` cordons `AF_K8S_LIVE_CORDON_NODES` (comma-separated) for the
  test and checks that a Start lands elsewhere; it does not drain.
- `TestKubernetesLiveNodeUnreachable` cuts off the node its workspace lands on and follows "A node
  that stopped answering" ([guide](../../guide/operate/kubernetes/nodes.md#recover-from-an-unresponsive-node)). Cordon every other workspace node with `AF_K8S_LIVE_CORDON_NODES`, so
  that the autoscaler adds a node for it. The test refuses a node created before it began, and it
  cordons that node itself before checking its pods. Every pod on it must be the harness's own, a
  DaemonSet's, a static pod, or one named in `AF_K8S_LIVE_NODE_ALLOW_PODS` (`<namespace>/<name
  prefix>`, comma-separated; on GKE, `kube-system/konnectivity-agent-` is placed on new nodes).
  It takes three commands with `{node}` and `{zone}` filled in. The stop must cut the node off
  **without a shutdown the guest sees**. `gcloud compute instances stop` is an ACPI shutdown:
  the node terminates its pods and reports them before it goes, so Stop rightly settles, and the
  harness reports that run as `INCONCLUSIVE`. A power-off without a shutdown does not get there
  on GKE either: the node pool's instance group recreates a VM that terminated within seconds,
  and the node controller then deletes the old Node object and its pods, so Stop settles with no
  operator action (also `INCONCLUSIVE`). On GKE the scenario needs a node whose VM keeps running
  but stops answering. The stop command does that by stopping the kubelet through a node debug
  pod; `{kubectl}` is the harness's pinned kubectl. It first sets a host timer that starts the
  kubelet again after 15 minutes, because once the kubelet is down nothing reaches the node
  through the cluster. `AF_K8S_LIVE_NODE_HALT_CMD` is then the runbook operator's VM stop, run
  after Stop has failed. The status command prints the VM's id too: a run counts only while the
  pod, the Node object and the stopped VM stay the ones it cut off, until the pod is gone. If the
  provider replaced the node or VM in between, that also removes the pod, so the run is
  `INCONCLUSIVE`. On GKE with node auto-repair, use the auto-repair mode below instead (see
  "On GKE" under "A node that stopped answering"). The optional `AF_K8S_LIVE_NODE_RECOVER_CMD` (for example
  `gcloud compute instances reset …`) recovers a node left cut off with its VM running. Without
  it, the cleanup waits up to 17 minutes for the timer before deleting anything. The cleanup
  deletes only the debug pods the stop command reported creating, by name and UID. The debug
  pod has to run as root, hence the custom profile file:
  ```bash
  echo '{"securityContext":{"runAsUser":0,"runAsNonRoot":false}}' > "$W/debug-root.json"
  export AF_K8S_LIVE_NODE_STOP_CMD="{kubectl} debug node/{node} -n default --profile=sysadmin --custom=$W/debug-root.json --image=<workspace image> -- chroot /host sh -c 'systemd-run --on-active=900 systemctl start kubelet && systemctl stop kubelet'"
  export AF_K8S_LIVE_NODE_HALT_CMD='gcloud compute instances stop {node} --zone {zone} --project '"$PROJECT"
  export AF_K8S_LIVE_NODE_STATUS_CMD='gcloud compute instances describe {node} --zone {zone} --project '"$PROJECT"' --format="value(status,id)"'
  export AF_K8S_LIVE_NODE_START_CMD='gcloud compute instances start {node} --zone {zone} --project '"$PROJECT"
  ```

  On GKE with node auto-repair, set `AF_K8S_LIVE_NODE_MODE=auto-repair`. No halt runs: after Stop
  has failed, the node's auto-repair must free the pod within 20 minutes while the kubelet is
  still down. The repair record must name the repair: exactly one `AUTO_REPAIR_NODES` of that
  node in `AF_K8S_LIVE_GKE_PROJECT` (the project ID and number, comma-separated; operation links
  carry the number), `AF_K8S_LIVE_GKE_LOCATION` and `AF_K8S_LIVE_GKE_CLUSTER`, started between the
  cut and the pod's end. That repair must then finish without an error, and the Node object must
  have been replaced. The kubelet timer
  has to outlast the 20 minutes, and `AF_K8S_LIVE_NODE_RECOVER_WAIT` has to cover the timer. The
  harness refuses a wait of 20 minutes or less, or one over 45. The whole set:
  ```bash
  export AF_K8S_LIVE_NODE_MODE=auto-repair AF_K8S_LIVE_NODE_RECOVER_WAIT=32m
  export AF_K8S_LIVE_GKE_PROJECT="$PROJECT,$(gcloud projects describe "$PROJECT" --format='value(projectNumber)')"
  export AF_K8S_LIVE_GKE_LOCATION="$LOCATION" AF_K8S_LIVE_GKE_CLUSTER="$PREFIX-gke"
  export AF_K8S_LIVE_NODE_STOP_CMD="{kubectl} debug node/{node} -n default --profile=sysadmin --custom=$W/debug-root.json --image=<workspace image> -- chroot /host sh -c 'systemd-run --on-active=1800 systemctl start kubelet && systemctl stop kubelet'"
  export AF_K8S_LIVE_NODE_REPAIR_EVIDENCE_CMD='gcloud container operations list --location '"$LOCATION"' --project '"$PROJECT"' --filter="operationType=AUTO_REPAIR_NODES AND startTime>={since}" --format=json'
  # STATUS_CMD and START_CMD as above; no HALT_CMD
  go test -count=1 -run 'TestKubernetesLiveNodeUnreachable' -v -timeout 75m ./internal/runtime/
  ```
  A pass takes about 21 minutes: about 4 for the first start, up to 20 for the repair, and about
  2 for the next start. A failure while the node is cut off adds up to the 32-minute wait, which
  can outlast an hour's token; then check the node and the debug pod by hand. Start with a
  freshly minted token, for both the CP's token and the Google Cloud token behind kubectl.

Afterwards, check that nothing of the harness is left:
`kubectl -n "$PREFIX-ws" get sts,pvc,pods,svc,secrets | grep live-`, `kubectl get pv | grep live-`
and `gcloud compute disks list --project "$PROJECT" --filter="-users:*"`.

### Detecting upstream CLI breakage

**Why end-to-end is not enough.** `e2e.yml` passes no version build arguments, so it
always verifies **the pinned version**. A workspace that opted into self-update installs
latest at start — **so the version CI looks at and the version the fleet runs are
different things**. On top of that, L4 runs headless, where no TUI and no footer is
drawn. Because of those two gaps, breakage in claude's state detection
(`workspace/agent/internal/tmuxx`) went **three times** (as of 2026-07-17) undetected by
a green CI and was found by hand on the live fleet.

Two complementary systems close it — neither works alone:

| | version drift (`cli-drift.yml`) | contract tests (one workflow per CLI) |
|---|---|---|
| Watches | the version **number** (pin vs published latest) | the **behaviour**, against the real CLI |
| Answers | "is it time to look?" | "did it actually break?" |
| Cost | free | free to subscription quota, by tier |
| Frequency | every 2 hours | PRs to main (relevant paths), a weekly cron, and dispatch (claude, copilot, agy, cursor and kiro are dispatch-only) |
| Goes red | only if the check itself fails | when a contract breaks (a step that depends on an outside service can be report-only, e.g. opencode's live Tier B turn) |

Drift is **the normal state** — some CLIs move every few days — so the drift workflow
does not go red, and most of it needs no person. It opens an issue for a CLI only when
a person has something to do (§10.2.2) and closes it when that is done. The rows it checks are the CLI manifest, `workspace/agent/internal/climanifest/cli-manifest.psv`:
every agent CLI whose version is pinned, plus `rtk`. lcpp is not among them: it runs
in-process against a self-hosted engine and has no upstream CLI.

The same workflow's `apt-pins` job checks the Debian package pins with
`deploy/local/apt-pin-check.sh`. It reads them out of every `apt-get install` in
`workspace/Dockerfile` (today only `ARG CHROMIUM_VERSION`): every package of a pin must still be listed for
amd64 **and** arm64 in trixie, trixie-updates or trixie-security. trixie-security keeps
only the current build, so a pin disappears as soon as Debian ships the next update — for
one architecture first, sometimes — and the next uncached image build fails. That is a
broken build, not steady-state drift, so this job goes red; its output names the newest
version served on both architectures. `deploy/local/apt-pin-check-test.sh` pins its verdicts.

The bump itself is `apt-pin-bump.yml` (every 6 hours, and on dispatch). It moves an ARG pin
to that newest version when it is newer than the pin (never a downgrade, nothing when an
index could not be read; `deploy/local/apt-pin-bump.sh`, pinned by
`deploy/local/apt-pin-bump-test.sh`). It keeps one PR on `automation/apt-pin-bump` with the
same mechanics and token as the CLI bump PR (§10.2.2), and after each push it dispatches a
two-architecture `dev-image.yml` build of the workspace on that branch. PR CI does not build
the image, so that build is the evidence: the Dockerfile asserts the installed version,
`chromium --version` and the sandbox mode. Merge once it is green. `publish-dist.yml`'s
preflight runs the same check, because a release builds without layer cache and is the first
build to meet a pin that has gone.

A second workflow, `cli-release-watch.yml`, compares the published versions every 2 hours (drift at :00, the watcher at :30, the
pin-bump backstop at the next odd hour) and
dispatches a contract **only for the CLIs whose version actually changed** (the kinds
are `KINDS` in `deploy/local/cli-release-edges.sh`). Its state lives in one issue:
`tested` markers are appended as comments, because repository variables
cannot be written with the default token (`deploy/local/cli-release-state.sh`). It
records `tested` only when the contract succeeds. A contract that finishes red for
`latest` writes a `red` marker for that version (and a row in the `Red contracts` section
of that CLI's update issue, which also flags a contract workflow that failed its last 2
runs on `main`; `deploy/local/cli-contract-report.sh`), and the watcher does not
dispatch that version again, so a failing release does not spend the contract's quota
12 times a day. A new release, a passing run (`tested == latest` wins) or a manual dispatch
releases it; a cancelled or timed-out run leaves no marker and is retried.
A CLI whose credential cannot be supplied unattended is not dispatched. This covers a
missing secret, and cursor and kiro, whose credentials rotate. For those the CLI's update
issue asks a person to run the contract — "detected" is never recorded as "tested". muse needs no credential for its contract, so it is
dispatched unattended.

**One unreadable release source does not stop the watcher.** Each row is fetched
independently; a row that cannot be read is reported as unknown and only that row's
dispatch and state update are skipped, while the rest of the run proceeds. The watcher
goes red only when not one source answered. The rows that could not be read are named
in the job summary, and every run writes its own liveness — last clean fetch, last
failing rows — into the `watcher` block of the state issue's body, so a `tested` version
that has stopped moving can be told apart from an upstream that has stopped releasing.
`deploy/local/cli-drift-stub-test.sh` pins both decisions. The last step, the bump PR
itself, is `cli-pin-bump.yml` (§10.2.2).

**One workflow file per CLI** (`claude-tui-contract.yml`, and `<kind>-contract.yml` for
the others). Path filters and dispatch inputs are per workflow, so putting them in one
file means (1) unrelated changes trigger runs and (2) inputs get mixed up — which really
happened: codex's Tier 2 and claude's L4 shared a single `live` input, and one dispatch
spent both quotas. Separate files make that coupling structurally impossible. The
cross-cutting exceptions are the two scheduled watchers, and `mcp-config-contract.yml`
(no credentials), which verifies one registry-side contract across several CLIs at
once: the shape of the global MCP config file af writes for each CLI. CI covers
claude, codex, opencode, copilot and cursor; kiro (needs a login) and agy (will not
start on the runner) are not covered there. muse and lcpp have no such file — they get
their servers on the wire and in process (`ServedKinds` in
`workspace/agent/internal/mcpreg/materialize.go`).

Shared setup (Go, Node, tmux and the real CLI) lives in the composite action
`.github/actions/setup-agent-cli`, parameterised by `pinned | latest | <version>` (an
explicit version for the npm CLIs only), so the same test can be aimed at "what we
bake" or "what the fleet runs". muse's contract installs the release artifact itself,
because verifying the manifest's checksum is part of what it tests.

**Build tags.** The Go tests that need something a plain `go test ./...` cannot assume sit
behind one of three build tags in `workspace/agent`. The tag says what running the test
costs; which CLI it exercises is in the test name (`TestDriftCodex…`, `TestContract…`,
`Test<Kind>TUIMirrorContract`), and every workflow selects its tests with `-run`.

| Tag | Needs | Without it |
|---|---|---|
| `contract` | the real CLI on `PATH` (and tmux for the pane tests). Some tests that spend a turn also wait for their own opt-in (`CLAUDE_CONTRACT_LIVE`, `COPILOT_CONTRACT_LIVE`, `AF_IMAGEGEN_LIVE`); the TUI probes (`TestClaudeTUIContractLive`, `TestClaudePlanApprovalContractLive`, `Test<Kind>TUIMirrorContract`) do not, and run a real turn wherever the CLI is signed in | skips, or fails under `E2E_REQUIRE=1` |
| `contract_live` | real codex credentials; every test spends real turns (`codex-contract.yml`'s `live-drift`, dispatch only) | fails |
| `contract_manual` | a person: an engine endpoint they provide (`AF_LCPP_LIVE_*`) or an interactive sign-in (`AF_AGY_LOGIN`); no workflow runs it | skips |

On a machine where the CLIs are signed in, a bare `go test -tags contract ./...` therefore
spends real turns on several vendors at once: narrow it with `-run` to one CLI, as the
workflows do.

`ci.yml` vets all three through `scripts/vet-build-tags.sh`, which also fails on any tag it
does not know, so a new tag is added there or it goes red. The `e2e` module has its own
`e2e` tag (§10.4, end to end).

### Working in a public repository

This repository is public. **The secrets themselves are not in it** — they are stored
encrypted in the repository settings — and the following must stay true:

- **Fork PRs never get secrets.** The `pull_request` trigger does not pass them, and we
  rely on that. **`pull_request_target` and `workflow_run` are not used** — both are the
  classic hole of "give code written by a fork execution rights *with* secrets".
  No self-hosted runners either.
- **Jobs that authenticate with real credentials run only on `workflow_dispatch`** (for
  example `e2e`'s `live-smoke`, `codex-contract`'s `live-drift`, and the dispatch-only
  contracts). No job a pull request triggers reads a credential secret, so a fork PR
  cannot go red for missing secrets. The scheduled release watcher only checks whether
  those secrets exist before it dispatches.
- **Never interpolate `${{ github.event.* }}` into a `run:` block** — that is shell
  injection from a PR title.
- **Write secrets to a file; never to stdout.** For example, kiro's auth database is
  stored as eight base64 parts and decoded straight into a file.
- **Treat artifacts and run logs as published.** Anyone can download them from a public
  repository. Secrets are masked on an exact match, but **values derived from them are
  not** — so, for example, the observed TUI frames of a signed-in session have the
  account name and email redacted before upload.
- **Declare `permissions:` in every workflow**, so least privilege survives a change of
  default.

**Credential leak detection** (`ci.yml`'s `secret-scan`, gitleaks). In a public
repository a leak is instantly public and cannot be undone, so the scan covers history,
not the diff. The scope depends on who is asking (`scripts/secret-scan.sh`):

- **A PR** scans what its merge commit reaches: `main`'s history plus the PR's own
  commits. A credential-shaped value on an unrelated branch cannot fail it. (The scan used
  to cover every ref on every PR, so one fixture pushed on any branch turned all open PRs
  red until an allowlist entry reached `main`, and a re-run did not help because it
  re-scans the old merge commit.)
- **A push to `main`, and a manual run,** scan every ref, and so does the daily
  `secret-sweep.yml`. A finding fails that run; the sweep also opens (or refreshes) one
  issue (rule and commit only, never a value or a path), which the first clean sweep
  closes. Only a scan that completed touches that issue, and only a run on `main`.
- **What this gives up:** a leak on a branch that has no PR is reported by the next push
  to `main` or the daily sweep, not by the next PR, and only while a branch or tag still
  reaches the commit when they run. Pushing it already published it, so the PR gate never
  prevented that leak; it only reported it.

What matters in both:

- **Always pass `-m`.** Without it the scanner skips merge commits, and **anything
  introduced while resolving a conflict stays unscanned behind a green check** — when
  the scan was introduced this repository had 138 such merges, and the first scan
  really did have that hole.
- **End the revision list with `--`.** A tracked file named `HEAD` at the repository root
  makes `git log HEAD` ambiguous; git errors, and the scanner reports a clean scan of 0
  commits. For the same reason `scripts/secret-scan.sh` treats a failed `git log` (the
  scanner drops that failure when git printed nothing on stderr) or an error the scanner
  logs as an incomplete scan (exit 3), not a clean one.
- **Keep file names out of the public log.** The scan runs without `--verbose` and prints one
  line per finding with the rule, the commit and the line number, taken from the JSON report.
  A finding's path is not printed: the scanner redacts the matched text but not the path, and a
  credential-shaped value that is also part of a file name would be published through it.
  To see the path, run `scripts/secret-scan.sh pr --verbose` locally or `git show --stat <commit>`.
  The script accepts only `--report-format json`, `--report-path FILE` and `--verbose`; any other flag is refused (exit 2), because gitleaks has too many spellings of "report to stdout" and "other format" to refuse one by one.
- **Pin the scanner's version and checksum**; do not depend on a marketplace action.
- **Exclude false positives by the value, with a regular expression — never by a path
  alone** (`.gitleaks.toml`; a rule may narrow a value to one file with
  `condition = "AND"`). Excluding a path means a real secret in that file would go
  unnoticed.
- The first full-history audit (2026-08-01) found **zero real credentials**,
  cross-checked by expanding every reachable blob rather than walking the commit log.
- **The Workspace image ships the same scanner** (`GITLEAKS_VERSION` in
  `workspace/Dockerfile`, installed to `/usr/local/bin/gitleaks`), so a session can scan before
  it pushes. The image builds it from the pinned upstream tag in the `gitleaksbuild` stage
  (Go from `GO_VERSION`, `GITLEAKS_COMMIT` pins the tag's commit) instead of downloading the
  release: upstream's 8.30.1 binary carries Go standard library and `x/crypto` findings that only a
  rebuild removes (#4959). CI keeps installing the upstream release binary (SHA-256 pinned) on its normal path, since it is not shipped. Nothing runs it on
  its own and no hook is installed into a member's repositories. **To bump it**, change `VERSION` and
  `SHA256` in `.github/actions/install-gitleaks/action.yml` (the install step `ci.yml`'s
  `secret-scan` and `secret-sweep.yml` share) and `GITLEAKS_VERSION` and `GITLEAKS_COMMIT` in the
  Dockerfile in the same change: `TestGitleaksPinMatchesCI` (`workspace/agent`) fails when the two
  versions disagree, and the stage fails the image build when `GITLEAKS_COMMIT` is not the tag's
  commit. Then run `govulncheck -mode=binary` on the built binary: the module bumps in the
  stage are the ones that scan flagged, and a new release may need others. It is not
  in `cli-pin-bump.sh` (a watch-only manifest row with no `pr-gated` flag); the image smoke
  (`deploy/local/e2e-smoke.sh`) checks the pinned version, and the guide page is regenerated with
  `python3 scripts/workspace_image.py`.

## 10.5 Commits and branches

[CONTRIBUTING](../../CONTRIBUTING.md) owns these rules. Its
[Ground rules](../../CONTRIBUTING.md#ground-rules) cover secrets, the pre-commit hook,
keeping the core deployment-independent and `gofmt`. Its
[Commits & PRs](../../CONTRIBUTING.md#commits--prs) section covers the trunk and
release branches, the message format and language, the forward-compatibility note a
migration needs, and the `Co-Authored-By` attribution. [AGENTS.md](../../AGENTS.md)
repeats what an agent needs at commit time and points back there.

## 10.6 Documentation

What to update when you change what is the
[update-trigger table](README.md#update-trigger). The norms every shelf follows are
[CONVENTIONS](../CONVENTIONS.md).

### Rewriting the Japanese Console catalogue (`catalog-diff-check.py`)

A wording pass over `console/src/lib/i18n/locales/ja/<domain>.ts` may change prose and
nothing else. `scripts/catalog-diff-check.py <ref>` compares the files at `<ref>` with the
working tree and fails on a change outside string-literal contents (keys, order, comments,
`+` structure), on a changed key set, on any edit under `locales/` outside `ja/`, and, per
changed value, on any difference in the multisets of `{placeholders}`, Trans slots,
digits, ASCII words, 「…」 contents, `code` spans, line breaks, edge whitespace and the
terms of `guide/ref/glossary.ja.md`. Reword a UI label (at most 15 characters, no 「。」)
only on purpose: it fails without `--allow-labels`, and with it every `old -> new` pair is
printed for review. A changed value whose old text is still quoted in `guide/**/*.ja.md`,
console tests, Go sources or `workspace/agent/knowledge/af-usage.md` is reported as PINNED
with `file:line` and fails; update that citation in the same PR (`--list-pinned` prints
just those locations). A short common-word label can also be quoted for another purpose;
after reading the hit, accept exactly that one with `--exempt-pin KEY@PATH[:LINE]` (printed
as EXEMPT and counted, other hits still fail). A guide quote that reproduces only the start of a sentence, or any
quote that does not contain a whole old clause, is not searched; after a rewrite, search
the guide by hand for the opening words of each changed value. It does not judge meaning, and, like
`scripts/guide-diff-check.py`, it is for local use and is not part of CI. Its tests are
`python3 -m unittest discover -s scripts -p test_catalog_diff_check.py`.

#### `--lang en`: the English catalogue

`--lang en` points the same script at `locales/en/<domain>.ts` to guard a wording pass over
the English strings. ja is the canonical source and en is derived from it, so a rewrite must
keep meaning parity with ja; the script holds the structure and the facts, a reviewer judges
the meaning. The default (no flag) is the ja mode above, unchanged. In en mode any change
outside `en/` (`ja/` included) fails, and the key, order and file rules are the same. Per
changed value, instead of the ASCII-word rule it compares the multisets of `{placeholders}`,
Trans slots, digits, `code` spans, line breaks and edge whitespace, plus ALL_CAPS words,
identifiers (paths, env vars such as `AF_MASTER_KEY`, snake_case and dotted names, `--flags`,
CLI and product names such as `codex`, case included), the contents of `"…"` quotes and the
→ and ⚠ marks. The glossary is the Screen column of `guide/ref/glossary.md`, matched
case-insensitively on word boundaries (a plural `s` is the same word). A label is at most 30
characters with no sentence-ending punctuation (`--allow-labels` as before). PINNED splits the old
text at sentence ends, `{x}` slots and line breaks (clauses of 20+ characters) and searches
`guide/**/*.md` except `*.ja.md` and `README*.md`, console tests and Go sources (not `workspace/agent/knowledge/af-usage.md`, a Japanese
document); a label is also looked for as `**label**`, `"label"`, `'label'` and `` `label` ``;
`--list-pinned` and `--exempt-pin` work as in ja mode. A change in the count of a restriction
word (only, never, must, not, cannot, default, required, unless, except; `can't` and `n't`
count as their long forms) in a changed value prints `WARN restriction` and is totalled on a
`warnings:` line; it never fails the run, but the rewrite deserves a human look.
`--triples` prints `key`, the current ja value, the old en and the new en for every changed
value as TSV (tabs and line breaks escaped) and exits 0, for the reviewer comparing meaning
against ja. Not part of CI.

**Approving an intended term change** (`--allow-term`, `--allow-terms-file`). A rewrite that
applies a terminology decision changes the glossary counts (and, in ja, the Latin-word counts:
`OFF` → `オフ`), which the checks above report. Approve exactly that change, per key:

```
--allow-term KEY:OLD>NEW[*N]              repeatable; N defaults to 1
--allow-terms-file PATH                   lines KEY<TAB>OLD<TAB>NEW[<TAB>N]; blank lines and # comments skipped
```

The allowance holds only if, in that key's changed value, the count of OLD fell by exactly N
and the count of NEW rose by exactly N, in every category that counts the term (the glossary,
and the Latin-word rule in ja or the ALL_CAPS rule in en; a term no category counts is
counted directly). Everything else in the value is still held to the unchanged checks, the
same term changing in another key still fails, and `--allow-labels`, PINNED and the other
categories are not relaxed. Each applied allowance is printed (`ALLOWED term: … OLD -> NEW xN
(OLD a -> b, NEW c -> d)`). An allowance that did not apply (wrong direction, wrong count, the
key unchanged or absent) is `FAIL allow` with the counts it saw, and the drift it was meant
to explain fails too. The `failures:` line gets an `allow=` entry only when an allowance is
given, so a run without the flags prints exactly what it printed before. Counting rules are
the existing ones (substring in ja, so `既定` inside `既定値` counts; word boundary in en).

A term that two categories count (an en ALL_CAPS glossary term such as `DEFAULT`: glossary,
case-insensitive, and caps, exact) is summed per (category, unit), so `default DEFAULT` →
`standard standard` needs both `Default>standard` and `DEFAULT>standard`. Messages name the
category (`[glossary]`, `[caps]`, `[latin]`, `[direct]` for a term no category counts).

Allowances of one key that repeat the same OLD and NEW add up (two `OFF>オフ` equal `*2`). A
term that is OLD in one allowance and NEW in another of the same key (reversed or chained) is
refused with exit 2, because the two would cancel; state the net change as one allowance. In
the TSV file the fields are taken as they are, so terms may contain `>`, `*` or `:`; on the
command line `KEY` ends at the first `:`, `OLD` at the first `>`, and a trailing `*digits`
on NEW is the count (use the file for a term that ends that way).

Worked example (ja; `既定 OFF。` → `既定ではオフです。`, `デフォルト` → `既定`):

```
python3 scripts/catalog-diff-check.py origin/main --allow-labels \
  --allow-term 'agents.note_x:OFF>オフ' --allow-term 'surface_color.default:デフォルト>既定'
```

Without the flags this reports `FAIL latin` (`OFF` removed), `FAIL glossary` (`オフ` 0 → 1)
and `FAIL glossary` (`既定` 0 → 1); with them, two `ALLOWED term:` lines and exit 0. Applying
the same decision to a second key needs a second allowance. en works the same way
(`--lang en --allow-term KEY:OFF>off`; glossary terms are matched case-insensitively).

**Label sync** (`--list-citations`, `--rewrite-guide`, `--allow-split`). A label
rewrite must keep every citation in sync in the same PR. The always-on SPLIT check
looks across **all domains of the selected language**, even when explicit file
arguments restrict the review: every key with the same old label must change to the
same new text. Otherwise `FAIL split` lists the divergent keys and exits 1.
`--allow-split KEY,KEY` (repeatable) approves a reviewed independent use only when
all participants in the reported split are named, including the changed key;
malformed lists exit 2 and stale keys fail. An approved split is still never
rewritten automatically, because a citation cannot identify which key it means.
Runs without a split or new flags retain their previous output.

```
python3 scripts/catalog-diff-check.py origin/main --list-citations
python3 scripts/catalog-diff-check.py origin/main --allow-labels --rewrite-guide
```

`--list-citations` is read-only and exits 0, including for a split. Its sections are
`guide`, `console tests`, `af-usage.md`, `af-usage.coverage.tsv`, and `Go sources`.
Every row is `path:line<TAB>form<TAB>old<TAB>new<TAB>key`; backslashes, tabs and line
breaks in values are escaped. Shared keys each receive their own rows. These modes,
`--list-pinned`, and `--triples` are mutually exclusive.

Matching is exact and case-sensitive: the complete contents of `「…」`, `**…**`,
quoted strings (`"…"`, `'…'`, backticks, curly double quotes), or a menu segment
separated by ` > ` or `→` must equal the old label. Menu cells end at the next
separator, line end, or punctuation such as parentheses, commas and table bars;
whitespace and formatting delimiters are retained. A bare match in guide prose
must have no Unicode letter, number or underscore immediately before or after it.
A label inside a longer quoted/bold span is excluded, so `保存` does not match
`「保存中」`, `**保存中**`, or `保存中`. Console tests and Go require exact quoted,
bracket or bold matches; the knowledge ledger additionally matches complete TSV
cells. ATX and setext headings are marked `heading`, regardless of their span form.
Fenced guide code is marked `code`. This conservative matching cannot identify
Japanese words embedded in prose or menu cells with explanatory suffixes: search
those manually as well.

`--rewrite-guide` writes only `guide/**/*.ja.md`; `--lang en` instead writes
`guide/**/*.md` excluding `*.ja.md` (including English README pages). It replaces
only exact bracket-quote, bold and menu spans on non-heading lines outside fenced
code. The first column of `guide/ref/settings.ja.md` (English: `settings.md`) is
also rewritable as `table-cell`. Changed `set.tab_*` or `tenant.tab_*` keys produce
`WARN SETTINGS TAB`: update those cells so `scripts/docs-check.py` continues to
pass; its rules are unchanged. Every edit prints `path:line old -> new`.

The tool checks every target's git status before writing any file. A staged,
unstaged or untracked dirty target is refused with exit 2; review its edits and use
`--force` to allow it. A second run makes no edits. Chained/swapped label mappings
are refused for automatic rewriting to prevent a later run from cascading into a
second replacement; handle those guide edits manually. Symlink targets outside
`guide/` are refused. Existing structure, term and label checks still apply.

After rewriting, the remaining citations are printed in the same TSV sections.
Headings (and their anchors and inbound links, including site `/ja/features/`
links), bare prose, other quoted forms, fenced code, tests, both knowledge files,
and Go sources need manual updates. Any remaining citation exits 1; reviewed
independent matches can use the existing `--exempt-pin KEY@PATH[:LINE]`, with
EXEMPT output and stale-exemption warnings. Exempted spans are also protected from
automatic rewriting. Re-run after the manual edits.

Worked example: when changing `保存` to `保存する`, first change **every** catalogue
key whose old text is `保存`, then run `--list-citations`. After review,
`--allow-labels --rewrite-guide` changes `「保存」` and `**保存**` to the new label,
but leaves `保存中` untouched and reports a heading such as `## 保存` and a test
assertion such as `toBe("保存")`. Update the heading, its links, and that assertion
in the same PR, then rerun the guard and `scripts/docs-check.py`. No catalogue
rewrite is needed to adopt this tooling, and it remains local-only, outside CI.

Automatic rewrites also protect Markdown source contexts: inline code (including
multiple backticks and multiline spans), fenced and indented code, initial YAML
front matter, HTML tags/attributes and comments, URLs, inline link destinations
and titles, and reference-link definitions. Exact citations in these contexts
are still listed as `code` or `metadata`, require manual review or `--exempt-pin`,
and are never automatically rewritten. Fences retain their opener's character
and length; only a same-character closing fence of at least that length, with no
trailing content, closes them. Blockquote and list containers are recognized.
Nested exact citations such as `「**label**」` and `**「label」**` are listed and
rewritten at their inner label range once; overlapping edits are refused.

Label-sync modes require both versions of each compared catalogue file. Added,
untracked, deleted or moved domain files produce an explicit error and exit 2,
instead of a misleading empty citation list. These modes also report the number
of compared files and changed labels on stderr; a zero result distinguishes no
catalogue diff against the ref from a diff with no changed labels.

Heading protection also applies inside blockquote and list containers, including
setext headings: their citation text and anchors remain manual. The settings
`table-cell` exception is limited to a changed `set.tab_*` / `tenant.tab_*` key's
first-column cell beneath a valid `タブ` (Japanese) or `Tab` (English) table header
and separator. Concept/layer tables and non-tab keys retain ordinary manual prose
handling. SPLIT remains always on: a partial shared-label rewrite intentionally
changes the failure output and exit status even without new flags. Byte-identical
legacy output is preserved for runs without a SPLIT violation or new flags.

For setext headings, every line of the preceding Markdown paragraph is manual,
including wrapped headings inside quote/list containers. Container normalization
also applies to reference-link definitions: their destinations, continued
next-line destinations and wrapped titles are protected as metadata. Blank lines
end these blocks, so ordinary citations in surrounding paragraphs remain eligible
for the normal rewrite rules.

### Japanese notation batches (`ja-notation-normalize.py`, phase B1)

`scripts/ja-notation-normalize.py` is a deterministic, local-only planner and editor
for notation in `console/src/lib/i18n/locales/ja/<domain>.ts`. It is not wired into
CI and does not evaluate TypeScript or call a service. This tool's introduction
changes no catalogue values. Terminology choices (sign-in/login, deployment,
terminal, limits, collapse) belong to B2; spelling decisions involving button
behaviour remain manual. The rules follow [style, terminology, and notation conventions](../CONVENTIONS.md#11-style-terminology-and-notation-ui-text-and-the-guide)
and the [glossary](../../guide/ref/glossary.md).

- **R1:** insert a half-width space at Latin/Japanese and digit/Japanese boundaries,
  e.g. `Gitホスティング` → `Git ホスティング`, `30日後` → `30 日後`.
  Placeholder boundaries are eligible only for the inspected numeric names
  `n`, `count`, `days`, `profiles`, `hosts`, `bytes`, `applied`; `{n}人` becomes
  `{n} 人`. Other names such as `{msg}` and `{name}` are skipped and reported.
  Existing spaces, string ends and Japanese punctuation/brackets
  (`、。「」（）・：`) are never changed. Single-token labels of at most three
  characters are skipped. Latin units, ranges, times, versions and multipliers
  (`30GB`, `30 GB`, `1〜10`, `12:30`, `v1.2`, `3x`, `×1.25`) are protected,
  including boundaries touching those tokens.
- **R2:** `既に` → `すでに`. `無い` → `ない` and `無く` → `なく` require an
  inspected key and its exact original value in `scripts/ja_notation_contexts.json`.
  Each occurrence is printed as `CONTEXT R2 key@offset token | full value`,
  including protected and rejected contexts. The adjective/auxiliary whitelist
  cannot approve a different key or changed sentence. Compound nouns (`無料`,
  `無効`, `無制限`, `無視`, `無理`, `無事`, `無限`, `無駄`, `無数`), noun `無し`
  and verb forms `無くす`/`無くなる` are never converted. Adding a new whitelist
  entry requires grammatical inspection; batch executors must not add approvals.
- **R3:** a plain `Workspace` word in running Japanese text becomes
  `ワークスペース`. Identifiers and adjacent Latin words (possible product names,
  including the catalogue's `Google Workspace` and `Workspace Agent`) are
  protected; the standalone `Workspace` label is skipped. As part of R3, remove
  half-width spaces between the converted word and Japanese letters, particles or
  punctuation (`Workspace を破棄` → `ワークスペースを破棄`). Keep spaces next to
  Latin words, digits, placeholders and code. Edge whitespace, tabs and line
  breaks stay intact. The dry-run shows this final Japanese text; R1 itself never
  removes spaces.
  Each affected key emits `KEY<TAB>Workspace<TAB>ワークスペース<TAB>N`, accepted
  by `catalog-diff-check.py --allow-terms-file`. Other unexplained glossary or
  Latin-token drift causes the entire value's proposal to be skipped.

All rules preserve code spans, placeholders' contents, complete Trans slots
(`<n>…</n>`/`<n/>`), quoted text (including Japanese bracket quotes), identifiers,
paths, URLs and environment variables. Unbalanced markup is skipped.
Agent-facing `plan.review_prompt_*` and `wi.prompt_*`, notification speech
(including `speech_bare` and other speech variants), `err.*`, `chat.report.*`
and `clean.reason*` are excluded. UI descriptions such as `launch.first_prompt_note`
remain eligible. Valid Unicode surrogate escape pairs are decoded for reports and
matching while their original escape bytes stay intact; unpaired surrogate escapes
are refused before any catalogue or artifact writes. Escaped characters and
boundaries between concatenated literals are skipped when an edit cannot map to unchanged source
syntax. The scanner mirrors the catalogue guard's tokenizer and edits only
literal contents; keys, comments, quote style, escapes, line breaks, entry order
and `en/` stay intact. Unsupported expressions, duplicate keys and symlink
catalogues are refused. Selected dirty catalogue files (staged, unstaged or
untracked) are refused before any edit unless `--force` is explicitly supplied
after review. This flag does not override any notation exclusion.

The report lists every proposed `key | old | new`, skips with reasons, and per-rule
replacement and skip counts per domain. `CANDIDATE (manual only)` lists label
pairs that differ by spaces, `…` or `を`, across domain boundaries; it never
chooses a spelling or changes ellipses. Shared labels are checked across the whole
catalogue: a proposal that would cause SPLIT is skipped with the other keys listed.
Select those domains together only when the batch's scope allows it.

```sh
python3 scripts/ja-notation-normalize.py --all
python3 scripts/ja-notation-normalize.py --domain settings --dry-run \
  --report "$AF_WORK_DIR/settings-plan.txt" \
  --allow-terms-out "$AF_WORK_DIR/settings-plan.tsv"
python3 scripts/ja-notation-normalize.py --domain settings --apply \
  --allow-terms-out "$AF_WORK_DIR/settings-applied.tsv" \
  --report "$AF_WORK_DIR/settings-applied.txt"
# Comma-separated domains and a nonempty subset of R1,R2,R3 are supported:
python3 scripts/ja-notation-normalize.py --domain settings,repos --rules R1,R2
```

Dry-run is the default; `--all` is dry-run only. Report and allowance outputs are
optional during planning. Applying Workspace changes requires
`--allow-terms-out`; without it the tool refuses before writing. Use fresh output
paths: existing artifacts, identical report/allowance paths, catalogue/script
paths and git metadata paths are refused, including a worktree's actual private
and shared Git directories when `.git` is a gitdir file. Artifact creation happens
before catalogue writes, so an artifact write failure leaves the catalogue intact.
Keep the applied allowance file until the PR is reviewed. A second apply with reviewed dirty files and `--force` makes
no additional catalogue edits; it must not overwrite the first allowance file
with an empty plan. In a Managed session where `AF_WORK_DIR` is unset, use
`~/.af-work/<working-copy-directory>/` instead and clean up afterwards.

**Per-domain executor runbook:**

1. Start with a clean catalogue on the assigned branch. Run `--all` for sizing,
   then the selected domain's dry-run with fresh report/allowance paths. Read
   **every proposal, CONTEXT and SKIPPED**. Leave skipped cases unchanged; send
   grammatical/product-name decisions to the reviewer. Do not broaden the rules
   or whitelist and do not perform B2 terminology work.
2. Apply the same domains and rules, emitting a fresh applied allowance file.
   Inspect the diff for value-only changes and verify that a second dry-run has
   zero proposals. An untracked or edited catalogue requires review before
   `--force`; it is not a shortcut around the clean starting point.
3. Run the printed guard command. Keep the allowance argument in every checking
   or rewriting invocation:

   ```sh
   python3 scripts/catalog-diff-check.py origin/main --allow-labels \
     --allow-terms-file "$AF_WORK_DIR/settings-applied.tsv"
   python3 scripts/catalog-diff-check.py origin/main --allow-labels \
     --allow-terms-file "$AF_WORK_DIR/settings-applied.tsv" --list-citations
   python3 scripts/catalog-diff-check.py origin/main --allow-labels \
     --allow-terms-file "$AF_WORK_DIR/settings-applied.tsv" --rewrite-guide
   ```

   The required final guard exit is **0**. Before citation sync, exit 1 for
   PINNED is expected when labels still have citations; it is not permission to
   ignore failures. Resolve all other categories before continuing. The guide
   rewrite can return 1 for remaining manual citations. Update headings and
   inbound anchors, bare prose, tests, knowledge and Go citations in the same
   notation PR. Read each `--list-citations` hit; `--exempt-pin` is only for a
   reviewed independent use, and SPLIT requires all participants or a separately
   reviewed `--allow-split` decision. Also manually search sentence prefixes,
   because the guard cannot find every shortened quote.
4. Rerun the guard to exit 0, `python3 scripts/docs-check.py`, and the relevant
   Console tests **from `console/`** with capped workers. Check the new and
   existing script suites if rules change:
   `python3 -m unittest discover -s scripts -p test_ja_notation_normalize.py` and
   `python3 -m unittest discover -s scripts -p test_catalog_diff_check.py`.
5. The PR body records domains/rules, proposed/changed/skipped counts, inspected
   precision (wrong proposals / all proposals), allowance rows, citation updates
   and manual decisions, exact verification commands and exit codes. Keep labels
   and sentence batches separate when required by the revision plan. Run the
   pre-commit hook, commit, push and open the PR against `main`.

The scratch settings acceptance run with R3 spacing cleanup inspected all
30 changed values:
0 wrong proposals (100% precision), 36 R1 insertions, 8 R2 replacements and 1 R3
replacement, with 9 skipped occurrences. An earlier 32-value plan had two unsafe
`{msg}` boundary proposals; restricting placeholder spacing to inspected numeric
names removed them. The R3 replacement also removes spaces that existed only
because Workspace was Latin; retaining those spaces had left incorrectly spaced
Japanese values. The complete catalogue dry-run took about one second over
23 domains. The scratch guard initially returned 1 with 20 PINNED hits and no
structural/invariant failures; after guide rewriting and manual citation sync,
the final guard returned 0. No acceptance edits are committed to the catalogue.
The suite also removes each protected-span recognizer and selected other exclusions
and proves that their negative controls fail; the real guard fixture fails without
the emitted Workspace allowance and passes with it.

The R3 cleanup keeps the full-catalogue plan at 16 changed values (17 Workspace
occurrences). Checking both sides of `ワークスペース`, `すでに`, `ない` and `なく`
for spaces beside Japanese letters went from 16 hits to zero. A further scratch
run of `admin,settings,workitems` changed 64 values with 13 accepted allowance
rows. The initial guard reported only 32 PINNED hits; citation, anchor and coverage
ledger updates brought the final guard and docs check to exit 0. A second dry-run
proposed no changes. The scratch repository was removed after verification.

### Reviewed Japanese term plans (phase B2)

B2 separates sense judgement from application. A model/human judge reads
`scripts/ja-term-candidates.py`, writes a reviewed plan, and uses
`scripts/ja-term-apply.py --check-only` before applying it. Both tools are
local-only, use B1's literal tokenizer without evaluating TypeScript, and are
outside CI. Introducing them changes no catalogue or guide terminology.

| Family | Judge's decision and permitted forms |
|---|---|
| F-login | Agent Fleet's own IdP uses サインイン; external CLIs/services, including GitHub as a service, use ログイン. Both substitution directions are available; review the tenant group label and guide citations. |
| F-deploy | Nouns use 配備; the verb デプロイする stays. Includes デプロイ既定 → 配備の既定 and デプロイ全体 → 配備全体. |
| F-device | Browser/device scope uses このブラウザ. この端末 → このブラウザ and 端末 → ブラウザ cover existing particles such as ほかの端末; 端末 → このブラウザ is also explicit. Keep terminal-emulator 端末. |
| F-slot | 枠 → 利用枠 or 子の上限; 利用枠 → 子の上限 is available for a mistaken child cap. Judge period/free quotas separately; スロット is EC2 only. |
| F-fold | Keep UI collapse 畳む; session ending uses 停止/終了. Explicit forms cover 畳む, 畳まれ, 畳んだ, 畳んで and 畳め. Data roll-up is a separate sense: leave it outside this batch. |
| F-onoff | ON/OFF → オン/オフ in prose; オン/オフ ↔ 有効/無効 follows the control's actual name. Latin matches must be complete words, including beside Japanese. |
| F-buttons | Sixteen explicit noun/する pairs in `BUTTONS` of `scripts/ja_term_common.py`. Use nouns on ordinary buttons; する only on a confirmation dialog's execute button. |
| F-default | デフォルト → 既定. |
| F-variants | Explicit whole-label pairs in `VARIANTS` of the shared module (保存中/保存中…, 送信/送信…, セッション削除/セッションを削除, APIトークン/API トークン, 7日/7 日, the five keys.palette placeholders without … and others). … is for in-progress displays and dialog-opening buttons only; otherwise judge the majority form. |

The registry permits transformations, not senses. It never supplies a reason
for a decision. New pairs require review and positive/negative tests; a plan
cannot introduce arbitrary words, spaces, reordered text or ellipses in prose.
Opposite directions of the same pair within one value are refused: a term swap
can hide both changes from glossary counts. Independent pairs such as
ON → オン and OFF → オフ are still permitted.
Protection rules may still refuse a registered pair, for example removal of
edge whitespace. Such a refusal is a manual case, not grounds to use `--force`.

```sh
python3 scripts/ja-term-candidates.py --stats
python3 scripts/ja-term-candidates.py --family F-login,F-deploy --domain settings --format tsv
python3 scripts/ja-term-candidates.py --family F-device,F-fold --format md --limit 20
python3 scripts/ja-term-apply.py --plan "$AF_WORK_DIR/term-plan.tsv" --check-only
python3 scripts/ja-term-apply.py --plan "$AF_WORK_DIR/term-plan.tsv" --dry-run
python3 scripts/ja-term-apply.py --plan "$AF_WORK_DIR/term-plan.tsv" --apply \
  --allow-terms-out "$AF_WORK_DIR/term-allowances.tsv" --report "$AF_WORK_DIR/term-report.txt"
```

Candidates are one row per matched occurrence, ordered by domain file, key
source order, registry family order and decoded offset. They include the key,
domain, label/sentence kind (15 characters, no 。), complete value, match,
`[start,end)` Unicode code-point offsets, containing sentence, previous/next
keys and values in the file, English value, guide hit count and first two lines,
test/Go/knowledge hit locations, exact key references in UI source, all keys sharing the value, exclusions and sense
criteria. Previous/next keys can cross a card boundary; no card membership is
inferred. Empty English cells mean the key was absent; empty hit lists mean
only that this scanner found nothing. Exact label citations use the existing
guard citation machinery; sentences use its hard-wrap-aware PINNED clauses.
Hits are attributed matches that the judge must read, including coincidental
common clauses. `--stats` counts occurrences, values, labels and excluded
occurrences per family/domain, with measured runtime on stderr. `--limit`
limits report rows, not statistics. Excluded values remain visible to the judge.
UI references are exact quoted-key matches with file/line attribution, not
inferred control roles; assembled/dynamic keys need manual investigation.

F-fold also discovers 畳み, 畳ま, 畳ん and 畳も to expose additional inflections,
but these four stems have no apply pairs. Leave them unchanged or obtain a
separately reviewed pair with tests; a discovery row is not an apply permission.
F-device discovers 端末 and このブラウザ only. Existing bare ブラウザ is outside
this automated discovery scope, and ブラウザ → このブラウザ is not an apply pair.
Search `rg -n 'ブラウザ' console/src/lib/i18n/locales/ja` when reviewing existing
browser wording. Although 端末 → ブラウザ can preserve particles such as
ほかの, it does not authorize converting every browser reference to このブラウザ.

**Judge's checklist:** read the entire value, containing sentence, neighbouring
keys, English ambiguity reference, cited guide lines and
`guide/ref/glossary.ja.md`. Read the component for button
behaviour, control names or unclear scope. Check the characters around every
match: pairs also match inside compounds such as 外枠, 携帯端末, 折り畳む and
ログインID. A mechanical match does not establish the sense: keep terminal
emulator 端末 and verbal デプロイする, and review compounds individually.
Record why this key has that sense and which evidence establishes it. Keep labels and sentences in separate
batches, include every shared-label key with the same new value, and leave
ambiguous cases unchanged. Agent-facing `*prompt*`, speech variants, `err.*`,
`chat.report.*` and `clean.reason*` cannot be changed. Glossary rows require a
separate explicit decision; the apply tool edits only catalogue literals.

F-login sense review has three explicit, repeatable exceptions; the default
protections above remain unchanged. `--allow-split KEY,KEY` on the apply tool
requires every key sharing the old label, including retained external-service
labels, and rejects incomplete or stale approvals. Pass the same groups to the
guard and review each citation manually: an approved split is never rewritten
automatically. `--allow-user-error KEY` permits one reviewed user-visible
`err.*` value in an F-login, F-deploy or F-onoff plan row (`USER_ERROR_FAMILIES`
in the shared module; decision 25's デプロイ → 配備 and decision 23's 無効 → オフ
in error text); an approval for a key that is not in the plan, is not `err.*`,
or whose row is in another family is refused, so approvals cannot go stale or
widen. Prompt/speech keys, `chat.report.*`, `clean.reason*`, error identifiers
and all other families remain protected. Check Go for a twin of the sentence
before applying; the stable error code never changes.
`--allow-quoted-terms KEY` permits registered F-login
substitutions inside that key's `「…」` label references. Pass it to the guard
with the emitted term allowances: the guard normalizes only verified
サインイン/ログイン pairs inside those quotes, while preserving their remaining
contents. Both tools reject stale quote approvals; code, placeholders, Trans
slots, other quote forms and other families stay protected. Record these
exceptions and their per-key sense evidence in the PR.

The UTF-8 plan has no BOM or header and contains exactly five TAB-separated fields:

```text
key<TAB>old_value<TAB>new_value<TAB>family<TAB>reason
surface_color.default<TAB>デフォルト<TAB>既定<TAB>F-default<TAB>Initial setting; checked glossary and English
```

`<TAB>` above means a literal tab. Blank lines and `#` comments are skipped.
Use `\\`, `\t`, `\n`, `\r` to encode backslashes, tabs and line breaks in
fields; candidates use the same reversible encoding. Unknown escapes are
refused. Save the exact current decoded value; do not normalize it when copying.

Before any write, apply verifies every row: one existing Japanese key with the
exact old value (or the exact already-applied new value), only declared family
substitutions, unchanged placeholders/slots/digits/code/quotes/newlines/edge
whitespace, eligible key class, complete shared-label groups and no duplicate
keys. Unsupported syntax, symlinks and edits crossing escaped characters or
concatenated literals are refused. It verifies reconstructed values and the
unchanged source skeleton. Dirty target files require reviewed `--force`;
that flag overrides no validation. A second apply is a no-op even while its
previous edits are dirty. Mixed old/new rows can resume a partially applied
plan; retain the original plan and allowance file.

Applying pending edits requires a fresh allowance output, even if empty.
It emits `KEY<TAB>OLD<TAB>NEW<TAB>N` in the guard's count semantics, and validates
the complete glossary/Latin drift before publishing it. Reports and allowances
are created exclusively before catalogue edits; existing artifacts, tracked
source, catalogue/script paths, plan aliases, symlinks and Git metadata are
refused. Use distinct fresh paths. `--check-only` writes neither artifacts nor
catalogues; dry-run can emit review artifacts. Where `AF_WORK_DIR` is unset,
use `~/.af-work/<working-copy-directory>/` and clean up afterwards.

For a direct term that is not itself a glossary/Latin unit, the guard excludes
occurrences inside a counted unit named in that key's allowances. Thus
`枠 → 利用枠` removes one standalone 枠 and adds one glossary 利用枠; an already
present 利用枠 does not masquerade as a second old 枠. Glossary/Latin counts
and the requested N remain exact. English counting is unchanged.

**Apply and sync pipeline:** keep the emitted allowance in every guard invocation.

```sh
python3 scripts/catalog-diff-check.py origin/main --allow-labels \
  --allow-terms-file "$AF_WORK_DIR/term-allowances.tsv"
python3 scripts/catalog-diff-check.py origin/main --allow-labels \
  --allow-terms-file "$AF_WORK_DIR/term-allowances.tsv" --list-citations
python3 scripts/catalog-diff-check.py origin/main --allow-labels \
  --allow-terms-file "$AF_WORK_DIR/term-allowances.tsv" --rewrite-guide
(cd console && npm test -- --maxWorkers=2)
# From the repository root, after resolving manual citations:
python3 scripts/docs-check.py
```

An initial guard exit 1 for PINNED is expected when citations are stale; all
other categories must be resolved. `--list-citations` is for labels: use
`--list-pinned` and manual prefix searches for sentences. Read every citation,
manually update headings/anchors, tests, console-e2e, both knowledge files and
Go twins, and rerun the guard to exit 0. `--rewrite-guide` protects headings,
code and metadata. `--exempt-pin KEY@PATH[:LINE]` is only for a reviewed
independent use; a zero-hit scan is never proof of no dependencies.

**B1 lessons:** the FULL Console test suite above is mandatory for every wording
batch. Assembled strings, goldens, console-e2e expectations and Go twins can be
invisible to PINNED; targeted wording tests alone missed CI failures. Regenerate
goldens only with the project's update flag in the owning test, after reading
the diff; never replace them blindly. Run the relevant console-e2e/Go checks
when those references change. Never claim pass/fail without the real summary
line and the command's exit status (no status-hiding `| tail` pipelines).
For tool changes, run `python3 -m unittest discover -s scripts -p 'test_*.py'`,
Python compilation, docs-check and the staged pre-commit hook. The B2 suite
includes verification-removal mutants and a real guard negative/positive pair.

**Lessons from the B1/B2 batches** (each is a check to run, not background):

1. **Stray spaces after a Latin→Japanese substitution.** B1 puts a space between
   Latin/digits and Japanese; when ON/OFF or Workspace is replaced by katakana or
   kanji, the spaces that existed only for the Latin neighbour stay behind
   (「音声読み上げを オン にしました」). After EVERY substitution batch, check the
   changed lines for a space between the substituted word and an adjacent Japanese
   character and remove it in the same PR. Keep a space only next to Latin, digits,
   a `{placeholder}`, `code` or the string edge. Evidence: PR #1805 left 36 such
   lines; the guard (it does not count interior spaces), `ja-term-apply` (it
   rejects whitespace edits) and two reviewers all missed them; #1809 fixed them.
   Run the check as a Python regex, not `git grep -E` with Japanese ranges: its
   locale error ("Invalid collation character") is hidden by `2>/dev/null` and
   reads as "0 hits". `python3 scripts/ja-notation-normalize.py --all --lint-spaces`
   automates it: it lists half-width spaces between two Japanese characters that
   `origin/main` (or the ref given as its argument) did not have, and exits 1 on
   any. Spaces already in the catalogue (menu paths such as 接続 > Git, ・ separators)
   are deliberate, so the lint reports only new ones.
2. **A pass/fail claim without the real summary line is not evidence.** B1 batches
   reported `npm test` exit 0 and still failed CI: strings built by code, goldens
   and console-e2e are invisible to the guard's PINNED scan. Run the FULL console
   suite, read the `Test Files` / `Tests` / failed counts, and regenerate goldens
   only with the project's update flag.
3. **Parallel batches conflict on shared values.** Families overlap (measured: 10
   keys in F-login ∩ F-onoff, 9 in F-deploy ∩ F-login, 14 in F-deploy ∩ F-onoff,
   27 in F-default ∩ F-onoff), so whichever batch merges second conflicts.
   Procedure: merge main (merge only; never rebase or force-push). For a
   conflicted catalogue file take main's version and re-apply the plan after
   rebuilding the OLD values with `ja-term-candidates.py`. For a conflicted guide,
   knowledge or test file take main's version of the whole FILE and re-apply only
   the term substitution (`--list-citations` / `--rewrite-guide` plus minimal manual
   edits). Never hand-merge hunks. Merge one PR at a time and let the next one
   rebuild; then re-run the guard, docs-check and the full suite.
4. **Reviewers miss what the guard cannot see.** Hand the reviewer the concrete
   checks: the blind-spot list above, the stray-space check, and a histogram of
   replaced fragments (`git diff -U0 --word-diff=porcelain`) that must show only
   the declared substitution pairs.
5. **Tool limits.** `ja-term-apply` rejects whitespace edits, `err.*` values
   (use `--allow-user-error` per key, with a reason) and some F-variants cases.
   File a follow-up issue rather than working around the tool.

#### B2 tooling acceptance evidence

At the introduction's catalogue snapshot, all-family statistics over 23 domains
took 2.8 seconds. Counts include already-standard forms and excluded values;
they are discovery counts, not proposed edits.

| Family | Occurrences | Values | Labels | Excluded occurrences |
|---|---:|---:|---:|---:|
| F-login | 294 | 238 | 52 | 22 |
| F-deploy | 122 | 111 | 12 | 24 |
| F-device | 34 | 29 | 5 | 3 |
| F-slot | 28 | 26 | 7 | 0 |
| F-fold | 10 | 9 | 3 | 1 |
| F-onoff | 242 | 187 | 38 | 10 |
| F-buttons | 81 | 81 | 81 | 0 |
| F-default | 143 | 140 | 51 | 3 |
| F-variants | 83 | 83 | 83 | 0 |

The device/fold smoke report was read in full (44 occurrence rows). The judge
assessment below accounts for every key; repeated occurrences take the same
decision. It is sample evidence, not a production plan or authorization to
rewrite the tracked catalogue.

| Family / keys | Assessment and evidence |
|---|---|
| F-device: `noti.table_note` (2), `launch.tmpl.err.not_loaded`, `awslogin.close_hint`, `display.per_tenant_note`, `display.pane_layout_note`, `set.prefs_unsynced`, `gcplogin.close_hint` | Change 端末 to ブラウザ (この端末 to このブラウザ): English describes device-local settings or access from other devices; the neighbours describe preferences/login requests. Seven values, eight occurrences. |
| F-device: `assistant.note_appearance`, `noti.os_unsupported`, `ovw.waiting_hint` | Keep: already このブラウザ; local appearance, browser notification support and local observations. |
| F-device: `err.plan_pending`, `err.permission_pending`, `err.interaction_pending` | Excluded; these also mean the terminal fallback for interaction cards. |
| F-device: `admin.idle_hold_watching_row` | Keep in this batch: an activity/idle-stop hold, including keystrokes and Console interaction, not a browser-local setting. The added UI reference lets a judge inspect its hold-kind rendering. |
| F-device: `admin.term_log_hint`, `onb.rtt_title`, `noti.kind_terminal_notification`, `srow.keep_awake_hint`, `agents.skip_permissions_off_note` | Keep: recorded terminal output, terminal echo path, terminal-origin notifications, closed-terminal work and terminal permission replies respectively. |
| F-device: `keys.kt.termPrioTitle`, `keys.kt.termPrioLabel` (2), `keys.kt.termPrioNote` (2), `keys.kt.shellPassLabel`, `keys.kt.shellPassNote` (3) | Keep all nine occurrences: terminal focus and key forwarding. Neighbours/English explicitly name shell, tmux and terminal input. |
| F-device: `ssm.term_color`, `ssm.term_preview_title`, `ssm.term_label`, `git.identity_help`, `view.lfs_tip` | Keep: terminal colour/preview, terminal commits and terminal execution of git lfs pull. |
| F-fold: `fgraph.collapse`, `ovw.collapse`, `wsbar.usage.fold_hint`, `wsbar.usage.place_fold`, `wsbar.usage.place_fold_title`, `agents.expand_thinking_note` | Keep all six UI-collapse occurrences. English says collapse/popover; next keys expose expand, placement and display controls. |
| F-fold: `agents.skip_permissions_off_note` (2) | Sample judge decision: 畳まれ → 停止され in both occurrences. The interaction timeout ends the running session; it preserves the pending conversation. The permission-card UI reference confirms prose, not an agent prompt. |
| F-fold: `plan.review_prompt_reply` | Excluded agent prompt, even though its sense is session ending. |
| F-fold: `usage.truncated_hint` | Keep outside this batch: English says roll-up/pruning of retained data, not UI collapse or session ending. The usage-chart UI reference confirms the separate sense. |

Full values, neighbours, English and attributed citations were enough for the
device/fold decisions; UI key references were added for ambiguous roles and for
later button judges. They are starting points for source inspection, not proof
of a button's behaviour. Common sentence hits still need review, and shortened
citations remain a manual search.

A SAMPLE device plan was applied only to a scratch archive: 7 values in 4 files,
8 substitutions and 4 emitted allowances. Reapplying reported 7 already applied,
0 pending. The real guard checked 2,412 values and accepted 4 of 4 allowances:
initially only `pinned=1` failed, at the notification settings prose. The
label-citation mode correctly reported 4 compared files, 0 changed labels.
Manual inspection updated two guide phrases in the scratch copy; the second
shortened phrase was invisible to PINNED. The final guard and guide rewrite
returned 0 with every failure category zero. No scratch wording or golden
updates are part of this tooling PR; the complete Console test run belongs to
the later real wording batch.
