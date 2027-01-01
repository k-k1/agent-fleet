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
- You have the install command for the helper. The Console shows it for your computer's system, under Settings → Connections → Access from outside → Workspace SSH, "**Install the helper**"; that page is absent when the deployment does not serve Workspace SSH. The command contains the address of the helper's release channel, which is different for every deployment that mirrors the files. The helper has its own releases. If the Console does not show the tab, Workspace SSH is not ready for members.

## Step by step

1. **Install the helper.** Copy the install command from the Console (Settings → Connections → Access from outside → Workspace SSH → "**Install the helper**"; it picks the macOS / Linux or the Windows (PowerShell) tab for the computer you are on, and you can switch), and run it in a terminal on macOS or Linux, in PowerShell on Windows, or in a WSL terminal (see the paragraph on WSL below). Run it on the computer you sit at, not in a remote shell. It needs no administrator rights. It installs `af-ssh-helper` into `~/.local/bin` (on Windows, `%LOCALAPPDATA%\af-ssh-helper\bin`).

   If another `af-ssh-helper` comes first on your `PATH`, the installer says so and names the new one by its full path. If the installer says the install folder is not on your `PATH`, it prints how to use the helper in the current window right away (`$env:Path += …` in PowerShell, `export PATH=…` in a shell) and how to add the folder for good, and the command under `Next:` then names the helper by its full path. To add it for good, follow what it prints, then open a new terminal.

   ```
   af-ssh-helper version
   ```

   This prints a line like `af-ssh-helper <version> (linux/amd64)`. Running the install command again upgrades the helper.

   **On Windows,** Microsoft Defender may block the helper from starting: `af-ssh-helper version` fails with `Access is denied`, and the installer says the file "was installed but could not be started". The helper is not yet signed with a Windows code-signing certificate, and an attack surface reduction rule blocks programs that have no established reputation. Add the install folder to the rule's exclusions as described in [Fix a Workspace SSH connection that fails](../troubleshooting/ssh.md#installing-on-windows). On a PC that your organization manages, ask your administrator to do it.

   **On Windows with WSL,** pick the **macOS / Linux** tab and run both commands in the WSL terminal, not in PowerShell: the helper then lives in the WSL home (`~/.local/bin`), and `af-ssh-helper config --write` writes the block to the WSL `~/.ssh/config`. WSL usually has no `xdg-open`, so `login` says it could not open a browser and prints the approval address; open that address in your Windows browser. The approval comes back to `127.0.0.1:<port>`, which reaches the helper in WSL. Use `ssh af-workspace` from inside WSL. Not checked: a Windows-side client such as VS Code Remote-SSH running on Windows. It reads the Windows user's SSH configuration, not the one in WSL, so it would not see that block.

2. **Start your workspace** in the Console and wait until it is running. A workspace that has never been started has no SSH host key yet, so step 4 needs it to have run once.

3. **Sign in this computer.** The Console shows this command too, in its own box under the install command, with its own copy button (the same macOS / Linux or Windows (PowerShell) tab drives both boxes). It names the helper by its path in the install folder, so it works even when that folder is not on your `PATH`, and it has your Console's address in it. In a shell where `af-ssh-helper` is on your `PATH`, this is the same command:

   ```
   af-ssh-helper login https://af.example.com
   ```

   Your browser opens an approval page of Agent Fleet. Sign in to the Console there if it asks you to. The page shows your account, the tenant, this device's name and the fingerprint of its new key. If more than one of your tenants has Workspace SSH on, it first asks which tenant to add the device to. To name the tenant yourself, add `--tenant <slug>` (see [Several tenants and several addresses](#several-tenants-and-several-addresses)).

   Press "Allow" only right after you ran `login` yourself, and never give the address of that page to anyone. `login` prints that address in the terminal too, so do not run it where other people can read its output, such as a shared CI log. The browser tab then says it is signed in and can be closed, and the terminal prints something like:

   ```
   OK  Signed in
     Device: my-laptop (SHA256:…)
     Tenant: team-a
     Host key pinned: SHA256:…

   Next: add it to OpenSSH

     af-ssh-helper config https://af.example.com --tenant team-a --write

   ```

   A command or an address that the helper prints is alone on its line, so you can select the line and paste it. If `af-ssh-helper` on your `PATH` is not the program you ran, the printed commands name it by its full path.

   `login` waits at most 5 minutes for the browser to send the approval back to a port that the helper opened on this computer. The code that follows works for 30 seconds only. Two things follow from that:

   - `login` prints `Opening your browser to approve this device.` with the server and the key, and then, on every run, the address of the approval page. Only if starting the browser failed, a line `Could not open a browser (…).` comes before the address; when it started, nothing is printed about it. If no page appeared (for example on a Linux computer without a desktop, where the program that opens browsers starts and shows nothing), open that address in a browser on this same computer. It works only there: the page sends the approval back to a port on this computer.
   - If you run `login` in a remote shell (SSH, a container, a cloud desktop), the browser on your own computer ends on "Unable to connect" at `http://127.0.0.1:<port>/callback?code=…`, because the helper that waits for that address runs on the other machine. After 5 minutes `login` ends with `timed out waiting for the approval`. This is by design: the approval returns only to `127.0.0.1` of the machine that runs `login`, so that someone else's approval link cannot hand out your account. The supported way is to run `login` on the computer you are sitting at, in a terminal of its desktop session. If you have only a remote shell, use [the tunnel described below](#sign-in-from-a-remote-shell).

4. **Pin the workspace's host key.** If `login` printed `Host key pinned: SHA256:…`, you are done with this step. If it printed `Start your Workspace once if it has never run, then pin its host key:` under `Next:`, the key could not be pinned yet. The workspace may have never started, its key may be held for approval, or the lookup may have failed for a moment. Run:

   ```
   af-ssh-helper trust https://af.example.com
   ```

   and read the answer. `the Workspace has never started …`: start the workspace once and run it again. `the Workspace is still starting and its host key is being checked …`: the workspace has just started. If `trust` ended with exit code 3 after waiting, wait a minute and run it again. `… has changed and is held …`: check the new key and approve it in the Console ([Host key changed](ssh-devices.md#host-key-changed)). A network error: run it again.

   Pinning stores the workspace's key on your computer once, so that later connections can tell your workspace from an impostor. The helper takes that first key from Agent Fleet's HTTPS answer, so it is only as trustworthy as that connection. Once a key is pinned, `login` never changes it. Only `trust --replace` does.

5. **Add the SSH entry.** Run:

   ```
   af-ssh-helper config https://af.example.com --write
   ```

   It shows the block it would add to `~/.ssh/config` (indented on the screen, not in the file), asks `Write it? [y/N]`, and on `y` writes it at the top of the file. It touches no other line. The block names the host `af-workspace` and sets `User dev`. To use another name, add `--name <alias>`. Without `--write` the command only prints the block. Naming the address in `trust` and `config`, as here, keeps the steps working even if this computer is also signed in to another Agent Fleet. `login` and `connect` always need the address. The other commands may leave it out while only one is signed in.

6. **Connect.**

   ```
   ssh af-workspace
   ```

   You are in your workspace. There is no password or host-key question: the helper's registered key and the pinned host key answer both.

If a step ends in a message you do not understand, look it up in [Fix a Workspace SSH connection that fails](../troubleshooting/ssh.md).

## Sign in from a remote shell

Use this only when you cannot run `login` on the computer you are sitting at, and only on a remote machine that you alone log in to, such as your own server or a container only you can reach. On a machine that other people have accounts on, another account can connect to the port that `login` listens on, which the sign-in does not defend against: shared machines are not supported, as in [Before you start](#before-you-start). The approval has to come back to the machine where `login` runs, so you forward that machine's port to your own computer for the length of one sign-in. The tunnel is an ordinary `ssh` connection from your computer to the remote machine. It does not go through Workspace SSH, which refuses port forwarding.

1. In the remote shell, run `af-ssh-helper login https://af.example.com`. Read the port from what it prints: `the approval comes back to 127.0.0.1:<port>`. When `SSH_CONNECTION` or `SSH_TTY` is set, a helper newer than 0.1.1 also prints these steps itself, with the tunnel command and the address of the approval page. Leave `login` running.
2. In a terminal on your own computer, run:

   ```
   ssh -L 127.0.0.1:<port>:127.0.0.1:<port> <user>@<remote host>
   ```

   Replace `<port>` with the number from step 1 and `<user>@<remote host>` with what you use to reach the remote machine. Write the bind address `127.0.0.1:` in front, as shown: without it, `ssh` follows the `GatewayPorts` setting, and a `GatewayPorts yes` in your `ssh_config` would make the tunnel listen on every address of your computer. With it, the tunnel listens on your computer's loopback address only. Keep this session open.
3. Right after the tunnel is up, open the approval page in the browser on your own computer (the address `login` printed) and press "Allow". The browser is sent to `127.0.0.1:<port>` on your computer, and the tunnel carries the code to the waiting helper. The code works for 30 seconds only.
4. When the remote shell prints `Signed in`, end the tunnel by leaving the `ssh -L` session.

Things to know:

- `login` waits at most 5 minutes. A new `login` gets a new port, so make a new tunnel for it.
- Never add `-g` to the tunnel, and never set `GatewayPorts yes` or a bind address other than `127.0.0.1` for it. A tunnel that other people on your network can reach lets them send a callback to the helper. Do not leave the tunnel open after the sign-in either.
- If the approval's callback never arrives (no tunnel, a wrong port, the 30 seconds were over), no device is registered. Run `login` again.

## Several tenants and several addresses

The helper keeps **one device per tenant** of an Agent Fleet address, and it can hold devices for **several addresses** on one computer.

**Another tenant of the same address.** `af-ssh-helper login https://af.example.com` is refused while this computer already has a device for that address, and the message says how to add another one. Name the tenant by its slug, the short name that is in the tenant's sign-in address `/login/<slug>`:

```
af-ssh-helper login https://af.example.com --tenant team-b
```

The browser then opens the approval page for that tenant alone, with no question about which one. The Console's "**Install the helper**" box writes the active tenant into its sign-in command this way when you belong to more than one. Then run the steps that follow for that tenant, naming it:

```
af-ssh-helper trust https://af.example.com --tenant team-b
af-ssh-helper config https://af.example.com --tenant team-b --write
ssh af-workspace-team-b
```

The first tenant you signed in keeps the host name `af-workspace`; every other tenant is `af-workspace-<slug>`. Each block carries its own key and host key, and its `ProxyCommand` names the tenant, so `ssh af-workspace` and `ssh af-workspace-team-b` can never reach each other's workspace. Without `--tenant`, `trust`, `config` and `logout` ask which device you mean when there are several, in a terminal. Without a terminal they print the candidates and stop with exit code 2, without changing anything.

**Another address.** Run the same steps with the other address. Both addresses use the default host name `af-workspace`, so `config --write` for the second one first says that it is about to replace a block that points at the first one, and asks. Choose another name with `--name <alias>` to keep both.

**Older helpers and servers.** `--tenant` needs a helper release that has it, and an Agent Fleet that names the tenant of a device. Against an older Agent Fleet the helper says that the server does not support `--tenant`, and signs in without it only when this computer has no device for that address yet. A computer that signed in with helper 0.1.x keeps working: its device is labelled in place the next time `trust` runs against a server that names the tenant (`login --tenant` and `config --tenant` do it too). Do not go back to 0.1.x while more than one tenant is signed in on the computer.

## What happens when you connect

`ssh` runs `af-ssh-helper connect` as its `ProxyCommand`. The helper signs a request with this device's key and opens a WebSocket over HTTPS to Agent Fleet, which carries the bytes to your workspace. Every new connection is checked again against your membership, the tenant switch and the tenant's network rule. A connection that cannot be checked is closed within 60 seconds.

You can have up to 8 connections open at once from one device. One connection holds your workspace awake against idle auto-stop for at most 8 hours after the first connection since the workspace started. Keepalives and reconnects do not extend that, and afterwards the workspace stops like any idle workspace. You can see the time, renew it or end it in the Console ([See and change how long SSH keeps the workspace awake](ssh-devices.md#see-and-change-how-long-ssh-keeps-the-workspace-awake)).

## Next

- [Use ssh, sftp and the desktop apps](ssh-clients.md)
- [Update, sign out and manage your SSH devices](ssh-devices.md)
- [Fix a Workspace SSH connection that fails](../troubleshooting/ssh.md)
