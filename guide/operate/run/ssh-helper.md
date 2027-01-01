---
audience: "the deployment administrator handing the SSH helper to members and deciding which helper versions Agent Fleet accepts"
source_of_truth: "the helper's release workflow and installers (`ssh-helper/`, `.github/workflows/ssh-helper-release.yml`) and the Control Plane's version policy (`control-plane/internal/sshsrv/helper.go`)"
---

# Serve and update the SSH helper

English | [日本語](ssh-helper.ja.md)

Members reach their workspace over SSH with a small program, `af-ssh-helper`, on their own computers. It is released on its own schedule, apart from the Control Plane. This page covers how members get it, how it updates, and the two settings with which you tell Agent Fleet which versions to accept. The deployment side of Workspace SSH is in [Turn on Workspace SSH](../secure/workspace-ssh.md).

## Where the helper comes from

- **The project's release channel.** The project publishes the helper in the GitHub releases of its public distribution repository, `k-k1/agent-fleet-dist`, the same place the Agent Fleet releases are published. A tag `ssh-helper-v<semver>` builds Linux, macOS and Windows binaries for amd64 and arm64, and a signed manifest. The newest stable version is also copied into one fixed release, `ssh-helper-channel`, whose address is the **channel address** (`<CHANNEL_URL>` below). The installers and the helper's own `update` read it, so the address never changes between versions. A release candidate never moves it.
- **The channel address.** For the project's own releases it is `https://github.com/k-k1/agent-fleet-dist/releases/download/ssh-helper-channel`. The helper's built-in update address is the same release's `manifest.json`. A tenant that publishes the helper under its own key uses the address of its own channel.
- **Released versions.** The channel has served stable releases since helper 0.1.0; the distribution repository's releases page lists every `ssh-helper-v<semver>`. To try an unreleased change, build the helper from source ([SSH helper reference](../../ref/ssh-helper.md#install)); a source build does not update itself.
- **What the installer trusts.** One signing key, built into the installer script a member runs. The installer refuses any manifest that key did not sign, and any file whose size or checksum differs from the signed manifest. The only thing outside that check is the first download of the script: the HTTPS host that serves it is the root of trust of a first install.

## Give members the install command

Members run one command on their own computer. It needs no administrator rights, and it installs into `~/.local/bin` (on Windows `%LOCALAPPDATA%\af-ssh-helper\bin`). The installer needs OpenSSH 8.1 or newer on the member's computer, because it verifies the signature with `ssh-keygen`; it stops with a message when that is missing. Replace `<CHANNEL_URL>` with the channel address, without a trailing slash. Members do not have to be given the commands: the Console shows the first one for their system (below).

macOS and Linux:

```sh
curl -q --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL <CHANNEL_URL>/install.sh | sh
```

Windows (Windows PowerShell 5.1 and PowerShell 7):

```powershell
irm <CHANNEL_URL>/install.ps1 | iex
```

To also put the install folder on the member's user `PATH` on Windows, use the script block form, which takes the option (an option cannot be passed through `iex`):

```powershell
& ([scriptblock]::Create((irm <CHANNEL_URL>/install.ps1))) -AddToPath
```

The macOS and Linux command fetches over HTTPS only: `curl --proto '=https'` refuses a redirect to HTTP. On Windows, PowerShell 7.4 and later refuse it too, but Windows PowerShell 5.1's `irm` follows a redirect to HTTP without a word. A redirect to HTTP sent by the host that serves the script (or by a mirror) would therefore hand the first script over plain HTTP, and nothing in the script can detect that. Where that matters, give members the download-and-read form from `ssh-helper/install/oneliners.md` in the repository: its `curl.exe` refuses the redirect, and the member sees the script before it runs. The same file has the same form for macOS and Linux.

It is safe to pipe the installer into the shell: the script does nothing until its last line, so a download that is cut short runs nothing. On Windows the installer runs in the member's own PowerShell window, leaves nothing behind in it, and reports a failure as an error message without closing the window.

The installers try each download up to four times when the connection breaks, stalls or is cut, or the server is briefly unavailable, and say how many attempts they made when they give up. The `curl` command's own `--retry` retries only what happens before the script starts to arrive (HTTP 408, 429 and some 5xx, such as 500, 502, 503 and 504, which differ a little between curl versions, and DNS or connect timeouts), where the installers retry every 5xx, not a connection that was reset, so if it fails to connect, run the same command again; running a command again is always safe and upgrades the helper. Do not add `--max-time` or `--retry-all-errors` to the piped command: `curl` cannot take back what it already wrote into the pipe, so a retry after a transfer that broke halfway would send the start of the script twice. If it reports that the signature does not match, a release may be being published right then: run it again after a minute.

The Console shows the two short commands (the "macOS / Linux" tab, and the "Windows (PowerShell)" tab) to every member, in the "**Install the helper**" block of Settings → Connections → Access from outside → Workspace SSH, with `<CHANNEL_URL>` filled in, the tab for the member's system preselected, and, in a second box with its own copy button, the next step: `af-ssh-helper` login followed by the Console's own address, which follows the same tab and names the helper by its path in the default install directory ([Connect to your workspace over SSH](../../user/workspace/ssh.md)). The tab, and so the block, is absent where the deployment does not serve Workspace SSH. The `-AddToPath` form and the "download, read, then run" forms are not shown there; give those to members yourself, from `ssh-helper/install/oneliners.md`, which also is the one place the Console's commands are written down.

Members who work in WSL use the macOS / Linux commands inside WSL, not the PowerShell ones; the Console says so in a line under the tabs, and [Connect to your workspace over SSH](../../user/workspace/ssh.md) has the details (the approval address opens in the Windows browser, and a Windows-side client such as VS Code Remote-SSH was not checked against the WSL `~/.ssh/config`). Nothing changes on the delivery side: WSL fetches the same `install.sh` from the same channel address.

The channel address in the Console's command is the project's own channel unless you set `AF_SSH_HELPER_INSTALL_URL` (next section).

## A deployment that mirrors the files

A deployment behind a proxy can copy a release's files, unchanged, to a server of its own. The installer takes two settings in the member's environment:

| Variable | Meaning |
|---|---|
| `AF_SSH_HELPER_CHANNEL` | Where `manifest.json` and `manifest.json.sshsig` are. |
| `AF_SSH_HELPER_FILES` | Where the binaries are. Needed because the signed manifest names the original download addresses. |

The signature and the checksums still bind everything to the project's key.

To make the Console's install command use your mirror, set `AF_SSH_HELPER_INSTALL_URL` on the Control Plane to the address that serves `install.sh` and `install.ps1`. It is a different variable on purpose: `AF_SSH_HELPER_CHANNEL` is read by the installer on the member's computer and means nothing to the Control Plane, while `AF_SSH_HELPER_INSTALL_URL` is read by the Control Plane, once at start, and only decides which address is written into the command the Console shows.

- It must be an `https` address: a host with an optional port, then an optional path made of letters, digits and `.` `_` `~` `-`. The host is a DNS name (labels of letters, digits and inner hyphens) or an IPv4 address in the usual dotted form; short or non-decimal spellings such as `127.1` or `0x7f.0.0.1` are refused. Trailing slashes are removed. The value is pasted into a shell, so spaces, quotes, `$`, `;`, `&`, `|`, a query or fragment, user information and the like are all refused. The Console checks the address it receives again before it writes a command.
- A value that does not meet this is logged once at start (a warning that names `AF_SSH_HELPER_INSTALL_URL` and the reason, never the value, which may hold a credential) and the project's own channel is shown instead. The Console never shows an address that is not `https`. Unset or empty means the project's channel.
- The address alone does not make a mirror work. The installer script carries its default channel and the signing key as stamped values, and a signed manifest names the original binary addresses. With a plain copy of the project's public files, a member who runs the Console's command still fetches the manifest and binaries from the original host unless `AF_SSH_HELPER_CHANNEL` and `AF_SSH_HELPER_FILES` are set in their own environment, which the Console's command does not do. Use this variable with a distribution whose installer was stamped with its own channel and key (`release stamp`, below), or give members those two settings as well.
- It is a plain environment variable of the Control Plane, with no ECS parameter and no line in the Compose, Kubernetes or native templates, because a mirror is rare. Where the Control Plane reads its environment from a file you edit (Compose's `.env`, Kubernetes' `cp.env`), add the line there and apply it: recreate the Control Plane container with `docker compose up -d` (a plain `restart` keeps the old environment), or apply the overlay again with `kubectl apply -k <overlay>` and wait for the rollout. The ECS stack and the native launcher do not pass it through.

This mirrors the installer only. A helper that is already installed updates through `AF_SSH_HELPER_UPDATE_URL`, the HTTPS address of `manifest.json`, and reads `manifest.json.sig` next to it. It then downloads the binary from the address written in the signed manifest, which is the original one. Setting `AF_SSH_HELPER_UPDATE_URL` alone therefore does not make updates work without reaching the original download host. A closed network needs a deployment's own signed builds, whose manifest names its own server (next paragraph).

A deployment that signs its own builds runs the release workflow in its own fork, or the `ssh-helper/release` tool by hand, and gives members the installer stamped with its own key and channel (`release stamp`). It rotates its key the same way as the project does.

## How the helper updates

`af-ssh-helper update` is a command a member runs. It reads the channel's manifest and its signature, refuses a version that is not newer, downloads the file for its OS and architecture, checks size and SHA-256, and replaces the program. It never runs during a connection. A helper built from source has no release key and does not update.

A new signing key is published as a new installer. The installers and helpers already installed pin the old key, so they refuse a manifest signed by the new one, and members re-run the install command, which carries the new key.

If the signing key leaks, anyone holding it can sign a manifest that an installer or helper with the old key accepts. `AF_SSH_HELPER_MIN` does not defend against that: Agent Fleet only reads the version the helper reports about itself, and does not check the signing key or where a build came from. The remedy is to replace the installers and binaries that trust the old key, publish the new key, and have members reinstall from a source they trust. A minimum version may then be raised as an operational condition to push members to update, nothing more.

## Tell Agent Fleet which helper versions to accept

Two optional settings of the Control Plane. Both are semantic versions such as `1.4.0`, and a value that is not one is logged and ignored.

| Setting | Effect |
|---|---|
| `AF_SSH_HELPER_LATEST` | **Advisory only.** Agent Fleet sends it on every answer to a helper, and the helper prints a hint (`af-ssh-helper <version> is available (this is <version>). To update:` and the `update` command) from its commands, never from a connection that works. It is never a refusal. |
| `AF_SSH_HELPER_MIN` | A helper below this version is refused before anything else happens, with `426 helper_too_old` (the helper tells the member to run `update`). On the sign-in page the member sees "af-ssh-helper is too old". |

Leave `AF_SSH_HELPER_MIN` unset. Nothing is refused then, which is the normal state. Raise it only for a vulnerability in older helpers, or when an old wire format is dropped, and only after announcing it to members and with `af-ssh-helper update` working for them. It is a way to make members update, not a security boundary: a client can report any version. Raising it cuts off every member who has not updated.

Wire changes are additive. A change that is not keeps the old form accepted for one release at least, so that an old helper is refused with `helper_too_old` and not with a signature error.

Where to set them depends on the deployment. Both are empty unless you set them, and a deployment that sets neither behaves as before.

| Deployment | How |
|---|---|
| ECS | The `SshHelperMin` and `SshHelperLatest` parameters of the `30-ingress` stack ([Turn on Workspace SSH](../aws-ecs/options.md#turn-on-workspace-ssh)). Empty adds nothing to the task. |
| Docker Compose | Remove the comment from `AF_SSH_HELPER_MIN` or `AF_SSH_HELPER_LATEST` in `.env` and give it a value, then recreate the Control Plane with `docker compose up -d`. |
| AWS EC2 single | Add them to the `.env` on the instance (`/srv/agent-fleet/current/.env`) as for Docker Compose; the template has no parameter for them. Recreate the Control Plane after `cd -P /srv/agent-fleet/current`, not through the link. |
| Kubernetes | Remove the comment from the line in the overlay's `cp.env` and give it a value, then apply the overlay again with `kubectl apply -k <overlay>` and wait for the Control Plane's rollout to finish. A rollout restart alone is not enough: the overlay generates the ConfigMap with a name that depends on its content, so only a new apply points the Deployment at the changed `cp.env`. |
| Native package | Export them in the environment of the `af` launcher; it passes them to the Control Plane when they are set. |

What the Control Plane does with each value, one variable at a time (a bad value never affects the other variable): it trims the spaces around the value, then accepts it only as a strict semantic version whose major, minor and patch numbers each fit in an unsigned 64-bit integer. Anything else is logged as a warning and ignored, so `AF_SSH_HELPER_MIN` enforces no minimum and `AF_SSH_HELPER_LATEST` announces nothing. A typo that is not a version therefore refuses nobody and does nothing, and a valid version with spaces around it takes effect without any warning. Only the ECS stack checks the format, and it checks syntax only: it refuses spaces, but it accepts a number that does not fit in 64 bits (a slipped digit, say), which the Control Plane then ignores with a warning. Elsewhere, and for that case, read the Control Plane's log after the restart if a setting seems to have no effect.

A well-formed `AF_SSH_HELPER_MIN` that is too high is not detected anywhere. It refuses every helper below it, and if it is above the newest published helper, `update` cannot get a member past it: the operator has to lower or remove the setting and apply it again (on Kubernetes, `kubectl apply -k` and wait for the rollout). See the [Workspace SSH reference](../../ref/workspace-ssh.md#environment-variables).
