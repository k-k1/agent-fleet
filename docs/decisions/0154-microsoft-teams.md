# 0154. Microsoft Teams: a built-in MCP server that acts as the member, and posts only what the member confirmed

English | [日本語](0154-microsoft-teams.ja.md)

- Status: **proposed** (2026-12-21)
- Follow-ups: #6766
- Related: [0061](0061-work-item-inbox.md) (the member's token lives in their workspace) /
  [0052](0052-tenant-git-oauth.md) (the tenant's own OAuth app) /
  [0031](0031-mcp-registry.md) (built-in servers in the registry) /
  [0113](0113-member-origin-mark.md) (proof that a request came from the member) /
  [0119](0119-mcp-client-oauth.md) (OAuth for registered MCP servers) /
  [0122](0122-egress-gateway.md) (the egress allowlist) /
  [0146](0146-google-workspace-mcp.md) (the confirmation card)

## Context

The request: from a session, read a Teams thread, summarise it, and post or reply. The existing chat
bridges are Discord and Slack.

What Microsoft Graph `v1.0` offers for channel threads (Microsoft's documentation, read 2026-12-21):

| Operation | Delegated permission | Admin consent |
|---|---|---|
| Read a channel message and its replies | `ChannelMessage.Read.All` | required |
| Post a message, reply to one | `ChannelMessage.Send` | not required |
| List the member's teams, list channels | `Team.ReadBasic.All`, `Channel.ReadBasic.All` | not required |

- The channel message APIs do not support personal Microsoft accounts.
- Posting with application permissions exists only for message import (`Teamwork.Migrate.All`), so an
  ordinary post is made as a signed-in person.
- Replies come in pages of at most 50.
- Message search covers the signed-in person's chats as well as channels, and documents no filter for
  channels. Microsoft's pages disagree on its permission: the search overview lists
  `ChannelMessage.Read.All` beside `Chat.Read`, the API page does not list it.
- Entra does not revoke a refresh token when it is used, and gives one only for `offline_access`. A
  web app needs its client secret to redeem a code and to refresh.

What Agent Fleet already has:

- **A built-in MCP server it serves itself.** `mcp-run zabbix` answers on stdio inside the
  `workspace-agent` binary, and is given only to members who connected Zabbix.
- **A member sign-in through the tenant's own app.** For Jira the Control Plane holds the client secret
  and the callback, and the member's tokens live in their workspace.
- **A confirmation only a person can give.** ADR 0146's card is answered through a route that accepts
  only a request the Control Plane signed for the member. Its held-call list is in the Agent process,
  and today only the HTTP relay files calls in it.

Work IQ, Microsoft's remote MCP server, names `https://login.microsoftonline.com/organizations/v2.0`
as its authorization server, whose metadata states the issuer
`https://login.microsoftonline.com/{tenantid}/v2.0`. The discovery of ADR 0119 refuses the mismatch
(measured 2026-12-21, unauthenticated).

## Decision

### 1. A built-in server, `mcp-run teams`

Teams is a built-in like Zabbix: a stdio MCP server inside `workspace-agent`, listed in the registry
and given to sessions and the assistant of a member who connected it. The model does the summarising;
the server only fetches and posts.

### 2. Channel threads only

The first version reads and writes channel messages. It never requests a `Chat.*` or `ChatMessage.*`
permission, so direct messages and group chats stay out of its reach whatever a session asks for.

| Tool | What it does |
|---|---|
| `list_teams`, `list_channels` | Find a destination by name |
| `list_messages` | Recent threads of one channel |
| `get_thread` | The root and its replies, from a Teams link or from ids |
| `post_message`, `reply_to_thread` | Decision 5 |

- `get_thread` follows every page. When it stops at a size limit it says so and how many replies it
  returned, because a summary that misses the last replies can report a decision that was reversed.
- A link to a reply resolves to its root (`parentMessageId`).
- Each message carries its own link, so a summary can cite it.
- **Search waits for a measurement.** It is added only if a real tenant shows that it works with
  `ChannelMessage.Read.All` alone and returns no chat messages. Otherwise it is not built.

### 3. The tenant registers the Entra app, and chooses whether it can post

The app is single-tenant and of the Web type. It is stored like the tenant's Jira app, with the Entra
directory id added, and sign-in goes to that directory's endpoint and not to `common`. Posting is an
optional scope group, off by default. Without it `ChannelMessage.Send` is not requested and the post
tools are not listed.

### 4. The member signs in, and the token stays in their workspace

The flow is Jira's: the Control Plane starts it, owns the callback, exchanges the code and hands the
tokens to the Agent without storing them. The Agent renews them through the Control Plane, which adds
the client secret. Graph applies the member's own access to teams and channels; Agent Fleet adds no
access of its own. Disconnecting deletes the stored tokens and does not withdraw the consent in Entra,
which the guide says.

### 5. The Agent posts, after the member confirms

`mcp-run teams` cannot post. It hands the call to the Agent process, which:

1. reads the names of the team and the channel, and the root message for a reply, from Graph itself,
   never from the call's arguments;
2. holds the call in ADR 0146's list, and the Console shows the destination and the exact text;
3. on approval, sends that same text once.

- A decline, a closed card, the time limit, or a CLI that gave up before the approval posts nothing.
- There is no "always allow". Every post is confirmed, in every permission mode.
- The Agent, not the CLI, asks for the confirmation, so it does not depend on the CLI supporting
  elicitation. Codex did not when ADR 0146 measured it.
- Text is sent as plain text, without mentions or attachments.
- A send whose outcome is unknown is not repeated. The result says the message may have been posted and
  tells the agent to read the thread first.
- The time limit must fit each CLI's own tool-call limit. Codex cuts a call at 300 s unless its
  definition says otherwise; the other kinds are measured when this part is built.

### 6. The audit names the act, not the text

A confirmation writes ADR 0146's audit row: who, the server, the tool, the choice, and the session when
the Agent could verify it. For Teams it also carries the team and channel ids and, once posted, the
message id. It never carries message text. Reads are not audited one by one, like the other built-ins.

### 7. The egress allowlist is not widened by default

The workspace needs `graph.microsoft.com`. That host also accepts file uploads, and the default list
leaves general upload endpoints to the administrator. The connection names the host when the egress
gateway refuses it. The token exchange runs in the Control Plane, so the workspace does not need
`login.microsoftonline.com`.

## Limits this accepts

- **The confirmation guards the tool, not the token.** A session runs as the same user as the Agent, so
  a process that took the token out of the store could call Graph without the card. An administrator who
  cannot accept that leaves posting off, and then no token can post through `ChannelMessage.Send`.
- **What a thread says is untrusted input.** A message can carry instructions aimed at the agent. The
  confirmation covers posts to Teams, not what the agent does elsewhere with what it read.
- **Session transcripts keep what was read.** The same question is open for Google Workspace (#5177).

## Rejected

- **Work IQ.** It is refused by our discovery as above, needs metered Copilot billing and
  administrator setup, and reaches far more than Teams.
- **A hosted Teams MCP from a third party.** The organisation's messages would pass through another
  company.
- **A separately operated MCP server.** It adds a service to run and a second place that holds tokens.
- **An Entra app owned by Agent Fleet.** One consent and one publisher identity for every customer's
  messages, as rejected for Google in ADR 0146.
- **Application permissions or a bot.** A bot would post as itself and needs a public endpoint. It is
  the way to react to mentions, which is a different feature.
- **Letting the CLI ask for the confirmation.** Support differs by kind, and in a bypass mode nobody is
  asked.

## Consequences

- **Control Plane:** a fourth provider in the tenant's OAuth apps, a migration for the directory id, the
  sign-in, callback and renewal routes, and the added audit fields.
- **Agent:** the connection, the Graph client, the stdio server, and a second way into the held-call
  list. Today that path is written for the relay's HTTP calls.
- **Console:** the tenant's app form, the member's connection, and a card that shows a destination and a
  message rather than a table of arguments.
- **Verification:** development runs against a fake Graph server. The live check needs a Microsoft 365
  tenant with Teams and an administrator, and a one-month business trial is enough. It checks that the
  reply count matches Teams, that a reply lands under its root, and the search question of decision 2.

## Sources

Microsoft Learn, read on 2026-12-21:

- [Permissions reference](https://learn.microsoft.com/en-us/graph/permissions-reference)
- [List replies](https://learn.microsoft.com/en-us/graph/api/chatmessage-list-replies?view=graph-rest-1.0),
  [post a message](https://learn.microsoft.com/en-us/graph/api/channel-post-messages?view=graph-rest-1.0),
  [reply](https://learn.microsoft.com/en-us/graph/api/chatmessage-post-replies?view=graph-rest-1.0)
- [Search overview](https://learn.microsoft.com/en-us/graph/api/resources/search-api-overview?view=graph-rest-1.0),
  [search query](https://learn.microsoft.com/en-us/graph/api/search-query?view=graph-rest-1.0),
  [searching Teams messages](https://learn.microsoft.com/en-us/graph/search-concept-chat-messages)
- [Deep links](https://learn.microsoft.com/en-us/microsoftteams/platform/concepts/build-and-test/deep-link-teams)
- [Authorization code flow](https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-auth-code-flow),
  [refresh tokens](https://learn.microsoft.com/en-us/entra/identity-platform/refresh-tokens)
