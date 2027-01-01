---
audience: "anyone who wants to connect claude.ai, ChatGPT, Claude Code, or Codex to their workspace"
source_of_truth: "the connection's consent page, and the Console's Settings > \"Connected apps\" screen"
---

# Connect a remote MCP client by signing in

English | [日本語](oauth-client.ja.md)

Connect `claude.ai`, ChatGPT, Claude Code, or Codex to your workspace without issuing a token manually. Sign in to the Console from the client and approve access on the consent page.

> [!NOTE]
> This method is available only when enabled by an administrator on the deployment. Otherwise, the client prompts for a token; issue one as described in [Drive your workspace from an external Claude](external-claude.md#issue-a-token).

## Connect

1. In the client, add a custom connector or remote MCP server using one of the following URLs. Leave any client ID and client secret fields empty.

   | Address | Access scope |
   |---|---|
   | `https://<your Console address>/mcp` | Session tools and memory |
   | `https://<your Console address>/mcp/memory` | Agent Fleet memory only |

2. The client opens the Console. Sign in if prompted, and the consent page appears.
3. Verify the consent page details (see below) and click "**Allow**". To decline, click "**Cancel**" to notify the app that access was refused.

> [!IMPORTANT]
> **Use `/mcp/memory` for `claude.ai`.** Because `claude.ai` forwards its connectors to sessions running in this workspace, connecting to `/mcp` would expose your full member authority to those sessions ([A memory-only connector](../memory/external.md#use-mcpmemory-for-claudeai)).

To connect Claude Code, register the server at user scope and select `/mcp` → `agent-fleet` → **Authenticate** inside Claude Code:

```sh
claude mcp add --transport http --scope user agent-fleet https://<your Console address>/mcp
```

## Verify the consent page

The consent page opens with the heading "An app wants to connect to Agent Fleet" (or "An app wants to connect to your Agent Fleet memory" for `/mcp/memory`).

| Field | What to verify |
|---|---|
| After connecting, you are sent back to | Redirect host in large type (`claude.ai`, `chatgpt.com`, or "this computer itself" for a CLI client). Use this to verify you initiated the connection. |
| Registered by | Either a verified registration checked against the publisher's published metadata (CIMD), or dynamic client registration (DCR), which anyone can submit. |
| App name | Marked "declared by the app itself, not verified". Because the app chooses this string freely, do not rely on it for trust decisions. |
| Tenant to connect | Select one of your tenants; the connection is bound to that tenant. |
| What to allow | Choose `read` or `write`. |

Available permission scopes:

| Scope | Permissions |
|---|---|
| `read` | Read session status and output; list, search, and read memory. |
| `write` | All `read` permissions plus actions such as sending prompts to sessions, saving memory, and forgetting memory. |

- `read` is selected by default. `write` is available only when requested by the app, and you may grant fewer permissions than requested.
- Memory is accessible only when you have [allowed outside use of memory](../memory/external.md#prerequisites) and your tenant administrator has not blocked it.
- `admin:dangerous` cannot be granted via OAuth; issue an API token if you need it.

After approval, the client receives a 1-hour access token and refreshes it automatically to maintain the connection without further prompts.

## Connection lifetime

| Expiration condition | Outcome |
|---|---|
| Unused for 30 days | The app prompts you to sign in and approve again. |
| 90 days after approval | The app prompts you to sign in and approve again. |
| You leave the tenant | Subsequent requests are rejected. |
| A tenant administrator disables MCP OAuth | All existing connections in that tenant are revoked and new ones are blocked. API tokens continue to work. |

Actions performed over an OAuth connection are recorded in the audit log as MCP actions.

## Check and revoke connected apps

Open **⚙ Settings** → Connections → "**Connected apps**" under **Access from outside**. Until an app has connected, the page is under "**Add a connection**". It is absent when the deployment does not support MCP OAuth.

![The "Connected apps" page: a read connection from claude.ai to /mcp/memory and a write connection to /mcp from this computer itself (127.0.0.1), with the second one's "Recent calls" open on tools/call, tools/list and other requests](../../assets/outside-apps-en-light.webp)

| Column | Description |
|---|---|
| App | App name, labeled "**Self-declared name (unverified)**". |
| Redirect host | Redirect host authorized during consent. |
| Tenant | Target tenant for the connection. |
| Endpoint | `/mcp (full)` or `/mcp/memory (memory only)`. |
| Scope | `read` or `write`. |
| Connected and Last used | Approval date and most recent request date. |

Click "**Revoke**" and confirm to invalidate the connection immediately, including its refresh token. To reconnect later, initiate the flow again from the app.

## Troubleshooting

### Connected but no tools appear

Open "**Recent calls**" on a connected app or token entry to inspect the last 50 requests received on that connection.

| Column | Description |
|---|---|
| Time and Status | Request timestamp, HTTP method, and status code. |
| JSON-RPC | Method name (per item in a batch), tool count returned for `tools/list`, or error code. |
| Protocol | Protocol era and version. |
| Client | Client name and version. |
| Headers | `MCP-Protocol-Version`, presence of `Mcp-Method` / `Mcp-Name`, and `Accept`. |
| Latency | Time taken to respond. |

- Tokens, authorization headers, and tool arguments and results are never logged.
- This list is stored only in Control Plane memory and is cleared on restart.
- With multiple Control Plane instances, each instance maintains its own list, so you see only requests handled by the instance serving your view. Click "**Refresh**" a few times or ask an operator to check Control Plane logs, which record every request including those rejected before sign-in.

### An error page appears instead of sign-in

Only redirect destinations approved by the deployment can receive the sign-in callback. By default, these are `claude.ai`, `claude.com`, `chatgpt.com`, and local CLI callbacks (`127.0.0.1`, `localhost`). Clients requesting any other redirect destination are rejected with an error page and no authorization code is issued. Contact your administrator to request additional clients.

### A previously working connection prompts for sign-in again

Either 30 days elapsed without activity or 90 days elapsed since approval. Follow the app's prompt to sign in and re-authorize it.

## Related

- [Drive your workspace from an external Claude](external-claude.md): connect with a token and see how instructions appear in sessions
- [Move work from your own Claude Code into the workspace](move-work-in.md): transfer work from a signed-in Claude Code client
- [Stop outside apps from connecting with OAuth](../../admin/mcp-distribute.md#stop-outside-apps-from-connecting-with-oauth): how administrators configure MCP OAuth
- [Handle credentials safely](../security/credentials.md)
