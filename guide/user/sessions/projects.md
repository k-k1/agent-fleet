---
audience: "Members whose work spans several repositories"
source_of_truth: "The Console's Projects dialog (Start > Other > Projects) and the message box of a session"
---

# Give sessions shared instructions with a project

English | [日本語](projects.ja.md)

A **project** is one piece of work: instructions you write once, and the repositories the work needs. A session you start from it with a first task gets both, so you do not repeat "the API is in this repository, its client in that one, change the API first" in every first prompt.

## Project, working set or space

| | What it holds | What it changes |
|---|---|---|
| **Project** | Instructions and a list of repositories | What a session started from it is told, and which memories it can use |
| [**Working set**](../fleet/working-sets.md) | Repositories, conversations, sessions and schedules | Only what the Console shows |
| [**Space**](spaces.md) | A folder of its own for work without a repository | Where a session works |

They do not depend on each other. A session of a project works in one repository of the list, usually in a worktree.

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
| With a first task | Yes |
| Without a task, or with a slash command | No. Insert it later (below) |

When you launch from a [handoff proposal](handoff.md), the dialog offers a **Project** if one lists that repository. None is chosen for you. It is not offered for a launch into an existing worktree. A shell, a schedule and a child session that an agent starts do not belong to a project.

## Change the instructions

A change reaches new sessions only. To give a running session the current text, press the project button at its message box, read what it put there, and send it. Use the same button in a session that started without a task, was recreated, or was moved to another agent.

## Memory across the repositories

With [Agent memory](../memory/overview.md) on, a session of a project can search, read and correct the memories of every repository in the list. Its index still shows only its own repository's and the user-wide ones. Unless told otherwise, it saves to its own repository.

## Shared repositories

If you share a listed repository, sessions started there are shared too. Those people then see the project's name, instructions and list of repositories in the conversation, and whatever memory the session read. The dialogs warn you before you save or launch.

## Delete a project

Deleting a project removes its name, instructions and list. The repositories and sessions stay.

## Troubleshooting

### "The first task has not been sent: it waits for its files."

An upload did not finish. Press **"Send"** above the message box to try again. The files stay in the browser you launched from, also when you reload the page; in another browser, pick them again with **"Add files"**. If that browser could not keep them, a line there says so: send the task before you leave the page. The task itself is kept.

### "It is not known whether the first task arrived."

Agent Fleet does not send it again by itself, because the agent might get it twice. Look at the conversation, and press **"Send again"** only if the task is not there.

### A repository says "The folder is gone"

[Recreate](../workspace/recreate.md) deletes the clones. Clone the repository again under the same folder name and it is usable again. If Agent Fleet cannot tell that it is the same repository, open the project and choose **"Use what is in ‹folder› now"**.

## Related

- [Start a session](start.md)
- [Work in parallel with worktrees](worktrees.md)
- [Configure agent instructions](../agents/instructions.md)
