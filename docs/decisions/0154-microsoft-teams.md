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

| Operation | Delegated permission | Admin consent by default |
|---|---|---|
| Read a channel message and its replies | `ChannelMessage.Read.All` | required |
| Post a message, reply to one | `ChannelMessage.Send` | not required |
| List the member's teams, list channels | `Team.ReadBasic.All`, `Channel.ReadBasic.All` | not required |

- The channel message APIs do not support personal Microsoft accounts.
- For these two calls the only application permission that posts is the one for message import
  (`Teamwork.Migrate.All`), so an ordinary post is made as a signed-in person.
- Replies come in pages of at most 50.
- Message search covers the signed-in person's chats as well as channels, and documents no filter for
  channels. Microsoft's pages disagree on its permission: the search overview lists
  `ChannelMessage.Read.All` beside `Chat.Read`, the API page does not list it.
- Entra does not revoke a refresh token when it is used, and gives one only for `offline_access`. A
  web app needs its own credential, a client secret or a certificate, to redeem a code and to refresh.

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

The first version reads and writes channel messages on Microsoft's global cloud. It never requests a
`Chat.*` or `ChatMessage.*` permission, so direct messages and group chats stay out of its reach
whatever a session asks for.

| Tool | Graph `v1.0` call |
|---|---|
| `list_teams` | `GET /me/joinedTeams` |
| `list_channels` | `GET /teams/{id}/channels` |
| `list_messages` | `GET /teams/{id}/channels/{id}/messages`, latest activity in the thread first |
| `get_thread` | `GET …/messages/{id}` and `…/messages/{id}/replies` |
| `post_message`, `reply_to_thread` | `POST …/messages`, `POST …/messages/{id}/replies` (decision 5) |

- **Links.** `get_thread` takes a Teams message link or ids. A link is parsed as data and never fetched:
  HTTPS, a Teams host, the channel form only. A chat link or one whose parts disagree is refused with the
  reason. A link to a reply resolves to its root (`parentMessageId`), checked against the message Graph
  returns. A `tenantId` in it must match the connection and never selects another directory.
- **Completeness.** `get_thread` follows every page, bounded in size, time and throttling retries. A
  result cut short says so and how many replies it holds, because a summary that misses the last replies
  can report a decision that was reversed.
- **Channels.** `joinedTeams` lists direct memberships, so a shared channel hosted by another team may
  not be listed. Standard and private channels are supported. A shared channel works when its link is
  given and Graph allows it, and is not promised.
- **Citations.** Each message carries its own link. Message text is returned in fields marked as
  untrusted content.
- **Search waits for a measurement.** It is added only if a real tenant shows that it works with
  `ChannelMessage.Read.All` alone, finds a known channel message and does not find a known direct
  message. Otherwise it is not built.

### 3. The tenant registers a dedicated Entra app, and chooses whether it can post

The app is single-tenant, of the Web type, and used for nothing else. It is stored like the tenant's
Jira app, with the Entra directory id added. Its credential is a client secret in the first version.

Posting is a setting of the tenant, off by default. Off means `ChannelMessage.Send` is not requested, the
post tools are not listed, and the Control Plane refuses to post. The last one is what counts: Entra may
return a token that still carries a permission granted earlier, so the scope alone does not turn posting
off.

### 4. The Control Plane keeps the member's grant and makes the Graph calls

The Control Plane exchanges the code and keeps the refresh token in its database, one grant per
membership, sealed with the tenant key. Access tokens stay in its memory. Neither is ever sent to the
workspace, the browser or a log.

**Why this departs from the rule.** 0052, 0061 and 0119 let a member's token pass through the Control
Plane and not rest there, and 0061 also keeps bodies out. A confirmation is worth only as much as the
difficulty of posting without it (Context), so for Teams alone the grant rests in the Control Plane and
message text passes through its memory. The text is still never stored or logged there.

**Sign-in.**

- It uses the tenant directory's endpoint, the code flow with PKCE (S256), a nonce and an exact redirect
  URI. The state is single-use, expires, and is bound to the browser, the Agent Fleet identity, the
  membership and the app's configuration. The callback rechecks the membership and the tenant's sign-in
  and network rules, as Jira's does, and starts no workspace.
- The ID token is validated, and the grant records its directory and object id (`tid`, `oid`). An Entra
  account is never matched to a member by email address.
- The member sees which account was returned and confirms it before the grant is used. Settings and every
  confirmation card show it. Connecting a different account is a replacement and is shown as one.

**Workspace access.** The workspace calls a fixed set of operations, those of decision 2, on
`/internal/teams/...` with a per-membership token of their own that ends with the membership's token
epoch. It cannot name a Graph path. The Control Plane builds each URL from validated ids, follows only
next-page links to the same operation on Graph's origin, and follows no redirect to another host.

**Ending a grant.** A grant has a generation, and every use checks it together with the active
membership, the active tenant and the app's configuration.

| Event | Effect |
|---|---|
| Disconnect, member suspended or removed, another account | The grant is deleted, not kept for a re-invitation |
| App removed, client id or directory id changed | Every grant of the app is deleted. Jira's app removal leaves connections in place; this does not |
| Client secret replaced for the same app | Grants stay |
| Posting turned off | Grants stay, waiting posts end, and turning it on again does not revive them |

A refresh or callback that completes after such an event is discarded. A post not yet claimed
(decision 5) is not sent; one already claimed may still arrive, and the Console says so. None of this
withdraws the consent in Entra, and the guide says how to do that there.

**Renewal.** One refresh runs per grant at a time, across processes. The new refresh token is stored
before its access token is used. A refusal that needs the person shows as "reconnect".

**Sealing.** Teams needs a master key and `AUTH=oauth` or `AUTH=proxy`. Without them it cannot be
configured, and a grant or app secret that is not sealed is refused on read as well as on write. Both
columns join the key-rotation inventory. A database restored from a backup starts with every Teams grant
disabled until its member reconnects, so that a restore cannot bring back a disconnected one.

### 5. The Control Plane posts, after the member confirms in the Console

A post tool creates a request in the Control Plane and polls for its outcome.

**The request.** The Control Plane reads the names of the team and the channel, and the root message for
a reply, from Graph itself. It then fixes one immutable draft: request id, membership, sending account,
grant generation, destination, exact text and expiry. The draft is held in memory. A repeated create with
the same request id returns the same request.

**One ending.** Each request ends once, through one row in the database whose key is the request id:
`claimed` by an approval, or `declined`, `cancelled` or `expired`. The first insert wins and the others
have no effect. An approval's insert runs in one transaction with the checks of decision 4 and of the
posting setting, and **the message is sent only after that row is committed**. If the commit fails,
nothing is sent. The row then becomes `posted` with the message id, `refused` by Graph, or `unknown`.

- **Unknown is never retried.** Graph documents no idempotency for these calls. A claimed row without a
  result, after a crash for example, reads as `unknown`. The agent and the member are told the message
  may have been posted, with a link to the channel or the root to look.
- **A lost caller.** Each poll renews a short lease. When it runs out, or the CLI cancels, the request
  ends. A caller that vanishes is noticed within the lease, not at once.
- **Restarts and overlapping processes.** A deploy on ECS can briefly run two Control Planes. A process
  asked about a request it does not hold looks at the row. When there is none it writes `cancelled`, so
  the other process can no longer claim it and "not posted" is true when it is said.
- **Time.** The overall limit must fit each CLI's own limit for a stdio tool call. Codex's default is
  300 s; the others are measured when this part is built.
- **Limits.** Requests waiting, their size and their rate are bounded per member, per tenant and for the
  Control Plane.

**Who can approve.** Only the member of that membership, signed in to the Console. The Console sends the
request id and the choice, never the text.

- The route requires a Console session, an active membership, the tenant's sign-in and network rules, a
  JSON body, and an `Origin` header that is present and equal to the Console's own. The general write
  check accepts a missing header; this route does not. A preview's subdomain is another origin.
- The route is not on the workspace listener. The Agent's tokens, bridge tokens, personal access tokens,
  `/mcp` connections and shared-session access have no operation that approves or sends.
- Previews strip the login cookies of Agent Fleet, oauth2-proxy and an AWS load balancer before a request
  reaches an app in the workspace, and forward others. Another gateway's login cookie would let that app
  act as the member. Under `AUTH=proxy`, posting therefore needs the operator to name the gateway's login
  cookies, which previews then strip.
- There is no "always allow". Every post is confirmed, in every permission mode and for every agent kind,
  because the CLI takes no part in it.

**What is shown is what is sent.** The card shows the destination, the sending account and the text as
inert text, with hidden and direction-changing characters made visible, and loads nothing the content
names. The same characters are sent as plain text, without mentions or attachments. The card's look
follows ADR 0146; the authority to approve does not, since that list is held by the Agent.

### 6. The audit names the act, not the text

The row of decision 5 is the evidence, so an attempt to send always has one, even when its outcome was
lost. The audit carries the request id, who approved, the membership, the sending account, the tool, the
team, channel and root ids, the choice, the times, the outcome and the message id. The session is
recorded as reported by the workspace, not as proven.

It never carries message text. Notifications, logs and error messages do not either, and identifiers and
links do not go into logged URLs. Reads are not audited one by one, like the other built-ins.

### 7. The Control Plane needs Microsoft's hosts, the workspace does not

The Control Plane reaches `login.microsoftonline.com` and `graph.microsoft.com`. This feature adds
nothing to the workspace's allowlist. Teams is therefore a way out of the workspace that the egress
gateway does not see. The tenant administrator opens it by registering the app, and what leaves through it
is a confirmed post.

## Limits this accepts

- **The Control Plane gathers grants.** Someone who takes both its database and its master key gets the
  Teams access of every connected member, for as long as Entra honours the refresh tokens. That is
  limited to reading only where the app was never granted `ChannelMessage.Send`.
- **Reading needs no confirmation.** Any process in the member's workspace can read, through the fixed
  operations, the channels the member can read. It can do so only while the connection exists, and it
  cannot take the token away.
- **What was read is in the workspace.** It reaches the model's provider and the session's transcript, and
  can leave through any other tool the session has. The setup screen says so before the member connects.
  How long transcripts keep it is the open question of #5177.
- **The approval is as strong as the member's Console sign-in.** Someone who controls that browser session
  can approve. That includes a member who signs in to the Console in a browser running inside a
  workspace.
- **What a thread says is untrusted input.** A message can carry instructions aimed at the agent. The
  confirmation covers posts to Teams, not what the agent does elsewhere with what it read.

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
- **A draft and a link, sent by hand in Teams.** It needs no permission to send, but the request is to
  reply from the session.
- **Grants in memory only.** Nothing could be restored or leaked at rest, but every deploy would sign
  every member out of Teams.
- **Application permissions or a bot.** A bot would post as itself and needs a public endpoint. It is
  the way to react to mentions, which is a different feature.
- **Letting the CLI ask for the confirmation.** Support differs by kind, and in a bypass mode nobody is
  asked.

## Consequences

- **Control Plane:** a fourth provider in the tenant's OAuth apps; a migration (both databases) for the
  directory id, the grants and the request rows; the sign-in, the Graph client, the drafts and the
  approval route; and a setting for the gateway's login cookies.
- **Agent:** the stdio server and a relay for the fixed operations. A workspace started before the
  upgrade has no token for them until it is restarted.
- **Tests that must exist before posting ships:** each credential a workspace or a remote client holds is
  refused by the approval route; approval races against decline, expiry, disconnect and posting turned
  off; a crash between the claim and the result; and two processes holding and answering one request.
- **Console:** the tenant's app form, the member's connection, and a card that shows a destination and a
  message rather than a table of arguments.
- **Verification:** development runs against a fake Graph server. The live check needs a Microsoft 365
  tenant with Teams and an administrator, and a one-month business trial should be enough, once its
  terms and Teams licence are checked. It checks that the reply count matches Teams, that a reply lands under its root, and the search question of decision 2.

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
