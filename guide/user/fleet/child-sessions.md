---
audience: "anyone who wants one session to split work across other sessions"
source_of_truth: "The Console's Settings > Sessions, and the af tool create_session"
---

# Start child sessions from a session

English | [日本語](child-sessions.ja.md)

When enabled, a running session can start another session, delegate a task to it, and manage its lifecycle. The launched session is called a **child session**. Use child sessions for long-running side tasks, work in another repository, or tasks suited to a different agent kind.

## Overview

| User action | Agent action |
|---|---|
| Enable "Starting sessions from sessions" in Settings. | Sessions started afterward can launch child sessions. |
| Ask to delegate work (e.g., "have a codex session write the tests in parallel"), or let the parent decide. | Starts a child session in a new worktree and informs you of the purpose. |
| Answer the child's question, permission, and plan cards. | The child sends one result message to its parent when finished. |
| Delete or archive unneeded child sessions; the parent can archive the ones that finished. | Before its final turn, the parent lists any remaining child sessions and their state. |

To send a short note between existing sessions without delegating a full task, see [Let sessions message each other](messages.md).

## Enable child sessions

1. Open **⚙ Settings → Sessions**.
2. Turn on **Starting sessions from sessions**.
3. Under it, set **Children per session** to control how many active children one parent session can have at a time.

![Settings > Sessions: Messages between sessions, Starting sessions from sessions and Tell sessions about their PR's feedback on, Children per session at 3](../../assets/fleet-settings-en-light.webp)

- This setting is off by default. Turning it on applies **starting with the next session launched**; already running sessions keep their previous behavior until restarted.
- **Children per session** accepts values from 1 to 10 (default: 3). The limit is counted per parent session, so two parent sessions can each maintain up to that many children.
- For a child session's final result message to reach its parent automatically, also turn on **Messages between sessions**.

## Start a child session

A parent session can start a child automatically when it determines a task can be split, or when explicitly instructed:

> Have a codex session write the tests in parallel

> Have a session of another agent do this review, with effort set to high

| Option | Rule |
|---|---|
| Agent | Any kind except `shell` and `ssm`. For example, a `claude` session can start a `codex` child. |
| Model | Any model not excluded in hidden models. |
| Effort | Chosen by the parent. When a model is specified, the effort level is chosen from that model's supported values. |
| Permission mode | Cannot be chosen by the parent; follows the per-kind default in **Settings → Agents**. |
| Working directory | A new Git worktree, or a new space if the parent runs in a space. A directory in use by another session cannot be assigned, except the parent's own directory or a child's directory when explicitly requested. |

To check which agent kinds support starting children, see the "Starts child sessions and messages other sessions" row in the [Agents reference](../../ref/agents.md).

### When the parent runs in a space

A space is a folder without a Git repository, so a Git worktree cannot be created from it. If a parent running in a space starts a child without specifying a working directory, the child starts in a new space of its own so two sessions never share a folder by default.

- To start a child in an existing space, the parent passes its folder name (`space` argument). A space that does not exist or is being deleted is rejected, as in the Console.
- A space where another session is running is rejected, just like any other working directory in use.
- Requesting a worktree from a space is rejected with an error naming the `space` argument.
- In the **Spaces** section of the Sessions view, the child's space is nested under the parent's space with a family color line (just as a child worktree appears under its parent's directory). If the parent's space is hidden by a search or a working set, or deleted, the child's space appears at the top level.
- Nesting is display-only: the folders remain side by side under `~/spaces`, and renaming or deleting the parent's space leaves the child's space intact.

### Give a child a folder inside the parent's space

To keep a child's files together with the parent's, ask the parent to start the child in a folder inside its own space (for example, "start a child for the research in a `research` folder of this space"). The parent passes the folder name (`space_subdir` argument). This happens only on request; the default remains a separate space.

- The folder is always newly created. A name that already exists in the space is refused, so a child never starts on top of existing files.
- The parent must be running in that space, and several children can each have their own folder at the same time.
- **The parent can read and change the child's files.** The child is told to work only in its own folder, but nothing technically prevents it from reaching the rest of the space. Use separate spaces when the work must be kept apart.
- The child belongs to the parent's space: it appears in that space's group, and the space counts as **Running** while the child runs.
- **Deleting the parent's space also moves the child's folder and session** ([Delete a space](../sessions/spaces.md#delete-a-space)). Deleting only the child session keeps its folder and files.
- If the child's folder is deleted or renamed, the child cannot be started or resumed until the folder is back; it is not started in the parent's folder instead.

### Share the parent's working directory with a child

A child can start in the parent's own working directory only when the parent requests it explicitly.

- Parent and child share one checkout, Git index, and branch.
- The child is instructed not to switch branches, not to use `git stash`, and to commit by explicit file path.
- This is allowed only while the parent is running and the working directory path contains no symlinks; otherwise, the request is rejected.

### Start a child in another child's working directory

A parent can start a child in the working directory of another child it created—for example, launching a reviewer in the implementer child's worktree so it can inspect unpushed commits without creating a second worktree.

- The target child may be running or stopped (not archived). It must have been started at the root of a repository, worktree, or space, in a symlink-free path whose worktree still exists.
- Multiple children of the same parent can share that directory this way; the new child is given the names of all sibling children present there.
- The request is rejected if any other session is running in that working directory or a subdirectory (including one of the parent's own children started via a symlink), or if Agent Fleet cannot determine which sessions are running.
- The new child is told which session shares the directory and that a stopped session may be resumed there.
- The original child receives a notice from Agent Fleet naming the parent and new child, along with rules not to switch branches, stash, or rewrite commits. This notice is delivered when the child becomes idle (or on next run if stopped; it does not start a stopped child).
- The new child counts toward the parent's **Children per session** limit.

## Monitor child sessions

- Child sessions appear in the left pane, the sessions overview, and the fleet graph alongside regular sessions:
  - In the left pane, the child's worktree sits under the parent's working directory.
  - In the sessions overview, the child's card appears directly beneath the parent's and can be collapsed from it.
  - In the fleet graph, the child's lane is drawn under the parent's, with launch and report arrows.
- The child's initial prompt carries a **Started by ‹parent›** badge to distinguish it from user-typed prompts.
- A child retains its parent relationship even after being forked or recreated.

## Permissions and capabilities

| Role | Allowed | Not allowed |
|---|---|---|
| Parent | List its own children, read recent output, stop immediately, schedule an end-of-turn stop, resume a stopped child, rename a child, archive a finished child | Add prompts to a child, answer question/plan/permission cards for the user, delete a child or restore an archived one |
| Child | Execute the task delegated by the parent; [in a project](#three-levels-in-a-project), a repository session starts workers | Start its own child sessions (grandchildren), except as that repository session |
| User | All actions, including deleting and archiving children | — |

- An instruction passed to a child **never replaces user approval**. When a permission prompt or user-only decision occurs, the child pauses and waits for the user.
- Commands quoted inside a child's prompt are treated as plain text; the child does not modify settings or instruction files on their basis.
- A child waiting on a question or approval is not stopped by a scheduled end-of-turn stop.
- If you rename a child session, your name is preserved and the parent can no longer rename it.
- To send follow-up work to a child, the parent sends a message ([Let sessions message each other](messages.md)).
- For sessions it did not start, a parent can only send messages and read output.

## Notifications to the parent

- **Single result message**: A child is asked to send one completion message to its parent when done, without progress updates. If **Messages between sessions** is off, the message is not delivered and the parent checks the child's state and output directly.
- **Stalled-tree notice**: When a running parent and all its live children remain idle for 15 minutes with no background tasks or in-flight messages, the parent receives one notice naming the idle children so it can check for deadlocks. The message carries the **Stalled-tree notice** badge.
- **Missing-tools notice** (Managed Codex children): If a child's Agent Fleet tools fail to initialize, the child cannot message its parent. The Agent attempts once to notify the parent immediately and the child once its first turn starts (unless stopped, awaiting input, or scheduled to stop). The parent reads the child's output directly, and the message carries the **Missing tools** badge.

### Stalled-tree notice details

- Only child sessions started by a session are counted; sessions started from a handoff proposal are excluded.
- Waiting on a question, plan, permission request, or usage-limit reset does not count as idle.
- Only one notice is sent per idle period; another notice is sent only after at least one child changes state.
- Changing the 15-minute threshold or disabling the notice is a deployment-level setting.

## Cleanup and resource usage

- **Child sessions continue running after the parent ends.** Because the parent is instructed to list remaining children and their states before its final turn, check that list when a parent finishes.
- A parent session started by [memo auto-run](../chat/memo-auto-run.md) behaves like any other parent: the auto-run stays open while its children work, and all children are stopped when the run ends.
- Only the user can delete a child session. Deleting or archiving frees that count toward **Children per session**.
- Stopping a child alone does not free the count. It is freed only when deleted, manually archived, or automatically archived after the retention period ([Stop and resume a session](../sessions/stop-resume.md#leave-a-session-stopped)).
- **The parent can archive a child it started** once that child has finished ([below](#a-parent-archives-a-finished-child)).
- Each child is an independent agent process that consumes workspace memory and counts against your usage allowance for that agent.
- In **Settings → Agent usage**, child session consumption is reported separately under **Started by a session** and is not rolled into the parent's totals.

## Three levels in a project

Outside projects a session you started may have children, and they start none. A [project](../sessions/projects.md) has one level more, and the depth is fixed:

| Level | Does |
|---|---|
| Coordinator | Settles the work across repositories: order, dependencies, the overall report |
| Repository session | A session the coordinator started into the project. It looks after one repository and may start sessions |
| Worker | A session a repository session started. It implements, reviews or checks, and starts none |

- The session list and the project pane label a repository session, and each worker with the repository session it works under.
- A repository session has the same **Children per session** limit as any session; its workers take none of the coordinator's slots.
- Each level steers, stops and archives only what it started. The coordinator sees its workers' states in its child list.
- A repository session with children that are not archived cannot be archived by the coordinator: cleaning up goes from the bottom.
- The [cap on starts](#a-parent-archives-a-finished-child) counts the whole tree. Write to the coordinator to count again; a message to another session of the tree does not. With no coordinator, start one from the project and write to it.
- A worker that runs in a repository of the project belongs to the project, and a pause reaches it.
- A fork or a moved copy of a repository session or a worker starts nothing, and a recreated repository session stays one. Without the coordinator's record (you deleted it) a repository session starts no more.
- After you replace the coordinator, the repository sessions keep starting workers. The new coordinator did not start them, so it cannot steer or archive them; their starts count on the new one, which takes over the count.

## A parent archives a finished child

A parent frees a slot without you by archiving a child it started. The conversation, the working copy and the branch are kept. The parent cannot restore it; you can, from the archived sessions, where the row says which session archived it.

The parent stops the child first. The Agent refuses while the child:

- is running, or is not known to have finished its last turn;
- waits for you (a question, a plan, a permission, a handoff you have not taken) or has input queued;
- is locked against deletion, has sessions of its own that are not archived, or is a project's coordinator;
- was restored by you after its parent archived it.

A Managed child (a `codex` reviewer, for example) has no process of its own to look at. It counts as finished when it was stopped while idle after an ended turn; one stopped in the middle of a turn, or before this version of the Agent, stays yours to archive.

**Restoring** a child makes it count toward **Children per session** again, even when that puts the parent over the limit; the parent then starts no more until the count is below it.

**A cap on starts.** A parent may start at most 30 sessions since you last wrote to it yourself. Archiving does not lower the count, and it is kept across a restart, a fork and a recreate. Your own message to the parent (in the Console, or through a connected chat) starts it again; messages from other sessions, watches, `/mcp`, queues and schedules do not.

## Related

- [Let sessions message each other](messages.md)
- [See how sessions relate over time](graph.md)
- [Hand work to the Fleet Operator](operator.md): start and direct sessions from chat
- [Agents reference](../../ref/agents.md)
