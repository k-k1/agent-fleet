# 0155. A session watches a Microsoft Teams channel for mentions, and replies

English | [日本語](0155-teams-mention-sessions.ja.md)

- Status: **accepted** (2026-12-23). Built, except `from` of decision 1. Tried on a real tenant on 2026-12-24
  ([what was seen](#seen-on-a-real-tenant)), with a card for each reply
- Follow-ups: #6900, #6955 (looking people up, which `from` needs)
- Related: [0133](0133-external-watch-engine.md) (the `watch` tool and its engine) /
  [0154](0154-microsoft-teams.md) (the Teams connection, the card, posts without one)

## Context

The owner asked on 2026-12-23: watch a chosen channel for mentions of the member, and answer them. The member tells a
session in their own words, the session confirms the channel with them and sets the watch itself. The rules should
stay light.

Facts from Microsoft's documentation (read 2026-12-23):

1. An app may poll for changes once per day. Beyond that it has to subscribe, or it breaks the API's terms.
2. A subscription to one channel's messages takes a filter for mentions of one user, covers replies, and works with
   the delegated `ChannelMessage.Read.All` that every connection already has.
3. It lasts at most three days. Longer than an hour needs a lifecycle URL as well.
4. Delivery pauses until the app reauthorizes with a valid token: after about an hour, and at other times Microsoft
   chooses, announced at the lifecycle URL. One page says that undelivered notifications are retried for up to 4 hours,
   another that changes during a pause are lost. So any gap can lose some.
5. The endpoint must be public HTTPS and answer within 3 seconds.
6. **One app can have one subscription per channel.** All members of a tenant sign in to the same app, so two of them
   cannot each subscribe to the same channel.

## Decision

### 1. A `teams` source of the `watch` tool

- The member says "watch the support channel and answer when somebody mentions me". The session finds the channel with
  `list_teams` and `list_channels`, names the team and the channel back to the member, and calls `watch` once they
  agree. The answer of `watch` holds the names as Graph gives them.
- The reference is a channel, by link or ids, and the event is `teams.mention`. `until: deadline` keeps the watch
  going, up to the engine's 30 days. An optional `from` names the people whose mentions count (not built: finding people by
  name needs a permission that the app does not have yet, #6955).
- The notice arrives in the session that set the watch. A stopped session is started for it, as for every watch. It
  carries the link of the message and its author, not the text; the session reads the thread with `get_thread`.
- Listing, ending and showing the watch in the Console are what the engine already does.
- Messages of the member, and mentions of a whole team, channel or tag, do not count.
- **Mentions in quick succession come as one notice.** The engine waits until none came for a minute, at most five minutes
  from the first, and until the session is idle. The notice lists every mention since the last one, grouped by thread.
  Each message is listed once. The notice's id and its messages are written down before it is delivered and stay the same
  when it is delivered again.

### 2. One subscription per channel, made by a workspace

- The Agent of a watching member creates, renews and deletes the subscription with that member's token. The Control
  Plane stores no token; it passes renewals through, as 0154 decision 4 says.
- **Any number of members can watch one channel, through that one subscription** (fact 6). It has no mention filter: it
  reports every new or changed message, by id. The Control Plane keeps which channel it belongs to and who watches.
- The member who made it renews it, after extending a lease at the Control Plane that always outlives it. It is made for an hour at a time, so when that member's workspace stops or loses
  access, it lapses, and the Control Plane asks another running workspace that watches the channel to make a new one.
  No member has to touch a subscription somebody else made. The change of hands is a gap in the sense of decision 3.
- The Control Plane receives the notification at a public address, checks its secret, raises a stored counter of the
  channel, answers, and hands the path of each message and the counter to the running workspaces that watch the channel.
  An Agent that finds it missed a number, from the next hand-over or when it renews its registration, has a gap. So a
  crash after the answer is noticed, a new subscription counts as one too (what came before it went unreported), and the threads are read as decision 3 says, within its limits. No text is stored, and the subscription asks for none.
- The path is kept whole, with the parent of a reply: a reply cannot always be read by its own id. If Microsoft leaves the
  parent out, the Agent looks for the thread as it does for a link today, and treats a failure as a gap.
- Each Agent reads the message with its own member's token and keeps it only if it mentions that member. Mentions wait
  in a list on disk, by message id, until a notice has carried them. The engine's pokes and events of today keep only
  the latest per subject, so this list is new.
- The source is never polled at an interval (fact 1). A deployment without a public address does not offer it.

### 3. While the workspace is stopped

**A notification does not start a stopped workspace.** It says only that somebody wrote something, so a lively channel
would keep every watching workspace running. Mentions that came meanwhile are answered after the next start.

After a gap of any kind, a stop, a refused renewal, a failed hand-over, or a subscription that lapsed or was removed, the
Agent goes once through the threads that were active since the last message it saw, replies included. Microsoft asks for
that after a gap; it is not polling. If it cannot read them all, the notice says so.

### 4. Replies

- **With the card of 0154,** as every post today. Nothing new is needed.
- **Without it, once the member allowed it for this watch.** The session asks for it when it sets the watch, and the
  member sees one card: the account, the team, the channel, whose mentions count and until when. One press, for the
  whole watch. The tool is `allow_replies`; it takes a watch that already runs, too. Then the session may send one reply per notice to each thread in it, which answers all the mentions there
  together. Everything else still gets a card.
- The permission ends with the watch, when the member disconnects or connects another account, when the tenant's app is
  removed or replaced, or when the tenant turns off posts without a confirmation, the setting that schedules already use.
- The Control Plane claims each reply before it is sent, keyed by the watch, the notice and the thread, and notes the
  messages it answers. A message that was answered once is not claimed again, so a restart or a repeated notification
  sends no second reply. A claim is good only for a thread of that notice, and only in the turn the notice started: what
  the member asks for later in the same session gets a card. The audit records each such reply as 0154 decision 8 does.

- **Only a Claude Code session in the Terminal (CLI) can ask,** as for the posts of a schedule: the Agent has to know which
  session calls and in which turn, and only there it does. Other sessions reply with a card.
- **Any doubt ends in a card, not in a refusal.** When the turn is not the notice's, the thread was not in it, a message there was
  answered before, or the Control Plane does not answer, the member is asked as for every post. Once a claim was given, a failure is reported and
  not tried again; an unknown outcome also notifies the member.
- The permission lasts until the time the card showed. Extending the watch does not extend it.

The one press is needed because a session reads text by other people: without it, a message in a channel could talk
the session into letting itself post.

## Limits this accepts

- Anyone whose mentions count can ask the session for something, and with replies allowed the answer goes out unread.
  The session has the access it always has. The card says so in one line, and `from` narrows it.
- In a busy channel each message costs one read per watching member. Reads of one channel are put together and spaced.
- Two Agent Fleet tenants that use the same Entra app cannot both watch a channel, because Microsoft counts per app.
  They are not joined: a client id is public, and naming it would let one tenant into the other's subscription.
- Mentions during a long stop are answered late. One that an edit added to an older message in a gap can be missed.
- One session answers all mentions of its watch, so its context grows. A session per mention could be built on the
  queues of 0137 if that hurts.
- When the member's sign-in ends, nothing can be read until they sign in again. The Agent looks once a minute while a
  channel is watched, tells the member once, and reads what was reported after the next sign-in.
- After about 1200 mentions in one watch, one whose first notification comes later than all of them counts as known.
- A mention that was told, removed by an edit and added again is not told a second time.

## Rejected

- **A subscription filtered to the member's mentions.** Fewer notifications, but fact 6 leaves room for one member per
  channel, or for a shared filter that has to be rebuilt by whoever made it. It is the fallback, one member per channel,
  if the shared subscription fails on a real tenant.
- **A form in the Console, a queue and a read-only session per mention.** The first draft. More to build and to set
  up than the use needs, while the card already guards what leaves.
- **Polling the channel or the search.** Once per day by Microsoft's terms.
- **The member's token in the Control Plane.** It could renew at any time, but would undo 0061 and 0154 decision 4.
- **An app-only permission per team** (`ChannelMessage.Read.Group`). It needs a Teams app installed in each team.
- **Starting a stopped workspace for a mention.** The notification would have to say who is mentioned, or another
  member's running workspace would have to tell. Add it if late answers hurt.

## Seen on a real tenant

2026-12-24, one member watching one channel:

- A subscription without a filter, made with a delegated token, reports new posts and replies. The path of a reply names
  its parent.
- A mention arrives as a notice about a minute after it was written. Two in quick succession came as one notice.
- The watch outlives its first subscription, which lasts an hour: it had reported a mention by 11:19, and one written at
  12:21 arrived the same way.

Not seen yet: that a post without a mention gives no notice; a watch of more than two hours; two members watching one
channel at the same time, and one taking over after the subscription lapsed; what happens when Microsoft asks to
reauthorize, and whether that delivers what was held back; mentions while the workspace was stopped.
