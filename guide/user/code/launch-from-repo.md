---
audience: "users launching agent sessions in a cloned repository"
source_of_truth: "repository entries in Repositories in the Sessions view, and the \"Start working\" screen"
---

# Launch a session from a repository

English | [日本語](launch-from-repo.ja.md)

Launch a session directly from an entry under **Repositories** in the Sessions view. Status badges on each entry also show uncommitted work, unpushed commits, and divergence from the parent branch.

## Launch

1. Click **Launch** on a repository entry to open **Start working**.
2. Enter the first prompt, then review the agent, model route, and model in the bar below. The agent and route appear as chips; the model appears as a row of buttons (aliases, recent models, and **+N**) for agents with a fixed model list on standard routes, a searchable picker for agents with a live model catalog, or a Bedrock model ID field for Bedrock routes such as Claude Code on Bedrock ([Run with](../sessions/start.md#run-with)).
3. Review **Location** and **Details** (reasoning effort, start mode, permission checks, and related options). Each shows a summary; click **Change** to expand. Fold states persist from your last launch, except **Details** expands automatically if the budget amount is invalid.
4. Click the launch button, which displays the target configuration (for example, **Start in a worktree with Claude Code · Opus**).

- Routes other than the plain default (including routes saved as your default in Settings) appear in an accent color. See [Run with](../sessions/start.md#run-with) for details on the selector bar.
- The default location is an isolated **New worktree**. For details on location options, base branches, and branch naming, see [Work in parallel with worktrees](../sessions/worktrees.md).
- Selecting an agent kind or shell from the **▾** menu next to **Launch** starts a session immediately without opening the dialog or passing an initial prompt.
- Ctrl+click or middle-click an item in the **▾** menu to launch it in a new pane.

## Use first-prompt templates

Click **Templates** above the first prompt field to open a searchable template list.

| Group | Contents |
|---|---|
| My templates | Personal templates. Click **New template** to create one, and **Edit** or **Delete** to update or remove it. |
| This repository (`.agent-fleet/launch-prompts.md`) | Read-only entries parsed from each `## heading` in that committed file, shared with everyone who clones the repository. |
| History | Recent first prompts launched in this repository (up to 8 entries). Click **Delete** to remove one or **Save as template** to keep it. |

- Type to filter, press **↑ / ↓** to select, **Enter** to insert, and **Esc** to close.
- The full text of the selected entry appears in the side preview. On phones, the first tap previews and **Insert** inserts it.
- `{{repo}}`, `{{branch}}`, and `{{path}}` expand to the values of the entry you launch from.
- If the prompt field already contains text, a prompt asks whether to **Insert at cursor** or **Replace all**.

Each template stores a name, prompt text, and **Show in** (**Every repository** or the current repository only).

- Personal templates and launch history sync with your user settings across browsers and devices.
- Templates are capped at 40 entries, 16 KB total, and 8 KB per entry.
- Prompts larger than 3 KB remain in local browser history only.
- Repository `.claude` commands and skills can be invoked from the skill button (**/**) next to **Templates**.

## Entry badges

![The Repositories list in the Sessions view. webshop shows "Uncommitted" and "↑2", platform-infra "↓1 FF ok", the worktree feat/checkout-validation "Uncommitted" and "diverged 3↕2 · no FF", and the rows show running-session counts "●1" and "●2"](../../assets/code-repo-rows-en-light.webp)

| Badge | Meaning |
|---|---|
| Uncommitted | Uncommitted changes exist in the working directory. |
| ↑N | N commits ahead of `origin` (unpushed). |
| ↓N FF ok | `origin` is N commits ahead and can be fast-forwarded cleanly. |
| ↑N ↓N needs merge | Diverged from `origin`; a merge or rebase is required. |
| = parent | The worktree is at the same commit as its parent. |
| unmerged N | The worktree has N commits not yet present in the parent. |
| parent +N · FF ok | The parent is N commits ahead and can be fast-forwarded into the worktree. |
| diverged N↕M · no FF | Both the worktree and parent have unique commits; a merge or rebase is required. |
| n/a | Commit relationship cannot be determined (for example, detached HEAD or no commits yet). |

- `↑` and `↓` compare against `origin`. Worktree badges referencing `parent` compare against the parent working directory's branch.
- `parent` refers to the upstream of the parent working directory's branch (such as `origin/develop`), or the parent working directory's `HEAD` if no upstream is configured.
- A pull request merged on GitHub is reflected after the next automatic fetch (every 10 minutes), without fast-forwarding the parent working directory.
- Unpushed commits in the parent working directory are excluded from comparison.
- Hover over a badge to see the comparison target and per-side commit counts.

Numbers on the right side of each entry indicate the following:

| Indicator | Meaning |
|---|---|
| `●N` | Number of running sessions. |
| Plain number | Number of stopped sessions. |
| Colored number | Pane number displaying this repository's commit graph. |

- Collapsed repositories include sessions from their child worktrees in the counts.
- For all icons, see [Icons, badges and menus](../../ref/console-ui.md).

## Right-click menu

Right-click a repository entry to open its action menu. Available items depend on repository state and entry type.

![A worktree row's right-click menu, from "Open commit graph" through "Launch Shell", "Start an image studio", "Stop the sessions below (1)" and "Lock against deletion" to "Delete the working copy"](../../assets/code-repo-menu-en-light.webp)

| Item | Action |
|---|---|
| Open commit graph, Open the folder, Commit changes | Opens the views described in [Commit in the commit graph](commit.md). |
| Switch branch, Copy the branch name, Copy the directory name | Switches branches or copies the branch/directory name to the clipboard. |
| Fast-Forward | Fast-forwards to upstream. On a worktree, this becomes **Fast-forward from origin/develop** (or **Fast-forward from parent** when no upstream exists). |
| Initialize Git Flow | Opens [Initialize Git Flow](git-flow.md). Shown on the base working directory only. |
| Project settings… | Inspects MCP definitions committed to the repository ([Add an MCP server to your sessions](../integrations/mcp-servers.md#which-agents-get-it)). |
| Skills… | Inspects skills provided to each agent by the repository ([Bring your Claude Code setup](../agents/bring-claude-setup.md#check-your-skills)). |
| Share… | Shares sessions from this working directory with other members ([Share a conversation](../team/share.md)). |
| Launch Shell | Opens a shell session in that working directory. |
| Start an image studio | Starts an image studio in that working directory ([Finish an image in the studio](../images/studio.md)). Shown only while the workspace is running and image generation is available. |
| Working sets | Assigns the entry to a working set ([Narrow the view with working sets](../fleet/working-sets.md)). |
| Stop the sessions below | Stops all sessions running in that working directory and its child worktrees ([Stop and resume a session](../sessions/stop-resume.md#stop-every-session-in-one-working-copy)). |
| Archive all stopped sessions | Archives all stopped sessions in that working directory together. |
| Archived sessions of this working copy | Opens the archive list filtered to that working directory. |
| Lock against deletion, Unlock (allow deletion) | Protects the working directory from automatic cleanup and prevents deletion. A lock icon appears and **Delete the working copy** stays disabled until unlocked ([Clear away finished sessions](../sessions/cleanup.md#lock-something-against-deletion)). |
| Delete the working copy | Deletes the working copy ([Clear away finished sessions](../sessions/cleanup.md#delete-one-jobs-working-copies)). |

- **Stop the sessions below** and **Archive all stopped sessions** appear with counts only when matching sessions exist.

## Troubleshooting

### A pull request was merged, but the badge still says "unmerged"

Squash merges do not preserve commit ancestry, so a branch squash-merged on the remote host does not become `= parent` or `parent +N · FF ok`.

### "Launch" cannot be pressed

Either the workspace is stopped or no agent is available. Hover over the button to see the reason.

## Related

- [Clone a repository](clone.md)
- [Commit in the commit graph](commit.md)
- [Initialize Git Flow](git-flow.md)
