---
audience: "People who want to pause a session and resume the conversation later"
source_of_truth: "The Console's session-row ⋯ menu and the resume button on a stopped session"
---

# Stop and resume a session

English | [日本語](stop-resume.ja.md)

Stopping a session preserves its conversation so you can reopen it later and continue from where it left off. When unsure which action to choose, **"Stop (resumable later)"** is the safest option because it keeps both the conversation and the list entry intact.

## Choose how to stop

Actions live in the session row's **⋯ menu** (or right-click menu). Available items depend on the session's kind and current state.

![The session row's ⋯ menu: "Stop (resumable later)" at the top, then move, hand off to a member, share and the Markdown exports, then "Lock against deletion", "Keep awake (4h)", "Stop when this turn ends" and "Spend budget…", and last "Archive (remove from the list)" and "Recreate (current conversation goes to the archive)"](../../assets/sessions-menu-en-light.webp)

| Goal | Menu item | Result | Reversible? |
|---|---|---|---|
| Pause and continue later | **"Stop (resumable later)"** | Stays in the list as "Stopped". | Reopen and resume. |
| Clear a finished task from the list | **"Archive (remove from the list)"** | Leaves the list while keeping the conversation. | Restore from the archive. |
| Start a fresh conversation in the same directory | **"Recreate (current conversation goes to the archive)"** | Archives the current conversation and starts a new one. | Old conversation can be restored from the archive. |
| Remove a throwaway shell / SSM session | **"Delete"** | Moves to the trash and leaves the list. | Restore from cleanup trash. |

See [Clear away finished sessions](cleanup.md) for full details on archiving and deleting.

## Stop a session

1. Choose **"Stop (resumable later)"** in the session row's ⋯ menu.
2. Press **"Stop"** in the **"Stop session"** confirmation dialog.

Stopping a session interrupts any turn in progress. To interrupt a turn while keeping the session open, use **"Stop"** in the chat input box ([Hold what you send, stop a turn](queue.md)); to stop automatically after the current turn finishes, see [Stop when it is done](auto-stop.md#stop-when-it-is-done).

> [!NOTE]
> **Terminal (CLI) `codex` and `opencode` sessions** execute turns in a background server outside the terminal. Stopping interrupts the turn in that server and discards queued follow-ups. Because interruption times out after a few seconds, a slow server may still finish the in-flight turn after the terminal closes.

### Stop every session in one working copy

1. Right-click a repository or worktree row and choose **"Stop the sessions below"**.
2. Sessions running in that working copy and any nested copies beneath it in the left pane are listed one per row.
3. Press **"Stop (N)"**.

![The "Stop the sessions below" dialog: the sessions running in webshop and the worktree under it, each line saying "stop now" or "after the turn", with the shell row unticked](../../assets/sessions-stop-below-en-light.webp)

Each row indicates how it will stop:

| Indicator | Behavior |
|---|---|
| **stop now** | Stops immediately. |
| **after the turn** | Mid-reply; waits until the current turn ends so partial output is not lost. |

- To stop mid-reply sessions immediately as well, tick **"Stop the running sessions right away too (N)"**.
- Sessions waiting on a question, limit, or expired sign-in have no active turn and always stop immediately.
- `shell` / `ssm` rows and rows [kept awake](auto-stop.md#keep-a-session-awake) start unticked; tick them manually if you want them stopped.
- While the left pane is filtered, a working copy that does not match and only leads to a match keeps its Auto-run and scheduled sessions unticked. A copy shown only for a session started through a symlink starts fully unticked, unless you opened the menu on it. Tick rows yourself to include them.

## Resume a session

1. Click a stopped row in the list to open its conversation history read-only.
2. Press **"Resume and continue"** in the chat view (or choose **"Resume"** from the ⋯ menu).

![The bottom of a stopped session's chat: the "Resume and continue" button and "Viewing history (resume to type)"](../../assets/sessions-resume-en-light.webp)

- `Ctrl+click` (or middle-click) opens the session in a new pane while keeping your current view.
- Resuming continues with the session's saved execution method (`Managed` or `Terminal (CLI)`).
- If you changed the model, effort, or plan mode inside the terminal, resuming restores **the last settings recorded in the conversation** rather than the original launch settings. For agents other than `claude`, `codex`, and `kiro`, a model switch without sending a message afterwards is not recorded, so the session resumes on its launch model.
- The session list remains viewable while the workspace is stopped; you cannot start or operate on sessions, but you can inspect status from any device including a phone.

## Leave a session stopped

A session left stopped for 7 days automatically moves to the archive. **It is archived, not deleted**—the conversation stays intact and can be restored anytime.

- Change the retention period under **⚙ Settings → "Sessions" → "Archive stopped sessions after"** (or set to **Off**).
- Shortening the period archives any stopped sessions already past the new threshold on the next list refresh.
- Sessions [locked against deletion](cleanup.md#lock-something-against-deletion) remain in the active list.
- A session waiting for an automatic resume after a usage limit also remains in the active list until that resume has run or been cancelled (at most 24 hours past its scheduled time). If it is still stopped after that, it moves to the archive as usual.

## Troubleshooting

### "Folder missing — can't resume" and the row will not open

The working folder the session started in no longer exists, typically because the working copy and its worktree were deleted. A `shell` session falls back to resuming in your home directory; all other kinds cannot resume until the folder is recreated.

A deleted worktree can be recreated at its original path:

1. Open the **"Recreate working copy"** dialog from either location:
   - **"Recreate working copy (worktree)…"** in the session's ⋯ menu.
   - **"Recreate working copy"** on the deleted worktree's folder heading in the archive list.
2. Pick the commit source and press **"Recreate"**.
3. Under **"Restore sessions"**, select the sessions to bring back and press **"Restore selected"**.

Available sources are ordered as follows (if none remain, a new branch with the same name is created from the parent):

| Source | Restored state |
|---|---|
| As it was when deleted | Commit at deletion time, plus uncommitted changes if captured in the trash snapshot. |
| Local branch / Remote branch | Tip commit of that branch. |
| Commit recorded when the branch was deleted | Commit recorded when the branch was deleted from the Console. |
| Head commit of merged PR | Branch tip referenced by the merge commit. |

- If another working copy currently has that branch checked out, a new branch is created from the same commit.
- If a folder at the same path was previously used for earlier work, sessions that began on a different branch show **"started on …"**; verify dates before restoring.
- Ignored files (`node_modules`, `.env`, etc.) are not restored, and nothing can be recreated if the parent working copy was deleted.
- Right-click a working copy row and choose **"Archived sessions of this working copy"** to inspect archived sessions for that folder only.

### The row shows a warning icon and a branch name

The session's working copy is currently checked out on a different branch than when the session launched. The running agent sees a different working tree, which can cause mismatched edits or diffs. Check for unintended branch switches; using a separate worktree per parallel session prevents this issue.

### A claude session will not resume because its conversation log was deleted

See [Find a missing session or one that will not resume](../troubleshooting/sessions.md#a-claude-session-will-not-resume-because-its-conversation-log-was-deleted).

## Related

- [Stop when done, or keep a session awake](auto-stop.md)
- [Clear away finished sessions](cleanup.md)
- [Stop a session that spends too much with a budget](budget.md)
- [Hand off to another session or agent](handoff.md)
