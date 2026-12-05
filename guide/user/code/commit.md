---
audience: "users who want to review agent changes and commit them manually"
source_of_truth: "the Console's commit graph and Changes pane"
---

# Commit in the commit graph

English | [日本語](commit.ja.md)

Inspect commit history and diffs in the commit graph, and stage and commit files from the **Changes** pane without opening a terminal.

## Open the commit graph

Right-click a repository entry and select **Open commit graph**.

- Ctrl+click (⌘+click on macOS) or middle-click the entry to open it in a new pane.
- A regular click expands or collapses the sessions and worktrees beneath it.

The top bar shows the current branch and the following controls (collapsed under **⋯** when narrow):

| Button | Action |
|---|---|
| Changes | Opens the **Changes** pane for staging and committing in a separate pane. |
| fetch | Fetches remote updates (`git fetch --prune`). |
| Fast-Forward | Fast-forwards the current branch to its upstream (`pull --ff-only`). |
| Refresh | Refreshes the graph view. |

- Click the branch name to open **Switch branch**, which supports filtering and lists branches by most recent commit.
- If `.gitmodules` exists, the top bar selector lists submodules. Select a fetched submodule to inspect its commit graph; unfetched submodules appear as `(not fetched)` and cannot be selected.

## Stage and commit changes

1. Click **Changes** to open the `{repository name} — Changes` pane listing modified files.
2. Hover over each file and click **Stage** or **Unstage**.
3. Enter a message under **Commit message**. Select **Stage all tracked (-a)** to include all tracked modified files.
4. Click **Commit**.

![The "webshop — Changes" pane: two staged files (M) and three unstaged ones, the commit message "Add checkout input validation", "Stage all tracked (-a)", the "Commit" button, and the commit author below](../../assets/code-changes-en-light.webp)

- The **Stage** and **Unstage** buttons appear on hover.
- Tracked files also offer **Discard changes**, which prompts for confirmation and permanently removes uncommitted changes.
- Attempting to commit with an empty message displays `A commit message is required`.

### Change the commit author

The **Changes** pane displays the active commit author. Click it to open **Change committer (override for this repo)** and set a name and email specific to that repository.

- Author identity resolves in this order: `"Repo override"` → `"Provider default"` → `"Global default"`.
- Click **Clear** to revert to the provider default.
- Provider and global defaults are configured under **⚙ Settings → Git hosting** ([Connect a Git service](connect-git.md#choose-the-commit-author)).

## Read the history and diffs

Click a commit in the graph to view its modified files and diffs.

- Diffs collapse per file. Use **Expand all**, **Collapse all**, and **Wrap** to adjust display.
- Right-click a commit for the following actions:

| Item | Action |
|---|---|
| Show details | Opens the diff for that commit. |
| Start work on {branch}… | Starts work in a dedicated worktree for that branch. |
| Switch branch: {branch} | Switches the current working directory to that branch. |
| Switch to remote branch: {branch} | Switches to the remote branch. |
| Check out (detached HEAD) | Checks out that commit in detached HEAD state. |
| New branch from this commit… | Creates and switches to a new branch at that commit. |

- Branches checked out in another working directory display `{branch} is in use by {folder}; open it`, which switches to that working directory.

## Troubleshooting

### "Check out commit" fails

Checkout can fail when uncommitted changes are present. Commit or discard those changes first.

## Related

- [Launch a session from a repository](launch-from-repo.md): additional right-click menu items and entry badges
- [Connect a Git service](connect-git.md): pushing and commit author defaults
