---
audience: "anyone who wants their own Claude Code skills, hooks and subagents in the workspace too"
source_of_truth: "the workspace's Claude Code configuration directory ($CLAUDE_CONFIG_DIR), and the Console's Settings > Skills"
---

# Bring your Claude Code setup

English | [日本語](bring-claude-setup.ja.md)

Copy skills, subagents and hooks from your local `~/.claude` into the Claude Code configuration directory to use them in workspace sessions. Inspect personal skills from Console settings.

## Configuration locations

Use Console settings or files, depending on the configuration type.

| Local configuration | Workspace location |
|---|---|
| The global `CLAUDE.md` | ⚙Settings → Agent instructions ([Configure agent instructions](instructions.md)) |
| MCP server configuration | ⚙Settings → MCP servers (used by sessions) ([Add an MCP server to your sessions](../integrations/mcp-servers.md)) |
| Skills, subagents, hooks | Files in the configuration directory (the table below) |

The configuration directory is `/var/lib/af/claude`. It can differ per deployment, so check by running `echo $CLAUDE_CONFIG_DIR` in a shell.
It is the counterpart of `~/.claude` on your own machine.

| Configuration | Location | Shared with the team |
|---|---|---|
| Hooks, skills and subagents for the team | The repository's `.claude/` (committed) | Yes |
| Your skills | `<config folder>/skills/<name>/SKILL.md` | No |
| Your subagents | `<config folder>/agents/<name>.md` | No |
| Your hooks | The `hooks` key of `<config folder>/settings.json` | No |

- Claude reads these **when a session starts**. A change applies to sessions started afterwards.
- Agent Fleet does not inspect these files. Verify imported configuration in a session before relying on it.
- Skills in `skills/` also appear in the session view's skill picker.
- The directory uses dedicated storage and persists across workspace stops, starts, [recreation](../workspace/recreate.md) and home cleanup.

## Edit configuration files

Edit from a shell or a Terminal (CLI) session. The Console's file browser does not show this folder, because it also holds sign-in data.

> [!WARNING]
> - Never copy `.credentials.json` or `.claude.json` anywhere.
> - Do not put API keys or tokens in `settings.json`, in your hooks' commands or in a committed `.claude/`. The same goes for `env` and command lines.
> - Sign-ins and credentials belong in **⚙Settings → Agents → Model credentials**, and those of other services in **⚙Settings → Connections**.

You can also ask an agent to edit them. An agent touches these files only when asked, and only your personal skills, subagents and hooks.
Credentials and Agent Fleet's own hook entries are off-limits to agents too.

## Inspect skills

**⚙Settings → Skills** lists each agent's personal skills, read-only. Besides Claude, Codex, OpenCode and Muse each have their own tab.

![The Claude tab of Skills: the folders read (/var/lib/af/claude/skills and commands), your skills, a command shown as shadowed, and an Agent Fleet skill](../../assets/agents-skills-en-light.webp)

| Item | Description |
|---|---|
| Folders read | The folders the agent reads skills from. One that does not exist yet is marked "**not created**", so you know where to create it. |
| Your skills | Lists the personal skills installed in the configuration directory. |
| Agent Fleet skills | Skills Agent Fleet writes at every start (`af-*`). Edits to them are overwritten. |
| Bundled with the CLI | Skills built into the CLI. They have no files. |

- A lower-priority skill with a duplicate name appears struck through and marked "**shadowed**". The view identifies the higher-priority copy.
- Open a skill for its path, its `SKILL.md` and the other files in its folder.
- Cursor, Antigravity, Kiro and Copilot have no personal skills folder.

Skills kept in a repository are not listed here. Right-click the repository in the left pane and open "**Skills…**" to see,
per agent, the folders it reads, the higher-priority copy and the files' contents. You can also check how the list changes when a session starts in a subdirectory.

## Configure hooks

- **Do not edit Agent Fleet's hooks.** `settings.json` holds entries that report session state to the Console:
  the ones whose command runs `session-status` or `session-push-notification`. Without them that session's state no longer shows in the Console (the Agent adds them back at start).
- The `PreModelSwitch` entry that keeps `/model` from stopping at claude's "Switch model?" is Agent Fleet's too. After a switch, the next message rereads the whole history at the uncached price.
- Turn the RTK entry (`rtk hook claude`) on and off with RTK on the Claude Code card, not by editing ([Check prices and usage](usage.md#save-tokens-with-rtk)).
- **Your own hooks and other keys stay.** A hook of yours on the same matcher (`Bash`, say) survives RTK being switched on and off.
- **Do not put the word `session-status` in a command.** It would be mistaken for an Agent Fleet entry.
- **Write them for the workspace.** You can rely only on what the image has (bash, jq, node, python) and what you installed into `~/.local` yourself.
  `/usr`, `/opt`, `/tmp` and the like revert to the image, so store scripts in your home directory.
- **Start `claude -p` from a hook as `env -u AF_SESSION_NAME claude -p …`.** Otherwise the child claude's activity is reported as the parent session's, which can cause incorrect session state.
  Run your hook once and check that the session's state stays right.

## Related

- [Configure agent instructions](instructions.md)
- [Add an MCP server to your sessions](../integrations/mcp-servers.md)
- [Connect Claude](claude.md)
