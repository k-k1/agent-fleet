---
audience: "members, administrators and scripts that use `af-ssh-helper`, the program that connects a member's computer to a workspace over SSH"
source_of_truth: "`af-ssh-helper` itself (`ssh-helper/`); `af-ssh-helper` with no argument prints the usage"
---

# SSH helper reference

English | [日本語](ssh-helper.ja.md)

`af-ssh-helper` runs on a member's own computer. It signs the member in, keeps the device key and the workspace's host key, and is the OpenSSH `ProxyCommand` that carries the SSH bytes through the Control Plane. It does not implement SSH. How to use it is in [Connect to your workspace over SSH](../user/workspace/ssh.md), and the wire contract is in [Workspace SSH reference](workspace-ssh.md).

## Commands

`origin` is the address of your Agent Fleet, such as `https://af.example.com`, an origin with no path. Only `https` is accepted, and `http` only for a loopback IP address such as `127.0.0.1` (the name `localhost` is refused). `login` and `connect` always need it. `trust`, `config` and `logout` may leave it out while the computer is signed in to exactly one; name it whenever the computer may be signed in to more than one deployment.

| Command | What it does |
|---|---|
| `login <origin>` | Makes a key, opens the browser on the approval page and always prints that page's address once (a started browser can still show nothing, for example in a headless shell; the page has to be opened on the same computer, because the approval returns to `127.0.0.1`), receives the one-time code on a loopback port, registers the device, and pins the host key when Agent Fleet already has one. The first key it pins is taken from Agent Fleet's HTTPS answer, and an existing pin is never changed by `login`. Waits 5 minutes at most for the browser to send the approval back, whether or not "Allow" was pressed. When `SSH_CONNECTION` or `SSH_TTY` is set in its environment, it also says that it runs in a remote shell and prints the `ssh -L 127.0.0.1:<port>:127.0.0.1:<port> <user>@<this host>` command to run on the member's own computer ([Sign in from a remote shell](../user/workspace/ssh.md#sign-in-from-a-remote-shell)). Refused while a record of a device for that origin exists on the computer, even one that has expired on the server. |
| `trust [origin] [--replace <fingerprint>]` | Asks Agent Fleet for the workspace's host key and pins it when nothing is pinned. While the workspace has just started and Agent Fleet has not checked its key yet, it waits for the interval the server names (1 to 10 seconds, signing every new request again) for up to 30 seconds in total (requests included), then ends with code 3. `login`'s own pinning waits the same way, and `login` still ends with 0. Ctrl-C ends the wait at any point. With a different key pinned it shows both fingerprints and changes nothing. `--replace` takes the offered fingerprint and replaces the pin only while it is still the one shown. |
| `config [origin] [--name <alias>] [--write [--yes]]` | Prints the OpenSSH `Host` block. `--write` shows it, asks for confirmation in a terminal (`--yes` skips) and puts it at the top of `~/.ssh/config`, replacing a block of the same name. The alias defaults to `af-workspace`. |
| `connect <origin>` | The `ProxyCommand`. OpenSSH runs it; you do not. Prints nothing on stderr when it works. Reads local state and never writes `known_hosts`; the only file it may write is the device key, once, to convert a key made by helper 0.1.0 (it says so on stderr if that fails). It refuses when no host key is pinned. |
| `logout [origin] [--local]` | Revokes this device on the server, then deletes the key. Without the server's confirmation it keeps the key and offers `--local`. `--local` deletes the key without asking the server. |
| `update [--check]` | Replaces the program with the newest release of its channel. `--check` only says whether there is one. |
| `uninstall [--keep-known-hosts]` | Revokes every device it can reach, then removes the helper's files, the blocks `config --write` added, and the program. A revocation it cannot confirm is reported, and the removal goes on. It stops partway when a `login` or `logout` is running, and warns when it cannot clean the ssh configuration or delete the program. |
| `version [--json]` | Prints `af-ssh-helper <version> (<os>/<arch>)`. `--json` prints one line `{"version","releaseKey","updateURL"}` with the values compiled in. |

A `--flag` may come before or after the origin.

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

- A command prints a one-line hint when Agent Fleet announced a newer helper: `af-ssh-helper <version> is available (this is <version>); run: af-ssh-helper update`. `connect` never prints it when the connection works, because some clients merge its stderr into the transport.
- A refusal of a signed request prints a sentence for 401, 403, 404 and 429, and otherwise the HTTP status with a known error code if the body had one. It never prints the body.
- The `Could not confirm the revocation` message points to the Console's device list. For a lost computer revoke the device there ([Revoke a device in the Console](../user/workspace/ssh-devices.md#revoke-a-device-in-the-console)).
- The messages and what to do about each are in [Fix a Workspace SSH connection that fails](../user/troubleshooting/ssh.md).

## The `~/.ssh/config` block

`config --write` adds this block, between its marker comments, at the top of the file. A block placed after an earlier `Host *` would lose to it, because `ssh` uses the first value it finds. The paths are those of the computer; this example is for Linux.

```
# >>> af-ssh-helper af-workspace >>>
Host af-workspace
  User dev
  ProxyCommand '/home/me/.local/bin/af-ssh-helper' connect 'https://af.example.com'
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
| `origins/<host>-<hash>/device.json` | The device id, name, fingerprint and the `HostKeyAlias`. |

An origin has one device and one pin. `HostKeyAlias` is `af-ssh-<host>-<hash of the origin>`. Lock files stay after `uninstall` on purpose.

## Updates

A release build carries a release public key and a channel address, set when it is built. `update` fetches `manifest.json` and `manifest.json.sig`, verifies the ed25519 signature over `af-ssh-helper-release/v1`, a line feed and the exact manifest bytes, refuses a version that is not newer, downloads the file for its OS and architecture, checks its size and SHA-256, and replaces the program. On Unix it renames the new file into place. On Windows it renames the running file to `.old` and removes it at the next start.

`update` tries each request again (the manifest, its signature and the file) when the connection breaks or times out, when the body stops halfway, or when the server answers 408, 429 or 5xx (500 to 599): up to four attempts in all, waiting 2, 4 and 6 seconds in between, like the installers (`AF_SSH_HELPER_RETRY_DELAY` is the first wait in seconds, a whole number from 0 to 999). Only network failures are retried. Any other answer (a 404 or another 4xx), an untrusted certificate, a redirect that is not `https` or cannot be followed, a body that comes back compressed and every failed check (size, SHA-256, signature, version) are final. The helper asks for plain (uncompressed) answers, so it cannot update from a mirror that compresses them anyway. A download that is tried again starts from the beginning into a new file, so only a complete file that passed the size and SHA-256 checks is ever installed. Every request has its own time limit, 30 seconds for the manifest and its signature and 10 minutes for the file. With the default delays, the downloads and the waits between attempts add up to about 45 minutes at most; a larger `AF_SSH_HELPER_RETRY_DELAY` lengthens only the waits (at 999, the three waits before one request's last attempt take about 100 minutes). Ctrl-C stops a download and the wait between attempts. It does not shorten the wait for another update's lock, which is at most one minute. When the attempts are used up the exit status is 6 and the message says what happened in plain words, for example `cannot fetch the release manifest: the release host closed the connection (4 attempts); running update again usually works`. For a network failure the system's own text follows on a second line (`details: …`), without addresses: IP addresses, host names with a port and the name that was looked up are left out. A failure that is only an HTTP answer, such as `the release host answered 503`, has no second line.

`AF_SSH_HELPER_UPDATE_URL` overrides the channel (an `https` address of `manifest.json`). A build without a release key does not update, and neither does a development build. `update` refuses when the installed file differs from how it was when the process started.

The release manifest is `{"version","released","files":[{"os","arch","name","url","sha256","size"}]}` with `os` one of `linux`, `darwin`, `windows` and `arch` one of `amd64`, `arm64`; the file name has `.exe` after it on Windows.

## Install

The install commands, the channel and how a deployment mirrors the files are in [Serve and update the SSH helper](../operate/run/ssh-helper.md). The installers put the program in `~/.local/bin` (`%LOCALAPPDATA%\af-ssh-helper\bin` on Windows), need OpenSSH 8.1 or newer to verify the signature, and install without administrator rights. A helper built from source (`go build` in `ssh-helper/`) works for sign-in and `connect`, and does not update.
