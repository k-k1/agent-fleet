---
audience: "anyone who wants agents to use an in-house tool or an outside service"
source_of_truth: "the Console's Settings > \"MCP servers (used by sessions)\" screen"
---

# Add an MCP server to your sessions

English | [日本語](mcp-servers.ja.md)

Register an MCP server and your sessions and assistants can use its tools.
This is where you add tools Agent Fleet does not ship with, such as an internal wiki, an issue tracker or a document search.

## How it works

| What you do | What the agent does |
|---|---|
| Register an MCP server | Uses the server's tools from the next session you start |
| Sign in to an OAuth server | Calls the server through a relay inside your workspace, without ever seeing the token |
| Disable a server you do not need | Does not receive a disabled server |

> [!NOTE]
> These are servers **your sessions use**. To let an outside app drive this workspace, use
> [MCP tokens & apps](../outside/external-claude.md) under **Outside access**.

## Register a server

Open **⚙ Settings → "MCP servers (used by sessions)"** and press "**Add MCP server**".
The registrations live inside your workspace, so start the workspace first if it is stopped.

![The "MCP servers (used by sessions)" tab of Settings. The built-in PagerDuty, the tenant's Corp Wiki, and the personal filesystem and Issue Tracker servers are listed; Issue Tracker has an OAuth panel reading "Connected"](../../assets/mcp-settings-en-light.webp)

| Field | What to enter |
|---|---|
| Display name | The name shown in the list. Optional |
| ID | The server name written into each agent's configuration. Filled in from the display name or the URL host until you edit it yourself |
| Transport | "**Remote (HTTP)**" (the default) or "**stdio**" |
| URL | For a remote server: the MCP endpoint URL |
| Command, Arguments, Environment variables | For stdio: the executable to start inside the workspace, its arguments (one per line) and environment variables |
| Authentication | For a remote server. See [Choose the authentication](#choose-the-authentication) |

- The ID is up to 48 letters, digits, dashes and underscores, starting with a letter or digit. It never changes once registered
- Remote servers are supported over Streamable HTTP only
- Environment-variable and header values are stored encrypted and never shown on screen again. The configuration file handed to the agent that runs the server can still contain them in plain text (a file in your home only you can read, never in a repository)
- A plain `http://` URL to a host other than this machine is accepted, but you get a warning: the token and every request travel unencrypted

> [!WARNING]
> Put credentials such as tokens in **Authentication**, not in the URL. A URL with a user name and password in it is refused.

### Choose the authentication

| Authentication | Use it for |
|---|---|
| None | A server that needs no authentication |
| Bearer token | A server that takes one token. It is sent as `Authorization: Bearer <token>` |
| Custom headers | A server that wants headers with names and values of your choosing |
| OAuth | A server that accepts only an OAuth sign-in. Nothing is typed in the form ([Sign in to an OAuth server](#sign-in-to-an-oauth-server)) |

- A Bearer token pasted with its `Bearer ` prefix is fine
- A saved token is not shown. Leave the field blank to keep it, or type a new one to replace it
- OAuth cannot be combined with fixed headers
- A saved server whose `Authorization` header is not a Bearer token (`Token …`, say) opens as Custom headers

### Advanced

"**Advanced**" starts closed, with the current values on one line beside the title (for example "Assistant, Sessions · Every agent · default timeout"). It opens by itself when you edit a server whose values are not the defaults.

| Field | What it decides |
|---|---|
| Used by | Whether the "**Assistant**", "**Sessions**" or both get the server, and whether it is a "**Watch source**" ([below](#use-a-server-as-a-watch-source)). Clear all and the entry stays but is handed to nothing |
| Agents | Which kinds of agent get the server. Select none for every agent |
| Timeout (ms) | Between 1000 and 120000. Leave it blank for each agent's default |
| Enabled | Clear it and the definition stays but is handed to nothing |

## Check it with a connection test

"**Test connection**", in the form or on a row, checks that the server answers, even before you save.

- On success you see the server's name, version, tool count and round-trip time, such as "**Connected: example-mcp 1.2.0, 3 tools (214ms)**"
- On failure you see why. Whatever the server itself printed or answered is shown as it is
- When the server asks for an OAuth sign-in, the test says "**OAuth sign-in required**" instead of failing, and lists the
  authorization server, how a client can register and the scopes it found. For a saved server whose authentication is OAuth, you can "**Sign in**" from there
- When a public tool list is available and the test finds OAuth metadata, it shows "**OAuth metadata found**" alongside "**Connected**"
- When you have signed in to the server, the test also makes one call with your sign-in. If the server refuses it, the result says why next to "**Connected**": a Google API that is not enabled in the Cloud project (ask the project's administrator to enable the API it names), a permission your sign-in lacks, a permission your administrator does not distribute for this server, or an account that has no permission for the call. Only the missing permission is fixed by signing in again ("**Approve the extra permission**"); for the other three, signing in again changes nothing. The same reason stays on the server's row until a later call goes through, so a server that reads "**Connected**" but is refused does not look healthy. The text comes from a fixed set of reasons, never from the server's own message; a refusal that does not fit one is not explained here. The remembered refusal is kept in memory only and is forgotten when you disconnect the server (for a shared sign-in, all of its servers)

## Sign in to an OAuth server

1. Choose "**OAuth**" under **Authentication** and save the server
2. Press "**Sign in**" on its row. The authorization server opens in a new tab (in this tab, after telling you, if the browser blocks the new one)
3. In that tab, sign in with your own account and approve
4. When the tab says "**You can close this tab**", close it. The row in your Console tab updates by itself

The row reads "**Connected**" when it is done, with when the access token expires (it renews itself), the scopes you
granted and how the client was identified.
A list of more than 12 scopes, here or in a connection test, is folded into "**Scopes (N)**"; press it to open a sorted list, one scope per row.

| Row state | Meaning |
|---|---|
| Not signed in | You have not signed in yet. No session gets this server yet |
| Connected | Ready to use |
| Sign in again | The saved sign-in can no longer be renewed. Press "**Sign in again**" |
| More permission needed | The server's own tool asked for a permission you have not granted, or the administrator added a server, an address or a permission to a sign-in you share with other servers. "**Approve the extra permission**" signs in again asking for it on top of what you have. A permission one server's tool asked for is shown on that server's row only, never on the other servers of a shared sign-in, and is forgotten when you disconnect or after 30 days. When the administrator distributed the server with explicit scopes, a permission outside them is not offered at all: the row says the tool needs a permission your administrator does not distribute |

- The server is handed to sessions and assistants **only while you are signed in**. Like any server, it takes effect from the next session you start
- Sessions use the sign-in through a relay inside your workspace. The token is never written into an agent's configuration
- When the authorization server offers no automatic registration, you see "**A client ID is needed**". Enter the client ID you registered
  there by hand (and the secret, if it has one) and press "**Save and sign in**"
- "**Disconnect**" deletes the saved sign-in, and revokes it at the authorization server when that supports it
- Servers your administrator distributed with one client can share one sign-in. The tab then shows the group as **one card**: the shared panel on top, headed by the group's name when your administrator set one, and the group's servers inside the card. The panel holds the state, when the access token expires, the granted scopes, the authorization server, and "**Sign in**", "**Disconnect**" and "**Approve the extra permission**". Signing in or disconnecting there connects or disconnects every server of the group that is switched on, and all of their rows update at once. Each server's own row keeps its address, "**Disable**", the connection test and its targets, and adds a line only when the sign-in does not cover that server ("**Not covered by this sign-in.**", with the button that fixes it). Servers that cannot share (plain http, a group too large for one sign-in, a client you registered yourself, an authorization server that refuses a shared request) keep their own panel
- If the group changed while the tab was open (your administrator added or removed a server, for example), signing in or disconnecting there does nothing: the Console says the shared sign-in changed and refreshes the panel. Try again on the refreshed panel
- If one server cannot join its group's sign-in right now, its "**Sign in**" asks whether to sign it in on its own. "**Sign in on its own**" signs in that server only; the group's sign-in stays for the others

### Sign in to Google Workspace

When your administrator distributes Google Workspace, its services appear with the **Tenant** label. Leave the services you want switched on and press **Sign in** on the shared panel above their rows (the panel names the services it covers; a service that signs in separately has its own **Sign in** on its row). Sign in to your Google account and approve the requested scopes. The same consent connects all switched-on services sharing the client when Google accepts the shared request. If the Console asks you to sign in separately, sign in on each service you want to use.

What an agent reads from Google can remain in the session's history. Do not save that content, or summaries and notes drawn from it, into agent memory. When you no longer need a session, or after you press **"Disconnect"**, delete it, and then delete it permanently from the trash ([Clear away finished sessions](../sessions/cleanup.md)). Deleting only moves it to the trash. A chat with the assistant is deleted separately, with **"Delete this chat"**. The same cleanup applies if access was revoked on Google's side. The administrator's page lists the other places to check and the reasons: [Check Google's terms before you distribute Google Workspace](../../admin/google-workspace-mcp.md#delete-transcripts-after-a-disconnect).

## Answer an MCP confirmation card

A tenant administrator can turn on Console confirmation cards for a distributed OAuth server.
If that server asks for confirmation during a supported tool call, the call waits for your answer.
The card supports forms with a fixed list of choices for every field. A form that asks for typed
text ends the call with an error. Cards work in both Managed and Terminal (CLI) sessions, but only
with Claude Code or OpenCode. In other agents, a call the server wants confirmed ends at once with an
error that says the server needs you to confirm it; use Claude Code or OpenCode for those actions.

1. Look for the card above the session's message box. If the session's conversation is out of view or
   the Console cannot identify the session, look for a pop-up notification in the main Console window.
2. Check the server, the tool, and **What the server will run**. It lists each argument on a row with
   its name and its value as sent.
   **Show exact JSON** shows the exact text the server will run; it opens by itself when the
   arguments cannot be shown faithfully as a table. Read the server's message (its bold and code within a line are shown as such; everything else,
   including a line with a URL or an explicit link, stays as written) and choose an option
   for each required field. When options have the same label, or a label is not the server's own
   text (translated or reworded), the card also shows the value in parentheses.
3. Press **Send answer** to send your choices to the server. If the server offers an option to
   always allow a tool, choosing it can let future calls run without another card.

When the card offers **Translate** (the conversation's translation settings apply), press it to read the server's
message, field titles and choices in your language. The card then shows one language
at a time, and **Original** switches the whole card back to the server's text. The translation is
machine translation. Your answer always sends the server's own value, whatever label is shown.

Press **Decline** or close the pop-up notification to decline the call. Agent Fleet also declines
it at the time shown on the card. The card can disappear sooner if the agent cancels the call or
stops waiting for the server.

## What you can change, by origin

Each row carries a label saying who registered it.

| Label | What it is | What you can do here |
|---|---|---|
| Personal | A server you registered | Test, edit, disable, delete |
| Tenant | A server an administrator distributed to everyone in the tenant | Test, and disable it in your own workspace. You cannot edit or delete it |
| Built-in | Agent Fleet's own server and the ops & monitoring integrations | Test only. You cannot edit, disable or delete it |

- A **tenant** server whose credential each member supplies shows "**Enter values**". The values are stored encrypted in your workspace and never reach the tenant
- A **tenant** server that uses OAuth offers "**Sign in**" like one of your own. The sign-in is yours alone
- The tenant's servers reach your workspace within 5 minutes. To take them in now, press "**Fetch tenant set**"
- A personal registration with the same name as a tenant server is not used. The list then says "**These personal registrations are unused because a tenant-distributed server has the same name**", followed by their names
- The **built-in** Agent Fleet server goes to every session with no setup. Sessions use it to report that they are done or to propose a handoff
- The PagerDuty, Grafana, CloudWatch and AWS integrations appear in the list once you connect them on the **Ops & monitoring** tab

How administrators distribute servers is in [Distribute an MCP server to everyone](../../admin/mcp-distribute.md).

## Use a server as a watch source

An MCP server of yours can also feed the `watch` tool: the workspace calls the server's `watch_resolve(ref)` and
`watch_poll(subjects, cursors)` tools itself, and the session that asked is told when something happens, instead of polling.
Turn on "**Watch source**" under **Advanced → Used by**. It is independent of "**Sessions**": the server needs no access to your sessions.

- Your tenant admin has to allow it first (Tenant settings → **Watch sources**). Until then the save is refused
- A session watches it with `source` `ext.<ID>` (the ID in lower case, `-` as `_`; an ID that starts with a digit cannot be used) and types that start with `ext.<ID>.`
- The server receives only the subject references and its own cursors, never session text, and a `ref` is one line of ASCII (200 characters at most)
- What the server answers reaches the session as quoted data, never as an instruction. Its events go only to your own sessions
- A local (stdio) server starts with a reduced environment (`PATH`, `HOME`, `LANG`, `TMPDIR` and the variables you set on it)
- The workspace asks for 20 subjects at a time, each subject at most once a minute. Five failed calls in a row, or 20 malformed replies in a row, pause the source; `list_watches` shows why. Edit or re-enable the server to resume

## Which agents get it

- **Sessions**: a server reaches sessions **from the next session you start**. Running sessions are not affected.
  Agent sessions receive servers; shell and SSM terminals do not. How each kind differs is in the "Receives integration (MCP)
  servers" row of [Agents — what each kind can do](../../ref/agents.md)
- **Assistants**: choose the servers in the assistant's edit form, under "**MCP servers (optional)**"
- A server with **Agents** selected goes only to those kinds of agent

MCP definitions committed in a repository (`.mcp.json` and the like) are not handled on this tab. "**Project settings…**" in the
repository's right-click menu shows how each agent picks them up, with warnings.

## See your MCP call counts

Open **Settings** → **Workspace** → "**MCP call counts**" to see how many tool calls your workspace sent to the servers your tenant distributes, by day and server. Your tenant administrator sees the same numbers for every member.

- **Sent** includes **assumed** calls: a call sent without a confirmed answer counts as sent.
- **Not collected** means the Control Plane never received that day (for example, your workspace was stopped), not zero calls. A **Partial** day may count fewer calls than you made.
- Servers you registered yourself are not counted here.
- It shows counts, never money. For Google's servers it links Google's cost estimator and project billing usage; Google bills successful requests, and one tool call can be several requests, so the numbers do not match a bill. What each column means is in [Read the MCP call counts](../../admin/mcp-distribute.md#read-the-mcp-call-counts).

## When it goes wrong

### A registered server does not show up in a session

- Running sessions are not affected. Start a new session
- Check whether the row says "**Missing required values, so it is not handed out even while enabled (a header has no value).**" A tenant server whose credential you have not entered says "**No credential entered, so nothing is handed over even while enabled.**" instead: fill it in with "**Enter values**"
- An OAuth server is not handed out until its row reads "**Connected**"
- Check **Used by** and **Agents** under **Advanced**

### The destination is not on the outbound allowlist

Your workspace's outbound traffic is restricted. Press "**Request access**" on the row, give a reason and press "**Send request**".
The server works once an administrator approves it. While egress is log-only it still works, but it stops once enforcement is switched on.

A server your tenant distributed shows nothing about this while it still works: getting its destination allowed is the tenant administrator's job. If it cannot connect, its row says so; ask your tenant administrator.

### The sign-in never finishes

The row says a sign-in was started but never finished.

1. Press "**Sign in**" again
2. If "**Retry with dynamic registration**" appears, press it
3. If it still does not get through, ask the server's operator to trust this deployment's host.
   For another Agent Fleet deployment, that is its administrator's trusted client hosts setting

### "This is this deployment's own /mcp endpoint" and the save is refused

This Agent Fleet's own `/mcp` cannot be registered for sessions, because it would hand them your full authority.
Its `/mcp/memory` is refused too: sessions already have memory through the built-in Agent Fleet server. Another Agent Fleet deployment can be registered.

### The timeout has no effect

opencode and Cursor have no equivalent setting, so a timeout is ignored there.

## Related

- [Agents — what each kind can do](../../ref/agents.md): which agents receive MCP servers
- [Distribute an MCP server to everyone](../../admin/mcp-distribute.md): administrators distribute a server to the whole tenant
- [MCP tokens & apps](../outside/external-claude.md): let an outside app drive this workspace
