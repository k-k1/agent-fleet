---
audience: "members who have set up SSH to their workspace and want to use ssh, sftp, Claude Code Desktop or Codex Desktop with it"
source_of_truth: "the `~/.ssh/config` entry that `af-ssh-helper config` writes, and what the workspace's SSH endpoint allows"
---

# Use ssh, sftp and the desktop apps

English | [日本語](ssh-clients.ja.md)

Once [SSH to your workspace is set up](ssh.md), every client that reads your OpenSSH configuration can use the host alias `af-workspace` (or the name you gave with `--name`). This page covers what each client does and what the workspace refuses.

## Clients that work

| Client | Use |
|---|---|
| `ssh` | `ssh af-workspace` opens a shell. `ssh af-workspace <command>` runs one command and returns its exit status. |
| `sftp` | `sftp af-workspace` transfers files. |
| Claude Code Desktop | Add an SSH connection that uses the alias `af-workspace`. The app connects, installs its own helper and Claude Code under `~/.claude` in your workspace (a few hundred megabytes), and works on the folders you choose there. Its conversations belong to the app. They do not appear in your Agent Fleet session list. See [Claude Code Desktop: SSH sessions](https://code.claude.com/docs/en/desktop#ssh-sessions). |
| Codex Desktop | The remote Codex in your workspace needs its own sign-in, apart from the one on your computer: sign in to Codex inside the workspace first (for example with the device-code sign-in in an `ssh af-workspace` session). Then add a remote connection that uses the alias. Codex finds the aliases in `~/.ssh/config` and starts its app-server with your workspace's login shell. It also asks the workspace for socket and port forwarding, which is refused; editing files and running commands still work. You choose the remote project in the app yourself. See [Codex remote connections](https://learn.chatgpt.com/docs/remote-connections). |

The apps use the SSH key your helper registered. The `~/.ssh/config` block already names it, so you do not load it into `ssh-agent`. The helper creates the key without a passphrase, because the desktop apps could not ask for one.

Start the workspace before you open the app. A connection does not start a stopped workspace, and an app that reconnects by itself after a stop fails until you start it again.

## What has been run

The two desktop apps were run on Windows, against a reference host reached through the helper, with all forwarding refused: they edited a file, ran a test and reconnected after a restart. They have not been run through an Agent Fleet deployment's HTTPS relay, and other operating systems were not measured. `ssh` and `sftp` follow OpenSSH. If an app misbehaves, `ssh af-workspace` working tells you the connection itself is fine.

## What the workspace refuses

- **Port forwarding.** `ssh -L`, `-R` and `-D`, and the forwarding other tools ask for, are refused. So are SSH agent forwarding and X11.
- **VS Code Remote - SSH.** It needs forwarding that this release does not allow. It does not connect, so do not set it up.
- **Starting the workspace.** A connection only reaches a workspace that already runs.

## Things to know

- **Same trust as the Console terminal.** The commands you or an app run over SSH run as the workspace's user, with the reach described in [Connect to your workspace over SSH](ssh.md#what-you-get-and-what-you-do-not).
- **Processes can outlive the connection.** Claude Code Desktop and Codex Desktop leave their own server and CLI processes running after the connection closes. A detached `tmux` session in the Console terminal does the same. Closing a connection, signing out or revoking a device ends the connection. Ordinary commands running in it end with it, but nothing guarantees that a process that detached itself ends. Stopping the workspace does end them.
- **Data you read or copy over SSH and SFTP reaches your computer through the connection.** The workspace's outbound traffic controls do not apply to it.
- **Up to 8 connections at once per device, counted by each Control Plane instance.** The apps open several. A ninth connection to the same instance is refused with `too many requests; wait a moment and try again`, so close one you no longer use.
- **The prompt and a login banner say which workspace you are on.** `ssh af-workspace <command>` and `sftp` print nothing extra. How to change or silence them: [Tell which workspace you are on](../sessions/terminals.md#tell-which-workspace-you-are-on).
- **Stopping the workspace closes the connections.** Work in flight, such as a background command, ends with it. Files in the home folder stay.
