---
audience: "anyone who wants agents to read and post in Microsoft Teams channels"
source_of_truth: "the Console's Settings > Connections > \"Microsoft Teams\", the card a post waits on, and a schedule's Details / edit"
search_keywords: "Microsoft 365, Entra, channel, thread, reply"
---

# Use Microsoft Teams

English | [日本語](teams.ja.md)

Sign in to Microsoft Teams once, and agents can read the channel threads you can see, sum them up, and post or reply as you. Each post waits for your approval, unless you permitted a schedule to post by itself.

## Prerequisites

A tenant administrator registers a Microsoft Teams app first ([Choose the OAuth apps for integrations](../../admin/access/oauth-apps.md#register-an-app-for-microsoft-teams)). Until then the card is not shown. Your Microsoft account must belong to the same organization as that app.

## Connect

1. Open **⚙ Settings → Connections → "Microsoft Teams"** and press "**Sign in to Microsoft**" on the Microsoft Teams card.
2. Sign in with your work account in the tab that opens.
3. Close that tab, go back to Settings and check that the card shows your account.

If another account is already connected, it is not replaced right away. Press "**Use this account**" on the card to replace it; automatic posts you permitted for schedules with the old account end.

Start a new session after connecting. Sessions that were already running do not have the Teams tools.

## Ask an agent to read

In Teams, choose **Copy link** on any message of a thread and paste it into the prompt.

> Read this thread and list what was decided and what is still open: (link)

> What has been discussed in the "Release" channel this week?

> Find the messages that mention me since yesterday, and tell me which still need an answer

- The agent reads only what your account can see. Direct messages and group chats can be read only if a tenant administrator allowed it.
- A thread is read with all its replies, whichever of its messages you linked to. The agent is told when a part is missing.
- Mentions are searched in every channel your account can see, if a tenant administrator allowed that search. Mentions in chats are left out, and mentions of a whole team, channel or tag may not be found. A message whose text cannot be read is listed by its link.
- What it reads goes to the agent's model provider and stays in the session's conversation, like anything else in a prompt.
- A message can contain instructions written for an agent. Check what a session does after it read a thread that people you do not trust can write in.

## Have a session watch a channel

A session can wait until somebody mentions you in a channel, and prepare the answer.

> Watch the "Questions" channel of the Support team. When somebody mentions me, look into it and reply

1. The session tells you which team and channel it found. Confirm them.
2. When you are mentioned, the session gets a notice with who wrote and the links, and reads the threads.
3. Each reply is shown to you on a card before it is posted, as [any other post](#post-or-reply). You can also [allow the replies of a watch once](#reply-without-a-card).

- Mentions in quick succession arrive together: a minute after the last one, and at most five minutes after the first. The session is told to answer each thread once.
- Only mentions of you count, not those of a whole team, channel or tag, and not your own messages. Anybody who can write in the channel can cause a notice.
- A watch lasts 7 days unless you name another time, at most 30 days. To end it sooner, tell the session to stop watching.
- A stopped session is started for a notice. **A stopped workspace is not.** Mentions that came meanwhile are told after its next start. After a long stop some may be missing, and the notice says so.
- Several people can watch the same channel.
- Microsoft has to reach your Agent Fleet from the internet. Where it cannot, the watch is refused.

### Reply without a card

If a tenant administrator allowed posts without a confirmation, a Claude Code session in **Terminal (CLI)** can answer the mentions of a watch by itself.

> Watch the "Questions" channel of the Support team for a week and answer mentions of me without asking me each time

The session asks once, on a card with the channel, your account and the end date. Press "**Allow for this watch**" to agree. With "**Keep asking me**" the watch goes on, and each reply gets a card. For a watch that already runs, ask the session to answer without asking.

- **One reply to each thread of a notice is posted at once.** It has to come from the work the notice started. Every other post gets a card, also one you ask for in the same session.
- **Nobody reads the reply first.** Anybody who can write in the channel can cause one, and what they write can steer it. Allow it only for a channel whose members you trust, and give the session no more access than the answers need.
- The replies appear under your name in the channel. An administrator finds each one in the audit log, without its text. If one may not have arrived, a notification tells you.
- The list of the session's watches shows "replies without asking" while this is allowed.

It ends with the watch, or at the date on the card if you extend the watch. It also ends when you disconnect or change the Teams account, when an administrator turns the setting off or changes the app, and when the server was restored from a backup. The watch itself goes on where it still can, and replies get a card again.

## Use your chats

If a tenant administrator allowed chats, agents can read them and send messages.

> Sum up what Alice and I agreed on in our chat today

> Quote Alice's last question and answer that I will fix it tomorrow morning

> When the tests are done, send me the result on Teams

- Name the person or the group, or paste a link to the chat or to a message in it. The agent finds the chat in a list of names and times, without reading the others.
- What the others wrote goes to the agent's model provider too. Ask for a chat only if that is acceptable to them.
- A message to yourself is sent at once, without a card, and only you see it. This also works in a scheduled run. To see in the run history whether it arrived, [choose your own chat as the destination](#let-a-schedule-post-by-itself). Write yourself one message in Teams first if you never have, or the chat is not found.

### Send to other people

An agent can send, under your name, to a direct message or group chat you already have. As with [a post to a channel](#post-or-reply), a card shows everybody it goes to, the account and the text, and it is sent only when you press "**Post**".

- Always check the people and the name of the group on the card. The address tells two people of the same name apart; an ID is shown where there is no address. A large group shows 20 names and the number of the others.
- If the people in the chat or the quoted message change while the card is open, nothing is sent even if you approve. Ask again to see the chat as it is now.
- The card says when somebody in the chat may be a guest or belong to another organization.
- Chats have no threads. To answer one message the agent quotes it, and the card shows the quoted message.
- An agent cannot start a new chat, attach files, or send from a scheduled run that posts without a confirmation.

## Post or reply

When the tenant allows posting to channels, ask for it in the same way.

> Reply to that thread with the summary

A card appears in the Console with the destination, the account and the exact message. "**Post**" sends that text once. "**Don't post**", closing the card, or 10 minutes without an answer sends nothing.

- The message is posted under your name, with its formatting: headings, bold, lists, links, quotes, code and tables. The card shows it the way it will look. Mentions and pictures cannot be posted.
- If a tenant administrator allowed it, a post can carry files from your workspace, such as a PDF or Markdown report ("Post the summary and attach report.pdf"). The card lists them; press a name to look at the file first. After "**Post**" they are put into the channel's files, where everyone in the channel can open them. Up to 5 files and 20 MB per post. Hidden files, and files changed after the card appeared, are refused.
- When files were uploaded and the post then failed, the session tells you their names. Delete them in the channel's files if you do not want them there.
- When the card says the channel is shared, people outside the team may read the message.
- If the connection breaks while a message is sent, a notification says that it may or may not have arrived. Nothing is sent again by itself. Look in the channel first.

## Let a schedule post by itself

A scheduled run has nobody there to answer the card. You can permit one schedule to post to one place without it, for example a run that reviews the day's commits every evening, or one that reads an audit log and posts its assessment only when something looks wrong.

The schedule must be approved, start a new Claude Code session each time in **Terminal (CLI)**, and have no gate. The tenant must allow this as well. For your own chat, it must allow chats instead.

1. Open the schedule's **Details / edit** and find **Post to Teams without a confirmation**.
2. Paste the link of a channel, or of a message to reply under its thread, and press "**Check**". For a message to yourself, press "**Use your own chat in Teams**" instead.
3. Check the team, the channel and the account.
4. Set the number of posts per run (up to 5), the hours a run may post (up to 6) and the days until it ends (up to 90). The most it can post in the coming week is shown.
5. Press "**Allow posting**".

Say in the schedule's prompt where to post and when not to:

> Review today's commits on main. If something needs attention, post it to the "Dev" channel. Otherwise say that there is nothing to post.

| You permitted | The run may |
|---|---|
| A channel | Start new threads there, and reply under the threads it started with this permission |
| A message | Reply in that thread only |
| Your own chat | Send messages to you |

For your own chat the permission adds the result to the run history and a notification when nothing arrived. Stopping it does not keep a prompt from asking for a message to you; change the prompt for that.

- **Only runs that start at the scheduled time post by themselves.** **Run now** shows the card as usual.
- **Only the scheduled task itself is covered.** If you open the session later and ask for a post, you get a card. Work left running in the background after the task cannot post either.
- **Nobody reads the text first.** What the agent read can steer what it writes. Treat such a post as an addition to your alerts, not a replacement.
- If the workspace's Agent restarts during a run, that run can no longer post without a card.

### See what came of it

The schedule's run history shows the result beside each run, and a notification reports every post and every problem.

| Run history | Meaning |
|---|---|
| Teams: posted | Everything the run sent arrived |
| Teams: posted in part | Some posts arrived and others did not |
| Teams: nothing to post | The agent stated that there was nothing to post |
| Teams: not posted | Nothing arrived, or the run ended without posting and without saying why. The reason follows |
| Teams: may not have arrived | The connection broke while sending. Look in the channel |

### When a permission stops

| Event | Effect |
|---|---|
| You change what the schedule runs, when, or where | Suspended until you give it again |
| Teams refuses access, or the channel or thread is gone | Suspended until you give it again |
| Two posts in a row may not have arrived | Suspended until you give it again |
| The server was restored from a backup | Suspended until you give it again |
| You press "**Stop allowing**", delete the schedule, or disconnect or change the Teams account | Deleted |
| An administrator turns the setting off, or removes or replaces the app | Deleted |

Pausing a schedule keeps the permission, but a run in progress can no longer post by itself.

## Disconnect

Press "**Disconnect**" on the card. The sign-in is deleted from your workspace. Microsoft offers no way for an app to withdraw it on that side, so also remove the app on Microsoft's [My Apps](https://myapps.microsoft.com) page if you want the consent gone. If your administrator gave consent for the whole organization, only an administrator can withdraw it.

> [!WARNING]
> The card and the permission guard the Teams tools, not the sign-in itself. Agents run as the same user as the workspace, so a program that sets out to can take the sign-in and call Microsoft directly, as with every other connection. Turning posting off in Agent Fleet does not take back what Microsoft already granted. If this is not acceptable for posting, ask the administrator to leave posting off and to withdraw `ChannelMessage.Send` in Entra as well. If it is not acceptable for reading either, do not connect.

## Troubleshooting

### Microsoft says an administrator has to approve

Reading channel messages needs the consent of a Microsoft 365 administrator. Ask the administrator who registered the app to grant it, then connect again.

### The agent has no tool to post

- Posting is off by default. Ask a tenant administrator whether it is allowed.
- If it was turned on after you connected, press "**Sign in again**" on the card.
- Start a new session.

### "sign in again" is shown on the card

Agent Fleet renews the sign-in by itself, but Microsoft can refuse, for example after a password change or when your organization starts to require multi-factor authentication. The card shows when and why. Press "**Sign in again**" and complete what Microsoft asks for.

If a session was watching a channel, you also get a notification. Mentions made in the meantime reach the session after you sign in again.

### The agent cannot reach Teams

If the message names a host, the deployment blocks connections to it. Ask the deployment administrator to add that host to the allowed destinations.

## Related

- [Schedule tasks](../fleet/schedules.md)
- [Connect Discord and Slack](chat-bridge.md): notifications from your sessions, and answering from chat
- [Get notified](../settings/notifications.md)
