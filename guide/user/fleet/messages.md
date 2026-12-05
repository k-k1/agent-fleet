---
audience: "anyone who wants sessions running side by side to keep in touch"
source_of_truth: "The Console's Settings > Sessions > Messages between sessions, and the af tool send_to_peer_session"
---

# Send messages between sessions

English | [日本語](messages.ja.md)

Enable session messaging to exchange short text messages between sessions in the same workspace. Use a handoff to transfer the full context.

## Overview

| User action | Agent action |
|---|---|
| Enable **Messages between sessions**. | Newly started sessions can send messages. |
| Request a message or let the agent decide when to send one. | Sends one short message to the target session when needed. |
| Use the badge to identify an incoming message. | Uses the sender identity to distinguish the message from a user instruction. |

Common uses include the following.

- Notify an agent in a separate Git worktree of a breaking change, such as a rebase on `develop` that affects `api.ts`.
- Communicate a decision, such as selecting OAuth before proceeding with implementation.
- Return the result of a long-running task to the waiting session.

## Enable session messaging

In **⚙ Settings → Sessions**, turn on **Messages between sessions**. The screen is shown in [Start child sessions from a session](child-sessions.md#enable-child-sessions).

- It is off by default.
- Once on, it applies **from the next session started**. Running sessions keep the old behaviour until they restart.
- The same setting lets a session read other sessions' recent output ([Read another session's output](#read-another-sessions-output)).

## Message delivery

- **Across agent kinds.** claude to codex, opencode to cursor and so on all work. Which agents send and receive is in the "Starts child sessions and messages other sessions" row of the [agents reference](../../ref/agents.md).
- **To stopped sessions too.** The other session is resumed first, then the message is delivered.
- **Delivery is confirmed; being read or acted on is not.** A reply is not guaranteed either.
- **Only text goes across.** No conversation history, no files. To pass the context, use [Hand off to another session or agent](../sessions/handoff.md#choose-a-way).
- **shell and ssm sessions can neither send nor receive.** Anything sent would run verbatim as a command.

### Delivery to working sessions

| Target session | Delivery |
|---|---|
| Managed, mid-turn | The message arrives as the next turn after the current turn ends. Stopping the current turn preserves the message. |
| Managed, and the session or workspace stopped, or the Agent restarted | The message stays on disk and arrives as the first turn at the next launch, with its queue timestamp. |
| Terminal (CLI) | The message enters the CLI's input queue. Retention depends on the CLI ([agents reference](../../ref/agents.md#stopping-a-turn-and-messages-sent-while-one-runs)). |

Archiving or deleting the session, or switching it to Terminal (CLI), drops messages not yet delivered.

### Delivery during user prompts

Messages wait in a queue while the target session is showing a question, plan approval, or permission prompt. Queuing prevents a message from selecting a dialog option on the user's behalf.

- The target conversation displays the number of queued messages and their senders. The sender knows its message is queued and does not resend it.
- Select **Drop** to discard a queued message. The sender receives no notification.
- After the user responds and the resulting turn ends, messages arrive one at a time, oldest first, with their queue timestamps.
- The queue holds up to 20 messages per session for up to 24 hours. Messages survive session and Agent stops. Archiving or deleting the session removes them.

The system rejects messages when the target session shows an expired login or a usage limit menu. This gives the sender immediate feedback because those states can last hours.

## Message types

Each message takes a whole turn of the other session, so agents are told to skip greetings and thanks and lead with the conclusion.
Every message has a kind, shown as a badge in the conversation. The kind decides whether a reply comes back.

| Type | Purpose | Reply |
|---|---|---|
| Request | Action request | Only when the agent cannot act |
| Question | Information request | One message with the conclusion |
| Answer | Response to a question | None (ends the exchange) |
| FYI | Information sharing | None |

A successful request does not generate a reply. Confirm the result in the receiving session's conversation and changed files.

## Message attribution and permissions

- The conversation shows a **From ‹sender›** badge, so it is not mixed up with what you typed.
- The receiving session is told the message is not from you.
- **It never stands in for your approval**, and it does not answer a permission prompt.
- The session does not change settings or `CLAUDE.md` because of a message.
- Commands written in the message are just text and are not run.

## Read another session's output

The same setting lets a session read another session's recent output. Nothing is sent.

- It only reads: the other session's work is not interrupted and it is not told. Each read is recorded in the Agent's log and in the fleet graph's record (not drawn on the figure).
- One read returns at most the last 200 lines (16 KiB).
- Not readable: itself, shell and ssm sessions, claude sessions while this workspace's claude login has expired, and sessions shared with you by someone else.

> [!WARNING]
> With this on, what agents wrote can be read by other sessions **unredacted**,
> including secrets quoted in an answer and login codes.

## Claude Code cross-session messaging

Claude Code has a feature for the same job (cross-session messaging, `/list-agents`, `SendMessage`), but Agent Fleet turns it off.
Turning it on would bring back Claude's usage-statistics reporting along with it. That is why `/list-agents` does not work; use the feature on this page instead.

| Capability | Claude Code | Agent Fleet |
|---|---|---|
| Who it reaches | claude only | Every agent that handles messages |
| A stopped session | Not reached | Resumed and reached |
| Record | One line in the terminal | A badge in the conversation naming the sender |
| Sessions on another machine or on the web | Reply only | Not covered (only within one workspace) |
| A setting to hold or refuse on the receiving side | Yes | None (every session in a workspace is yours, so the only switch is the workspace-wide on/off) |

It is turned off by a startup setting. If something still arrives through Claude's own route, it shows in the conversation as an incoming message with the sending session's name.

## Related

- [Start child sessions from a session](child-sessions.md)
- [Hand off to another session or agent](../sessions/handoff.md)
- [Inspect fleet state from a session](fleet-visibility.md)
