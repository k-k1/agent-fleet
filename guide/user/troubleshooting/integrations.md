---
audience: "anyone whose MCP server, AWS or Google Cloud command, Jira or outside app does not behave"
source_of_truth: "the Console's Settings > MCP servers (used by sessions), Issue tracker and MCP tokens & apps, and the messages the session wrapper commands print"
---

# Fix MCP, cloud and Jira integrations

English | [日本語](integrations.ja.md)

Diagnose and resolve failures when a registered MCP server is unavailable, AWS or Google Cloud commands fail, `jira` exits with an error, or an external client displays no tools.

## An MCP server you registered is not available in sessions or assistants

Inspect **⚙ Settings → MCP servers (used by sessions)** from top to bottom:

1. Confirm the server is **enabled**.
2. Check under Advanced that **targets** include sessions or assistants, and that **target agents** are not overly restricted.
3. Check for the warning **"These personal registrations are unused because a tenant-distributed server has the same name: …"** (tenant-distributed servers take precedence over identically named personal entries).
4. Select **"Test connection"** and verify that a server name and tool count are returned.

Changes take effect starting with the next launched session; running sessions keep their configuration until restarted. See [Add an MCP server to your sessions](../integrations/mcp-servers.md#troubleshooting) for missing fields or requesting outbound access.

## The connection test passes, but the session says `Session not found`

This occurs when an MCP server that holds session state in memory (stateful Streamable HTTP) **runs across multiple instances without session affinity**. A session ID issued by one instance is unknown to another instance receiving subsequent requests. When the connection test detects this, it displays **"The server rejected the session ID it just issued. …"**.

Because Agent Fleet cannot resolve this client-side, update the server deployment using one of the following options:

- Switch to stateless mode (such as stateless Streamable HTTP).
- Run a single server instance.
- Route all requests sharing the same `Mcp-Session-Id` header to the same instance.

Cookie-based sticky sessions on a load balancer do not work because Claude Code does not return cookies on MCP requests. Restart the session after updating the server. See [Add an MCP server to your sessions](../integrations/mcp-servers.md#check-it-with-a-connection-test) for connection test details.

## An MCP server's row says "Sign in again" or "More permission needed"

These states appear on OAuth servers, which are passed to sessions and assistants only while signed in.

| Row state | Meaning | Action |
|---|---|---|
| **"Sign in again"** | Saved sign-in credentials can no longer be refreshed. | Select **"Sign in again"**. New sessions do not receive the server until sign-in completes. |
| **"More permission needed"** | A permission required by a tool has not been granted yet. | Select **"Approve the extra permission"** to sign in again and add the requested permission. |
| Notice that sign-in has not finished | A sign-in flow was started without completing. | Retry following [Add an MCP server to your sessions](../integrations/mcp-servers.md#the-sign-in-never-finishes). |
| **"The last call was refused: …"** (API not enabled) | A required Google API is disabled in the Cloud project. | Ask the project administrator to enable the named API. Signing in again does not resolve this. |
| **"The last call was refused: …"** (sign-in lacks permission) | Your sign-in does not include a permission required by the call. | Approve the extra permission or sign in again. |
| **"The last call was refused: …"** (scope not distributed by admin) | The call requires a scope beyond what the administrator distributed for this server. | Contact your tenant administrator. Signing in again does not resolve this. |
| **"The last call was refused: …"** (account lacks permission) | The signed-in account lacks permission for the operation. | Signing in again does not resolve this. Use an authorized account or contact the account administrator. |

The refusal state stays visible on the entry until a subsequent call succeeds. See also [Check it with a connection test](../integrations/mcp-servers.md#check-it-with-a-connection-test).

## An app connected from outside shows no tools

In **⚙ Settings → MCP tokens & apps**, open **"Recent calls"** for the target app under **"Connected apps"**. Inspect the HTTP status of its requests and the tool count returned by `tools/list`.

- Refresh the list if it appears empty.
- Reconnect from the external app if necessary.

See [Connect a remote MCP client by signing in](../outside/oauth-client.md#connected-but-no-tools-appear) for details.

## Jira says boards, sprints and epics are "not available"

The OAuth connection lacks Jira Software scopes. The Jira card under **⚙ Settings → Connections → Jira / Confluence** displays **"Boards, sprints and epics: not available. …"**, and `jira init` or board commands fail with authorization errors.

1. Ask your tenant administrator to add the scopes to the Atlassian app and enable the Jira Software option on the tenant's Jira card.
2. Reconnect Jira once those changes are made.

Retrying `jira init` beforehand has no effect. Viewing, listing, creating, and commenting on issues do not require these scopes ([Use Jira](../integrations/jira.md#use-boards-sprints-and-epics)).

## `jira issue create` or `comment add` exited with status 124

The wrapper terminated the command at its timeout. **The issue or comment may already exist**, so do not immediately re-run the command. Check Jira first and re-run only if nothing was created. See [Use Jira](../integrations/jira.md#a-write-exited-with-status-124) for verification steps.

## `jira` exited with status 3

`jira issue create` or `jira issue edit -b` failed only while setting the description; all other fields succeeded. After a `create`, the issue already exists, so do not create it again—set the description with `jira issue edit` ([Use Jira](../integrations/jira.md#creating-an-issue-exited-with-status-3)).

## An AWS command says "Unable to locate credentials"

The command found no credentials. The workspace's own IAM role or permissions are withheld from your shell. Do not configure credentials manually; use a profile from **⚙ Settings** and run the command through `af-aws-exec`:

```
af-aws-exec --profile <name> --account <id> -- <command>
```

See [Use AWS SSO](../integrations/aws-sso.md#unable-to-locate-credentials) for the procedure and [af-aws-exec](../../ref/cli/af-aws-exec.md) for all options.

## `af-gcloud-exec` exited with status 3

Status 3 indicates a login requirement only when the wrapper prints a login prompt ("the login was requested in the Agent Fleet Console …" or "Google Cloud login required …"). Sign in from the toast or **⚙ Settings**, or run the printed terminal command, then retry. Otherwise, status 3 comes from the wrapped command itself; inspect that command's error output ([Use Google Cloud](../integrations/gcloud.md#troubleshooting)).

## Related

- [Add an MCP server to your sessions](../integrations/mcp-servers.md)
- [Use Jira](../integrations/jira.md)
- [Use AWS SSO](../integrations/aws-sso.md)
- [Use Google Cloud](../integrations/gcloud.md)
