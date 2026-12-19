---
audience: "members who want to reach their workspace with ssh, sftp or a desktop coding app on their own computer"
source_of_truth: "the `af-ssh-helper` command on the member's computer and the Console's approval page; if they disagree with this guide, they are right"
---

# Connect to your workspace over SSH

English | [日本語](ssh.ja.md)

Connect from your own computer to your workspace with `ssh` or `sftp`, or point Claude Code Desktop or Codex Desktop at it. The apps then work on the files, dependencies and compute of the workspace, including changes that exist only in a working copy.

Workspace SSH is a preview. It is off until the deployment administrator turns it on for the deployment and your tenant administrator turns it on for your tenant. There is no SSH port to open: a small helper program on your computer signs you in through Agent Fleet and carries the connection over HTTPS.

## What you get, and what you do not

- **Same trust as the Console terminal.** An SSH session is a login shell in your workspace as the same user the Console terminal gives you. It reaches the same working copies, the same credentials that your sessions hold, and the processes of your other sessions. There is no boundary between your own sessions. SSH is a second way in for you, not more authority.
- **What works:** `ssh`, `sftp`, Claude Code Desktop and Codex Desktop. See [Use ssh, sftp and the desktop apps](ssh-clients.md).
- **What does not:** port forwarding (`ssh -L`, `-R`, `-D`), agent forwarding and X11 are refused. VS Code Remote - SSH is not supported.
- **Only your own running workspace.** A connection never starts a workspace. Start it in the Console first.

## Before you start

- Your tenant administrator has turned on Workspace SSH for the tenant ([Allow Workspace SSH for a tenant](../../admin/access/workspace-ssh.md)). If the approval page in step 3 says SSH is not enabled, this is why.
- Your own computer has the OpenSSH client, version 8.5 or newer. Check with `ssh -V`. Windows 10 and 11 ship it as the optional feature "OpenSSH Client".
- Your computer has a web browser, and you run the commands on that same computer. A computer that other people share, and one without a browser, are not supported.
- You know the address of your Agent Fleet, the one you open the Console on. The examples use `https://af.example.com`.
- You have the install command for the helper. The Console shows it for your computer's system, under Settings → Outside access → MCP tokens & apps, "**Install the helper**"; that section is absent when the deployment does not serve Workspace SSH. The command contains the address of the helper's release channel, which is different for every deployment that mirrors the files. The helper has its own releases, and the install command works only once the first stable one has been published. If the Console does not show the section, or your administrator has no release for you yet, Workspace SSH is not ready for members.

## Step by step

1. **Install the helper.** Copy the install command from the Console (Settings → Outside access → MCP tokens & apps → "**Install the helper**"; it picks the macOS / Linux or the Windows tab for the computer you are on, and you can switch), and run it in a terminal on macOS or Linux, or in PowerShell on Windows. Run it on the computer you sit at, not in a remote shell. It needs no administrator rights. It installs `af-ssh-helper` into `~/.local/bin` (on Windows, `%LOCALAPPDATA%\af-ssh-helper\bin`). If the installer says that folder is not on your `PATH`, add it as it tells you, then open a new terminal.

   ```
   af-ssh-helper version
   ```

   This prints a line like `af-ssh-helper <version> (linux/amd64)`. Running the install command again upgrades the helper.

2. **Start your workspace** in the Console and wait until it is running. A workspace that has never been started has no SSH host key yet, so step 4 needs it to have run once.

3. **Sign in this computer.** Run:

   ```
   af-ssh-helper login https://af.example.com
   ```

   Your browser opens an approval page of Agent Fleet. Sign in to the Console there if it asks you to. The page shows your account, the tenant, this device's name and the fingerprint of its new key. If more than one of your tenants has Workspace SSH on, it first asks which tenant to add the device to.

   Press "Allow" only right after you ran `login` yourself, and never give the address of that page to anyone. `login` prints that address in the terminal too, so do not run it where other people can read its output, such as a shared CI log. The browser tab then says it is signed in and can be closed, and the terminal prints a line like:

   ```
   Signed in: device "my-laptop" (SHA256:…).
   ```

   `login` waits at most 5 minutes for the browser to send the approval back to a port that the helper opened on this computer. The code that follows works for 30 seconds only. Two things follow from that:

   - `login` prints `Opening your browser to approve this device on https://af.example.com.`, and then, on every run, the address of the approval page. Only if starting the browser failed, a line `Could not open a browser (…).` comes between the two; when it started, nothing is printed about it. If no page appeared (for example on a Linux computer without a desktop, where the program that opens browsers starts and shows nothing), open that address in a browser on this same computer. It works only there: the page sends the approval back to a port on this computer.
   - If you run `login` in a remote shell (SSH, a container, a cloud desktop), a browser on your own computer cannot finish the sign-in, and after 5 minutes `login` ends with `timed out waiting for the approval`. Run `login` on the computer you are sitting at instead, in a terminal of its desktop session.

4. **Pin the workspace's host key.** If `login` printed `Pinned the Workspace's host key SHA256:…`, you are done with this step. If it printed `Next: start your Workspace once if it has never run, then run: af-ssh-helper trust …`, the key could not be pinned yet. The workspace may have never started, its key may be held for approval, or the lookup may have failed for a moment. Run:

   ```
   af-ssh-helper trust https://af.example.com
   ```

   and read the answer. `the Workspace has never started …`: start the workspace once and run it again. `the Workspace is still starting and its host key is being checked …`: the workspace has just started. If `trust` ended with exit code 3 after waiting, wait a minute and run it again. `… has changed and is held …`: ask your administrator ([Host key changed](ssh-devices.md#host-key-changed)). A network error: run it again.

   Pinning stores the workspace's key on your computer once, so that later connections can tell your workspace from an impostor. The helper takes that first key from Agent Fleet's HTTPS answer, so it is only as trustworthy as that connection. Once a key is pinned, `login` never changes it. Only `trust --replace` does.

5. **Add the SSH entry.** Run:

   ```
   af-ssh-helper config https://af.example.com --write
   ```

   It shows the block it would add to `~/.ssh/config`, asks `Write it? [y/N]`, and on `y` writes it at the top of the file. It touches no other line. The block names the host `af-workspace` and sets `User dev`. To use another name, add `--name <alias>`. Without `--write` the command only prints the block. Naming the address in `trust` and `config`, as here, keeps the steps working even if this computer is also signed in to another Agent Fleet. `login` and `connect` always need the address. The other commands may leave it out while only one is signed in.

6. **Connect.**

   ```
   ssh af-workspace
   ```

   You are in your workspace. There is no password or host-key question: the helper's registered key and the pinned host key answer both.

If a step ends in a message you do not understand, look it up in [Fix a Workspace SSH connection that fails](../troubleshooting/ssh.md).

## What happens when you connect

`ssh` runs `af-ssh-helper connect` as its `ProxyCommand`. The helper signs a request with this device's key and opens a WebSocket over HTTPS to Agent Fleet, which carries the bytes to your workspace. Every new connection is checked again against your membership, the tenant switch and the tenant's network rule. A connection that cannot be checked is closed within 60 seconds.

You can have up to 8 connections open at once from one device. One connection holds your workspace awake against idle auto-stop for at most 8 hours after the first connection since the workspace started. Keepalives and reconnects do not extend that, and afterwards the workspace stops like any idle workspace.

## Next

- [Use ssh, sftp and the desktop apps](ssh-clients.md)
- [Update, sign out and manage your SSH devices](ssh-devices.md)
- [Fix a Workspace SSH connection that fails](../troubleshooting/ssh.md)
