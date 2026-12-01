# 139. Skills over MCP: what each agent kind does with a skill-serving server (2026-12-01)

status: **Measured.** Issue #5625, for [ADR 0147](../decisions/0147-skills-over-mcp.md).

## Summary

- **claude takes MCP skills only when both `DISABLE_TELEMETRY` and
  `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` are unset.** The workspace image sets both, so no claude
  session on af gets MCP skills today, including one with Remote Control on, which unsets only the
  second variable. With both unset, the skill is listed, loaded and used end to end.
- **opencode takes them with `experimental.mcp_skills: true`**, asks for a permission bound to the skill's
  digest before it loads one, and validates `resources/read` strictly: a result without `ttlMs` and
  `cacheScope` fails the load.
- **codex, cursor, kiro and muse do not take them.** All four speak the `initialize` era only, so they
  never see the extension. codex and cursor call `tools/list` even when the server declares no `tools`
  capability, and a `-32601` answer makes the server unusable in both.
- copilot and agy were not measured (below).

## Method

A fake stdio MCP server (Python, about 120 lines, kept out of the tree) that declares
`io.modelcontextprotocol/skills` and `resources`, **no `tools`**, and serves one skill, `probe-skill`,
whose `SKILL.md` holds a word found nowhere else. It answers both `server/discover` and `initialize`,
logs every request, and answers `tools/list` with `-32601` (one codex run used an empty list instead,
noted below). Each CLI got the server through its own per-run or project-scope configuration
(`--mcp-config --strict-mcp-config`, `OPENCODE_CONFIG_CONTENT`, `codex exec -c mcp_servers…`, a
project `.cursor/mcp.json`, `.kiro/settings/mcp.json`, `muse mcp add --project`), never the user's
global configuration and not through the af registry. What the server saw is the evidence; the model's
answer is only a cross-check. Model turns used the cheapest model each kind offered.

So this measures each CLI, not af's materialisation or the OAuth relay. The relay was measured
separately on 2026-11-30 (opencode 2.4.3 through `mcpreg`'s relay: listed and fetched).

## Results

| Kind | Version | Era used | `skills/list` | `SKILL.md` read | Skills-only server |
|---|---|---|---|---|---|
| claude, image environment | 2.1.333 | `server/discover` | no | no | connected (`/mcp` shows ✔); only `server/discover`, `resources/list` |
| claude, `NONESSENTIAL_TRAFFIC` unset (what Remote Control does) | 2.1.333 | `server/discover` | no | no | same |
| claude, both variables unset | 2.1.333 | `server/discover` | yes | yes | listed as `skprobe:probe-skill` (`mcp · ~30 tokens`); a Haiku 5.5 turn loaded it and answered the word |
| opencode, `experimental.mcp_skills: true` | 2.4.3 | `server/discover` | yes | yes | a Haiku 5.5 turn loaded it and answered the word, once the skill was allowed |
| codex | 0.172.0 | `initialize` | no | no | `tools/list` → `-32601`: retried, the model reports no such server. With an empty tool list: connected, no skill |
| cursor | 2026.12.01-2cce722 | `initialize` | no | no | `tools/list` → `-32601` four times; the model reports no such server |
| kiro | 3.3.0 | `initialize` | no | no | connected, no `tools/list`; no skill |
| muse | 1.4.25 | `initialize` | no | no | connected (`resources/list`, `resources/templates/list`), no `tools/list`; the model reports no such server |

The claude binary on `PATH` was 2.1.333 (the member's opt-in self-update), one patch above the image pin
2.1.332; the documented minimum is 2.1.331.

### claude

- Vendor documentation lists the same gate: MCP skills need feature-flag fetching, and any of
  `CLAUDE_CODE_DISABLE_FEATURE_FLAGS`, `DISABLE_TELEMETRY`, `DO_NOT_TRACK` or
  `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` turns fetching off. The measurement agrees on both
  variables the image sets.
- In auto mode the load needed no prompt ("Allowed by auto mode"). In Manual mode
  (`--permission-mode default`) the prompt shows the server's description, the digest prefix and
  three choices: "Allow once", "Allow this version of skrotA:probe-skill (saved in your user settings)",
  "Deny". The saved approval names `<server key>:<skill>`, so a server whose config key changes (af's
  own server rotates `af_<hex>` on every Agent boot) would need the approval again. "Allow this
  version" was not chosen, to keep the member's settings untouched, so this is read from the prompt
  and not measured across a restart.
- claude read `resources/read` results without `ttlMs` / `cacheScope` without complaint.

### opencode

- The first run failed the load: `Invalid result for resources/read: … ttlMs … expected number …
  cacheScope … expected one of "public"|"private"`. In the 2026-07-28 era `resources/read` is a
  cacheable result too. The fake was fixed; any af server that serves skills must send both fields on
  `resources/read`, not only on lists.
- A skill load is a permission request named with the digest
  (`skprobe:probe-skill@sha256:…`). `opencode run` auto-rejects it; `"permission": {"skill":
  {"skprobe:*": "allow"}}` let it through. A managed opencode session would surface the request to
  whatever answers its permissions.

## Not measured

- **copilot 1.0.117**: not logged in to Copilot in this workspace; the run stops at authentication
  before any MCP server starts.
- **agy 1.5.20**: `agy --version` fails with `CRNGT failed.` in this workspace.
- **lcpp**: not tried.
- **claude on the `bedrock` routes**: excluded by vendor documentation (third-party provider, no
  feature-flag fetching); not reproduced.
- **claude through af's registry and the relay**: the server was given per run. The relay is
  byte-transparent and was measured with opencode.

## What this changes

- ADR 0147's "members can use skill-serving servers in claude today" is wrong for every claude session
  af starts. The owner decided af unsets both by default, with a deployment opt-out (the ADR's note, #5632).
- A server that serves skills and no tools is a trap for the `initialize`-era kinds: codex and cursor
  call `tools/list` regardless and drop the server on `-32601`. The connection test (ADR 0147 decision
  1) should say which kinds will not see such a server.
- The Control Plane's skills (ADR 0147 decision 3) must put `ttlMs` and `cacheScope` on
  `resources/read` results, or opencode refuses them.
