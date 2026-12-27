# 140. Grok Build CLI (`kind=grok`) Track 0

- Status: **Track 0 measured** on 2026-12-10–11 with Grok Build unified 2.0.15 on Linux amd64. A signed-in account completed real turns through Terminal (CLI) and ACP.
- Scope: [#6110](https://github.com/k-k1/agent-fleet/issues/6110), [ADR 0023](../decisions/0023-cursor-agent-kind.md), [Cursor Track 0](40-cursor-agent-kind.md), and [Adding an agent kind §20.1](../build/20-add-an-agent.md#201-decide-three-things-first).
- ADR recommendation: plan for Terminal (CLI) and Managed in v1, subject to the checks in §7. Both routes answered and restored history in a fresh process. ACP also recovered context for a follow-up. Capture the CLI-issued ID through the Terminal `SessionStart` hook or the Managed `session/new` response. Use ACP turn boundaries in Managed and investigate hooks for Terminal state. The hook-exported JSONL is useful for transcripts, but its measured rows have no turn-end marker.

## Measurement conditions

`D="$AF_WORK_DIR/grok-track-0"`. The `"$D/isolated"` wrapper rebuilds the process environment. It points HOME, GROK_HOME, the XDG config/cache/data/state/runtime directories, CURSOR_CONFIG_DIR, and TMPDIR into `$D/home`. PATH contains the isolated `.local/bin` and system bin directories. The wrapper only carries over HTTP(S) proxy settings when needed. Excerpts abbreviate the absolute probe directory as `$D`.

`$D/work` was a disposable Git repository. `$D/untrusted` and `$D/fixture-work` started as empty probe directories.

All successful turn and session cases in §§2–4 used a loopback fixture except the headless `json` success cross-referenced to §6. Those sections also include signed-out launch and failure probes that never reached inference. §6 contains all real-account turn evidence. The fixture was an OpenAI-compatible HTTP server with `GET /v1/models` and SSE responses that supplied `FIXTURE-PONG` and 12 input / 3 output tokens. Those answers and counts are fixture data.

```toml
[models]
default = "track0-fixture"

[model.track0-fixture]
model = "track0-fixture"
base_url = "http://127.0.0.1:<assigned-port>/v1"
api_backend = "chat_completions"
max_retries = 0
```

The first headless fixture added `env_key = "TRACK0_FIXTURE_MARKER"` and used `/usr/bin/env TRACK0_FIXTURE_MARKER=loopback-fixture`. This was a test header value. A later ACP probe opened the local model with no `env_key`. The config was restored after the fixture probes.

## 1. Distribution, version, and updates

```sh
uname -sm
curl -fsSL https://x.ai/cli/unified/install.sh -o "$D/installer-primary.sh"
curl -fsSL https://storage.googleapis.com/grok-build-public-artifacts/cli/unified/install.sh -o "$D/installer-fallback.sh"
cmp "$D/installer-primary.sh" "$D/installer-fallback.sh"
"$D/isolated" /bin/bash "$D/installer-primary.sh" 2.0.15
"$D/isolated" grok --no-auto-update --version
sha256sum "$D/home/.grok/downloads/agent-host-2.0.15-linux-x86_64"
readelf -h "$D/home/.grok/downloads/agent-host-2.0.15-linux-x86_64"
```

- `uname` returned `Linux x86_64`. Both sources returned HTTP 200 and `2.0.15` at `/cli/unified/latest` and served identical installers. The installer printed `Installing Grok 2.0.15...` followed by `Grok 2.0.15 installed.` and exited 0.
- `grok 2.0.15 (f5c6f2a85b5a, public 1.0.106) [unified]`. The binary is ELF64, AMD x86-64, 324,975,224 bytes.
- `find "$D/home/.local/bin" "$D/home/.grok/bin" -type l -printf '%p -> %l\n'` showed that `$GROK_HOME/bin/agent-host` points to `../downloads/agent-host-2.0.15-linux-x86_64`. Its sibling names `grok`, `agent`, and `gork` point to `agent-host`. The installer put links for those four names in `.local/bin` and created `cursor-agent -> agent-host` there when the name was free. That home link can shadow the baked `/usr/local/bin/cursor-agent` and break `kind=cursor`. Install the verified binary directly and expose only the `grok` link in the baked, lean-install, and self-update paths.
- `curl -fsSL "$base/agent-host-2.0.15-$platform.sha256"` returned the same digest from each source. The downloaded amd64 file matched `sha256sum`. For arm64, the installer platform entry and published checksum were checked.

| Linux platform | Published SHA-256 |
|---|---|
| `linux-x86_64` | `20ffe0ce67642d8e24092ec0e63d7ae0c3108c8aaf804f929066a63f583cf7cf` |
| `linux-aarch64` | `97ab22d444ff3a30ec7ac54dd51b52eb6af8bc86679122c4d670be498efd8eb7` |

- The installer wrote `channel = "unified"` and `installer = "internal"` under `[cli]` and configured `[cli.channels.unified]`. The main probes ran with `auto_update = false` added. The binary accepts `--no-auto-update` even though the short root help omits it. The bundled headless guide describes it. `grok update --check --json` returned `currentVersion:"2.0.15",latestVersion:"2.0.15",updateAvailable:false`. The settings reference also lists `GROK_DISABLE_AUTOUPDATER`. The environment variable was outside the A/B test. [Settings reference](https://docs.grok.com/build/settings/reference#session-cli-and-hints).
- The update A/B probe served `2.0.15` over loopback and ran `"$D/isolated" /usr/bin/env GROK_CLI_BASE_URL="$base" grok` in isolated tmux for five seconds per case. A default start made one `GET /latest?nocache`. Adding only `--no-auto-update` or setting only `[cli] auto_update = false` produced zero requests in that window. The positive control, `"$D/isolated" /usr/bin/env GROK_CLI_BASE_URL="$base" grok update --check --json`, requested the same URL once and exited 0.
- `"$D/isolated" "$D/usr/local/bin/grok" --no-auto-update --version` and `--cwd "$D/work" inspect --json` through the same link succeeded with the binary and bin directory at mode 0555. For deployment, pin the versioned URLs and architecture digests, following the [Cursor image layout](../../workspace/Dockerfile). Put the root-owned binary at `/usr/local/share/grok/versions/<version>/agent-host` and expose `/usr/local/bin/grok`. First start unpacks and caches under writable `$GROK_HOME/runtime`. The unpacked disk footprint, cold-start latency, and any writes beside a root-owned binary during Terminal and ACP launch still need measurement. The downloaded binary alone is about 325 MB.

## 2. Terminal in tmux and its session store

The probe used tmux 3.5a, a 120×30 pane, and a dedicated `tmux -f /dev/null -S "$D/tmux.sock"` server. These are the pane commands and input path. The other CI cases replaced `env -u CI` with `env CI=true`, `env CI=`, or `env CI=false`.

```sh
"$D/isolated" /usr/bin/env -u CI grok --no-auto-update
"$D/isolated" /usr/bin/env -u CI grok --no-auto-update --no-alt-screen
tmux -S "$D/tmux.sock" list-panes -s -F '#{window_name} #{pane_dead} #{alternate_on} #{mouse_any_flag}'
tmux -S "$D/tmux.sock" send-keys -t probe:unset.0 Escape
tmux -S "$D/tmux.sock" send-keys -t probe:unset.0 y
tmux -S "$D/tmux.sock" set-buffer -b track0 'Reply with the word PONG.'
tmux -S "$D/tmux.sock" paste-buffer -d -p -b track0 -t probe:unset.0
tmux -S "$D/tmux.sock" send-keys -t probe:unset.0 Enter
tmux -S "$D/tmux.sock" capture-pane -p -t probe:unset.0
```

| Condition | Evidence | Observation |
|---|---|---|
| CI unset, `true`, empty, and `false` | Signed out | Every case had alternate screen=1 and mouse=1. Escape dismissed the sign-in picker. The directory trust screen offered `y` / `n`. After `y`, the composer rendered, pasted text appeared, and Enter moved it to `Queued 1`. |
| `--no-alt-screen` | Signed out | Alternate screen=0, mouse=1. The same input and submit path worked. |
| Prompt submitted while signed out | Signed out | `Authentication required: your session has expired or your credentials were rejected.` |
| Prompt completed | Loopback fixture | `FIXTURE-PONG` rendered, with `Ctrl+c:cancel` during the stream, `Worked for 4.1s` on completion, and the model name and `15 / 200k` in the pane. |

The imposed-ID fixture used the same paste operations in a pane launched with:

```sh
sid=09b86a77-7227-4b83-8a77-6b5b6fb6789b
"$D/isolated" grok --no-auto-update --no-memory --no-subagents --session-id "$sid"
```

The session DB was absent before submission. `$GROK_HOME/agent-host/sessions/$sid/session.sqlite` appeared while the response rendered and remained after completion. A second probe pane running `grok --resume "$sid"` while the first remained open showed `This session is open in another Grok window`. After closing the first pane, `--resume "$sid"` in a separate tmux server rendered the previous messages and completed a second fixture turn under the same ID.

`find "$GROK_HOME" \( -name updates.jsonl -o -name session.sqlite -o -name prompt_history.jsonl \)` showed `agent-host/sessions/<id>/session.sqlite` added by the Terminal, ACP, and headless routes. `sessions/<URL-encoded cwd>/prompt_history.jsonl` was also present. The probe found zero files named `updates.jsonl`. A read-only Python `sqlite3` inspection of the Terminal DB showed `ItemTable` and `cursorDiskKV`, both with `key TEXT, value BLOB`. This identifies the internal layout without treating SQLite as an integration surface.

The isolated `config.toml` registered one probe command under `[[hooks.SessionStart]]`, `[[hooks.UserPromptSubmit]]`, `[[hooks.Stop]]`, and `[[hooks.Notification]]`. It sampled the event name, ID, and transcript path and checked whether that path existed.

```toml
[[hooks.SessionStart]]
hooks = [{type = "command", command = "/usr/bin/python3 <isolated-path>/hook_fixture.py"}]
```

- On a normal resumed fixture turn, `SessionStart`, `UserPromptSubmit`, and `Stop` fired in that order. All three reported the same `session_id` and an existing `transcript_path`.
- On a new fixture conversation, `SessionStart` and `UserPromptSubmit` reported the CLI-issued UUID. The first event that reported `transcript_path` was `Stop`. A three-second delayed turn sampled every 100 ms showed the JSONL empty at some points during rendering and holding user and assistant lines at others. An assistant tail line can precede completion.
- The file is `$GROK_HOME/agent-host/projects/<cwd slug>/agent-transcripts/<id>/<id>.jsonl`. Four rows used `{role,message:{content:[{type:"text",text:…}]}}` for two user/assistant pairs. They contained neither `turn_ended` nor usage.
- `"$D/isolated" grok --cwd "$D/work" export "$sid" "$D/tui-export.md"` printed `Conversation exported` and exited 0. The Markdown contained the prompt and `FIXTURE-PONG`. `grok usage "$sid"` for the same ID returned JSON with `session.totalTokens:15` and `turns[0].primaryModelId:"track0-fixture"`.

Use submit and end-of-turn hooks as candidates for Terminal state and the JSONL for transcript display. The bundled guide's `updates.jsonl` layout differs from the measured unified build. Hook coverage for stopping, errors, cancellation, and permission waits still needs dedicated probes. The probes did not check whether `AF_SESSION_NAME` from tmux `-e` reaches hook commands, or whether global hooks also fire in `agent stdio` and in `grok -p` run inside the pane. Those routes could overwrite a Terminal slot's ID or state if they inherit its identity. CLI pin, MCP, and hook writers share `config.toml`, so adding hooks needs a locked TOML merge that preserves `[cli]`, `[mcp_servers]`, and `[[hooks.*]]`. [Session operations](https://docs.grok.com/build/features/sessions), [hooks](https://docs.grok.com/build/features/hooks).

## 3. Conversation IDs and the ACP contract

Each headless command below was a separate process in `$D/fixture-work` with the loopback fixture configured. With automatic allocation, `-p … --output-format streaming-json` emitted a UUID in the final `end.sessionId`.

```sh
sid=8b1d08c5-097c-4125-b3c1-0dda5e9e6911
"$D/isolated" /usr/bin/env TRACK0_FIXTURE_MARKER=loopback-fixture grok --no-auto-update -p 'Reply with the word PONG.' --no-memory --no-subagents --resume "$sid"
"$D/isolated" /usr/bin/env TRACK0_FIXTURE_MARKER=loopback-fixture grok --no-auto-update -p 'Reply with the word PONG.' --no-memory --no-subagents --session-id "$sid"
```

1. `--resume` with an unused ID printed `No session found with ID: …` and exited 1.
2. `--session-id` with that ID printed `FIXTURE-PONG`, exited 0, and created the DB at the requested ID.
3. Repeating `--session-id` exited 1 with `Session ID … is already in use.`. An invalid ID also exited 1 with `Invalid session ID. Must be a valid UUID.`.
4. `--resume` with the created ID printed `FIXTURE-PONG`, exited 0, and updated the same DB. Terminal launch must distinguish create from resume if it uses an imposed ID.

From cwd `$D/work`, `"$D/isolated" grok --no-auto-update agent stdio` read and wrote newline-delimited JSON-RPC. `grok --no-auto-update acp` also passed `initialize`. Prefer the help-listed `agent stdio` subcommand because it explicitly selects the transport. The alias only received the handshake in Track 0. The cwd strings below were absolute paths on the wire.

| JSON-RPC method and principal params | Evidence | Observation |
|---|---|---|
| `initialize {"protocolVersion":1,"clientCapabilities":{}}` | Signed out and loopback fixture | Protocol 1, `loadSession:true`, `promptCapabilities:{image:true,audio:false,embeddedContext:true}`, `mcpCapabilities:{http:true,sse:true}`, and `sessionCapabilities:{list:{},resume:{},close:{}}`. Signed-out `authMethods` included `id:"grok.com",name:"Cursor"`. |
| `session/new {"cwd":"$D/work","mcpServers":[]}` | Signed out and loopback fixture | Signed out, `-32000 Authentication required` with `no auth method id provided`. With the fixture, it returned `sessionId`, modes `default`, `plan`, and `ask`, and `models.currentModelId:"track0-fixture"`. |
| `session/new` with `mcpServers:[{"name":"track0-stdio","command":"/usr/bin/python3","args":["$D/mcp_fixture.py"],"env":[]}]` | Loopback fixture | The local MCP child started and processed `initialize` and `tools/list`. ACP received `_x.ai/mcp_initialized`. |
| `session/set_mode {"sessionId":"<id>","modeId":"plan"}` | Loopback fixture | Result `{}` and `current_mode_update` with `currentModeId:"plan"`. Setting it back to `default` also succeeded. The test checked the mode acknowledgement. |
| `session/prompt {"sessionId":"<id>","prompt":[{"type":"text","text":"Reply with the word PONG."}]}` | Loopback fixture | `agent_message_chunk` carried `FIXTURE-PONG`. The result contained `stopReason:"end_turn"`, `_meta.modelId:"track0-fixture"`, and 12 input / 3 output / 15 total tokens. The vendor `_x.ai/session_notification` with `turn_completed` also carried `usage`. |
| Server-initiated `session/request_permission` | Loopback fixture | `params.sessionId`, `toolCall:{toolCallId,kind:"execute",title,rawInput}`, and `options:[{optionId,name,kind},…]`. The options arrived in this order: `always-allow`, `allow-once`, `reject-once`, `reject-always`. |
| `session/cancel {"sessionId":"<id>"}` notification during the stream | Loopback fixture | The prompt finished with `stopReason:"cancelled"` and `cancellationCategory:"MidTurnAbort"`. |
| First process exits 0 on stdin EOF. A new process sends `initialize` and `session/load {"cwd":"$D/work","sessionId":"<id>","mcpServers":[]}` | Loopback fixture | User and assistant history arrived with `_meta.isReplay:true`. The result reported `_meta["x.ai/resumeQuality"].replay_disposition:"full"`. The follow-up request included previous user content. An unknown ID returned `-32603 Path not found.` with `FS_NOT_FOUND`. |

The permission fixture included `clientInfo:{name:"agent-fleet-track0",version:"0.0.0"}` in `initialize`. It used `[permission] ask = ["Bash(printf *)"]` and a fixture-generated `Shell` call. Answering server request `id:0` with `{"jsonrpc":"2.0","id":0,"result":{"outcome":{"outcome":"selected","optionId":"reject-once"}}}` gave a `tool_call_update` with `status:"failed"` and `_meta.toolNotRun:"rejected"`. The command's target file was absent.

The wire probes justify reusing the [shared ACP driver](../../workspace/agent/internal/agents/acp/driver.go) as a starting point. They expose two required design changes:

- A plain Allow currently calls `findOption(permOpts, "allow")` and takes the first substring match. With Grok's measured order this selects `always-allow`, a permanent grant. Select the once-only option using ACP `kind` or an explicit option ID for the plain action, and reserve the permanent grant for an explicit choice.
- `runTurn` reads only `stopReason` from `session/prompt` and `acp.Hooks` has no result callback. Exposing `_meta` model and token usage needs an extension to the shared driver. The vendor notification is another candidate, with usage observed only in the loopback fixture. Terminal can obtain completed-turn usage with `grok usage <id>`. The live footer has a separate display path.

The shared driver sends `mcpServers:[]` for both `session/new` and `session/load`. The successful nonempty fixture test only establishes explicit injection. Check whether `agent stdio` with the empty array reads `[mcp_servers]` from `$GROK_HOME/config.toml` and what environment survives in an MCP child. Cursor needed `${env:NAME}` references to carry injected variables. [Cursor MCP materializer](../../workspace/agent/internal/mcpreg/materialize_cursor.go).

## 4. Headless mode and directory trust

```sh
"$D/isolated" grok --no-auto-update --cwd "$D/untrusted" -p 'Reply with the word PONG.' --output-format "$fmt" </dev/null
```

| `$fmt` | Signed-out stdout and exit | Successful output and evidence |
|---|---|---|
| `plain` | Empty stdout, 1 | Loopback fixture emitted `FIXTURE-PONG` and exited 0. |
| `json` | `{"type":"error","message":"Not signed in. …"}`, 1 | Real model in §6 emitted `result`, `stopReason:"end_turn"`, `usage`, and `modelUsage`, and exited 0. |
| `streaming-json` | Same error record, 1 | Loopback fixture emitted `available_commands`, `text`, `usage`, and `end`, and exited 0. The last line included `stopReason`, `sessionId`, `usage`, and `modelUsage`. |
| `stream-json` | Empty stdout, 1 | Loopback fixture emitted `system/init`, `user`, `assistant`, and `result`, and exited 0. The init record has `model` and `session_id`. |
| `streaming-messages-json` | `system/init` with model unknown, then `result/error_during_execution`, 1 | Loopback fixture emitted `system/init`, `assistant`, and `result`, and exited 0. |
| `bogus` | Empty stdout, argument error, 2 | — |

All valid formats also printed `Error: Not signed in.` to stderr without credentials. Both JSON stream spellings are accepted and their schemas differ. [Headless reference](https://docs.grok.com/build/cli/headless-scripting).

Headless `-p` in an untrusted directory did not show the Terminal trust prompt. The loopback fixture completed a turn in the separate empty `$D/fixture-work` directory without `--trust`. A signed-out `-p … --trust` run failed on auth but wrote `trusted = true` for `$D/untrusted` in `$GROK_HOME/trusted_folders.toml`. Both the Terminal trust confirmation and the headless flag persist a decision.

## 5. Configuration, authentication, and network

The rule probe placed a harmless `AGENTS.md` under `$GROK_HOME` and under the root of `$D/work`. It created the `$D/work/child` directory and wrote a distinct probe `AGENTS.md` there so the inspection could distinguish all three scopes.

```sh
cd "$D/work"
"$D/isolated" grok mcp add track0-user -- /bin/false
"$D/isolated" grok mcp add --scope project track0-project -- /bin/false
"$D/isolated" grok mcp list --json
"$D/isolated" grok --cwd "$D/work/child" inspect --json
```

- The user MCP config is `$GROK_HOME/config.toml`. The project config was `$D/work/.grok/config.toml`. Both wrote `command = "/bin/false"`, `args = []`, and `enabled = true` under `[mcp_servers.<name>]`. Listing reported `user` and `project` scope. The probe removed its entries afterward. [MCP settings](https://docs.grok.com/build/features/mcp-servers).
- `inspect --json` reported only `$GROK_HOME/AGENTS.md` in `projectInstructions` before trust. After pressing `y` in the Terminal, it also listed the repository and cwd files with `scope:"project"`. Use `$GROK_HOME/AGENTS.md` as the candidate for shared user instructions. [Rule discovery](https://docs.grok.com/build/features/project-rules).
- `"$D/isolated" grok --no-auto-update login --device-auth` printed a `cursor.com` approval URL and waited for approval. It displayed no short device code. The URL's `redirect_uri` was the relative path `/loginDeepControl`. After the user approved in their own browser, the CLI exited 0, confirming that remote approval worked without a localhost callback. The Terminal picker also opened Cursor browser auth when `Sign in with Grok` was selected. Treat this browser path as transitional. A switch to the short device code described in the bundled guide would break browser-URL-only extraction. Check a non-interactive status command for `GET /connections`, the files a staged HOME needs to carry over, coexistence with `kind=cursor`, and the policy for `XAI_API_KEY` before choosing the production login flow.
- Before approval, the probe saw `$GROK_HOME/auth.json.lock`. After approval, in an isolated environment with no inherited D-Bus session variables, `find "$GROK_HOME" -maxdepth 2 -name auth.json -printf '%m %P\n'` returned `600 auth.json`. The bundled `02-authentication.md` also describes mode 0600 for `auth.json`, `mcp_credentials.json`, and `auth-xai-subscription-token.json`. The credential write probe only checked `$GROK_HOME` to depth two. XDG and CURSOR_CONFIG_DIR writes were not audited. The file contents were left unopened. After measurement, `"$D/isolated" grok --no-auto-update logout` printed `Logged out` and left a two-byte auth file. The default `.grok` tree is the candidate for the file-browser denylist. A custom `GROK_HOME` outside `~/.grok` escapes that static entry and needs an explicit design.
- `curl -sS --max-time 8 -o /dev/null -w '%{http_code} %{url_effective}\n' "https://$host/"` returned `grok.com` 200, `auth.x.ai` 403, `cli-chat-proxy.grok.com` 404, `api.x.ai` 421, and `docs.grok.com` 308. These were root-path HTTP responses. The probe did not trace the destination hosts contacted by live OAuth and inference. The installer, latest version, and published checksums returned 200 on both `x.ai` and `storage.googleapis.com`. Use `x.ai` for managed distribution and updates. The built-in [egress policy](../../control-plane/internal/egresssrv/policy.go) deliberately excludes the general-purpose upload endpoint `storage.googleapis.com`, so deployment cannot depend on the fallback. The vendor lists `auth.x.ai` for login, `cli-chat-proxy.grok.com` for inference, and `api.x.ai` for API-key access. [Enterprise network requirements](https://docs.grok.com/build/enterprise#network-requirements).

## 6. Real-account turns (2026-12-11)

The user approved browser login for the isolated 2.0.15 install. The fixture model configuration had been restored and the CLI received no API key. The account's plan was not recorded. Free-plan limits and model availability remain unmeasured. [Agent-kind integration traps §20.3](../build/20-add-an-agent.md#203-the-traps-that-have-actually-bitten).

### Terminal (CLI)

```sh
sid=20b798cc-c2a5-4546-a869-301f0838acba
tmux -f /dev/null -S "$D/live-tui.sock" new-session -d -s live -x 120 -y 30 -c "$D/work" "$D/isolated grok --no-auto-update --no-memory --no-subagents --session-id $sid"
tmux -S "$D/live-tui.sock" set-buffer -b probe 'Reply with exactly TUI-VERIFIED-451. Do not use tools.'
tmux -S "$D/live-tui.sock" paste-buffer -p -d -b probe -t live:0.0
tmux -S "$D/live-tui.sock" send-keys -t live:0.0 Enter
"$D/isolated" grok --no-auto-update --cwd "$D/work" usage "$sid"
```

The pane displayed `TUI-VERIFIED-451` and `Worked for …`. The usage query returned `primaryModelId:"grok-4.7"`, `inputTokens:13447`, `outputTokens:44`, and `totalTokens:13491`. After closing the pane, a fresh process launched on a separate tmux server in the same cwd with `--resume "$sid"` redisplayed `TUI-VERIFIED-451`.

### Managed transport (ACP)

The probe ran `"$D/isolated" grok --no-auto-update agent stdio` from `$D/work`. Each child received `initialize {"protocolVersion":1,"clientCapabilities":{}}`. The first received `session/new {"cwd":"$D/work","mcpServers":[]}` and returned an ID and `models.currentModelId:"grok-4.7"`. A fresh child received `session/load {"cwd":"$D/work","sessionId":"<returned-id>","mcpServers":[]}`. Each prompt used `{"sessionId":"<returned-id>","prompt":[{"type":"text","text":"<prompt below>"}]}` as its params.

| Process | Prompt text | Observed answer and result |
|---|---|---|
| Initial process | `Remember CINNAMON-MANGO-731. Reply with exactly ACP-VERIFIED-612. Do not use tools.` | `ACP-VERIFIED-612`, `end_turn`, `grok-4.7`, 15,041 input / 747 output / 15,788 total tokens. |
| Fresh process after stdin EOF and exit 0 | `Reply with exactly the phrase I asked you to remember. Do not use tools.` | Load reported `replay_disposition:"full"` and replayed the first answer. The follow-up returned `CINNAMON-MANGO-731`, `end_turn`, `grok-4.7`, 15,848 input / 55 output / 15,903 total tokens. |

Both paths met the real-answer criterion in [§20.1](../build/20-add-an-agent.md#201-decide-three-things-first).

### Headless JSON

```sh
"$D/isolated" grok --no-auto-update --no-memory --no-subagents --cwd "$D/fixture-work" -p 'Reply with exactly HEADLESS-VERIFIED-193. Do not use tools.' --output-format json </dev/null
```

The CLI exited 0 with `result:"HEADLESS-VERIFIED-193"` and `stopReason:"end_turn"`. JSON included `usage` and `modelUsage["grok-4.7"]`. The latter had `inputTokens:12115`, `outputTokens:44`, and `cacheReadInputTokens:1152`.

Live-model coverage did not include tool execution, permission UI or responses, cancellation, a mode switch, hook observation, a second Terminal turn after `--resume`, or first start in an untrusted directory. The ACP follow-up after `session/load` was a real turn as recorded above.

## 7. Open checks before the ADR

- **Managed driver.** Resolve the plain Allow option safely and decide whether to expose prompt-result usage through a shared-driver extension or a validated vendor notification. Probe `--model` on `agent stdio`, model listing, bypass and plan semantics beyond acknowledging the mode ID, and startup in an untrusted cwd. Test the shared driver's empty `mcpServers` calls against config loading and environment propagation into MCP children. Verify whether ACP produces a transcript beyond the session DB and inventory `sessionUpdate` replay variants, including tool and permission events.
- **Session ownership.** The observed "open in another Grok window" lock affects the design. Test lock release after ACP stdin EOF, SIGTERM, and a crash and after Terminal stop. Test resume and switching drivers against the same ID. Use [Kiro's lock-aware driver](../../workspace/agent/internal/agents/kiro/driver.go) as a reference for a bounded attach and safe handling of a transient lock. If Terminal needs imposed IDs, design recovery for stopping before the first prompt creates the DB.
- **Terminal delivery and state.** Compare literal typing plus Enter with the paste route used by `agents.PromptPaste`. Measure the newline and graceful-stop keys, collect exact footer and permission strings for `PaneModeReader` and `ModalProbe`, and verify trusted-folder pre-seeding via `trusted_folders.toml` or `--trust`. Probe completion, failure, cancellation, and permission-wait hook transitions. Verify `AF_SESSION_NAME` propagation through tmux `-e`, isolate Terminal hooks from ACP and headless processes in the same pane, and provision hooks through a locked TOML merge. Confirm that the first `Stop` remains the earliest transcript path for a fresh session.
- **Authentication and egress.** Trace the live sign-in and inference destinations and test them under workspace egress enforcement, with x.ai as the distribution source. Verify non-interactive connection status, URL and device-code flows, staging HOME promotion, credential storage and browser denial for all relevant paths, Cursor coexistence, and API-key policy. Verify Free-plan model and route limits.
- **Install and first start.** Verify the environment-variable updater control and the collision-free binary-only layout. Measure arm64 execution and a root-owned image's first Terminal and ACP start, including runtime-disk cost, cold-start latency, and writes near the executable.

Follow-ups: #6110, #6130. Continued in [141](141-grok-agent-kind-preadr.md), the pre-ADR checklist results.
