---
audience: "users who collect instructions and send them to agents later"
source_of_truth: "the Console's Memo queue view in the left pane and the Send memos screen"
---

# Collect memos and hand them over

English | [日本語](memos.ja.md)

Write instructions and notes into the "**Memo queue**" as they occur to you and send them to a session or assistant later in one batch. For example, you can capture memos from a phone while away and dispatch them together from a PC.

Memos are stored on the server, so the same queue is available across browsers and devices.

## Write a memo

1. Click **+** ("**Add memo**") in the header of the "**Memo queue**" view. On the keyboard, press **Alt+A** or the leader key (Ctrl/⌘+K) followed by **M**.
2. Enter text in "**Add a quick memo… (send them together later)**" and optionally specify "**Category (optional)**".
3. Click "**Add**" (or press Ctrl+Enter). Press Esc or **×** ("**Close**") to dismiss the input box.

- Attach images by pasting, dragging and dropping into the box, or using the attach button.
- An image attached to a memo you have not added yet can be removed from the workspace after several days, for example while you work in another tenant. When you return to the box, a notice says how many images are gone; attach them again.
- Memos are organized by repository, then by category within each repository.
- Memos added from a worktree session or a file inside a worktree are filed under the **parent repository** rather than a dedicated worktree group. Existing memos under a worktree group stay where they are and can be dragged to another group.
- Click **+** on a category header to write directly into that category, or click "**Add category**" to create one in advance.
- From the viewer's "**Send**" dialog on an open file, you can also click "**Add to queue**" to save a memo about that file ([Hand a file to a session](../files/send.md#send-it-later-in-a-batch)).
- Clicking "**Save to memo**" on the "**Start working**" screen moves your draft prompt and attachments into the memo queue and clears the form. Use "**Start with this**" in the memo's **⋯** menu to load it back; the memo is deleted once the session launches.

### Category headers and menu

A category header displays only the collapse arrow, checkbox, name, count, one status badge (auto-run, paused, or off), **+**, and **⋯**. In auto-run categories, it also shows "**Repository settings differ**" or "**Repository settings file has errors**" when the latest read of the repository settings file detected a mismatch or error ([Keep auto-run settings in the repository](memo-auto-run-repo-file.md#see-that-the-file-changed)). Drag a header to reorder categories.

![A category header with its ⋯ menu open: Send, Run now, Run history, Auto-run settings, Rename, Clear finished memos… and, below a line, Delete category](../../assets/chatpages-memo-cat-menu-en-light.webp)

All other category actions live in the **⋯** menu (also accessible by right-clicking the header or pressing the Menu key). Unavailable items remain listed, disabled with the reason shown underneath:

| Menu item | Availability and action |
|---|---|
| Send | Shown only when sendable memos exist; sends the category's memos together. |
| Run now, Run history | Shown only in auto-run categories. |
| Auto-run settings | Opens the category's auto-run configuration dialog. |
| Rename | Renames the category (also triggered by clicking the category name). |
| Clear finished memos… | Shown only in auto-run categories; deletes delivered or replaced memos. |
| Delete category | Deletes the category and moves its memos to **Uncategorized**. |

## Read and edit memos

- Memo bodies truncate after two lines. Click once to expand the full text, and click again to edit (Ctrl+Enter saves, Esc cancels).
- Click "**Collapse**" beneath an expanded memo to return to two lines.
- Each memo's **⋯** menu (or right-click) offers "**Edit**", "**Send this memo**", "**Copy**", and "**Delete**", plus "**Collapse**", "**Start with this**" (for saved launch drafts), and auto-run actions ("**Run now**", "**Stop chain**", "**Return this run to the queue**") where applicable ([Run memos automatically](memo-auto-run.md)).
- To bulk-delete memos, select their checkboxes and click "**Delete**" at the bottom. Deletion prompts with the count and cannot be undone; memos currently being sent are skipped.
- Drag memos to reorder them or move them across categories. Renaming a category can be done by clicking its name or via "**Rename**" in **⋯**; deleting a category moves its memos to **Uncategorized**.
- "**Clear finished memos…**" in a category's **⋯** menu permanently deletes delivered or replaced memos after confirming the count (auto-run categories only). Run history and run counts remain, but memo text is removed, "**Return to queue**" is disabled for those runs, and replaced-memo tidies can no longer be undone. Finished memos still waited on by another memo are preserved.

## Point a memo at a work item

In the detail view of an issue, ticket, or pull request, "**Add to auto-run**" saves a link to that item as a memo, optionally with your own note. For category selection, stored fields, and what a session receives, see [Run memos automatically](memo-auto-run.md#add-a-work-item).

- Memos linked to a work item display the item key as a clickable link, its title (if present in the work-item list), and your note below. Link-only memos are allowed.
- The work item's body text is not copied into the memo.
- Editing the memo text preserves the link; click "**Remove the link**" in the edit view and save to detach it.

## Have an assistant tidy them

1. Select the checkboxes for the memos you want to tidy.
2. Click ✨ ("**Organize the selected memos with an assistant**") in the header (requires a running workspace).
3. Review the rewritten instructions and suggested categories on the "**Tidy with assistant**" screen.
4. Choose which suggestions to apply and click "**Apply ◯ item(s)**". Memos are not modified until you apply.

When every selected memo belongs to a single auto-run category, the screen opens as "**Tidy auto-run notes**" and also proposes merges, splits, category moves, or no-ops with before-and-after previews.

- Newly created memos inherit the source memos' state (waiting to run or waiting for approval).
- Moved memos stay waiting to run only if moved to a category listed as a destination by the source category; otherwise they enter **Waits for approval** in another auto-run category, or become ordinary memos in a regular category.
- Untick unwanted proposals and click "**Apply ◯ proposals**" to apply the batch as one tidy operation, which can be undone from the category's tidy history until its notes are sent.
- Proposals listed under "**Proposals not applied**" make no changes: merging memos from different origins or states (waiting to run vs. waiting for approval), merging or splitting file, image, or work-item memos (moves are still allowed), and anything the Control Plane rejects. If a memo changed after the screen opened, nothing is applied and the list reloads.
- Selections spanning multiple categories or non-auto-run categories use the per-item rewrite flow.

## Send them together

1. Select the memos to send and click "**Send…**" at the bottom, or use "**Send**" in a category's **⋯** menu to send that entire category.

   ![The memo queue: memos of webshop and payments-api by category, two of them ticked, and "2 selected", "Clear selection", "Delete" and "Send…" at the bottom](../../assets/chatpages-memos-en-light.webp)

2. Review and optionally edit the "**Content**" on the "**Send memos**" screen.
3. Choose a "**Destination**" and send.

   ![The "Send memos" dialog: the editable content on top, and below it the destinations, the running sessions and, under "Other", "Launch a new session" and each assistant](../../assets/chatpages-memo-send-en-light.webp)

| Destination | Behavior |
|---|---|
| Running sessions | Sent immediately. Sent memos are marked **Sent** and kept for 7 days. Check "**Keep the memos after sending**" to leave them unsent in the queue (remembered by the Console; already-sent memos cannot be kept). |
| Launch a new session | "**Launch & send**" opens the launch screen with the repository and agent picker and prefills the content as the initial prompt. Memos remain in the queue. |
| An assistant | Opens a new chat with that assistant and prefills the content in the input box for you to review and send. Memos remain in the queue. |

- Multiple memos sent together are combined into one message with per-category headings (`## …`) and numbered items starting at `1.`.
- A single memo is sent as plain text without extra headers.
- A memo linked to a work item appends one line with the item key and URL after its text (or sends that line alone for link-only memos).
- Memos are never sent externally on their own (such as by email); they go only to the destination you explicitly choose.
- Sending to a Claude Code Terminal (CLI) session is refused while an unsent draft remains in the terminal input box; clear or submit that draft first. If the Console cannot confirm delivery, the memos stay unsent so you can inspect the session before retrying.

### Memos taken in from the inbox

Memos imported from an inbox recipe carry an **Inbox: …** badge ([Ask a teammate through the inbox](../team/inbox.md)).

- They are never merged with your own memos; each is sent separately with its origin metadata.
- When selected together with your own memos, the only allowed destination is a running session.
- Launching a new session from a single inbox memo marks that session as originating from the inbox in the left pane.

## Run them by themselves

Configure **auto-run** settings on a category to have waiting memos run automatically as sessions with your standing instruction, either via "**Run now**" or on a trigger. Memos added by sessions wait for approval first ([Run memos automatically](memo-auto-run.md)).

## Related

- [Run memos automatically](memo-auto-run.md): execute queued memos automatically as sessions
- [Ask an assistant](assistant.md): assistants that can receive memos
- [Start a session](../sessions/start.md): launch a session with a memo as its first prompt
- [Ask a teammate through the inbox](../team/inbox.md): import inbox recipes into memos
