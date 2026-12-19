---
audience: "members whose SSH connection to their workspace, or a step of setting it up, fails"
source_of_truth: "the messages `af-ssh-helper` and `ssh` print, and the Console's Workspace SSH setting"
---

# Fix a Workspace SSH connection that fails

English | [日本語](ssh.ja.md)

Find the line in the output, then read across to the cause and the fix. `ssh` itself only says that the connection closed. The reason is the `af-ssh-helper:` line printed just above it, so read that one. Refusals print a sentence for the common statuses (401, 403, 404, 429) and the status number with a known error code for the rest. Setup steps are in [Connect to your workspace over SSH](../workspace/ssh.md).

## Signing in

| What you see | Cause | Fix |
|---|---|---|
| `not signed in; run: af-ssh-helper login <https://your-agent-fleet>` | This computer is not registered as a device, or it was signed out. | Run `af-ssh-helper login https://af.example.com` with your own address. `login` and `connect` always need the address. |
| `already signed in to … ; run: af-ssh-helper logout … (or logout --local) first` | This computer still holds a record of a device for this address, even if the server ended it (expired, revoked). | If it still works, use it. Otherwise sign out with `af-ssh-helper logout <address>`, or with `logout --local <address>` if the server no longer accepts the device, then run `login <address>`. |
| `"…" is not an Agent Fleet address` or `http:// is only allowed to this machine; use https://` | The address is not the bare `https://` address of your Agent Fleet. | Use only the origin, such as `https://af.example.com`, without a path. |
| `Could not open a browser (…).` | The helper could not start a browser. It still printed the address of the approval page, as it does on every run. | Open the printed address in a browser on the same computer, within 5 minutes. |
| The approval page says `Cannot allow this` (SSH is not enabled for your tenant, or not from where you are connecting) | Your tenant administrator has not turned Workspace SSH on, or the tenant's allowed networks or its sign-in provider rule refuse the address or the way you signed in. | Ask your tenant administrator ([Allow Workspace SSH for a tenant](../../admin/access/workspace-ssh.md)). |
| The approval page says `This page cannot be used` | The page expired or was already used. | Run `af-ssh-helper login` again. |
| `timed out waiting for the approval; run login again` | The helper did not receive the approval within 5 minutes: "Allow" was not pressed, or no browser opened and the printed address was not opened (for example on a Linux computer without a desktop, or in a remote shell), or the browser is on another computer, or something blocks the local port. | Run `login` again from a terminal in the desktop session of the computer that has the browser (not in a remote shell), open the printed address there if no page appears, and press "Allow" right away. |
| `the approval was not accepted (it lives 30 seconds and works once); run login again` | The code that follows the approval expired or was used. | Run `login` again. |
| `af-ssh-helper is too old` on the approval page, or `this helper (…) is older than the server accepts` | Your Agent Fleet no longer accepts this helper version. | Run `af-ssh-helper update`, then try again. |
| `cannot reach https://… : …` with a certificate message such as "expired or not yet valid" | The computer's clock is far off, so the certificate does not verify. | Fix the computer's date and time. |
| `cannot reach https://… : …` otherwise | No network, or a proxy or firewall that blocks the address. | Check you can open the Console from this computer. The helper uses the system's proxy settings (`HTTPS_PROXY`) for the connection itself. |

## Pinning the host key

| What you see | Cause | Fix |
|---|---|---|
| `Next: start your Workspace once if it has never run, then run: af-ssh-helper trust …` | `login` could not pin the key. The workspace has never started, its key is held for approval, or the lookup failed for a moment. | Run `af-ssh-helper trust <address>` and follow its answer: start the workspace once, ask your administrator, or run it again. |
| `the Workspace has never started, so there is no host key to pin; start it once from the Console, then run: …` | The same, seen from `trust`. | Start the workspace once, then run `trust` again. |
| `The Workspace is still starting and its host key is being checked; waiting up to 30 seconds.`, and after that `the Workspace is still starting and its host key is being checked; wait a little, then run: af-ssh-helper trust …` | The workspace has just started, and Agent Fleet has not yet checked its host key. `trust` (and the pinning at the end of `login`) waits and asks again for up to 30 seconds in total. If the key is still not checked, `trust` ends with exit code 3. `login` ends with 0, because the sign-in itself is done, and prints the same line. | Wait a minute and run `af-ssh-helper trust <address>` again. |
| `the Workspace's host key has changed and is held: it has to be approved in the Console … before it can be pinned` | A different key appeared and nobody has approved it. | Ask your administrator. See [Host key changed](../workspace/ssh-devices.md#host-key-changed). |
| `A different host key is already pinned.` with a `pinned:` and an `offered:` fingerprint | The key on record differs from the one you pinned. | Check the offered fingerprint with your administrator, then run the `trust … --replace <fingerprint>` command the helper printed. |
| `no host key is pinned for …; run: af-ssh-helper trust …` | `ssh` ran before the key was pinned. | Run `af-ssh-helper trust`. |

## Connecting

| What you see | Cause | Fix |
|---|---|---|
| `the Workspace is not running; start it in the Console and try again` | The workspace is stopped, or was already running before SSH was turned on for the deployment. | Start it in the Console. If it already runs, stop it and start it again. |
| `connect: not allowed (Workspace SSH is off for your tenant, or your network or sign-in provider is not permitted)` | The tenant's switch is off, you were removed from the tenant, or the tenant's allowed networks refuse your address. (The message also names the sign-in provider, but a connection checks only the address.) | Ask your tenant administrator. If you use a VPN, try from an allowed network. |
| `connect: the server does not accept this device (revoked, expired, or the clock is far off); run: af-ssh-helper logout --local, then login again` | The device was revoked (you signed out, an administrator turned SSH off, or you were removed) or it expired (30 days unused, 90 days after sign-in). A clock that is far off also causes this, though the helper corrects for it once by itself. | First check the computer's date and time and try again: deleting the key for a clock problem throws away a device that is still valid. If the clock is right, run `af-ssh-helper logout <address>`. If `logout` answers `the server does not accept this device` as well, check the time and the address again, and try once more: the same answer comes when the server cannot verify the request, so it does not prove the device is gone. Use `logout --local <address>` only if it is still refused and you are going to sign in again. The device may stay valid on the server. For any other failure of `logout` (too old, too many requests, a server error), update, wait or retry first, because `--local` deletes the key and leaves a valid device on the server. Then run `af-ssh-helper login <address>`. If the approval page then says `Cannot allow this`, the tenant's switch, allowed networks or sign-in provider rule refuses you. |
| `connect: this Agent Fleet does not serve Workspace SSH` | The address is right but the deployment has SSH off. | Ask the deployment administrator. |
| `the Workspace's host key changed and is held; an administrator has to approve it in the Console` | The workspace presented a key different from the one on record. | Ask your administrator. |
| `connect: the server answered 503 workspace_unavailable`, or `connect: the server answered 502` | The workspace is still starting, or its SSH endpoint does not answer. The plain `502` means Agent Fleet could not connect to the workspace at all. | Wait a minute and try again. If it persists, restart the workspace. |
| `connect: the server answered 503 unavailable` | Agent Fleet could not read what it needs. | Try again shortly, and tell the deployment administrator if it persists. |
| `connect: too many requests; wait a moment and try again` | The device already has 8 connections open on the same Control Plane instance, or sent a burst of requests. | Close a connection you do not use, wait, and try again. |
| `this helper (…) is older than the server accepts (minimum …, latest …); run: af-ssh-helper update` | The helper is below the version Agent Fleet requires. | Run `af-ssh-helper update`. |
| `refusing to use the device key: …` | The key file is damaged or readable by other users. | Run `af-ssh-helper logout --local` and sign in again. |
| On Windows, `ssh` prints `Load key "…": invalid format`, then `Permission denied (publickey)` | Helper 0.1.0 stored the device key in a format (PKCS #8) that the OpenSSH shipped with Windows cannot read. Helper 0.1.1 stores it in OpenSSH's own format, and converts a key file made by 0.1.0 the first time it uses it, with the same key, so the device stays registered. | Run `af-ssh-helper update`, then run `ssh` again. `ssh` starts the helper before it reads the key, and the new helper converts the file the first time it loads the key (`connect`, `trust`, `logout` and `uninstall` do), so you do not sign in again. If several connections start at once, one of them may still read the old file and print the same error: wait a moment and run `ssh` again. `logout --local` deletes the key and converts nothing. Going back to helper 0.1.0 on purpose is not possible with a converted key: that version cannot read it, so sign in again if you do. |
| `af-ssh-helper: could not convert the device key to the OpenSSH format: …` | The helper could not replace the old key file. Another program may be holding it open, or the folder may not be writable. The old file is left as it was and still works for the helper. | Try again after closing the program that holds it. If it keeps failing, run `af-ssh-helper logout --local` and sign in again. |
| `ssh` prints `WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!` or `Host key verification failed.` | The workspace presented a key other than the pinned one. | Follow [Host key changed](../workspace/ssh-devices.md#host-key-changed). Do not accept it by editing a `known_hosts` file. |
| `ssh` reports `Bad configuration option: knownhostscommand` for the `af-workspace` block | Your OpenSSH is older than 8.5. | Install OpenSSH 8.5 or newer. Until then ssh fails for every host that reads the file. |
| `connection lost: nothing received from the server for too long` | The network dropped or stalled for 90 seconds. | Connect again. |
| An open connection ends by itself | The workspace stopped, you or an administrator revoked the device, or the tenant switch went off. A revocation closes connections within 60 seconds. | Start the workspace, or sign in again. |

## The `af-workspace` entry

| What you see | Cause | Fix |
|---|---|---|
| `not writing without confirmation; run it in a terminal, or add --yes` | `config --write` ran without a terminal to ask in. | Run it in a terminal, or add `--yes`. |
| `--name must be a plain host alias (letters, digits, . _ -)` | The name has other characters. | Choose a plain alias. |
| `Could not confirm the revocation: …` followed by `The device was NOT confirmed revoked` | `logout` could not get a confirmation. The text after `Could not confirm the revocation:` says why: no connection, a server error, `too many requests`, or `older than the server accepts`. The message points to the Console's device list. | Fix what that text says (go online, wait, or run `af-ssh-helper update`) and run `logout` again. If you cannot, or the computer is lost, revoke the device under Settings → Outside access → MCP tokens & apps, "**SSH devices**", with "**Revoke**" ([Revoke a device in the Console](../workspace/ssh-devices.md#revoke-a-device-in-the-console)). Run `af-ssh-helper logout --local` only to delete the key from a computer you still hold. It leaves the device valid on the server. To end every device of the tenant at once, a tenant administrator can turn Workspace SSH off ([Allow Workspace SSH for a tenant](../../admin/access/workspace-ssh.md#turn-it-off)). |
