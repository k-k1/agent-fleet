# 0147. Skills over MCP in three directions: take skills from registered servers, keep the session's own `af` on files for now, and serve tool-gated skills from the Control Plane's `/mcp`

English | [日本語](0147-skills-over-mcp.ja.md)

- Status: **proposed** (2026-12-01). Documentation only: nothing is built. The Context facts were
  measured or read on 2026-11-30 and 2026-12-01 against checkout `01825eb16`.
- Follow-ups: #5632
- Related: [0031](0031-mcp-registry.md) (the registry and the connection test) /
  [0032](0032-mcp-2026-07-28.md) (the protocol era the extension requires) /
  [0119](0119-mcp-client-oauth.md) (the OAuth relay that direction 1 rides on) /
  [0006](0006-mcp-unified.md) (the Control Plane's `/mcp` and PAT scopes) /
  [0135](0135-mcp-tool-naming.md) (tool names, which skill text refers to)

## Context

### The extension

Skills over MCP (SEP-2640, Final; the extension specification is Beta) lets an MCP server ship
Agent Skills alongside its tools. What matters here:

- The extension id is `io.modelcontextprotocol/skills`. A server declares it under
  `capabilities.extensions` in its **`server/discover`** answer, so it exists only in the 2026-07-28
  era; an `initialize`-era session never sees skills. A server that declares it MUST implement
  `skills/list` and `skills/get` and MUST also declare the base `resources` capability.
  `directoryRead` (default false) adds `resources/directory/read`.
- `skills/list` is paginated and cacheable (`ttlMs`, `cacheScope`). Each entry carries the
  `SKILL.md` URI, the frontmatter as JSON, and `resources`: every file once, with a
  `sha256:` digest and size, or the string `"dynamic"`. Files are read with plain `resources/read`.
  URIs are `skill://<skill-path>/<file-path>`, the last segment of `<skill-path>` equal to the
  frontmatter `name`.
- `skills/get` MUST answer for every skill the server serves, listed or not, and `-32602` for one it
  does not serve.
- Hosts verify digests, never prefetch, bind approvals to the digest set, ignore `allowed-tools`
  and hooks of MCP-origin skills unless the user approves them, never let an MCP skill shadow a
  local one, and never let a skill from server A read from server B. Skill text is untrusted model
  input.
- There is no `list_changed` for skills: a host notices a change by listing again.

### The clients af runs

| Kind | Takes skills from MCP? | Conditions that bite af |
|---|---|---|
| `claude` (pinned 2.1.332) | Yes, public beta from 2.1.331 | Interactive terminal sessions only; `claude -p`, the Agent SDK, a custom `ANTHROPIC_BASE_URL`, `apiKeyHelper`, `ANTHROPIC_AUTH_TOKEN` and cloud providers are excluded. On by default for a Pro/Max/Ultra `/login` and a long-lived token; off for a Team/Enterprise `/login` until the organisation turns it on (`disableDirectMcpSkills: false` in managed settings); rolling out for an API key. Names are `<server>:<skill>`; approvals and `Skill(mcp__<server>__*)` rules are keyed on the server name. At most 100 skills per server. |
| `opencode` (pinned 2.4.3) | Yes, behind `experimental.mcp_skills: true` | Measured through af's OAuth relay with a local fake server: with the flag on, the skill is listed by `/api/skill` and its `SKILL.md` is fetched; with it off the server connects and no skill appears. No model turn was run. |
| `codex` (pinned 0.172.0) | No | The upstream request for SEP-2640 support was open on 2026-11-30. |
| `agy`, `copilot`, `kiro`, the others | Not known | Not surveyed. |

claude has no managed driver (`agents/claude/route.go`): every claude session is a Terminal launch,
so the `claude -p` exclusion does not touch sessions. The `bedrock` and `bedrock-deployment`
routes reach claude as a cloud provider through the AF route gateway and are excluded.

### What af has today

- **Registered servers.** The registry (ADR 0031) materialises user and tenant servers into each
  CLI's own config; OAuth servers go through the workspace relay, which passes bytes through
  (ADR 0119). A wire probe of `server/discover`, `skills/list`, `skills/get` and `resources/read`
  of `SKILL.md` and a reference file passed through the relay unchanged.
- **The connection test** (`mcpreg.Probe`) always ends with `tools/list` and reports a tool count.
  A fixture that declared Skills and Resources but no Tools was reported as a failure.
- **The session's `af` server** (`mcpx/mcp_stdio.go`) answers `server/discover` with the `tools`
  capability only. Its config key is minted afresh on every Agent boot as `af_<8 hex>`
  (`mcpreg/af_server_name.go`), so a repository's `.mcp.json` cannot shadow it. Its tool set is
  decided per session by launch flags (`--self-report`, `--peer-messaging`, `--agent-memory`, …).
- **The fleet skills** (`internal/fleetskills`) write each `workspace/notes/<topic>.md` as
  `af-<topic>/SKILL.md` into the user skills root of claude, codex and opencode at every start. The
  roots are per user, shared by every session of that user, so the content cannot vary per
  session.
- **The Control Plane's `/mcp`** (`control-plane/internal/mcpsrv`) answers `server/discover` with
  `tools` only, filters `tools/list` by the principal's scope and live role (`toolsFor`), and serves
  a memory-only handler set at `/mcp/memory`. claude.ai connectors and local CLIs connect to it with
  a PAT or OAuth.

## Decision

Skills over MCP is three separate pieces of work, one per direction. They share the protocol and
nothing else: who writes the skill, who is trusted, and which code changes all differ. Build them
in the order 1 → 3; direction 2 is defined here and waits for its trigger.

### 1. Registered servers → sessions: let skills through and make them visible

af does not parse, cache or rewrite skills from a registered server, and adds no switch of its
own. The CLI is the host in the specification's sense and already owns the controls the
specification asks for: digest checks, approvals bound to a version, naming that keeps local skills
unshadowed, and an on/off decision. claude ships those controls in a public beta, on by default for
individual plans and behind an organisation switch for Team and Enterprise. A second switch in af
would be a second host that answers to nobody, and one more place for a member to find the feature
off.

- **Transport: no change.** The relay is byte-transparent and was measured to carry every method.
- **Connection test.** `mcpreg.Probe` reads `capabilities.extensions` from `server/discover`. When
  `io.modelcontextprotocol/skills` is present it calls `skills/list` (first page only) and adds
  `skillCount` and `skills` (names) to `ProbeResult`. When the server declares no `tools`
  capability it skips `tools/list` instead of failing. A server is OK when it lists tools, skills
  or both. An `initialize`-era answer reports no skills.
- **Console.** The registry row and the test result show the skill count next to the tool count.
  The skill names are listed so an administrator sees what a tenant-distributed server will put in
  every member's sessions.
- **opencode.** af writes nothing. While opencode keeps the feature behind
  `experimental.mcp_skills`, it is off for af's sessions as it is for any opencode user. A member who
  wants it sets the key in their own opencode config: af edits only the `mcp` map of that file and
  never removes a key it did not write. When opencode turns the feature on by default, sessions get
  it with the next version pin and nothing in af changes. Each opencode bump re-checks the default
  and updates the guide's capability row.
- **claude.** af does not override Claude's own switch. For a Team/Enterprise login the
  organisation decides; af documents the setting and does not inject `disableDirectMcpSkills`.
  Whether `--managed-settings` is a source that setting obeys is unmeasured, and
  `crossSessionInbound` already showed that not every key takes effect there.
- **Guide.** A row in the `guide/ref/` capability table for "skills from MCP servers" per kind,
  and a short task page: which kinds take them, the claude login and route conditions, and that a
  skill can make the agent run code.

### 2. The session's `af` server → sessions: stay on files until a skill needs the session

The fleet skills stay the canonical route for af's own procedures, and the `af` server does not
declare the extension yet.

Serving them over MCP today would reach fewer agents for the same text: codex reads the files and
not MCP skills, claude loses them on the excluded routes and logins, and opencode needs an
experimental flag. Serving them both ways puts two copies in front of claude
(`af-agent-fleet` and `af_1a2b3c4d:agent-fleet`), which is the shadowing the specification tells
hosts to avoid. And the rotating server name makes the MCP copy's name, its "Allow this version"
approval and any `Skill(mcp__af_…__*)` rule last only until the next Agent boot.

The trigger is a skill whose content depends on the session — one that is only right when
`watch`, peer messaging or agent memory is offered, which a per-user file cannot express. When it
comes, the shape is:

- `mcpStdioDiscoverResult` adds `extensions: {"io.modelcontextprotocol/skills": {}}` and
  `resources: {}`; `dispatchMCPStdio` gains `skills/list`, `skills/get`, `resources/list` and
  `resources/read`.
- The skills are files in the Agent binary (`go:embed`), each with an af-side list of the tools it
  needs. A skill is served only when every tool it needs is in `mcpStdioToolList()` for this
  session; `skills/get` and `resources/read` apply the same filter and answer `-32602` otherwise.
- URIs use a fixed authority, `skill://agent-fleet/<name>/…`, so the content's identity does not
  rotate even though the config key does. `cacheScope` is `private`.
- No skill that the files already carry is served here, so one procedure has one copy.
- Before building, measure on claude whether a rotating server name re-prompts in Manual mode on
  every boot, and decide whether that is acceptable or the `af` key needs a stable alias.

### 3. The Control Plane's `/mcp` → outside clients: serve skills gated by the same scopes as tools

This is where Skills over MCP adds something no file can: a person who connects claude.ai or their
own claude to af gets the procedures with the tools, and af updates both together.

- **Declare.** `mcpDiscoverResult` adds the extension (no `directoryRead`) and `resources: {}`. The
  `initialize` answer is unchanged.
- **Methods.** `skills/list` (one page; the set is small), `skills/get`, `resources/list` (the skill
  files) and `resources/read`, in `dispatchMCPMethod`. `cacheScope` is `private` because the set
  depends on the principal; `ttlMs` matches `tools/list`.
- **Source.** Skill directories under `control-plane/internal/mcpsrv/skills/<name>/`, embedded with
  `go:embed`. Digests and sizes are computed once at start from the embedded bytes. Each skill has
  an af-side manifest entry naming the tools it uses; it is never written into the frontmatter,
  because `metadata` keys under `io.modelcontextprotocol/` are reserved and other keys reach the
  model.
- **Gate.** A skill is visible to a principal only when every tool it names is in
  `toolsFor(ctx, prin)`. `skills/get` and `resources/read` re-run the same check per call and
  answer `-32602` for a skill the principal cannot see, so a demoted PAT loses the skill as it loses
  the tool. `/mcp/memory` serves only skills whose tools are all memory tools.
- **Content rules.** English, no `allowed-tools`, no hooks or scripts, tool names unprefixed (the
  client adds its own prefix, ADR 0135), no brand, host or tenant names, so the release scan covers
  them like any other file. A test checks that every tool a skill's text names is in its manifest
  entry, and every manifest tool exists.
- **First skills: one read, one write.**
  - `check-sessions` (`read`): find the session (`list_my_sessions`), read where it stands
    (`get_session_status`, then `get_session_output`) and answer in a sentence: running, waiting
    for input, finished or failed.
  - `delegate-task` (`write`): hand a task to a new session and follow it — pick the repository and
    model (`list_repos`, `list_models`), start it (`create_session`), read its progress with the
    `read` tools, answer it (`send_to_session`) and stop it when done (`stop_session_after_turn`).
  `/mcp` has no `watch`, so neither skill tells the model to wait on one; they say to check again
  when the user asks. A principal with only `read` scope sees `check-sessions` alone, because
  `delegate-task` names `write` tools.
- **Rules for a write skill.** It never tells the model to skip the client's own approval of a tool
  call or to act without the user's request. It states the user's request back before
  `create_session` and `send_to_session`. Tools that delete or purge (`delete_*`,
  `purge_cleanup_archive`) and admin tools are in no first skill.
- **Record.** `skills/get` and `resources/read` go into the existing call record with the skill
  name, so an administrator can see which skills were loaded and by whom.
- **Guide.** The page for connecting claude.ai or claude to af says that the connector's skills need
  **Skills over MCP** turned on by an organisation Owner on Team and Enterprise plans.

## Options rejected

| Option | Why rejected |
|---|---|
| One decision for all three directions | The trust and the code differ per direction. A single switch would either expose tenant-distributed skills before anyone looked at them or hold back af's own read-only skill for no reason |
| af parses and caches registered servers' skills (a proxy host) | Duplicates the CLI's digest checks and approvals, and ADR 0119 keeps the relay transport-only. The measured relay already works |
| Turn `experimental.mcp_skills` on for every opencode session | It is opencode's experimental flag, and its name and behaviour may change in any release. opencode is moving the feature towards a default; af follows that default instead of running ahead of it |
| A tenant setting in af that turns skills from MCP servers on or off | The CLI already owns the decision and the controls (decision 1). For claude the organisation already has a switch, and for opencode the switch is opencode's own flag; an af setting would only add a third place where the feature can be off |
| Move the fleet skills to the `af` server now | Reaches fewer kinds (codex, the excluded claude routes) and the rotating name breaks approvals; see decision 2 |
| Serve the fleet skills over both files and the `af` server | Two copies of one procedure in claude's list, the shadowing the specification forbids hosts to allow silently |
| Give the `af` server a stable name to fix approvals | Reopens the `.mcp.json` shadowing that the rotation exists to prevent. Measure first (decision 2) |
| Put skills in the Control Plane database, editable by administrators | An administrator could then push model instructions to every connected client. Repository files keep skill text reviewed and scanned like code; a tenant-authored skill is a separate decision |
| Gate `/mcp` skills by scope alone | Scope ranks do not say which tools a hidden agent kind or a demoted role removes. Gating on the tool list reuses the one filter that already answers that |
| `directoryRead` on `/mcp` | The skills are listed with complete resource sets; directory reads add a method and a test surface for nothing |

## Consequences

- Direction 1 is small and independent: the probe, two Console fields and the guide. Members can
  use skill-serving servers in claude today without it; with it they can see what they registered.
  opencode members get skills when opencode turns them on by default, or earlier by setting the
  flag themselves.
- Direction 3 adds four methods and an embedded skill set to the Control Plane. Each skill is a
  promise about tools, held by a test, so renaming a tool breaks the build instead of the skill.
- Direction 2 costs nothing now and has a written shape for when it is wanted.
- af cannot see whether a claude session actually loaded a registered server's skill. The CLI
  decides; af only shows what the server offers.

## Note 2026-12-01 (#5625): measured support per kind

Measured in [log/139](../log/139-skills-over-mcp-agent-support.md). This corrects the Context table:

- **claude**: the workspace image sets `DISABLE_TELEMETRY=1` and
  `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, and either one turns off the feature-flag fetching
  that MCP skills need. No claude session af starts gets MCP skills, with Remote Control on or off.
  With both unset, 2.1.333 listed, loaded and used the skill. The Consequences line "members can use
  skill-serving servers in claude today" does not hold until af changes the environment.
  **Owner decision:** af unsets both variables for the claude sessions it starts, by default, and a
  deployment that wants the old hardening (restricted networks, privacy policy) keeps them set through
  an opt-out, which also leaves Remote Control off. `DISABLE_ERROR_REPORTING` stays set. Cross-session
  messaging stays closed by launch settings, not by these variables. Built in #5632.
- **opencode 2.4.3**: works with `experimental.mcp_skills`, asks a digest-bound permission per skill,
  and refuses a `resources/read` result without `ttlMs` and `cacheScope`. Decision 3 (and decision 2,
  if built) sends both on `resources/read`.
- **codex 0.172.0, cursor, kiro 3.3.0, muse 1.4.25**: `initialize` era only, no skills. codex and
  cursor drop a server that answers `tools/list` with `-32601`, so decision 1's connection test also
  names the kinds that will not see a skills-only server.
- copilot and agy were not measured.
