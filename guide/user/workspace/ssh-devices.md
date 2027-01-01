---
audience: "members who use SSH to their workspace and need to update the helper, see what keeps the workspace awake, handle a changed host key, sign a computer out or remove the helper"
source_of_truth: "the `af-ssh-helper` commands `trust`, `logout`, `update` and `uninstall`, and the Console's Workspace SSH setting"
---

# Update, sign out and manage your SSH devices

English | [日本語](ssh-devices.ja.md)

Each computer you sign in with `af-ssh-helper login` is a device. It has its own key and its own sign-in, and you manage it with the helper's commands. This page covers keeping the helper current, what a changed host key means, and ending a device.

## Devices

- Every computer has its own device. Signing in on a second computer does not affect the first.
- A device belongs to your membership in one tenant, and so to one Agent Fleet address. A computer holds one device per tenant of an address: a second `login` for the tenant that is already signed in is refused until you sign out of it, and `login <address> --tenant <slug>` adds another tenant ([Several tenants and several addresses](ssh.md#several-tenants-and-several-addresses)).
- A device ends by itself after 30 days without use, and in any case 90 days after it signed in. The record on your computer stays, so `af-ssh-helper login` alone says `already signed in`. Sign out first with `af-ssh-helper logout https://af.example.com` (add `--tenant <slug>` when the address has several devices, and use `logout --local` if the server no longer accepts the device), then run `login https://af.example.com` again.
- The device key stays on the computer, readable only by your user, and has no passphrase. Anyone who copies it can act as that device until it is revoked.
- The Console lists your devices (see [Revoke a device in the Console](#revoke-a-device-in-the-console)). For a computer you no longer control or whose key may have been copied, revoke its device there. Your other computers keep working.

## Revoke a device in the Console

Open Settings → Connections → Access from outside → Workspace SSH. The "**SSH devices**" list shows only the devices of the tenant on screen, so switch tenants to see the others. It shows the computers you signed in with `af-ssh-helper login`. The page is absent when this deployment does not offer Workspace SSH. It says "Computers you signed in with af-ssh-helper so they can connect to your Workspace over SSH. If you lose one, revoke it here." and, with none, "No computers have signed in."

Each row shows the device's name and key fingerprint, "**OS**", "**Helper**" (the helper's version), "**Last used**" (or "Never used"), "**Last address**" and "**Status**": "**Active**", "**Expired**" or "**Revoked**". Expired and revoked rows are shown dimmed. An expired device has passed its idle or absolute deadline and cannot connect. Expired and revoked devices stay in the list for 7 days after they end, and then disappear.

To end a device, press "**Revoke**" on its row. The Console asks "**Revoke this device?**": its open connections close within about 60 seconds, it cannot connect again, and to use that computer again you sign in on it and approve it anew. Processes it already started in your workspace keep running. Confirm with "**Revoke**". Revocation is permanent.

Revoking in the Console does not touch the computer. On a computer you still hold, run `af-ssh-helper logout` to delete its key; it still works for a device that is already revoked.

## Sign out

```
af-ssh-helper logout
```

The helper asks Agent Fleet to revoke this device, and deletes the key only when Agent Fleet confirmed. Connections the device has open close. Revocation is permanent: signing in again makes a new device with a new key. The pinned host key is kept.

When this computer has several devices, name the one to end: `af-ssh-helper logout https://af.example.com --tenant team-b`. Without a name, `logout` asks in a terminal (a number picks the device, an empty answer or `q` cancels, and nothing is changed), and without a terminal it prints the candidates, one `<address> --tenant <slug>` per line, and stops with exit code 2. A key with no device record (a sign-in that stopped halfway) is listed as `<address> --fingerprint <fp>`: `logout <address> --fingerprint <fp>` deletes that key from this computer and asks no server. A device made by an older helper that the address's records no longer allow is listed the same way, but it has a record, so `logout` revokes it on the server first and keeps its key if that is not confirmed, as for any device. A damaged record cannot be used to ask the server: `logout <address> --local` deletes it. When two folders show the same fingerprint, nothing is removed automatically. Signing out one tenant leaves the others, the pinned host keys and the tenant's place in the helper's files as they were, so signing in to it again goes back where it was.

If the server cannot confirm the revocation (the computer is offline, the server answers an error or `too many requests`, or the helper is too old), the helper says `The device was NOT confirmed revoked` and keeps the key. The device stays valid until it is revoked another way: for a computer you cannot reach, revoke it in the Console as described above. Fix the cause the message names (go online, wait, or run `af-ssh-helper update`) and run `logout` again. To delete the key from this computer anyway, run `af-ssh-helper logout --local`. That does not tell Agent Fleet, so the device still counts as valid there.

A device that was revoked already, because the tenant turned Workspace SSH off or you were removed from the tenant, still signs out normally: `logout` deletes the key. If it answers that the server does not accept this device, first check the computer's time and that the address is the right one, and try again. The same answer comes when the server cannot verify the request, so it does not prove the device is gone. If it is still refused and you are going to sign in again, run `af-ssh-helper logout --local`. A device the server did not confirm may stay valid there. Sign in again once Workspace SSH is on again.

## See and change how long SSH keeps the workspace awake

An open SSH connection keeps your workspace from idle auto-stop for up to 8 hours, counted from the first connection after the workspace started. Settings → Connections → Access from outside → Workspace SSH shows this under "**SSH and your Workspace**": whether an open connection is keeping the workspace awake now, and until when. A running session or other work can keep it awake too, and is not shown there.

- **To get the full time again,** press "Renew for 8 hours from now". Connections that are already open count again. The button appears once a connection has been opened since the workspace started.
- **To let the workspace stop as usual,** press "**Stop keeping awake**" and confirm. Your connections stay open but stop counting as use within about 20 seconds, and so do new ones, until you renew or the workspace starts again. If nothing else keeps it awake, the workspace stops after its usual idle time. That closes the connections and ends the processes in it.

The display can say that a connection is keeping the workspace awake for up to a minute after the last one closed.

## Host key changed

Your workspace has an SSH host key, and the helper pins it on your computer. `ssh` checks it on every connection, so a connection to a different server fails instead of reaching it.

When the key legitimately changes, Agent Fleet holds the new key until it is approved. While it is held, new connections are refused with `the Workspace's host key changed and is held; an administrator has to approve it in the Console`, and `trust` answers that it cannot pin. The message says "an administrator", but you approve the key of your own workspace yourself, and an administrator cannot do it for you. The key survives **Recreate** and **Clean home**, so this is rare.

1. Open Settings → Connections → Access from outside → Workspace SSH. "**SSH and your Workspace**" says that the host key changed and shows the recorded and the new fingerprint.
2. Think about why it changed. Files in your home directory that were deleted or restored are a good reason. If you know of none, do not approve it, and tell your administrator.
3. Press "**Approve the new key**" and confirm. New connections are accepted again. If the key changed once more in the meantime, nothing is approved and the Console shows the current state. Just after a start the button is disabled until the workspace's current key has been checked, normally for a few seconds.
4. On each of your computers, replace the pinned key with the command below. The Console shows it with the fingerprint filled in.

When `ssh` itself stops with `WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!`, the key your workspace presented is not the pinned one. Do not remove the entry from a `known_hosts` file to make it go away. Run:

```
af-ssh-helper trust
```

It prints the pinned and the offered fingerprint. It changes nothing by itself. If you know why the key changed and the offered fingerprint is the one the Console shows under "**SSH and your Workspace**", replace the pin by naming that fingerprint:

```
af-ssh-helper trust --replace SHA256:…
```

The command replaces the pin only while it is still the one shown, and only when the fingerprint you typed is the offered one.

## Update the helper

```
af-ssh-helper update --check
af-ssh-helper update
```

`--check` says whether a newer release exists. `update` downloads it, checks its signature, size and checksum against the key built into your helper, and replaces the program. On Windows the old file is renamed to `.old` and removed at the next start. It never updates while a connection runs.

Other commands tell you when Agent Fleet knows a newer helper: `af-ssh-helper <version> is available (this is <version>). To update:`, followed by the `update` command. That is a hint and nothing stops working because of it. The deployment administrator can also set a minimum helper version, which is normally done only for a security fix or when an old protocol is dropped, and is announced first. A helper below it is refused with `this helper (…) is older than the server accepts`, and `update` fixes that.

A helper built from source has no release key and cannot update itself. Install a released build instead.

Running the install command again also upgrades the helper.

## Remove the helper

```
af-ssh-helper uninstall
```

It revokes every device (one per tenant and address) and removes the helper's keys, device records, pinned host keys and the `af-workspace` block that `config --write` added to `~/.ssh/config`. `--keep-known-hosts` keeps the pinned keys. It deletes the program too; on Windows it tells you which file to delete, because a running program cannot delete itself. A revocation it could not confirm is reported, and the files are removed anyway. If a `login` or `logout` is running at the same moment, `uninstall` stops partway and tells you to finish that first and run it again. If it cannot clean `~/.ssh/config` or delete the program, it says so and the rest is still removed.

## Where the helper keeps its files

Everything is in the `af-ssh-helper` folder of your user configuration directory: `~/.config` on Linux, `~/Library/Application Support` on macOS, `%AppData%` on Windows. The helper's `known_hosts` is in it, with one folder per Agent Fleet address holding the device key and its record. The first tenant of an address uses that folder; the others are in a `tenants` folder inside it, one folder each. An `epoch` file at the top is a random token that lets a sign-in notice that `uninstall` ran while its browser page was open. The only thing the helper writes elsewhere is the block in `~/.ssh/config`, between the lines `# >>> af-ssh-helper <name> >>>` and `# <<< af-ssh-helper <name> <<<`.
