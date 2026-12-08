---
audience: "anyone who wants a session to act with the other sessions in mind"
source_of_truth: "The af tools every session gets (session state, context usage, the memo queue)"
---

# Inspect fleet state from a session

English | [日本語](fleet-visibility.ja.md)

Every session can inspect other sessions' states, its own context usage, and the memo queue. An agent can report a blocked session to the user or record findings outside the current task as memos.

## Available information

These capabilities are available by default. They require no setup.

| Information | Purpose |
|---|---|
| Other sessions' states | Check whether a session is working, idle, or stopped. |
| Current session's context usage | Decide whether to [move to a new session](../sessions/handoff.md#moving-to-the-same-agent) before reaching the context limit. |
| Memo queue | Check which memos are queued. |

## Record findings as memos

A session can add one memo to the queue without interrupting its work. Example findings include a bug outside the current task or an outdated runbook.

- If a session finds an error or omission in its own memo, it updates the existing memo.
- Sessions cannot delete memos.
- The user decides when to [send queued memos](../chat/memos.md) and which session receives them.

## Permissions and limits

Sessions can detect when another session is waiting on a question or plan approval. The agent's role is to notify the user. Access to the prompt text and the ability to respond stay with the user.

Use the [Fleet Operator](operator.md) or the Console to send instructions, respond to questions, approve plans, manage session lifecycles, or send queued memos. The following settings enable limited coordination from a session:

- **Messages between sessions** enables agents to [send short messages and read recent output](messages.md).
- **Starting sessions from sessions** enables agents to [start and manage child sessions](child-sessions.md).

## Related

- [Send messages between sessions](messages.md)
- [Delegate work to the Fleet Operator](operator.md)
- [Collect memos and hand them over](../chat/memos.md)
