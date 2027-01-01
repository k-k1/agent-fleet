---
audience: "a tenant administrator deciding whether members may connect to their workspaces over SSH"
source_of_truth: "the Console's tenant settings, Sign-in › Allowed networks › Workspace SSH, and the audit log"
---

# Allow Workspace SSH for a tenant

English | [日本語](workspace-ssh.ja.md)

Let members connect from their own computers to their own workspace with `ssh`, `sftp`, Claude Code Desktop or Codex Desktop. Workspace SSH is a preview and is off for every tenant until you turn it on.

## What you are allowing

- **The same access as the Console terminal.** A member's SSH session is a login shell in their workspace as the same user the Console terminal gives them. It has the same reach into the working copies, the credentials their sessions hold and the processes of their other sessions. There is no boundary between one member's own sessions. It does not reach another member's workspace.
- **Only the member's own running workspace.** A connection never starts a workspace, and never reaches another member's.
- **Clients:** `ssh`, `sftp`, Claude Code Desktop and Codex Desktop. Port forwarding, SSH agent forwarding and X11 are refused. VS Code Remote - SSH is not supported.
- **One key per computer.** Each member computer signs in on its own and gets its own key. The key stays on that computer, and whoever copies it can act as that device until it is revoked.

## Turn it on

The setting appears only when the deployment administrator has turned Workspace SSH on for the deployment ([Turn on Workspace SSH](../../operate/secure/workspace-ssh.md)). If you do not see it, ask them.

1. Open "**Tenant settings → Sign-in → Allowed networks**".
2. Find the "**Workspace SSH**" section below the allowed networks.
3. Check "**Allow members to connect to their own Workspace over SSH**" and press "**Save**".

Members then install the helper and sign in themselves ([Connect to your workspace over SSH](../../user/workspace/ssh.md)). Nothing changes for a member until they do. The Console shows each member the helper's install command, under Settings → Connections → Access from outside → Workspace SSH, "**Install the helper**". There is nothing to hand out.

## Turn it off

Uncheck the same box and press "**Save**". The Console asks "**Turn off Workspace SSH?**" and says what follows:

- Every registered device of the tenant is revoked, and so is every sign-in still waiting for approval. Revocation is permanent.
- Open SSH connections of the tenant close. The Control Plane instance that handled your change closes its own at once, and any other instance within 60 seconds.
- Turning it on again does not restore anything. Each member signs in again on each computer, which makes new devices.
- Closing a connection does not guarantee that a process which detached itself ends. A desktop app leaves its own server behind, as a detached `tmux` session survives the Console terminal. Ordinary commands running in the connection end with it. Stopping the workspace ends everything ([Stop workspaces left idle](../resources/idle-stop.md)).

Removing a member revokes that member's devices the same way and closes their connections.

A member's lost computer: the member revokes its device in the Console, under Settings → Connections → Access from outside → Workspace SSH, "**SSH devices**" ([Revoke a device in the Console](../../user/workspace/ssh-devices.md#revoke-a-device-in-the-console)). The open connections of that device close within about 60 seconds. Processes it already started in the workspace keep running; stop the workspace to end them. You cannot revoke a single member's device for them; to end every device of the tenant at once, turn the switch off. The member can also run `af-ssh-helper logout` on a computer they still hold.

## Network rules

Connections follow the tenant's rules for sign-in providers and allowed networks ([Restrict tenant access by network](networks.md)). The rule is read from the database when a member picks a tenant, approves, exchanges the approval, opens a connection and, about every 20 seconds, while one is open. Not every request checks everything:

- **Choosing a tenant on the approval page, approving, and exchanging the approval:** the sign-in provider the member used and the address.
- **Opening a signed connection, its re-check, and a member's `af-ssh-helper trust`:** the address only. A connection does not look at the sign-in provider, so changing the allowed providers does not cut a connection that is already open.
- **`af-ssh-helper logout`:** neither, so a device can always sign out.

Turning the switch off or removing the member closes open connections. Changing the allowed networks closes a connection only when its address is no longer allowed by the rule after the change.

The address it checks is the one the deployment sees for the member's computer. That address, and the "last address" of each device in the Console, are right only when the deployment's `AF_TRUSTED_PROXY_HOPS` equals the number of proxies in front of the Control Plane. If it is lower than that number, every device shows the proxy's address and a network rule matches the proxy, not the member (for example `127.0.0.1`, when the value is `0` and the connection's peer is `127.0.0.1`). If it is higher, the address can come from outside the trusted path. Ask the deployment administrator to check it ([Pass the real client address](../../operate/secure/workspace-ssh.md#what-the-proxy-in-front-must-do)). A rule that cannot be read or parsed refuses, and no role is exempt, a deployment administrator included. A member whose computer is outside the allowed networks gets `not allowed`, and the approval page says `Cannot allow this`. That page says the same when the sign-in provider or the switch is the reason.

## The idle-stop hold

An open SSH connection keeps the workspace from idle auto-stop, but only for a fixed maximum of 8 hours. The clock starts at the first connection after the workspace started. Keepalives, new connections and reconnects do not extend it. After it ends, the connections no longer count as use, and a new connection does not restart the idle clock. The normal idle-stop rules then decide and a stop closes the connections ([Stop workspaces left idle](../resources/idle-stop.md)). The member sees the hold in the Console, under Settings → Connections → Access from outside → Workspace SSH, and can renew it for another 8 hours or end it ([See and change how long SSH keeps the workspace awake](../../user/workspace/ssh-devices.md#see-and-change-how-long-ssh-keeps-the-workspace-awake)). The idle-stop outlook you see in the member detail has no separate label for it: it says that someone is working there.

## Read the audit log

[The audit log](../audit.md) records what happens. Enter `ssh` in its search box to find the SSH entries. No credentials and no connection contents are recorded.

| Action | When | Target and detail |
|---|---|---|
| `tenant.ssh` | You turn the setting on or off. | Detail `enabled=true` or `enabled=false`. |
| `ssh.device.register` | The helper redeems the approval, a moment after the member presses "Allow". | The device; the key fingerprint. |
| `ssh.device.revoke` | A device is revoked: a member signs out, you turn SSH off, a member is removed, or a used approval code is presented again with a valid signature by the approved key. | The device; the reason. The actor is the member for a sign-out, and the system for the other cases. |
| `ssh.stream.open` | A connection is admitted. | The device; the workspace and the address it came from. |
| `ssh.stream.close` | A connection ends. | The device; the workspace, how long it lasted and why it ended. |
| `ssh.stream.deny` | A connection is refused because the tenant switch, the membership or the network rule says no, or because the workspace's host key changed and is held. | The device; the reason. |
| `ssh.hostkey.deny` | A member's `af-ssh-helper trust` is refused for the switch, the membership or the network rule. A held key is not a refusal there: `trust` is answered and says it is held. | The device; the reason. |
| `ssh.hostkey.approve` | A member approves their workspace's changed host key. | The workspace; the old and the new fingerprint. |
| `ssh.hold.renew`, `ssh.hold.release` | A member renews or ends the time SSH connections may keep their workspace awake. | The workspace; for a renewal, until when. |

Not every refusal is recorded. An unknown device, a bad signature, a replayed request, a workspace that is not running and a helper that is too old leave no entry. Only the workspace on an open or close entry is named; a refusal names the reason, not the workspace.

## Windows PCs that block the helper

On a Windows PC with the attack surface reduction (ASR) rule "Use advanced protection against ransomware" turned on, members cannot start the helper. The rule is part of common security baselines. `af-ssh-helper version` fails with `Access is denied`, the installer says the file "was installed but could not be started", and Windows Security → Protection history shows `powershell.exe` blocked by that rule, with `af-ssh-helper.exe` under `%LOCALAPPDATA%\af-ssh-helper\bin` as the affected item.

The rule blocks executables with no established reputation. The helper's Windows builds are not signed with a code-signing certificate (Authenticode), and a freshly released file has no prevalence, so every new helper version can be blocked until its reputation builds. Signing is not done yet.

On a PC that your organization manages (Microsoft Entra, Intune), add the member's install folder, `%LOCALAPPDATA%\af-ssh-helper\bin`, to the ASR exclusions of the policy that sets the rule. A member can add the folder on the PC, as [Fix a Workspace SSH connection that fails](../../user/troubleshooting/ssh.md#installing-on-windows) describes. In a check on an Entra-joined PC, the PC accepted such an exclusion and the helper then ran, but whether device management later overwrites it was not checked. Until the policy has the exclusion, treat a member's local one as temporary.

## What this release does not do

- The idle-stop outlook does not name SSH as what holds a workspace, and an administrator cannot renew or end a member's hold, or revoke one member's device. A member revokes their own in the Console or with `af-ssh-helper logout`; you can turn the switch off or remove the member.
- An administrator cannot approve a changed workspace host key. The member approves their own in the Console ([Host key changed](../../user/workspace/ssh-devices.md#host-key-changed)); until then that member's new connections are refused.
- The install command the Console shows carries the helper's channel address, which the Control Plane reports. A deployment that mirrors the helper's files sets that address with `AF_SSH_HELPER_INSTALL_URL` ([Install the helper](../../operate/run/ssh-helper.md#a-deployment-that-mirrors-the-files)); otherwise it is the project's own channel.
- It does not end processes a client started.
