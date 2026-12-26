---
audience: "someone integrating a new CLI coding agent"
source_of_truth: "the existing `internal/agents/<kind>` packages — copy the closest one"
---

# 20. Adding an agent kind

English | [日本語](20-add-an-agent.ja.md)

**Which surfaces a kind fills follows from which drivers it has**, and within that they
are the same every time. So are the mistakes. This chapter is both lists.

Before writing code, read [04 §4.3](04-agent.md) for the shape and
[ref/agents.md](../../guide/ref/agents.md) for what the existing kinds actually support.
Use [§20.9](#209-from-candidate-to-release) to plan the probes and split the implementation.

## 20.1 Decide three things first

**1. Which drivers?** A **Terminal (CLI)** route runs the CLI's own screen in a tmux
pane: the kind's `BuildLaunch` returns the pane program. A **Managed** route has no
pane: a `Driver` (`internal/agents/driver.go`) runs turns through a structured API.
There are three shapes, and each exists today — which kind has which is
[ref/agents](../../guide/ref/agents.md):

- **Terminal only** — no `Driver`.
- **Both** — more work, since every surface below is filled for each route.
- **Managed only** — `Caps().ManagedOnly` is set. `BuildLaunch` always returns
  `ErrNoTerminalRoute`, `POST /sessions/{name}/driver` refuses a `tui` target, and
  create defaults an unspecified driver to `managed`. This fits a kind with no pane
  program at all, such as one that runs inside the agent.

A Managed route also picks a **process model** (`Capabilities.ProcessModel`): a daemon
shared per workspace, a child process per session, or code inside the agent itself. The
kinds that use each, and the protocols they speak, are the table in
[04 §4.3](04-agent.md).

**2. How is the conversation id held?** This is the decision that causes silent
breakage later, so make it deliberately. **Prefer capturing it** (the CLI mints it and
every event re-records it). If you impose it, **ship the recovery path in the same
change**. The rule for that path, and which kind does what, are
[04 §4.2](04-agent.md) ("Conversation ids: captured and imposed").

**3. What proves it works?** Not the CLI's own status output, and not a banner. **A real
prompt producing a real answer.** This has been wrong enough times to be a rule
([08 §8.5](08-integrations.md)).

## 20.2 The surfaces to fill

Fill the rows for the drivers your kind has. The paths are under `workspace/agent/`
unless they name another tree.

| Surface | Where | Notes |
|---|---|---|
| The kind constant and its registration | `Kind*` and the kind table (`kindTable`: order and product label) in `internal/session/session.go`; the agent's constructor in `constructors` in `internal/agentreg/agentreg.go` (the registry key is its `Kind()`); for Managed, `managedDrivers` in `internal/sessionx/session_turn.go` | **A kind missing from the registry silently becomes claude**: `NormalizeKind` and `AgentOf` fall back to it |
| Capabilities | `Caps()` in your package; `Capabilities()` on your `Driver` | **Do not set a capability the member sees until you have driven it end to end.** `Capabilities()` declares what the driver implements (§20.4). `Caps()` is also what `GET /agents/kinds` serves (§20.7); a `Tri` field left unset reads `unverified`, never `no` |
| Terminal launch | your package's `BuildLaunch`, returning `agents.LaunchPlan` | Environment goes in `LaunchPlan.Env`, **never prefixed onto the command** (§20.3). A managed-only kind returns `ErrNoTerminalRoute` |
| Managed runtime | your `Driver`: `Resume` returns a `ThreadHandle` | Its shape follows the process model ([04 §4.3](04-agent.md)) |
| Which driver a caller picks | Nothing to add by hand. The agent defaults an unspecified driver to `tui`, so **a kind with both drivers that should start Managed sets `Caps().ManagedDefault`**. The in-container `create_session` reads the registry, the CP's `create_session` and `agentkinds.InjectDriver` read the catalog snapshot (`agentkinds.ManagedDefaultKinds`), and the Console reads `GET /api/agents/kinds` (`managedDriver` / `terminalDriver` in `console/src/agents/registry.ts` are getters over it, with `FALLBACK_KIND_FACTS` in `console/src/agents/kindCatalog.ts` answering until it loads) | A managed-only kind is defaulted by the agent and the Console derives `terminalDriver: false` from `managedOnly` |
| Live state | hooks, a plugin, a poll of the CLI's store, or runtime events; a kind's own verdict beyond the status store is `agents.LiveStater` in `capabilities.go`; a kind whose usage limit can be seen (so the rate-limit sweep may book an auto-resume) implements `agents.UsageLimiter` | Normalise into the status store: working / idle / question, plus `plan` and `permission` ([04 §4.4](04-agent.md)). **A kind with no Stop hook sets `PolledTurnEnd`**, or its completion report never arrives |
| Transcript | a reader behind `Agent.Transcript` | **Where the CLI keeps a readable, stable native store, read it; never copy the conversation into a store of ours.** The parsers stay separate. A kind with no such store owns one, as the two exceptions in [04 §4.3](04-agent.md) do |
| Sign-in | the agent's `/connections/<kind>/…` handlers, **and** each route relayed by name in the CP: a row in `control-plane/relays_connections.go`, or `restLogin` in `routes.go` for a login flow | No kind needs a CP callback ([08 §8.6](08-integrations.md)); a kind with nothing to sign in to has no flow |
| Credential location and the filesystem denylist | your package, plus `fsDeny` (`fs.go`) | Anything the CLI writes credentials or state into must be **hidden from the file browser** |
| MCP | `internal/mcpreg`: one row in `writerTable` when the CLI reads a config file (`MaterializedKinds()` is derived from it); `ServedKinds` when servers reach it another way (on the wire, or in-process); `Caps().MCPClient`. `knownKinds` is derived from `ServedKinds`, and the CP's `mcpKnownKinds` from the kind catalog snapshot (§20.7) | Each CLI has its own config shape and placeholder dialect. A config-file kind whose CLI can run in CI goes into `mcp-config-contract.yml` too |
| Agent instructions | `agents.Instructions` on the Agent (an `instructions_ops.go` in your package: shape, apply functions) and the kind in `instrSupportedKinds` (display order), or `agents.InstructionsUnsupported` on the Agent (a one-line method returning the reason code; `cursor/instructions.go`) | The Console's list of targets is built from `instrSupportedKinds` and the registry's `InstructionsUnsupported` answers; `agent_instructions.go` has no per-kind switch left. If the CLI has no per-user place, **list it with the reason** rather than silently dropping it. A kind that writes its own system prompt reads the layers there instead (lcpp does, each turn, through `harness.SystemPrompt`): `prompt` delivery, no path, no apply functions |
| Console descriptor | a row in `console/src/agents/kindTable.ts` (order, catalog facts, colour), and one descriptor in `console/src/agents/registry.ts` | The descriptor's `caps` decide the affordances; the driver facts (`managedDriver`, `terminalDriver`) are read from the catalog, with `FALLBACK_KIND_FACTS`, derived from the kind table, answering until it loads. Some screens still switch on the kind name, so grep them (below) |
| Version pin | an ARG in `workspace/Dockerfile`, the `versions.json` it writes, and one line in the CLI manifest, `workspace/agent/internal/climanifest/cli-manifest.psv` | [10 §10.2.1](10-development.md). A kind that runs no vendor CLI has nothing to pin |
| A contract workflow | its own file under `.github/workflows/`, for a kind whose CLI or host the workspace image pins | **One file per agent**, registered with the release watcher. For a CLI the action installs it is a thin caller of `cli-contract.yml` (the reusable workflow: install, `tested` / red-contract bookkeeping, the caps probe's reporting); copy the closest caller and change its triggers, credential guard and test scripts. lcpp pins nothing in the image and has a manual check instead (§20.5) |

The table is not a complete list of where kind names appear. The Agent's measured-per-kind
answers (usage accuracy, move target, one-shot) are each declared by the kind and read back by exact
registry key, so a newly registered kind is classified by a test that fails until it says so (§20.7).
The move-target answer is the kind's own `agents.MoveTarget` declaration (§20.7).
Grep `workspace/agent`, `control-plane` and `console/src` for an existing kind with the
same drivers as yours, and decide each hit.

## 20.3 The traps that have actually bitten

Every one of these cost real debugging time. The first three are the launch contracts in
[04 §4.3](04-agent.md), which holds their evidence.

- ⚠️ **Environment reaches the process through `tmux new-session -e`**: put it in
  `LaunchPlan.Env` and `startSessionTmux` passes it. **Never prefix secrets onto the
  command** — a prefix lands in `/proc/*/cmdline` and in tmux's `pane_start_command`,
  readable by anything in the workspace.
- ⚠️ **Reap your children.** The agent is not PID 1. `Start()` without a matching wait
  leaks a PID **forever**, and the path that leaks is always the failure path — "kill it
  on a start timeout and return". Two runtimes shipped that bug.
- ⚠️ **Nested hook schemas parse when written flat, and then never fire.** No error, no
  log — resume silently starts a new conversation instead.
- ⚠️ **tmux target matching is a prefix match.** Use `session.ExactTarget` (`=<name>`)
  for session targets, or you will eventually kill the wrong session. `capture-pane`
  does not accept that form and needs a pane target (`internal/tmuxx`).
- ⚠️ **A model that only exists in a picker is not a model id.** If the picker, or another
  caller such as MCP `create_session`, can send a label or abbreviation your launch path
  cannot accept, add the kind to the resolution in `HandleCreateSession`
  (`resolveLiveModel`), which **refuses before the clone or worktree happens** — an invalid model that only fails
  after launch leaves debris behind. The refusal needs a readable catalogue: when it
  cannot be read, the value passes through and the start proceeds. Which kinds are
  resolved, and the rest of the rule, are [04 §4.2](04-agent.md) ("Other session
  operations").
- ⚠️ **Free plans are a different product.** copilot's Free plan offers only Auto, and
  Auto rejects `--effort` (`internal/agents/copilot/program.go`); cursor's Free plan
  cannot launch a named model (`internal/agents/cursor/models.go`). A flag passed
  unconditionally fails to start **for exactly the users least able to diagnose it**.
- ⚠️ **A trust or onboarding prompt is not authentication.** A CLI can be signed in and
  still show a wizard, which looks identical to being signed out
  ([08 §8.5](08-integrations.md)).
- ⚠️ **Answer modals by key sequence, never by typing the label**, and verify **through
  the delivery layer** — a sequence that is right in a probe can still not reach the
  agent ([92](92-driving-a-tui.md)).

## 20.4 Do not set a capability you have not driven

`Caps()` and the Console descriptor's `caps` are not documentation: the Console shows or
hides controls by them, and the server refuses by them. For example, create answers
`permission_choice_unsupported` for a kind without `PermissionChoice`. The rule this
repository learned: **a capability the member sees is set only when the path has been
driven end to end on the real runtime** — the vendor CLI or host, or for an in-process
kind the real engine. The specific case: allowing the permission prompt to be skipped
requires that **a pending approval can actually be answered from the Console**. Removing
the flag is easy for any kind — but a session stopped at a dialog **the user cannot see
or answer** is, from their side, indistinguishable from a hang.

A `Driver`'s `Capabilities()` is a different claim: it declares what the driver
implements. Its one reader outside tests is `GET /sessions/{name}/settings`, which passes
on `DynamicModel`, `DynamicEffort` and `DynamicMode` (`internal/sessionx/session_turn.go`).
muse shows the difference: its driver sets `Permissions`, because the approval path is
built and tested, while its `Caps()` leaves `PermissionChoice` false, because a muse
session in a workspace was measured to raise no approval at all (`muse/driver.go`,
`muse/muse.go`). A field that does reach the Console is held to the member's bar.

The same applies to the other direction: **when a capability is genuinely absent, do not
render the control at all.** A button that does nothing is worse than no button.

Two checks hold [ref/agents.md](../../guide/ref/agents.md) to the code, each over a named
set of rows:

- `scripts/docs-check.py` (its `ref` check, run on every PR by `docs.yml`) requires a
  column for every `Kind*` constant, and the rows in `CAPS_ROWS` to match `Caps()`
  exactly. Every `Caps` field is either in `CAPS_ROWS` or excused in `CAPS_UNMAPPED`.
- `console/src/agents/guideTable.test.ts` matches the rows in `ROW_TO_CAP` against the
  descriptors' `caps`, and names the rows it leaves out in `UNMAPPED_ROWS`, each with a
  reason.

Neither reads a `Driver`'s `Capabilities()`, and neither checks an unmapped row. Those
cells are yours to get right.

## 20.5 Verification, and why the workflow is per agent

Local tests are not enough: CI builds the pinned version while a self-updating workspace
runs the latest, and the headless smoke test draws no TUI. Why, and why that makes one
workflow file per agent a rule, is [10 §10.4](10-development.md) ("Detecting upstream CLI
breakage").

So a kind whose CLI or host the workspace image pins needs a **contract workflow of its
own**. What it can check depends on the kind. Most drive the real CLI with a test
credential. `muse-contract.yml` needs none: it checks the host's protocol schema and the
shape of its version line, and never runs a turn; it installs its own artifact and does not call the reusable workflow.

lcpp is the exception. It runs no vendor CLI, and the llama.cpp server it talks to comes
with the engine — the deployment's, or the member's own server
([08 §8.6](08-integrations.md)) — not with the workspace image, so no workflow and no
release watcher covers it. Its contract with that server's API is an opt-in live test run
by hand against a real engine (`internal/harness/live_contract_test.go`, build tag
`contract_manual`).

Register it with the release watcher (every 2 hours), `cli-release-watch.yml`, so that a published
version change dispatches it. `cli-drift.yml` only reports pins that fall behind; it
dispatches nothing. The kind is **one line in the CLI manifest**
(`workspace/agent/internal/climanifest/cli-manifest.psv`; its header explains the columns): the
Dockerfile ARG, where `latest` is read, the contract workflow, how `setup-agent-cli` installs it,
whether the watcher dispatches it and with which secrets. The drift check, pin bump, release
watcher, update issues, contract report and the action all read that line, so none of them has a
list to extend. What the manifest cannot hold is checked by
`deploy/local/cli-drift-check.sh --tables` (CI runs it, and `cli-manifest-stub-test.sh` seeds each
kind of drift): the ARG and the `versions.json` key in the Dockerfile, a `tools.tsv` row, a
`toolSpecs` row in `env_tool_versions.go`, the secret bindings in `cli-release-watch.yml` and
`CRED_<KIND>` in `cli-drift.yml`, and, for a non-npm source, a reader in the drift check, a branch
in the action and a `resolve_<kind>` in the pin bump. The check names each one that is missing.
Beyond that one line, a contract needs:

- in the contract itself, a success step that runs
  `deploy/local/cli-release-state.sh set tested <kind> <version>`. **Without it, the
  watcher sees the release as new on every run and dispatches it every 2 hours.** A contract that dispatches unattended should also report its failure (`cli-contract-report.sh failure <kind> <version>`, see the other contracts), which is what stops that loop for a red version.
  Record the version in the same shape as the watcher's latest for that kind: muse's
  carries its build id (`1.4.0-R4302.1`), so cutting it to `1.4.0` leaves the edge open.

For the pin to be bumped automatically once that contract passes
([10 §10.2.2](10-development.md#1022-automated-agent-cli-bumps-cli-pin-bumpyml)), the manifest
line is enough for an npm CLI; any other source needs a `resolve_<kind>` in
`deploy/local/cli-pin-bump.sh` that fetches and checks its checksums. Add its contract's `name:`
to the `workflow_run` list of `cli-pin-bump.yml`.

The update issue a person is asked to act on (10 §10.2.2), the contract report's `prune` and
`RED_KINDS` and the streak loop of `cli-drift.yml` all follow from the manifest line as well: the
contract file, its `latest` input (the `input` column) and the secrets (`secrets`, with the
`dispatch` column choosing `auto` or `manual`) are what they read.

Dispatch unattended only when the credential can be supplied unattended. **A credential
that rotates through an interactive refresh is dispatched by hand**, and so is a release
that arrives while its credential is not configured: add the kind to the `dispatch` or
`credential` state of `deploy/local/cli-update-issues.sh`, so its update issue asks a
person to run it ([10 §10.2.2](10-development.md#1022-automated-agent-cli-bumps-cli-pin-bumpyml)).
Noticing a release never advances "tested": conflating "we noticed a new version" with
"we tested it" is how a regression ships.

## 20.6 Finishing

A kind is not done when it runs. It is done when:

1. `Caps()` matches what you drove on the real runtime, and a `Driver`'s
   `Capabilities()` matches what the driver implements (§20.4);
2. [ref/agents.md](../../guide/ref/agents.md) has its column filled, and the two checks
   in §20.4 pass;
3. a page under `guide/user/agents/`, shaped like [Connect Claude](../../guide/user/agents/claude.md),
   tells a user how to connect it, using the Console's own words
   (`console/src/lib/i18n/locales/`), and [Choose an agent](../../guide/user/agents/choose.md) lists it;
4. if the workspace image pins its CLI or host, its contract workflow exists, is
   registered with the release watcher, and has passed against a real release; otherwise
   a check against what it does depend on has passed, run by hand if no workflow can run
   it (§20.5);
5. if anything was settled that could plausibly be reopened — why this driver, why this
   id strategy — [decisions/](../decisions/) has the record.

## 20.7 Checklist

One line per touch point, so a reviewer can tick them off. It shrinks as kind lists move
onto the catalog ([#1077](https://github.com/k-k1/agent-fleet/issues/1077)); §20.2 has
the detail behind each line.

**The kind catalog.** The agent serves `GET /agents/kinds` (`workspace/agent/agent_kinds.go`):
one entry per registry key with its `Caps()`, the effective default driver, and
whether it takes MCP servers and instructions. Capability answers are tri-state —
`yes` / `no` / `unverified` — and a consumer treats `unverified` as unknown, not
unsupported. The CP embeds a snapshot of it, `control-plane/internal/agentkinds/catalog.json`,
because it validates tenant definitions with no workspace to ask. Never edit it by hand:

```
cd workspace/agent && go test -run TestKindCatalogSnapshot -update-kind-catalog .
```

The route catalog has its own snapshot, `control-plane/internal/agentroutes/catalog.json`
(ADR 0128): the route ids with each one's credential class and destination (ADR 0138 D1c) plus,
per registry key, the routes the agent's `RouteAdapter` declares (none for a kind without one)
and its **fixed routes** (`agents.FixedRouter`): the routes its own rules resolve to with no
selection, such as a CLI-locked login. Every kind that runs a model declares at least one route
(`TestEveryCredentialPathHasARoute`), so a new kind implements `FixedRoutes()` and, when its login
is not one of the catalogued routes, adds a route id to `internal/routes` with its class and
destination. It also implements `agents.CredentialResolver`
(`TestEveryKindWithFixedRoutesResolves`): `ResolveLaunch` says which fixed route a session runs
on and binds the credential through `internal/credbind` (a keyed digest, never a secret or a plain hash),
which the create records as the session's `launchRoute` (ADR 0138 D11); `UsableRoutes` is what the
live kind catalog reports. A new kind adds a row to the snapshot, so regenerate it the same way:

```
cd workspace/agent && go test -run TestRouteCatalogSnapshot -update-route-catalog .
```

**Rolling out a new kind: Agent first.** `TestKindCatalogSnapshot` fails in CI when the
snapshot was not regenerated, but it cannot see a rollout in which the Control Plane is
older than the Workspace image. The CP refuses a create whose kind is not in its snapshot
(`bad_kind`, `agentkinds.CheckCreateKind`), so a CP that is still on the old snapshot
refuses the new kind until it is updated, even though the new Agent would accept it.
Deploy the Agent image first, or both together, and expect the refusal in between.

**Required — every kind:**

- [ ] `Kind*` constant and a `kindTable` row (registration order, product label, `""` for none) in
      `internal/session/session.go`, and the agent's constructor in `internal/agentreg`'s
      `constructors`; the registry key is the agent's `Kind()` (`TestRegisteredKindsSpellTheirOwnKind`),
      and a table row with no constructor, or the reverse, fails `TestConstructorsAndKindTableAgree`
      and `TestRegistryMatchesTheKindsList`. `internal/kinds` reads the table (nothing to edit
      there); the shipped order and labels are pinned by `TestKindTableMatchesShippedList` and `TestLabels`
- [ ] `Caps()` with every field decided, `MCPClient` included (`TestMCPClientKindsMatchRegistry`
      fails on `unverified`) and `ManagedDefault` for a kind that should start Managed (the
      CP and in-container callers follow it; `TestManagedDefaultKindFollowsTheRegistry` pins
      the set)
- [ ] the catalog snapshot regenerated (`TestKindCatalogSnapshot`), and
      `testdata/wire.golden` if the catalog's shape changed; then the MCP tool goldens on both
      sides, whose tool descriptions enumerate the kinds, the agent's through the snapshot:
      `go test ./internal/mcpx -run 'TestToolListGolden|TestToolCallGolden' -update-tool-golden` in
      `workspace/agent`, and the same with `./internal/mcpsrv` in `control-plane` (the package
      before the flag, or `go test` builds the module root and rejects the flag). Run the agent's
      tests with `-count=1` here: they read the CP's `catalog.json`, which the test cache does not
      see change, and a cached `mcpx` passes with its golden out of date
- [ ] the column in [ref/agents.md](../../guide/ref/agents.md) and in `ref/agents.ja.md` —
      `scripts/docs-check.py` holds the `CAPS_ROWS` rows, MCP included, to `Caps()`, and the
      Japanese table's marks to the English one's
- [ ] instructions: `agents.Instructions` plus `instrSupportedKinds`, or `agents.InstructionsUnsupported`
      with a reason, or `noInstructionTargets` for a kind that runs no CLI
      (`TestInstructionsClassifyEveryRegisteredKind`; add the row to `legacyInstr` in
      `agent_instructions_kinds_test.go` only to pin a new shape)
- [ ] MCP: a `writerTable` row (`internal/mcpreg/materialize.go`; `MaterializedKinds()` follows) or `ServedKinds`, matching `Caps().MCPClient`
      (`TestMCPWriterMatchesMCPClientForEveryRegisteredKind`);
      the CP follows through the snapshot
- [ ] model menu: `ListModels` (`agents.ModelLister`) in `internal/agents/<kind>/capabilities.go`,
      which `GET /agents/{kind}/models` serves (`TestEveryAgentKindListsModels`)
- [ ] the Console's fallback, used until `GET /api/agents/kinds` answers:
      the `managedOnly` / `managedDefault` / `mcpClient` fields of your row in
      `console/src/agents/kindTable.ts` (`FALLBACK_KIND_FACTS`, `SESSION_KINDS` and `MCP_KINDS` are
      derived from it). `kindCatalog.test.ts` holds the row equal to the catalog snapshot
- [ ] the measured-per-kind lists, each held by a test that names the kind it is missing:
      usage accuracy (`agents.UsageMeasurer` on the Agent: exact, partial or none, every kind says it;
      `TestEveryKindDeclaresItsUsageAccuracy`),
      move target (`agents.MoveTarget` on the Agent, measured or unmeasured, in a `move_target.go`
      of your package; a kind that cannot be one goes in `moveRefusals` in
      `session_move_kinds_test.go`, which fails for a kind that is neither), and a chat provider or `agents.NoHeadlessChat` on the Agent
      (`TestEveryRegisteredKindHasAChatProviderOrIsExcluded`; with a provider, a `runOneShot` method on its `chatBackends` entry is the whole one-shot declaration (`oneShotKinds()` is derived from it) and `providerResumeHandles` follows its own test). `providerResumeKinds` is derived from `providerResumeHandles`, which also holds each
      kind's message cursor field (`TestEveryMessageCursorFieldIsListed`).
      `TestShippedMoveClassificationHolds` pins the shipped classification as literals; a new kind
      needs no row there
      The old-vs-new pins (`TestInstrUnsupportedMatchesOldList`, `TestMoveTargetDeclarationsMatchOldLists`)
      compare only the frozen kinds that existed when they were taken; a new kind is held by its
      declaration instead, so neither needs an edit
- [ ] a row in `wantRuntime` (`internal/sessionx/managed_runtime_test.go`) for every kind, `nil`
      for one with no Managed runtime (`TestManagedRuntimeDispatchPinned`)
- [ ] skills: `agents.SkillsLayouter` in `capabilities.go` for every agent kind,
      `SkillsForeignOnly` when no native mechanism is confirmed
      (`TestSkillsLayoutCoversEveryAgentKind`)

**Kind-specific — only when the kind has the feature:**

- [ ] Terminal: `BuildLaunch`, and the paste decision: `agents.PromptPaste` when the composer
      eats an Enter that follows literal keys, otherwise the kind goes in `literalKinds` in
      `prompt_paste_test.go` (measure it; `TestPromptPasteClassifiesEveryRegisteredKind` fails
      for a kind in neither list); `agents.PaneModeReader` and `agents.ModalProbe` in
      `capabilities.go` (`TestPaneModeReaderCoversEveryTerminalKind`,
      `TestPromptBlockerCoversEveryTerminalKind`)
- [ ] Managed: a `Driver`, `managedDrivers`, and `agents.ManagedRuntime` on the Agent
      (`TestManagedRuntimeFollowsCaps` fails without it; its `wantRuntime` row names the package's
      functions), and `agents.ManagedLifecycler` in `capabilities.go`: the Agent reconciles the kind at boot
      and aborts and shuts it down on a stop, in `internal/kinds` order (add the kind's row to
      `handWiredLifecycle` in `lifecycle_caps_test.go`)
- [ ] sign-in handlers and their CP relays; credentials hidden by `fsDeny`
- [ ] a `GET /connections` entry: `ConnectionStatus` (`agents.ConnectionStatuser`) in
      `capabilities.go`, and the kind in `TestHandleConnectionsGetKeySet`'s key list
- [ ] a pinned CLI: the version pin, a contract workflow and the release-watcher
      registration (§20.5)

**Display-only — the Console:**

- [ ] a row in `console/src/agents/kindTable.ts` (its position is the display order; `SessionKind`
      stays a literal union) and a descriptor in `console/src/agents/registry.ts` (`caps`; the
      `Record<SessionKind, …>` type fails to compile until it exists). A kind with no descriptor still renders, with a
      generic icon, but is not launchable from the Console
- [ ] colour, icon and wording; the i18n strings in both languages. The colour is the
      row's `hue.dark` / `hue.light`: the build expands them into the `--kind-<slug>` tokens and the
      `.kind-<slug>` map of `console/src/styles/tokens.css` (`kindCssMap.test.ts`), so that file
      is not edited
- [ ] `available()`: a kind that needs no connection changes the expected lists in
      `availability.test.ts` (`NEEDS_SIGN_IN`), and one with `caps.launchableFromRepo` changes the
      `launchable` declarations in `derivedKindLists.test.ts`; both only pin the kinds that exist
      today, so a new kind need not add a line
- [ ] the descriptor's list facts: `caps.liveModels` / `caps.concreteModel` (model picker),
      `caps.skillsCatalog` (Settings > Skills), `caps.memberDefault` (equal to the CP's
      `memberDefaultAgents`; `derivedKindLists.test.ts`), and `assistantRank` with
      `caps.headlessChat` (the default assistant backend priority)

## 20.8 Measuring what a new kind touches

ADR 0124's figure for a new kind is measured by adding one, not by grepping an existing kind's
name ([0124](../decisions/0124-second-refactor.md), addendum of 2026-10-29).
`scripts/stub-kind-count.sh` applies the stub kind `zz` (`scripts/stub-kind/zz.patch`: a
Terminal-only kind that registers and launches `bash -l`, with no MCP, instruction target, sign-in
or pinned CLI) to a throwaway clone, inserts its column into `ref/agents`, regenerates the catalog
snapshot and both modules' MCP tool goldens, and lists the files changed outside
`internal/agents/zz` by category. The figure is the non-test, non-Markdown total.

```
scripts/stub-kind-count.sh            # count at HEAD
scripts/stub-kind-count.sh --verify   # also run both Go modules, the Console and docs-check
```

Provisional count at 2026-11-01 (after `instrUnsupported` moved onto
`agents.InstructionsUnsupported`, #2933): 16 non-test, non-Markdown files, 21 including tests
and Markdown (was 17 / 22). It comes from a run without `--verify`, so it is not yet the figure.

Provisional count at 2026-11-01 (after `moveTargetKinds` / `moveUnmeasuredTargets` moved onto
`agents.MoveTarget`, #2933): 15 non-test, non-Markdown files, 20 including tests and Markdown
(was 16 / 21). Again without `--verify`.

Provisional count at 2026-11-01 (after `usageMeasuredByKind` / `noChatProvider` moved onto
`agents.UsageMeasurer` / `agents.NoHeadlessChat`, #2933): 15 non-test, non-Markdown files (unchanged),
19 including tests and Markdown (was 20); no Go test file is edited any more. Again without `--verify`.

Provisional count at 2026-11-02 (after `internal/kinds`' list moved into `internal/session`'s kind
table and `agentreg` was keyed by each agent's `Kind()`, #2933): 14 non-test, non-Markdown files
(was 15), 18 including tests and Markdown (was 19): the stub now edits `session.go` and
`agentreg.go` for the Go lists. Again without `--verify`.

Provisional count at 2026-11-02 (after `availability.test.ts` and `derivedKindLists.test.ts` stopped
listing every kind, and `SessionKind` was derived from `SESSION_KINDS`, #2933): 14 non-test,
non-Markdown files (unchanged), 16 including tests and Markdown (was 18): the stub no longer edits a
Console test. Again without `--verify`.

Provisional count at 2026-11-02 (after `SessionKind`, `SESSION_KINDS`, `FALLBACK_KIND_FACTS` and the
kind colour tokens were derived from `console/src/agents/kindTable.ts`, #2933): 12 non-test,
non-Markdown files (was 14), 14 including tests and Markdown (was 16): the stub edits one Console
table row instead of `session.ts`, `kindCatalog.ts` and `tokens.css`. Again without `--verify`.

Only a `--verify` run that passes gives the figure. When the patch stops applying, or a new
guard fails under `--verify`, refresh the patch: run with `--keep`, fix the kept clone until
`--verify`'s steps pass there, then write the clone's diff back without the generated files and
the `ref/agents` tables, which the script makes itself:

```
git -C <kept clone> add -A
git -C <kept clone> diff --cached -- . ':!control-plane/internal/agentkinds/catalog.json' \
  ':!control-plane/internal/mcpsrv/testdata' ':!workspace/agent/internal/mcpx/testdata' \
  ':!guide/ref/agents.md' ':!guide/ref/agents.ja.md' > scripts/stub-kind/zz.patch
```

## 20.9 From candidate to release

1. **Probe the intended artifact before settling the design.** Install an exact candidate
   version and run it by absolute path with an isolated home, configuration and working
   directory. Pass only the environment and credentials the probe requires. Record the
   distribution channel, effective version, platform and launch command. For each
   proposed execution method, drive a new turn, resume it in a fresh
   process, interrupt it during a tool call, and check the native history and usage. Exercise
   approvals, MCP and project configuration where the proposed support depends on them.
   Grok's candidate-pin probe confirmed ACP's permanent-first approval order and
   showed that a single run could emit both a turn-end and a teardown hook.
   Record each observed behavior, documented assumption and
   outstanding check in the journal, then use that evidence to settle the design.
   [Grok investigation PR](https://github.com/k-k1/agent-fleet/pull/6570) · [Grok design](../decisions/0153-grok-agent-kind.md)
2. **Keep the verification layers runnable independently.** Use deterministic tests for
   event ordering, parsing, cancellation and concurrent state changes. Drive the real
   pinned CLI against a loopback fixture where the provider allows it. Use a dedicated
   account to check sign-in, a real answer and fresh-process resume on each supported
   execution method. For a model route, verify the selected credential and ledger entry,
   and remove the intended credential to check that the turn fails visibly. Run the
   sign-in check with the same process I/O as the shipping path, including on the CI runner
   if it runs there. Grok's hosted CI exposed a PTY timeout and an account ID with a
   different JSON type. Independent results made it clear which checks still passed.
   [Model route acceptance](../decisions/0128-harness-route-maker.md) · [Grok hosted CI findings](https://github.com/k-k1/agent-fleet/pull/6730)
3. **Land shared changes and runtime contracts before exposing the kind.** When a shared
   driver changes, exercise existing callers in the same change. Build the runtime and
   the native readers first, then connect the Control Plane and Console, regenerate the
   catalog and goldens, and cross-check the flags with the guide. Before activation, walk
   the member's path from a fresh supported Workspace through install, sign-in, model
   selection, first turn, stop and resume. Include the lean install path when the CLI is
   optional. Test installation or first start on the platforms and image layouts the
   support claim covers. Grok's lean CLI installer was available before activation, but its
   Settings action arrived afterward.
   [Shared ACP change](https://github.com/k-k1/agent-fleet/pull/6645) · [Grok activation](https://github.com/k-k1/agent-fleet/pull/6683) · [Grok Settings install](https://github.com/k-k1/agent-fleet/pull/6708)
4. **Make the next version bump repeat the same checks.** Wire the artifact, the contract
   workflow and the release watcher through §20.5. Choose automatic or manual dispatch
   based on how the test credential is supplied. Keep deterministic and live results
   separately visible, and record the tested version for the pin-bump workflow once its
   required checks pass.
   For a CLI that persists in a lean Workspace, establish what happens to the installed copy
   when the image pin changes. Initial install and upgrading an existing copy are distinct
   paths. Record any deferred check where the reviewer can see it.
   [Grok contract workflow](../../.github/workflows/grok-contract.yml) · [Installed-copy update follow-up](https://github.com/k-k1/agent-fleet/issues/6712)

For pi, apply this sequence to the Managed JSONL RPC contract. P0 measures the candidate
pin before P1 exposes the kind. Examples include `agent_settled` and abort ordering,
`auth.json` refresh, credential isolation between ChatGPT sign-in and the OpenAI API key,
and native JSONL usage across compaction. In P1, verify that two sessions in one working
copy each attribute af MCP calls to their own session. The contract covers the packaged
CLI, sign-in and turn delivery, and checks the credential environment on each pin bump.
[Full phase criteria in ADR 0136](../decisions/0136-pi-agent-kind.md#phases) · [pi P0](https://github.com/k-k1/agent-fleet/issues/4140)
