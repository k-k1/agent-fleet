---
audience: "users who want an agent to work on an open file"
source_of_truth: "\"Send\" in the Console's file viewer and its send dialog"
---

# Hand a file to a session

English | [日本語](send.ja.md)

Send a line range selected in the file viewer, along with an instruction, to a session or an assistant without having to describe where the code sits. Whole files can also be handed to an assistant for translation or summarization from the right-click menu.

## Overview

| User action | Agent action |
|---|---|
| Select a range in the viewer, click **Send**, enter instructions, and submit. | Receives the quoted lines and instructions and executes the task. |
| Right-click a file and select **Translate with assistant** or **Summarize with assistant**. | Translates or summarizes the file in a new chat with the file attached. |
| Click **Add to queue** instead of sending immediately. | Executes the task later when the queued memos are dispatched together. |

## Send a selection

1. Open a file in the viewer and select the lines to send.
2. Click **Send**, which appears near the selection.
3. Choose a session or assistant under **Destination** and enter your request under **Comment (instructions)**.
4. Click **Send to session** (or **Open in an assistant** when an assistant is selected).

![The "Send the selection to a session / assistant" dialog: the session "Cart UI spacing pass" as the destination, the comment and category fields, a preview of the quoted L10, and the Cancel, Add to queue and Send to session buttons](../../assets/files-send-en-light.webp)

- **Send** does not appear in Markdown preview mode. Switch to **Source** or **Edit** first, then select lines.
- **Preview** at the bottom of the dialog shows the exact payload (file path, line numbers, and quoted lines).
- Pressing Ctrl+Enter in the instruction field also sends the request.

| Destination | Behavior |
|---|---|
| Session (direct send) | Delivers the quote and instructions directly to the running session. Sessions on the same repository display a "same repo" badge. |
| Assistant (open in chat) | Opens a chat with that assistant with the quote and instructions prefilled as a draft. Submit from the chat view. |

Stopped sessions cannot receive messages directly. Resume the session first or choose another destination.

## Send it later, in a batch

Enter a **Category (when adding to the queue; optional)** and click **Add to queue** to hold the selection in the memo queue instead of sending immediately. Queued memos can be dispatched together by category ([Collect memos and hand them over](../chat/memos.md)).

If added to a category with auto-run settings, the memo waits to be executed by a session ([Run memos automatically](../chat/memo-auto-run.md)).

For files inside a worktree without a known base repository, **Repository (when adding to the queue)** is also shown. Unless specified, the memo is placed under Common.

## Translate or summarize a whole file

Right-click a file and select **Translate with assistant** or **Summarize with assistant** to open a new assistant chat with that file attached.

To have a session process an entire file (such as translating a large file and saving the output to another file), select **Copy the relative path** from the right-click menu and paste the path into your prompt. The session reads and writes the file at that path directly.

## Related

- [View documents and diagrams](view.md): file viewer used for selecting ranges
- [Reply to a session](../sessions/reply.md): continuing the conversation after sending
- [Hold what you send, stop a turn](../sessions/queue.md): message ordering when sending mid-turn
