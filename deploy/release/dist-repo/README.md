# agent-fleet-dist

English | [日本語](README.ja.md) · [agent-fleet.org](https://agent-fleet.org)

Official distribution for [Agent Fleet](https://github.com/k-k1/agent-fleet).
Download binaries, bundles, and `SHA256SUMS` from [Releases](https://github.com/k-k1/agent-fleet-dist/releases).

## Getting started — which edition?

| Where you want to run it | Installation | Preparation and details |
|---|---|---|
| WSL2 or single-user Linux | [Native package (no Docker)](#installing-the-native-edition-no-docker-wsl2--single-user-linux) | [Install the native package](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/native/install.md) |
| Personal use on an Apple Silicon Mac | Docker Compose with the macOS overlay, or the native package in a Linux VM | [Run on an Apple Silicon Mac](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/compose/macos.md) |
| A team on your own Linux server | [Docker Compose](#installing-the-docker-compose-edition-team-on-prem) | [Prepare a Docker Compose deployment](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/compose/prepare.md) |
| One EC2 instance on AWS | [Docker Compose on a single EC2 instance](#installing-on-a-single-ec2-instance) | [Deploy on a single EC2 instance](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ec2-single.md) |
| Workspaces isolated as tasks on AWS | [Amazon ECS](#installing-on-aws-ecs-team-your-aws-account) | [Prepare an ECS deployment](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ecs/prepare.md) |

For a comparison, see [Choose where to deploy](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/choose.md).
The initial agent CLI downloads need outbound network access. For air-gap
installation, see the bundled READMEs.

## Installing from AWS CloudShell

Single EC2 and ECS share an installer. You need permission to create CloudFormation
stacks and IAM roles in the target AWS account. See the guide for your installation
for the permissions each AWS service requires. Choose a Console host name, have a
Route 53 public hosted zone for it in that account, and ensure the domain is delegated
to the zone. Create an IdP client for sign-in and register the redirect URI
`https://<fqdn>/oauth2/callback`, using your Console host name for `<fqdn>`.
See [Set up how people sign in](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/signin/overview.md) for IdP-specific steps.

Open AWS CloudShell in the account and Region where you want to deploy and run the installer.

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash
```

At the first prompt, choose `ec2-single` or `ecs` (the default). The installer
verifies the release bundle against `SHA256SUMS` and asks for the Console host
name, public hosted zone, IdP client, first administrator, and sign-in allowlist.
It stores secrets in Systems Manager Parameter Store. An interactive run prints
the generated master key once. An unattended run prints the command to retrieve
it. Keep the key in a vault.

Rerun the same command to resume an interrupted deployment. To select a release,
put `AF_VERSION=x.y.z` before `bash` on the right side of the pipe, replacing
`x.y.z` with the release version. For unattended runs, supply
`AF_INSTALL_TARGET=ec2-single` or `AF_INSTALL_TARGET=ecs`,
the other answers listed in the deployment guide via `AF_INSTALL_*` variables
or the file named by `AF_INSTALL_ANSWERS`, and `AF_INSTALL_YES=1`.

The same installer pauses, resumes and tears down a deployment: put `-s -- pause`,
`-s -- resume` or `-s -- teardown` after `bash`, and `AF_INSTALL_TARGET=ec2-single`
before it for a single EC2 instance. Without `--yes`, `pause` and `teardown`
only print their plan. Read the guide first, because some resources keep billing or are
deleted: [single EC2](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ec2-single.md#pause-resume-and-tear-down-from-aws-cloudshell),
[ECS pause and resume](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ecs/lifecycle.md),
[ECS teardown](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ecs/teardown.md).

### Installing on a single EC2 instance

Choose `ec2-single` in the [AWS CloudShell installer](#installing-from-aws-cloudshell).
It creates one CloudFormation stack and installs the Docker Compose edition on
the instance at first boot. Single-EC2 installation and upgrades are supported
from [v0.54.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.54.0).
To upgrade, rerun the installer with a newer `AF_VERSION`. Systems Manager
Run Command runs the release's `update.sh` on the instance without SSH.
When the installer stops an unattended upgrade for bundle changes, review the
reported differences before rerunning with `AF_INSTALL_BUNDLE_REVIEWED=1`.
See [Deploy on a single EC2 instance](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ec2-single.md) for the steps.

### Installing on AWS ECS (team, your AWS account)

Choose `ecs` in the [AWS CloudShell installer](#installing-from-aws-cloudshell).
It creates several CloudFormation stacks and copies the images from GHCR to ECR.
The EC2 slot pool is an option for running workspaces. To upgrade, rerun the
installer with a newer `AF_VERSION`. It copies images to ECR and runs the release's
`update.sh` after you confirm. See [Build on ECS](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ecs/install.md)
for details.

## Installing the native edition (no Docker; WSL2 / single-user Linux)

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install.sh | bash
af start
# then open http://localhost:8099 in your browser
```

- The installer downloads the latest release tar, verifies it against
  `SHA256SUMS`, extracts it to `~/.local/opt/agent-fleet/<version>/` and
  symlinks `~/.local/bin/af`.
- Updating uses the same command (your data lives in
  `~/.local/share/agent-fleet` and is never touched). You can also update in
  place with `af update`.
- **Automatic updates:** the installer enables a daily systemd user timer that
  runs `af update` to *stage* the latest release (sha256-verified). It never
  restarts a running service. Apply it when convenient via
  `systemctl --user restart agent-fleet` or the Console's "restart to apply"
  button, so live agent sessions are never dropped. Opt out with
  `AF_NO_AUTOUPDATE=1 bash install.sh`.
- To install a specific release, put `AF_VERSION=x.y.z` before `bash` on the
  right side of the pipe. Replace `x.y.z` with the release number, omitting the
  leading `v`. To pin the daily timer too, run `systemctl --user edit agent-fleet-update.service`
  and save these two lines as a drop-in (it survives rerunning the installer; editing
  the unit file itself does not):

  ```ini
  [Service]
  Environment=AF_VERSION=x.y.z
  ```

  Check it with `systemctl --user show agent-fleet-update.service -p Environment`.
  The pin covers the timer only: to stay on one release, also pass `AF_VERSION=x.y.z`
  when you rerun the installer and when you run `af update` yourself.
- For details (host requirements, air-gap installs, running as a service,
  optional text-to-speech with VOICEVOX / Zundamon, limitations) see the
  `README.md` bundled inside the tar.

### Cloning private repositories

Connect a personal GitHub, Bitbucket, GitLab, Gitea or Forgejo account under
**Settings → Git hosting**. GitLab, Gitea and Forgejo use an HTTPS server URL and a
personal access token. See the guide for required scopes and private certificates.
[Connect a Git service](https://github.com/k-k1/agent-fleet/blob/main/guide/user/code/connect-git.md)

To enable **Connect via OAuth** for GitHub or Bitbucket, register the app under
**Tenant settings → Integrations → Integration OAuth apps**.

| Provider | What to enter | Notes |
|---|---|---|
| **GitHub** (device flow) | `client_id` only | Create an OAuth App with **"Enable Device Flow" ON**. The client_id is **not a secret**; no callback URL is needed, so it works on plain `localhost`. |
| **Bitbucket** (auth code) | Key + Secret | The consumer's Callback URL must exactly equal `<PUBLIC_BASE_URL>/api/oauth/bitbucket/callback`; the screen shows you the exact string. |

There is **no environment variable** for this. `GITHUB_OAUTH_CLIENT_ID` and
`BITBUCKET_OAUTH_KEY`/`_SECRET` are not read: the app is a per-tenant setting, so it
applies the moment it is saved and needs no restart. On the native edition the single
`AUTH=dev` user is a super_admin, so that screen is reachable right after `af start`.

Without any of this, token/PAT paste in the Console still works. OAuth is only a
convenience.

Run it as a service instead of foreground `af start` (systemd is on by default in
WSL2): create `~/.config/systemd/user/agent-fleet.service`:

```ini
[Unit]
Description=Agent Fleet (native)

[Service]
ExecStart=%h/.local/bin/af start
Restart=on-failure

[Install]
WantedBy=default.target
```

```bash
systemctl --user daemon-reload && systemctl --user enable --now agent-fleet
systemctl --user status agent-fleet          # expect: Active: active (running)
loginctl enable-linger "$USER"               # keep running after you close the WSL session
```

`%h` is your home directory; the `ExecStart` path matches the one-liner install
above (symlinked `~/.local/bin/af`). Stop any foreground `af start` first, or the
service fails to bind port 8099.

## Installing the Docker Compose edition (team, on-prem)

The compose bundle (`agent-fleet-<version>.tar.gz`) ships on
[Releases](https://github.com/k-k1/agent-fleet-dist/releases); the container
images come from **GHCR** (`ghcr.io/k-k1/agent-fleet/{control-plane,workspace}`),
which the bundled `.env.example` already points at. A helper fetches and verifies
the bundle, extracts it, pulls the images and then writes `.env` for you:

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-compose.sh | bash
```

It asks for the Console's DNS name, where HTTPS terminates, your IdP client
(Google, or an OIDC provider such as Entra ID or Okta), the first administrator,
who may sign in and the data directory. It generates `AF_MASTER_KEY` and
`AF_COOKIE_SECRET`, fills `DOCKER_GID`, creates `DATA_DIR` owned by 1000:1000,
and offers to run `docker compose up -d` and wait for `/healthz`. Store the master
key in a vault when it is displayed, since it is shown only once. The installer
preserves any existing `.env`. Prepare the DNS record and IdP client in advance
using the guide's "Prepare a Docker Compose deployment" page.

Choose bundled Caddy to let the deployment terminate HTTPS. With your own proxy
or tunnel, choose `external` (`AF_INSTALL_TLS=external` without a terminal) and
forward requests to `127.0.0.1:8099` on the deployment host.

Without a terminal, give the answers as `AF_INSTALL_*` variables (or a file named by
`AF_INSTALL_ANSWERS`); the list is in the header of `install-compose.sh` and in the
guide's "Deploy with Docker Compose". To pin a version, prefix `AF_VERSION=<version>`;
`AF_SKIP_PULL=1` skips the pull (`docker compose up` pulls anyway) and
`AF_SKIP_CONFIG=1` only fetches, leaving `cp .env.example .env` and the editing to you.
Prefer the manual path? Download the bundle, then
`sha256sum -c --ignore-missing SHA256SUMS` and `tar xzf`.

Hosts that cannot reach a registry at all can build the images from source and
`docker load` them: see `load-images.sh` in the bundle and
`deploy/compose/release.sh --save` in the source repository.

The bundled `README.md` is the full runbook: prerequisites, key generation,
TLS/domain setup, backup/restore, upgrades and troubleshooting. (Git-provider OAuth
is not in `.env`; it is registered per tenant in the Console.)

## Uninstalling / removing data (native edition)

```bash
# 1. If you set up the systemd user unit, stop and remove it first
systemctl --user disable --now agent-fleet 2>/dev/null
rm -f ~/.config/systemd/user/agent-fleet.service
# otherwise just stop `af start` with Ctrl-C

# 2. Wipe all data — DB, workspace homes (incl. Claude logins), extracted rootfs
af reset --all

# 3. Remove the program itself
rm -f ~/.local/bin/af
rm -rf ~/.local/opt/agent-fleet
```

- Steps 2 and 3 are independent: to uninstall but **keep your data** (e.g. before
  reinstalling), skip step 2. Data lives in `~/.local/share/agent-fleet`
  (or `$WS_DATA` if you overrode it), separate from the program.
- If `af` is already gone, remove the data manually. Note that Go module caches
  inside workspace homes are write-protected, so restore write permission first:

  ```bash
  chmod -R u+w ~/.local/share/agent-fleet && rm -rf ~/.local/share/agent-fleet
  ```

## Release layout

| tag | assets | purpose |
|---|---|---|
| `v<version>` | `agent-fleet-<version>.tar.gz` (compose bundle) / `agent-fleet-native-<version>-linux-{amd64,arm64}.tar.gz` (native) / `agent-fleet-rootfs-<r>-linux-{amd64,arm64}.tar.zst` (workspace rootfs) / `SHA256SUMS` | the release. Container images are on GHCR, not here |
| `rootfs-<r>` | `agent-fleet-rootfs-<r>-linux-amd64.tar.zst` | older releases only: their rootfs was published under its own tag, which they keep pointing at |
| `ssh-helper-v<semver>` | `af-ssh-helper_<semver>_{linux,darwin,windows}_{amd64,arm64}` / `install.sh` / `install.ps1` / signed `manifest.json` / `SHA256SUMS` | the Workspace SSH helper, released on its own schedule |
| `ssh-helper-channel` | the newest stable helper's installers and signed manifest | pre-release: the fixed channel address the helper's installers and `af-ssh-helper update` read |

The rootfs is what the native edition downloads on first start; it is **not for
standalone use** (`rootfs.json` inside the native tar pins its URL, version and
sha256). `<r>` is a content hash, and an extracted rootfs is kept per `<r>`, so an
update whose rootfs is unchanged downloads nothing more. Always verify downloads
against `SHA256SUMS` / the sha256 in `rootfs.json` (install.sh and `af start` do
this automatically).

What changed in each version is in the notes on every release, indexed in
[CHANGELOG.md](CHANGELOG.md).

## What is Agent Fleet?

Agent Fleet is a self-hosted Console for running coding agents such as Claude
Code, Codex, and GitHub Copilot in parallel. Start sessions in a browser and
follow or steer them from the chat mirror or terminal. Each user signs in with
their own agent account.

![The Agent Fleet Console showing the repository tree, chat mirror, and commit graph](docs/img/console-en.webp)

## A look around

| | |
|---|---|
| ![Launch dialog: pick the agent CLI, its model, reasoning effort, start mode and whether to run in a fresh git worktree](docs/img/launch-en.webp) | ![Chat mirror: the agent's question rendered as an answerable card with the options it offered](docs/img/mirror-en.webp) |
| **Start anything from one dialog**: pick the agent, model, reasoning effort and start mode, and run in a fresh git worktree or the working copy as it is. | **Follow and steer from the browser**: the agent's questions, plans and permission prompts arrive as cards you answer in place. |
| ![Three panes: the chat mirror, a live terminal attached to a shell session, and the repository's working-tree changes with a commit box](docs/img/split-en.webp) | ![Split panes: the commit graph with branch lanes on the left, the selected commit's diff on the right](docs/img/scm-en.webp) |
| **Split panes**: the mirror, a live terminal and the working-tree changes side by side. Each pane can also pop out into its own tab. | **Real git, in the console**: the commit graph beside the selected commit's diff, with staging and commit, for each working copy and worktree. |
| ![Usage tab: a stacked per-feature token chart over 30 days, KPI tiles for tokens, calls, cache reads, API-equivalent cost and unmeasured calls, and breakdowns by feature, agent and model](docs/img/usage-en.webp) | ![A terminal pane attached to a shell session, showing a build and a git status run](docs/img/terminal-en.webp) |
| **See where the tokens went**: token use by feature, agent and model, over 24h / 7d / 30d. Calls that report no tokens are counted separately, never as zero. | **A real terminal, too**: attach a plain shell, or an agent session started as Terminal (CLI), as a live PTY. Managed sessions show the chat only. |
| ![Sessions overview: one card per running session, grouped by repository, with the state chip, model and context usage on each](docs/img/overview-en.webp) | ![Fleet graph: one lane per session on a time axis, children under their parent, arrows for what passed between sessions, and each lane's state chip](docs/img/fleetgraph-en.webp) |
| **Every running session at a glance**: one card per session, grouped by repository and family. The ones waiting on you are coloured so they stand out. | **The fleet over time**: one lane per session, children under their parent, and arrows for what passed between them. Pan and zoom through the day. |
| ![Start screen: three sections, Start in a space (open), Start in a repository and Other; a prompt box, a strip with the agent, route and model, and a button naming the agent and model it starts](docs/img/start-en.webp) | ![Active view: sessions running now and waiting for you, as cards grouped by repository and space, with folded auto-run queues below](docs/img/active-en.webp) |
| **Start in a space or a repository**: one first prompt, then where, with the agent, route and model chosen in a single strip. | **What is running, and what waits for you**: cards grouped by repository and space; auto-run and schedule runs sit in their own folded groups. |

<sub>Screenshots use a demo dataset; the same views in Japanese are in
[README.ja.md](README.ja.md).</sub>

Open the Assistant for a daily summary of what waits for you.
[Assistant guide](https://github.com/k-k1/agent-fleet/blob/main/guide/user/chat/assistant.md)

For work that spans several repositories, write the instructions and the list of repositories
once in a project. Sessions started there with a first task get both. [Projects guide](https://github.com/k-k1/agent-fleet/blob/main/guide/user/sessions/projects.md)

Once a tenant administrator registers a Microsoft Entra app, agents can read Microsoft Teams
channels and threads as the signed-in member, and post after that member approves each message.
[Microsoft Teams guide](https://github.com/k-k1/agent-fleet/blob/main/guide/user/integrations/teams.md)

When the MCP catalog is enabled, members can find and add servers under
**Settings → MCP servers (used by sessions)** and see mcporigin's verdict on each server's operator.
Tenant administrators can set member add policy, feature servers and distribute
servers to the tenant. [MCP catalog guide](https://github.com/k-k1/agent-fleet/blob/main/guide/user/integrations/mcp-servers.md#add-a-server-from-the-mcp-catalog)

When the deployment and the tenant turn on Workspace SSH (preview), members connect to their own
workspace with `ssh`, `sftp` or a desktop agent app through the small `af-ssh-helper`, over the
deployment's HTTPS address. [Workspace SSH guide](https://github.com/k-k1/agent-fleet/blob/main/guide/user/workspace/ssh.md)

## Which agent does what

See [Agent capabilities](https://github.com/k-k1/agent-fleet/blob/main/guide/ref/agents.md) for the feature matrix and agent-specific details.

## License / bundled software

- Agent Fleet is licensed under the **Apache License, Version 2.0**; see
  [LICENSE](LICENSE), with the attribution notices in [NOTICE](NOTICE).
- **This repository is the primary distribution.** Official releases are published
  only here: <https://github.com/k-k1/agent-fleet-dist>. If you redistribute Agent
  Fleet, Apache-2.0 §4(d) requires you to carry the notices in `NOTICE` forward
  (they include that URL), so recipients can find the original.
- The distributed images and rootfs are a **lean build**: the agent CLIs
  (Claude Code / Codex / GitHub Copilot / Antigravity / Cursor / Grok Build / Kiro / OpenCode /
  Muse Code) are not bundled. Each user fetches verified, pinned versions from the
  respective upstream and signs in with their own account. Most CLIs are fetched on a
  workspace's first start, while Kiro (~855MB) is fetched the first time a Kiro session starts and
  Grok Build and Muse Code when the user installs them from their cards in Settings. This distribution
  intentionally does not redistribute the proprietary CLIs.
- For attribution of the bundled OSS, see the `NOTICE` file inside each tar.

## Disclaimer — autonomous agent execution

Agent Fleet runs AI coding agents that act on your behalf: they execute commands,
edit files, and commit and push to remote repositories. That includes running
**unattended** (scheduled runs that wake a stopped workspace), in
**permission-bypassing modes**, and through **shell / SSM sessions that run the
strings you send verbatim**. Such actions can be destructive or irreversible
(deleting data, force-pushing, changing infrastructure) and can incur charges on
your AI-provider and cloud accounts.

You are solely responsible for the workspaces, credentials, repositories, and
infrastructure you connect, and for reviewing what the agents do. Operate with
least-privilege credentials, keep backups, and prefer the approval gates
(shell-command confirmation, chat-bridge approve/deny) for destructive actions.

This software is distributed under the **Apache License 2.0** and, as stated in
that license, is provided **"AS IS", WITHOUT WARRANTIES OR CONDITIONS OF ANY
KIND**; the authors and contributors accept **no liability** for any damage, data
loss, downtime, or cost arising from its use (see `LICENSE`, sections 7–8). The
same applies to the third-party agent CLIs and services you connect; their use is
governed by their own terms.
