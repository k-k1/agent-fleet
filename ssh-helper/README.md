# af-ssh-helper

The Workspace SSH helper for Agent Fleet (ADR 0152, preview). It runs on the developer's device,
signs the member in, keeps the device key and the Workspace's host key, and is the OpenSSH
`ProxyCommand` that relays the SSH byte stream through the Control Plane. It does not implement
SSH.

```
af-ssh-helper login <origin> [--tenant <slug>]   sign in through the browser, register this device (one per tenant of an address)
af-ssh-helper trust [origin] [--tenant <slug>] [--replace <fingerprint>]   pin the Workspace's host key
af-ssh-helper config [origin] [--tenant <slug>] [--write]    print or install the ~/.ssh/config block
af-ssh-helper connect <origin>             the ProxyCommand (OpenSSH runs it, you do not)
af-ssh-helper logout [origin] [--tenant <slug> | --fingerprint <fp>] [--local]    revoke this device and delete its key
af-ssh-helper update [--check]             replace this binary with the newest release
af-ssh-helper uninstall                    revoke, then remove the helper's files
af-ssh-helper version [--json]             --json: one JSON line with the compiled-in version, releaseKey and updateURL
```

`origin` is the Agent Fleet address, for example `https://af.example.com`; it can be left out
while only one is signed in. Only `https://` is accepted, and `http://` only to this machine.

## First use

```
af-ssh-helper login https://af.example.com     # approve in the browser: press Allow right after
af-ssh-helper trust                            # only if login could not pin the host key yet
af-ssh-helper config --write                   # shows the block, asks, writes ~/.ssh/config
ssh af-workspace
```

`login` pins the Workspace's host key itself when the Control Plane already has one. A Workspace
that has never started has no key yet: start it once from the Console, then run `trust`.

## What it keeps

Everything is under `os.UserConfigDir()/af-ssh-helper/`:

| Path | Content |
|---|---|
| `known_hosts` | the helper's own pinned host keys; the `config` block points `UserKnownHostsFile` here |
| `origins/<host>-<hash>/key` | the device's ed25519 private key, readable by the user only (an access list on Windows); the helper refuses a key that is wider |
| `origins/<host>-<hash>/device.json` | device id, name, fingerprint, `HostKeyAlias`; for a labelled device also its membership id, tenant slug and slot |
| `origins/<host>-<hash>/origin.json` | the claim: which tenant's device holds the address's own folder and alias |
| `origins/<host>-<hash>/tenants/<slug>-<hash>/` | `key`, `device.json` and `slot.json` of each further tenant of the address |
| `epoch` | a random token; `login` compares it before and after the browser, `uninstall` replaces it first |

`connect` never writes any of this, and refuses when nothing is pinned. Only `trust --replace <fingerprint>`,
which needs the fingerprint the command printed and applies only while the pin is still the one shown, changes an existing pin. `config --write` is the one command
that writes outside the directory, and only between its marker comments at the top of `~/.ssh/config` (ssh uses the first value it finds, so the block has to come first to win over an earlier `Host *`). The block names the registered key with `IdentitiesOnly yes`, and the helper's `known_hosts` as both the user and the global list.

One computer holds one device per tenant of an address, and devices for several addresses. The first tenant of an address keeps the address's folder, alias and host name (`af-workspace`); the others go to `tenants/` with `af-workspace-<slug>`. `trust`, `config` and `logout` ask which device when there are several (a terminal asks; otherwise they list the candidates and exit 2), and `connect` never asks: its block names the tenant. ADR 0152, "Addendum (2026-12-22)".

`logout` deletes the key only after the server confirmed the revocation. When it cannot (offline),
it says the device stays valid until it is revoked in the Console and offers `logout --local`.

`config` needs OpenSSH 8.5 or newer on the client: the block sets `KnownHostsCommand none`, which older
versions reject, and a rejected option makes ssh fail for every host that reads the file.

`update` compares the installed file with how it was when the process started (identity, time, size) and refuses when it differs; on Windows this does not pin the running image itself.

`ws <url>` and `tcp <host:port>` are hidden, test-only relays with no sign-in, used by `workspace/agent/internal/sshx` and `scripts/workspace-ssh-reference`; they are not in the usage text and `config` never writes them (`ws://` only to this machine).

## Updates

Release builds carry a release public key and a channel address, injected at build time:

```
go build -ldflags "-X main.version=1.2.3 \
  -X main.releaseKey=<base64 ed25519 public key> \
  -X main.updateURL=https://example.com/af-ssh-helper/manifest.json" -o af-ssh-helper .
```

`update` fetches `manifest.json` and `manifest.json.sig`, verifies the signature (ed25519 over
`af-ssh-helper-release/v1\n` plus the exact manifest bytes), refuses a version that is not newer,
downloads the file for this OS and architecture, checks its size and SHA-256, and replaces the
binary (a rename on Unix; on Windows the running file is renamed to `.old` and removed at the next
start). `AF_SSH_HELPER_UPDATE_URL` overrides the channel (https only). A plain `go build` has no
release key and does not update. The manifest format is in ADR 0152 (addendum 2026-12-18).

```
go build -o af-ssh-helper .                                  # this machine
GOOS=windows GOARCH=amd64 go build -o af-ssh-helper.exe .    # Windows
```

## Exit codes

`0` ok, `1` failed, `2` usage, `3` not signed in / nothing pinned / key unusable, `4` refused by
the server, `5` helper too old, `6` server unreachable. A working `connect` prints nothing on
stderr; some clients merge it into the transport.

## Install and releases

Members install a released build with one command (the exact lines, with the channel URL
filled in, are in `install/oneliners.md`):

```
curl -q --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL <CHANNEL_URL>/install.sh | sh   # macOS, Linux
irm <CHANNEL_URL>/install.ps1 | iex   # Windows PowerShell 5.1 and 7
```

`install.sh` does nothing until its last line (a brace group `sh` must read to its end), so
piping it into `sh` is safe even when the transfer is cut short; `install.ps1` is written to run
in the caller's own session (no `exit`, nothing left behind; `-AddToPath` through the script
block form). Windows PowerShell 5.1's `irm` follows a redirect to http, which `curl --proto
'=https'` does not: `oneliners.md` says when to use its "download, read, then run" forms instead.
Both installers retry a download that fails for a transport reason (up to four attempts, each
with a time limit) and never one that was refused.

The installers check the release manifest against a pinned ed25519 key (with `ssh-keygen -Y
verify`, so OpenSSH 8.1 or newer is needed), then the file's size and sha256, and install into
`~/.local/bin` (`%LOCALAPPDATA%\af-ssh-helper\bin` on Windows) without administrator rights.
Running the command again upgrades. `release/` is the tool that builds and signs a release
(a module of its own); `.github/workflows/ssh-helper-release.yml` runs it for a tag
`ssh-helper-v<semver>` and publishes the releases in the public distribution repository,
`k-k1/agent-fleet-dist`: the channel is
`https://github.com/k-k1/agent-fleet-dist/releases/download/ssh-helper-channel`, and those
releases are never that repository's "Latest" (which is the product's). Where the files live,
what is trusted and how a tenant mirrors them: ADR 0152, "Helper releases and installers". Tests: `cd release && go test ./...` serves a signed
release over local https and runs both installers against it.
