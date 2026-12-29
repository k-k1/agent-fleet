---
audience: "anyone who wants to follow sessions in Discord or Slack while away from the Console"
source_of_truth: "the Console's Settings > \"Chat\" and the chat bridge that runs inside the workspace"
---

# Connect Discord and Slack

English | [日本語](chat-bridge.ja.md)

Connect your personal Discord or Slack bot to receive notifications in chat when a session waits for input or asks a question. You can respond directly from chat using thread replies or action buttons.

Discord and Slack can be connected at the same time. Because the chat bridge runs inside your workspace, the workspace must be running during setup.

## Connect Discord

Open **⚙ Settings → "Chat"**.

![The "Chat" tab of Settings. The connected Discord card has its "Notification settings" open, with switches for thread per session, the user to mention, reply to steer, each kind of notification and full-text mode. Below it is the Slack card, not yet connected](../../assets/chat-settings-en-light.webp)

1. In the [Discord Developer Portal](https://discord.com/developers/applications), go to New Application → Bot → Reset Token and copy the bot token.
2. Paste the token into the Discord card and select "**Verify token**".
3. Select "**Invite to your server**" and add the bot to your server. The card advances automatically once the bot joins.
4. Pick the target channel and select "**Connect**".

A test notification is sent once connected; receiving it confirms setup is complete.

- To receive DMs instead of channel messages, select "**Advanced: send as DM (enter your user ID)**" and enter your Discord user ID.
- To answer by replying, enable **MESSAGE CONTENT INTENT** for the bot in the Developer Portal.

## Connect Slack

1. Create a [Slack app](https://api.slack.com/apps) from scratch and enable Socket Mode.
2. Add the required bot scopes, subscribe to message events, and install the app to your workspace.
3. To answer by replying, also create an app-level token with the `connections:write` scope.
4. Invite the bot to the notification channel with `/invite`.
5. Paste the bot token (`xoxb-…`) and, if needed, the app-level token (`xapp-…`) into the Slack card, then select "**Verify token**".
6. Pick the channel and select "**Connect**".

The required bot scopes are:

```text
chat:write, channels:read, channels:history, groups:history, im:history,
reactions:write, users:read, users:read.email
```

- Your Slack member ID is populated automatically from your email address. Only this user is mentioned, and only their replies and button clicks are accepted.
- Notifications alone require only the bot token. Two-way replies require both the app-level token and your member ID.

## Choose which notifications arrive

Open "**Notification settings**" on a connected card to adjust detailed options. Changes save immediately.

| Setting | Default | Behavior |
|---|---|---|
| "**Thread per session**" | On | Creates one thread per session and groups its notifications there. |
| "**User ID to @mention**" | Server owner | Leave blank to disable mentions (Discord only). |
| "**Reply to steer (two-way)**" | Off | Enables [Answer from chat](#answer-from-chat). |
| "**Mirror your input to the thread**" | On | Posts prompts sent from the Console into the session's thread as well. |
| "**Full-text mode (post the answer body to chat)**" | Off | Posts the full response text to chat. |

Each notification type can be toggled individually; all are on by default.

| Notification | Trigger |
|---|---|
| Answer ready (awaiting input) | The session finished responding and awaits your next input. |
| Questions & plan approvals | The agent asked a question or awaits plan approval. |
| Permission requests | The session awaits permission to execute a tool. |
| Abnormal exits | The session exited abnormally. |
| Session reports | The agent reported its work as complete. |

- Thread, mention, reply, and input-mirror settings apply only to channel posts. DMs do not support threads.
- With "**Thread per session**" enabled, session reports are omitted from the thread because the "awaiting input" notification already appears there.
- Questions, plans, permissions, and abnormal exits always mention you. Other notifications mention you only after the thread has been idle for 10 minutes or more.
- When a codex turn ends with a question still open, you get the question and no separate "awaiting input" notification. If questions are off and "awaiting input" is on, that one comes instead. In full-text mode, if the question was sent while the turn was still running, the response text follows as a message of its own when the turn ends.
- Full-text mode automatically masks strings resembling secrets and splits long replies across multiple posts. Enable it only when you own both the chat server and workspace, as it is intended for setups where the Console cannot be accessed externally.

## Answer from chat

With "**Reply to steer (two-way)**" enabled, any reply in a session's thread is sent directly as input to that session. Accepted replies receive a 👀 reaction.

Questions and plans can also be answered using buttons:

| Notification type | Buttons | Supported sessions |
|---|---|---|
| Question | One button per option | Claude in Terminal (CLI), and Managed sessions |
| Plan approval | Approve / Reject | Claude in Terminal (CLI) |

- Multi-select questions and questions with 26 or more options do not display buttons; answer them in the Console.
- Permission requests have no buttons. Review and answer them in the session's terminal in the Console.
- "Reject" closes the plan approval and returns the session to its input prompt, where it waits for your next instruction. Pressed before the approval appears in the session, a button may do nothing; check the plan in the Console.
- Plan buttons apply only to the plan they were posted with; an older button never decides a later plan. A few seconds after the plan arrives, a button works only while the plan approval is on the session's screen; otherwise the message says that nothing was sent, and you review the plan in the Console.
- When the message says that your decision was sent but the plan is still waiting, answer it in the session's terminal in the Console. The plan card in the Console no longer accepts any decision for that plan, Reject and feedback included; it answers that a decision was already sent from the chat.
- Shell and SSM sessions cannot be answered from chat. Replies receive a refusal in the thread and nothing is sent to the terminal.
- Only replies and button presses from the member who connected the bridge are accepted.

## Start a session and move a thread

With "**Reply to steer (two-way)**" enabled, two commands work inside a session thread as plain messages starting with `!`. Messages beginning with `!start` or `!attach` are always parsed as commands; prefix them with another character (such as a backtick) to send them as literal text.

| Command | Behavior |
|---|---|
| `!start <first instruction>` | Starts a new session with the same agent kind, model, execution method, and working directory as the thread's session, passing the instruction. A dedicated thread opens on its first notification. |
| `!attach <session>` | Rebinds **this thread** to another existing session. Subsequent replies in the thread go to that session. |

- `!attach` moves the thread: the previous session loses its thread and opens a new one on its next notification, while the target's prior thread posts a notice that it was replaced and stops accepting replies. A thread binds to one session at a time.
- Replies or notifications already in flight when sending `!attach` may still reach the previous session. Messages posted after the confirmation go to the new session.
- `!start` reacts with 👀 immediately and posts the result once the session starts. Duplicate deliveries within a few seconds return "already starting" instead of creating a second session, though redelivery across an Agent restart can start a duplicate.
- The same sender rules apply: only the member who connected the bridge can use commands, and only inside a session thread. Shell and SSM sessions cannot be used as `!start` sources or `!attach` targets.
- `!start` never accepts a repository, agent kind, or host in the message. Use the Console or the Fleet Operator thread to start a different configuration.

## Talk to the Fleet Operator

With "**Reply to steer (two-way)**" enabled, a standing thread named "🛰 Fleet Operator" is created. Posting there lets you converse with the same [Fleet Operator](../fleet/operator.md) as in the Console to check status, start sessions, or issue instructions.

Destructive operations requested from chat, such as deletions, pause at an "Approve / Reject" button before executing:

| Reply after pressing | Meaning |
|---|---|
| "✓ Approved (running it)" | The operation runs. |
| "This approval has expired or was already handled" | Nothing runs; the ~4-minute window expired or the button was already pressed. |
| "⚠ Received, but it could not be confirmed (not running it). …" | Nothing runs; ask again. |

"This approval has expired or was already handled" also appears if you press an already approved button a second time. Check whether the first press already ran the operation before asking again.

## Stop only the notifications

To pause outgoing messages without disconnecting, turn off Discord or Slack under "Service notifications" in **⚙ Settings → "Notifications"**. To remove the connection itself, select "**Disconnect**" on the card.

## Troubleshooting

### The test notification does not arrive

"Connection saved, but the test send failed: …" indicates the bot could not post to the chosen channel. Verify that the bot has joined the server and channel and has permission to post there.

### "Discord rejected the token" or "Slack rejected the token"

The token is invalid or was regenerated. Issue a new token in the Developer Portal or Slack app settings and paste it again.

### Replies do not reach the session

- Verify that "**Reply to steer (two-way)**" is turned on.
- Discord requires **MESSAGE CONTENT INTENT**; Slack requires an app-level token.
- Post replies inside the session's thread rather than directly in the channel.
- If the session is stopped, the bot replies "⚠️ The session isn't running — start it, then reply".

### "Receiving replies needs an app-level token (xapp-)."

Receiving replies on Slack requires an app-level token. Disconnect the card and paste both tokens again.

## Related

- [Hand work to the Fleet Operator](../fleet/operator.md)
- [Get notified](../settings/notifications.md): Console and browser notifications
