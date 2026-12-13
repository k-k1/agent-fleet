---
audience: "Anyone who wants to restart from an earlier point in a conversation"
source_of_truth: "\"Branch here\" in the Console's chat view of a session (the mirror)"
---

# Branch from a past message

English | [日本語](branch-message.ja.md)

You can create a new session from one of your own past messages, carrying over the conversation up to that point. Use this to try a different approach from an earlier prompt or recover from a wrong turn without manually copying the conversation. The original session stays as it is.

## Branch from a message

1. Hover over (or focus) one of **your own** past messages to reveal **"Branch here"** beneath the bubble.
2. Click it to open a confirmation dialog showing the branch point, the number of exchanges carried over, and a note that the original session remains intact.
3. Choose an option under **"Where to start"** and press **"Branch"**.

![The confirmation "Start a new session from just before this message". It shows the branch point, "Redo this message" and "Continue after it" under "Where to start", notes on what is carried, and the "Branch" button](../../assets/conv-fork-en-light.webp)

| Option | Carried history | Use case |
|---|---|---|
| **"Redo this message"** (default) | Everything before the selected message; the message itself is placed in the new session's input box as a **draft** (not sent) | Rewording and resending an instruction |
| **"Continue after it"** | The selected message and the agent's reply to it | Taking a different direction from a point that went well |

With **"Redo this message"**, you can either edit the draft before sending or send it as-is in one action.

## Comparison with a move

| Aspect | Branch | Move |
|---|---|---|
| Conversation | Copied verbatim | Written to a file the new session reads |
| Agent | Same kind only | Can target another agent kind |
| Best for | Preserving exact wording and fine details | Handing the rest of the work to another agent, for example after a usage limit |

See [Move to another agent](handoff.md#move-to-another-agent) for the steps.

## Troubleshooting

### "Branch here" does not appear

One of the following applies:

- The message belongs to the agent (you can branch only from your own messages).
- The message is still being sent.
- The session's agent kind or execution method does not support branching (check the "Fork from a past message" row of the [Agents reference](../../ref/agents.md)).

### Earlier messages are missing from a Codex fork

The chat view loads inherited turns from the original session's history. When that history is unavailable, the fork can still show messages recorded in its own session.

## Related

- [Reply to a session](reply.md): reuse an earlier prompt
