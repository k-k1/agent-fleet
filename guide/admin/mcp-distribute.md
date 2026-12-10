---
audience: "Tenant administrators who want to distribute a shared MCP server to every member"
source_of_truth: "The Console's Tenant settings → \"Operations\" → \"MCP distribution\" and \"Sign-in\" → \"Allowed networks\""
---

# Distribute an MCP server to everyone

English | [日本語](mcp-distribute.ja.md)

Register an MCP server once in Tenant settings to make it available across sessions and the assistant for every member of the tenant. You can distribute a shared credential, require each member to enter their own value, or use per-member OAuth sign-in.

When you add a server under "**Operations → MCP distribution**", it appears in each member's MCP server list within five minutes with the "**Tenant**" label. Depending on how credentials are configured, members can use it immediately, see "**Enter values**", or see "**Sign in**". Disabling or deleting a distribution removes it from members at the next fetch. Changes take effect in sessions started after the fetch; already running sessions keep their current configuration.

## Prerequisites

- **Only remote (Streamable HTTP) servers can be distributed.** `stdio` servers start local commands inside the workspace, so distributing them would allow arbitrary command execution in every member's container. Members who need `stdio` servers register them in their own settings.
- **Verify the server in your own workspace first.** Add it personally and confirm the connection test passes before distributing it ([Add an MCP server to your sessions](../user/integrations/mcp-servers.md)).
- **Ensure outbound traffic is allowed.** On deployments that restrict outbound traffic, the destination host must be on the allowlist ([The destination host is not allowed](#the-destination-host-is-not-allowed)).
- **Stay within the 500-server tenant limit.** A "**Distribute**" or "**Google Workspace preset**" action that would exceed 500 distributed servers is rejected until existing entries are deleted.

## Distribute a server

1. In Tenant settings, open "**Operations**" → "**MCP distribution**" and press **"Distribute an MCP server"**.
2. Enter the **"Display name"** and URL. **"ID"** is derived automatically from the display name until edited.
3. Choose **"Credentials"** and **"Authentication"** ([Decide how credentials are handled](#decide-how-credentials-are-handled)).
4. Optionally adjust **"Used by"**, **"Agents"**, and **"Enabled"** under **"Advanced"** (the collapsed header summarizes the current values).
5. Press **"Distribute"**.

![The "Distribute an MCP server" form: display name, ID and URL, the credentials checkbox, the authentication choice and the closed Advanced section](../assets/admin-mcp-form-en-light.webp)

Distributed servers appear under each member's **⚙ Settings → Connections → "MCP servers (used by sessions)"**, labeled "**Tenant**". Members can test the connection and disable a distributed server in their own workspace, but cannot edit or delete it.

## Decide how credentials are handled

Choose the credential mode based on security and audit requirements:

| Option | Distributed content | Recommended use |
|---|---|---|
| **"Each member enters the credential"** off | Header values (stored encrypted, passed only when the server starts) | Shared read-only tokens where all members use identical permissions |
| **"Each member enters the credential"** on | Endpoint and header names only (members enter values in their own workspace) | Per-person tokens, or credentials requiring per-user audit attribution |
| **"OAuth"** under **"Authentication"** | Endpoint only (each member signs in with their own account) | Hosted servers that require OAuth sign-in |

> [!WARNING]
> **Any distributed credential value can be read in plaintext inside every member's container.** For privileged tokens or credentials that must distinguish individual users, enable **"Each member enters the credential"** or use OAuth.

- **"Authentication"** supports **"None"**, **"Bearer token"**, **"Custom headers"**, and **"OAuth"**.
- With **"Each member enters the credential"** enabled and **"Bearer token"** selected, only the `Authorization` header name is distributed and members see a token-only field. The server stays inactive for a member until they enter a value.
- When values are distributed directly, saved tokens display as `Bearer ***`.
- Changing the URL to a different host clears saved header values; re-enter values for the new host.

### Distribute an OAuth server

OAuth distributes no credentials, so **"Credentials"** is hidden and custom headers cannot be added. Each member's entry displays **"Sign in"**, and the resulting grant remains inside that member's workspace. Only sessions of members who signed in receive the server.

If you registered a client for Agent Fleet on the server's authorization server, configure the client fields below so members reuse it instead of registering separate clients:

| Field | Value |
|---|---|
| **"Client ID registered by the tenant"** | Registered client ID. If left empty, each member's sign-in registers its own client. |
| **"Authorization server (issuer)"** | Issuer `https://` URL of the authorization server where the client is registered. |
| **"Client secret"** | Required only for a confidential client; leave empty for a public client. |

- The client secret is stored encrypted and never sent to workspaces. Because the Control Plane performs token requests, confirm with the deployment administrator that the Control Plane can reach the authorization server.
- Changing the issuer or client ID clears the stored secret and prompts for it again.

#### Configure OAuth scopes, group names, and confirmations

- **"Scopes"** (optional): Space- or newline-separated scopes requested during each member's sign-in.
  - If left empty, sign-in requests the scopes named in the server's refusal, or all `scopes_supported` from its protected resource metadata if there is no refusal. Servers with a public tool list issue no refusal, causing sign-in to request every supported scope (which may include full account access). Specify the narrowest scopes members need.
  - Each scope must be a single token without quotes, backslashes, or commas. Joined with single spaces—and appending ` offline_access` unless already listed—the total length must not exceed 1,024 bytes.
  - Already signed-in members retain their granted scopes until they sign in again. Adding scopes displays **"More permission needed"** on their entry while the server continues working with previously granted scopes. Re-signing in requests the configured list combined with existing grants and server-requested scopes.
- **"Sign-in group name"** (optional, max 64 characters): Heading shown above the card when multiple distributions share one sign-in ([One sign-in for several servers](#one-sign-in-for-several-servers)), such as `Google Workspace`.
  - The heading appears only when every enabled distribution in the group has the exact same name; it is purely a display label and does not control which servers share a sign-in.
- **"Tool confirmations"**: Select **"Show confirmation cards in the Console"** (off by default) if the server uses MCP confirmation forms with fixed choices for every field.
  - Forms requiring free-text input fail with an error.
  - When enabled, tool calls on older MCP protocol revisions (such as from Codex) fail if any stream event up to and including the tool result exceeds 4 MiB. See [Answer an MCP confirmation card](../user/integrations/mcp-servers.md#answer-an-mcp-confirmation-card).

#### Limit each member's daily calls

**"Daily call limit per member"** (optional, OAuth servers only) caps how many tool calls each member's agents can send to the server per day. Calls are counted when sent to the server regardless of whether the server accepts or rejects them; calls blocked by the limit are not sent and not counted. Leave empty for no limit.

- **Reset boundary**: Midnight in `America/Los_Angeles` (matching Google's daily quota reset timezone).
- **Behavior past the limit**: Tool calls are blocked and the agent receives an error naming the server, limit, and reset time. Non-tool requests (such as listing tools) continue to pass.
- **Mid-day changes**: Setting a limit during the day includes calls already sent that day. Workspaces apply the change at their next fetch (typically within five minutes); workspaces unable to reach Agent Fleet keep their previous limit.
- **Incomplete counts**: If a member's daily count may be incomplete (for example, due to an unclean workspace stop or an unreadable request earlier that day), tool calls are refused until the next day with an error explaining why.
- **Write failures**: If recording the count fails, the call is not sent and returns an error. The write retries on the next call and resumes normal counting on success. Filesystems that cannot sync directories refuse calls to limited servers.
- **Unsupported request shapes**: On a limited server, requests whose count cannot be read (such as batches or compressed bodies) are refused.
- **Scope of counting**: Only calls routed through this distribution are counted. Self-registered servers are excluded; this limit prevents runaway agent loops rather than deliberate circumvention.

#### One sign-in for several servers

Distributions sharing the same client ID at the same authorization server (both public or both confidential) share a single sign-in per member. Signing in to any one requests the URLs and scopes of all enabled distributions in the group and connects them together. Each entry lists its shared peers, and pressing **"Disconnect"** on any entry disconnects all of them.

- Adding a distribution with that client or changing its URL displays **"More permission needed"** on that entry; it does not reach sessions until the member signs in again, while other entries keep working.
- Set **"Scopes"** on every distribution in the group. An entry without scopes receives what the other entries request (plus its own server's requested scopes when signing in from that entry) and prompts for more permission on server refusal.
- Only `https://` URLs share a sign-in; `http://` distributions sign in individually.
- All URLs and scopes are packed into one authorization request.
  - Each server falls back to signing in individually when there are more than 32 servers, combined URLs exceed 4 KiB, or joined scopes exceed 1,024 bytes.
  - Each server also falls back to individual sign-in if the authorization server rejects multi-server sign-in (the first attempt fails once; if only token renewal is rejected, each server works until token expiry and then prompts for individual sign-in).

The following changes invalidate members' existing sign-ins and require re-authentication:

- Changing the URL, switching away from OAuth, or deleting the distribution (takes effect at the next fetch; for shared sign-ins, only that entry is disconnected, and deleting the last one ends the shared sign-in).
- Changing or removing the client configuration (shared sign-in ends when no distribution retains that client; for confidential clients, prior tokens cannot be revoked and remain valid at the old authorization server until expiry).
- Switching a server with distributed header values to OAuth deletes the stored header values.

### Distribute Google Workspace

1. **Enable Google Cloud APIs and configure consent:**
   In your Google Cloud project, enable both the MCP service host and the corresponding product API ("Also enable …" in the preset) for each service you distribute:

   | Service | MCP service host | Product API |
   |---|---|---|
   | Gmail | `gmailmcp.googleapis.com` | `gmail.googleapis.com` |
   | Drive | `drivemcp.googleapis.com` | `drive.googleapis.com` |
   | Docs | `docsmcp.googleapis.com` | `docs.googleapis.com` |
   | Sheets | `sheetsmcp.googleapis.com` | `sheets.googleapis.com` |
   | Slides | `slidesmcp.googleapis.com` | `slides.googleapis.com` |
   | Calendar | `calendarmcp.googleapis.com` | `calendar-json.googleapis.com` |
   | Chat | `chatmcp.googleapis.com` | `chat.googleapis.com` |
   | Classroom | `classroommcp.googleapis.com` | `classroom.googleapis.com` |
   | Tasks, People, Universal Search | Shown in preset | None required |

   - A service whose product API is disabled can still sign in and list tools, but Google rejects tool calls (for example, Slides fails until `slides.googleapis.com` is enabled, whereas Docs, Sheets, Chat, and Tasks work with the MCP service alone).
   - Once members sign in, such refusals appear on the server entry ("… is not enabled in the Cloud project" or "The sign-in lacks …") and in the connection test whether Google returns HTTP 403 or an error payload. Recognized reasons use Agent Fleet wording; unrecognized refusals pass through verbatim.
   - Configure the OAuth consent screen and add the scopes shown in Agent Fleet's preset under Google Auth Platform → **Data Access** ([Google Workspace MCP setup](https://developers.google.com/workspace/guides/configure-mcp-servers)).

2. **Create an OAuth client:**
   Under Google Auth Platform → **Clients**, create a **Web application** OAuth client and select **Use this client for an AI-powered agent**. Add `{PUBLIC_BASE_URL}/oauth2/mcp/callback` under **Authorized redirect URIs**, replacing `{PUBLIC_BASE_URL}` with your deployment's public URL.
   - The preset displays the redirect URI automatically when `PUBLIC_BASE_URL` is configured. Without it, the preset shows a warning and saving is disabled; ask the deployment administrator to set `PUBLIC_BASE_URL`.

3. **Select services and scopes in the preset:**
   Open Tenant settings → "**Operations**" → "**MCP distribution**" → "**Google Workspace preset**". Enter the client ID and secret, select the services, and review the requested scopes.
   - "**Read-only**" is selected by default. "**Standard**" adds selected write scopes for Gmail drafts, Drive files, Docs, Sheets, Slides, Calendar events, and Chat messages. Google restricts available tools on the endpoints used by the preset.

4. **Test the connection:**
   Press "**Test connection**" on a selected service to verify connectivity from your current workspace. When Google publishes both a public tool list and OAuth metadata, the test reports both "**Connected**" and "**OAuth metadata found**".

5. **Distribute the preset:**
   Press "**Distribute**" to create one OAuth distribution per selected service.
   - Members use one shared Google sign-in for the group when Google accepts the combined request, and you can edit each server entry individually afterward.
   - The preset sets "**Sign-in group name**" to `Google Workspace`. Pressing "**Distribute**" again with the same services populates the group name on older distributions without changing other settings.
   - The preset enables "**Tool confirmations**" on each new definition because Google can request confirmation even on `/mcp/v1self` (for example, before reading external user content).
   - Members using Claude Code or OpenCode answer on a Console confirmation card; other agents return an error stating why ([Answer an MCP confirmation card](../user/integrations/mcp-servers.md#answer-an-mcp-confirmation-card)). Re-running "**Distribute**" does not enable confirmations on older definitions—open each definition and select "**Show confirmation cards in the Console**" manually.

The preset uses `/mcp/v1self` where available; People API and Google Classroom use `/mcp/v1` with read-only scopes in both bundles. People API, Google Classroom, and Universal Search require Google's Developer Preview access ([Supported products and endpoints](https://developers.google.com/workspace/guides/configure-mcp-servers#supported-products)).

If outbound traffic is restricted, allow the exact service hostnames shown in the form plus `accounts.google.com` for OAuth discovery (for example, Gmail uses `gmailmcp.googleapis.com` and People uses `people.googleapis.com`). The Control Plane also uses `oauth2.googleapis.com` for token requests.

For Google's terms of use and app publishing instructions, see [Check Google's terms before you distribute Google Workspace](google-workspace-mcp.md).

## Choose what members may add from the MCP catalog

Where the deployment has the MCP catalog on, members can search the official MCP Registry and add a server from it, with [mcporigin](https://mcporigin.dev)'s verdict shown as a badge on each remote ([Add a server from the MCP catalog](../user/integrations/mcp-servers.md#add-a-server-from-the-mcp-catalog)). The "**MCP catalog**" card under "**Operations → MCP distribution**" sets which badges members may add:

| Level | Members may add |
|---|---|
| **Official only** (the default) | Servers confirmed as an organisation's own. |
| **Official and the publisher's own domain** | Also servers running on their publisher's own domain. |
| **Anything not marked Warning** | Also Third party, Operator not confirmed and Not judged. |

- Until you choose, "**Official only**" applies, and the card says so.
- A server marked **Warning** cannot be added from the catalog at any level.
- **The level is guidance, not a boundary.** Members can still add any server by its URL, and run a CLI's own `mcp add` in a terminal. The outbound allowlist is what stops a request.
- The level applies to each add when it happens: the Control Plane reads the Registry and mcporigin again and applies the level then. A server already added stays when you narrow it.
- The card can be set while the deployment has the catalog off ("**The catalog is turned off on this deployment**"); it applies once it is on.
- Each add requests the hosts the server needs on the outbound allowlist as "**Proposed (needs approval)**". Nothing is approved by the add.

## When changes arrive

| Action | Effect on members |
|---|---|
| Add or update | Workspaces fetch changes every five minutes; sessions started afterward use the new configuration |
| Turn **"Enabled"** off | Keeps the definition in Tenant settings, but stops distributing it to members |
| Delete | Removes the server from each workspace at the next fetch |

- If a member has a personal registration with the **same name**, the tenant distribution takes precedence and the member's UI indicates this. Choose names unlikely to collide.
- Members can press **"Fetch tenant set"** to pull updates immediately without waiting five minutes.

## Rotate a token

When retiring a distributed token, **save the new token in the distribution first**, then revoke or disable the old token. Reversing the order breaks member tools until the next workspace fetch.

## Stop outside apps from connecting with OAuth

External applications such as `claude.ai` can connect to this tenant through MCP OAuth. To block external OAuth connections, configure the "**MCP OAuth**" section under Tenant settings → "**Sign-in**" → **"Allowed networks"** (shown only when the deployment enables MCP OAuth; allowed by default):

1. Clear **"Allow apps to connect through MCP OAuth"** and press **"Save"**.
2. Confirm by pressing **"Save"** in the confirmation dialog.

When disabled:

- All existing OAuth connections for this tenant are revoked immediately and recorded in the audit log.
- The tenant is removed from the consent screen choices, and authorization code exchanges and token refreshes are rejected.
- Other tenants and personal access tokens (PATs) are unaffected.

Re-enabling this setting does not restore revoked connections; members must reconnect from their external applications. To revoke a single connection, a member removes it under "**Connected apps**" in **⚙ Settings → Outside access → "MCP tokens & apps"**.

## Read the MCP call counts

Open Tenant settings → "**Operations**" → "**MCP call counts**" to view tool calls sent by each member's workspace to distributed servers, grouped by day and server. The Control Plane collects counts from running workspaces roughly every five minutes, plus before stopping and after starting, and retains records for 400 days.

| Field | Description |
|---|---|
| "**Sent**" | Tool calls sent by the workspace, including **assumed** calls (calls sent without a confirmed response). |
| "**Refused by limit**" | Calls blocked by the daily call limit ([Limit each member's daily calls](#limit-each-members-daily-calls)). |
| "**Closure**" | "**Open**": the day's total may still change. "**Closed**": the day has ended with no pending calls. |
| "**Coverage**" | "**Partial**": the recorded count may be lower than actual calls sent (for example, after an unclean workspace stop). |
| "**Not collected**" | No data was received by the Control Plane for that day (does not mean zero calls). |

- This view reports call counts, not monetary cost. For Google servers, it links to Google's cost estimator and project billing usage. Counts never match billing figures exactly because Agent Fleet counts sent tool calls while Google bills successful requests (and one tool call can trigger multiple requests).
- Members with no collected data during the period are omitted. Self-registered servers are never counted here.
- **Pending settings notice (`"has not taken the current settings of … yet"`)**: Lists enabled servers whose daily limit was added, changed, or removed after the settings last reported by that member's current workspace run.
  - Reports from earlier runs are superseded once the first collection after a restart stores the new run's report; rolling a workspace back to an older Agent that does not report settings causes it to appear listed again until that Agent takes the settings.
  - Stopped workspaces apply pending settings on start. Workspaces running an Agent older than daily-limit support remain listed while any server has a limit until the Agent is updated.
- Members can check their own counts under **⚙ Settings → Workspace → "MCP call counts"** ([See your MCP call counts](../user/integrations/mcp-servers.md#see-your-mcp-call-counts)).

## Troubleshooting

### The destination host is not allowed

Allowed outbound destinations are controlled by the deployment administrator, outside Tenant settings. Both distributed servers and personal registrations fail if the destination host is not on the outbound allowlist.

If the form or server entry shows "This destination (…) is not on the outbound allowlist, so the workspace cannot reach it.", press **"Request access"**, enter the reason, and press **"Send request"**. The entry stays marked as awaiting administrator approval until approved.

### Asking the deployment administrator

To ask the deployment administrator to allow a destination host, provide:

- "**Host**": Hostname or domain suffix to allow (`api.example.com` or `.example.com`).
- **Purpose**: Which MCP server requires access and for what workflow.
- "**Duration**": Permanent or time-bounded.

For the deployment administrator procedure, see [Control outbound traffic](../operate/secure/egress.md#approve-members-requests).

## Related

- [Add an MCP server to your sessions](../user/integrations/mcp-servers.md#what-you-can-change-by-origin): member view of distributed servers
- [Allow memory use from outside](memory-outside.md): tenant control over external memory access
- [Allow MCP servers as watch sources](watch-sources.md): tenant control over MCP watch sources
