---
audience: "Anyone who wants to inspect the files a session modified"
source_of_truth: "The \"Changed files\" strip in the Console's chat view of a session (the mirror)"
---

# See what a session changed

English | [日本語](changes.ja.md)

View the list of files a session actually touched and jump directly to any file. Built from both the conversation and the repository, the list shows **what actually changed** rather than what the agent stated it would do, letting you review changes without reading the entire transcript.

## Open the list

| Location | Behavior |
|---|---|
| **"Changed files"** strip under the conversation header | Click the heading to expand or collapse. State is remembered per session. |
| **Ctrl+P** (**⌘P** on macOS), then **Tab** to **"Changed files"** | Search the same list of changed files interactively. |

- When expanded, a sort toggle beside the heading switches between **"Most recent"** and **"By path"**.
- The adjacent **"Open source control"** button opens source control for the working copy.

## Status badges

Each entry displays a badge indicating the file's status.

![The "Changed files" strip, opened. Right of the heading are the "Most recent" sort and the source-control button; five files are listed with the badges Unstaged, Staged, Untracked, Committed and No diff](../../assets/conv-files-en-light.webp)

| File location | Badge |
|---|---|
| Inside the working copy | **Untracked**, **Unstaged**, **Staged**, **Committed**, or **No diff** |
| Session scratch folder | **Session scratch** (deleted with the session) |
| Agent's own memory folder | **Claude memory**, **Codex memory** (or **Agent's own memory** for other kinds); opens read-only |
| Anywhere else | **Outside working copy** |

- Memory badges refer to each agent kind's built-in memory files, not Agent Fleet's [agent memory](../memory/overview.md).
- A file in another working copy shows that working copy's name and is not part of this session's working-copy diff.
- Files edited only by a subagent carry an indicator marking that fact.

## Files changed by a shell command

For Codex sessions in Managed execution, the list also includes files that a shell command, a script or a generator changed, even when the agent never named them and even when it committed them in the same turn. Agent Fleet finds them by comparing the working copy before and after each turn.

- These files carry a comparison icon in the list. In the conversation they appear below the answer, after **"Also changed in the working copy during this turn (may include other edits)"**.
- **The comparison covers the whole working copy, not only the agent.** If you or another session edit a file there while the turn runs, that file can appear too. Start sessions in their own worktree to keep them apart.
- Files that only a pull, merge or rebase brought in are not listed. Neither are ignored files, files in submodules, and edits undone before the turn ended.
- **"Some changed files may be missing from this list"** appears when a turn changed too many files to list, or when Git could not tell which commits the turn made.
- A turn that was not compared shows only the files the agent named. This applies to turns from before this feature, to a folder that is not a Git repository, to a working copy too large to compare quickly, and to a turn whose end was not observed. A forked session does not take over the comparisons of the session it came from.

## Related

- [Reply to a session](reply.md): using the chat view
- [Save a conversation as Markdown](export.md): export the conversation including edit diffs
