---
audience: "Members whose work spans several repositories"
source_of_truth: "The Console's Projects dialog (Start > Other > Projects) and the message box of a session"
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

1. Press **"＋ Start"** on the workspace action bar, open **"Other"** and choose **"Projects"**.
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

When you launch from a [handoff proposal](handoff.md), the dialog offers a **Project** if one lists that repository. None is chosen for you. It is not offered for a launch into an existing worktree. A shell, a schedule and a child session that an agent starts do not belong to a project.

## See a project's sessions

In **Projects**, press **"Open"** on a project's row. A pane opens with the sessions of that project, whichever repository they work in, under the states the Console shows everywhere: **Needs you**, **Working**, **Waiting for limit reset**, **Idle** and **Stopped**. None of them means that the work is finished: Agent Fleet does not know that. Archived sessions are not listed.

Click a session to open it. The pane stays in your layout like any other, so you can keep it beside a conversation. It also stays when you delete the project, as long as you want to look at its sessions.

## Change the instructions

A change reaches new sessions only. To give a running session the current ones, press the project button at the message box of its chat mirror, read what it put there, and send it. It inserts the instructions with the project's name, not the list of repositories. Use the same button in a session that started without a task, was recreated, or was moved to another agent.

## Memory across the repositories

With [Agent memory](../memory/overview.md) on, a session of a project can search, read and correct the memories of the repositories in the list. A repository is left out while its folder is gone, holds another repository, or cannot be confirmed; one with a very long history can be missing from the first search after you clone it again. The index still lists only the memories of the session's own repository and the user-wide ones, and names the other repositories with their IDs. The agent uses such an ID to read or save in that repository. Unless told otherwise, it saves to its own.

## Shared repositories

If you share a listed repository, sessions started there are shared too. Those people can read the text of the conversation: the project's name, instructions and list of repositories if the session got them, and any memory that appears there. The dialogs warn you about it. While they cannot tell whether a repository is shared, they say so, and you can still launch.

## Delete a project

Deleting a project removes its name, instructions and list. The repositories and sessions stay.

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
