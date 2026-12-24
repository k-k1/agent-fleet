# 0093. A harness of our own on the self-hosted llama.cpp engine as a session kind (`lcpp`) — the first kind without a CLI, staged behind a kind-independent core

English | [日本語](0093-lcpp-agent-kind.ja.md)

- Status: **adopted** (2026-09-21). Phase 2 landed on develop through PR #816, #818, #821, #823,
  #824, #825, #826 and **#829** (Decision 8's exact usage, Console opening, the MCP kind
  allowlist). Every `file:line` below was read on
  `951bb402` (develop at the time); the inventory behind it, table by table, is
  `docs/log/99-lcpp-agent-kind.md`, which stays the working record while this ADR carries the
  decisions and the options rejected.
  🟢 **Reviewed 2026-09-19, before Phase 0** (the Review section at the end, by a separate session,
  every anchor re-read against the tree). Two premises of the first draft were overturned and are
  corrected in place below, each marked "the first draft said …": `dispatchMCPStdio` is not a pure
  switch (Context, Decision 6), and `ProcessModel` reaches no Console consumer (Decision 4). The
  terminal-route gate turned out to be five sites, not three (Decision 2). Open questions 3–5 are
  closed there; 1 and 2 stay hardware-only.
  🟢 **Plan approved by the user 2026-09-19** (the staging of Decision 9, Phase 0 first). Implementation
  runs in child sessions driven and reviewed by a parent session; each phase lands through its own
  PR. Status moves to *adopted* when Phase 2 is merged, or the ADR records where it stopped.
  🟢 **Phase 2 complete (2026-09-20, the user judged Decision 9's gates (a)(b)(c) passed; 2026-09-21,
  status moved to adopted once Phase 2 finished merging)**. The judgment itself and the 14 live runs
  (numbered #1–#14, #5 run twice = 15 runs total; counting #15/#16 too, numbers run #1–#16 and runs
  total 17) are at the end, under "Decision 9's gate judgment (2026-09-20)"; the known debt Phase 2
  must carry is under "Debt carried into Phase 2"; what Phase 2's implementation changed against the
  decisions, and where the nine debt items stand, is under "Phase 2 implementation record
  (2026-09-21)". Decision 8 (exact usage) and making the kind launchable in Console landed through
  PR #829 — its content is recorded under "Phase 2 implementation record".
  Status update (2026-09-24): the residual "the end-to-end path is unverified" (under "New residuals born during Phase 2") is closed. On 2026-09-21 the driving session started an `lcpp` session from a deployed Agent and completed a round trip on a warm instance (five transcript records, `window: 262144`); the three defects that run found — a 45-second abort on a cold instance, the wait display, and peer sends — were fixed in PR #840. The cold-instance fix is covered by tests; no hardware re-run of the cold path is recorded. Two residuals are not planned unless a measurement shows a cost: the "waking" last-say judged by elapsed time (the v1 simplification Decision 4 accepted) and debt 8, `InputTokens` on every iteration (#840 put it behind the wake retry; its cost has not been measured).
  Status update (2026-09-25): debt 7 (pinning the llama.cpp engine image) needs no more code — the mechanism shipped in PR #803 (`standup.sh --llm-digest`; procedure in `deploy/aws/ecs/cfn/PARAMETERS-60-engines.md`). Pinning is an operator step, taken the next time `af-llamacpp` in ECR is replaced: a stand-up after teardown, an `LlmImageTag` change, or a deliberate delete/retag (`update.sh` and `release-ecr.sh` do not copy this image).
  Status update (2026-09-25): debt 2 (the repeat gate missing a same-tool loop whose arguments change every turn) is addressed in code (#953). `workspace/agent/internal/harness/repeat.go` gains a second half that ignores arguments and counts consecutive assistant turns calling only one tool name: from turn 12 it still runs the calls but prefixes each result with a notice (inside `MaxOutputBytes`), and at turn 20 it stops `Run` with `ErrRepeatedToolCall`. The thresholds come from the trial logs: the longest same-name run in a passing session was 6 turns (gemma-4 `bash`, gpt-oss `read`), the incident was 72. Covered by scripted-client tests (positive control: the 72-turn `todo_write` run with varying arguments; negative control: the 6-turn runs); no hardware re-run yet. The exact-call half also recognizes cycles of 2–4 identical calls repeated back to back (read a, read b, read a, …): warn at 3 repetitions (not executed), stop at 5 — the shape Gemini CLI's loop detector and OpenHands' stuck detector both flag. A loop that changes arguments while never repeating one tool name for 12 turns is still not caught; a model judging the history (Gemini CLI's third stage) was considered and left out for its per-check inference cost on a self-hosted engine. Also left out: flagging a tool that returns the same result for different arguments — `edit` (`edited <path>`), silent `bash` commands (empty output) and `grep` (`(no matches)`) do that during ordinary work. A tighter same-name threshold for bookkeeping-only tools such as `todo_write` is deferred until a live run shows a same-name run approaching 20 turns.
  Status update (2026-09-28): debt 5 (no KV sizing for per-layer attention) is addressed in code (#975). `control-plane/engine_gguf.go` now reads the per-layer `head_count_kv` array, `sliding_window_pattern` (array or scalar), `sliding_window`, `key_length_swa`/`value_length_swa` and `shared_kv_layers`, and folds them into a full-attention width, a sliding-window width and the window (migrations 0075 / pg 0060). Sliding layers are counted at llama.cpp's `pad256(min(ctx, window × 4 slots + 512))` cells, layers with no KV heads at 0, and an architecture that declares a window but no pattern uses llama.cpp's own default (`ggufSWAPeriod`, GPT-OSS every other layer). Checked against llama-server at `-c 24576` on an RTX 5060 Ti: gemma-4-12b 384 + 1440 MiB, gpt-oss-20b 576 + 24 MiB, LFM2.5-8B-A1B 288 MiB — every figure exact to the MiB; the three headers are fixtures under `control-plane/testdata/gguf/`. GPT-OSS, gemma-4 and LFM2.5 are therefore sized without a declared `vram_mib`, and the hand-declared 14500 / 9800 can be withdrawn. Rows read before this are re-read on the next loading write. The panel receives the sliding share as `kv_mib_fixed`, added once rather than multiplied by the window.
  Status update (2026-09-28): the residual "incremental parsing for mirror reads is not implemented" (under "New residuals born during Phase 2") is addressed in code (#954). `workspace/agent/internal/agents/lcpp/recordcache.go` keeps each log's decoded records and its transcript between reads, per path, and a read decodes and converts only the complete lines appended since the last one; a line without its newline is judged afresh on every read and never cached, and a log that shrank, is another inode, or has another head is read from scratch. Measured with `BenchmarkMirrorPoll` (one `TranscriptFor` plus one `LastUsage`, the two reads a Console poll makes) on a 1000-round, ~7 MB log: ~290 ms, 90 MB and 130k allocations per poll before; ~4–6 ms, 2.1 MB and 19 (nothing appended) or 46 (one record appended) allocations after, nearly all of it the copy of the transcript each read hands out so that no caller shares the cache's turns. Rebuilding the transcript was a third of the old cost on its own (`transcript.CapOutput` re-copying every tool result), so decoding incrementally without it would have left ~90 ms per poll.
  Status update (2026-09-30): Decision 5's "`instrSupportedKinds` does not list `lcpp`" is reversed (#1202). With no row, the Console's "Agent instructions" tab could neither show that lcpp receives the member's text nor turn it off, although `harness.SystemPrompt` already honoured the per-kind switch. `lcpp` is now listed with a new `prompt` delivery (no path; applied by definition, since the harness re-reads the saved state every turn), and its preview returns `harness.SystemPrompt` without the project layer. The rest of Decision 5 stands: nothing is written to disk for lcpp.
- Follow-ups: #951, #952, #953, #954, #973, #975
- The request is one sentence: **can our own harness — a process that talks to llama-server's API
  directly instead of driving a vendor CLI — be a session kind of Agent Fleet, and at what cost?**
- See also: [0015](0015-agent-managed-driver.md) (the managed driver contract this kind implements
  without a child process) / [0026](0026-kiro-agent-kind.md) (kiro — the most recent kind, the
  template for "what a kind touches") / [0071](0071-self-hosted-inference-engines.md) (the engine,
  its cold start, the gateway) / [0072](0072-engine-model-catalog.md) (the catalogue whose
  `context_tokens` is the fourth hop of the window's one-way trip) / [0079](0079-remote-engine-from-another-deployment.md)
  (borrowed engines, whose `engine_waking` this kind must not mistake for success) /
  [0084](0084-engine-indicator-and-tenant-gate.md) (the tenant gate the kind's availability rides on)

## Context

### Why this came up

The context-window accounting for the self-hosted llm engine has been fixed repeatedly and never
landed. The cause is structural, not a bug in any one fix: the window travels **one way over four
hops** — `store.EngineModel.ContextTokens` → the active set's `c` → the sidecar's preset →
llama-server's `--ctx-size` — and nothing comes back. The description is in our own code,
`workspace/agent/internal/agents/opencode/window.go:27-33`. Fill is guessed by
`usagex.WindowGuess` (`workspace/agent/internal/usagex/usage.go:75-89`), which reads a self-hosted
model id as an unknown non-Claude model and answers 200,000.

The reference that works is NousResearch/hermes-agent (Python, MIT): it owns llama-server as a
child process and talks to the OpenAI-compatible API directly. What makes it work is not a formula
but one line, `agent/conversation_loop.py:419-437` — right before compacting, holding the token
count it is about to send, it goes and widens the server's window. One process knows both the
server's window and the conversation's length, so it can write that line. **Its growth ladder is
not portable here**: their bounce is a local process restart in seconds; ours is an ECS task
replacement in minutes, on Tokyo GPUs that run dry even on-demand. We decide the window **once,
with headroom**, and never grow it.

### What llama-server offers (confirmed in its README)

`POST /v1/chat/completions/input_tokens` (the exact count before sending), `GET /props`
(`default_generation_settings.n_ctx` — the window that actually attached), `POST /v1/messages` and
`/v1/messages/count_tokens` (Anthropic-compatible), `POST /slots/{id}?action=save|restore`,
`POST /v1/chat/completions/control {reasoning_end}`, `--reasoning-budget N` /
`--no-reasoning-preserve` (preserve is the default — thinking accumulates in the history), and
`-fit` (default on; **it only moves arguments that were not set**: an explicit `-c` leaves the
window alone and spills weights to the CPU instead).

**llama-server's built-in MCP client (`--mcp-servers-config`) and `--tools` / `--agent` are
unusable here.** They run inside the GPU container; our tools must run in the Workspace with the
session's own credentials. Different box, so delegation is impossible in principle, and `/tools`
is documented as "Please do NOT use this endpoint in a downstream application". **The MCP client
is ours to write.**

### What the repository already has, measured

- The Go contract a kind implements: the read layer `Agent` (six methods,
  `workspace/agent/internal/agents/agents.go:141-161`) and the managed layer `Driver` /
  `ThreadHandle` (seven methods, `driver.go:132-165`). `Capabilities.ProcessModel` is a three-value
  enum: `shared-daemon` / `per-session-child` / `tui` (`driver.go:146`).
- Kinds are registered in `session.go:19-29` and `sessionx/agent.go:28-38`; **an unregistered kind
  is silently normalised to `claude`** (`agent.go:49`), not rejected. Managed drivers are the map
  at `sessionx/session_turn.go:31-37`. No kind today is managed-only: the create path only knows
  the refusal "this kind has no managed driver" (`session_handlers.go:649-668`), never the reverse.
- The engine gateway (`control-plane/engine_gateway.go`) has **no path allow-list**; `serve()`
  (`:467`) never looks at the path. What limits it is `/v1/` applied twice: the mux pattern
  `/engine/{key}/v1/{path...}` (`:211`) and `engineUpstreamPrefix` prepending `/v1/` again
  (`:1172`). So `/v1/chat/completions`, `/v1/models`, `/v1/messages` (named at `:1086`),
  `/v1/messages/count_tokens`, `/v1/chat/completions/input_tokens` and `/v1/chat/completions/control`
  pass; **`/props`, `/slots`, `/tokenize` do not** — they live at llama-server's root and `/v1/props`
  is a 404. Streaming responses get `stream_options.include_usage` injected (`:597`), and every
  request is the demand signal that buys the box (`:540`).
- The `af` MCP server is `dispatchMCPStdio(line []byte) []byte`
  (`workspace/agent/internal/mcpx/mcp_stdio.go:243`). **The first draft called it a pure switch over
  one JSON-RPC line and was wrong**: besides the process-global permission set (`parseStdioFlags`,
  `:131`) it reads the owning session, conversation, Chromium, peer, image and spawn state, writes
  progress and list-change notifications asynchronously through the process-wide stdout writer, and
  `tools/list` starts a once-only process-wide watcher (`:79-210`, `:479-544`). It is callable
  in-process only behind a request-scoped dispatch context that also owns notification output and
  the watcher's lifetime.
- There is no MCP *client* in Go. `mcpreg/probe.go` speaks `initialize` → `initialized` →
  `tools/list` over stdio and Streamable HTTP (`:332-344`, `:483-498`) and stops there; the only
  `tools/call` caller is an e2e test.
- Existing kinds weigh 2,100–5,950 non-test source lines each (agy 2,109 … codex 5,948).

## Decision

### Decision 1 — the kind is `lcpp`; `native`, `llama`, `llm`, `llamacpp`, `engine` and `rovo` are not available

`native` is the desktop Runtime adapter (`AF_RUNTIME=native`, docs/log/34 and 42) — a different
axis, but one that would share every log line and document with a kind of the same name. `llama` is
already a model-family key resolving to Meta (`workspace/agent/model_provider.go:68`), and a kind
that runs Qwen under the name `llama` lies to the member. `llm` is the engine key and `llamacpp` the
engine's provider id (`control-plane/engines.go:50`, `:81`); opencode's model ids are
`llamacpp/<model>`, so kind and provider would spell the same. `engine` is the box. `operator` is an
origin (`session.go:45-53`), `af` a reserved MCP server name (`mcpreg/def.go:55`), `rovo` the
reserved ninth kind of docs/log/74.

`lcpp` is the customary abbreviation of llama.cpp and says what the kind is: a harness that depends
on llama-server's API (`/props`, `/slots`, reasoning control), not on the model family.
`session.KindLcpp`, `.kind-lcpp`, `short: "lc"`, `launchSuffix: "-lc"` (free among
`""/-cx/-cu/-ag/-cp/-ki/-oc/-sh`). Label `llama.cpp`. No brand icon — the harness is ours — so a
codicon like shell/ssm; the tenth colour is fixed by rendering both themes before the build, as
docs/log/74 §8.2 did for the third blue.

### Decision 2 — `lcpp` is the first managed-only kind; there is no Terminal (CLI) route

There is nothing to put in a tmux pane. `BuildLaunch` returns an error, `POST /sessions` defaults
`driver` to `managed` for this kind, `POST /sessions/{name}/driver` refuses `tui` with 400, and the
Console gains one descriptor flag saying "no terminal route". **The first draft named three readers;
the Review found five** (`LaunchModal.tsx:776-803`, `StartModal.tsx:303-316`, quick launch in
`RepoRowConnected.tsx:178-184`, the driver-switch menu and action in `SessionMenu.tsx:179-190` /
`useSessionActions.tsx:262-287`) plus the server-side managed→TUI transition
(`session_driver.go:62-105`); the handoff modal needs no route label because it uses the generic
create path, which only has to select managed for this kind. A paneless session is not new —
managed sessions already are; what is new is that this one can never go back to a pane.

A REPL (`workspace-agent lcpp-tui`) would give a Terminal route. It would be a second UI for a kind
whose mirror already shows everything, so it is not built.

### Decision 3 — the harness writes the transcript; one record yields two representations

Every other kind reads a store the CLI writes. `lcpp` writes its own: `AgentDataDir()/lcpp/sessions/<sid>.jsonl`,
append-only, one record per user turn / assistant turn (text, reasoning, tool_calls) / tool result /
system note (compaction, model change) / usage. From one record the harness derives **the OpenAI
`messages` array it sends next turn** (the canonical history) and **`transcript.Turn` for the
mirror** (the only normalisation target — anything else loses sharing, marks and changed-files at
once). Reader and writer are the same code, so mirror parity is total by construction.

Append-only is kept by the writer: compaction **adds** a system note plus a summary and never deletes
earlier lines; the outgoing `messages` is built from the last compaction note onward. Past turns'
reasoning is dropped from the outgoing array (llama-server's `reasoning-preserve` default would
otherwise stack it) and kept in the file. Fork and fork-at cut this file at an anchor into a new
sid, the way claude does; there is no "this route cannot fork" case because there is one route.

### Decision 4 — the managed driver runs in-process: a fourth `ProcessModel`, no supervisor

`Resume(m)` returns a handle (goroutine and channels), not a child process. Nothing of the opencode
Supervisor skeleton (ensure / adopt / generation / drain) applies; what remains is the turn
goroutine's lifetime, settling a turn the Agent was holding when it restarted (`TurnUnknown` →
`Snapshot` reads the JSONL tail: closed on an assistant record = completed, open on a tool_call =
aborted), and a context cancel in `shutdown.go`. `Capabilities.ProcessModel` gains `"in-process"`;
`tuiMemoryCost` is empty. **The first draft assumed the fourth value could break a Console consumer;
the Review found none**: `ProcessModel` never crosses the Agent API and is only populated by the
managed drivers (`driver.go:142-157`). Adding the value breaks nothing, and equally drives no UI —
the terminal-route gate of Decision 2 is a descriptor flag, not this enum.

The seven handle methods: **Send** runs one loop; **Steer** queues a user message for the next tool
boundary (shown as `Queued`); **Interrupt** cancels the context, optionally after `POST
/v1/chat/completions/control {reasoning_end}` so a thinking model closes cleanly; **UpdateSettings**
applies model / effort (`reasoning_budget`) / mode (plan = write tools removed) from the next turn,
so `DynamicModel`, `DynamicEffort` and `DynamicMode` are all true (the llama-server router holds
several models under `--models-max`); **Respond** is the return value of the `ask_user` tool;
**Events** and **Snapshot** are plain.

State is not detected, it is emitted: the harness writes `status.Persist(sid, working|idle|question)`
itself and rides the generic `DriveState` path claude uses. One state is missing from the
vocabulary — **the box waking**, minutes long on the first turn. v1 shows it as `working` with a
"waiting for the engine (n s)" last-say line; a `waking` state changes Console vocabulary and is
deferred. The client must not read a streamed 200 as success before the first token arrives
(ADR 0079's flattened `engine_waking`).

### Decision 5 — the tools are ours, so approvals are real

Every existing kind's tool loop, built-in tools (read / write / edit / bash / glob / grep / ls),
permission model, output caps, cwd confinement, question and plan tools, system-prompt assembly and
compaction live **inside the CLI** and appear in no kind contract. For `lcpp` all of it is ours.
The one thing this buys that no kind has: **the executor is us, so an approval genuinely stops the
tool** — `Permissions: true` and `Caps.PermissionChoice: true` can be declared as measured
(docs/log/76's rule) rather than claimed. The instructions layer (fleet notes, user instructions,
the project's `AGENTS.md` / `CLAUDE.md`) is read by the harness into the system prompt in the
existing order fleet → user → project → rtk; `instrSupportedKinds` does not list `lcpp` because there
is no file to write. rtk is a wrapper in front of the bash tool's exec — no hook, no plugin, no
file. Skills are foreign entries only (SKILL.md read by injection, docs/log/50 §8).

Tool-call formatting depends on llama-server's chat template and differs by model family (the
JSON breaks differently under Qwen, GLM, Llama). **The kind supports one or two families**, named
in the guide, not "whatever the catalogue holds".

### Decision 6 — `af` tools in-process; external MCP through a client of our own; a kind that is known but never materialised

The 72 `af` tools do not go through MCP at all: the harness calls `dispatchMCPStdio` directly.
**The first draft said this needs only the process-global flags turned into a per-call option
struct, and was wrong** (Review): the dispatcher also depends on per-process session / conversation
/ Chromium / peer / image / spawn state, on the stdout writer for asynchronous notifications and on
a once-only watcher (`mcp_stdio.go:79-210`, `:479-544`). The in-process call is valid only after a
request-scoped dispatch context owns those too; until then, and as the fallback if that refactor is
refused, `af` tools go over loopback HTTP like every other CLI's do. Tool names and descriptions
stay as they are either way, so the per-session description cost is unchanged.

External servers (tenant-distributed, project, member-registered) get a real client: stdio and
Streamable HTTP, both the 2026-07-28 stateless convention and the 2025-06-18 `initialize` one
(symmetric with what our own server accepts), `tools/call`, `notifications/tools/list_changed`,
per-server lifetime (a stdio child dies with the session) and the per-kind timeout. `mcpreg/probe.go`
is the seed.

The registry is read in memory. `lcpp` joins `mcpreg.knownKinds` (so a member can enable a server
for it) but not `MaterializedKinds` (there is no file to write) — the first kind in that state.
Its project-scope spelling does not exist; it reads other kinds' `.mcp.json` through `mcpproj` and is
not a copy target.

### Decision 7 — the window: one read-only pass-through on the CP, the exact count before every send, one-shot compaction

- **Knowing the window.** `GET /props` is the truth and cannot pass today's gateway. Add
  `GET /engine/{key}/props` to the CP: read-only, same session token, no `/v1/` prefix, about a
  hundred lines. This is **the return trip the four hops never had**, and it is not kind-specific:
  it serves P0 and P1 as well, and lets `syncEngineProviders` (`workspace/agent/engines.go:287`)
  overwrite `limit.context` with the real `n_ctx` while the box is awake, which fixes the opencode
  route too.
- **Knowing the fill.** `POST /v1/chat/completions/input_tokens` with the exact `messages` about to
  go: the count includes the chat template. It passes the gateway's model check and, being demand,
  wakes a sleeping box.
- **Deciding.** `(input_tokens + reserved output) > window × threshold` → one summary turn. The window
  is `/props` when reachable, else the catalogue's `context_tokens`. With an exact input count, an
  error in the window shifts compaction a little early or late; it cannot reproduce "25k shown as
  13% full while compacting every turn".
- **No growth ladder** (Context).

### Decision 8 — usage is exact and the kind never calls `WindowGuess`

llama-server's `usage` is exact and arrives on streams too. `lcpp` enters `usageMeasuredForKind`'s
**exact** set — the first self-hosted route to do so on its own numbers — and writes
`LiveInfo.Context` with `WindowSource="recorded"`. The engine's GPU-time usage already reaches the
Agent (`control-plane/engine_usage.go:365` → `workspace/agent/engines.go:788`); the catalogue's
`llamacpp` provider row says "billed by GPU time, token price 0" so the same tokens are not counted
twice.

### Decision 9 — staged: the CP pass-through first, then P1 as a kind-independent core, then P2 only on a passing measurement

- **Stage 0 — Decision 7's pass-through** (half a day). Required by every option; no reason not to.
- **Stage 1 — P1**: an `internal/harness`-shaped package holding the LLM client, the tool loop and
  tools, the MCP client and the context management, used from chatx's `ChatProvider`
  (`chat_providers.go:44, 70, 110, 149`). This is where "does coding work actually run on the
  self-hosted engine, and under which families do tool calls stay intact" gets measured on hardware.
- **Stage 2 — P2**: the kind wiring, the driver, the transcript writer, usage, tests, guide — wrapping
  the same core. Entered only if Stage 1 passes: (a) a 20-turn real task completes on the chosen
  family, (b) members accept the wake and re-prefill fixed costs, (c) fewer incidents than the
  opencode route are plausible.

If the motive is the window alone, **stop after Stage 0**. If self-hosted use stays occasional
single questions, stop after P0 (a `Send`-only provider, one to two days).

### Decision 10 — nothing to pin, install, log in to or watch for drift; the contract test moves to the engine

No Dockerfile ARG, no `versions.json` row, no `env_tool_versions` row, no cli-drift or release
watcher, no login routes on either `routes.go`, no connection card beyond "a chat engine is in the
catalogue, warm or not, default model", no `fs.go` deny-list entry (the engine token stays in
memory, fetched through the same func-var seam as `opencode.EngineEnv`). The one drift axis that
remains is llama-server's own API and tool-call output, which move with llama.cpp's version in the
engine image: a contract test against a real engine, opt-in like the live tests, replaces the TUI
string-contract tests.

## Alternatives rejected

- **Use llama-server's MCP client / `--tools` / `--agent`.** Wrong box (Context). Not a cost saving,
  an impossibility.
- **Port hermes-agent's growth ladder.** A bounce is minutes here and the GPU may not come back.
- **A Terminal route through a REPL.** A second UI for a kind the mirror covers (Decision 2).
- **Name it `native` / `llama` / `llm` / `llamacpp` / `engine`.** Decision 1.
- **A kind for the window's sake.** Stage 0 alone gives the return trip; the kind adds nothing to
  that. The kind is justified only by wanting sessions on the self-hosted engine that do not pass
  through opencode.
- **Go straight to P2.** More than half the cost is the agent core, which cannot be judged until it
  runs on the chosen family; P2's own increment (12–14 session-days) would be spent before knowing.
- **Read the registry by materialising a file for `lcpp`.** There is no reader for it; a file
  nobody reads is a drift source.

## Consequences

- Six firsts, each with a design cost named above: managed-only kind; transcript writer; in-process
  `ProcessModel`; tools executed by us; known-but-not-materialised MCP kind; exact usage on a
  self-hosted route.
- Fixed costs a member will feel and the guide must state: the box waking (minutes, first turn) and
  re-prefill of the whole history every turn once the box is replaced (tens of seconds at 30B / 30k;
  `/slots` save/restore cannot cross boxes and does not pass the gateway anyway). Neither is worse
  than the opencode route; both are the engine's, not the kind's.
- The estimate is more likely to be exceeded than undercut on its two largest items: the Review
  finds E (tools) likely above 3,000 lines and F (MCP client) above 1,200, because the request-scoped
  dispatch refactor above lands in F and the smallest complete kind is already 2,109 lines. The ranges
  stand; the direction is recorded.
- The estimate (details and the per-item table in docs/log/99 §8): **22–27 session-days, roughly
  9,000–13,000 lines with tests**, one lane ≈ 5 weeks, three lanes ≈ 2–3 weeks. Of that, the core
  shared with P1 (LLM client, loop and tools, MCP client, context) is 12–15 days; **P2's own
  increment is 12–14 days**. P0 is 1–2 days; P1 is 10–13.
- What a kind no longer needs to be: pinned, installed, logged in, string-contract-tested. What it
  newly depends on: the engine image's llama.cpp version.

## Phases

| Phase | Content | Gate to the next |
|---|---|---|
| 0 | `GET /engine/{key}/props` on the CP; `syncEngineProviders` overwrites `limit.context` while awake | none — ship |
| 1 | P1: `internal/harness` core + chatx provider; family chosen; hardware measurement | Decision 9's (a)(b)(c) |
| 2 | P2: kind wiring, driver, transcript writer, contract test, usage, Console opening, guide, this
  ADR to *adopted*. **Complete** — PR #816 (kind vessel, no-terminal-route gate), #818 (transcript
  store), #821 (storage location reconsidered, write-handle reuse), #823 (qwen3-coder settled),
  #824 (Console wiring), #825 (managed driver), #826 (real-engine contract test), #829 (Decision
  8's exact usage, Console opening, the MCP kind allowlist — details under "Phase 2 implementation
  record") | — |

## Open questions (answer before Phase 1)

1. Which one or two model families, and whether llama-server's `tool_calls` stay well-formed JSON
   on them across a 20-turn task.
2. Whether the llama.cpp version baked in the engine image actually has
   `/v1/chat/completions/input_tokens` and `/control` (confirmed in the README; an older build may
   lack them, which changes Decision 7).
3. Whether `dispatchMCPStdio`'s globals can become per-call without touching the 72 tool bodies; if
   not, `af` tools go over loopback HTTP like everything else. → closed in Review.
4. Where the Console reads `Capabilities.ProcessModel` (what the fourth value breaks). → closed in
   Review.
5. Where the "no terminal route" flag has to be read (launch modal, driver switch, handoff modal).
   → closed in Review.

## Sources checked (2026-09-19, `951bb402`)

`workspace/agent/internal/agents/{agents.go,driver.go}` · `workspace/agent/internal/sessionx/{agent.go,session_turn.go,session_driver.go,session_handlers.go}` ·
`workspace/agent/internal/mcpx/mcp_stdio.go` · `workspace/agent/internal/mcpreg/{def.go,materialize.go,probe.go}` ·
`workspace/agent/internal/chatx/chat_providers.go` · `workspace/agent/internal/agents/opencode/window.go` ·
`workspace/agent/internal/usagex/usage.go` · `workspace/agent/{engines.go,agent_models.go,agent_instructions.go,agent_rtk.go,usage_fold.go,model_provider.go}` ·
`control-plane/engine_gateway.go` · `control-plane/internal/mcpsrv/{mcp.go,mcp_server.go}` · `console/src/agents/registry.ts` ·
`console/src/lib/agentModels.ts` · `docs/log/{32,36,40,43,74}-*-agent-kind.md` · `docs/log/34-native-runtime.md`.

## Review (2026-09-19, before Phase 0)

### Confirmed

- The gateway has no path allow-list in `serve`, but the only registered route is
  `/engine/{key}/v1/{path...}` and a local llama.cpp target is built as the engine URL plus
  `/v1/` plus that captured path (`control-plane/engine_gateway.go:211,467-583,1102-1117,1169-1177`).
  A borrowed engine substitutes the far gateway's `base_url`, not the llama-server root
  (`control-plane/engine_gateway.go:1094-1117`). Therefore `/props` and `/slots` have no escape
  hatch; Decision 7 and Stage 0 still stand.
  Correction (2026-12-24, #6914): there was one. An encoded dot-dot segment reached the captured
  path, so an upstream that normalizes paths served `/slots`. The gateway now refuses such paths
  (`enginePathSafe`), which is what makes the conclusion above hold.
- Unknown kinds still normalize to Claude (`workspace/agent/internal/sessionx/agent.go:25-53`), and
  the exact usage set is still only Claude, Codex and OpenCode
  (`workspace/agent/usage_fold.go:201-212`). `ProcessModel` still documents exactly
  `shared-daemon`, `per-session-child` and `tui` (`workspace/agent/internal/agents/driver.go:142-157`).
- Recounting non-test Go source under `internal/agents/<kind>` gives agy 2,109, cursor 2,753,
  copilot 2,892, kiro 2,896, opencode 5,171, claude 5,853 and codex 5,948 lines. The scale used by
  docs/log/99 §8 is reproducible.
- The non-test `"kiro"` inventory found no omitted kind branch in handoff, spawn, shared-view or
  fork-at: those paths are capability/registry/generic paths (`workspace/agent/internal/sessionx/session_handlers.go:482-529,1002-1103`,
  `workspace/agent/internal/sessionx/session_spawn.go:294-363`,
  `control-plane/session_share.go:645-670`). Scheduled launch is already in the table
  (`control-plane/scheduler_wake.go:278-285`). Name searches found no existing `lcpp`, `lc`, `-lc`,
  `KindLcpp` or `kind-lcpp` outside this proposal, and after `git fetch origin`, neither ADR 0093
  nor docs/log 99 exists on `origin/develop`.

### Broken assumptions

- `dispatchMCPStdio` is not a pure one-line-in/one-line-out switch. Besides the permission globals
  set by `parseStdioFlags`, it reads the owning session, conversation, Chromium, peer, image and
  fleet-spawn process state; `tools/list` starts a process-wide once-only watcher, and progress or
  list-change notifications write asynchronously through the process-wide stdout writer
  (`workspace/agent/internal/mcpx/mcp_stdio.go:79-123,125-210,243-297,385-416,479-544,2252-2518,3236-3277`).
  Decision 6's direct in-process call is valid only after a request-scoped dispatch context also
  owns notification output and watcher lifetime. Merely replacing `parseStdioFlags` with an option
  struct is insufficient; loopback remains the fallback.
- `Capabilities.ProcessModel` is not serialized to or read by Console at all; it is currently only
  populated by managed drivers (`workspace/agent/internal/agents/driver.go:142-157`,
  `workspace/agent/internal/agents/{codex,opencode,kiro,cursor,copilot}/driver.go`). Adding
  `in-process` breaks no Console consumer today. If it is intended to control UI, a wire field and
  a consumer are additional work; `tuiMemoryCost` is unrelated descriptor data
  (`console/src/agents/registry.ts:123-127`).
- The §3 table omits the report reconciler from its implementation checklist. Its two-tick settle
  rule exists for polling TUIs (`workspace/agent/internal/chatx/chat_report_reconcile.go:45-54`);
  `lcpp` must emit the ordinary turn-end marker as §4.8 says. This is a verification/test point,
  not a new kind-name branch. No other omission was found in the requested handoff, spawn,
  scheduled-launch, shared-view and fork-at paths.
- Estimate E is more likely to exceed 3,000 source lines: it combines a confined filesystem
  editor, shell cancellation, output/binary limits, approval policy, planning/question state and a
  parallel tool loop, while the smallest complete existing kind is already 2,109 non-test lines.
  Estimate F is also biased upward beyond 1,200 lines because it includes two transports, two MCP
  protocol eras, reconnect/lifetime/notifications, and the request-scoped refactor above rather
  than only extending the probe (`workspace/agent/internal/mcpreg/probe.go:332-344,483-498`). The
  review does not replace the estimates; it records that both ranges have more upside than downside.

### Answered

- Questions 1 and 2 remain hardware checks: model-family tool-call integrity and the endpoints in
  the baked llama.cpp image cannot be established from this tree.
- Question 3: no, not by changing the flag globals alone. The in-process route needs the wider
  request-scoped boundary listed above; otherwise use loopback
  (`workspace/agent/internal/mcpx/mcp_stdio.go:125-210,479-544`).
- Question 4: nowhere in Console today; `ProcessModel` does not cross the Agent API
  (`workspace/agent/internal/agents/driver.go:142-157`).
- Question 5: the new terminal-route capability must gate both launch forms
  (`console/src/features/repos/LaunchModal.tsx:776-803`, `console/src/features/repos/StartModal.tsx:303-316`),
  quick launch (`console/src/features/repos/RepoRowConnected.tsx:178-184`), the driver-switch menu
  and action (`console/src/features/sessions/SessionMenu.tsx:179-190`,
  `console/src/features/sessions/useSessionActions.tsx:262-287`), and the server-side managed-to-TUI
  transition (`workspace/agent/internal/sessionx/session_driver.go:62-105`). Handoff uses the same
  generic create path and therefore needs the target kind to select managed, not a separate route
  label (`console/src/features/sessions/HandoffModal.tsx:75-84,119-130`).

## Implementation record for phases 0 and 1 (2026-09-20)

Phases 0 and 1 are on develop (#761 and #767 for phase 0 and its follow-up; #762, #764, #766 and #770
for phase 1's segments D/F/E/G). **No decision text changed.** What follows records what the
implementation and the live runs added to those decisions, and what they overturned.

### Two premises that turned out to be wrong

- 🔴 **Decision 6's "the `af` tools run over loopback HTTP, the same as every other CLI" is wrong in
  its second half.** `mcpreg/builtin.go:45-50`'s `BuiltinAF` is a **stdio** ServerDef
  (`runArgs: ["mcp-stdio", "--self-report", "--chromium-attach"]`), and the Agent has no HTTP MCP
  entry point at all. **Every other CLI reaches af over stdio too.** "The same as every other CLI"
  was the right intent; only the stated mechanism was wrong. #764 connects through the existing
  stdio ServerDef with its generic client, so `internal/mcpc` holds no af-specific code. The Review's
  conclusion — that calling `dispatchMCPStdio` in-process is out of scope — still stands.
- 🔴 **Decision 7's "`/props` reports the window the engine actually started with" does not hold in
  router mode.** Measured live (#770): `GET /engine/llm/props` answers 200 with `role: "router"`,
  `model_path: "none"` and `default_generation_settings.n_ctx = 0`. A llama-server holding several
  models at once (`--models-max`) describes the ROUTER there, not a loaded model. The real number is
  in `{engine}/v1/models`'s `data[].meta.n_ctx`. #767 closes this while keeping phase 0's own gate
  (records no demand, wakes nothing): only when `n_ctx == 0` does `props()` read `/v1/models` itself
  and add one key. **Reading `/v1/models` through the gateway's ordinary route is not an option** —
  `serve()` records demand (`engine_gateway.go:540`) and calls `ensureReady` (`:1018`), which buys a
  GPU box to answer a question about a window.

### One condition the decisions did not state

- 🔴 **A BORROWED row (ADR 0079) needs the same change on the LENDING deployment.** A borrowed row's
  `/props` goes to the path the far side declared in its token answer — the far deployment's own
  `/engine/{key}/props`. A lending Control Plane that predates this answers Go's stock
  `404 page not found` (observed on 2026-09-19; cleared when sandbox was redeployed). #767
  deliberately never augments a borrowed row locally: reading the far side's `/v1/models` would go
  through the far `serve()`, i.e. **buy a GPU box on the lending deployment**. So the borrowing side
  can only read the real value once the lender ships the same change.

### Measurements

| Item | Measured | Note |
|---|---|---|
| Unresolved question 2: `/v1/chat/completions/input_tokens` | **Exists.** `{"input_tokens":61,...}`, matching the same request's `prompt_tokens` | 🔴 The field is **`input_tokens`**, not the README's `tokens`/`n_tokens` |
| Unresolved question 2: `/v1/chat/completions/control` | **Exists.** Wants a `model` and an in-flight completion id | `Interrupt` is phase 2, so it is not in the public API |
| Unresolved question 1: family | **Qwen3** (`qwen3.8-27b-uncensored-q4_k_m`): 16 round trips across 2 projects, `tool_calls` valid JSON on every turn, no mangled names, no swapped arguments even with 4 parallel calls | ⚠️ **One family, few runs.** Other families were left unmeasured to avoid evicting the shared GPU box (`role: router`, `max_instances: 1`) |
| Window | Real value 262144, **exactly matching** the catalogue's declared 262144 | See below |
| Wake (true cold start) | **4–5 minutes** (buying the box plus syncing the model); `engine_waking` retried correctly across it | Phase 1-D's 34.8 s was a box already warming. The decision text's "minutes" was right |
| Compaction | `input_tokens` climbed 93→663 and fired at the threshold for real; full went 29→30 entries, i.e. **nothing past was dropped** | Run with the window forced to 900: filling the real 262144 only burns shared GPU, and what is under test is the threshold arithmetic and the wire shape |

🔴 **An honest note about the motivation.** The real window and the declared one agreed. This ADR's
motivating defect — the window travelling one way through four hops and drifting — **did not show up
as actual harm in this one sample**. That does not make phase 0 pointless (having no way to check was
itself the problem), but the strength of the motivation should be marked down to match the evidence.

### What only a live engine found

Three defects survived every scripted-client test and appeared only against the real engine. They are
recorded as a worked example of decision 5's consequence: part of this kind's cost is that **we own
this class of problem** once we are the executor.

- The send right after compaction was rejected by Qwen's chat template in two places: folding the
  still-unanswered user turn into the summary left the send ending on a system message
  (`No user query found in messages`), and the summary rode as a SECOND system message mid-list
  (`System message must be at the beginning`).
- chatx's P0 provider dropped the last stored history entry unconditionally. Only 2 of `prov.Send`'s
  6 call sites satisfy the premise it assumed; compaction and a report auto-turn silently lost the
  very turn being summarised. **`lcpp` is the first provider that assembles history itself**, which
  is why the problem appears here and nowhere else.

### Deliberately left outside phase 1

- **`chat_providers_lcpp.go` (the P0 provider) is not wired to E/F/G.** Putting the P0 provider behind
  the tool loop changes how assistant chat behaves, which is a product decision beyond phase 1.
- ⚠️ **Summary QUALITY is model-dependent.** This quantised 27B sometimes produced a thin summary —
  once it echoed the upcoming turn's own question instead of summarising. The mechanics
  (append-only, a single leading system message, a trailing user turn, real token counts) all held,
  so this is not a harness defect. It is material for choosing a family in phase 2.
- The approval gate's zero value is **fail-closed** (`Runtime.Approve == nil` declines every `Mutates`
  call); unattended execution passes `AutoApprove` explicitly. Decision 5's "approval really does stop
  a tool" is implemented so that forgetting to wire it fails loudly rather than passing silently.

## Decision 9's gate judgment (2026-09-20)

Once Phase 1's live measurements had accumulated, the user judged Decision 9's (a)(b)(c). The full
list of all 14 live runs is `docs/log/99-lcpp-agent-kind.md` §14 (extending §12.5's six). Runs are
numbered #1–#14 (#5 has two runs, with and without a parallel-call instruction) — the same counting
convention §12.5 already used for "six live runs"; the numbered rows total 14, and counting #5's two
runs the total is 15.

- **(a) Does a 20-turn-class real task complete? — Pass.** Four checkpoints across **three families**
  (Qwen3, GPT-OSS, Gemma) passed (#1, #2, #6, #7, #8, #12, #13) — more than the "one or two families"
  the ADR asked for. ⚠️ But **turn count for the same task varies by more than 2× across families**
  (29 turns for #2 vs. 95 for #7) — the difference is cost, not correctness.
- **(b) Do members accept the wake and re-prefill fixed costs? — Accepted, better than expected.**
  🔴 Measurement showed **swapping models does not require swapping boxes** (`engine_waking` fired 0
  times across #7–#13). Only the first purchase is expensive; true cold start stays within 3.5–5
  minutes. §12.5's measurements include one case, #5' (the no-parallel-instruction run)'s cold start,
  hitting **302.33 seconds** and `context deadline exceeded`. The wake-wait cap is **900 seconds** (`docs/log/99` §4.2's
  `errEngineWaking` — a wake-timeout constant, not something Decision 4 states). ⚠️ Whether a hold
  actually exceeded that 900-second cap is a claim from the handoff, not something confirmed against
  the raw logs under `$HOME/lcpp-live/` — not asserted here.
- **(c) Are fewer incidents than the opencode route plausible? — Judged passed. There are 8 defects
  only a live engine found.** (Added 2026-09-21: the breakdown surfaced from prior session `sfbkvkc`'s
  first-hand account. An earlier draft here said "the remaining 4 cannot be identified" — that was not
  wrong, just unconfirmed at the time; the breakdown below is what was missing.) 🔴 **This "8" is not a
  count grounded in this ADR alone — it comes from three separate layers.** Flattening it into a plain
  list loses which layer each item came from, so it is written layer by layer.

  **Group A (the 3 this ADR already names under "What only a live engine found", Phase 1's early
  half)**: (1) the send right after compaction was rejected by Qwen's chat template
  (`No user query found in messages`) / (2) same (`System message must be at the beginning`) / (3)
  chatx's P0 provider dropped the last stored history entry unconditionally (only 2 of `prov.Send`'s 6
  call sites satisfy the premise it assumed).

  **Group B (2 items the handoff from an earlier session, `srx5cky`, added to A when it counted "5".
  The PRs are real, but neither item is in this ADR's "What only a live engine found" list)**: (4) a
  parallel-edit read-modify-write race (PR #774, commit `2d8eedcf`) / (5) `/props` describes the
  router itself and reports no window (`role: "router"` / `model_path: "none"` / `n_ctx = 0`; closed
  by PR #767). 🔴 **(5) is written under this ADR's existing "Two premises that turned out to be
  wrong" section, not under "What only a live engine found"** — a positional fact worth stating
  plainly.

  **Group C (3 items measured by prior session `sfbkvkc`)**: (6) the tool loop had no repeat
  detection, so §14 #3's `todo_write` ran 72 turns in a row (turns 50–121) and nothing stopped it (→
  PR #794) / (7) `Run` had no context management at all, so §14 #9 hit real-window overflow (`request
  (32772 tokens) exceeds the available context size (32768 tokens)`) — `loop.go` had zero windowing
  and zero compaction (→ PR #811's motivation) / (8) PR #811's first draft's compaction thrashing (the
  same model at the same window went from 59 turns to past 353, with 86 compactions in task-1 alone;
  §14 #10). This (8) is the #811 item recorded under "What only a live engine found (continued)"
  below.

  **What does not count toward the 8** (recorded so the next person who recounts this does not repeat
  the question): the mismatch between `manuallive`'s retry logic and `EngineError.Retryable()`
  (`113a894e`) was a **test-scaffolding fix**, not counted as a product defect. The approval gate
  defaulting to fail-open (`aeb924f0`) is likewise not counted. 🔴 **Repeat detection firing zero times
  on hardware (debt item 2) is not among the 8** — that is not "a defect discovered" but "(6)'s fix
  failing to catch the actual failure", counted separately as an **insufficient fix**. **A case could
  be made for counting it as a ninth, but the prior session did not count it that way** (recorded with
  that session's explicit permission to state both views).

  All of the above are worked examples of Decision 5's consequence (the executor is us, so we own this
  class of problem). **The last of the 8 ((8), #811) was of a kind no test can find in principle:
  every scripted-client unit test stayed green, the original symptom is genuinely fixed on the real
  engine, and it is still six times slower in practice.** It is recorded continuing the section below.

### What only a live engine found (continued, added 2026-09-20)

Following the three defects recorded above under "Implementation record for phases 0 and 1" (two
chat-template rejections right after compaction, and the P0 provider dropping history), one more
surfaced in Phase 1's second half, around PR #811.

- **PR #811's first draft (#10) ran past 353 turns without completing** (86 compactions in task-1
  alone). Every scripted-client unit test stayed green; the symptom appeared only against the real
  engine. #811's final version (#11–#13), which keeps recent round trips raw instead of compacting
  them away, then stopped explicitly with `ErrCompactionThrashing` at window 3500 (#11, 139 turns) as
  designed; widening the window to 8000 let compaction fire correctly twice with an accurate recall
  (#12); and at window 24000 compaction was not needed at all (#13, zero compactions). **The practical
  conclusion is not "fixed" but "window 3500 is effectively too narrow for #811's harness"** — judging
  the fix's effect required re-measuring at a wider window, and this class of performance behavior is
  invisible to tests in principle.

## Debt carried into Phase 2 (2026-09-20, all 9 items, all confirmed by measurement)

Debt confirmed by measurement during Phase 1 but not fixed within Phase 1's scope. Items 1 and 2 are
certain to be hit by Phase 2's own work.

1. **The synthetic `continuationPrompt` user turn survives in `Result.Messages`**
   (`workspace/agent/internal/harness/loop.go:77`'s constant, `:320`, `:329-335`). When a compaction
   boundary lands on a tool result, the harness manufactures a `"Continue with the task."` user turn
   and it stays in the record. 🔴 **Phase 2's transcript renderer must not draw this as something the
   member said.** It is identifiable by one constant.
2. **Repeat detection (PR #794, `workspace/agent/internal/harness/repeat.go`) did not catch coder's
   actual failure.** It fired zero times on hardware. The same tool name repeated six times in a row,
   but **the arguments changed every time**, so the `name+args` match never triggered. What `repeat.go`
   itself documents as a known limitation happened for real.
3. 🟢 **Resolved (2026-09-21, §14 #15/#16).** The earlier note that `qwen3-coder-30b-a3b` had never been
   measured on the final #811 harness no longer holds. Each of the three earlier measurements had
   landed on a different harness version (the run order and harness versions were pinned down in
   `docs/log/99` §14's 2026-09-20 correction): **§14 #3 = a 72-turn loop on the Phase 1 harness**;
   **§14 #9 = real-window overflow on the Phase 1 harness** (the underlying defect, `Run` never
   receiving the window, is fixed by 52bbda2d and 570d5042); **§14 #14 = 434-turn non-convergence on
   #811's first draft** (that draft carries the same compaction-thrashing defect as §14 #10, so it is
   confounded and is not evidence about the model itself). **New measurements on the final #811
   harness (570d5042 and later, today's develop): §14 #15 (window 3500) and #16 (window 8000).**
   Window 3500 stops on `ErrCompactionThrashing` exactly as designed (task-0 itself finishes cleanly
   in 40 turns); window 8000 PASSes in 164 turns — the same shape as gemma-4's §14 #11→#12, backing
   up §14's conclusion that window 3500 is too narrow for the #811 harness on a second model family.
   None of the three earlier failures were the model's own disqualifying trait; they were each a
   harness-version problem at the time. ⚠️ **But passing is only a correctness claim — the cost is
   separately bad.** 164 turns is 2.6x gemma-4's 63 turns at the SAME window (§14 #12), and 5.5x
   qwen3.8's 29-30 turns at a different window (§14 #1/#2) — the single most extreme point on the
   "families differ by more than 2x = a cost gap, not a correctness gap" axis decision 9's gate (a)
   already names. Details (including how `compacted_at_turn=0` was traced back to a test-harness
   turn-counting artifact rather than a real zero-turn compaction) are in `docs/log/99` §14's
   2026-09-21 addendum.
4. **Llama 3.1 has no exit on this engine build.** `common/chat.cpp` has no Llama-specific parser, so
   it falls to the differential autoparser. The role-wide `--jinja` always wins (the overlay in
   `tools/server/server-models.cpp:548-551`; there is no reserved key like `LLAMA_ARG_JINJA`), which
   also blocks the escape route of a per-model argument into the legacy path (already documented in
   §12.4; the debt table just points there).
5. **`control-plane/engine_gguf.go` cannot size KV for non-uniform `layer_types`.** GPT-OSS, gemma-4
   and LFM2.5 all have this shape, and **enabling them is rejected with 409** ("cannot be sized (no
   attention geometry)"). The prior session got past it by declaring the per-layer-computed real
   number as `vram_mib` (GPT-OSS 14500 / gemma-4 9800). **This is worth fixing on its own** (not part
   of Phase 2's body of work). 🔴 **Primary source** (from prior session `sfbkvkc`'s hands-on work on
   the sandbox; recorded nowhere else): the real error comes from sandbox's `PUT
   /api/admin/engines/llm/models/{id}`, error code `engine_vram_confirm`, body "wants a KV cache that
   cannot be sized (no attention geometry) on top of 11548 MiB of weights". The workaround is to put
   the per-layer-computed real number as `vram_mib` in that same PUT's body.
6. **`chat_template` appears in neither `/props` nor `/v1/models`** (measured). There is no way to
   confirm the template baked into a GGUF from the deployment side. Already noted in
   `docs/log/99` §12.5; the debt table just restates it as "unresolved going into Phase 2".
7. **The engine image only became pinnable in PR #803 — nobody has pinned it yet.** Sandbox still
   runs a floating tag. Tool-call parsing lives entirely on the engine side, so behavior changes with
   the version. The measured version was `b10830-465e49b9c`, readable from `/props`'s `build_info`
   **without waking the box** (§12.3).
8. **`InputTokens` is called on every iteration of the tool loop.** It is cheap (no generation), but
   it doubles round trips. The doc still leaves room to only measure it when close to the threshold.
9. **In run order, §14 #14 onward carries PR #811's in-tool-loop compaction.** The ten runs before it
   (#1–#9 and #5') only compact at task boundaries. §14 #14 and #10 are further #811's **first draft**;
   #11–#13 are the **final** one — the numbered order (#9 → #14) does not match run order (#14 in fact
   ran before #10–#13), the same fact pinned down in `docs/log/99` §14's 2026-09-20 correction. As
   debt, the caution is: **do not naively compare `compacted_at_turn` across a harness-version
   boundary going forward.**

## Phase 2 implementation record (2026-09-21)

Phase 2 is on develop (#816, #818, #821, #823, #824, #825, #826, #829). #829 brought Decision 8's
exact usage, Console opening and the MCP kind allowlist. **No decision text changed.** What
follows records what the implementation and the live runs added to those decisions, and what they
changed — the same format as the phase 0/1 implementation record.

### Four things the implementation changed against the decision text

- 🔴 **Decision 4 says `DynamicModel`, `DynamicEffort` and `DynamicMode` are "all true", but
  `DynamicEffort` is false.** The only two things `UpdateSettings` actually changes for the next
  `runTurn` are the model (the string passed to `newHarnessClient`) and the mode (`rt.Plan`), both
  exercised by `driver_test.go`. `reasoning_budget` has only ever been confirmed as llama-server's
  **launch flag** (ADR 0093's own Context section); no per-request field for it was confirmed live —
  claiming an unverified cap is exactly what docs/log/76 forbids, so it stayed false
  (`workspace/agent/internal/agents/lcpp/driver.go:44-59`).
- 🔴 **Decision 5 says `Permissions: true` and `PermissionChoice: true` "can be declared as measured",
  but `Permissions` is false.** A grep confirms **no kind sets this field at all** — the wire
  vocabulary itself does not exist. Approval is implemented the same way kiro's ACP
  `session/request_permission` is: by reusing the existing `Questions` Interaction kind rather than a
  dedicated "approval" one (`driver.go:57-59`'s `approve()`). `PermissionChoice` stays true
  (`agent.go:36-49`).
- 🔴 **Decision 4's Steer, "queues a user message for the next tool boundary", was simplified to
  "queued as the next top-level turn".** `harness.Run` is one blocking call with no hook to inject a
  message mid-tool-loop — the same simplification kiro/copilot/cursor already make for the same
  reason, approximating "the next tool boundary" as "as soon as the currently running `Run` call
  returns" (`driver.go:44-48`, `threadHandle.Steer` → `accept`).
- 🔴 **Decision 3's storage location is `AgentStateDir`, not `AgentDataDir`** (#821, `store.go:86-97`).
  This store was, from the start, exactly the shape `paths.AgentStateDir`'s own doc comment draws the
  line around — "anything keyed by session name or sid belongs on this side" — and ADR 0087 decision
  4's implementation section repeats the same rule almost verbatim. The mismatch's cause was simply
  that nothing had ever checked the two doc comments against each other, not malice or a design call.
  **A real gap closed as a side effect**: `AgentStateDir` was already in the Console file browser's
  denylist (`fs.go`'s `fsDeny`), where `AgentDataDir` was not, so a raw conversation transcript
  (including tool results and reasoning) was previously servable through the file browser. **The write
  method was fixed in the same PR**: the implementation that paid `MkdirAll`→`OpenFile`→`Write`→`Close`
  on every single record now reuses a cached handle, measured with `strace -c` at roughly 4.09 → 1.10
  syscalls per record (steady state is a single write) (`docs/log/99` §15.2). The judgement **not to
  move it onto EFS** (contrasted with claude's own transcript) rests on `AgentStateDir` and
  `AgentDataDir` both resolving under the same home (EBS, single-AZ) volume, and claude's EFS choice
  (`CLAUDE_CONFIG_DIR`) being a deliberate design documented by ADR 0045 decision 3-6 and ADR 0087 —
  "so that losing home does not also lose login credentials" — a rationale that does not apply to
  `lcpp` (`docs/log/99` §15.1.1).

### What implementing Decision 8 found (PR #829)

- 🔴 **A missing half of the wire.** `session.ContextUsage` (the Go side) had no `Window`/
  `WindowSource` fields, even though the TS side's `SessionContextUsage` **already declared both**
  and the Go side had simply never filled them
  (`workspace/agent/internal/session/session.go`). Not a hardware defect — **a type-definition
  asymmetry found only by actually implementing Decision 8** — recorded as something the
  implementation found, not something only a live engine found. `Window int` and
  `WindowSource string` were added on the Go side and `wire.golden` updated.
- **The implementation of Decision 8 itself matches the decision text.** `usage_fold.go`'s
  `usageMeasuredForKind` adds `KindLcpp` to `exact`, the store's `Record` gained `Window`, and
  `AppendUsage(u, window)` was extended — `window` is simply the `harness.EngineWindow` value the
  driver's `runTurn` already called for its own purposes; no new engine call. `WireLive` builds
  `li.Context` from `Store.LastUsage()` (a disk read only) and names `WindowSource="recorded"`
  only when `window>0` — left empty rather than impersonating `WindowGuess` when unresolved.
- 🔴 **The double-counting guard landed, but raw token duplication remains.** `usage_price.go`'s
  `usagePriceOf` gained an early return for `kind == KindLcpp` that always answers `price=0`,
  `src="gpu-billed"` (it never consults the catalog or the builtin table, so a self-hosted model
  name colliding with a real one never picks up that provider's price). This means **there is no
  double-counted cost**. Raw **token counts**, however, still appear in both the `feature=session`
  row and the `feature=engine.llm` row, and duplicate under a `by=kind` aggregation. 🔴 **This is
  not a problem `lcpp` created** — `handleEngineUsage`
  (`workspace/agent/engines.go:1098-1116`)'s `Kind` is resolved from the session via
  `engineSessionKind(req.Session)`, so **the same thing already happens whenever opencode uses a
  self-hosted engine** (confirmed against the real code by the session doing the work). Decision
  8's wording, "the same tokens are not counted twice", was implemented **as the mechanism it
  specified (zero price)**, but that mechanism does not match the state the wording was actually
  aiming for (raw tokens not duplicating either) — recording that gap honestly as part of the
  implementation record. Raw-token duplication is an existing condition in a different layer
  (`handleEngineUsage`'s `Kind` resolution) and stays out of scope for Phase 2's own body of work.

### Where the nine debt items carried into Phase 2 stand (2026-09-21)

Numbers match "Debt carried into Phase 2" above.

1. **Resolved (#818).** `harness.IsContinuationPrompt` is exported, and `lcpp`'s transcript store
   checks it when building `Transcript()` and excludes it from what the mirror renders
   (`store.go:231,270`).
2. **Unresolved (unchanged).** Zero hits on hardware again in #823's final qwen3-coder measurement.
   The root cause is still unconfirmed.
   🔴 Correction (2026-09-25): no longer unresolved in code — #953 added a same-name gate that
   ignores arguments (status update at the top). Still open on hardware: no live run has
   exercised it yet.
3. 🟢 **Resolved (2026-09-21, §14 #15/#16, already recorded in this ADR).** No change.
4. **Unresolved (unchanged, an engine-side constraint).** `llama-3.1-8b-instruct-q4_k_m` still does
   not work on this engine build. #826's contract test only watches for the version drifting; fixing
   this model is out of scope.
5. **Unresolved, a separate matter (unchanged).** None of Phase 2's seven PRs touch
   `control-plane/engine_gguf.go`. A separate track of work extending non-uniform GGUF geometry
   handling (e.g. fixing a 4x over-estimate for hybrid models' KV sizing) has landed on develop in
   parallel with Phase 2, but whether it resolves the 409 rejection itself for GPT-OSS, gemma-4 and
   LFM2.5 could not be confirmed within this review's scope — **unknown**, stated plainly rather than
   guessed.
6. **Unresolved (unchanged).** #826's contract test records `chat_template` being absent from both
   `/props` and `/v1/models` as explicitly out of scope (`live_contract_test.go:45`).
7. **Only a watch was added (unchanged).** #826's contract test confirms `GET /props`'s `build_info`
   is readable **without waking the instance** and fails if that stops being true
   (`live_contract_test.go:372-393`). Pinning itself only became possible in #803; nobody has done it
   yet.
8. **Unresolved (unchanged).** `maybeCompact` (`loop.go:263-281`) is still called from every iteration
   of `runToolCalls` and still hits `InputTokens` every time.
9. 🟢 **Explained (already recorded in this ADR).** No change.

### New residuals born during Phase 2

- **Incremental parsing for mirror reads is not implemented.** `Store`'s `Records()`/`Transcript()`/
  `Full()` still reread the whole file every time — nothing equivalent to codex's `rolloutcache.go`
  incremental parse exists. #821 explicitly left this out of scope (`docs/log/99` §15.3).
- **The "waking" last-say judgement only looks at elapsed time.** `threadHandle.lastSay`
  (`driver.go:709-732`) shows "waiting for the engine (n s)" based purely on seconds elapsed since the
  turn started — it does not read the engine's own wake signal (`engine_waking` itself). This is the
  same v1 simplification Decision 4 accepted (#825).
- 🔴 **The end-to-end path is unverified.** Actually starting an `lcpp` session from a deployed
  Agent and running one real round trip has never been confirmed, throughout all of Phase 2. The
  harness alone has 16 live runs, the driver has a scripted-client test, and the contract test
  (#826) runs against a real engine — but **only the create → driver → harness → engine path
  itself stays unverified**. The reason is structural: fixing the source in a worktree does not
  change what answers this session's own `af` tools, because that is a **deployed Agent binary**,
  and nothing changes for it before a rebuild and redeploy. The two remaining paths — (i) a
  dev-deploy using deployment credentials (out of reach under organizational policy) and (ii)
  running a second Agent inside this container (explicitly forbidden by workspace policy) — were
  **both deliberately not taken**, knowing the credentials existed in the environment and choosing
  not to use them. **The user's own judgement was to record this as a residual and move to
  adopted anyway** — to be confirmed end to end at the next deployment opportunity.
- **Raw token counts appear in both the `feature=session` row and the `feature=engine.llm` row and
  duplicate.** See "What implementing Decision 8 found" above — `$` is 0 on both, so there is no
  double-counted cost, and this is not something `lcpp` created (the same thing already happens
  when opencode uses a self-hosted engine).

### Phase 2's last step (PR #829, merged)

**Decision 8 (exact usage) and making the kind launchable in Console landed through PR #829.**
`usage_fold.go`'s exact set gains `KindLcpp`, `console/src/agents/registry.ts`'s `lcpp.available`
becomes `() => true` with `lcpp` added to `repoLaunchKinds`, and `mcpx/mcp_stdio.go`'s kind
allowlist gains `lcpp` (without it, `create_session`/`list_models` could not be used for `lcpp` at
all) — alongside `GET /agents/lcpp/models` and `agentModels.ts`'s `isDynamic` (without these, no
model could be chosen at launch and the driver would fail immediately with "no model configured").
Details are under "What implementing Decision 8 found".

### Correction (2026-09-23): two capability rows the table never caught up with

`guide/ref/agents.md` said `—` for lcpp's **"Model choice at launch"** and **"Context usage
gauge"**. Both were wrong, and had been since the moment the features landed.

The order explains it. The lcpp column was added in PR #816; the model picker was opened in
#824 and the context gauge built in #829 — the paragraph directly above this one even records
the picker's wiring ("without these, no model could be chosen at launch"). Nothing went back to
the table, and nothing checked: `scripts/docs-check.py` compares the table to the Go `Caps()`
for three rows only (`CanFork`, `CanForkAt`, `PermissionChoice`), and neither of these is one of
them.

🔴 The model row was wrong in the misleading direction. lcpp is the one kind whose catalogue has
no "let the tool decide" entry (`requiresConcreteModel` in `console/src/lib/agentModels.ts`), so
`StartModal` does not merely offer a model — it refuses to launch until one is picked. A reader
checking the table before their first session was told the opposite of a requirement. The guide's
own lcpp prose contradicted it too, describing model families and model swapping across sixteen
measured runs. The cell is now `✓¹⁹`, and footnote 19 says the list is the member's own server's
and that the choice is the cost decision on this kind.

The gauge row is `✓`. `WireLive` fills `li.Context` from `Store.LastUsage()` and names
`WindowSource="recorded"` when the window resolved (decision 8), pinned by
`TestWireLiveContextRecordedWindow` and its unresolved-window twin, and the end-to-end run of
2026-09-21 recorded `window: 262144` in the transcript — the ADR's own motivating evidence that
`WindowGuess` is never consulted.

What keeps it from happening again is `console/src/agents/guideTable.test.ts` (ADR 0095 P2-22):
it now maps nine rows of the table onto Console caps for every kind, so a table cell and a cap
cannot disagree without a red build. Along the way it recorded something worth knowing about one
of them: `caps.contextBar` has no reader anywhere in the Console — the gauge draws from the
session's context payload whatever the kind — so that flag is documentation, and this test is
now what makes it mean anything.

## Note (2026-10-14): MCP tool schemas are deferred behind a bridge (#1565)

Decision 6 sends every MCP tool's schema in each request. The builtin `af` server alone is 70-odd
tools, which on a small self-hosted window is a fixed cost before the model has done anything.
This note adds a bridge; it changes no decision above.

- **Three built-in tools, `tool_search` / `tool_describe` / `tool_call`.** Search returns names with
  a one-line description, describe returns one tool's description and full input schema, call
  dispatches through `mcpc`. `tool_call` refuses a tool that was not described in this session and
  an unknown name, with an error the model can act on, and validates the arguments against the
  tool's own advertised schema before the server sees them. (A restarted session forgets which
  tools were described; the model is told to describe again.)
- **Threshold, not always-on.** In `auto` mode the bridge replaces the schemas only when their
  summed size (name + description + schema) passes 6000 bytes, about 1.5k tokens. A couple of small
  tools stay direct: the bridge's own three schemas and the extra round trip would cost more.
  Measured with 70 tools shaped like af's: 32.4 KB direct against 1.0 KB behind the bridge.
- **lcpp's own tools never defer.** read / write / edit / bash / glob / grep / ls / ask_user /
  todo_write are always in the request; only MCP tools are hidden.
- **Opt-out knob.** `AF_LCPP_MCP_TOOLS` in the Agent's environment: `auto` (default), `direct`
  (the previous behaviour), `deferred` (always bridge). Read every turn, like the MCP server set.
- **Gates are unchanged.** `harness.Tool.Target` lets a bridge name the tool a call reaches; the
  loop judges that tool for plan mode and for the Mutates approval (the prompt names the real tool,
  `run mcp__srv__x`, not `tool_call`), and `mcpToolMutates` stays the one place that decides. A
  `tool_call` whose target does not resolve is not gated, and refuses without side effects. The
  same-name repeat streak counts the target, so different tools reached through the bridge do not
  trip it.
- **Transcript.** The record keeps the model's real `tool_call`; the mirror and Console render it as
  the tool it reached, with that tool's arguments.
- **Not verified:** a live run against a real llama.cpp model. Whether small models drive the
  search/describe/call sequence reliably is open; `AF_LCPP_MCP_TOOLS=direct` is the way back.
