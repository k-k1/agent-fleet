---
audience: "someone running Agent Fleet without Docker on a single-user Linux host (WSL2 included)"
source_of_truth: "`deploy/native/af` and the distribution repo's `install.sh` (authoritative if the guide differs)"
---

# Install the native package

English | [日本語](install.ja.md)

Install Agent Fleet on a single-user Linux host, including WSL2, without Docker. The native package requires no host installation of tmux, Git, Node.js, or the agent CLIs.

The first `af start` downloads, verifies, and extracts the rootfs (about 200 MB). The Control Plane and Console run as host processes, and workspaces use a bubblewrap sandbox. The Console is available at `http://localhost:8099` without sign-in. The first workspace start installs pinned agent CLIs in the virtual home.

For multiple users, container isolation, or CPU and memory limits, use a Docker-based target such as [Docker Compose](../compose/install.md).

## Prerequisites

| What you need | Notes |
|---|---|
| A Linux kernel (unprivileged user namespaces) | The stock WSL2 kernel has AppArmor disabled, so it should work as is. Ubuntu 23.10 and later may need the setting below. |
| bash, coreutils, tar | Standard userland only. zstd is bundled as `bin/zstd`, so the host does not need it. |
| curl or wget | Used only for the first rootfs download (see also [Update an offline host](update.md#update-an-offline-host)) |
| (For `agy`) a CPU that exposes RDRAND | `agy`'s (the Antigravity CLI's) FIPS build aborts without RDRAND. Where the kernel has withdrawn the instruction, the Agent masks it out of OpenSSL's detection and runs agy anyway, its randomness coming from the kernel. `AF_AGY_RDRAND_MASK=0` refuses that, and the Console hides `agy`. |

On a kernel with user namespaces disabled entirely, the native package cannot run: use the Docker target (`agent-fleet-<v>.tar.gz`).
There is no native package for macOS. On an Apple Silicon Mac, run it inside a Linux VM ([Run on an Apple Silicon Mac](../compose/macos.md#run-the-native-package-in-a-linux-vm)).

### When AppArmor blocks it on Ubuntu 23.10 or later

On bare-metal Ubuntu 23.10 or later (not WSL), AppArmor may restrict unprivileged user namespaces. In that case, run once:

```bash
sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0
# make it permanent:
echo 'kernel.apparmor_restrict_unprivileged_userns=0' | sudo tee /etc/sysctl.d/60-agent-fleet.conf
```

## 1. Install the package

The installer from the distribution repo ([k-k1/agent-fleet-dist](https://github.com/k-k1/agent-fleet-dist)) extracts to `~/.local/opt/agent-fleet/<v>/` and symlinks `~/.local/bin/af`.

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install.sh | bash
af start            # first run only: fetch, verify, and extract the rootfs (~200MB)
# open http://localhost:8099 in a browser
```

| Environment variable | Meaning |
|---|---|
| `AF_VERSION` | The version to install. The default is the latest release. |
| `AF_PREFIX` | The install prefix. The default is `~/.local`. |
| `AF_NO_AUTOUPDATE` | `1` skips enabling the daily update timer ([Update the native package](update.md)) |

If you received the tar directly, extract it and use the `af` inside. `<arch>` is `amd64` or `arm64`, matching `uname -m`'s `x86_64` / `aarch64`.

```bash
tar xzf agent-fleet-native-<v>-linux-<arch>.tar.gz
cd agent-fleet-native-<v>-linux-<arch>
./af start          # first run only: fetch, verify, and extract the rootfs (~200MB)
# open http://localhost:8099 in a browser
```

## 2. Start Agent Fleet and open the Console

- The first `af start` downloads the rootfs pinned in `rootfs.json` (URL and sha256). **Later starts work offline** (the extracted rootfs is reused).
- `af start` runs in the foreground; stop it with Ctrl-C. To run it as a service, see [Run Agent Fleet as a systemd service](service.md).
- Open `http://localhost:8099` in a browser. On WSL2 a browser on the Windows side opens it directly.
- `af status` shows whether the Control Plane and the workspaces are running.

There is no sign-in screen. It runs as one fixed `AUTH=dev` user, and that user is a deployment administrator (super_admin).
The tenant settings screen is reachable straight after `af start`.
Never put a public tunnel such as Tailscale Funnel in front of an `AUTH=dev` deployment. The Control Plane refuses requests when it detects public traffic.

### The agent CLIs

The agent CLIs are not in the package.

| CLI | When it is installed |
|---|---|
| claude, codex, opencode, cursor, copilot, agy, rtk | On a workspace's first start, the versions pinned in `versions.json` go into the virtual HOME. Only this step needs the network. |
| kiro (~855 MB) | The first time a Kiro session starts. |
| Grok Build | Not until you ask for it: the "**Install Grok Build**" button on its card in ⚙Settings → Agents fetches the pinned version into your home |
| Muse Code | Not until you ask for it: the "**Install Muse Code**" button on its card in ⚙Settings → Agents fetches the pinned version into your home |

## Data locations

| Contents | Location |
|---|---|
| All data (DB, workspace homes, claude-config, extracted rootfs) | `~/.local/share/agent-fleet`. Override with `WS_DATA`. |
| The package itself | The extracted directory. It holds no data, so it is safe to delete. |

- The layout is compatible with the Docker targets, so the same `WS_DATA` can move between docker and native.
- From Windows Explorer it is at `\\wsl.localhost\<distro>\home\<user>\.local\share\agent-fleet`.

## Connect repositories through OAuth

To clone and push private repositories, connect GitHub, Bitbucket, GitLab, Gitea or Forgejo under **Settings → Git hosting** in the Console.
Pasting a token works with no configuration at all.

To also enable the one-click "Connect via OAuth", register the OAuth app in the Console's tenant settings ([Choose the OAuth apps for integrations](../../admin/access/oauth-apps.md)). There is no environment variable for it.

| Provider | What to enter | Setup |
|---|---|---|
| GitHub (device flow) | `client_id` only | Create an OAuth App under GitHub → Settings → Developer settings → OAuth Apps with **Enable Device Flow ON**. The `client_id` is not a secret. Device flow needs no callback URL, so it works as is on `localhost`. |
| Bitbucket (authorization code) | Key and Secret | Create an OAuth consumer whose **Callback URL** exactly equals `<PUBLIC_BASE_URL>/api/oauth/bitbucket/callback`. Set `PUBLIC_BASE_URL` to how you reach the Console (e.g. `http://localhost:8099`). The screen shows the URL to paste. |

GitHub device flow works on a single-user native installation without a callback URL.

## Differences from the Docker targets

| Difference | What it means |
|---|---|
| One user only | Fixed to `AUTH=dev`. There is no container isolation: every workspace runs in a bubblewrap sandbox under the same OS user. |
| No memory limits | No cgroups are used, so `WS_MEMORY` has no effect. A heavy build can take down the whole host. |
| The browser pane's Chromium is fetched on first use | A pinned version, ~200 MB. See "When Chromium's sandbox does not work" below. |

### When Chromium's sandbox does not work

Under bubblewrap the SUID sandbox is unavailable, and on some systems Chromium's namespace sandbox does not work either. In that case start with:

```bash
WS_ENV=AF_CHROMIUM_NO_SANDBOX=1 af start
```

- The variable reaches the workspace through `WS_ENV` (a comma-separated `KEY=VAL` list). Set bare on `af start`, it only reaches the Control Plane.
- An acceptable trade-off for the browser pane, which only connects to localhost. Do not use it to browse untrusted sites.

### Shared Go build cache across worktrees

The workspace image sets `GOFLAGS=-trimpath` so worktrees at different paths share `~/.cache/go-build` entries instead of each adding its own copy. Whether a native workspace gets it depends on how the Control Plane launches workspaces:

- **With a rootfs** (`AF_NATIVE_ROOTFS`; `af start` always uses one): sessions start from the image's own environment. The setting arrives once you [update](update.md) to a release whose rootfs includes it, restart the Control Plane, and stop and start any running workspace. To turn it on before that, pass it through `WS_ENV`.
- **Without one** (for example `deploy/local/run-dev.sh native`, which uses the host's `workspace-agent` and Go): the image's environment is not used and the workspace's environment is built from scratch, so a `GOFLAGS` exported in the shell that starts the Control Plane does not reach sessions. Pass it through `WS_ENV`.

```bash
WS_ENV=GOFLAGS=-trimpath af start                          # with a rootfs: before updating, or to override
WS_ENV=GOFLAGS=-trimpath deploy/local/run-dev.sh native    # without a rootfs
```

In both modes, `WS_ENV` takes precedence. With a rootfs, it overrides the image value. New builds do not reuse cache entries in `~/.cache/go-build` built without `-trimpath`. Go removes unused entries after five days.

Host-shell builds use the host’s separate `~/.cache/go-build` cache. To share entries across host worktrees, export `GOFLAGS=-trimpath` in the host shell.

## Optional features

| What you want | Page |
|---|---|
| Read replies aloud (VOICEVOX) | [Run the read-aloud engine](../engines/read-aloud.md) |
| Generate images on a ComfyUI on your network | [Generate images on your own ComfyUI](../engines/comfyui.md) |
| Borrow the inference engines of an Agent Fleet on AWS | [Borrow another deployment's engines](../engines/borrow.md) |
| Chat on a llama.cpp on your LAN | [Chat on a llama.cpp on your LAN](../engines/llama-cpp.md) |

Each of them is an environment variable on `af start`, or an `Environment=` line in the systemd unit. `af` passes your shell environment through to the Control Plane.

## Troubleshooting

| Symptom | Where to look |
|---|---|
| `af start` stops on a user-namespace error | On Ubuntu 23.10 or later, the [AppArmor setting](#when-apparmor-blocks-it-on-ubuntu-2310-or-later). If the kernel disables them, use a Docker target. |
| The browser pane's Chromium does not start | [When Chromium's sandbox does not work](#when-chromiums-sandbox-does-not-work) |
| Port 8099 is in use | Another `af start`, or the systemd service, is already running. |

## Related

- [Update the native package](update.md)
- [Run Agent Fleet as a systemd service](service.md)
- [Reset or uninstall](uninstall.md)
- [Run Agent Fleet on WSL2](../wsl.md)
