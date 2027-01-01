---
audience: "anyone who wants to drive workspace sessions from a local Claude client"
source_of_truth: "the Console's Settings > \"MCP tokens\" screen"
---

# Drive your workspace from an external Claude

English | [日本語](external-claude.ja.md)

Issue an API token to monitor workspace sessions and send follow-up instructions from Claude Code or Claude Desktop on your local machine—for example, to check on running sessions remotely.

## Overview

| User action | Agent action |
|---|---|
| Issue a token in the Console. | — |
| Register the token in your local Claude client. | Your local Claude reads and drives sessions through the workspace's MCP tools. |
| Prompt your local Claude client. | The workspace session receives the instruction marked as a "Via MCP" request. |
| Revoke tokens that are no longer needed. | — |

The workspace serves MCP at `https://<your Console address>/mcp`. Every call is authorized against your current role at the time of the request.

> [!NOTE]
> A token drives Agent Fleet sessions. To work on the files and compute of your workspace from Claude Code Desktop or Codex Desktop on your own computer, use [SSH to your workspace](../workspace/ssh.md) instead.

> [!NOTE]
> You can also connect without issuing a token by signing in and approving access on the consent page. This is recommended for `claude.ai` and ChatGPT ([Connect a remote MCP client by signing in](oauth-client.md)).

## Issue a token

Open **⚙ Settings** → Connections → "**MCP tokens**" under **Access from outside**. Until you have a token, the page is under "**Add a connection**". It works with the workspace stopped.

1. Configure the fields below and click "**Issue token**".

   | Field | Selection |
   |---|---|
   | Name | Display name shown in the token list (for example, `laptop-claude`). |
   | Endpoint | Choose "**/mcp: sessions, memory and admin tools**" (default) or "**/mcp/memory: Agent Fleet memory only**". |
   | Scope | Choose "**read (view only)**", "**write (drive sessions)**" (default), or "**admin:dangerous (elevated / admin)**". |
   | Expiry | Choose "**90 days (default)**", "**30 days**", or "**365 days**". |

2. The banner "**Token issued (you can't see it again once you close this).**" appears. Because the token is displayed only once, click "**Copy token**" to save it immediately.
3. A `.mcp.json` snippet for Claude Code is shown in the same panel; click "**Copy .mcp.json**" to copy it.

![The "MCP tokens" page right after issuing: the token, the warning not to give it to sessions, a .mcp.json template for Claude Code, and below it the list of tokens](../../assets/outside-token-issued-en-light.webp)

- The `write` scope is sufficient for driving sessions remotely.
- You cannot select a scope exceeding your own permissions. `/mcp/memory` does not offer `admin:dangerous`.
- A token works only on the endpoint it was issued for. Check the **Endpoint** column in the list to confirm.
- Non-expiring tokens are not supported. If an operator configured a shorter maximum lifetime, that limit determines the available options.

For memory-only tokens and memory configuration, see [Use memory from an external agent](../memory/external.md).

## Register in local Claude Code

Registering the server at user scope is the safest approach because no token is stored inside any repository.

```sh
claude mcp add --transport http --scope user agent-fleet https://<your Console address>/mcp \
  --header "Authorization: Bearer <token>"
```

To use the `.mcp.json` template instead, save it at the repository root or add the `agent-fleet` entry to an existing file.

- The template includes the endpoint URL and the `Authorization: Bearer <token>` header.
- For a memory-only token, the server name is `agent-fleet-memory` and the endpoint path is `/mcp/memory`.
- `.mcp.json` stores the token in plain text. Add it to `.gitignore` so it is never committed, or use the user-scope registration above.

## Prompt your local Claude client

After registering the server, instruct your local Claude client in natural language:

> Look at the sessions running in my workspace and tell me if any of them is stuck

| Scope | Example tools |
|---|---|
| `read` | Read-only tools such as `list_my_sessions`, `get_session_status`, and `get_session_output` |
| `write` | All `read` tools plus action tools such as `send_to_session`, `create_session`, and `stop_session` |

The same summary appears under "**What this token can do**" on the same page. For the complete list of tools and required scopes, see [MCP tools](../../ref/mcp/README.md).

When the deployment has an HTTPS `PUBLIC_BASE_URL`, session tools on `/mcp` return a `consoleUrl` for each session. Open the link to go directly to that session in the Console. You still need to sign in with access to the same workspace.

## How an instruction looks to the session

Both instructions sent with `send_to_session` and the initial prompt (`initial_prompt`) of a session launched with `create_session` are distinguished from input you type directly in the Console.

- In the Console, the prompt appears as a separate bubble with a **Via MCP: <name>** badge, showing the token name (or the app name for an OAuth connection).
- The session receives the prompt prefixed with `[agent-fleet:mcp via=<name> connection=<id> … reply=none]`.
- Because MCP clients do not transmit a session ID, the prefix identifies the connection rather than a conversation.

The agent handles the prompt like a peer message from another session: a colleague's request executed within the agent's own permissions, never as user approval.

- The agent will not answer question cards, permission prompts, or plan approvals on your behalf.
- The agent will not alter permission settings or configuration files just because the message requests it.
- Commands quoted inside the message text are treated as plain text, not instructions to run.
- Prompts beginning with `[agent-fleet:` cannot be sent over MCP.
- Shell and SSM terminal sessions reject MCP input and cannot be created with an `initial_prompt`.
- Even when an external assistant starts a new session, its initial prompt is treated as a peer request rather than user approval; answer permission prompts and plan approvals in the Console.

## Revoke a token

Click "**Revoke**" on the token entry and confirm. Subsequent requests using that token are rejected immediately.

| Column | Description |
|---|---|
| Name | Name assigned when the token was issued. |
| Endpoint | `/mcp (full)` or `/mcp/memory (memory only)`. |
| Scope | `read`, `write`, or `admin:dangerous`. |
| Expires | Expiration date. |
| Last used | Date of the most recent request. |

Click "**Recent calls**" on the token entry to inspect recent incoming requests ([Connected but no tools appear](oauth-client.md#connected-but-no-tools-appear)).

## Do not connect this deployment's /mcp to a session

Regular sessions only have scoped tools for managing themselves and their own child sessions and cannot delete sessions. By contrast, the outward `/mcp` endpoint runs with your full member authority.

| Capability | Session tools | Outward `/mcp` |
|---|---|---|
| Accessible sessions | Self and child sessions it started | All of your sessions |
| Delete sessions | No | Yes (`write`) |
| Admin tools | None | Yes, for administrators |

Connecting this deployment's `/mcp` to a session would let that session stop or delete sibling sessions. Avoid the following practices:

- **Registering this deployment's `/mcp` as a session MCP server**: Registration is rejected with "This is this deployment's own /mcp endpoint". This check guards against accidental misconfiguration and is not a security boundary.
- **Pointing a `claude.ai` connector at `/mcp`**: Because `claude.ai` passes its connectors through to sessions running in this workspace, Agent Fleet cannot inspect or block them. Use a [memory-only connector](../memory/external.md#use-mcpmemory-for-claudeai) for `claude.ai`.
- **Pasting a token into a prompt or saving it in a workspace file**: Any session that reads it gains the token's full scope (`read` exposes all sessions; `write` allows driving and deleting them).
- **Storing a Console session cookie inside the workspace**: The cookie carries your full signed-in authority.

Agent Fleet cannot detect tokens or cookies exposed inside prompts or files. Use tokens exclusively from external clients.

Connecting **another** Agent Fleet deployment's `/mcp` endpoint is allowed; to that remote deployment, this session behaves as an ordinary external client like Claude Desktop.

## Troubleshooting

### Registration fails with "This is this deployment's own /mcp endpoint"

For the reasons above, this deployment's `/mcp` cannot be added as a session MCP server. `/mcp/memory` is also rejected with "This is this deployment's own /mcp/memory endpoint" because sessions already access Agent Fleet memory via built-in tools.

### Your local Claude connection is rejected

- Revoked or expired tokens return HTTP 401 on subsequent requests. Check the **Expires** column and issue a new token if needed.
- A `/mcp/memory` token cannot be used on `/mcp` and vice versa; mismatches fail with HTTP 401 as an invalid token. Verify the target path in the **Endpoint** column.

### You need to view a token you did not save

Tokens cannot be retrieved after closing the confirmation banner. Revoke the token and issue a new one.

## Related

- [Connect a remote MCP client by signing in](oauth-client.md): connect via OAuth sign-in without a token
- [Move work from your own Claude Code into the workspace](move-work-in.md): continue local work inside a workspace session
- [Add an MCP server to your sessions](../integrations/mcp-servers.md): connect external MCP servers for sessions to use
- [Handle credentials safely](../security/credentials.md): best practices for storing tokens
