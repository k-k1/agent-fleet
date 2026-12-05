---
audience: "Anyone running multiple concurrent tasks in the same repository"
source_of_truth: "Location in the Console's Start working dialog"
search_keywords: "worktree, git worktree, working copy, parallel work, separate branch"
---

# Work in parallel with worktrees

English | [日本語](worktrees.ja.md)

Giving each session its own Git worktree (an isolated working copy) allows multiple agents to work in the same repository simultaneously without conflicting edits. Configure the working location and branch under **Location** in the **Start working** dialog (Agent Fleet creates the worktree automatically).

## Choose the location

The **Location** row in **Start working** summarizes where the session will start; press **"Change"** to expand options.

![Location opened: the "New worktree" / "Directly in this copy" switch, the working folder with Browse, the "New branch" / "Existing branch" switch, and the Base branch and Branch name (optional) fields](../../assets/sessions-location-en-light.webp)

| Choice | Behavior |
|---|---|
| **"New worktree"** (default) | Creates a dedicated worktree for this session; isolated from branch switches in other sessions. |
| **"Directly in this copy"** | Starts in the currently selected working copy on its current branch. |

## Choose the branch

With **"New worktree"** selected, choose under **"Branch"** whether to cut a new branch or check out an existing one.

| Choice | Inputs | Behavior |
|---|---|---|
| **"New branch"** | Base branch, optional branch name | Cuts a new branch from the base (if left empty, starts with a temporary `temp/…` name). |
| **"Existing branch"** | Branch to use | Checks out the selected branch in a new worktree and pulls remote updates if reachable before starting. |

Once an existing branch is checked out, the session can start even if the remote is unreachable or local and remote branches have diverged.

- The worktree's folder name is derived automatically from the branch name.
- Sessions started with a temporary name (`temp/…`) can be renamed later via **"Rename the branch"** in the session's ⋯ menu ([Start a session](start.md#rename-a-session-or-its-branch)).
- If the repository has branch naming rules (such as git-flow), the branch name and base branch prefill accordingly; non-conforming names show a warning only and remain usable.

### The base follows origin's tip

New branches are cut from the tip of the matching base branch on `origin`, so starting from an older local clone does not branch off stale commits.

- Only the new worktree is updated; the original working copy remains untouched.
- If your local base branch is ahead of `origin`, has diverged, or `origin` has no branch of that name, the branch is cut from your local base branch.

### When a new worktree cannot be made

In these cases, **New worktree** is unavailable and the session launches directly in the selected working copy (noted in the dialog):

| Case | Resolution |
|---|---|
| Launched from an existing worktree row | Create new worktrees from the base repository row instead. |
| Subversion working copy | Starts directly in that working copy. |
| Repository with no commits yet | Becomes selectable after the first commit. |

## Launch inside a folder of the repository

For monorepo tasks touching only a subdirectory such as `console/` or `apps/web`, restrict the agent's starting directory via **"Working folder"** under Location.

- Type a relative path directly or select one with **"Browse"** (leave empty for the repository root).
- When combined with **New worktree**, the same relative path is resolved **inside the new worktree**.
- If that folder does not exist on the target branch, launch is refused and nothing is created.
- The last starting folder used for that repository is remembered and prefilled on future launches.

Even when started in a subfolder, the session belongs to its working copy, sits under the same repository in the left pane, and follows normal branch switching and cleanup behavior.

## Troubleshooting

### "A local branch named … already exists"

Choose a different branch name.

### "A remote branch named … exists"

That branch name was used previously. Pick a different name or press **"Work on that existing branch"** to start on the existing branch.

### "Branch … is in use by working copy …"

Git does not allow the same branch to be checked out in two working copies simultaneously. Pick another branch or launch from that working copy's row.

## Related

- [Start a session](start.md): overall Start and Start working flow
- [Clone a repository](../code/clone.md): adding working copies and switching branches
- [Clear away finished sessions](cleanup.md): removing finished worktrees
