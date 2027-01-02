---
audience: "Members whose work spans several repositories"
source_of_truth: "The Console's Projects dialog (Start > Start from a project) and the message box of a session"
---

# Give sessions shared instructions with a project

English | [日本語](projects.ja.md)

A **project** is one piece of work: instructions you write once, and the repositories the work needs. A session you start from it with a first task (not a slash command) gets both, so you do not repeat "the API is in this repository, its client in that one, change the API first" in every first prompt.

## Project, working set or space

| | What it holds | What it changes |
|---|---|---|
| **Project** | Instructions and a list of repositories | What a session started from it is told, and which memories it can use |
| [**Working set**](../fleet/working-sets.md) | Repositories, conversations, sessions and schedules | Only what the Console shows |
| [**Space**](spaces.md) | A folder of its own for work without a repository | Where a session works |

They do not depend on each other. You start a session of a project in one repository of the list, usually in a worktree.

## Create a project

1. Press **"＋ Start"** on the workspace action bar, and choose **"Start from a project"**.
2. Press **"New project"** and enter a **Name**.
3. Write the **Instructions** (up to 16 KiB): what the repositories are to each other, the order to change them in, how to check the result.
4. Under **Repositories**, pick the ones the work needs, and save.

The list tells sessions where things are. It does not limit what they can reach.

## Start a session from it

1. In **Projects**, press the start button of the repository the session should work in.
2. Write the first task, attach files if you need them, and launch as [in any repository](../code/launch-from-repo.md).

The session gets the project's name, instructions and list of repositories in front of your task. In the conversation they are folded above it as **"The project's instructions and repositories"**.

| Start | Does the session get the project's text? |
|---|---|
| With a first task, attached files, or both | Yes |
| With neither, or with a slash command (attached files or not) | No. You can insert the instructions later (below) |

When you launch from a [handoff proposal](handoff.md), the dialog offers a **Project** if one lists that repository. None is chosen for you. It is not offered for a launch into an existing worktree. A shell and a schedule do not belong to a project. A child session that an agent starts belongs to one only when [the project's coordinator](#let-a-coordinator-divide-the-work) starts it.

## See a project's sessions

Open the project's pane from the left pane (below), or in **Projects** press **"Open"** on a project's row. A pane opens with the sessions of that project, whichever repository they work in, under the states the Console shows everywhere: **Needs you**, **Working**, **Waiting for limit reset**, **Idle** and **Stopped**. None of them means that the work is finished: Agent Fleet does not know that. Archived sessions are not listed.

Click a session to open it (the coordinator is the conversation of this pane itself). The pane stays in your layout like any other, so you can keep it beside a conversation. It also stays when you delete the project, as long as you want to look at its sessions.

## Open a project from the left pane

The **Sessions** view starts with a **Projects** section. It lists every project, with or without a coordinator, and its coordinator's state. Click a row to open the project's pane, with the coordinator's conversation in it. The coordinator is no longer listed under **Other sessions**. The project's other sessions stay under their working copies, and their rows name the project.

The **Active** view has a heading for each project, ahead of the repositories, with its running count and the number waiting for your answer. A project's sessions are listed only there, not again under their repository. The coordinator comes first, and stays listed after it stopped, however long ago; it is not counted as running. The button on the heading opens the project's pane, and the heading itself folds. See [Active view in the left pane](../fleet/overview.md#active-view-in-the-left-pane).

- A [working set](../fleet/working-sets.md) narrows both views. The section shows a project when the set holds one of its repositories or sessions. In **Active**, a coordinator is listed only when the set holds that session itself; the heading's button still opens the pane.
- Two projects with one name are told apart by their repositories, and by the end of their IDs when those are the same too.
- A paused project says **Paused**.
- While the workspace is stopped, neither view shows projects: sessions appear under their repository or in the session history.

### Where a click on the coordinator leads

Opening the coordinator opens its project's pane: from its card in **Active** or on the home screen, from a notification, from a link in a message, from the session search, and from the memo and work item dialogs. Its card in **Active** is marked while that pane is the active one. If the coordinator was open in a pane of its own, that pane gives way: the conversation moves into the project's pane, with the text and files you had not sent. A file still being uploaded at that moment is not kept.

To have the coordinator in a pane of its own, choose **"Open as a session"** in its menu. Its terminal is behind the **Terminal** switch of the conversation. A former coordinator, and one whose project was deleted or cannot be read just now, opens as an ordinary session.

## Let a coordinator divide the work

A **coordinator** is a session that gets the project's instructions and its list of repositories, divides the work, and starts [child sessions](../fleet/child-sessions.md) in the listed repositories. It runs in a folder of the project's own, not in a repository. It does not implement: changes are made by its children.

1. Open the project's pane and press **"Start a coordinator"**.
2. Pick the agent. Claude Code can be a coordinator in Terminal (CLI), and Codex when Managed. Only the agents that can be one are listed, and the execution method is set for you.
3. Launch. There is no first prompt to write: the coordinator confirms in a line that it is ready and waits for you. Then tell it what you want in the conversation. A Workspace whose Agent is older asks for a first task here; restart the Workspace to update it.

A coordinator needs **"Starting sessions from sessions"**, which is off by default. The dialog says so and can turn it on. That also applies to the other sessions you start from then on.

Its conversation appears in the project's pane, beside the other sessions; in a narrow pane, switch between **Conversation** and **Sessions**. A child belongs to the project when the session that starts it is the coordinator at that moment, and the child works in a listed repository whose folder is confirmed to hold that repository. They use your account's quota, and their number is limited in Settings.

### What a coordinator does and does not do

Every coordinator is given the same text about its role, which you cannot edit. It changes no repository file, and commits and pushes nothing, however small the change. It hands the work to one child session for each repository, in a new worktree, which looks after the work there and starts and runs its own workers ([three levels](../fleet/child-sessions.md#three-levels-in-a-project)). The coordinator itself settles what crosses repositories (order, dependencies), researches, files issues, checks the reports, and merges only what you allowed it to merge. A repository session gets a short text of its own; its workers cannot start sessions. When it has no child slot left it says so and waits. It answers in your language. The project's working sessions do not get this text.

The Agent also enforces two limits, for the project's current coordinator only. They end when you replace it.

- **Where it can start a child**: in a new worktree of a repository on the project's list. A reviewer may also join the working copy of a child it started. An SVN repository has no worktree, so there the child works in the listed working copy itself, if nobody is using it. Anything else is refused, and the refusal says what to do instead.
- **Editing files (Claude Code)**: the tools that edit files are refused inside any repository's working copy, also through a symlink. Its own folder, its work folder (`$AF_WORK_DIR`), temporary folders and Claude's own memory stay writable, except a repository cloned under one of them. A coordinator that was already running when the Agent was updated gets this limit at its next start.

**Codex has the text but not the edit limit.** Its sandbox could not run commands in a Workspace (measured with codex-cli 0.180.0), so a Codex coordinator is kept to its role by the text alone.

These limits prevent a slip. They are not a protection: a shell command can still change a file.

When the conversation is compacted, the agent gets the project's instructions and its role again by itself, the instructions as they were when you started the coordinator.

### Clear a Claude Code coordinator's conversation

Press **"Reset conversation"** at the top of the project's pane, or type `/clear` in the coordinator's terminal. The button asks first, and says why when it cannot reset now: the session is stopped, a turn is running, a question waits for you, or the terminal's input box has unsent text. When it answers that the reset is not confirmed, look at the conversation; if nothing changes, stop the session and resume it. A Codex coordinator is reset in the Managed execution method: switch it back first if it runs in a terminal. The session stays: its name, its place as coordinator, its children, watches and waiting messages. The agent starts with an empty conversation (for Codex, a new thread) and gets the project's instructions and role again, as the project says them now. A coordinator that was already running when the Agent was updated gets nothing after `/clear` until you stop and resume it.

The dialog of the button can first have a **handover note** written. Press **"Write a note"**: the coordinator writes the work in progress, what was decided and what it waits for (child sessions, pull requests, watches). The request and the answer stay in the conversation, and it is asked to change nothing. Then press **"Reset with this note"**, as written or after editing it, or **"Reset without a note"**. Close the dialog and press the button again to get the same note back; it says when more was said after the note was written. The new conversation gets the note beside the project's instructions, as information only: it is no instruction and no approval. A permission to merge given in the old conversation does not pass on; only the project's [present setting](#let-repository-sessions-merge) counts. The note can be read under the divider, in "Handover note".

The conversation mirror draws a divider with the time. What was said above it stays readable there, in the export and in the search, and is not sent to the model again. The same happens for `/clear` in any Claude Code session. A Codex coordinator's old thread is not deleted. When Claude Code has since deleted an old log, the divider says that the conversation above is no longer available. The list of files the session edited and the task list are of the current conversation. If the Agent cannot save the change (a full disk, for example), the mirror and the session card say that it is not saved while the Agent keeps trying; if the Agent restarts first, the session goes back to the conversation from before and the mirror says so.

A project has one coordinator at a time. **"Replace the coordinator"** starts a new one; the old one stays as an ordinary session of the project. The new one cannot steer the children that the old one started. If another session became the coordinator while the files of your first task were still being uploaded (possible with an older Agent, which asks for one), nothing is sent: the new session names the present coordinator, and **"Replace and send"** puts yours in its place. Replace it when you changed the instructions: text you [insert](#change-the-instructions) in the conversation is not given again after a compaction.

## Let repository sessions merge

A message from another session never counts as your approval, so a repository session does not merge on the coordinator's word. To let it, turn on **Sessions that look after a repository may merge** in the project's edit form. It is off by default.

- It covers pull requests of the session's own repository that it or its workers made, with no open review finding, green CI and the reviewed commit as the head. It does not cover releases, deployments, going around branch protection or anyone else's pull requests.
- The sessions that look after a repository are the ones the coordinator started. The coordinator and the workers get no such permission.
- The session checks the current value before each merge, so turning it off reaches running sessions. While the project is paused the answer is no. A session that was already running when you turned it on learns of it after its conversation is compacted, and only Claude Code in Terminal (CLI) and Codex in Managed mode get their instructions again then. Any other running repository session does not: the permission comes with sessions started from then on.
- This is not a boundary: a session with a shell can merge with your credentials anyway. The switch tells the sessions what they may do.

## Pause a project

Pausing is a brake: from that moment nothing new starts in the project, and the sessions that run are being stopped. Nothing starts them again behind your back.

1. Open the project's pane, press **"Pause"** and confirm.
2. Every session of the project is stopped, and so are the sessions they started, in whichever repository. You can resume them later, as after any stop. Stopping can take a moment: until the pane no longer says that some sessions are still being stopped, one of them may still be working. A stop that fails is tried again.

| While the project is paused | |
|---|---|
| Launching a session in the project, or a coordinator | Refused |
| A message from another session, an instruction from the Assistant or over MCP | Refused, and the sender is told |
| A schedule that sends to one of the sessions, a resume after a usage limit | Does not run. The history of the schedule says that the project was paused |
| A message that waited already, a watch | Goes on waiting, until it expires: a message after 24 hours, a watch at its own end |

Under **"Stopped by the pause"** the pane lists the sessions it stopped that do not run again. **"Resume"** starts one of them during the pause, after you confirm; the usual resume buttons elsewhere ask the same. That session takes your input only, and cannot start or message other sessions. A session that was archived since has **"Restore"** instead. Stopped sessions are archived for their age during a pause too, except the coordinator.

To end the pause, press **"Lift the pause"**. Nothing starts by itself. Resume the sessions you want to go on. When messages or watches have waited for a session, the pane shows it under **"Something waits since the pause"**, and so does the top of its chat mirror. Press **"Take up"** to hand them over; that also starts the session if it is stopped. Until then they wait, and so does every later message to that session. What expires meanwhile is not delivered.

## Change the instructions

A change reaches new sessions only. To give a running session the current ones, press the project button at the message box of its chat mirror, read what it put there, and send it. It inserts the instructions with the project's name, not the list of repositories. Use the same button in a session that started without a task, was recreated, or was moved to another agent.

## Memory across the repositories

With [Agent memory](../memory/overview.md) on, a session of a project can search, read and correct the memories of the repositories in the list. A repository is left out while its folder is gone, holds another repository, or cannot be confirmed; one with a very long history can be missing from the first search after you clone it again. The index still lists only the memories of the session's own repository and the user-wide ones, and names the other repositories with their IDs. The agent uses such an ID to read or save in that repository. Unless told otherwise, it saves to its own.

## Shared repositories

If you share a listed repository, sessions started there are shared too. Those people can read the text of the conversation: the project's name, instructions and list of repositories if the session got them, and any memory that appears there. The dialogs warn you about it. While they cannot tell whether a repository is shared, they say so, and you can still launch.

## Delete a project

Deleting a project removes its name, instructions and list. The repositories and sessions stay. It also ends a pause; what waited for a session can still be taken up at the top of its chat mirror.

## Troubleshooting

### "The first task has not been sent: it waits for its files."

An upload did not finish, or the send after it was refused. Press **"Send"** at the top of the chat mirror, above the conversation, to try again. If a Terminal (CLI) session has stopped, for example because the Workspace was stopped, resume it first; the same goes for **"Send again"** below. The files stay in the browser you launched from, also when you reload the page; in another browser, pick them again with **"Add files"**. If that browser could not keep them, a line there says so: send the task before you leave the page. The task itself is kept.

### "It is not known whether the first task arrived."

Agent Fleet does not send it again by itself, because the agent might get it twice. Look at the conversation, and press **"Send again"** only if the task is not there.

### A repository says "The folder is gone"

The clone was deleted or renamed; [Recreate](../workspace/recreate.md) deletes all of them. Clone the same repository from the same address under the same folder name. It is usable again once Agent Fleet recognizes it by its address and history.

If Agent Fleet finds another repository there, or cannot confirm that it is the same one (another address, a rewritten history, or a shallow clone), press the project's edit button, check **"Use what is in ‹folder› now"** and save.

## Related

- [Start a session](start.md)
- [Work in parallel with worktrees](worktrees.md)
- [Configure agent instructions](../agents/instructions.md)
