# 0157. Sessions read, post and watch in Slack and Discord, under the rules of the Teams connection

English | [日本語](0157-slack-discord-tools.ja.md)

- Status: **proposed** (2026-12-24). Nothing is built
- Follow-ups: #6998 (mail from outside as another source of `watch`, which needs an ADR of its own)
- Related: [0154](0154-microsoft-teams.md) and [0155](0155-teams-mention-sessions.md) (the same for Teams; their rules apply here) /
  [0156](0156-chat-contact-channels.md) (how Agent Fleet reaches the member; the two kinds of connection) /
  [0133](0133-external-watch-engine.md) (the `watch` tool) / [0119](0119-mcp-client-oauth.md) (where a member's tokens are)

## Context

The owner asked on 2026-12-24 to offer in Slack and Discord what sessions can do in Teams: read a thread, post what the member
approved, and watch a channel for mentions.

A member's own Slack app or Discord bot is already connected to the chat bridge (0020). With replies switched on, it already
receives the messages of the channels it is in; the bridge drops all but the member's own in its threads.

What the services allow (documentation read 2026-12-24):

1. **Slack** has tokens of a bot and of a person. A person's token
   [acts on their behalf](https://docs.slack.dev/authentication/tokens), and can
   [post](https://docs.slack.dev/reference/methods/chat.postMessage) in channels they are in.
2. Reading threads is limited to one request a minute for apps that are distributed outside the Marketplace.
   [Internal apps are exempt](https://docs.slack.dev/reference/methods/conversations.replies).
3. Searching messages needs a person's token. The method is
   [called legacy](https://docs.slack.dev/reference/methods/search.messages), in favour of a newer one.
4. **Discord** tells developers to refrain from [automating a person's account](https://docs.discord.com/developers/topics/oauth2). So only a bot can
   read and post.

## Decision

### 1. Who the tools act as

| | Slack | Discord |
|---|---|---|
| With the member's own bot | The bot | The bot |
| With the tenant's app | **The member**, after signing in | Not offered |

- **A tenant's bot never reads for a member.** It sits in channels some members are not in, private ones included, and would show them
  what the service hides from them. With the tenant's Slack app the member's own token decides, as in Teams. Discord has no such token, so its tools need the member's own bot.
- The member's Slack token is kept as in 0154 decision 4: in the workspace, with the tenant's secret added by the Control Plane where Slack
  asks for it. This sign-in is separate from the link of 0156, which asks for identity only.
- The tenant registers an internal Slack app of its own, for fact 2 and for the reasons 0156 rejects a shared one.
- When a member has both, the connection in use under 0156 decision 5 decides for the tools too.

### 2. The tools

One built-in MCP server per service, given only to members who connected it. It holds no credential; the Agent makes the calls.

| Tool | Slack, the member's bot | Slack, as the member | Discord, the member's bot |
|---|---|---|---|
| List channels, read messages and a thread | Where the bot is | What the member sees | Where the bot is |
| Post, reply, attach files | As the bot | As the member | As the bot |
| Search for mentions of oneself | No | Yes | No |
| Read and send direct messages | No | Yes | No |

- The rules of 0154 apply unchanged: links are parsed and never fetched, a result cut short says so, text is marked as untrusted, and every
  message has its link.
- With the tenant's app, posting, files, search and direct messages are settings of the tenant, each off by default and each adding only the
  permissions it needs.
- Which of Slack's search methods is used is settled when it is built (fact 3).

### 3. Every post waits for the member's card

- The card, the single send, the unknown outcome that is never retried and the audit without text are those of 0154 decisions 5 and 6. The
  files are checked as in its decision 9.
- **The card says who posts.** For a bot it shows the bot's name, because people in the channel will not see the member's.
- Mentions of a whole channel, of everybody or of a role are not sent. `@name` in a text stays text.
- Posts without a card come later, under 0154 decision 8 and 0155 decision 4: given beforehand by the member, for one destination, with a
  count and an end. A schedule can already send its *result* through a connection it names (0021); that stays as it is.

### 4. Watching a channel for mentions

- `watch` gets a source for each service, with the event `slack.mention` and `discord.mention`. The session confirms the
  channel with the member. Notices in quick succession are put together, and carry the link and the author but not the text, as in 0155 decision 1.
- **With the member's own bot** the Agent uses the connection the bridge already holds. No administrator and no public address is needed.
  This is the first part to build.
- **With the tenant's Slack app** the Control Plane receives the events of channels its bot is in, and hands on only the channel and the ids of messages that
  mention a member who watches there. It stores no text. The Agent reads the message with the member's token, so a member who cannot see the
  channel learns nothing.
- After a gap the Agent reads once what came since the last message it saw, within limits, and says when it could not read everything. It
  does not poll. A stopped workspace is not started (0155 decision 3).
- **A mention is never input.** Contract 5 of 0020 stays: only the member's own reply in a session's thread is typed into a session. A
  message by somebody else reaches a session only as a notice, and the session reads it as untrusted text.

## Order of work

After step 2 of 0156, so that nothing is built twice:

1. Reading, with the member's own bots.
2. Watching for mentions, with the member's own bots.
3. Posting with a card, with the member's own bots.
4. Slack as the member, through the tenant's app: after the tenant's connection of 0156.
5. Posts without a card.

## Limits this accepts

- A bot sees only the channels it was invited to. Members have to invite it, and others in the channel can see that it is there.
- Discord offers less than Slack and Teams: no posts under the member's name, no search, no direct messages, and nothing with the tenant's bot.
- The limits of 0154 hold: the card guards the tool and not the token, and what is read reaches the provider of the model.
- The member's own Slack app needs more permissions for files than the bridge asks for today. Members who want them install their app again.

## Rejected

- **Slack's own MCP server as the base.** It [exists](https://docs.slack.dev/ai/slack-mcp-server/) and works with an internal app. But its
  posts would not pass the card, the record of unknown outcomes and the permissions of 0154, and it does not serve the member's own
  bot. A tenant can still register it like any other server.
- **Reading through the tenant's bot after a check that the member is in the channel.** Every read would depend on our copy of the service's
  rules on who sees what, and one mistake would open private channels.
- **Automating a member's Discord account.** Fact 4.
- **One generic chat tool for all services.** Threads, identities and links differ, and the member could not tell from a tool's name where a
  post goes. The code behind the tools is shared; the tools are not.
