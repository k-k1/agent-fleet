---
audience: "anyone who wants agents to use an in-house tool or an outside service"
source_of_truth: "the Console's Settings > \"MCP servers\" screen"
---

# Add an MCP server to your sessions

English | [日本語](mcp-servers.ja.md)

Register an MCP server so your sessions and assistants can use its tools. Use this for tools Agent Fleet does not include out of the box, such as an internal wiki, issue tracker, or document search.

Registered servers take effect from the next session you start. For OAuth servers, agents call the server through a relay inside your workspace without ever seeing the token; disabled servers are not handed to any session.

> [!NOTE]
> These are servers **used by your sessions**. To let an external app drive this workspace, configure [MCP tokens](../outside/external-claude.md) under **Access from outside**.

## Register a server

Open **⚙ Settings → Connections → "MCP servers"** and select "**Add MCP server**". Until you have a server of your own or from your tenant, the page is under "**Add a connection**". Registrations are stored inside your workspace, so start the workspace first if it is stopped.

![The "MCP servers" page of Settings. The built-in PagerDuty, the tenant's Corp Wiki, and the personal filesystem and Issue Tracker servers are listed; Issue Tracker has an OAuth panel reading "Connected"](../../assets/mcp-settings-en-light.webp)

| Field | Value |
|---|---|
| Display name | Optional display name shown in the list. |
| ID | Server name written into each agent's configuration. Auto-filled from the display name or URL host until edited manually. |
| Transport | "**Remote (HTTP)**" (default) or "**stdio**". |
| URL | For remote servers: the MCP endpoint URL. |
| Command, Arguments, Environment variables | For stdio: executable inside the workspace, arguments (one per line), and environment variables. |
| Authentication | For remote servers: authentication method ([Choose the authentication](#choose-the-authentication)). |

- The ID may contain up to 48 letters, digits, hyphens, and underscores, starting with a letter or digit. It cannot be changed after registration.
- Remote servers support Streamable HTTP only.
- Environment-variable and header values are encrypted at rest and never displayed on screen again. However, configuration files passed to an agent running the server may contain them in plain text (stored in a user-readable-only file in your home directory, never in a repository).
- Plain `http://` URLs to hosts other than this machine are accepted with a warning because tokens and requests travel unencrypted.

> [!WARNING]
> Put credentials such as tokens under **Authentication**, not in the URL. URLs containing a username and password are refused on save.

### Choose the authentication

| Authentication | Use case |
|---|---|
| None | Servers requiring no authentication. |
| Bearer token | Servers expecting a single token, sent as `Authorization: Bearer <token>`. |
| Custom headers | Servers requiring arbitrary header names and values. |
| OAuth | Servers requiring OAuth sign-in. Leave form fields blank ([Sign in to an OAuth server](#sign-in-to-an-oauth-server)). |

- Pasting a Bearer token with a leading `Bearer ` prefix works as expected.
- Saved tokens are never re-displayed. Leave the field blank to keep the existing token, or enter a new one to replace it.
- OAuth cannot be combined with fixed headers.
- A saved server whose `Authorization` header is not a Bearer token (such as `Token …`) opens under Custom headers.

### Advanced

"**Advanced**" starts collapsed, summarizing current values inline beside the heading (for example, "Assistant, Sessions · Every agent · default timeout"). It expands automatically when editing a server with non-default settings.

| Field | Behavior |
|---|---|
| Used by | Select whether the server is handed to "**Assistant**", "**Sessions**", or both, and whether it acts as a "**Watch source**" ([below](#use-a-server-as-a-watch-source)). Clearing all keeps the entry without delivering it anywhere. |
| Agents | Limit delivery to specific agent kinds. Leave empty for every agent. |
| Timeout (ms) | Value between 1000 and 120000. Leave blank for each agent's default. |
| Enabled | Clearing this keeps the definition without delivering it anywhere. |

## Add a server from the MCP catalog

Where the deployment has the catalog on, the page offers "**Add from the MCP catalog**" next to "**Add MCP server**". It searches by name and shows each server's remotes with a badge. The default source is the official [MCP Registry](https://registry.modelcontextprotocol.io).

| Badge | What it means |
|---|---|
| **Official: _organisation_** | mcporigin confirmed that the organisation it names runs the name, the host and the sign-in. |
| **Publisher's own domain: _domain_** | The remote runs on the domain of whoever published the name, but no known organisation is behind it. |
| **Third party** | Someone else runs a server for a brand, for example "for Notion, run by insightfulmcp.com". |
| **Operator not confirmed** | mcporigin could not confirm who runs it. The reason is shown. The Registry does not check who owns a URL. |
| **Not judged** | No verdict was found, or the server comes from another registry than the official one. |
| **Warning** | mcporigin found something wrong, such as a look-alike name or a sign-in on an unrelated host. The facts are shown. |

- The badges are [mcporigin](https://mcporigin.dev)'s verdicts, shown as published, not Agent Fleet's own judgement. Each one shows two times: when the verdict was published, and when mcporigin last read the remote ("Remote not read" when it has not). "**See the evidence on mcporigin**" opens the facts behind it.
- When your administrators applied a featured list, it shows above the search as "**Featured**": servers chosen from mcporigin's shortlist, each read from the Registry at the version listed, with its badge. Each also says how mcporigin listed it and when. Its badge is the verdict from the list your administrators applied, adjusted for the version's current state in the Registry. You add one the same way as from a search.
- Remotes marked "Operator not confirmed" or "Not judged" are hidden at first. "**Show all (+_N_)**" shows them.
- Your organisation decides which badges members may add, shown at the top of the catalog: "**Official only**" (the default), "**Official and the publisher's own domain**" or "**Anything not marked Warning**". No member can add a Warning from the catalog.
- **The setting is guidance, not a boundary.** "**Add MCP server**" still takes any URL, whatever the setting. What stops a request is the outbound allowlist.
- If a remote's URL contains variables such as `{region}`, fill them in and register the completed URL with "**Add MCP server**".

To add one, select "**Add…**" on a remote, check the **ID** and **Display name**, fill in any headers the server asks for, and select "**Test and add**". Before anything is stored, the Control Plane reads the Registry and mcporigin again and your workspace tests the connection. The add stops, with the test's result shown, when:

- the test cannot tell whether, or where, the server signs in;
- the server signs in on another host than the one mcporigin observed.

After adding a server, the Control Plane requests allowlist entries for the hosts the workspace needs to reach. If a deployment restricts outbound traffic, a deployment administrator can approve requests for hosts that still need access ([Control outbound traffic](../../operate/secure/egress.md)).

### What a server added from the catalog shows

The entry says "**From the catalog**" with the name and version, and its badge now. The Control Plane checks it once a day, and the entry tells you when:

- the Registry deleted the version, or no longer has it (nothing is removed by itself);
- mcporigin now observes another sign-in host than the one the server signed in with;
- a newer version exists, and whether its address moves to another host. Moving to it is an edit you make; nothing changes by itself;
- the check has not run for over 48 hours, so what is shown may be out of date.

### When the sign-in server changed

If a server added from the catalog now signs in at another authorization server than when it was added, "**Sign in**" stops before your browser is sent anywhere. A dialog shows the new server and mcporigin's current verdict. Select "**Trust it and sign in**" only if you trust it; otherwise cancel, and nothing is recorded.

- The verdict is shown only while the catalog still lists the remote the server was added from. The dialog also says whether mcporigin saw the server sign in at the new host or at another one.
- A server that needed no sign-in when it was added shows a note with a "**Sign in**" button. When the server starts asking for a sign-in, select it, and the same dialog appears. Once you confirm, the entry becomes an OAuth server.
- "**Test connection**" on a server added from the catalog tests it the way the add did. When it sends header values, the server's own messages are not shown, only what kind of failure it was.

### A tenant server your administrators distributed from the catalog

Your administrators can distribute a server from the catalog to the whole tenant. Its address and its authorization server stay as they distributed it.

- When the server moves to another authorization server, "**Sign in**" stops with the message "This server now signs in with a different authorization server. Your administrator must review and confirm it before anyone signs in." No sign-in redirect and no credential goes to the new server until an administrator confirms it (the workspace still asks the server where it signs in, which is how the move is found).
- Once they confirm it, your workspace picks it up at its next successful poll of Agent Fleet (about five minutes, longer while polls fail). A sign-in you started before that may fail; start it again. When the check finds the change first, it stops with "**Your administrator changed where this server signs in. Refresh the tenant's servers, then sign in again.**"
- After the Agent Fleet update that brings this, you sign in once more to each such server you signed in to before it, even when nothing about it changed.

## Check it with a connection test

Select "**Test connection**" in the form or on an entry to verify connectivity even before saving.

- On success, the result shows the server name, version, tool count, and round-trip latency (for example, "**Connected: example-mcp 1.2.0, 3 tools (214ms)**").
- On failure, the reason is shown along with any error output or response from the server.
- When the server requires OAuth sign-in, the test reports "**OAuth sign-in required**" rather than failing, listing the authorization server, client registration method, and discovered scopes. For saved OAuth servers, you can select "**Sign in**" directly from there.
- When both a public tool list and OAuth metadata are available, the test displays "**OAuth metadata found**" alongside "**Connected**".

### When a signed-in test call is refused

When you are signed in to the server, the test also performs one call using your sign-in. If the server refuses the call, one of the following reasons appears next to "**Connected**":

| Refusal reason | Resolution |
|---|---|
| Google API not enabled in the Cloud project | Ask the project administrator to enable the named API. Signing in again does not resolve this. |
| Sign-in lacks a required permission | Sign in again using "**Approve the extra permission**", or "**Sign in again**" when no permission is named. |
| Permission not distributed by administrator | Contact your tenant administrator. Signing in again does not resolve this. |
| Account lacks permission for the call | Use an authorized account. Signing in again does not resolve this. |

- Only these fixed reasons are displayed, never the server's raw error message; refusals outside these categories are not explained here.
- The refusal reason stays on the server's entry until a subsequent call succeeds. While it does, the entry is drawn as a warning (amber, marked "**Needs attention**") instead of green, so a refused server does not look healthy while "**Connected**". For a shared sign-in the reason (and the warning) is shown on the entry of the server that was refused, since a refusal belongs to one server; the shared card itself keeps reflecting the sign-in.
- Remembered refusals are held in memory only and cleared when you disconnect the server (for a shared sign-in, across all servers in the group).

## Sign in to an OAuth server

1. Select "**OAuth**" under **Authentication** and save the server.
2. Select "**Sign in**" on the entry. The authorization server opens in a new tab (or in the current tab after a notice if pop-ups are blocked).
3. In that tab, sign in with your own account and approve.
4. Close the tab once it reads "**You can close this tab**". The Console updates automatically.

If you start signing in to the same server from multiple Console tabs, completing sign-in in a separate authorization tab shows the success message and refreshes the connection status in every Console tab waiting for that server.

Setup is complete when the entry reads "**Connected**", displaying access token expiration (renewed automatically), granted scopes, and client identification method. Lists exceeding 12 scopes collapse into "**Scopes (N)**"; select it to view a sorted one-per-line list.

| Entry state | Meaning |
|---|---|
| Not signed in | You have not signed in yet; no session receives this server. |
| Connected | Ready to use. "**Sign in again**" is offered next to "**Disconnect**" to start a new sign-in without disconnecting first; the new one replaces the current one only when it finishes. |
| Sign in again | The stored sign-in can no longer be renewed. Select "**Sign in again**". |
| More permission needed | A tool requested an ungranted permission, or an administrator added a server, address, or scope to a shared sign-in. Select "**Approve the extra permission**" to re-authenticate. |

- **About "More permission needed"**: Permissions requested by one server's tool appear only on that server's entry—not on sibling servers in a shared sign-in—and are cleared on disconnect or after 30 days. For servers distributed with explicit scopes, permissions outside those scopes are not offered; the entry notes that the tool requires a permission your administrator does not distribute.
- **Delivered only while signed in**: the server is handed to sessions and assistants only while you are signed in. As with all servers, it takes effect from the next session you start.
- Sessions access the sign-in through a workspace relay; tokens are never written into agent configurations.
- When the authorization server lacks automatic registration, the UI displays "**A client ID is needed**". Enter the manually registered client ID (and secret if required), then select "**Save and sign in**".
- Selecting "**Disconnect**" deletes the stored sign-in and revokes it at the authorization server when supported.

### Shared sign-in groups

Servers distributed by an administrator under one client can share a single sign-in, grouped into **one card** on the page:

- The shared panel sits at the top (titled with the group name if configured), with the group's servers listed inside the card.
- The shared panel displays the status, access token expiry, granted scopes, authorization server, and "**Sign in**", "**Disconnect**", and "**Approve the extra permission**" controls.
- Signing in or disconnecting from the shared panel connects or disconnects every enabled server in the group at once and updates all entries simultaneously.
- Individual entries retain their address, "**Disable**", connection test, and targets, adding a line only when excluded ("**Not covered by this sign-in.**", with a button to resolve it).
- Servers ineligible for sharing (plain `http://`, groups too large for one sign-in, self-registered clients, or authorization servers refusing shared requests) keep individual panels.
- If the group changes while the page is open (for example, an administrator adds or removes a server), signing in or disconnecting does nothing; the Console reports the change and refreshes the panel so you can retry.
- If a server cannot currently join its group's sign-in, selecting "**Sign in**" offers "**Sign in on its own**" for that server while preserving the group's sign-in for the rest.

### Sign in to Google Workspace

When an administrator distributes Google Workspace, its services carry the **Tenant** label.

1. Keep the services you want enabled.
2. Select **Sign in** on the shared panel above their entries (or on an individual entry if the service signs in separately).
3. Sign in to your Google account and approve the requested scopes. When Google accepts the shared request, one consent connects all enabled services sharing the client; if prompted separately, sign in on each desired service.

> [!WARNING]
> **Handle session history and transcripts carefully.** Content an agent reads from Google can remain in session transcripts. Do not save that content, or summaries and notes derived from it, into agent memory.

When a session is no longer needed, or after pressing **"Disconnect"**, delete the session and permanently purge it from the trash ([Clear away finished sessions](../sessions/cleanup.md)); normal deletion only moves it to the trash. Delete assistant chats separately with **"Delete this chat"**. Perform the same cleanup if access is revoked on Google's side. See [Check Google's terms before you distribute Google Workspace](../../admin/google-workspace-mcp.md#delete-transcripts-after-a-disconnect) for additional locations and rationale.

## Answer an MCP confirmation card

A tenant administrator can enable Console confirmation cards for a distributed OAuth server. When enabled, a supported tool call requesting confirmation pauses until you respond.

Confirmation cards support forms where every field uses a fixed list of choices; forms requiring free-text input fail with an error. Cards work in both Managed and Terminal (CLI) sessions, but only with Claude Code or OpenCode; other agents immediately fail the call with an error stating confirmation is required, so use Claude Code or OpenCode for those actions.

1. Look for the card above the session's message box (or a pop-up notification in the main Console window if the conversation is not visible or cannot be matched).
2. Review the server name, tool name, and **What the server will run**:
   - Arguments appear one per line with their name and sent value. Open **Show exact JSON** to inspect the exact payload (it opens automatically if arguments cannot be represented faithfully in a table).
   - Read the server's message (inline bold and code are formatted; other lines, including URLs or explicit markdown links, appear literally) and pick an option for each required field. When options share a label or a label is translated/reworded, the underlying value appears in parentheses.
3. Select **Send answer** to submit your choices. If the server offers an option to always allow a tool, selecting it may allow future calls without prompting again.

When **Translate** is available (controlled by conversation translation settings), selecting it translates the server's message, field titles, and choices into your language. Only one language is displayed at a time; select **Original** to revert to the server's original text. Translation is machine-generated, and your answer always sends the server's exact option value regardless of displayed text.

Select **Decline** or dismiss the pop-up notification to reject the call. Calls also decline automatically at the deadline shown on the card, or disappear earlier if the agent cancels the call or stops waiting.

## What you can change, by origin

Each entry displays a badge indicating who registered it:

| Badge | Description | Allowed actions |
|---|---|---|
| Personal | Registered by you. | Test, edit, disable, and delete. |
| Tenant | Distributed to everyone in the tenant by an administrator. | Test, and disable in your own workspace (cannot edit or delete). |
| Built-in | Agent Fleet's own server and operations and monitoring integrations. | Test only (cannot edit, disable, or delete). |

- **Tenant** servers requiring per-member credentials show "**Enter values**". Values are stored encrypted in your workspace and never sent to the tenant.
- **Tenant** OAuth servers show "**Sign in**" just like personal servers; the sign-in belongs solely to you.
- Tenant distributions reach your workspace within 5 minutes. Select "**Fetch tenant set**" to pull updates immediately.
- Personal registrations sharing a name with a tenant server are ignored. The list displays "**These personal registrations are unused because a tenant-distributed server has the same name**" followed by the affected names.
- The **built-in** Agent Fleet server is delivered to every session automatically and provides completion reporting and handoff proposals.
- PagerDuty, Grafana, CloudWatch, Zabbix, and AWS appear in this list once connected on their own pages under **Operations and monitoring**.
- A built-in server never replaces an entry of the same name that you added to an agent CLI's own settings (for example with `claude mcp add` or in codex's `config.toml`). That agent does not get the built-in one, and its row says "**Not added to …**". Rename or remove your entry to get it from the next session. A server you register on this screen, or one your tenant distributes, does take the name over.

Administrator instructions are in [Distribute an MCP server to everyone](../../admin/mcp-distribute.md).

## Use a server as a watch source

A personal MCP server can also act as a source for the `watch` tool: the workspace calls `watch_resolve(ref)` and `watch_poll(subjects, cursors)` directly and notifies the requesting session on changes instead of polling. Enable "**Watch source**" under **Advanced → Used by**; it is independent of "**Sessions**", so the server does not need session access.

- Requires tenant administrator approval first (Tenant settings → **Watch sources**); saving is refused otherwise.
- Sessions watch it using `source` `ext.<ID>` (lowercase ID with `-` replaced by `_`; IDs starting with a digit are invalid) and event types prefixed with `ext.<ID>.`.
- The server receives only subject references and its own cursors, never session text. A `ref` is one ASCII line of up to 200 characters.
- Server responses arrive in the session as quoted data rather than instructions, and events are delivered only to your own sessions.
- Local (stdio) servers run with a minimal environment (`PATH`, `HOME`, `LANG`, `TMPDIR`, and variables you explicitly set).
- The workspace polls 20 subjects per batch and at most once per minute per subject. Five consecutive failures or 20 consecutive malformed responses pause the source (reported in `list_watches`). Edit or re-enable the server to resume.

## Which agents get it

- **Sessions**: Delivered **starting with the next session you launch**; running sessions are unaffected. Only agent sessions receive MCP servers (shell and SSM terminals do not). See the "Receives integration (MCP) servers" row in [Agents — what each kind can do](../../ref/agents.md).
- **Assistants**: Select servers under "**MCP servers (optional)**" in the assistant's edit form.
- **Agents**: Servers with specific agents selected are delivered only to those agent kinds.

MCP definitions committed in a repository (such as `.mcp.json`) are not managed here. Use "**Repository settings…**" in a repository's right-click menu to inspect how each agent loads them and view any warnings.

## See your MCP call counts

Open **⚙ Settings → Reports → "MCP call counts"** to view daily tool call counts sent by your workspace to tenant-distributed MCP servers, broken down by day and server. Tenant administrators see the same counts across all members.

- **Sent** includes **assumed** calls: invocations dispatched without a confirmed response still count as sent.
- **Not collected** indicates the Control Plane received no report for that day (for example, while the workspace was stopped), not zero calls. A **Partial** day may undercount actual invocations.
- Self-registered servers are excluded from these counts.
- Only call counts are shown, never billing amounts. For Google servers, links to Google's cost estimator and project billing usage are provided; Google bills successful requests, and one tool call may translate to multiple requests, so call counts do not match a bill. Column details are in [Read the MCP call counts](../../admin/mcp-distribute.md#read-the-mcp-call-counts).

## Troubleshooting

### A registered server does not show up in a session

- Running sessions are unaffected; start a new session.
- Check whether the entry shows "**Missing required values, so it is not handed out even while enabled (a header has no value).**" For a tenant server missing credentials, it reads "**No credential entered, so nothing is handed over even while enabled.**"—fill them in via "**Enter values**".
- OAuth servers are not delivered until their state reads "**Connected**".
- Check **Used by** and **Agents** under **Advanced**.

### The destination is not on the outbound allowlist

Outbound traffic from your workspace is restricted. Select "**Request access**" on the entry, enter a reason, and select "**Send request**". Once an administrator approves it, the server works. In log-only mode the server still works, but it stops once enforcement is enabled.

Tenant-distributed servers display no notice while still reachable; requesting allowlist access for them is the tenant administrator's responsibility. If one cannot connect, its entry indicates why—contact your tenant administrator.

### The sign-in never finishes

The entry notes that a sign-in started without completing.

1. Select "**Sign in**" again.
2. If "**Retry with dynamic registration**" appears, select it.
3. If it still fails, ask the server operator to trust this deployment's host (for another Agent Fleet deployment, this is the administrator's trusted client hosts setting).

### "This is this deployment's own /mcp endpoint" and the save is refused

This Agent Fleet deployment's own `/mcp` endpoint cannot be registered for sessions because it would grant sessions full user permissions. Its `/mcp/memory` endpoint is also refused because sessions already have memory via the built-in Agent Fleet server. Endpoints belonging to another Agent Fleet deployment can be registered.

### The timeout has no effect

opencode and Cursor have no equivalent setting, so configured timeouts are ignored.

## Related

- [Agents — what each kind can do](../../ref/agents.md): which agents receive MCP servers
- [Distribute an MCP server to everyone](../../admin/mcp-distribute.md): administrator guide for tenant-wide distribution
- [MCP tokens](../outside/external-claude.md): let an outside app drive this workspace
