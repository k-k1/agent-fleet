# 0154. Microsoft Teams: a built-in MCP server whose Graph calls, tokens and confirmed posts stay in the Control Plane

English | [日本語](0154-microsoft-teams.ja.md)

- Status: **proposed** (2026-12-21)
- Follow-ups: #6766
- Related: [0061](0061-work-item-inbox.md) (the rule this departs from: the Control Plane holds no member token) /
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
  only a request the Control Plane signed for the member. Its held-call list is in the Agent process.

A credential in the workspace store is not out of a session's reach. Sessions run as the Agent's user
and can read `AF_SECRET_KEY`, so a process in the workspace can open the store. With a Teams token in
it, such a process could post as the member without any confirmation.

Work IQ, Microsoft's remote MCP server, names `https://login.microsoftonline.com/organizations/v2.0`
as its authorization server, whose metadata states the issuer
`https://login.microsoftonline.com/{tenantid}/v2.0`. The discovery of ADR 0119 refuses the mismatch
(measured 2026-12-21, unauthenticated).

## Decision

### 1. A built-in server, `mcp-run teams`, that holds nothing

Teams is a built-in like Zabbix: a stdio MCP server inside `workspace-agent`, listed in the registry
and given to sessions and the assistant of a member who connected it. Unlike Zabbix it has no
credential and does not call the service. It asks the Agent, and the Agent asks the Control Plane, which
calls Graph. The model does the summarising.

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

### 4. The Control Plane keeps the member's grant and makes the Graph calls

The member signs in from Settings, and the Control Plane exchanges the code. It keeps the refresh token
in its database, sealed with the tenant key like the app's client secret, one row per membership.
Neither token is ever sent to the workspace, the browser or a log.

This departs from 0052, 0061 and 0119, where a member's token lives in their workspace. The reason is
decision 5: a confirmation is worth only as much as the difficulty of posting without it. The departure
is for Teams alone. The rest of the rule stands: message text passes through the Control Plane's memory
and is never stored or logged there.

- The workspace reaches a fixed set of operations, those of decision 2, with a per-membership token of
  their own (`/internal/teams/...`). It cannot name a Graph path. The Control Plane builds each URL from
  validated ids and follows only next-page links on Graph's own origin.
- Graph applies the member's own access to teams and channels.
- Disconnecting deletes the row and so ends access at once. So does removing the member or the tenant's
  app. The consent in Entra remains, which the guide says.
- A deployment without a master key stores sealed columns in plaintext, so Teams cannot be connected
  there.

### 5. The Control Plane posts, after the member confirms in the Console

A post tool creates a request in the Control Plane and waits for its outcome. The Control Plane:

1. reads the names of the team and the channel, and the root message for a reply, from Graph itself,
   never from the call's arguments;
2. holds the request in memory, and the Console shows the destination and the exact text, read from the
   Control Plane and not from the Agent;
3. on approval, sends that same text once.

- **Only the member's Console sign-in can approve,** for the same membership, with the same-origin check
  of other Console writes. A workspace token, a personal access token and the `/mcp` connection cannot.
- The workspace can create, poll and cancel a request. It has no operation that approves or sends.
- A decline, a closed card, the time limit, a waiting call that went away, or a Control Plane restart
  before the approval posts nothing.
- There is no "always allow". Every post is confirmed, in every permission mode and for every agent
  kind, because the CLI takes no part in it.
- The wait is a poll and not one long request, so it does not depend on an ingress timeout. The time
  limit must fit each CLI's own tool-call limit. Codex cuts a call at 300 s unless its definition says
  otherwise; the other kinds are measured when this part is built.
- Text is sent as plain text, without mentions or attachments.
- A send whose outcome is unknown is not repeated. The result says the message may have been posted and
  tells the agent to read the thread first.
- The number of requests waiting per member is bounded, so a session cannot bury the member in cards.

### 6. The audit names the act, not the text

The Control Plane writes a row for each answer and for its outcome: who, the tool, the team and channel
ids, the choice, and the message id once posted. It performs the send itself, so no post it makes lacks a
row. The session is recorded as reported by the workspace, not as proven. The row never carries message
text. Reads are not audited one by one, like the other built-ins.

### 7. The Control Plane needs Microsoft's hosts, the workspace does not

The Control Plane reaches `login.microsoftonline.com` and `graph.microsoft.com`. Nothing is added to the
workspace's allowlist, and `graph.microsoft.com`, which also accepts file uploads, stays closed to
sessions. Teams is therefore a way out of the workspace that the egress gateway does not see. The tenant
administrator opens it by registering the app, and what leaves through it is a confirmed post.

## Limits this accepts

- **The Control Plane gathers grants.** Someone who takes both its database and its master key gets the
  Teams access of every connected member, for as long as Entra honours the refresh tokens. A tenant that
  leaves posting off limits that to reading channels.
- **Reading needs no confirmation.** Any process in the member's workspace can read, through the fixed
  operations, the channels the member can read. It can do so only while the connection exists, and it
  cannot take the token away.
- **The approval is as strong as the member's Console sign-in.** Someone who controls that browser
  session can approve.
- **What a thread says is untrusted input.** A message can carry instructions aimed at the agent. The
  confirmation covers posts to Teams, not what the agent does elsewhere with what it read.
- **Session transcripts keep what was read.** The same question is open for Google Workspace (#5177).

## Rejected

- **Work IQ.** It is refused by our discovery as above, needs metered Copilot billing and
  administrator setup, and reaches far more than Teams.
- **A hosted Teams MCP from a third party.** The organisation's messages would pass through another
  company.
- **A separately operated MCP server.** It adds a service to run and a second place that holds tokens.
- **The token in the workspace, as for Jira.** This was the first draft. The confirmation would guard the
  tool only: a process that opened the store could call Graph itself.
- **A read-only token in the workspace and posting in the Control Plane.** Entra's documentation does not
  say that a token requested with fewer scopes carries only those, so it would take two app
  registrations and two sign-ins to be sure.
- **The refresh token in the workspace, sealed under a key only the Control Plane has.** The Control
  Plane would then hold no grant at rest. But one grant would live in two places, so disconnecting, key
  rotation and a wiped home would each need their own handling, to help only when the database and the
  key leak and the workspaces do not.
- **An Entra app owned by Agent Fleet.** One consent and one publisher identity for every customer's
  messages, as rejected for Google in ADR 0146.
- **Application permissions or a bot.** A bot would post as itself and needs a public endpoint. It is
  the way to react to mentions, which is a different feature.
- **Letting the CLI ask for the confirmation.** Support differs by kind, and in a bypass mode nobody is
  asked.

## Consequences

- **Control Plane:** a fourth provider in the tenant's OAuth apps, a migration for the directory id and
  the members' grants (included in key rotation), the sign-in, the Graph client, the held posts, and the
  audit rows. The held posts live in one process, so an answer that reaches another replica finds
  nothing and posts nothing. The shipped deployments run one.
- **Agent:** the stdio server and a relay for the fixed operations. A workspace started before the
  upgrade has no token for them until it is restarted.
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
