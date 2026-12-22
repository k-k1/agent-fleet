---
audience: "members, administrators and scripts that use `af-ssh-helper`, the program that connects a member's computer to a workspace over SSH"
source_of_truth: "`af-ssh-helper` itself (`ssh-helper/`); `af-ssh-helper` with no argument prints the usage"
---

# SSH helper reference

English | [日本語](ssh-helper.ja.md)

`af-ssh-helper` runs on a member's own computer. It signs the member in, keeps the device key and the workspace's host key, and is the OpenSSH `ProxyCommand` that carries the SSH bytes through the Control Plane. It does not implement SSH. How to use it is in [Connect to your workspace over SSH](../user/workspace/ssh.md), and the wire contract is in [Workspace SSH reference](workspace-ssh.md).

## Commands

`origin` is the address of your Agent Fleet, such as `https://af.example.com`, an origin with no path. Only `https` is accepted, and `http` only for a loopback IP address such as `127.0.0.1` (the name `localhost` is refused). `login` and `connect` always need it. `trust`, `config` and `logout` may leave it out while the computer holds exactly one device; name it whenever the computer may be signed in to more than one deployment or tenant. `slug` is a tenant's slug (lower-case letters, digits and hyphens, at most 40), the name in its `/login/<slug>` address. A computer holds one device per tenant of an address.

| Command | What it does |
|---|---|
| `login <origin> [--tenant <slug>]` | Makes a key, opens the browser on the approval page and always prints that page's address once (a started browser can still show nothing, for example in a headless shell; the page has to be opened on the same computer, because the approval returns to `127.0.0.1`), receives the one-time code on a loopback port, registers the device, and pins the host key when Agent Fleet already has one. The first key it pins is taken from Agent Fleet's HTTPS answer, and an existing pin is never changed by `login`. Waits 5 minutes at most for the browser to send the approval back, whether or not "Allow" was pressed. When `SSH_CONNECTION` or `SSH_TTY` is set in its environment, it also says that it runs in a remote shell and prints the `ssh -L 127.0.0.1:<port>:127.0.0.1:<port> <user>@<this host>` command to run on the member's own computer ([Sign in from a remote shell](../user/workspace/ssh.md#sign-in-from-a-remote-shell)). Refused while a device for that origin (and, with `--tenant`, that tenant) exists on the computer, even one that has expired on the server; without `--tenant` the message says how to add another tenant. `--tenant` opens the approval page for that tenant alone and needs a server that names the tenant of a device. The device it stores is checked against the answer, and one that cannot be stored is revoked again. The first tenant of an address keeps the address's folder; others go to `tenants/`. |
| `trust [origin] [--tenant <slug>] [--replace <fingerprint>]` | Asks Agent Fleet for the workspace's host key and pins it when nothing is pinned. While the workspace has just started and Agent Fleet has not checked its key yet, it waits for the interval the server names (1 to 10 seconds, signing every new request again) for up to 30 seconds in total (requests included), then ends with code 3. `login`'s own pinning waits the same way, and `login` still ends with 0. Ctrl-C ends the wait at any point. With a different key pinned it shows both fingerprints and changes nothing. `--replace` takes the offered fingerprint and replaces the pin only while it is still the one shown. |
| `config [origin] [--tenant <slug>] [--name <alias>] [--write [--yes]]` | Prints the OpenSSH `Host` block. `--write` shows it, asks for confirmation in a terminal (`--yes` skips) and puts it at the top of `~/.ssh/config`, replacing a block of the same name. The alias defaults to `af-workspace` for the first tenant of an address and `af-workspace-<slug>` for the others. Before it replaces a block whose `ProxyCommand` names another address or tenant, or one it cannot read, it warns, and `--yes` still writes. |
| `connect <origin> [--tenant <slug> --membership <id>]` | The `ProxyCommand`. The two options, written by `config` for a device that has a label, name the device to sign with; they are checked against the local store before anything is signed, and a block without them means the address's first tenant. It never asks. OpenSSH runs it; you do not. Prints nothing on stderr when it works. Reads local state and never writes `known_hosts`; the only file it may write is the device key, once, to convert a key made by helper 0.1.0 (it says so on stderr if that fails). It refuses when no host key is pinned. |
| `logout [origin] [--tenant <slug> \| --fingerprint <fp>] [--local]` | Revokes this device on the server, then deletes the key. Without the server's confirmation it keeps the key and offers `--local`. `--local` deletes the key without asking the server. `--fingerprint` names a device by its key. A key with no device record (an interrupted sign-in) is deleted without asking the server. A quarantined device that has a valid record is revoked on the server first and deleted only when that is confirmed, like any other. A damaged record is deleted only with `--local`. Two folders that show the same fingerprint are never removed automatically. The tenant's folder, `slot.json`, pin, owner line and the address's claim stay. |
| `update [--check]` | Replaces the program with the newest release of its channel. `--check` only says whether there is one. |
| `uninstall [--keep-known-hosts]` | Replaces the store's epoch token first, so a sign-in waiting in its browser fails closed, then revokes every device of every address and tenant it can reach, then removes the helper's files, the blocks `config --write` added, and the program. A revocation it cannot confirm is reported, and the removal goes on. It stops partway when a `login` or `logout` is running, and warns when it cannot clean the ssh configuration or delete the program. |
| `version [--json]` | Prints `af-ssh-helper <version> (<os>/<arch>)`. `--json` prints one line `{"version","releaseKey","updateURL"}` with the values compiled in. |

A `--flag` may come before or after the origin. `trust`, `config` and `logout` given several candidates (several tenants or addresses) and no selector ask in a terminal (a number picks one, an empty answer or `q` cancels, exit code 2) and without one print a command for each candidate (naming it with `<origin> --tenant <slug>` or `<origin> --fingerprint <fp>`, and keeping the other options you typed), exit code 2. A device that no command can single out (its record is damaged, or it is not labelled and another device has the same address) gets no command: the list says to choose it by number in a terminal. With no device that matches, they exit 3 and list this computer's devices only.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Done. |
| 1 | Failed for any other reason. |
| 2 | Wrong usage. |
| 3 | Not signed in, nothing pinned, the device key cannot be used, or (`trust`) the Workspace's host key is still being checked after the wait. |
| 4 | The server answered and refused. |
| 5 | The helper is older than the server accepts. |
| 6 | The server could not be reached. `update` also uses 6 when it gives up after its four attempts, even when the server only answered with an error such as 503 (see [Updates](#updates)). |

## Output

- Messages have one shape: the result (`OK  …`) or the reason, then details, then what to do next; several steps are numbered. A URL or a command is alone on its line, between blank lines and without punctuation after it, so it can be selected and pasted. The helper's own words are ASCII. A script should read the exit code, not the text. The exception is `config` without `--write`, which prints only the block, so `>>` can append it.
- A suggested command names the helper by its full path (quoted for the shell; in PowerShell as `& '…'`) when `af-ssh-helper` on your `PATH` is not the program that is running, or is not on it. What is on the `PATH` is compared as a file and never executed. On Windows such a command is for PowerShell, not `cmd.exe`, and the message says so.
- When a command cannot be written so that it pastes back (a value or the helper's own path holds a control or invisible character), no command is printed: a line says why and shows the value escaped. Names and other text that come from a server, a record or an argument are escaped the same way.
- `config --write` shows its paths and the block escaped in the same way; what it writes is unchanged. For a folder name of that kind the installers print no command either, and show `?` in place of those characters.
- A command prints a hint when Agent Fleet announced a newer helper, after the reason when it fails: `af-ssh-helper <version> is available (this is <version>). To update:` and the `update` command. `connect` never prints it when the connection works, because some clients merge its stderr into the transport.
- A refusal of a signed request prints a sentence for 401, 403, 404 and 429, and otherwise the HTTP status with a known error code if the body had one. It never prints the body.
- The `Could not confirm the revocation` message points to the Console's device list. For a lost computer revoke the device there ([Revoke a device in the Console](../user/workspace/ssh-devices.md#revoke-a-device-in-the-console)).
- The messages and what to do about each are in [Fix a Workspace SSH connection that fails](../user/troubleshooting/ssh.md).

## The `~/.ssh/config` block

`config --write` adds this block, between its marker comments, at the top of the file. A block placed after an earlier `Host *` would lose to it, because `ssh` uses the first value it finds. The paths are those of the computer; this example is for Linux.

```
# >>> af-ssh-helper af-workspace >>>
Host af-workspace
  User dev
  ProxyCommand '/home/me/.local/bin/af-ssh-helper' connect 'https://af.example.com' --tenant 'team-a' --membership 'mem_1'
  IdentityFile "/home/me/.config/af-ssh-helper/origins/<host>-<hash>/key"
  IdentitiesOnly yes
  HostKeyAlias af-ssh-af.example.com-<hash>
  UserKnownHostsFile "/home/me/.config/af-ssh-helper/known_hosts"
  GlobalKnownHostsFile "/home/me/.config/af-ssh-helper/known_hosts"
  StrictHostKeyChecking yes
  UpdateHostKeys no
  VerifyHostKeyDNS no
  CheckHostIP no
  KnownHostsCommand none
Host *
# <<< af-ssh-helper af-workspace <<<
```

- `--tenant` and `--membership` in the `ProxyCommand` appear for a device that has a label. A block written by helper 0.1.x has neither, still works, and means the address's first tenant. The `Host` name, `IdentityFile` and `HostKeyAlias` of another tenant of the same address are `af-workspace-<slug>`, the tenant's own key and its own alias (`af-ssht-…`).
- The helper's own `known_hosts` is both the user and the global list, so no other source of host keys is consulted. The trailing `Host *` ends the block so that lines the file had before its first `Host` keep applying to every host.
- `KnownHostsCommand none` needs OpenSSH 8.5 or newer on the computer. An older `ssh` rejects the option, and then fails for every host that reads the file.
- Only the helper's `known_hosts` may hold plain `<name> ssh-ed25519 <key>` lines (and comments). Any other line, or a file over 1 MiB, makes the helper refuse to pin.
- `config --write` touches no other line of `~/.ssh/config`. `uninstall` removes the blocks it added.

## What it keeps

All of it is under the user configuration directory (`~/.config` on Linux, `~/Library/Application Support` on macOS, `%AppData%` on Windows), in `af-ssh-helper/`.

| Path | Content |
|---|---|
| `known_hosts` | The pinned host keys. |
| `origins/<host>-<hash>/key` | The device's ed25519 private key as an unencrypted OpenSSH private key (the file `ssh` reads as `IdentityFile`), readable by the user only (an access list on Windows). The helper refuses a key that is wider. A PKCS #8 file written by helper 0.1.0 is read, and rewritten in this form the first time a command loads the key. Helper 0.1.0 cannot read the rewritten file. |
| `origins/<host>-<hash>/device.json` | The device id, name, fingerprint, the `HostKeyAlias`, and for a labelled device its membership id, tenant slug and slot. |
| `origins/<host>-<hash>/origin.json` | The claim: which tenant's device holds the address's own folder and alias. Written by `login`, `trust` and `config` only. |
| `origins/<host>-<hash>/tenants/<slug>-<hash>/` | The `key`, `device.json` and `slot.json` (origin, membership, slug) of every other tenant of the address. |
| `epoch` | A random token, never removed. `login` compares it before and after the browser; `uninstall` replaces it before removing anything. |

A tenant has one device and one pin. `HostKeyAlias` is `af-ssh-<host>-<hash of the origin>` for the address's first tenant and `af-ssht-<host>-<slug>-<hash>` for the others. The owner lines in `known_hosts` (`# af-ssh-helper owner <alias> <origin> <membership id>`) record which tenant a pinned key belongs to. Lock files stay after `uninstall` on purpose.

## Updates

A release build carries a release public key and a channel address, set when it is built. `update` fetches `manifest.json` and `manifest.json.sig`, verifies the ed25519 signature over `af-ssh-helper-release/v1`, a line feed and the exact manifest bytes, refuses a version that is not newer, downloads the file for its OS and architecture, checks its size and SHA-256, and replaces the program. On Unix it renames the new file into place. On Windows it renames the running file to `.old` and removes it at the next start.

`update` tries each request again (the manifest, its signature and the file) when the connection breaks or times out, when the body stops halfway, or when the server answers 408, 429 or 5xx (500 to 599): up to four attempts in all, waiting 2, 4 and 6 seconds in between, like the installers (`AF_SSH_HELPER_RETRY_DELAY` is the first wait in seconds, a whole number from 0 to 999). Only network failures are retried. Any other answer (a 404 or another 4xx), an untrusted certificate, a redirect that is not `https` or cannot be followed, a body that comes back compressed and every failed check (size, SHA-256, signature, version) are final. The helper asks for plain (uncompressed) answers, so it cannot update from a mirror that compresses them anyway. A download that is tried again starts from the beginning into a new file, so only a complete file that passed the size and SHA-256 checks is ever installed. Every request has its own time limit, 30 seconds for the manifest and its signature and 10 minutes for the file. With the default delays, the downloads and the waits between attempts add up to about 45 minutes at most; a larger `AF_SSH_HELPER_RETRY_DELAY` lengthens only the waits (at 999, the three waits before one request's last attempt take about 100 minutes). Ctrl-C stops a download and the wait between attempts. It does not shorten the wait for another update's lock, which is at most one minute. When the attempts are used up the exit status is 6 and the message says what happened in plain words, for example `cannot fetch the release manifest: the release host closed the connection (4 attempts)`, followed by `Running update again usually works:` and the `update` command. For a network failure the system's own text follows on a second line (`details: …`), without addresses: IP addresses, host names with a port and the name that was looked up are left out. A failure that is only an HTTP answer, such as `the release host answered 503`, has no second line.

`AF_SSH_HELPER_UPDATE_URL` overrides the channel (an `https` address of `manifest.json`). A build without a release key does not update, and neither does a development build. `update` refuses when the installed file differs from how it was when the process started.

The release manifest is `{"version","released","files":[{"os","arch","name","url","sha256","size"}]}` with `os` one of `linux`, `darwin`, `windows` and `arch` one of `amd64`, `arm64`; the file name has `.exe` after it on Windows.

### Downgrading

From 0.2.0 on the helper keeps one device per tenant, in `tenants/` under the address's folder. 0.1.x cannot see those folders. Do not install 0.1.x over it while several tenants are signed in: the older `uninstall` leaves those keys on disk without revoking them, and unless `--keep-known-hosts` is given it also removes the shared `known_hosts` (the pins and owner lines of every tenant) and every `config --write` block. Sign out of the extra tenants with `logout --tenant <slug>` first.

## Install

The install commands, the channel and how a deployment mirrors the files are in [Serve and update the SSH helper](../operate/run/ssh-helper.md). The installers put the program in `~/.local/bin` (`%LOCALAPPDATA%\af-ssh-helper\bin` on Windows), need OpenSSH 8.1 or newer to verify the signature, and install without administrator rights. A helper built from source (`go build` in `ssh-helper/`) works for sign-in and `connect`, and does not update.
