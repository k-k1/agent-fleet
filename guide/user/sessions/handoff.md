---
audience: "People who want to continue a conversation in a new session or another agent"
source_of_truth: "The Console's session ⋯ menu (\"Hand off to another agent…\", \"Move to another agent…\") and their dialogs"
---

# Hand off to another session or agent

English | [日本語](handoff.ja.md)

Continue a long conversation in a fresh session by summarizing it, move a session that reached its usage limit to a different agent kind, or restart it on the same agent with a lighter context. Three mechanisms cover different needs.

## Choose a way

| Aspect | Hand off | Branch here | Move |
|---|---|---|---|
| Trigger | **"Hand off to another agent…"** in the ⋯ menu | **"Branch here"** on one of your past messages | **"Move to another agent…"** in the ⋯ menu |
| Context preparation | The Fleet Operator summarizes the conversation for your review | None; the conversation is copied verbatim | The Workspace writes the conversation to a file (no AI summary) |
| Target agent | Any connected agent | Same agent kind only | Any agent that can read the handover file, the same kind included |
| Original session | Left intact | Left intact | Stopped and locked against further input |
| What carries over | Key points, open tasks, modified files, next steps | Verbatim conversation before that message | Conversation, stop point, working copy state, unsent instructions |

- To restart from an exact earlier message rather than a summary, use [Branch from a past message](branch-message.md).
- To pass work to another member the session is shared with, use **"Hand off to a member…"** in the ⋯ menu ([Hand a session to a member](../team/hand-over.md)).

## Hand off

Available for any session with a conversation except shell and ssm. The workspace must be running, though the session itself may be stopped.

1. Choose **"Hand off to another agent…"** in the session's ⋯ menu.
2. Select the **"Target agent"** and optionally fill in **"Note (optional)"** to specify what to emphasize or omit.

   ![The handoff dialog: the list of target agents, the "Note (optional)" field and the "Start handoff" button](../../assets/sessions-handoff-en-light.webp)

3. Press **"Start handoff"** to populate a request in a chat with the Fleet Operator, review it, and send.
4. The Fleet Operator reads the original session and generates a handoff proposal.
5. Verify the proposal, working folder, and target agent, then approve to start the new session.

The new session is created only after your approval; the original session stays as it is.

## Move to another agent

Use this when a session hits its agent usage limit, when you want another agent kind to take over, or when a long conversation should go on in a new session of the same agent with a lighter context.

1. Choose **"Move to another agent…"** in the session's ⋯ menu.
2. Choose the **"Target agent"**, **"Model"**, and **"Execution method"** for the new session.
   Optionally fill in **"Note (optional)"**: it is added to the new session's first prompt (what to focus on, what to skip). Left empty, the first prompt is unchanged.
3. Check the working copy status and handover file size in the dialog, then press **"Move"**.

![The "Move to another agent" dialog: the target agents, the agents that cannot take it and why, Model and Execution method, the uncommitted changes, the queued instruction and the handover file's size](../../assets/sessions-move-en-light.webp)

The Workspace writes the conversation to a **handover file**, launches the chosen agent **in the same working copy**, and instructs it to read that file first. The original session then stops and accepts no more input, ensuring only one session writes to the working copy at a time.

### Eligible sessions

- Only sessions whose conversation the Workspace can read (shell and ssm cannot be moved).
- Must be idle, stopped, or paused at a usage or spend limit.
- A stopped Managed cursor session cannot be moved because its conversation lives only in the running agent process and does not persist after stopping.
- Cannot be moved while a turn is running or while a question, plan, or permission card awaits your response; wait for or stop the turn and answer first.
- Supported source and target kinds are listed in the [Agents reference](../../ref/agents.md#session-moves-between-agents).

### Moving to the same agent

The source's own agent kind is a target too, when that kind can be a target at all (cursor and lcpp cannot). The new session starts from the handover file: it reads the file's head and pulls in the rest of the conversation only when it needs it, with no AI summary in between. This is the way to restart a long conversation on kiro and agy, which cannot branch. Another agent stays the dialog's default; pick the same one yourself.

- Where the agent can branch, the dialog says that **"Branch here"** on a message keeps the native history, thinking and tool state, which a move does not carry.
- The same agent draws on the same account's quota, so it does not get past a usage limit. Opened from the limit banner, the dialog lists it last.

### Dialog checks

| Field | Details |
|---|---|
| Target agents | Unavailable or disconnected agents are listed with reasons. Current usage is shown for claude, codex, muse, copilot, and agy (copilot shows a single monthly pool). |
| Note (optional) | Added to the new session's first prompt after the instructions to read the handover file. |
| Working copy state | Shows uncommitted changes. Moving never commits, stashes, or discards changes; the target inherits them directly, so clean up beforehand if needed. |
| Unsent instructions and undelivered inter-session messages | Included in the handover file and delivered to the new session. |
| Handover file size | Written in full even if it exceeds the guideline size. |
| Child sessions and handoff proposals | Remain owned by the original session. Child reports will no longer reach the original session, so monitor them in the Console. |

For a Managed cursor session, stopping leaves the chat view blank, making the handover file the sole record.

### Handover file contents

- The conversation, stop point, undelivered instructions, and inputs discarded by stopping.
- From your last three messages onward, all tool calls are kept with full output; earlier read-only calls are omitted and other calls are condensed to one line without output.
- Thinking blocks are omitted.
- Above roughly 256 KiB, the oldest agent replies are trimmed to their first paragraph; your own messages and the last three exchanges are never trimmed.
- Strings matching secret patterns are masked, and headings match the Console display language.
- If the original agent loaded project instruction files that the target agent does not load, those filenames are listed.

The handover file is written inside the new session's scratch folder (outside the working copy), so it is never committed. It moves to the trash and restores together with the new session.

### Moving from a usage-limit stop

A session stopped by a usage limit (or spend limit) displays a banner above the chat with a **"Move to another agent"** button opening the same dialog.

- Agents with remaining quota appear first marked **"quota left"**; agents without visible usage metrics are also selectable without the badge.
- The banner is hidden if no eligible target agent exists or all candidates are at their limit.
- Completing a move cancels any scheduled auto-resume for limit reset so the original session does not start automatically.
- Simply stopping the session does not cancel auto-resume; the row shows **"Stopped · auto-resume …"** and resumes at that time (starting the workspace if stopped).

### After the move

The original row reads **"Moved to …"**; clicking it opens the target session.

- To continue in the original session instead, choose **"Resume here anyway…"** from its menu. Because the target session keeps running, use only one of the two from that point on.

## Troubleshooting

### The row shows "Move to … unfinished"

The move stopped before confirming whether the target session started. Click the row and choose an option in the dialog (the workspace must be running):

| Button | Action |
|---|---|
| **"Retry"** | Completes the move using the same handover file and target name. |
| **"Cancel the move"** | Deletes the handover file and re-enables input on the original session. |

### Unsure if the target received the first prompt

Press **"Resend the first prompt"** in the dialog to send it again. If the initial prompt did arrive, it will be delivered twice.

## Related

- [Stop and resume a session](stop-resume.md)
- [Stop a session that spends too much with a budget](budget.md)
- [Agents reference](../../ref/agents.md)
