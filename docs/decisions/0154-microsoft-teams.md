# 0154. Microsoft Teams: a built-in MCP server that acts as the member, posts what the member approved, and keeps its token like any other MCP sign-in

English | [日本語](0154-microsoft-teams.ja.md)

- Status: **accepted** (proposed 2026-12-21, accepted 2026-12-22). Built, with decisions 9 and 10 added on
  2026-12-23; the check on a real tenant is still open in #6766
- Follow-ups: #6766
- Related: [0061](0061-work-item-inbox.md) (the Control Plane holds no member token) /
  [0052](0052-tenant-git-oauth.md) (the tenant's own OAuth app) /
  [0031](0031-mcp-registry.md) (built-in servers in the registry) /
  [0113](0113-member-origin-mark.md) (proof that a request came from the member) /
  [0119](0119-mcp-client-oauth.md) (OAuth for registered MCP servers, which decision 4 follows) /
  [0122](0122-egress-gateway.md) (the egress allowlist) /
  [0146](0146-google-workspace-mcp.md) (the confirmation card) /
  [0021](0021-scheduled-execution.md) (schedules, and the hold on what a session writes) /
  [0155](0155-teams-mention-sessions.md) (watching a channel for mentions and answering them)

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
  channels. Microsoft's pages disagree on its permission. Graph's own refusal names them (seen on a real
  tenant 2026-12-23): `Chat.Read` or `Chat.ReadWrite`, and `ChannelMessage.Read.All`.
- Entra does not revoke a refresh token when it is used, and gives one only for `offline_access`. A
  web app needs its own credential, a client secret or a certificate, to redeem a code and to refresh.

What Agent Fleet already has:

- **A built-in MCP server it serves itself.** `mcp-run zabbix` answers on stdio inside the
  `workspace-agent` binary, and is given only to members who connected Zabbix.
- **A member sign-in that keeps the token in the workspace.** For a registered MCP server whose client the
  tenant registered with a secret, the Control Plane holds the secret and the callback, and the Agent holds
  and renews the member's tokens (0119).
- **A confirmation only a person can give.** ADR 0146's card is answered through a route that accepts
  only a request the Control Plane signed for the member. Its held-call list is in the Agent process.

Work IQ, Microsoft's remote MCP server, names `https://login.microsoftonline.com/organizations/v2.0`
as its authorization server, whose metadata states the issuer
`https://login.microsoftonline.com/{tenantid}/v2.0`. The discovery of ADR 0119 refuses the mismatch
(measured 2026-12-21, unauthenticated).

## Decision

### 1. A built-in server, `mcp-run teams`

Teams is a built-in like Zabbix: a stdio MCP server inside `workspace-agent`, listed in the registry
and given to sessions and the assistant of a member who connected it. Unlike Zabbix it reads no credential: it
asks the Agent process, which holds the grant and calls Graph. The model does the summarising.

### 2. Channel threads, and chats only where the tenant chose them

The first version reads and writes channel messages on Microsoft's global cloud. Chats are decision 10, a setting
of its own. Without it no tool returns the content of a direct message or group chat, and no `Chat.*` or
`ChatMessage.*` permission is requested, except `Chat.Read` where the tenant chose the search below.

| Tool | Graph `v1.0` call |
|---|---|
| `list_teams` | `GET /me/joinedTeams` |
| `list_channels` | `GET /teams/{id}/channels` |
| `list_messages` | `GET /teams/{id}/channels/{id}/messages`, latest activity in the thread first |
| `get_thread` | `GET …/messages/{id}` and `…/messages/{id}/replies` |
| `search_mentions` | `POST /search/query` for `mentions:<the member's id>`, then `GET …/messages/{id}` for each hit in a channel; for a reply, the channel's latest threads with their replies |
| `post_message`, `reply_to_thread` | `POST …/messages`, `POST …/messages/{id}/replies` (decision 5) |

- **Links.** `get_thread` takes a Teams message link or ids. A link is parsed as data and never fetched:
  HTTPS, a Teams host, the channel form only (`read_chat` takes the chat form). A chat link or one whose parts disagree is refused with the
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
- **Search finds mentions only, and only in channels.** Microsoft's message search also covers the
  person's chats, so the Agent passes on a hit only when it names a channel, reads the message from that
  channel, and takes no text from the hit itself. Hits in chats are counted, not shown. A hit
  names a reply by its id alone, and Graph has a reply only under its thread, so the Agent looks for it in the
  channel's threads active since then, up to a limit; one not found is listed with its place, time and link.
  `IsMentioned:true` is documented for the same search and found nothing, where `mentions:` with the member's id
  found the message (seen on a real tenant, 2026-12-23). A mention of a whole team, channel or tag may be missing.
- **The search is a setting of the tenant, off by default**, because it needs `Chat.Read`. That permission is
  delegated: it covers the chats the member takes part in and no others. Off means that it is not requested, the
  tool is not listed and the Agent refuses the search, also for a grant that still carries the permission. On,
  the Agent's tools keep to channels, but the token itself can read the member's chats, and a program in the
  workspace that takes it could too; the administrator's guide says so. Reading every channel in turn instead
  needs no such permission and was rejected: members see a hundred channels and more, and each would cost
  requests on every search.

### 3. The tenant registers a dedicated Entra app, and chooses whether it can post

The app is single-tenant, of the Web type, and used for nothing else. It is stored like the tenant's
Jira app, with the Entra directory id added. Its credential is a client secret in the first version.

Entra ends a client secret after 24 months at most and does not tell the app. The administrator enters the day with
the secret, because reading it would need a permission on applications (`Application.Read.All`). Tenant administrators
are told 30 and 7 days before it and when it has passed, each once per secret, and whatever the day says when Entra
refuses the secret as expired (`AADSTS7000222`).

Posting is a setting of the tenant, off by default. Off means `ChannelMessage.Send` is not requested, the
post tools are not listed, and the Agent refuses to post. Entra may return a token that still carries a
permission granted earlier, so an administrator who turns posting off for good also withdraws it in Entra. Consent that
members gave themselves is separate there and has to be withdrawn too.

Each further reach is a setting of its own, all off by default, so that a tenant consents only to what it uses:

| Setting | Permission it adds | Decision |
|---|---|---|
| Post | `ChannelMessage.Send` | 5 |
| Posts without a confirmation (needs Post) | none | 8 |
| Files with a post (needs Post) | `Files.ReadWrite.All` | 9 |
| Search for mentions | `Chat.Read` | 2 |
| Chats | `Chat.Read`, `ChatMessage.Send` | 10 |

### 4. The member's grant is kept the way a registered MCP server's is

Teams takes ADR 0119's split for a tenant's confidential client: the Control Plane has the app's secret and the
callback, the workspace has the tokens. The bridge is one of its own. The existing one asks for an MCP server's
URL as the resource and drops the ID token, and Entra needs scopes and a check of who signed in.

- The sign-in starts in the Console, at the directory's own endpoint, with PKCE, a nonce and a single-use state
  bound to the member, the workspace and the app. The Control Plane owns the callback and requires the browser to
  be the member who started it, as the deployment's sign-in tells it.
- The Agent sends the code exchange, and later each renewal, through the Control Plane, which adds the client
  secret. The bridge takes the tenant from the caller's membership, and the directory, client, endpoints and
  Graph scopes from the tenant's app, never from the request. The tokens cross it and are neither stored nor
  logged there.
- The Control Plane checks the ID token (signature, issuer, audience, nonce, directory) and passes on only the
  account's ids and name.
- The Agent keeps the new grant aside until it gets a request the Control Plane signed for the member (0113), because
  its callback route accepts the token every session holds. The Control Plane sends that request itself once it has
  checked the browser, so the sign-in needs no further click: the member chose the account at Microsoft, and the
  card shows it. Only a sign-in that would replace another account waits for the member's click, because posts then go
  out under another name and the permissions given for the old account end. The first version asked every time;
  members took the consent at Microsoft for the end, and went on with the old grant (seen 2026-12-23).
- The grant is stored in the workspace's store, as for every connection: encrypted when the deployment has a key,
  in plain text when it has none. The app's secret in the Control Plane is the same. One renewal runs at a time, and the new refresh token is stored before its access token is used. A
  refusal that needs the person shows as "sign in again", with the time and Entra's error number in words. Seen
  2026-12-24: a directory that began to require multi-factor authentication ended a grant made without it (50076).
- The Agent calls Graph. No tool, prompt, CLI configuration or log carries the token.

Settings and every card show the account, which is never matched to the member by email address. Connecting
another account replaces the grant and closes the cards that wait on the old one. When posting is turned on
later, a member whose grant cannot send is asked to reconnect.

Disconnecting deletes the grant. Entra documents no way for an app to revoke one sign-in, so the guide says how
to withdraw the consent there. When the app is removed or its client or directory id changes, or the member is
removed, the Control Plane refuses to renew. An access token already issued can go on working until it expires,
commonly after 60 to 90 minutes, or until Graph refuses it.

### 5. The Agent posts, after the member approves in the Console

`mcp-run teams` hands a post to the Agent process, which:

1. reads the names of the team and the channel, and the root message for a reply, from Graph itself;
2. files the call in ADR 0146's held-call list, and the Console shows the destination, the account and the exact
   text;
3. on approval, sends that same text once.

- **Only the member can approve.** The answer route accepts only a request the Control Plane signed for the
  member (0113). An agent's bearer cannot answer. How sure "the member" is depends on the
  deployment's sign-in, as everywhere in the Console: `AUTH=proxy` trusts its gateway, and `AUTH=dev` takes every
  visitor for the one user.
- **Every post needs a card,** in every permission mode and for every agent kind, because the Agent asks and not
  the CLI. The exception is a permission given beforehand (decision 8).
- **One ending for a card.** Approve, decline, closing the card, the time limit, a CLI that gave up or an Agent
  restart: the first one wins, and only an approval sends. The card holds the text, the destination and the
  account. Before sending, the Agent checks that the same grant is still there and that posting is still on.
- **One send.** An approval starts one request, without retries or redirects. Just before it, the Agent stores a
  record without the text: the destination, the account and the time. The outcome completes it.
- **Unknown is never retried.** Graph documents no idempotency for these calls. When a request may
  have left and its outcome is not known, the post is "possibly posted", and never "declined". After a crash the
  Agent finds the open record when it starts again. The agent is told, and so is the member by a
  notification, also when the CLI is gone, with a link to look.
- **Time.** The limit must fit each CLI's own limit for a stdio tool call. A card waits
  10 minutes. Measured 2026-12-22 with a call of 660 s that reports progress every 15 s: claude 2.1.353,
  opencode 2.6.6 and kiro-cli wait for it, and codex 0.179.0 does with `tool_timeout_sec` above its default of
  300 s. When codex's limit passes, it cancels the call by its id, which closes the card. agy, copilot, muse and
  the other kinds are not measured. A CLI that stops waiting without cancelling leaves the card open, and the
  member can still approve it until its time ends.
- **What is shown is what is sent.** The caller writes Markdown. The Agent makes HTML of it, with a fixed small set
  of tags: headings, emphasis, lists, links, quotes, code and tables. That HTML is what the card draws and what is
  sent; Teams joins the lines of a message sent as `text` (seen 2026-12-23). HTML in the text is escaped, so there
  are no mentions or pictures. Files go beside the text (decision 9). The card marks hidden and direction-changing characters, shows where a
  link leads, and shows the source of any tag it does not know. A link whose words are another web address is sent
  with its real address beside it, because a scheduled post has no card.

### 6. The audit names the act, not the text

The Control Plane writes ADR 0146's row for each answer, with the team, channel and root ids added. It records
what the member chose, after the Agent took the answer; it does not prove that the message arrived, and a crash
between the two can lose it. For a post without a card the row of decision 8 is written before the send. Neither carries message text, and notifications and logs do not
either. Reads are not audited one by one, like the other built-ins.

### 7. The workspace needs `graph.microsoft.com`, and it is not opened by default

That host also accepts file uploads, and the default allowlist leaves general upload endpoints to the
administrator. A gateway that only logs lets it through; one that enforces needs the administrator to add it, and
the connection then names the host. The token exchange and the ID token check run in the Control Plane, so the workspace does not need `login.microsoftonline.com`.

### 8. A member can permit a schedule's posts beforehand

A scheduled run has nobody at the Console, so its post would wait for a card and expire. Two uses the owner
named: a run that analyses a production audit log and posts its assessment when something looks wrong, and a
run that reviews the project's commits and posts the review. For these a member can give a permission: posts
that fit it are sent without a card.

**What it fixes.** Permissions are a tenant setting of their own, off by default. The member creates one in the
Console for an approved schedule, bound to the version shown, and sees the most it can post, from the schedule's
frequency and the count per run. It belongs to the account connected then. A session has no operation that creates, widens or extends one.

| Part | Choice |
|---|---|
| Schedule | One that runs at a time and starts a new session each time (`session_mode=new`, no gate). At most one permission each |
| Destination | One channel, for new posts and for replies under this permission's own posts; one thread, for replies; or the member's own chat (decision 10) |
| How much | Posts per run. One unless the member raises it, up to a fixed ceiling |
| How long a run may post | One hour unless the member raises it, at most six |
| Until when | An end date, at most 90 days ahead |

Reused sessions, the assistant and gated schedules come later if needed. An agent kind qualifies if the Agent can
tell which session called and when its turn ended.

**The Control Plane decides, the Agent sends.** The permission is stored with the schedule in the Control Plane,
which is where the schedule is fired. Before each post without a card, the Agent claims it there, naming the run,
an id it gave this post, and the destination, and never the text.

- In one transaction the Control Plane checks the membership, the permission, both tenant settings, the schedule
  and the run, counts the post, and writes the claim and the audit row. An edit, a pause and a stop take the same
  lock. A permission has one claim open at a time.
- The Agent sends only after a confirmed claim, once, and reports the outcome. The claim allows the call that made
  it to start the send for a short time, which ends before the claim is settled. An Agent that restarts cannot use
  it. Asking again with the same id
  returns the recorded state: it neither counts nor allows a second send.
- A claim without a report, because the Agent or the Control Plane stopped, is settled as unknown after a time
  limit. That frees the place. A late report does not change a permission given since.
- A reply under the permission's own posts needs a root the Agent reported as posted under it, in that channel.
  The ids are kept as long as the permission. Giving a suspended one again keeps them; a new one starts with
  none.

**It follows what the member saw.** An edit to what the schedule runs, when, where or its gate suspends the
permission, whoever makes the edit, until the member gives it again. Pausing, resuming or hiding the schedule
does not, but a pause closes the open run for posting. Approving a schedule that a session wrote (0021) does not approve posting.

**Only the timed run opens it, once.**

- The Control Plane records what each fire came from, which it does not do today: the approved time, the
  Console's "run now", or a session's. Only the first opens the permission. The Console's "run now" gets cards.
- A session cannot move the approved time: while the schedule has a permission, "run now" and "resume" from the
  workspace are refused.
- The opened run is a row whose key is the schedule and the time it was due, so a retry or a second Control Plane
  gets no new posts and no more time. Opening checks that the same timed booking is still live.
- It covers the scheduled task and not the session: the turn that delivers the schedule's prompt, which must be
  the session's first. It closes when that turn ends and before other input. Someone who opens the session later
  and asks for a post gets a card. Work left in the background after the turn does not post.

**What stops it.**

| Event | Effect |
|---|---|
| The member stops it, the schedule is deleted, the member is removed, disconnects or connects another account, the tenant's app is removed or replaced, or either tenant setting is turned off | The permission is deleted. Turning a setting on again does not bring it back |
| Graph refuses for want of access, the destination is gone, or the Control Plane's database is restored | Suspended until the member gives it again |
| A send that ends as unknown | Counted and notified. A second one in a row suspends it, so that one network fault does not silence a monitor |

"In a row" counts claims settled as unknown, once each. A confirmed post or a refusal starts the count again; a run
that sends nothing leaves it.

**A silent run is visible.** The schedule's history is derived from the run and its claims, and shows what came of
the posting: posted, possibly posted, not
posted with the reason, or "nothing to post", which the agent states with a tool. A failed post stays visible
beside a successful one. A run that ends without a post and without that statement is a failure. Every post,
failure and unknown outcome files a notification. A request that does not fit gets the reason and no card.

### 9. A post can carry files, put into the channel's own folder

Asked for by the owner on 2026-12-23, for reports a session writes (#6888). Teams attaches a file by reference, so
the file has to be in SharePoint first.

- **A setting of the tenant, off by default,** which works only with posting. It asks for `Files.ReadWrite.All`:
  every file the member can open, with change and delete. With `Files.ReadWrite` alone Graph refused the channel's
  folder and an upload into it (403, tried on a real tenant 2026-12-23).
- **The tools only add.** The Agent finds the channel's folder, uploads and reads back what the attachment needs.
  No tool reads, lists, replaces or deletes a file. A name that is taken gets a number.
- **Which files.** What the Console's file view opens, by its own check, so not the Agent's state or the CLIs'
  credentials, and no symlinks. Hidden files and folders are refused too, except `~/.af-work`, where sessions keep
  drafts. At most 5 files and 20 MB per post.
- **The card first.** It lists name and size and opens each file. The Agent keeps a digest from before the card, and
  reads the files again after the approval: when one differs, nothing is uploaded and nothing is posted. A session
  that changes a file while the member looks at it and changes it back is not noticed.
- **The approval says how many files the card listed,** and the Agent refuses one with another number. A Console tab
  left open since before this change would otherwise approve files it never showed.
- **One try each.** An upload is not repeated, because a second one could leave a second file, and the agent is told
  not to repeat the call. When the files are
  there and the post is not, the answer names them; Agent Fleet does not delete them.
- **Never without a card.** A scheduled run that posts by itself (decision 8) is refused files: nobody would have
  looked at them.
- The audit row of the answer has the number of files, not their names.

### 10. A member's chats can be read and written to, with a card for everybody but the member

The owner asked for it on 2026-12-23 (#6889).

| Tool | Graph `v1.0` call |
|---|---|
| `list_chats` | `GET /me/chats` with members and the time of the last message |
| `read_chat` | `GET /chats/{id}/messages`, latest first |
| `send_to_self` | `POST /chats/48:notes/messages` |
| `send_to_chat` | `POST /chats/{id}/messages`, or `/messages/replyWithQuote` to quote one message |

- **A setting of the tenant, off by default.** It asks for `Chat.Read` and `ChatMessage.Send`. It is separate from the
  search for mentions, which needs `Chat.Read` too: a grant given for the search does not open the chats, because the Agent
  asks the Control Plane for the setting on each call.
- **Reading needs no card,** as in channels. The list names the people and the time, never what was written, so the agent
  can find the chat the member means without reading the others. The tool descriptions ask it to read only
  that one. This is guidance to a model, not a barrier.
- **A message to oneself needs no card,** because nobody else sees it. The tool takes a text and no destination, so it cannot
  be turned to another chat. It works in a scheduled run too, without the permission of decision 8.
- **A message to anybody else waits for the card of decision 5.** The Agent reads who is in the chat, the group's name and the
  quoted message from Graph, and the card shows them with the text and the account. It says when somebody may be a guest or belong to
  another organization. People are named with
  their addresses, or their ids where Graph gives none, because two can share a name. A chat with too many people to read is refused. After the approval the Agent reads
  the people and the quoted message again and sends nothing when they changed. Graph takes no condition with a message, so a change in the moment
  between that and the send is not noticed.
  Record, single send and the unknown ending are those of a post; the audit row has `team=chat` and the chat's id.
- **Only chats that exist.** Starting one needs `Chat.Create`. Chats have no threads, so a reply is a quote. Files are left
  out: they would go to the member's OneDrive and need sharing with each person.
- **A scheduled run with a permission cannot send to others,** card or not, because nobody is there to answer.
- **A schedule can still name the own chat as its destination,** so that a run which sent nothing is noticed. The
  machinery of decision 8 then claims, counts and reports `send_to_self` for that run. The setting for chats allows it, not the ones for
  posts. No other chat can be named. When such a permission is suspended or ends, nothing is tracked or counted
  any more, but a run can still send to the member; the form says that a prompt alone is enough.
- **`48:notes` is not in Microsoft's reference.** Reading and sending with it worked on a real tenant (2026-12-23).
  When Microsoft answers 404 the tool says that the chat was not found. It never looks for another one to send to.
- **One try.** A lost answer is reported as unknown, and the agent is told not to send again. There is no audit row, as for
  reads: the message reaches nobody who could not read the session already.

## Limits this accepts

- **The card and the permission guard the tool, not the token.** Sessions run as the Agent's user and can read
  the key of the credential store. A process that sets out to can take the token and call Graph itself, without a
  card, a count or an audit row, for anything the token allows. A copied refresh token can still be
  redeemed through the bridge after a disconnect, as long as the member and the app are there and Entra accepts it. The other grants kept in the
  workspace (0119) and the confirmations of 0146 share this weakness. The normal path does not expose the token, so this takes a deliberate act,
  which includes an agent following planted instructions. A tenant that cannot accept it leaves posting off and
  makes sure in Entra that the app has no consent to send, also from earlier; reading then remains.
- **With files allowed, the token reaches every file the member can open.** The limit above then covers reading,
  changing and deleting them, and not only messages. The setting and the guide say so.
- **With chats allowed, the token can read all the member's chats and send to them** as the member. The card guards
  the tool, as above. What the others in a chat wrote reaches the model's provider
  without their being asked. The setting and the guide say so.
- **A permission lets text out that nobody read first.** What an agent writes can be wrong, and what it read can
  steer it. An attacker writes part of an audit log, and anyone who can commit writes part of a review's input.
  They can try to have a finding left out, or a false one posted. A posted assessment is an addition to the
  alerts a system already has, not a replacement. "Nothing to post" is the agent's statement, not proof.
- **What is read or quoted spreads.** A thread reaches the model's provider and the session's transcript (#5177),
  and a report reaches everyone in the channel, secrets and personal data included. The setup screens say so.
- **What a thread says is untrusted input.** A message can carry instructions aimed at the agent. The approval
  covers posts to Teams, not what the agent does elsewhere with what it read.
- **A restored workspace can bring back a grant** the member had disconnected. The guide tells the operator. A
  restored Control Plane database would do the same to a permission, so the restore steps suspend all of them
  and close every open run and claim before the schedules run.

## Rejected

- **Tokens, Graph calls and posting in the Control Plane.** Earlier drafts of this ADR designed it
  (`452692d86`). Nothing in a workspace could then post without an approval or a permission. It would have been
  the one connection whose member tokens rest in the Control Plane, against 0052, 0061 and 0119, with its own
  store, revocation, restore step and approval route. On 2026-12-22 the owner chose one way of keeping tokens for
  every connection. If the first limit above has to be closed, it should be closed for all of them.
- **Work IQ.** It is refused by our discovery as above, needs metered Copilot billing and
  administrator setup, and reaches far more than Teams.
- **A hosted Teams MCP from a third party.** The organisation's messages would pass through another
  company.
- **Files in the member's OneDrive, attached by a sharing link.** `Files.ReadWrite` would be enough, which covers the
  member's own files only. The file would not be among the channel's files, who can open it would depend on the
  link, and it would go when the member's account goes. Files in chats are left out for the same reasons (decision 10).
- **`Chat.ReadWrite` or `Chat.ReadWrite.All` for the chats.** The first can also change chats. Microsoft
  describes the second as reaching all chats without a signed-in user, needing admin consent, and not allowing to send.
  `Chat.Read` with `ChatMessage.Send` is enough.
- **Diagrams (Mermaid) drawn in a post.** Teams does not draw them, and a post holds no pictures. The owner left it out on
  2026-12-23; a diagram can go along as a file.
- **A separately operated MCP server.** It adds a service to run and a second place that holds tokens.
- **An Entra app owned by Agent Fleet.** One consent and one publisher identity for every customer's
  messages, as rejected for Google in ADR 0146.
- **Application permissions or a bot.** A bot would post as itself and needs a public endpoint. Mentions
  of the member are answered as the member, by a watch (0155).
- **A permission for any session, for a day.** It has no run to bound it, and the uses above do not need it.
- **A standing "always allow".** Without a destination, a count and an end, one careless press would give every
  later session the member's voice.
- **Letting an approved schedule post without a permission of its own.** The member would approve a prompt and
  a time, and not see that it can write to Teams.
- **Checking the text by a model before an automatic post.** It can be steered by the same text. It would look
  like a review and not be one.
- **Letting the CLI ask for the confirmation.** Support differs by kind, and in a bypass mode nobody is
  asked.

## Consequences

- **Control Plane:** a fourth provider in the tenant's OAuth apps, with the directory id; the sign-in, callback
  and token bridge; later the permissions, the opened runs, the claims, the origin of a fire, a digest of
  what the schedule runs, and the restore step, also in the bundled restore.
  Migrations are for both databases.
- **Agent:** the grant, the Graph client, the stdio server, and a second way into the held-call list, which is
  written for the relay's HTTP calls today.
- **Console:** the tenant's app form, the member's connection, and a card that shows a destination and a message
  rather than a table of arguments; later the permissions.
- **Order:** sign-in, reading, posting with a card, then permissions, each a change of its own.
- **Verification:** development runs against a fake Entra and Graph server. Before posting ships: a changed account
  and a closed card against an approval, a caller that is gone, and a timeout after Graph took the post. Before
  permissions ship: a lost answer to a claim, an Agent that stops after the send, a repeated fire of one due time,
  a pause and resume, and a restore. The live check needs a Microsoft 365 tenant with
  Teams and an administrator, and a one-month business trial should be enough, once its terms and Teams licence
  are checked. It checks that the reply count matches Teams, that a reply lands under its root, and both scheduled
  uses, with a finding and without one.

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

Read on 2026-12-23, for decisions 9 and 10:

- [List chats](https://learn.microsoft.com/en-us/graph/api/chat-list), [messages of a chat](https://learn.microsoft.com/en-us/graph/api/chat-list-messages),
  [send to a chat](https://learn.microsoft.com/en-us/graph/api/chat-post-messages), [reply with a quote](https://learn.microsoft.com/en-us/graph/api/chatmessage-replywithquote)
- [The channel's files folder](https://learn.microsoft.com/en-us/graph/api/channel-get-filesfolder), [upload a file](https://learn.microsoft.com/en-us/graph/api/driveitem-put-content)
