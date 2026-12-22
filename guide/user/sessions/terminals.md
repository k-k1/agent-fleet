---
audience: "People who open shells or log in to other machines (SSM) from the Console"
source_of_truth: "The Console's Terminals view (activity bar), and the count chip on a repository or space row of the Sessions view"
---

# Find your shells and SSM sessions

English | [日本語](terminals.ja.md)

The **Terminals** view lists all shells and SSM sessions in one place. Because the left pane's **Sessions** view lists only agent sessions, shells never clutter your conversation list.

- Press **"Terminals"** on the activity bar to view shells grouped by launch location and SSM sessions grouped by target machine.
- Press **"+"** at the top of the view to open **"Start a terminal"**, where you can launch a shell in home, a repository base clone, or a space, or start an SSM session on a registered machine (worktrees do not appear here; use **"Open shell here"** on their row instead).
- Press the SSM icon at the top of the view to open the Start screen directly on the SSM host list.

Opening a shell opens it in the main area without switching away from your current left-pane view.

> [!NOTE]
> These shells run in the Console. To reach your workspace from a terminal or a desktop coding app on your own computer, use [SSH to your workspace](../workspace/ssh.md) where your tenant allows it.

![The "Start a terminal" dialog: a Shell part with Home, the repositories and the space Trip planning, and an SSM part that says no host is registered yet and links to Settings, with a profile picker and a Search AWS button for the online instances](../../assets/terminals-new-en-light.webp)

## Shells: grouped by place

| Group | Contents |
|---|---|
| **Home** | Shells opened in home, including shells opened by **Settings → Databases** to connect to a database, and shells whose folder is neither a repository nor a space (such as a deleted repository). |
| Repository / worktree | Shells opened in that working directory (launched via **"Open shell here"** on a file-tree folder). |
| Space | Shells opened in that space, listed under the space's display name. |

Within each group, shells are ordered newest first.

## What a card shows

Each shell and SSM session renders as a card showing live status without opening the terminal:

| Field | Contents |
|---|---|
| Name | Your custom name; if unset and a program sets the window title (such as `printf '\e]2;Build\a'` or title-setting tools), that title; otherwise the default name (program titles never overwrite a custom name, and the original name stays in the tooltip). |
| Second line (shell) | Foreground command and current directory relative to the location where the shell started. |
| Second line (SSM) | AWS profile and run-as document. |
| Time | Last active time (opened or typed in), or stop time for stopped sessions (terminal output alone does not update active time). |
| Dot | Illuminated for roughly 10 seconds after the terminal emits output. |

Values identical across every card (such as all shells running `bash`) are omitted from the cards and kept in tooltips. Stopped cards omit command and folder details, rendering on one line.

## Tell which workspace you are on

A shell in your workspace names your tenant and the deployment in its prompt, so you can tell them apart when you use more than one:

```text
dev@acme.prod:~/repos/app$
```

After the `@` comes your tenant's short name, then the deployment's name: the [deployment label](../../operate/run/deployment-label.md) if an administrator set one, otherwise the Console's host name. A label with letters or digits outside ASCII (Japanese, say) is not used; the host name appears instead. Over SSH your terminal's window title says the same. The Console's shells leave the title alone, because a shell card takes its name from it.

A shell you open, and each SSH login, starts with a banner:

```text
    _    _____     Agent Fleet Workspace 0.61.0
   / \  |  ___|    build 1a2b3c4 (2026-12-23)
  / _ \ | |_
 / ___ \|  _|      Tenant : acme (prod)
/_/   \_\_|        Console: https://af.example.com
```

`ssh af-workspace <command>`, `scp` and `sftp` print nothing extra, and neither do the shells the agents run commands in.

- **Your own prompt.** Set `PS1` in `~/.bashrc`; it wins. `AF_WS_LABEL` holds the `acme.prod` part, for example `PS1='\u@$AF_WS_LABEL:\w\$ '`. A login shell reads `~/.bashrc` when your home has no `~/.bash_profile`, `~/.bash_login` or `~/.profile`, or only an empty one. If the first of those that exists has content, it decides: add `[ -f ~/.bashrc ] && . ~/.bashrc` to it.
- **No banner.** Create the file `~/.hushlogin`: `touch ~/.hushlogin`.

A new label applies the next time the workspace starts. A workspace on the native runtime runs on your own computer, and its shell is left as it is.

## Duplicate a terminal

Right-click a card or press **⋯**, then select **"Duplicate"**.

- Shells reopen in the same location: if the current folder lies within that location, the duplicate starts in that folder; otherwise at the top of that location (stopped shells can also be duplicated).
- SSM sessions reconnect to the same registered host using the same profile and run-as document. If no unique registered host matches (deleted from Settings or multiple matches), **Duplicate** is disabled with an explanation.
- Command history, environment variables, and terminal scrollback are not copied.

## SSM sessions: grouped by machine

An SSM group represents one machine (same AWS account, region, and instance ID). The group uses the host alias registered under **Settings → "AWS profiles/SSM"**, or falls back to the instance ID when unregistered.

Multiple logins to the same machine using different profiles or run-as documents remain in the same group, with each card displaying its profile and document.

## Jump to shells from the Sessions view

Repository and space rows in the Sessions view display a small terminal icon with a count whenever shells are open there. Click it to switch to **Terminals**, scroll the matching group into view, and briefly highlight it (**"Open shell here"** also remains in the file tree's context menu).

## Tidy up

Pressing the archive icon at the top of the view deletes all stopped shells and SSM sessions after confirmation, moving them to the trash where they can be restored. Deletion-locked sessions and running sessions are left untouched.

## Notes

- While the workspace is stopped, the view indicates it becomes available once the workspace starts; stopped shells and SSM sessions reappear after startup.
- Working sets filter the Terminals view in the same way they filter Sessions.
- Only the left pane's Sessions view excludes shells; the sessions overview and command palette continue listing active shells and SSM sessions.
- Command, folder, title, and last-used timestamps come from a running workspace; while stopped or on older Agents, cards display only their names.
- Lists read while the workspace was stopped or returned by an older Agent omit SSM targets, grouping those SSM sessions under **Unknown machine** until refreshed.

## Related

- [Start a session](start.md)
- [Find your way around the screen](../start/console-tour.md#activity-bar)
- [Clear away finished sessions](cleanup.md)
