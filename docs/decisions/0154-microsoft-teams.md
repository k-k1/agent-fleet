# 0154. Microsoft Teams: a built-in MCP server whose Graph calls, tokens and approvals stay in the Control Plane

English | [日本語](0154-microsoft-teams.ja.md)

- Status: **proposed** (2026-12-21)
- Follow-ups: #6766
- Related: [0061](0061-work-item-inbox.md) (the rule this departs from: the Control Plane holds no member token) /
  [0052](0052-tenant-git-oauth.md) (the tenant's own OAuth app) /
  [0031](0031-mcp-registry.md) (built-in servers in the registry) /
  [0113](0113-member-origin-mark.md) (proof that a request came from the member) /
  [0119](0119-mcp-client-oauth.md) (OAuth for registered MCP servers) /
  [0122](0122-egress-gateway.md) (the egress allowlist) /
  [0146](0146-google-workspace-mcp.md) (the confirmation card) /
  [0021](0021-scheduled-execution.md) (schedules, and the hold on what a session writes)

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
- The permission tables of the two posting calls list one application permission, `Teamwork.Migrate.All`,
  for message import. Separately, an app installed in a team can be allowed to send there as the app
  (`ChannelMessage.Send.Group`). Posting as the member needs the delegated permission above.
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
- **No search in the first version.** Microsoft's message search also covers the person's chats. Adding it
  later needs `ChannelMessage.Read.All` to be enough on a real tenant, and the Control Plane to pass on
  only hits it has verified to be channel messages.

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

**Why this departs from the rule.** The Control Plane holds no member token (0061), and no body either.
Where it exchanges or renews one (0052, and 0119 for a tenant's confidential client), the token passes
through and does not rest there. A confirmation is worth only as much as the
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
| Posting turned off | Grants stay. The setting's generation advances, so a waiting post ends and turning posting on again does not revive it |

A refresh or callback that completes after such an event is discarded. A post not yet claimed
(decision 5) is not sent; one already claimed may still arrive, and the Console says so. None of this
withdraws the consent in Entra, and the guide says how to do that there.

**Renewal.** One refresh runs per grant at a time, across processes. The new refresh token is stored
before its access token is used. A refusal that needs the person shows as "reconnect".

**Sealing and sign-in mode.** Teams needs a master key and `AUTH=oauth`. Without them it cannot be
configured, and a grant or app secret that is not sealed is refused on read as well as on write. Both
columns join the key-rotation inventory. `AUTH=dev` has no authentication. `AUTH=proxy` is left out of the
first version: an approval there is only as good as the gateway in front, and previews strip the login
cookies of the gateways they know and forward others, so an app in a workspace could receive a cookie that
acts as the member.

**Restoring a backup.** The Control Plane cannot tell a restored database from a restart, so a restore has
a step of its own, run before any Control Plane serves from it. It deletes every Teams grant and `open`
request, and starts a new Teams epoch, a fresh one even when the same backup is restored twice. Request
ids, callers' keys, unfinished sign-ins and the workspace's Teams token all belong to an epoch, and those
of an earlier one are refused. A request from before the restore is answered with "may have been posted",
since its row may be missing, and a repeat of it does not become a new card. The bundled restore runs the
step, and the guide requires it for a restore by other means.
### 5. The Control Plane posts, after the member approves in the Console

A post tool creates a request in the Control Plane and polls for its outcome.

**The request.** The Control Plane reads the names of the team and the channel, and the root message for
a reply, from Graph itself. It writes a row without any text: request id, membership, sending account,
destination ids, the generations of the grant and of the posting setting, the process that owns it, the
deadline and the lease. Only then does it show the card. The text stays in the owner's memory, in one
draft that never changes. The caller names each request with a key of its own. A repeated create with the
same key returns the existing request, whichever process it reaches, and never replaces its draft.

**One ending.** The row's state is the only authority on what happened:

`open` → `claimed` → `posted`, `refused` or `unknown`; or `open` → `declined`, `cancelled` or `expired`

- **Every change is conditional on the state before it,** so one ending wins. The one that loses reads the
  row and reports what won.
- **An approval claims.** In one transaction, it takes the locks that a change to the grant, the posting
  setting or the membership also takes. It then checks both generations, the membership, the deadline and
  the lease, by the database's clock, and moves the row to `claimed`. A revocation that came first prevents
  the post, and a claim that came first may finish.
- **Only the process that committed the claim sends,** once, without an automatic retry or redirect. If it
  cannot tell whether the commit succeeded, it does not send.
- **"Not posted" is said only from a row that ended without a claim.** While Graph is running the answer
  is "sending". A claimed row without a result after a bounded time reads as `unknown`. So does a request
  whose row cannot be read.
- **Unknown is never retried.** Graph documents no idempotency for these calls. The agent and the member
  are told the message may have been posted, with a link to the channel or the root to look.
- **Closing the card declines.** When a claim came first, the Console shows its outcome instead. Losing the
  tab ends nothing by itself; the lease and the deadline do.
- **A lost caller.** Each poll renews the short lease, on any process. When it runs out, or the CLI
  cancels, the request ends.
- **A lost owner.** A deploy on ECS can briefly run two Control Planes. A process that stops cancels its
  `open` requests. After a crash they expire, because nobody else has the text. An approval that reaches a
  process without the draft claims nothing.
- **Time.** The overall limit must fit each CLI's own limit for a stdio tool call. Codex's default is
  300 s; the others are measured when this part is built.
- **Bounds.** Open requests, their size and their rate are bounded per member, per tenant and for the
  Control Plane. An ended row and its key are kept longer than any caller retries.

**Who can approve.** Only the member of that membership, signed in to the Console. The Console sends the
request id and the choice, never the text.

- The route requires a Console session, an active membership, the tenant's sign-in and network rules, a
  JSON body, and an `Origin` header that is present and equal to the Console's own. The general write
  check accepts a missing header; this route does not. A preview's subdomain is another origin.
- The route is not on the workspace listener. The Agent's tokens, bridge tokens, personal access tokens,
  `/mcp` connections and shared-session access have no operation that approves or sends.
- Every post needs this card, in every permission mode and for every agent kind, because the CLI takes no
  part in it. The one exception is a permission the member gave beforehand (decision 8).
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
gateway does not see. The tenant administrator opens it by registering the app. Text leaves through it only
as a post the member approved or permitted beforehand.

### 8. A member can permit a schedule's posts beforehand

A scheduled run has nobody at the Console, so its post would wait for a card and expire. Two uses the owner
named: a run that analyses a production audit log and posts its assessment when something looks wrong, and a
run that reviews the project's commits and posts the review. For these a member can give a permission: posts
that fit it are sent without a card. It lets an agent write in the member's name unread, so it is narrow, it
ends, and only the member can give it.

**Which schedules.** The first version covers schedules that run at a time and start a new session each
time (`session_mode=new`, no gate), with an agent kind whose Teams server process belongs to that one session.
The Console offers the permission only there. Reused sessions, the assistant and gated schedules are left out:
a running session cannot be handed a credential for one turn, and a gate reads a saved query that can change
without the schedule changing.

**Giving it.** Permissions are a tenant setting of their own, off by default and separate from posting. The
member creates one in the Console, on a route with decision 5's conditions, for a schedule that is already
approved. The Console shows all of the following, and the permission is bound to the version shown. An agent
can ask for a permission in words, but has no operation that creates, widens or extends one.

| Part | Choice |
|---|---|
| Schedule | One, and it has at most one permission |
| Destination | One channel, for new posts and for replies under this permission's own posts; or one thread, for replies |
| How much | Posts per run and per day (UTC). One per run unless the member raises it, up to a fixed ceiling |
| How long a run may post | One hour unless the member raises it, at most six |
| Until when | An end date, at most 90 days ahead |

It needs a connection that already carries `ChannelMessage.Send`; without it the Console asks for a reconnect
first, not the run at night.

**It follows what the member saw.** The schedule gets a run version, which advances when what it runs, when,
where or its gate changes, whoever makes the edit. The permission is suspended then, and the Console says so,
until the member gives it again. Pausing, resuming or hiding the schedule does not advance it. Approving a
schedule that a session wrote (0021) does not approve posting.

**Only the timed run opens it.** The Control Plane records what each fire came from, which it does not do
today: the approved time, the Console's "run now", or a session's. Only the first opens the permission. The
member who presses "run now" is at the Console and gets cards. A fire of unknown origin opens nothing.

A session cannot move the approved time. While the schedule has a permission, "run now" and "resume" from the
workspace are refused, since both set the next run anew. A pause, from either side, closes the open run for
posting and keeps the permission. A resume in the Console keeps it too and shows the next time.

**One budget per occurrence.** Opening writes a row whose key is the schedule and the approved time it was due,
in a transaction that reads the schedule again and checks the run version, that it is enabled and approved, and
that the same timed booking is still live. The time alone does not show that: a "run now" can book the same
second. Giving a permission, pausing and re-arming take the same lock. A retry, a restart
or a second Control Plane finds that row and gets no new posts and no more time. A duplicate delivery of the
prompt shares the one budget.

**How the run gets it.** Once the workspace is awake, the Control Plane sends a token with the request that
creates the session, and the time starts then. The Agent gives it to that session's Teams server and not to the
prompt.

**It covers the scheduled task, not the session.** The task is the turn that delivers the
schedule's prompt, and it must be the session's first. If the prompt was not delivered, or other input came
first, nothing is posted and the history says so. The permission closes when that turn completes, fails or is cancelled, and before the session takes any other input. A member who
opens the session later and asks for a post gets a card. The time and the posts are outer limits. The workspace
can close it early and cannot extend it, so an agent kind qualifies only if the Agent can tell when that turn
ends. A task that leaves its post to work in the background after the turn does not post, and the history says
why.

**The claim.** It is decision 5's, with the permission in place of the approval. One transaction takes the
same locks as every change below, and checks: the membership and the tenant, both tenant settings, the grant
and sending account, the Teams epoch, the permission and its end, the schedule's run version, the open run and
its time, the operation and the exact destination, and both counts. The same transaction counts the post, once
per request, whatever its outcome. A permission has one post in flight at a time.

**Replies under its own posts.** The parent must be a message the Control Plane recorded as posted under this
permission, in that channel. The message ids are kept as long as the permission, so a later run can add to an
earlier report. Giving a suspended permission again for the same schedule and destination
keeps them; a new permission after a deleted one starts with none. An unknown post,
or one the member made, does not count.

**What stops it.**

| Event | Effect |
|---|---|
| The member stops it; the schedule is deleted; a grant ends (decision 4); either tenant setting is turned off; a restore | The permission is deleted. Turning a setting on again does not bring it back |
| Graph refuses for want of access, or the destination is gone | Suspended until the member gives it again |
| A send that ends as unknown | Counted and notified. A second one in a row suspends it, so that one network fault does not silence a monitor |

"In a row" counts sends the Control Plane claimed and settled as `unknown`, once each. A status that could not
be read is not one. A confirmed post or a refusal starts the count again; a run that sends nothing leaves it.
Settling a claim also frees the place in flight, and the process that made it can no longer start the send. An
outcome that arrives late does not touch a permission given since. The next run may post a new report; the
unknown one is never sent again.

**A silent run is visible.** The schedule's history shows what came of the posting and not only that the run
started. It is derived from the run's row and its requests, so a failed or possibly posted one stays visible
beside a success.

- The agent says "nothing to post" with a tool, in a run that made no request. The history shows it as the
  agent's statement. It does not prove that the log was clean or the review sound.
- A run that ends, or runs out of time, with neither a post nor that statement is a failure, also after a
  crash.
- Every post, failure and unknown outcome files a notification, with a link to the message, or to the channel
  when it is unknown.
- A request that does not fit gets the reason and no card, and the member can open the session and post from
  there.

The audit row names the permission and its version, who gave it, and the run.

## Limits this accepts

- **A permission lets text out that nobody read first.** What an agent writes can be wrong, and what it read can
  steer it. That matters most for the uses above: an attacker writes part of an audit log, and anyone who can
  commit writes part of a review's input. They can try to have a finding left out, or a false one posted. The
  permission bounds where, how often and until when, not what. A posted assessment is an addition to the
  alerts a system already has, not a replacement, and what a report quotes, secrets and personal data
  included, reaches everyone in the channel. The Console and the guide say so.
- **A permission guards against the wrong place and amount, not against the workspace.** The run's token is a
  short-lived credential that any process there can read, since sessions share one user. It does not prove which
  process or prompt made the post. The files, skills and instructions a run reads can change without the
  schedule changing.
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
- **A restore done without its step brings back old grants,** including disconnected ones, until each is
  disconnected again.
- **What a thread says is untrusted input.** A message can carry instructions aimed at the agent. The
  approval covers posts to Teams, not what the agent does elsewhere with what it read.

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
- **A permission for any session, for a day.** It has no run to bound it, and any process in the workspace could
  use it the whole time. The uses above do not need it, so it waits for one that does.
- **A standing "always allow".** Without a destination, a count and an end, one careless press would give every
  later session the member's voice.
- **Letting an approved schedule post without a permission of its own.** The member would approve a prompt and
  a time, and not see that it can write to Teams.
- **Checking the text by a model before an automatic post.** It can be steered by the same text. It would look
  like a review and not be one.
- **Letting the CLI ask for the confirmation.** Support differs by kind, and in a bypass mode nobody is
  asked.

## Consequences

- **Control Plane:** a fourth provider in the tenant's OAuth apps; a migration (both databases) for the
  directory id, the grants and the request rows; the sign-in, the Graph client, the drafts and the
  approval route; the permissions, the opened runs, and in the scheduler the origin of a fire and the run
  version; and the restore step, also in the bundled restore.
- **Agent:** the stdio server and a relay for the fixed operations. A workspace started before the
  upgrade has no token for them until it is restarted.
- **Tests that must exist before posting ships:** each credential a workspace or a remote client holds is
  refused by the approval route; an approval races against decline, an expiring lease, disconnect, and
  posting turned off and on; a create whose response was lost is repeated on another process; a crash
  between the claim and the result; and a restore from before a disconnect and before a send.
  Before permissions ship: a fire from each origin, a repeated and an overlapping fire of one occurrence, a
  pause and resume between listing and opening, input after the scheduled turn, a second unknown outcome across
  a restart, and a post against an edit, a stop and an expiry. The live check runs both uses, with a finding
  and without one.
- **Order:** permissions are built after posting with a card has shipped, as a change of their own.
- **Console:** the tenant's app form, the member's connection, and a card that shows a destination and a
  message rather than a table of arguments, and later the permissions.
- **Verification:** development runs against a fake Graph server. The live check needs a Microsoft 365
  tenant with Teams and an administrator, and a one-month business trial should be enough, once its
  terms and Teams licence are checked. It checks that the reply count matches Teams and that a reply lands
  under its root.

## Sources

Microsoft Learn, read on 2026-12-21:

- [Permissions reference](https://learn.microsoft.com/en-us/graph/permissions-reference)
- [List replies](https://learn.microsoft.com/en-us/graph/api/chatmessage-list-replies?view=graph-rest-1.0),
  [post a message](https://learn.microsoft.com/en-us/graph/api/channel-post-messages?view=graph-rest-1.0),
  [reply](https://learn.microsoft.com/en-us/graph/api/chatmessage-post-replies?view=graph-rest-1.0)
- [Search overview](https://learn.microsoft.com/en-us/graph/api/resources/search-api-overview?view=graph-rest-1.0),
  [search query](https://learn.microsoft.com/en-us/graph/api/search-query?view=graph-rest-1.0),
  [searching Teams messages](https://learn.microsoft.com/en-us/graph/search-concept-chat-messages)
- [Permissions of an app installed in a team](https://learn.microsoft.com/en-us/microsoftteams/platform/graph-api/rsc/resource-specific-consent)
- [Deep links](https://learn.microsoft.com/en-us/microsoftteams/platform/concepts/build-and-test/deep-link-teams)
- [Authorization code flow](https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-auth-code-flow),
  [refresh tokens](https://learn.microsoft.com/en-us/entra/identity-platform/refresh-tokens)
