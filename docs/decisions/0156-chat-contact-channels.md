# 0156. Chat as the way Agent Fleet reaches a member: a member's own bot or the tenant's, one engine, and a Teams bot

English | [日本語](0156-chat-contact-channels.ja.md)

- Status: **proposed** (2026-12-24). Nothing is built. It is accepted once the trial on a real tenant
  ([below](#to-try-before-this-is-accepted)) has been run and its result is written here
- Follow-ups: #6999 (the trial)
- On acceptance it replaces two parts of [0020](0020-chat-bridge.md): Teams as a send-only slot (decision 1), and no centrally
  shared app (decision 3). The rest of 0020 stays
- Related: [0157](0157-slack-discord-tools.md) (sessions that read and post in Slack and Discord) /
  [0154](0154-microsoft-teams.md) and [0155](0155-teams-mention-sessions.md) (Teams as the member) /
  [0061](0061-work-item-inbox.md) (the Control Plane holds no member token) /
  [0052](0052-tenant-git-oauth.md) (the tenant's own OAuth app) /
  [0113](0113-member-origin-mark.md) (proof that a request came from the member) /
  [0021](0021-scheduled-execution.md) (where a schedule's result goes)

## Context

The owner asked on 2026-12-24 to close the gap between Teams and the chat bridge of Slack and Discord, to bring notifications to
Teams, and to put the chat integrations in order.

**Two different things are called "chat".**

- **The contact channel**: Agent Fleet tells the member something, and the member answers. Slack and Discord have it: notifications,
  a thread per session, replies, buttons, the operator conversation. Teams has none of it.
- **The tools**: a session reads, posts and watches as the member asked. Teams has them (0154, 0155). Slack and Discord have
  none; that is 0157.

This record is about the first.

**What exists:**

1. Each member registers their own Slack app or Discord bot. Its token is in their workspace, and the Agent sends and receives. So
   nothing arrives while the workspace is stopped, and in a company every member repeats the setup.
2. The bridge carries seven kinds of event: a finished turn, a failed auto-run turn, a question, a plan approval, a permission request, an
   abnormal exit and a session report. A schedule's result goes out where the schedule names the connection. Other notifications do
   not, for example pull requests, rate limits, handoffs, cloud sign-ins, budget stops and MCP confirmation cards.
3. Three lists group the kinds separately: the Console's settings table, Web Push and the bridge. An abnormal exit is in the bridge
   alone.
4. The Slack and the Discord code are near copies of each other in sending, threads, the rule for mentioning, receiving and routing.
   The provider's capability flags are declared and read by nobody. The names of the two services are written out in the Agent, the
   Control Plane and the Console.
5. The text of an answer already passes through the Control Plane, in the payload of its notification.

**What the services allow** (documentation read 2026-12-24):

6. **Teams.** A person cannot send an activity notification to themselves; Microsoft says to use application permissions for
   that ([source](https://learn.microsoft.com/en-us/graph/teams-send-activityfeednotifications)). So the member's own sign-in cannot
   notify the member that way.
7. A Teams bot addresses a person by the Entra object id, not by an email address or UPN, and only where its app is installed for them
   ([source](https://learn.microsoft.com/en-us/microsoftteams/platform/bots/how-to/conversations/send-proactive-messages)).
8. Microsoft reaches a bot by an HTTP POST to the bot's endpoint. New bots are single-tenant or use a managed identity; the SDKs that
   support this are for C#, JavaScript and Python
   ([source](https://learn.microsoft.com/en-us/azure/bot-service/bot-service-quickstart-registration)).
9. **Slack.** An app has at most ten Socket Mode connections, and an event may go to any of them
   ([source](https://docs.slack.dev/apis/events-api/using-socket-mode)).

## Decision

### 1. Two kinds of connection: the member's own and the tenant's

| | The member's own | The tenant's |
|---|---|---|
| Who sets it up | Each member | A tenant administrator, once |
| What a member does | Creates a bot and pastes its token | Signs in, once |
| Where the bot's credential is | The member's workspace, as today | The Control Plane, like the secret of the tenant's other apps |
| Who receives | The Agent | The Control Plane, which hands on to the member's workspace |
| While the workspace is stopped | Nothing | What the Control Plane itself raises is sent |
| Slack, Discord | Yes, as today | Yes, new |
| Teams | No: it needs an app in the organization | Yes, new |

- **The tenant's credential never goes to a workspace.** Every member could read it there and act as the bot towards everybody. And by
  fact 9, workspaces that share an app would receive each other's replies.
- This does not touch 0061: a bot's credential is the tenant's, not a member's. Tokens of members stay in their workspaces.
- **The member's own connection stays.** It needs no administrator and no public address, which suits one person on their own machine.

### 2. A member is linked by signing in, never by email address

- The Control Plane keeps a link: the tenant, the service, the id of the person there, the membership and the time. One person of a service is
  linked to at most one member of a tenant. It holds no email address and no token.
- The link is made by a sign-in at the service that asks for identity only. The browser must be the member's who started it, as in
  0154 decision 4. The account must be of the workspace, server or directory that the tenant's bot serves.
- After the sign-in the bot sends a test message, so that the member sees where messages will arrive.
- The link ends when the member unlinks or is removed, or when the tenant's app is removed or replaced.
- The member's own Slack connection goes on filling in the member's id from their address, as a suggestion they confirm.

### 3. Only the owner of a session can operate it

Contract 5 of 0020 holds for both kinds. A reply, a button or a command counts only from the linked person and only for their own
sessions. Anybody else's is ignored, also in a channel that many people read. For the tenant's connection the Control Plane verifies
the service's signature, finds the member by the link, and marks the request as that member's (0113). The Agent then handles it with the code
that handles a reply to the member's own bot.

A reply while the workspace is stopped is answered with that fact. It is not kept and does not start the workspace.

### 4. Where a message goes

| Content | Through the tenant's connection |
|---|---|
| Questions, approvals, text of answers | The member's direct messages only |
| A schedule's result, the state of a pull request | Direct messages, or a channel the member chose |
| Notices for administrators | Direct messages of the administrators, or a channel the administrator chose |

The administrator lists the channels members can choose. The member's own connection keeps its choice of a channel or direct messages, as today.

### 5. One connection per service at a time

- A member uses either their own or the tenant's connection for a service, so that nothing arrives twice. Linking to the tenant's switches
  to it, and the member can switch back. Until they link, a connection they already have goes on.
- **The tenant can switch members' own connections off. They are allowed unless it does,** which is today's behaviour. Off means that the
  Agent neither sends nor receives through them. It is a policy of the product and not a barrier: a program in a
  workspace can still call a service with a token it has. Where that matters, the egress allowlist
  ([0122](0122-egress-gateway.md)) is the control.

### 6. The side that raised an event sends it

- What the Agent raises, it queues and sends as today. For the tenant's connection it asks the Control Plane to deliver, and the Control
  Plane answers whether the service took it. Queue, retries and the record of what already arrived stay in the Agent, so the Control
  Plane keeps no second copy of the text.
- What the Control Plane raises, for example a skipped schedule or a paused auto-run, it sends itself. That works while the
  workspace is stopped. A member's own connection gets these events from the Agent once the workspace runs.
- Known secrets are masked before a text leaves, for both kinds.

### 7. Teams through a bot, over REST

- The tenant registers a single-tenant bot. The Control Plane calls the service's REST interface and takes its requests at a public HTTPS
  address. No SDK is used: there is none for Go in fact 8, and another runtime beside the Control Plane is not worth it.
- **Every request to that address is checked before it is read**: the token's signature, issuer, audience and time, and the directory.
- Members get the bot through a Teams app: a zip file with a manifest and icons, and no code. The Console makes it for the tenant. A Teams
  administrator uploads it and can install it for everybody.
- The bot is optional and separate from the sign-in of 0154. The bot speaks *to* the member; the tools speak *as* the member. 0154's
  rejection of a bot for posting as the member stands.
- A deployment without a public address gets no replies and buttons in Teams. Whether it can notify is part of the trial.

### 8. One engine, thin adapters

| The engine, once | An adapter, per service and kind of connection |
|---|---|
| Queue and resumed delivery | Post, edit, react |
| Which session a message belongs to | Format of text and buttons, length limits |
| When to mention the member | Connecting or being called |
| Splitting, masking secrets | What the service can do |
| Replies, commands, answers, the operator, approvals | |

- **What a service can do is declared once and read everywhere**, in place of names written out: threads, buttons, edits, and a limit on
  messages. The Console draws its cards and rows from it.
- **Receiving comes in two forms**, an outbound connection and a public address. They meet before the checks of decision 3.
- **Without threads** a message is matched to a session by the message it quotes or the button pressed. The engine never guesses: when
  it cannot tell, it asks which session is meant. Discord's direct messages need this.
- **Without buttons** the options are numbered, and a number counts only as a reply to that question. The checks that keep an old button
  from answering a newer question apply to it too.
- **With a limit on messages** only events that wait for the member are sent once it runs low.

### 9. One catalogue of events

Every kind of notification is in one list, with its group and whether it waits for the member or only informs. The Console's table, Web
Push and chat take their rows from it, and a test in each keeps them equal. A kind that a part does not know goes to "other" and is
shown, not dropped.

Existing connections get no new kind by an upgrade unless it waits for the member. The member can switch on the others.

## Does the shape hold for other services?

None of these is planned here. They were held against decisions 1 and 8 (documentation read 2026-12-24):

| | Telegram | LINE WORKS |
|---|---|---|
| Fits as | The member's own | The tenant's |
| Receiving | Outbound, [long polling](https://core.telegram.org/bots/api#getupdates) | Public address, [HTTPS only](https://developers.worksmobile.com/jp/docs/bot) |
| Threads | Topics | None found: needs the quote or button of decision 8 |

Google Chat can receive [through Pub/Sub](https://developers.google.com/workspace/chat/quickstart/pub-sub), so without a public address,
and would be a tenant's. LINE counts each pushed message against
[a monthly number](https://developers.line.biz/en/docs/messaging-api/pricing/), which is what the limit in decision 8 is for.

## Order of work

Each step can be released alone.

1. The trial below.
2. The engine and the adapters for the members' own Slack and Discord, without a change in behaviour.
3. The catalogue, and with it the missing kinds in Slack and Discord.
4. The tenant's connection: the link, receiving in the Control Plane, delivery for the Agent. Teams is the first to use it.
5. The tenant's Slack and Discord.

## To try before this is accepted

On a real Microsoft 365 tenant, with a phone:

1. The bot sends to a member it knows only by object id, with the app installed for them, and the phone notifies.
2. A reply in the chat with the bot and a pressed button reach the Control Plane, and their token passes the checks of decision 7.
3. A card can be edited after its button was pressed.
4. Sending works while nothing answers at the bot's address.
5. Whether the Entra app of 0154 can carry the bot, or a second one is better; and what an Entra administrator has to consent to.
6. For comparison: whether a message to oneself (`send_to_self`) notifies the phone.

If 1 fails, notifications can fall back to activity notifications with an application permission. They need the installed app too,
and carry no replies.

## Limits this accepts

- **The Control Plane becomes a way into sessions.** Whoever takes it over, or the tenant's bot, could send input as members. The
  Control Plane can already do that; the bot's credential is new, and its administrators at the service can replace it.
- **The provider of the chat sees what is sent**, questions and answers included. That holds today for members' own connections; with the
  tenant's it is the administrator's choice.
- **A tenant's bot is one point of failure.** When its credential expires, nobody in the tenant is reached there. The Console and Web Push go on.
- Teams adds work for a Teams administrator, who is often not the Entra administrator.

## Rejected

- **The tenant's app shared by connections from each workspace.** See decision 1.
- **Matching people by email address.** Teams cannot address a bot's message by it (fact 7), Discord has no such lookup, and an address at
  sign-in can differ from the one in the chat. A wrong match would hand somebody else a member's sessions.
- **Notifying in Teams as the member.** Fact 6 excludes the activity notification. A message to oneself carries no buttons that come back to
  Agent Fleet.
- **Activity notifications with an application permission.** They need the same installed app and one more consent, and cannot be answered.
- **A Workflows webhook in Teams**, the plan in 0020. It is set up per person, holds a secret address, and brings no answer
  back.
- **Only the tenant's connections.** One person on their own machine would lose what works today.
- **Moving every connection to the Control Plane.** It would gather the members' tokens there, against 0061.
- **A bot run by Agent Fleet for all customers.** One party would see every customer's messages, as rejected in 0146 and 0154.
