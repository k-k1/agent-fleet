---
audience: "anyone who wants to manage tokens, API keys, and sign-ins safely in their workspace"
---

# Handle credentials safely

English | [日本語](credentials.ja.md)

Guidelines for storing tokens, API keys, and sign-ins safely so agents can use them without exposing secrets in prompts or repositories.

## Where credentials are stored

Register service credentials in their dedicated **⚙ Settings** tabs. Agents invoke workspace tools (`git`, `gh`, `jira`, `af-aws-exec`, etc.) that read these connections automatically, so credentials never need to be embedded in commands or prompts. Removing or revoking a connection blocks access immediately on the next call.

| Credential type | Location | Details |
|---|---|---|
| GitHub, Bitbucket, GitLab and Gitea / Forgejo tokens | **⚙ Settings** → "**Connections**" | [Connect a Git service](../code/connect-git.md) |
| Agent sign-ins, API keys, and endpoints | **⚙ Settings** → "**Agents**" | [Choose an agent](../agents/choose.md) |
| Jira and Confluence | **⚙ Settings** → Connections → "**Jira / Confluence**" | [Use Jira](../integrations/jira.md) |
| AWS | An SSO profile in **⚙ Settings** → "**AWS profiles/SSM**" | [Use AWS SSO](../integrations/aws-sso.md) |
| Google Cloud | **⚙ Settings** → "**Google Cloud**" | [Use Google Cloud](../integrations/gcloud.md) |
| MCP server tokens and headers | "**Authentication**" in **⚙ Settings** → "**MCP servers (used by sessions)**" | [Add an MCP server to your sessions](../integrations/mcp-servers.md) |

- MCP server credentials are stored encrypted and never displayed again in the UI. URLs containing embedded usernames or passwords are rejected.
- AWS and Google Cloud do not store long-lived keys. Agents execute each command via `af-aws-exec` or `af-gcloud-exec` using short-lived credentials from your sign-in.
- OAuth-authenticated MCP servers are called through a workspace relay, so OAuth tokens are never written to an agent's configuration files.

## Where never to write secrets

Avoid placing tokens or passwords in any plain-text surface readable by agents or collaborators:

- Prompts sent to sessions or the assistant
- [Instructions for agents](../agents/instructions.md), as well as repository `CLAUDE.md` and `AGENTS.md` files
- Files inside a repository (such as `.env` or a `.mcp.json` at its root), where an accidental commit leaves secrets in Git history
- Agent memory, memos, and inbox messages

If you need a key for a service without a dedicated Settings screen, store it in a workspace file outside any repository.

## Agent access scope

Agents run inside the workspace under your own OS user and inherit access to any services you have connected. Treat untrusted files an agent reads or dependencies it installs as capable of acting with that same authority.

- Issue tokens with the minimum permissions required for the task.
- Enable "**Confirm before use**" on production AWS profiles and pass `--account` on commands ([Use AWS SSO](../integrations/aws-sso.md#use-it-more-safely)).
- Remove connections you no longer need.

## Data leaving the workspace

| Action | Behavior |
|---|---|
| [Share a conversation](../team/share.md) | Recipients see the full conversation, including prompts, replies, and tool output. Unsharing does not recall copies already saved. |
| Send through the inbox | Bodies are stored encrypted when the deployment has a tenant key, though operators can decrypt them. |
| Forward full text to Discord or Slack | Strings matching secret patterns are masked automatically; use only with chat servers you control ([Connect Discord and Slack](../integrations/chat-bridge.md)). |
| Export settings | Connections are omitted from exported files, so the export can be shared safely ([Export and import your settings](../workspace/export-import.md)). |

## Console tokens and cookies

Tokens issued under "**MCP tokens & apps**" operate your workspace with your full member authority, and your Console session cookie represents your active sign-in.

- Never place Console tokens or cookies in session prompts or workspace files; Agent Fleet cannot detect them there.
- Use Console tokens exclusively in external clients outside the workspace, such as Claude Code or Claude Desktop on your local machine.
- Agent Fleet refuses to register this deployment's own `/mcp` endpoint as a session MCP server. For details on disallowed connections, see [Do not connect this deployment's /mcp to a session](../outside/external-claude.md#do-not-connect-this-deployments-mcp-to-a-session).

## Responding to a leak

1. For a Console token, click "**Revoke**" under "**MCP tokens & apps**". For an OAuth connection, click "**Revoke**" on its entry under "**Connected apps**".
2. For an external service connection, revoke the token or key on the provider's side, then reconnect in **⚙ Settings**.
3. If the conversation was shared, unshare it immediately.
4. Notify your administrator.

## Related

- [Drive your workspace from an external Claude](../outside/external-claude.md)
- [Connect a remote MCP client by signing in](../outside/oauth-client.md)
- [Bring your Claude Code setup](../agents/bring-claude-setup.md): omit credentials and store them under ⚙ Settings → Connections
