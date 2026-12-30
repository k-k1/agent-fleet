---
audience: "Members who hand an agent work without a repository (drafting, summaries, research)"
source_of_truth: "The Console's Start screen (Start in a space) and the Spaces section of the Sessions view"
---

# Start work in a space

English | [日本語](spaces.ja.md)

A **space** is a dedicated folder under `~/spaces` for work that has no repository, such as drafting documents, summarizing spreadsheets, or conducting research. Files created by the agent stay inside the space without cluttering your home folder, and survive workspace recreation because Recreate deletes only `~/repos` ([Recreate the workspace](../workspace/recreate.md#data-retention)).

## Start in a new space

1. Press **"＋ Start"** on the workspace action bar and open **"Start in a space"** (expanded by default on first visit). Once the Sessions view shows a **Spaces** section, its **＋** ("Start in a new space") opens the same screen there directly.
2. Describe the task under **"What would you like done?"** (this text is sent as the first prompt). Paste, drag and drop, or attach files with **＋**.
3. Under **"Place"**, **"New space"** is selected. Enter an optional display name (if omitted, the folder name is shown).
4. **"Details"** remains collapsed with a summary of the selected agent, model, and options. Expand it only to change the agent, model route, model, execution method, reasoning effort, start mode, or tool permissions (no branch field exists because a space is not a repository).
5. Press the launch button (or press `Ctrl+Enter` inside the box, or `Enter` depending on your send-key preference). If files are attached, select an agent that supports attachments or remove the files first.

The session opens in the chat view. The launch button includes `· ‹model›` only when a model name is displayed:

| Screen width | New space | Existing space |
|---|---|---|
| Standard | **"Start in a new space with ‹agent›"** | **"Start in this space with ‹agent›"** |
| Narrow | **"Start · ‹agent›"** (full place label in tooltip) | **"Start · ‹agent›"** (full place label in tooltip) |

Behavior after launch depends on the agent:

| Agent | Behavior in a space |
|---|---|
| Kinds supporting Managed | Starts Managed regardless of your usual default; switchable under **"Details"**. |
| Claude | Runs in Terminal (CLI) only; the pane opens in chat view with one-click switching to the terminal. |

## Start in a space you used before

To continue multi-day work in an existing space, open **"Place"** and select a previous space instead of **"New space"** (otherwise each launch creates a new space).

- **"Recent"** lists the five spaces where you most recently started a session (spaces without sessions are ordered by creation time).
- **"All spaces"** lists older spaces.
- Selecting an existing space hides the name field (names are set at creation) and switches the existing-space label on the button in standard width or in the tooltip on narrow screens. The agent starts in that folder with access to files left by previous sessions.

### Concurrent-session protection

A space with an active AI session is marked **Running**. Because spaces have no branches to isolate concurrent edits, the following checks apply:

- **Console launch**: Displays the running session's name and asks you to confirm **"Start in a new space"** (default) or **"Start here anyway"**.
- **API launch**: Regular AI session launches specifying `space.folder` enforce the same rule and are refused by the Agent unless `space.allow_busy` is set.
- **Child sessions**: Child sessions launched by another session follow child-session sharing rules (`space.allow_busy` does not override them).
- **Shells**: Open shells in a space do not count as busy, and starting a new shell never prompts.
- **In-flight starts and start folders**: Sessions currently starting count as running, so two simultaneous launches to the same space trigger the same prompt or refusal on the second launch. Any `subdir` start folder must stay inside the space; symlinks leading outside are refused.

## Rename a space

In the **Spaces** section of the Sessions view, right-click a space row (on a touch screen, long-press it; on a keyboard, press the Menu key or Shift+F10), choose **"Rename this space"**, enter the new name, and click **"Save"**. Saving an empty name reverts to the folder name.

- Renaming updates only the Console display name; the folder path, files, and sessions remain unchanged.
- A space appears in the Sessions view only while it contains at least one session or shell; deleting the last one hides the row while keeping the space and files on disk.
- To rename a space with no remaining sessions, open **"Place"** on the Start screen (press **"All spaces"** if not listed under **"Recent"**) and click the pencil icon beside the space.

## Delete a space

In the **Spaces** section of the Sessions view, open the same menu on the space row and choose **"Delete this space"** (for spaces with no row, use the trash icon beside the space under **"Place"** on the Start screen). The confirmation dialog lists everything that will move: the folder and all files move to the trash, while sessions move just like [deleting a working copy](cleanup.md#delete-one-jobs-working-copies) (stopped AI sessions to the archive, shells and SSM sessions to the trash).

- **Running or deletion-locked sessions block deletion.** The dialog lists blocking sessions and disables the delete button until you stop or unlock them.
- **Folders of child sessions inside the space move with it.** If a [child session was given a folder inside this space](../fleet/child-sessions.md#give-a-child-a-folder-inside-the-parents-space), its folder and the child session move too. The dialog names the folders the listed sessions work in, and restoring brings them back together.
- **Files are not permanently deleted immediately.** The folder moves to the trash with contents and modification times intact. Choose **Clean up → "Trash (restore)" → "Restore"** to restore the folder under its original name in `~/spaces` and return its archived AI sessions to the session list, where you can resume them.
- Shell and SSM sessions appear as separate entries in the trash and restore individually. Shell scrollback moves to the trash and restores only when terminal history retention is enabled on the workspace and within the retention period.
- Restore is refused if an entry already exists at that folder name under `~/spaces`; move or delete the conflicting entry first.
- **"Delete permanently"** on the trash entry removes the folder and all files for good (displayed size is the folder size; `"or more"` indicates the measurement cap was reached so the shown size is a lower bound; shell scrollback stays archived until the entry is deleted). The trash never empties automatically and continues using disk space until then.
- Trash and `~/spaces` must reside on the same filesystem (always true inside a workspace); otherwise nothing is deleted and the dialog explains why.

Deleting an individual session never deletes its space. A nested child space (created by a [child session](../fleet/child-sessions.md#when-the-parent-runs-in-a-space)) is also independent and survives deleting its parent space; delete it from its own row.

## Files you attach

Files attached to a space session are copied into the space's `attachments` folder under their original names (duplicates become `report-2.pdf`, etc.).

- Later sessions in the same space can also access those copied files.
- The first prompt still points the agent at the upload path itself.
- If a file cannot be copied into the space, it is skipped from attachment and named at launch.

## Persistence and protections

- **Folder names never change.** Sessions and conversation logs are bound to the folder path, so the folder is never renamed or moved; only the display label changes via [Rename a space](#rename-a-space).
- **Deleting a session preserves the space.** Removing a single session leaves the space and its files intact; deleting the space moves its sessions together and restores them together.
- **The file browser blocks deleting or renaming spaces.** Operations on `~/spaces`, any space folder, or `.af-space.json` (hidden from the file tree) are refused with a pointer to [Delete a space](#delete-a-space), while files inside a space can be changed freely.
  - If `~/spaces` is symlinked elsewhere inside home, parent directories above the real target are protected as well.
- **Deleted `.af-space.json` files are restored automatically.** If removed externally for a space the workspace created or listed, the workspace rewrites it with the space's name (when the filesystem exposes folder creation times, unlike some EFS setups; replacing the folder does not qualify).
- **Clean home removes spaces** along with the rest of your home directory.

> [!NOTE]
> Sessions in a space have no agent memory or repository skills, and the Start box does not offer prompt templates.

## Troubleshooting

### "This workspace's Agent is too old to start in a space"

The workspace is running an outdated Agent that would launch the session in home instead. Stop and start the workspace to pick up the latest image ([Pick up a new image](../workspace/recreate.md#start-from-the-latest-image)). Until then, launch in a repository or use **"Other" → "Launch an agent in home"**.

### "This space no longer exists"

The selected space was deleted after the list was fetched. Launch is halted so nothing runs elsewhere, while your text and attachments remain in the form. Pick another place or **"New space"**.

### "Could not check whether this workspace can start in a space"

The workspace did not respond, typically because it is still starting up. Wait briefly and press **"Check again"**.

## Related

- [Start a session](start.md): the Start screen and Start working dialog
- [Find your shells and SSM sessions](terminals.md): shells opened in a space
