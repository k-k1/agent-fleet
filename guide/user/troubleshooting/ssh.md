---
audience: "members whose SSH connection to their workspace, or a step of setting it up, fails"
source_of_truth: "the messages `af-ssh-helper` and `ssh` print, and the Console's Workspace SSH setting"
---

# Fix a Workspace SSH connection that fails

English | [日本語](ssh.ja.md)

Find the line in the output, then read across to the cause and the fix. `ssh` itself only says that the connection closed. The reason is the `af-ssh-helper:` line printed just above it, so read that one. Setup steps are in [Connect to your workspace over SSH](../workspace/ssh.md).

## Signing in

| What you see | Cause | Fix |
|---|---|---|
| `not signed in; run: af-ssh-helper login <https://your-agent-fleet>` | This computer has no device, or it was signed out. | Run `af-ssh-helper login https://af.example.com` with your own address. |
| `already signed in to … ; run: af-ssh-helper logout … (or logout --local) first` | `login` found a device for this address. | Use it as it is, or sign out first with `af-ssh-helper logout`. |
| `"…" is not an Agent Fleet address` or `http:// is only allowed to this machine; use https://` | The address is not the bare `https://` address of your Agent Fleet. | Use only the origin, such as `https://af.example.com`, without a path. |
| `Could not open a browser (…). Open this address on this machine, within a few minutes:` | The helper has no browser to start. | Open the printed address in a browser on the same computer. |
| The approval page says `Cannot allow this` (SSH is not enabled for your tenant, or not from where you are connecting) | Your tenant administrator has not turned Workspace SSH on, or the tenant's network or sign-in rules refuse where you are. | Ask your tenant administrator ([Allow Workspace SSH for a tenant](../../admin/access/workspace-ssh.md)). |
| The approval page says `This page cannot be used` | The page expired or was already used. | Run `af-ssh-helper login` again. |
| `timed out waiting for the approval; run login again` | Nobody pressed "Allow" within 5 minutes. | Run `login` again and press "Allow" right away. |
| `the approval was not accepted (it lives 30 seconds and works once); run login again` | The code that follows the approval expired or was used. | Run `login` again. |
| `af-ssh-helper is too old` on the approval page, or `this helper (…) is older than the server accepts` | Your Agent Fleet no longer accepts this helper version. | Run `af-ssh-helper update`, then try again. |
| `cannot reach https://… : …` with a certificate message such as "expired or not yet valid" | The computer's clock is far off, so the certificate does not verify. | Fix the computer's date and time. |
| `cannot reach https://… : …` otherwise | No network, or a proxy or firewall that blocks the address. | Check you can open the Console from this computer. The helper uses the system's proxy settings (`HTTPS_PROXY`) for the connection itself. |

## Pinning the host key

| What you see | Cause | Fix |
|---|---|---|
| `Next: start your Workspace once if it has never run, then run: af-ssh-helper trust …` | The workspace has no host key on record. | Start the workspace in the Console, wait until it runs, then run `af-ssh-helper trust`. |
| `the Workspace has never started, so there is no host key to pin; start it once from the Console, then run: …` | The same, seen from `trust`. | Start the workspace once, then run `trust` again. |
| `the Workspace's host key has changed and is held: it has to be approved in the Console … before it can be pinned` | A different key appeared and nobody has approved it. | Ask your administrator. See [Host key changed](../workspace/ssh-devices.md#host-key-changed). |
| `A different host key is already pinned.` with a `pinned:` and an `offered:` fingerprint | The key on record differs from the one you pinned. | Check the offered fingerprint with your administrator, then run the `trust … --replace <fingerprint>` command the helper printed. |
| `no host key is pinned for …; run: af-ssh-helper trust …` | `ssh` ran before the key was pinned. | Run `af-ssh-helper trust`. |

## Connecting

| What you see | Cause | Fix |
|---|---|---|
| `the Workspace is not running; start it in the Console and try again` | The workspace is stopped, or was already running before SSH was turned on for the deployment. | Start it in the Console. If it already runs, stop it and start it again. |
| `connect: not allowed (Workspace SSH is off for your tenant, or your network or sign-in provider is not permitted)` | The tenant's switch is off, you were removed from the tenant, or the tenant's network rule refuses your address. | Ask your tenant administrator. If you use a VPN, try from an allowed network. |
| `connect: the server does not accept this device (revoked, expired, or the clock is far off); run: af-ssh-helper logout --local, then login again` | The device was revoked (you signed out, an administrator turned SSH off, or you were removed) or it expired (30 days unused, 90 days after sign-in). A large clock error also causes this, though the helper corrects for it once by itself. | Run `af-ssh-helper logout --local`, then `af-ssh-helper login`. If the approval page then says `Cannot allow this`, Workspace SSH is off for your tenant. |
| `connect: this Agent Fleet does not serve Workspace SSH` | The address is right but the deployment has SSH off. | Ask the deployment administrator. |
| `the Workspace's host key changed and is held; an administrator has to approve it in the Console` | The workspace presented a key different from the one on record. | Ask your administrator. |
| `connect: the server answered 503 workspace_unavailable` | The workspace is still starting, or its SSH endpoint does not answer. | Wait a minute and try again. If it persists, restart the workspace. |
| `connect: the server answered 503 unavailable` | Agent Fleet could not read what it needs. | Try again shortly, and tell the deployment administrator if it persists. |
| `connect: too many requests; wait a moment and try again` | The device already has 8 connections open, or sent a burst of requests. | Close a connection you do not use, wait, and try again. |
| `this helper (…) is older than the server accepts (minimum …, latest …); run: af-ssh-helper update` | The helper is below the version Agent Fleet requires. | Run `af-ssh-helper update`. |
| `refusing to use the device key: …` | The key file is damaged or readable by other users. | Run `af-ssh-helper logout --local` and sign in again. |
| `ssh` prints `WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!` or `Host key verification failed.` | The workspace presented a key other than the pinned one. | Follow [Host key changed](../workspace/ssh-devices.md#host-key-changed). Do not accept it by editing a `known_hosts` file. |
| `ssh` reports `Bad configuration option: knownhostscommand` for the `af-workspace` block | Your OpenSSH is older than 8.5. | Install OpenSSH 8.5 or newer. Until then ssh fails for every host that reads the file. |
| `connection lost: nothing received from the server for too long` | The network dropped or stalled for 90 seconds. | Connect again. |
| An open connection ends by itself | The workspace stopped, you or an administrator revoked the device, or the tenant switch went off. A revocation closes connections within 60 seconds. | Start the workspace, or sign in again. |

## The `af-workspace` entry

| What you see | Cause | Fix |
|---|---|---|
| `not writing without confirmation; run it in a terminal, or add --yes` | `config --write` ran without a terminal to ask in. | Run it in a terminal, or add `--yes`. |
| `--name must be a plain host alias (letters, digits, . _ -)` | The name has other characters. | Choose a plain alias. |
| `Could not confirm the revocation: …` followed by `The device was NOT confirmed revoked` | `logout` could not reach Agent Fleet. | Try again when online. To delete the key anyway, run `af-ssh-helper logout --local`, and, if the key may have been copied, ask your tenant administrator to turn Workspace SSH off and on again, which revokes every device of the tenant. |
