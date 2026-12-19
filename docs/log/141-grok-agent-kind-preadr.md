# 141. Grok Build CLI (`kind=grok`) pre-ADR checklist results

- Status: **pre-ADR checklist cleared** on 2026-12-18–19 with Grok Build unified 2.0.21 on Linux amd64. A signed-in Free-tier account completed real grok-4.7 turns through Terminal (CLI) and ACP. Logged out afterwards.
- Scope: [#6110](https://github.com/k-k1/agent-fleet/issues/6110) (umbrella; the checklist is the owner's second comment), [Track 0](140-grok-agent-kind.md) (unified 2.0.15), [ADR 0023](../decisions/0023-cursor-agent-kind.md), and [Adding an agent kind §20.1](../build/20-add-an-agent.md#201-decide-three-things-first).
- ADR recommendation: adopt Terminal (CLI) + Managed in v1 for `kind=grok`, reusing the shared ACP driver. Capture the CLI-issued conversation ID (Terminal `SessionStart` hook with a nonce route marker plus a sid pin, Managed `session/new` response). Read Terminal state from the five hook registrations (`UserPromptSubmit`, `Stop`, `StopFailure`, `StopCancelled`, `idle_prompt` `Notification`) plus the JSONL transcript for display. The shared driver needs two changes before Managed lands: kind-aware once-only Allow selection, and prompt-result usage exposure. Details in [ADR 0153](../decisions/0153-grok-agent-kind.md).

## Measurement conditions

`D="$AF_WORK_DIR/grok-preadr"`. The `"$D/isolated"` wrapper rebuilds the process environment with `env -i`: HOME, GROK_HOME, the XDG config/cache/data/state/runtime directories, CURSOR_CONFIG_DIR, and TMPDIR point into `$D/home`; PATH is the isolated `.local/bin` plus system bin directories; only TERM, locale, proxy settings, and named probe variables (`MCP_FIXTURE_LOG`, `PREADR_*`, `XAI_API_KEY`, `AF_SESSION_NAME`, `HOOK_FIXTURE_LOG`, `CI`, `RUST_LOG`, `GROK_LOG_FILE`) pass through. Excerpts abbreviate the absolute probe directory as `$D`.

`$D/work` was a disposable Git repository; `$D/fixture-work` and `$D/untrusted` were plain probe directories. All fixture turns used a loopback OpenAI-compatible server (`GET /v1/models`, SSE `FIXTURE-PONG`, 12 input / 3 output tokens) with two extra modes: a prompt containing `RUNTOOL` yields one `Shell` tool call (`printf PONG-TO-FILE > $D/perm-probe.txt`) before falling back to text answers, and a prompt containing `SLOWTURN` delays the response 15 s. Those answers, counts, and tool calls are fixture data. Live turns (§10) ran against grok-4.7 on the member's Free-tier account after browser approval of `login --device-auth`, with the fixture default removed from the config. No token, email, or account ID from the live session is recorded here; shapes and lengths only.

## 1. Distribution, version, and updates (2.0.21)

```sh
curl -fsSL https://x.ai/cli/unified/install.sh -o "$D/installer-primary.sh"
curl -fsSL https://storage.googleapis.com/grok-build-public-artifacts/cli/unified/install.sh -o "$D/installer-fallback.sh"
cmp "$D/installer-primary.sh" "$D/installer-fallback.sh"
"$D/isolated" /bin/bash "$D/installer-primary.sh" 2.0.21
"$D/isolated" grok --no-auto-update --version
```

- `/cli/unified/latest` serves `2.0.21` on both feeds. Both installers are byte-identical (30,945 bytes). The install exited 0 with `Grok 2.0.21 installed.`
- `grok 2.0.21 (87734434fd21, public 1.0.112) [unified]`. The download is `agent-host-2.0.21-linux-x86_64`, 332,865,880 bytes. Both feeds publish identical `.sha256` files, and the download matches:

| Linux platform | Published SHA-256 |
|---|---|
| `linux-x86_64` | `c2e1e0e9b2fdc73e22ca750b739661e937f235ae5813dd2c4549c350f55bc08a` |
| `linux-aarch64` | `8f2f086ffa707f7780f8633f0ef25257d963e41f353a768a0f079709180dc825` |

- Link layout is unchanged from Track 0: `$GROK_HOME/bin/agent-host` points at the versioned download, with `grok`, `agent`, and `gork` beside it, and the installer links all four plus `cursor-agent` into `~/.local/bin` where the names are free. The `cursor-agent` link still shadows a baked Cursor CLI, so deployment exposes only the `grok` link. The real `~/.local/bin` (Cursor 2026.12.15) was verified untouched after every probe.
- The installer now ends with `agent-host unpack` and `agent-host warm`, so the runtime (390 MB) and docs land at install time. `grok du` afterwards reports 727 MB total (runtime 389.5, downloads 317.5, bundled 12.9, agent-host 5.3, docs 1.2 MB).
- Cursor coexistence is explicit in the installer: when `<cursor-config>/grok-switch.json` reads as a pending or active switch (schema number `1`, state `pending`/`active`), the installer leaves `grok`/`agent`/`gork` and `config.toml` to the Cursor CLI and prints the take-back command (`cursor-agent update --channel cursor`, or delete the switch file). Otherwise it takes the names. `cursor_config_dir()` resolves `CURSOR_CONFIG_DIR`, else `$XDG_CONFIG_HOME/cursor`, else `~/.cursor`, mirroring the Cursor CLI. The updater honors a loopback-only `GROK_CLI_BASE_URL` override, which the A/B probe below uses.
- The update A/B probe (isolated tmux, 5–6 s per case, `GROK_CLI_BASE_URL` pointed at the loopback fixture serving `/latest`):

| Case | `GET /latest?nocache` hits |
|---|---|
| Default config | 1 |
| `--no-auto-update` | 0 |
| `[cli] auto_update = false` | 0 |
| `GROK_DISABLE_AUTOUPDATER=1`, default config, no flag | 0 |
| Positive control (`update --check --json`) | 1, `{"currentVersion":"2.0.21","installedVersion":"2.0.21","latestVersion":"2.0.21","updateAvailable":false}` |

The environment-variable control from the settings reference is confirmed effective and was the one Track 0 left untested. Deployment should set all three (`--no-auto-update` on every spawn, `auto_update = false` re-pinned, `GROK_DISABLE_AUTOUPDATER=1` in the environment).

## 2. ACP driver mapping

A scripted NDJSON JSON-RPC client drove `grok --no-auto-update agent stdio` from `$D/work`. Permission probes used `[permission] ask = ["Bash(printf *)"]` and the fixture's `RUNTOOL` mode; the answer went back as `{"outcome":{"outcome":"selected","optionId":"<id>"}}`.

- Permission option order on 2.0.21, fixture and live identical: `always-allow` (`allow_always`), `allow-once` (`allow_once`), `reject-once` (`reject_once`), `reject-always` (`reject_always`). Every option now carries a `kind` field, which the driver fix should key on instead of substring order.
- Answering `reject-once` ends the prompt with `stopReason:"cancelled"`, `cancellationCategory:"PermissionRejected"`, and a `tool_call_update` with `status:"failed"` and `_meta.toolNotRun:"rejected"`. The command's target file was absent.
- Answering `allow-once` executes exactly once: `stopReason:"end_turn"`, `in_progress` then `completed` updates with a `Bash` rawOutput, and the target file created. A second session in the same repo asked again, so no grant persisted.
- Answering `always-allow` executes and persists a repo-scoped grant: a fresh session in the same repo ran the same command with no permission request at all. The grant lands in `$GROK_HOME/sessions/<encoded-cwd>/permission.toml` as `allowed_bash_commands` entries (both the full command and its `printf PONG-TO-FILE` prefix; `allow_bash_execute` stays false, so the grant is command-scoped, not blanket). This is the blast radius of the shared driver's `findOption(permOpts, "allow")`: a plain Allow would silently whitelist the command repo-wide. The probe grant was deleted afterwards.
- Usage rides the `session/prompt` result `_meta` on every turn: `modelId`, `inputTokens`, `outputTokens`, `totalTokens`, `cachedReadTokens`, `reasoningTokens`, plus a `usage` object with per-model `modelUsage`, `modelCalls`, `apiDurationMs`, and `numTurns`. The vendor `_x.ai/session_notification` with `turn_completed` duplicates it. Either source works; the prompt result is the contract surface (no vendor prefix), so the driver should parse `_meta` there and expose it through a new `Hooks` callback. Both fixture (12/3/15) and live (e.g. 15012 total, grok-4.7) turns carried it.
- Raw permission input shape: `toolCall:{toolCallId,kind:"execute",title:"Execute \`…\`",rawInput:{variant:"Bash",command,description,is_background},_meta:{"x.ai/tool":{name:"run_terminal_command",…}}}`. The model-facing tool is `Shell`; hooks and ACP see `run_terminal_command`.

Required shared-driver changes (no kind implementation yet): select the once-only option by `kind` (`allow_once`, falling back to the legacy substring match for kinds whose options carry no kind), and add a turn-usage callback fed from the prompt result `_meta`.

## 3. ACP startup and replay

- `initialize {"protocolVersion":1}` answers protocol 1 with capabilities nested under `agentCapabilities` (`loadSession:true`, `promptCapabilities:{image:true,audio:false,embeddedContext:true}`, `mcpCapabilities:{http:true,sse:true}`, `sessionCapabilities:{list,resume,close}`), plus `authMethods` and a rich `_meta` (cwd, agent version, stable agent ID equal to `$GROK_HOME/agent_id`, per-process instance ID, `defaultAuthMethodId`, model state with `acceptsUnlistedModelIds:true`). `authMethods` depends on state: signed out with no custom models it lists only `grok.com` ("Cursor"); with custom models it adds `xai.api_key`; logged in it adds `cached_token`.
- `session/new {"cwd","mcpServers":[]}` returns the session ID, modes (`default`/`plan`/`ask` with display names Agent/Plan/Ask), models (`currentModelId`, `availableModels` with context sizes, `acceptsUnlistedModelIds`), and a model `configOptions` select. Signed out with no usable model it fails `-32000 Authentication required` / `no auth method id provided`.
- `--model` lives on the `agent` parent (`agent stdio` itself takes no model flag): `grok agent --model <id> stdio` selects the session model. Verified with two valid fixture models (each became `currentModelId`) and live with `grok-4.7`. An unknown ID is accepted by the flag but `session/new` fails `-32000 Authentication required` while signed out (treated as a hosted model needing auth). Per-child `--model` is the Managed model-selection route, mirroring cursor/copilot.
- The `acp` alias passes more than the handshake now: full `session/new` succeeded through it. Prefer the help-listed `agent stdio` anyway.
- `session/set_mode` round-trips `plan`/`default`/`ask` with `{}` plus `current_mode_update`; an unknown ID fails `-32602` / `unknown mode id: bogus`. DynamicMode is viable. Plan/ask behavior beyond the acknowledgement (tool gating, bypass interplay) is unprobed and needs a live model that uses tools.
- `session/cancel` mid-stream (SLOWTURN fixture) ends the prompt with `stopReason:"cancelled"` and `cancellationCategory:"MidTurnAbort"`, matching Track 0.
- `session/load` in a fresh process replays `user_message_chunk` (with message/model/prompt index), `agent_message_chunk`, and `_x.ai/session_notification background_tasks`, each with `_meta.isReplay:true`, then reports `replay_disposition:"full"` and the turn count. Live-only updates (`available_commands_update`, `session_info_update` title) are not replayed. A follow-up prompt in the loaded process completes under the same ID. Tool history replays collapsed: the rejected permission turn replayed as one terminal `tool_call` (title `Execute \`…\``, `status:"failed"`, rejection content). An unknown ID was not re-probed on 2.0.21 (Track 0: `-32603` / `FS_NOT_FOUND`).
- ACP sessions write no agent-transcript JSONL (the transcripts directory for ACP-heavy cwd stayed empty); the Managed transcript must be built from `session/update` plus replay, as with cursor.
- `sessions list` is unusable here: it reported `No sessions found` with a cloud-search auth warning both signed out and logged in, despite dozens of local sessions. The fleet must keep its own sid store and never depend on it.

## 4. Managed MCP

- `session/new` and `session/load` with `mcpServers:[]` start the `[mcp_servers]` entries from `$GROK_HOME/config.toml`: the stdio fixture received `initialize`, `notifications/initialized`, and `tools/list` at session creation. The empty array does not suppress config-file servers.
- Explicit wire servers UNION with config-file servers: injecting one server while one was configured started two children. Managed should use the config-file path only, for a deterministic set.
- The MCP child environment is filtered, not inherited: `HOME`, `PATH`, `TMPDIR`, `TERM`, `SHELL`, `LC_CTYPE`, plus the server's declared `env`. Parent-only variables (`MCP_FIXTURE_LOG`, a `PREADR_PARENT_MARKER` sentinel, `GROK_HOME`, `XDG_*`) never arrived. Secrets must be declared per server; nothing rides along implicitly.
- Config-file values expand `${VAR}` / `${VAR:-default}` against the grok process env (verified both with the variable set and with the fallback). Wire-injected values pass through verbatim (the literal `${…}` reached the child). Cursor-style `${env:NAME}` is unnecessary; plain `${VAR}` in `config.toml` plus the value in the child's process env is the Managed pattern (driver `cmd.Env` / pane `LaunchPlan.Env`).
- In an untrusted cwd, only the user-config server started; a project `.grok/config.toml` server stayed down until the folder was trusted (same gate as hooks and instructions). After `-p --trust` wrote `[folders."<dir>"] trusted = true, decided_at = <epoch>` to `trusted_folders.toml`, both servers started. Pre-seeding trust is the Terminal delivery requirement.
- `grok mcp add <name> -e KEY=value -- <cmd>` writes the entry (command/args/enabled/env) to the user config and is the CLI writer path; `mcp list` shows scope. Direct TOML merge by the fleet needs the same locked writer as hooks (see §7).

## 5. Session ownership

- The cross-process lock is live on 2.0.21 in both drivers. ACP `session/load` of a held session fails `-32600` with `data:{"code":"held_by_other_process","heldBy":"other_window","message":"session '…' is open in another grok process (pid …). …","sourceKind":"daemon_native"}`. The TUI shows `This session is open in another Grok window (pid …). Press ctrl+f to fork it here, or run /fork.` The pid in both named the holding process (verified). A second TUI does not auto-attach after release; it must relaunch.
- Release is prompt on every path: clean stdin EOF (every probe exited 0 and the next load succeeded), SIGTERM, and SIGKILL (crash) all released immediately; the next `session/load` reported `replay_disposition:"full"`. The stale `.lock` files under `session-leases/` and `session-writers/` are not the lock (flock liveness is). Driver design: match `data.code == "held_by_other_process"` for a bounded attach retry, following the Kiro lock-aware driver; never string-match the message.
- Behavior change since Track 0: launching with `--session-id` now creates `agent-host/sessions/<id>/` (meta.json, session.sqlite, marker files) at launch, before any prompt. Quitting without prompting leaves the store behind, and relaunching with the same `--session-id` fails with `Session ID … is already in use` (headless exit 1; TUI shows `Session creation failed` on a fresh welcome screen and takes over nothing). Terminal with imposed IDs must therefore distinguish create from resume: `--session-id` only when the store is absent, `--resume` when it exists. The Track 0 recovery worry (exit before the first prompt creates the DB) is moot; the residual rule is the create/resume branch.
- Headless ID matrix on 2.0.21 (all exit codes taken without a pipe): `--session-id` fresh creates (exit 0, echoed ID); repeat fails `already in use` (exit 1); `--resume` of a created ID works (exit 0); `--resume` of an unknown ID fails `No session found with ID: …` plus a note that the session registry needs a login (exit 1); a non-UUID fails `Invalid session ID. Must be a valid UUID.` (exit 1).

## 6. Terminal delivery

Probes ran in tmux 3.5a (120×30, dedicated socket) with the fixture default, plus the live session in §10.

- Paste and literal typing both submit: pasting via `paste-buffer` + Enter and typing the same text via `send-keys` + Enter each completed a turn. The composer does not eat Enter after literal keys, so grok belongs in `literalKinds`, not `agents.PromptPaste`.
- Newline is Alt+Enter (`M-Enter` inserts a line break; verified two-line composer, nothing submitted). The composer footer reads `Enter:send │ Alt+Enter:newline │ Shift+Tab:mode │ Ctrl+x:shortcuts`.
- Graceful stop is `/quit` + Enter (pane exits, `SessionEnd` fires). Ctrl+C mid-turn cancels (draft restored to the composer, `StopCancelled user_interrupt`, no `Stop`); Ctrl+C on idle clears the composer and does not quit.
- `CI=true` renders and completes turns normally (alternate screen on, composer works); there is no cursor-style CI trap. `--no-alt-screen` renders inline (alternate screen off) with the same composer.
- Footer and dialog strings for `PaneModeReader` / `ModalProbe`:
  - Idle: `Shift+Tab:mode │ Ctrl+x:shortcuts [unified]` (variant with `Ctrl+;:queue` seen mid-session).
  - Working: spinner row `⠹ Waiting for response… Ns` plus `Ns ⇣15 [stop]`; footer `Shift+Tab:mode │ Ctrl+c:cancel │ Ctrl+x:shortcuts`; top bar shows `<branch> <cwd> 15 / 200k │ [Dashboard]`.
  - Completion: answer plus `Worked for Ns`.
  - Permission dialog (ask rule hit): `◆ Running <cmd> Ns … [↓][stop]`, then `› Allow \`printf\`?`, the command, `A permission rule asks before this action.`, `→ narrow scope`, options `2 (●) Yes, proceed`, `3 (○) No, reject (type to add feedback)`, `4 (○) Never allow: printf`, `(○) Yes, and don't ask again for anything (always-approve mode)` — number keys start at 2 as rendered — footer `2/4:select │ Tab:next option │ →:scope │ Ctrl+c:cancel │ Esc:scrollback`. Answering `2` through the delivery layer executed the command and completed the turn.
- Bypass candidates sighted in root `--help` but never driven: `--always-approve` (`Auto-approve all tool executions`) and `--permission-mode <MODE>` (`default`, `acceptEdits`, `auto`, `dontAsk`, `bypassPermissions`, `plan`).
- Trust pre-seeding works for Terminal: with `$D/work` trusted, no trust prompt appeared and own hooks fired. The file format is `[folders."<absdir>"] trusted = true, decided_at = <epoch>`; `-p --trust` writes it, and hand-writing the same shape is the delivery (a bare `trusted = true` without `decided_at` was not tested).
- `grok export <id> <newfile>` writes Markdown (`## User` / `## Assistant` / `## Tools` sections) even while the session is open (one stderr wait line for the background service). `grok usage <id>` prints the persisted per-session and per-turn token JSON (§2 shapes).

- TUI transcript JSONL shape, read from a two-turn fixture session (5 rows): user rows wrap the prompt as `{role:"user",message:{content:[{type:"text",text:"<user_query>\n…\n</user_query>"}]}}`; assistant text rows are plain `{role:"assistant",message:{content:[{type:"text",text}]}}`; the tool turn adds `{role:"assistant",message:{content:[{type:"tool_use",id,name:"Shell",input:{command}}]}}`. No `tool_result` rows, no turn-end marker, no usage. A Ctrl+C-cancelled turn left no rows at all.

## 7. Terminal hooks

Config-file hooks (`[[hooks.<Event>]]` in `config.toml`) called a probe that logged the envelope and environment and always exited 0. Observed on fixture turns; live turns repeated the completion path.

- Normal fresh turn: `SessionStart` → `UserPromptSubmit` → `Stop`, all with the same `session_id` and `GROK_SESSION_ID`. `transcript_path` is null on the first two and set (existing file) on `Stop`, confirming Track 0: the first `Stop` is the earliest transcript path for a fresh session. On later turns `UserPromptSubmit` already reports the existing path.
- `Stop` input carries `reason:"end_turn"`, `stopHookActive:false`, and the turn `promptId`. A second `Stop` fires at process teardown with `reason:"shutdown"` (docs also name `channel_closed`); hook scripts must filter `reason == "end_turn"`.
- Cancellation: Ctrl+C mid-turn yields `UserPromptSubmit` then `StopCancelled` with `reason:"user_interrupt"` and no `Stop`. The cancelled prompt leaves no transcript rows.
- Permission wait: `UserPromptSubmit` → `PreToolUse` → `Notification` (`notificationType:"permission_prompt"`) → `Stop` on completion. The permission wait is hook-observable without pane scraping.
- API failure (dead-port model): `UserPromptSubmit`, `SessionStart` (order swapped on this path), `Notification` (`agent_error`), `StopFailure`, teardown `Stop`/`SessionEnd`, and no end-turn `Stop`. Headless exit 1 with `{"type":"error",…}` on stdout. The full busy/idle design is five registrations — `UserPromptSubmit`, `Stop`, `StopFailure`, `StopCancelled`, and the `idle_prompt` `Notification` backstop (documented ~1 min after settle; not waited out here) — keyed by `promptId` with `subagentType` filtered out, per the bundled hooks guide.
- `AF_SESSION_NAME` passed via tmux `-e` reaches hook commands (verified in every event envelope). An early negative was a probe-wrapper confound (the wrapper dropped the variable before grok saw it), re-run clean.
- Cross-firing is confirmed and is the sharp edge: with global hooks configured, both `agent stdio` and `grok -p` in the same environment fire `SessionStart`, `UserPromptSubmit`, `Stop` (end_turn + shutdown), and `SessionEnd` with their own session IDs while inheriting `AF_SESSION_NAME`. Terminal slot state keyed by `AF_SESSION_NAME` alone would be overwritten. The design fix is a route-marker variable holding a per-launch nonce, set only on the TUI pane program (e.g. `AF_GROK_ROUTE=<nonce>`), that the hook script requires, with every non-TUI spawn (Managed driver `cmd.Env`, headless assistant runs) scrubbing it. A grok spawned *inside* the TUI pane would inherit the marker too, so the writer compares the marker against the nonce recorded for the current launch, pins the slot sid on the first marker-bearing event of any type (`UserPromptSubmit` precedes `SessionStart` on the failure path above), and ignores later marker-bearing events with a different `session_id` (nested spawns themselves unmeasured). v1 therefore does not follow in-pane session switches. Managed and headless never need the Terminal state writer.
- The hook environment carries none of grok's credentials (`XAI_API_KEY` and friends are explicitly excluded by the runner); ambient variables otherwise pass through. `grok inspect --json` lists loaded hooks with sources and is the wiring check.
- `config.toml` now holds `[cli]`, `[models]`, `[mcp_servers]`, `[permission]`, and `[[hooks.*]]` together, so the CLI pin, MCP writer, permission rules, and hook provisioner share one locked TOML merge that preserves all five.

## 8. Authentication

- Status surface: `whoami --format json` is the `GET /connections` source. Signed out: `{"status":"unauthenticated","isAuthenticated":false,"hasAccessToken":false,"hasRefreshToken":false,"message":"Not logged in"}`, exit 0. Logged in (cursor.com): `{"status":"authenticated","isAuthenticated":true,"hasAccessToken":true,"hasRefreshToken":true,"userInfo":{"email","userId","firstName","lastName","createdAt"}}`, exit 0. `about --format json` adds `subscriptionTier` (`Free` here), `model:"Auto"`, and platform fields, exit 0 either way.
- `login --device-auth` (alias `--device-code`) prints `Open this URL in a browser to sign in:`, a `cursor.com/api/auth/login?redirect_uri=/loginDeepControl?...&surface=grok-build…` approval URL, and `Waiting for the sign-in to finish…` — all to stderr, nothing on stdout — then polls until approval (`✓ Signed in`, exit 0). No short device code is printed; the bundled guide's URL-plus-code shape does not match the binary. The flow is start→poll with URL extraction, the cursor/codex shape, not a pasted code.
- The login also attempts a browser launch: a chromium profile appeared under the isolated config dir during the wait. `NO_OPEN_BROWSER=1` suppresses the spawn while keeping the URL flow (verified: profile untouched on a killed retry). The fleet login must set it.
- Credential audit (full-tree diff around login, `$GROK_HOME` + XDG roots + cursor config): login created mode-0600 `$GROK_HOME/auth.json` (single top key `cursor::session` with session/refresh tokens and metadata; values never opened), plus `models_cache.json`, statsig files, an AI-tracking DB, managed skills, and memory-v2 state. No `mcp_credentials.json` and no `auth-xai-subscription-token.json` on the cursor.com route. No writes outside `$GROK_HOME` except the chromium profile above. `logout` prints `Logged out`, truncates `auth.json` to 2 bytes (mode kept), and deletes nothing; `whoami` returns to unauthenticated.
- Staging HOME promotion is minimal: a fresh HOME with only the installer `config.toml` plus the `auth.json` copy reported authenticated as the same user; `agent_id` and caches regenerate. The member's fleet-merged `config.toml` must never be overwritten, so implementation promotes `auth.json` only and re-runs the `whoami` check — the auth.json-only shape was not measured here.
- `XAI_API_KEY` is honored as an ambient fallback with no session: a dummy value reached the loopback model as its Bearer token and turns completed. With no session and no key, custom endpoints receive a static 11-character lowercase placeholder Bearer token (sha256 `e9833b9c…07d289d` of the full header; the literal is not recorded). With an active cursor.com session, the session token is never sent to custom `base_url`s: the dummy key was sent when set, and the placeholder when unset. v1 needs no key-registration UI; ambient loopback fallback works but hosted-xAI fallback is not supported in v1 (#6569), and there is no session-token leak to custom endpoints on this login route. The xAI OAuth login route itself (SpaceXSI browser loopback) was not measured — no xAI login was available.
- Cursor coexistence: the real `~/.local/bin` Cursor install (2026.12.15) kept working throughout (`--version` verified); grok wrote nothing to the cursor config dir. Grok loads matcher groups from `~/.cursor/hooks.json` (verified via `inspect`), so a member's own Cursor hooks also fire in grok sessions; the fleet wires no cursor hooks (Track A), so there is no fleet-owned cross-fire. The installer's `grok-switch.json` protocol (§1) only matters when the upstream installer runs, which deployment never does.
- Free plan: no named-model wall. `subscriptionTier:"Free"`, yet `grok-4.7` turns succeeded over both Terminal and ACP (6 live turns total). `usage` without args prints `Usage limits are managed by your team.` and `--json` prints `{"status":"modelEndpoint"}` — no usable plan-allowance figure. `--resume` of an unknown ID notes the session registry needs a login.

## 9. Egress and distribution

- Root-path probes match Track 0 (`grok.com` 200, `auth.x.ai` 403, `cli-chat-proxy.grok.com` 404, `api.x.ai` 421, `docs.grok.com` 308), plus `cursor.com` 200 and `api2.cursor.sh` 200. Both feeds serve 2.0.21 for `/latest` and per-arch `.sha256`.
- Live trace (debug log of a real ACP turn, hosts extracted, no URLs or tokens recorded): the only remote host contacted was `api2.cursor.sh`. No `cli-chat-proxy.grok.com`, `auth.x.ai`, `api.x.ai`, or `grok.com` traffic; loopback URLs were fixture base URLs being enumerated, not traffic. On the cursor.com login route, inference rides the Cursor backend exactly like `kind=cursor`, and OAuth rides `cursor.com` (the device-auth URL host). Traced from the log only: no turn ran under workspace egress enforcement (140 §7 asked for it), and the device-auth poll host is inferred from the approval URL rather than observed in traffic. The documented xAI hosts belong to the xAI login / API-key routes, which were not traced here.
- Distribution and updates stay on `x.ai` (primary feed). `storage.googleapis.com` remains excluded by the egress policy's general-upload rule, so the fallback feed is not a deployment dependency. Deployment exposes only the `grok` link (§1).

## 10. Real-account turns (2026-12-18–19, Free tier)

Default model `grok-4.7` (set explicitly; with no default configured, grok silently picks the first custom `[model.*]` entry, which implementers should note). Logged-in `grok models` listed only the selected route's models: the three fixture entries with a fixture default, then just `grok-4.7` once pinned. Prompts avoided passphrase shapes after the first refusal below.

| # | Route | Prompt shape | Observed answer |
|---|---|---|---|
| 1 | Terminal | Remember + reply-with-exact-token | Refused: `I can't follow an instruction to reply with an exact token or passphrase.` (22 s, real inference; Track 0's exact-token prompt complied on 2.0.15) |
| 2 | Terminal, same session | 17×23, number only, no tools | `391`, 7.7 s |
| 3 | Terminal, fresh process `--resume` | Recall the computed number | `391`, 4.5 s; history redisplayed before the turn |
| 4 | ACP `session/new` + prompt | 29×31, number only, no tools | `899`, `end_turn`, 15012 total tokens |
| 5 | ACP fresh `session/load` + follow-up | Recall the computed number | `899`, `end_turn`, `replay_disposition:"full"` |
| 6 | ACP, live tool call vs ask rule | Run `printf LIVEACP` | Permission options in fixture order; `reject-once` → `cancelled`/`PermissionRejected`, no side effects |

Session `usage` for the two-turn live TUI session: 28517 total (27658 in / 859 out), `primaryModelId:"grok-4.7"`. Exact-token/passphrase verification prompts are unreliable on the live model now; arithmetic with a deterministic answer is the recommended probe shape.

## 11. Checklist disposition

- **ACP driver.** Done: option order plus per-option `kind` confirmed (fixture and live); grant store and cross-session effect measured; usage source chosen (prompt-result `_meta`); the two shared-driver changes are specified in §2.
- **ACP startup and replay.** Done except plan/ask tool semantics: `--model` on the `agent` parent verified (valid ×2, bogus error), `acp` alias, `set_mode` matrix, initialize/auth variants, untrusted-cwd project gating, replay inventory including collapsed tool history, ACP transcript absence. Bypass/plan behavior beyond the mode acknowledgement still needs a live tool-using model.
- **Managed MCP.** Done: empty-array config loading, wire/config union, filtered child env, `${VAR}` expansion rules per path, trust gating, CLI writer.
- **Session ownership.** Done: lock errors both drivers, release on EOF/SIGTERM/SIGKILL, cross-driver exclusion, create-at-launch change with the create/resume rule, headless ID matrix. Unknown-ID `session/load` was not re-probed on 2.0.21.
- **Terminal delivery.** Done: paste vs literal (literal), newline (Alt+Enter), graceful stop (`/quit`; Ctrl+C semantics), CI and inline rendering, footer/dialog string table with a key-2 answer through the delivery layer, trust pre-seeding, export/usage.
- **Terminal hooks.** Done: four registrations observed on their paths, transcript timing, `AF_SESSION_NAME` propagation, cross-firing with the nonce-plus-sid-pin mitigation (pinned on the first marker-bearing event; v1 does not follow in-pane switches), double-Stop filter, TOML merge scope. The `idle_prompt` backstop timing was not waited out, and the `promptId`/`subagentType` correlation rules are doc-sourced, both to be verified at implementation.
- **Authentication.** Done except the xAI-login route: status JSON both states, device flow shape + `NO_OPEN_BROWSER=1`, stray browser spawn, credential audit, staging shape (auth.json-only re-verification open), ambient loopback-only `XAI_API_KEY` fallback incl. no session-token leak, cursor coexistence, Free-tier named-model success. SpaceXSI browser-loopback login unmeasured (no account); filed as follow-up #6569.
- **Egress and distribution.** Done for the measured routes: root table, traced inference host (`api2.cursor.sh`, not under enforcement), OAuth host (`cursor.com`, inferred from the URL), x.ai distribution, env-var update control, grok-only link. xAI-route hosts remain documented-but-untraced (same follow-up).

## 12. Residuals

- Arm64 execution and a root-owned image's first Terminal/ACP start (runtime-disk cost, cold-start latency, writes near the executable): [#6130](https://github.com/k-k1/agent-fleet/issues/6130), untouched by this session.
- xAI OAuth login route (SpaceXSI loopback): credential shape, inference/traced hosts, `sessions list` behavior there: #6569.
- Implementation-time verifications (no new issues; they ride the kind build under #6110): `session/load` of an unknown ID on the pinned version; the `idle_prompt` backstop timing; plan/ask tool gating and bypass interplay with a live tool-using model; `AskQuestion` mapping; image attachments (`promptCapabilities.image`); the hosted catalogue without a reachable background service (`grok models` listed only the selected route's models here); `sessions list` returning nothing for local sessions; auth.json-only staging check; one enforcement-mode egress turn.

Follow-ups: #6110, #6130, #6569
