---
audience: "People who want to clear finished sessions and unneeded worktrees from the list"
source_of_truth: "The Console's Clean up and archive dialogs, and session and working-copy menus"
---

# Clear away finished sessions

English | [日本語](cleanup.ja.md)

You can archive finished sessions and clean up worktrees and branches you no longer need. Deleting a session moves its list entry to the trash, and immediately deletes any conversation highlights, answer translations, and handoff proposals (these do not return on restore).

The session's work folder is also deleted; only the handover file created when moving to another agent goes to the trash. You can also ask the [Fleet Operator](../fleet/operator.md) to run the same survey and cleanup from chat.

## What stays and what goes

For sessions without a deletion lock, the work folder is automatically removed 7 days after archiving. The table below shows where data is stored and what remains after each action.

| Item | Archive | Delete (to the trash) | Delete permanently from the trash |
|---|---|---|---|
| List entry | Moves to the archive list | Moves to the trash | **Deleted** |
| claude conversation | Kept | Moves to the trash | **Deleted** |
| Other kinds' conversations | Kept | Remains in the agent's own store (trash holds the entry only) | Entry is **deleted** (conversation files stay in the agent's own store) |
| Work folder (`~/.af-work/<session name>`) | **Deleted** 7 days after archiving | **Deleted** immediately (only a [move](handoff.md#move-to-another-agent)'s handover file moves to the trash) | **Deleted** |
| Highlights, answer translations, handoff proposals | Kept | **Deleted** (cannot be restored) | **Deleted** |
| Worktree | Kept | Kept | Kept |

- Archiving or deleting a running session stops it first.
- Worktrees are removed only via [Delete one job's working copies](#delete-one-jobs-working-copies) or stage ② of [Clean up](#tidy-up-in-bulk-cleanup).
- Tabs for an archived or deleted session close automatically. When tidied up from another tab, another device, or Clean up, a notice displays: **"Closed the tab for “…” because the session was archived or deleted"**. File and plan tabs opened from that session stay open.

## Archive and restore

To clear an AI session from the active list, choose **"Archive (remove from the list)"** in its ⋯ menu. A confirmation dialog names the session and notes that archiving stops it if it is running; select **"Archive"** to confirm.

Archived sessions appear in the list opened from the **"Open archive (restore)"** icon in the **Repositories** heading.

| Button | Action |
|---|---|
| **"Restore"** | Returns the session to the active list. |
| **"Restore all"** | Restores every archived session whose folder still exists. |
| **"Delete (moved to trash)"** | Moves the session to the trash. |
| **"Delete old ones"** | Moves everything archived 30 or more days ago to the trash. |

- A session left stopped for 7 days is archived automatically ([Stop and resume a session](stop-resume.md#leave-a-session-stopped)).
- An archived session cannot be started or sent input ("This session is archived. Restore it before starting it."); restore it first.
- Attempting to restore a session while it is being archived, moved, or started fails ("…so it was not restored. Try again."); wait a moment and retry.
- Nothing is removed automatically from the archive, except the session's work folder (for throwaway files), which is deleted 7 days after archiving. Restoring within 7 days keeps the work folder; if already deleted, a new one is created on the next launch.
- While a session has a deletion lock, its work folder is retained. To free disk space sooner, delete it from [See your machine and its usage](../workspace/machine.md#leftover-files).

Throwaway shell / SSM sessions are not archived; choose **"Delete"** in their ⋯ menu to move them to the trash.

## Archive stopped sessions of several worktrees at once

In the **Active** view, right-click a repository heading (or press the Menu key / Shift+F10, or long-press on touch screens) and choose **"Archive stopped sessions in worktrees…"**. A session's **⋯** menu offers **"Archive stopped sessions in this worktree…"**, which opens the same dialog listing and pre-selecting only that worktree.

This option appears only when the workspace is connected, the worktree is visible in the current working set, and the linked worktree has at least one archivable stopped session (base checkout sessions never show it).

- The dialog lists linked worktrees that contain sessions by folder and branch, showing how many sessions can be archived and how many are excluded. Tick the desired worktrees and expand **"Sessions"** to inspect which sessions are included.
- Only stopped sessions are eligible (never base checkout sessions). Worktrees with mixed states still contribute their eligible stopped sessions.
  - Excluded sessions (with reasons shown) include running or locked sessions, sessions awaiting a reply or handoff, sessions being moved or already moved/retired, terminal logins, and sessions whose stop cannot be confirmed (Managed sessions and OpenCode terminals; archive these individually via **"Archive (remove from the list)"** in their ⋯ menu).
- Sessions collapsed under a parent or stopped long ago are included, filtered by the active working set.
- Just before archiving, the Agent re-checks each session and skips any that resumed after the dialog opened, leaving them running.
- Progress is shown while archiving, followed by counts of archived, skipped, and failed sessions. Failed sessions and their tabs remain in place.
- Worktree folders, branches, and files are untouched. Archived sessions can be restored from **"Open archive (restore)"**.

## Archive a schedule's finished sessions

In the **Schedules** view, right-click **Finished N** to archive the finished runs of that schedule, all of them or all but the latest five. See [Scheduled sessions](../fleet/schedules.md#scheduled-sessions).

## Tidy up in bulk (cleanup)

Press **"Open cleanup (survey & tidy)"** (the trash icon) in the **Repositories** heading to open the **"Clean up"** dialog. Operations are staged so safer actions come before riskier ones.

![The "Clean up" window. The "Candidates" tab lists ① Tidy sessions (Tidy all) and ② Delete working copies & branches (Delete all safe), each row with its safety and reason](../../assets/sessions-cleanup-en-light.webp)

| Stage | Button | Action |
|---|---|---|
| ① Tidy sessions | **"Tidy all"** | Archives stopped AI sessions and moves shell / SSM sessions to the trash. |
| ② Delete working copies & branches | **"Delete all safe"** | Deletes only the working copies and branches rated **Safe**. |
| Cache of deleted sessions | **"Delete all"** | Removes pasted/attached files and images read by codex for sessions that are deleted and no longer in the trash. |

To select items individually, tick rows and press **"Clean up selected"**. **"Select all safe"** ticks every row rated Safe.

Each candidate carries a safety rating and reason:

| Safety | Meaning |
|---|---|
| **Safe** | Merged and clean; nothing is lost by removing it. A clean worktree with no remaining sessions also qualifies when its checked-out commit is reachable from a remote branch (because a squash merge does not bring branch commits into the parent's history). |
| **Review** | A stopped session, or a clean but unmerged worktree; review before deciding. |
| **Keep** | Running, has uncommitted or unpushed changes, or is locked against deletion; skipped by cleanup. |

- When every pull request of a stopped session is finished and at least one is merged, the reason displays **"PRs merged"** (based on the last fetch).
- To clear a **Keep** item, stop the session, commit and push changes, or unlock it depending on the reason ([A "Keep" row cannot be cleared](#a-keep-row-cannot-be-cleared)).
- Archived sessions are excluded from cleanup candidates.
- A local branch already contained in the checked-out commit of a repository's main working copy is offered as **Safe**. Never offered: `main`, `master`, `develop`, the default branch of `origin`, a branch checked out in any working copy, and a branch with commits its upstream does not have.

> [!WARNING]
> **Deleting the cache of deleted sessions bypasses the trash and cannot be undone.**
> Only permanently deleted sessions are covered; caches that a trashed session or a fork from one might still reference are preserved.

## Restore from the trash

The **"Trash (restore)"** tab of the Clean up dialog lists deleted sessions, branches, and worktrees.

| Button | Action |
|---|---|
| **"Restore"** | Returns the item to its previous state. |
| **"Delete permanently"** | Permanently deletes the item and frees disk space. |
| **"Delete permanently: older than 30 days"** | Permanently deletes all items trashed more than 30 days ago. |

- The trash never empties automatically. Its disk usage is also visible under **⚙ Settings → "Machine"**.
- If a restore was interrupted part way, press **"Restore"** again to finish it. Until then, **"Delete permanently"** is blocked.

### When you delete a space

[Deleting a space](spaces.md#delete-a-space) goes through the trash as **"Space deleted (name)"**, showing the folder's size.

- **"Restore"** moves the folder back to `~/spaces` and unarchives its sessions. Restore is refused if an entry already exists at that folder name.
- **"Delete permanently"** removes the folder and all its files for good.

### When you delete a worktree

Deleting a worktree also goes through the trash.

- Immediately before deletion, the current commit, branch, and uncommitted changes (including untracked files) are recorded, and the recorded commit is protected from `git gc`.
- **"Restore"** recreates the worktree at the same path with those changes (all unstaged) and restores the archived sessions to the list.
- If the branch moved after deletion or another working copy has it checked out, the [Recreate working copy](stop-resume.md#folder-missing-cant-resume-and-the-row-will-not-open) dialog opens so you can restore it onto a new branch.
- Inside a deleted worktree, stopped AI sessions move to the archive and shell / SSM sessions move to the trash. Archived sessions cannot resume until the working copy is recreated.
- Deletion is aborted if the snapshot cannot be written (for example, disk full) or if the worktree contains an untracked nested git repository.

The following are not restored:

- Ignored files (such as build artifacts or `.env`)
- Which changes were staged (previously staged new files return as untracked files)

## Delete one job's working copies

Clean up surveys the entire workspace. To clear a single finished job (a parent worktree and the worktrees of child sessions it launched), right-click the working copy row and choose **"Delete the working copy"**. The same action is available in the context menu of a session in that worktree.

Nested copies shown under that row in the left pane are listed together, **archiving their sessions and deleting their working copies in one step**. Only local working copies are removed; commit history and remote branches remain.

- **Only rows that lose no work are pre-ticked** (merged into parent, no uncommitted changes, no active sessions). Rows with uncommitted or unmerged work, and rows whose Git or SVN status could not be read, start unticked so ticking them serves as confirmation.
- While the left pane is filtered, a working copy that does not match and only leads to a match starts unticked if it holds Auto-run or scheduled sessions. A copy shown only for a session started through a symlink starts unticked, unless you opened the menu on it.
- For rows with running sessions, tick **"Stop the running sessions first (N)"** to stop them before deleting (in-flight turns are interrupted).
- **"Delete the merged branches too (N)"** also removes throwaway `temp/…` branches (recoverable from the trash).
- Adding **"Delete the branch on the remote (origin) too"** deletes the branch on `origin` as well. **This action cannot be undone.**
- Branches not yet merged into the parent's history cannot be deleted here.
- Rows locked against deletion cannot be ticked; unlock them first.

## Lock something against deletion

Protect important conversations or active worktrees from being cleaned up or auto-archived.

- **Session**: Choose **"Lock against deletion"** in its ⋯ menu. The row shows the **"Locked against deletion (skipped by cleanup, and stays in this list)"** badge.
- **Working copy**: Right-click its row and choose **"Lock against deletion"**.

Locked items are skipped by cleanup and by automatic archiving of stopped sessions. Attempting to delete a working copy containing a locked session prompts you to unlock it first instead of silently skipping it. Choose **"Unlock (allow deletion)"** in the same menu to remove the lock.

## Troubleshooting

### A "Keep" row cannot be cleared

The row has a running session, uncommitted or unpushed changes, or a deletion lock. Stop a running session, commit uncommitted changes, push unpushed changes, or unlock a locked item depending on the reason, then survey again. To force deletion anyway, unlock any locked row first, then right-click the working copy row, choose **"Delete the working copy"**, and tick that row.

### A locked session blocks worktree deletion

A session inside the worktree is locked against deletion. Choose **"Unlock (allow deletion)"** in that session's ⋯ menu, then delete the worktree.

### Every working copy counts as locked

The file that records the locks on working copies, `~/.config/agent-fleet/locks.json`, cannot be read. Until it can, no working copy can be deleted, and locking or unlocking one fails with a message that names the file. The repository list shows no lock icon meanwhile. Repair the file, or remove it in a shell session; removing it clears every lock on a working copy, so set the ones you need again.

### "Delete permanently" is refused

A previous restore of that archive stopped partway through. Press **"Restore"** again to complete it before deleting permanently.

## Related

- [Stop and resume a session](stop-resume.md)
- [See your machine and its usage](../workspace/machine.md): free up disk space in home
