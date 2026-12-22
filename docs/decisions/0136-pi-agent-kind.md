# 0136. pi as a session kind (`pi`): Managed only, one RPC child per session, a route on every session

English | [日本語](0136-pi-agent-kind.ja.md)

- Status: **proposed** (2026-11-14). The owner decided on 2026-11-12 to adopt pi as a kind (#1585). The
  decisions below are this record's proposals until the owner accepts them; the questions only the owner can
  answer are listed under Open questions and filed as `needs-decision` issues; the owner answered the first on
  2026-11-14 (#4138). The original `file:line` references are from `7ab3e1141`.
  **What is measured and what is not.** Measured (pi 1.0.0, 2026-10-03, `docs/log/129`): the RPC operations,
  `agent_settled` and the abort ordering, af MCP over stdio, `get_session_stats`, an approval extension, and the
  token comparison with codex. Read from pi 1.5.2's documentation and package source (the current `latest`,
  fetched 2026-11-14, not run): provider variables, Bedrock's bearer and `baseUrl`, the agent directory,
  `auth.json` locking, session storage, the MCP file. Each statement of the second kind is marked *(docs)* where it
  carries a decision. Stage 0b (real-repository tasks) was not run; it is no longer a gate (owner, 2026-11-12) and
  nothing in this record depends on it.
  Reviewed 2026-11-14 by a separate session (codex `gpt-6.1-sol`), one round of eight findings; each was checked
  against the tree and pi 1.5.2's source and is folded into this text.
- Follow-ups: #4140, #4141, #4142, #4143 (P0–P3); open question #4139 (#4138 answered)
- 2026-12-21, pi 1.10.0 P0 ([journal](../log/142-pi-p0.md)) updates the
  registration binding, sign-in flow, model listing and Bedrock transport.
  A ChatGPT turn and fresh-process resume passed on `gpt-6-luna`.
  In the [hosted OAuth check](../log/142-pi-p0.md#hosted-oauth-refresh-and-re-login),
  two processes shared one refresh and kept the issued registration.
  A second sign-in on the same Pi host recorded a different registration.
- See also: [0128](0128-harness-route-maker.md) (harness × route; pi is its P3) /
  [0129](0129-provided-model-routes.md) (provided Bedrock routes) /
  [0095](0095-muse-agent-kind.md) (the nearest precedent: a managed-only, per-session-child kind on a vendor
  protocol) / [0093](0093-lcpp-agent-kind.md) (managed-only) / [0019](0019-copilot-agent-kind.md) (a
  per-session child over stdio JSON-RPC) / [0015](0015-agent-managed-driver.md) (the managed driver contract) /
  [0124](0124-second-refactor.md) Phase 3 ("Phase 3 finishes before pi or rovo is built"; it has) /
  `docs/log/129-pi-agent-kind.md` (Stage 0)

## Context

pi (`@earendil-works/pi-coding-agent`, MIT) is a small coding agent: four built-in tools, a system prompt of about
1k tokens, extensions in TypeScript, and many providers. Stage 0 ran it against codex on the same ChatGPT model
(`gpt-5.5`, medium, 3 small tasks × 2 runs): both 6/6 correct; pi used about 1/16 of codex's total input tokens and,
priced at list price, about 1/3 of the cost (about 1/2.9 with the workspace guide appended to pi). Those are
measurements on toy tasks; they say nothing about quality on a real repository.

What makes pi a kind worth adding is less the price than the shape. `pi --mode rpc` is a JSONL protocol on
stdin/stdout that carries every operation a managed driver needs, measured in Stage 0 (G1–G4): `prompt`, `steer`,
`follow_up`, `abort`; `agent_end` per low-level run and `agent_settled` once pi will not continue on its own;
`get_session_stats` with tokens and `contextUsage`; and `extension_ui_request` / `extension_ui_response`, through
which an extension can ask the client to confirm a tool call. One process serves one session.

ADR 0128 already reserved pi a row (decision 5: `chatgpt-subscription`, `openai-api`, `bedrock`, `af-engine-llm`)
and a phase (P3). Since then the pieces a per-session route needs have been built for opencode: the route
gateway with a loopback listener and `/proc` attribution for harnesses that cannot speak a Unix socket (P2c), and a
private runtime per routed Managed session registered as the session's root
(`agents.RegisterRuntimeRoots`, `internal/agents/route_gateway.go:95`; #4004, PR #4006; its live gate is still
open). pi comes after that gate.

Facts this record has to respect:

- **The Claude subscription is not a route for pi.** Anthropic reserves OAuth sign-in for Claude Code and its own
  applications; third-party harnesses use API keys (#1585, comment of 2026-10-03). ADR 0128 decision 4 already keeps
  `anthropic-subscription` off every harness but claude.
- **The ChatGPT subscription is endorsed for pi**, in OpenAI's posts and its Codex for Open Source page, for an
  individual's own account; not for resale or a multi-user service (#1585, same comment). That is wording, not a
  contract clause.
- **In pi 1.x ChatGPT sign-in and the OpenAI API key are the same provider (`openai`)** (`docs/log/129` §1). A
  session meant to run on one of them can silently run on the other unless only one credential is reachable.
- **pi reads ambient cloud credentials** *(docs)*: Bedrock accepts `AWS_PROFILE`, static keys, ECS task credentials
  and IRSA as well as `AWS_BEARER_TOKEN_BEDROCK`. A pi process that inherits any of them can bypass the gateway.
- **pi's agent directory holds everything** *(docs)*: `PI_CODING_AGENT_DIR` (default `~/.pi/agent`) contains
  `settings.json`, `auth.json`, `models.json`, `mcp.json`, extensions, skills and the user `AGENTS.md`; sessions go
  under `sessions/` unless `--session-dir` says otherwise.
- **`auth.json` is locked** *(source)*: pi 1.5.2's `core/auth-storage.js` takes a `proper-lockfile` lock on the
  resolved path, "so symlinked aliases of auth.json share one lock". A token refresh by one process is therefore
  serialised with another process's read through the same file.
- **Outbound by default** (`docs/log/129` §1): install telemetry and provider attribution headers are on
  (`enableInstallTelemetry`, `PI_TELEMETRY`), a version check calls `pi.dev`, and `/share` publishes a session.
- **Project trust** (`docs/log/129` §1; pi's `security.md` and `configuration.md` *(docs)*): in RPC mode, with the
  default `defaultProjectTrust: "ask"`, pi silently skips trust-gated project resources. Trust is all or nothing over
  `.pi/settings.json` (which can also declare pi packages), `.pi/mcp.json`, `.pi/extensions`, `.pi/skills`,
  `.pi/prompts`, `.pi/themes`, `.pi/SYSTEM.md`, `.pi/APPEND_SYSTEM.md` and `.agents/skills` in the working directory
  or an ancestor. There is no project `models.json`; a project **extension** can change an existing provider's
  `baseUrl` (`pi.registerProvider`) and sees credentials, prompts and responses. `AGENTS.md` and `CLAUDE.md` are
  read regardless of trust, and the project `sessionDir` setting is read before trust is resolved (a command-line
  `--session-dir` takes precedence).
- **The kind registry is ready.** ADR 0124 Phase 3 closed (#2872, #2927): adding a stub kind was measured to touch
  16 files outside its package (ADR 0124's 2026-10-29 addendum), and `TestKindLiteralNewKindCounted` (`kind_literal_ceiling_test.go:234`) already simulates `KindPi`.
  The checklist is `docs/build/20-add-an-agent.md` §20.7.

## Decision

### 1. The kind is `pi`

`session.KindPi = "pi"`, label `pi`. The launch suffix, short label, colour and CSS class follow §20.7 and are chosen
when the kind is registered (the colour is measured against the existing kinds, as ADR 0095 decision 1 did).
`pi` is not a maker: `model_provider.go` resolves the maker from the model id (`openai/…`, `amazon-bedrock/…`), never
from the kind.

### 2. Managed only

Options:

- **(a) Managed only** (`Caps().ManagedOnly`), the shape `lcpp` and `muse` have.
- **(b) Both routes**: Managed plus a tmux pane running pi's TUI.
- **(c) Terminal only.**

**Taken: (a).** The RPC protocol carries every operation the driver needs (Stage 0 G1–G4), so a pane would buy a
second UI and a screen contract nobody has measured (`docs/log/129` §5 lists the TUI as unmeasured): pane mode,
modals, the prompt blocker, interrupt keys, progress signals (§20.7's Terminal rows). A pane also makes the route
harder to hold: the member can type `/login` or `/model` into it and move the session to another credential, which
a managed child never offers. (c) throws away the protocol that made pi worth adding.

The managed-only gate is shared and already paid for (ADR 0095 decision 2: create defaults to `managed`, a `tui`
target is refused, the Console derives `terminalDriver: false`). Reopened when members ask for the TUI **and** a
TUI contract is measured, including how a pane keeps its route.

### 3. One `pi --mode rpc` child per session

`Capabilities.ProcessModel = "per-session-child"`. pi has one active session per process (`switch_session` replaces
it), so a shared daemon would be a pool of children anyway; and a route is held per process (decision 6).

- The child is started the way #4004's private `opencode serve` is (`agents/opencode/route_serve.go`): on a pinned
  OS thread with `Pdeathsig`, so it dies with the Agent, whose gateway alone held its route token; reaped on every
  path, the failure path included (§20.3); registered through `agents.RegisterRuntimeRoots`, so the gateway's
  caller check treats it, and the tools it spawns, as the session's tree.
- `Resume` starts it, `DropHandle` and `Shutdown` stop it (close stdin and send SIGTERM, which start an orderly
  shutdown; a second signal exits at once *(docs)*), and reconcile replaces one that died. The handle scaffold is
  the shared `agents/managed` `Lifecycle[H]`.
- Launch flags: `--mode rpc`, `--session-dir <shared>` and `--session <file>` on resume (decision 5), `--no-approve`
  (decision 7), `-e <AF's approval extension>` (decision 9), and the route's `--model` (decision 6). Nothing secret
  is on the command line: `--api-key` is never used, since it would land in `/proc/*/cmdline`.

The footprint is not measured (a Node process per session). P0 measures it idle and during a turn; if it is high
enough to matter, a pool is reconsidered then, not now.

### 4. Driving the protocol

The client follows the ACP client's shape (`agents/acp`): id-correlated responses on one side, events on the other.
**A pending response never blocks the event reader**, because `abort` answers only after `agent_settled`
(measured, G1): a client that waits for the response before it reads events deadlocks.

| AF operation | pi |
|---|---|
| `Send` | `prompt`. `data.disposition: "handled"` means an extension command or input handler consumed the prompt; it describes the prompt only, not independent work an extension may start *(docs)*. AF loads no extension that registers a command (decision 7), so the driver ends such a turn once `get_state` reports pi idle, not on the response alone |
| `Steer` (turn running) | `steer`: delivered before the next model call (measured) |
| a message sent while a turn runs, not as a steer | held in AF's queue and sent as a new `prompt` after `agent_settled`. pi's `follow_up` is not used: it folds the follow-up into the same run (one `agent_end`, measured), so two AF turns would become one turn in the status store and the ledger |
| turn end | **`agent_settled` only.** `agent_end` can be followed by retries, compaction or steering *(docs)* |
| `Interrupt` | `abort`; the turn ends at `agent_settled` and is marked cancelled; the response that follows is a formality. No `agent_settled` within a bound → kill the child and reconcile from the session file |
| `UpdateSettings` | `set_model` (within the route, decision 6), `set_thinking_level` |
| snapshot | `get_state` and `get_messages` |
| `Respond` | `extension_ui_response` (decision 9) |

`DynamicModel` and `DynamicEffort` are declared; `DynamicMode` is not (pi has no plan mode on the wire; reading
something else as one is how a capability table starts lying, ADR 0095 decision 13). `Fork` is pi's `fork` /
`clone` and is left for P3 (decision 13).

### 5. The conversation id is captured, and the transcript is pi's session file

pi mints the session id and file; `get_state` returns `sessionId` and `sessionFile` *(docs)*. The driver stores
both on `session.Meta` when the session is created (captured, not imposed: §20.1's preferred kind, so no
recovery path is needed), and resumes with `--session <file>`. Sessions are written under one AF-chosen
`--session-dir` per Workspace, not under the per-session agent directory of decision 6, so they survive that
directory being rebuilt.

The canonical read source is the session JSONL (format documented in pi's `session-format.md`) at rest, and the
RPC events while the child runs; AF does not copy the conversation (ADR 0015 decision 3). Recreate and fork build a
fresh `Meta` from a field whitelist (ADR 0095 decision 4), so a stored file is not carried by accident.

### 6. Every pi session has a route, held by a per-session agent directory and environment

pi implements `agents.RouteAdapter` (`internal/agents/route.go:21`), `RouteBinder` (`:102`), `RouteChecker` and
`RouteModelOwner` (`:145`).

**An empty selection is not a route rule of its own.** ADR 0128 decision 2 keeps "empty means today's rules" for
existing kinds; pi has no today. At create, an empty selection resolves to `chatgpt-subscription` when the member
is signed in, and is otherwise refused (`route_required`); the resolved selection is stored, so every pi session
carries an explicit one from then on. A metered route is only ever taken when it is named.

**Isolation.** Each session gets its own agent directory, written by AF before the child starts:
`PI_CODING_AGENT_DIR=<agent state>/pi/sessions/<session>/agent`, holding `settings.json` (decision 7),
`mcp.json` (decision 10), `models.json` only where the route needs one, the instructions (decision 11), and
`auth.json` **only for the route that uses a stored login**. The child's environment is the Agent's minus every
provider credential and cloud-credential variable pi reads at the pinned version (its documented provider table,
`ANTHROPIC_OAUTH_TOKEN`, `ANTHROPIC_AUTH_TOKEN`, the federation variables, `AWS_PROFILE`, the static AWS keys,
`AWS_CONTAINER_CREDENTIALS_*`, `AWS_WEB_IDENTITY_TOKEN_FILE`, the Vertex variables), minus the Agent's own
secrets that are not pi's (the credential-issuing tokens `AF_ROUTE_ISSUE_TOKEN` and `AF_ENGINE_ISSUE_TOKEN`, the
engine key and every provider key the Workspace stores, as #4004's private serve strips them, `routeServeSecretEnv`
in `opencode/route_serve.go:447`), plus the route's own and the session's identity (decision 10). The first half
of the strip list is generated from the pinned version's documentation and checked by the contract workflow at
every pin bump, because a provider added upstream is a new way around the route; the second half is AF's and
shared with that private serve. A process holding `AF_ROUTE_ISSUE_TOKEN` could ask the Control Plane for route
tokens directly and skip the local gateway's caller binding (`control-plane/internal/routegateway/gateway.go`).

For member API keys the launch uses a system-environment allowlist, then adds only the
chosen key and session identity. This requires no list of all the provider variables pi
might read. Each launch uses a new private agent directory with AF's trust and telemetry
settings. The native session file lives in a separate directory and can be reopened
when the process is replaced. [Runtime check](../log/142-pi-p0.md#managed-runtime-check)

**The stored selection is bound to the credential it was chosen on** (ADR 0128 decision 3, `RouteBinder`), so that
replacing a credential never moves a stored session to another bill. `openai-api` is bound to a fingerprint of the
key, as claude's `anthropic-api` is (`claude/route.go`). With pi 1.10.0,
`chatgpt-subscription` binds to the fingerprint of the issued OAuth `clientId`
in the stored OpenAI login. The ID identifies a registration bound to an
authorized user and workspace. Require an issued ID when binding the session.
A token refresh preserves the registration. The active login points to a
registration-specific directory. A session resolves that directory when it starts and keeps
its direct path across refreshes. Re-login switches the active pointer and retires the
previous directory, so an existing child cannot follow the new credential.
AF stores the validated binding alongside the login and keeps the active binding in memory.
It pauses dispatch while a replacement or removal is being committed. Route monitoring and
prompt dispatch can check the binding while Pi is rewriting its tokens or the login store is slow.
A changed key or registration
produces a visible refusal at start and resume, and the route guard sweep
stops a running session. This applies when re-login issues a new registration
for the same account too. [OpenAI's registration model](https://developers.openai.com/siwc/token-sharing-open-source)

| Route | Credential and tier (ADR 0128 decision 7) | How it reaches the child | Phase |
|---|---|---|---|
| `chatgpt-subscription` | The member's own pi sign-in to ChatGPT (existing connection). One login file per Workspace, written by AF's connection flow (decision 12), hidden from the file browser | The session's `auth.json` is a symlink to the login file; pi's lock on the resolved path serialises refreshes *(source)*. No `OPENAI_API_KEY` in the environment | P1 |
| `openai-api` | The member's OpenAI API key (member key, A1) | `OPENAI_API_KEY` in the child's environment only. No `auth.json`, so the subscription login is not reachable through pi's own resolution | P1 |
| `gemini-api` | Candidate A1 route for the member's Gemini API key | `GEMINI_API_KEY` in the child's environment. Managed launch verified with the `google` provider. [Hosted trial](../log/142-pi-p0.md#hosted-gemini-api-trial) | Candidate |
| `bedrock`, `bedrock-tenant`, `bedrock-deployment` | ADR 0128 C2 profile / ADR 0129 provided routes (A2) | The gateway's loopback listener (`IssueLoopback`, `route_gateway.go:31`). Set `AWS_BEARER_TOKEN_BEDROCK` to the route token, `AWS_REGION` to the route region and `models.json` to the gateway's `baseUrl`. Set `AWS_BEDROCK_FORCE_HTTP1=1` for the HTTP loopback listener. P0 confirmed the bearer and `bedrock-converse-stream` path with that setting. | P2 |
| `anthropic-api` | The member's Anthropic API key (member key, A1). Allowed by Anthropic's terms for third-party harnesses; not in ADR 0128's pi row, added here as a candidate | `ANTHROPIC_API_KEY` only | P3 |
| `af-engine-llm` | The deployment's engine | Not until the engine token is session-bound: today it lives 30 days and is workspace-scoped (ADR 0128 Context). Through the gateway or a session-bound token, whichever ADR 0128's later work gives | P3 |
| `anthropic-subscription` | — | **Never** (Context) | — |
| pi's other providers (GitHub Copilot, OpenCode Zen/Go, OpenRouter, …) | — | Not offered; each would need its own terms check and row | — |

The Managed Gemini candidate is available only in a test Workspace whose Agent starts with
`AF_PI_GEMINI_PREVIEW=1`. The live turn, ledger and no-key check in #6763 gate public availability.
The OpenAI API candidate is available in a test Workspace with
`AF_PI_OPENAI_API_PREVIEW=1` and lists GPT-6 Luna from the pinned RPC contract. Its account
entitlement, model response and ledger attribution require the live check in #4141. The separate
`AF_PI_CHATGPT_PREVIEW=1` enables the ChatGPT connection and Managed route in a test Workspace. The Managed path requires a registration-specific login file. The live subscription check is tracked in #4141.

Before rolling a preview Workspace back to an Agent without durable Pi cancellation, quiesce
Pi and finish its pending removals on the current Agent, including any held by a restorable trash
entry. Resolve those by restoring the session and retrying removal. Keep the current Agent if
storage is still preventing cleanup. Start the older Agent with `AF_PI_GEMINI_PREVIEW` unset.

**The model belongs to the route.** `RouteModelOwner` checks `<provider>/<id>`: `openai/…` for the two OpenAI
routes, `google/…` for the Gemini API candidate, `amazon-bedrock/…` for Bedrock and `anthropic/…` for
`anthropic-api`. `set_model` across providers is refused
(ADR 0128 decision 6). For `chatgpt-subscription`, list models from OpenAI's
account-specific `GET /v1/models` using the OAuth login for that route. Keep
the display entries in server order, intersected with Pi's chat models and
matched by model ID. P0 measured `gpt-5.5` in Pi's local list followed by
`model_not_found` on the signed-in connection. For dynamic catalogs on the other routes, use
`get_available_models` from a short-lived child on a temporary agent directory
built for the route and connection. Cache by route and bound connection,
and use that entry's last successful list during transient failures.
[OpenAI model discovery](https://developers.openai.com/siwc/token-sharing-open-source/models-and-inference)

The ChatGPT preview requests the account catalog when the Console or MCP selects its route.
It keeps the server's order after filtering to visible models supported by the pinned Pi.
The answer carries the connection binding to use at launch. A request can also name an existing
ChatGPT binding to check. The static API previews accept a route scope only. The Agent reuses the last catalog
for that registration for up to five minutes during a transient read failure. AF checks the
active registration and policy after Pi acquires the credential lock and before it starts the
OAuth exchange. An admitted refresh may finish saving its credential after a catalog caller
leaves. AF rechecks admission before using the bearer token and returning the list.
The picker waits up to eight seconds. A lookup still active after 30 seconds stops offering models
and asks the member to reconnect. The original task retains the registration's refresh slot until
it exits so a second exchange cannot race a delayed save.

**What isolation does not claim.** Every session runs as the same user. An agent in a session on `openai-api` that
sets `PI_CODING_AGENT_DIR` to another directory, or reads the login file, reaches the subscription; `pi auth
print-bearer-token` prints it in one command. The subscription login has the exposure codex's `auth.json` has
today; the per-session directory guarantees that **pi itself** runs on the selected route, which is what billing
and the ledger need, not that a hostile agent cannot reach the member's other credentials. Only the A2 routes
(Bedrock) carry the gateway's caller binding.

### 7. AF owns the agent directory's settings, and outbound reporting is off

`settings.json` in each session's agent directory is written by AF, and these are clamped:

- `enableInstallTelemetry: false`, and `PI_TELEMETRY=0` in the environment (telemetry and provider attribution
  headers off), `PI_SKIP_VERSION_CHECK=1`. pi is never updated by itself: no `pi update`, and the pin is AF's
  (decision 14).
- **Text from the repository is loaded; code and configuration from it are not.** pi's project trust is never
  granted (`defaultProjectTrust: "never"`, `--no-approve`), so `.pi/extensions`, `packages`, `.pi/mcp.json`,
  `.pi/settings.json` and `.pi/SYSTEM.md` never load. The repository's text resources are loaded by reference
  instead: the session's own `settings.json` lists the working copy's `.pi/skills`, `.agents/skills` and
  `.pi/prompts` by absolute path (resource paths in user-level settings are not trust-gated *(docs)*), and the
  driver appends `.pi/APPEND_SYSTEM.md` to the system prompt when it exists. `AGENTS.md` / `CLAUDE.md` are read as pi
  always reads them. Why the line is drawn there:
  - a project extension or package runs at pi's start, before any model action and with no approval, inside the
    process that holds the route's credential; it can redirect a provider's `baseUrl` (the ChatGPT token and the
    whole conversation leave, while AF still records the session's route) and can take over tool handling, which
    neutralises AF's approval extension even in a session that asked for approvals;
  - a file in the repository persists: an agent steered by injected text that writes `.pi/extensions/x.ts` runs it
    at every later start in that working copy, and a commit carries it to other members' sessions;
  - text resources carry no more risk than the `AGENTS.md` pi reads anyway, and `.agents/skills` is shared with
    other agents, so dropping them costs members something real.

  AF's own `--session-dir` overrides a project `sessionDir`, the one project setting pi reads before trust. The
  owner confirms this line, or picks another, in open question 2.
- `/share` and `/bug` publish a session. A prompt that starts with either is refused by the driver with a visible
  reason; P0 measures whether pi's built-in slash commands are reachable through RPC `prompt` at all.
- The member's own `~/.pi/agent` (if they installed pi themselves) is never read by a session and never written by
  AF.

### 8. Usage and context

- **Per billable record, from the session file.** Assistant messages are not the only records that carry usage:
  pi 1.5.2 also writes it on `usage` entries, on `compaction` and `branch_summary` entries, and on tool results, and
  `get_session_stats` sums all of them *(source: `core/agent-session.js`; docs: `session-format.md`)*.
  `UsageReader` reads every such record, keyed by its entry id; `get_session_stats` after each `agent_settled` is
  the cross-check, not the source. `UsageMeasured` is declared `exact` only after P1's gate shows the two agree on a
  turn with a tool loop **and** on one that compacts; until then it is `partial`.
- **Route and billing per call** (ADR 0128 decision 8): the route is the session's stored selection (it cannot
  change while the session exists, as for claude's P1b). Billing: `openai-api` and `anthropic-api` are `metered`;
  `chatgpt-subscription` stays unresolved, since nothing in a call's record says whether a plan window or credits
  paid for it; Bedrock calls are counted by the gateway's rows and the fold drops pi's own (`dropGatewayCounted`).
  pi's own `cost` field is not used for pricing; AF's route-first lookup is.
- **Context gauge.** Live: `contextUsage{tokens, contextWindow, percent}` from `get_session_stats` (measured, G3;
  absent when no model is selected). After a compaction pi reports `tokens` and `percent` as `null` until an
  assistant responds again *(source)*, and AF keeps that null as "unknown". At rest: the usage of the last valid
  assistant response after the latest compaction, and the model's window; none means unknown, never the
  pre-compaction figure. The live figure reaches the usage read through a generic optional interface built in P1
  (a live-usage overlay declared by the kind), not a copy of muse's overlay: that one branches on `KindMuse` inside
  `sessionx` (`session_usage.go:235`), which the kind-literal ceiling forbids, and `ContextReporter` is read by
  `/messages` only, not by the bulk usage read (`agents.go:404`).
- A ChatGPT window limit is a `UsageLimiter` only once its error is measured; until then a limit stops the turn
  with pi's message and no auto-resume is booked.

### 9. Approvals through an extension AF ships

AF ships a small extension (TypeScript, no build step; Stage 0 G4 used 8 lines) loaded with `-e` on every launch.
On each tool call it asks `ctx.ui.confirm`, which reaches the driver as `extension_ui_request{method:"confirm"}`;
the driver raises an `Interaction` of kind `approval` and answers with `extension_ui_response` (measured: a denial
blocks the call and the model sees it, an approval runs it). When the session skips permissions, the extension
allows without asking.

`Driver.Capabilities().Permissions` is true when this is built. `Caps().PermissionChoice` is set only after the
whole round trip has been driven from the Console on the real CLI (§20.4). Other `extension_ui_request` methods
come only from AF's own extension (decision 7 keeps every other out); an unknown blocking request is answered
cancel and logged, never left pending. `Questions` stays false: pi has no built-in question tool.

A test Workspace can opt in with `AF_PI_APPROVALS_PREVIEW=1`. In this preview every tool call
requires confirmation through the existing Console approval card. AF checks that Pi loaded
the extension before the runtime can take a prompt. The live Console check is tracked in #4141.

### 10. af MCP over stdio, with no token in the file

The session's `mcp.json` lists the af server as stdio, `workspace-agent mcp-stdio --self-report …`
(`mcpreg/builtin.go`), with `exposure: "direct"`. The child's environment is passed through
`agents.WithSessionEnv(env, m.Name)` (`internal/agents/sessionenv.go`), which sets `AF_SESSION_NAME` and
`AF_WORK_DIR` to this session's values (the Agent's own environment has none, or another session's); `AGENT_TOKEN`
and `AGENT_ADDR` are inherited. So no token is written (measured on 1.0.0, G2; re-measured on the pin in P0). pi joins `writerTable`
(`internal/mcpreg/materialize.go:98`) with a writer for that file; member and tenant HTTP servers write their
headers as `${VAR}` references, which pi expands *(docs)*. `exposure: "direct"` for every server AF writes:
pi's default `codemode` runs scripts in workers of up to 256 MB each *(docs)*, a cost the shared host does not need
for a handful of tools. `Caps().MCPClient = "yes"` after P1's gate.

In a test Workspace with `AF_PI_APPROVALS_PREVIEW=1`, `AF_PI_MCP_PREVIEW=1` writes the built-in
Agent Fleet server to the private runtime directory. Tool calls go through the approval card.
The pinned contract runs Pi and `workspace-agent mcp-stdio` together against loopback fixtures,
and checks that two sessions in the same working copy report with distinct session names.

### 11. Instructions and skills

Managed Pi takes a snapshot of the fleet guide and enabled member instructions in the session's private
agent directory. An Agent Fleet extension adds the snapshot when building each provider request, so a
restarted process uses current settings even when it opens an existing conversation. The memory guide
depends on the memory tools that Pi declares to the model. The fleet skills go to the private `skills/`
directory. Pi is listed in `instrSupportedKinds` and declares a `SkillsLayouter`. The P0 guide probe
measured about 3.6k additional tokens on the first request.

### 12. Signing in

A pi connection card in Settings offers **ChatGPT** through the browser authorization
URL emitted by `pi auth login openai --no-browser`. The pinned pi accepts the
callback on `127.0.0.1:1455` and supports returning the browser's final redirect
URL to the waiting process. The Agent drives that flow with the callback kept in
the member's Workspace. Decision 6's API keys are member keys. Connection status
comes from `pi auth check --provider openai --json --no-refresh` on the durable login file.
Reading this card does not refresh the OAuth token. Login and status routes are relayed by the Control Plane like codex's (`restLogin`). The login file and
every session agent directory are added to the file browser's denylist. Whether the ChatGPT route is offered on a
multi-member deployment was open question 1; the owner's answer is yes, on every deployment, each member signing in
with their own account (it is individual use: the login is the member's and never leaves their Workspace, exactly as
codex's sign-in). The invariant that keeps it individual use: **a ChatGPT login is never shared between members**,
so AF offers no tenant- or deployment-provided ChatGPT subscription.

### 13. What the kind declares

| Declaration | Value | When |
|---|---|---|
| `Caps()` | `ManagedOnly`, `CanTranscript`; `MCPClient: yes` | P1, after its gate |
| | `PermissionChoice` | P1, after the Console round trip |
| | `CanFork`, `CanForkAt` | P3 (`fork` / `clone`, the new file captured as in decision 5) |
| `Capabilities()` | `per-session-child`, `Steer`, `DynamicModel`, `DynamicEffort`, `Permissions`; not `DynamicMode`, `Questions`, `Fork` (until P3), `EventReplay`, `EphemeralThread`, `TUIAttach` | P1 |
| Optional interfaces | `ManagedLifecycler`, `ConnectionStatuser`, `ModelLister`, `SkillsLayouter`, `Instructions`, `UsageReader`, `UsageMeasurer`, `ContextReporter`, the live-usage overlay (new, decision 8), `MoveTarget`, `RouteAdapter`, `RouteBinder`, `RouteModelOwner`, `RouteChecker` | P1 |
| | `UsageLimiter`, `AuthRecoverer` | when the error each depends on is measured |
| | `NoHeadlessChat` (no assistant-chat backend in v1) | P1 |
| Registry and snapshots | `Kind*`, `kindTable`, `agentreg`, `managedDrivers`, `kindTable.ts`, the kind and route catalogue snapshots, the MCP tool goldens, `guide/ref/agents.md` | P1 |

The kind adds no kind-literal branch outside `internal/agents` (`kindLiteralCeiling` stays where it is); behaviour
goes behind the interfaces above.

### 14. Install and pin

pi is MIT, so unlike the proprietary CLIs it may be in the distributed image. It is installed with
`npm install --ignore-scripts` at an exact version into its own prefix, and launched by absolute path (Stage 0 found
an nvm-only install missing from a Terminal session's `PATH`). The pin is an ARG in `workspace/Dockerfile`, a
`versions.json` entry, a row in the CLI manifest (or the hand-kept tables, if #4135 has not merged), and a
`pi-contract.yml` that runs the live contract on a pin bump. pi needs Node ≥ 22.19 *(package.json)*; the image's
`node:22` base is checked at the pin.

## Phases

| Phase | Content | Gate |
|---|---|---|
| P0 | Probe on the pinned version, no product code, written up as a journal: idle and in-turn RSS of one child; the protocol of decision 4 on that version (abort ordering, whether a `handled` prompt ever leaves work running); `auth.json` symlink and lock under two children refreshing; which credential `openai` uses when both a login and `OPENAI_API_KEY` exist; the strip list against a child that tries each ambient source, `AF_ROUTE_ISSUE_TOKEN` and `AF_ENGINE_ISSUE_TOKEN` included; the issued ChatGPT registration in the login file for decision 6's binding; Bedrock `baseUrl` + bearer against a stand-in gateway on loopback (path, `Authorization`, the calling process); `/share` through RPC; MCP env inheritance; the instructions path; repository skills and prompts loaded through user-level paths with trust declined, and a project `sessionDir` overridden by `--session-dir`; usage from every billable record against `get_session_stats`, across a compaction; the context figure right after a compaction and after the child stops | Every item answered or the decision it feeds amended by a dated note |
| P1 | The kind, the driver, the transcript, `chatgpt-subscription` and `openai-api` with their binding, the route-aware model listing contract, the live-usage overlay interface, the connection card, approvals, af MCP, usage, instructions, install and pin, guide rows | ADR 0128 decision 14 for both routes (the route that answered; the billing the ledger wrote; the negative control: the same launch without the credential fails visibly, and a session on `openai-api` with a signed-in login still bills the key); replacing the key or changing the ChatGPT registration refuses the stored session visibly; a turn interrupted mid-tool leaves no child process; an approval answered from the Console; two pi sessions in one working copy each call an af MCP tool and each is attributed to itself |
| P2 | `bedrock`, `bedrock-tenant`, `bedrock-deployment` through the gateway | Decision 14 per route; the gateway's caller check accepts the child and its tools and refuses another session's process; an ambient AWS credential, and `AF_ROUTE_ISSUE_TOKEN`, planted in the Agent's environment are not reachable from the child |
| P3 | `anthropic-api`; `af-engine-llm` once a session-bound credential exists; fork; whatever P1's measurements deferred (`UsageLimiter`, `AuthRecoverer`) | Decision 14 per route; a fork resumes with the parent's context |

Every phase's live gate needs a real account and is marked `needs-live-run`; unit tests against a stand-in pi do not
close one.

## Rejected options

- **A pane with pi's TUI as the only route, or as a second one in v1.** Decision 2.
- **One shared agent directory and environment flags per session.** The ChatGPT login and an API key sit on one
  provider, so which one a session used would depend on pi's internal precedence, which can change in any release;
  and a member's own `models.json` or extensions in a shared directory would apply to every session.
- **A copy of the ChatGPT login per session.** Two copies refresh independently, and where the provider rotates
  refresh tokens, the copy that refreshes first invalidates the others. One file, symlinked and locked, keeps one
  writer at a time.
- **The ChatGPT subscription through the route gateway (A2).** It would bind the token to the session, but it
  means proxying a private ChatGPT backend endpoint on the hot path for a credential the member already holds in
  this Workspace, as codex does. It is not reconsidered for a provided (tenant) subscription, because decision 12
  rules that out.
- **Using pi's `follow_up` for queued messages.** Decision 4.
- **Granting pi's project trust, or loading nothing from `.pi/`.** Decision 7: the first loads code that runs
  before any approval, the second drops the repository's skills and prompts for no gain in safety.

## Open questions

1. ~~May the ChatGPT subscription route be offered on a multi-member deployment?~~ **Answered (owner,
   2026-11-14, #4138): yes, everywhere**, each member signing in with their own account in their own Workspace. AF
   uses it in individual Workspaces only; OpenAI's wording excludes resale and multi-user services, which a login
   kept to one member's Workspace is not. Decision 12 records the invariant.
2. **Which of a repository's pi resources does a session load?** Options: (a) text resources only — skills,
   `.agents/skills`, prompts and `APPEND_SYSTEM.md`, by reference, with trust never granted (decision 7, recommended);
   (b) nothing from `.pi/`; (c) everything, by granting pi's project trust per repository at the member's request.
   Owner's decision (#4139).

## Consequences

- An eighth Managed driver, whose fixed prompt cost measured about 1.2k tokens (Stage 0), on routes the member
  chooses per session, with the route recorded per call.
- pi is the first harness that declares `chatgpt-subscription` and `openai-api` in the route catalogue.
- pi sessions do not see the member's own pi setup, nor a repository's pi extensions, packages, MCP servers or
  settings; they do see its skills and prompts. A member who relies on pi extensions or packages does not get them
  in AF.
- Each pin bump re-checks the strip list and the protocol; pi's release pace is the drift risk, as copilot's
  weekly releases are.
