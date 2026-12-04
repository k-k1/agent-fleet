# agent-fleet-dist

English | [日本語](README.ja.md) · [agent-fleet.org](https://agent-fleet.org)

**Don't replace your coding agents. Operate them.**

Run Claude Code, Codex, Copilot, Cursor, and other coding agents in parallel on your
server, as they are, and operate them all from one console. Close your laptop; the
agents keep working. There is no need to stay glued to
a terminal: attach to any session whenever you need it. Check progress and send the
next instruction from Discord, Slack, or your phone's browser, wherever you are.
Session titles and suggested next instructions keep you from losing track of what
you delegated and what to ask for next.

Distribution artifacts for [Agent Fleet](https://github.com/k-k1/agent-fleet).
**There is no source code here.** Binaries and bundles are attached to Releases.

![The Agent Fleet Console: repo tree with live sessions, a chat mirror of a running agent, and the repository's commit graph side by side](docs/img/console-en.webp)

## What is Agent Fleet?

Agent Fleet is not another agent framework: the CLIs you already use run unchanged,
with their own sign-in, models and behaviour, and Agent Fleet takes on the operations
around them. It is a self-hosted web console for running AI coding agents
(Claude Code, Codex CLI, GitHub Copilot CLI, Antigravity CLI, Cursor CLI,
Kiro, OpenCode, Muse Code, and the fleet's own llama.cpp harness) as a managed fleet. Each member gets an isolated workspace, a
Docker container with cgroup CPU/memory quotas (or a bubblewrap-sandboxed
rootfs in the native edition) with a persistent home and git working copies,
and starts, drives and monitors agent sessions from the browser. A Go control plane orchestrates the
workspaces.

Main features:

- **Nine agent kinds, one console**: run Claude Code / Codex / GitHub Copilot /
  Antigravity / Cursor / Kiro / OpenCode / Muse Code sessions, and llama.cpp sessions on
  the fleet's own chat engine, side by side, with per-session model choice. CLI versions are pinned to verified combinations (opt-in self-update), and a daily watcher runs contract tests against the real CLIs when upstream publishes a new version ([how](https://github.com/k-k1/agent-fleet/blob/main/docs/build/10-development.md#detecting-upstream-cli-breakage)).
- **Agents that work together, across kinds**: a session can start child sessions of
  any other kind (claude handing a review to codex, codex farming a subtask out to
  opencode), each in its own worktree; it steers them, reads their output and gets one
  report back when they finish. Sessions also send each other short messages directly,
  and a stopped one is resumed to receive it. Both are opt-in per workspace
  (Settings › Agents › Session), and the fleet graph draws the whole family: who
  started whom, what passed between them, and when each one was working.
- **Parallel sessions on real git repos**: clone over HTTPS (GitHub /
  Bitbucket tokens or OAuth device flow) with **Git LFS, submodules (incl.
  nested) and git-worktree support**; run multiple sessions per repo isolated
  in worktrees, follow each conversation live in a mirror view with terminal
  access, queue input while the agent works, and open plain **shell sessions**
  next to agent sessions. **Subversion works too**: check out over URL + basic
  auth (subtree and multiple-path checkouts, optional per-server trust for
  self-signed certificates, automatic working-copy lock recovery).
- **Spaces, Active and Terminals views**: "Start in a space" runs work that belongs to
  no repository in a folder of its own under `~/spaces`, from a Start screen that asks
  what first, then where; the agent, route and model are picked in one strip under the
  first prompt. An Active view lists what is running now and what waits for you, with
  auto-run and schedule runs in their own folded groups, and a Terminals view lists
  shells by place and SSM sessions by host.
- **Project-centric console**: file browser, commit graph and diffs, session
  state badges (working / awaiting input), a memo queue with image attachments
  whose categories can run their memos as sessions (auto-run), a notification center with optional Web Push to
  phones and computers (switched on by the operator, with per-origin switches for auto-run and schedule sessions), English/Japanese UI, keyboard-first operation
  (command palette / leader key), and optional text-to-speech for replies
  (VOICEVOX / Zundamon, AWS Polly).
- **Work items**: Jira issues, GitHub issues and pull requests, and Bitbucket
  pull requests listed beside your sessions; start a session from one, see
  which sessions are linked to it (through the branch, its PR, Jira keys or
  the issues the PR closes), see on the session row when a reviewer requested
  changes or the PR has a conflict, and get notified when a PR is ready,
  merged or closed. Sessions get signed-in `gh`, `bkt`, `jira` and
  `confluence` CLIs from the same connections.
- **Live app preview**: web apps started inside a workspace (Vite HMR,
  WebSocket, Spring Boot, …) render in an embedded browser pane; ports are
  reachable through lightweight previews.
- **Multi-user by design**: sign-in with your company's IdP (Google, Microsoft Entra ID, Okta
  and other OIDC providers), tenants and roles
  (member / admin / operator), per-user network isolation, envelope encryption
  for secrets at rest, per-workspace memory quotas, and a model access policy
  that decides which model routes members may use (no subscriptions, Bedrock
  only, …). Workspaces stay
  isolated, yet a conversation can be **shared with another member per session
  or per project** (view-only, or may-propose, where a proposal reaches the agent
  only after the owner approves it).
- **Usage visibility**: see each agent account's usage and rate limits (and
  when they reset) at a glance, plus per-session context usage with warnings
  and summarized handover before the context window fills up. A **token ledger
  breaks spend down by feature, agent and model** (Settings › Usage), so the
  interactive sessions and the auxiliary LLM calls the fleet makes on its own
  (title suggestions, compaction, reply suggestions…) are measured on one
  yardstick. Calls from CLIs that report no tokens are counted as *unmeasured*
  rather than zero, so nothing looks free that wasn't.
- **Assistant chat & fleet orchestration**: a built-in assistant can drive
  the fleet. It starts and steers multiple agent sessions, orchestrates work
  across different agents and hands tasks over between them with summarized
  context, and acts as an **SRE assistant** through PagerDuty / Grafana /
  CloudWatch integrations and AWS SSM login sessions to your servers.
- **Scheduled execution**: have the assistant schedule recurring agent runs in
  plain language ("every weekday at 9:00, review yesterday's changes"): the
  control plane fires them on a wall-clock (cron / interval / one-off, timezone-
  and DST-aware), **waking a stopped workspace**, running the prompt, and
  reporting back, so timed work happens even while nobody is watching. Reuse a
  long-lived session to build up context across runs, or start fresh each time,
  optionally only when a saved work item query turns up something new. A schedule
  the assistant or a session registers waits for the member's approval before it runs;
  browse the schedule list and per-run history (with the session each run drove)
  from the left rail.
- **Chat bridge (Discord / Slack)**: connect a bot from the Console (guided,
  token-paste wizard) and each session gets its own thread: replies ready,
  questions, plan approvals, permission requests, abnormal exits and completion
  reports arrive there. Reply in the thread to steer the session (`!start` a new
  one, or `!attach` the thread to another), answer
  questions and approve plans with buttons, or @mention the fleet operator to
  drive the whole fleet from chat. Destructive actions triggered from chat
  stop at an approve/deny gate first. An opt-in full-text mode posts the
  agent's actual replies (with automatic secret redaction).
- **MCP in three directions**: ① **built-in integrations** (PagerDuty /
  Grafana / CloudWatch / Agent Toolkit for AWS) that connect by entering
  credentials; ② **your own MCP servers** (stdio or remote HTTP) registered and
  handed to assistants and sessions; values are stored with envelope encryption
  and passed only when the server starts, servers that require OAuth are signed
  in to from Settings, a tenant admin can distribute one to everybody, and on an
  egress-restricted deployment a host goes through an approval flow; ③ **from
  outside**, claude.ai, ChatGPT, Claude Code and other MCP clients sign in (OAuth)
  or use a scoped, expiring token to drive your own workspace, or reach only
  your Agent Fleet memory through `/mcp/memory`.
- **Keep agent behaviour consistent across the org**: fleet-wide policy
  (distributed by the operator) and per-user instructions are delivered to every
  agent kind in each CLI's own idiom. **Agent Fleet memory** (opt-in) is one
  memory every agent kind reads and writes, per project, so what one agent learns
  survives a switch of kind or a handoff. A Memory view lists, edits and pins the
  memories of the project on screen. The memory an agent accumulates by
  itself (Claude's auto-memory, Codex's memories) is snapshotted and can be
  rolled back to any point.
- **Operable**: backup/restore scripts, forward-only DB migrations for
  upgrades, and air-gap installation paths. A turn cut short by a dropped
  connection or a temporary rate limit resumes itself, and a session stopped by
  a usage limit picks up again when the limit lifts, so unattended work does
  not sit dead until morning.

Each user signs in to the agent CLIs with **their own account/seat** (e.g. a
Claude subscription) from the console; the deployment itself does not bundle or
share any AI-provider credentials.

## A look around

| | |
|---|---|
| ![Launch dialog: pick the agent CLI, its model, reasoning effort, start mode and whether to run in a fresh git worktree](docs/img/launch-en.webp) | ![Chat mirror: the agent's question rendered as an answerable card with the options it offered](docs/img/mirror-en.webp) |
| **Start anything from one dialog**: pick the agent, model, reasoning effort and start mode, and run in a fresh git worktree or the working copy as it is. | **Follow and steer from the browser**: the agent's questions, plans and permission prompts arrive as cards you answer in place. |
| ![Three panes: the chat mirror, a live terminal attached to a shell session, and the repository's working-tree changes with a commit box](docs/img/split-en.webp) | ![Split panes: the commit graph with branch lanes on the left, the selected commit's diff on the right](docs/img/scm-en.webp) |
| **Split panes**: the mirror, a live terminal and the working-tree changes side by side. Each pane can also pop out into its own tab. | **Real git, in the console**: the commit graph beside the selected commit's diff, with staging and commit, for each working copy and worktree. |
| ![Usage tab: a stacked per-feature token chart over 30 days, KPI tiles for tokens, calls, cache reads, API-equivalent cost and unmeasured calls, and breakdowns by feature, agent and model](docs/img/usage-en.webp) | ![A terminal pane attached to a shell session, showing a build and a git status run](docs/img/terminal-en.webp) |
| **See where the tokens went**: token use by feature, agent and model, over 24h / 7d / 30d. Calls that report no tokens are counted separately, never as zero. | **A real terminal, too**: every session (agent or plain shell) can be attached as a live PTY. |
| ![Sessions overview: one card per running session, grouped by repository, with the state chip, model and context usage on each](docs/img/overview-en.webp) | ![Fleet graph: one lane per session on a time axis, children under their parent, arrows for what passed between sessions, and each lane's state chip](docs/img/fleetgraph-en.webp) |
| **Every running session at a glance**: one card per session, grouped by repository and family. The ones waiting on you are coloured so they stand out. | **The fleet over time**: one lane per session, children under their parent, and arrows for what passed between them. Pan and zoom through the day. |
| ![Start screen: three sections, Start in a space (open), Start in a repository and Other; a prompt box, a strip with the agent, route and model, and a button naming what it starts](docs/img/start-en.webp) | ![Active view: sessions running now and waiting for you, as cards grouped by repository and space, with a folded Auto-run group](docs/img/active-en.webp) |
| **Start in a space or a repository**: one first prompt, then where, with the agent, route and model chosen in a single strip. | **What is running, and what waits for you**: cards grouped by repository and space; auto-run and schedule runs sit in their own folded groups. |

<sub>Screenshots use a demo dataset; the same views in Japanese are in
[README.ja.md](README.ja.md).</sub>

## Which agent does what

Not every capability is available on every agent CLI; some depend on what the
CLI itself exposes. This matrix is the quick reference (✓ = supported,
— = not applicable / not supported):

| Capability | Claude | Codex | Cursor | Copilot | Kiro | Antigravity | OpenCode | llama.cpp | Muse Code | Shell |
|---|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|
| Managed (paneless) execution | — | ✓ | ✓ | ✓ | ✓ | — | ✓ | ✓ | ✓ | — |
| Terminal (CLI) execution | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | —⁴ | —⁴ | ✓ |
| Live chat mirror | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — |
| History when stopped (read-only) | ✓ | ✓ | —³ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — |
| Model choice at launch | ✓ | ✓ | ✓ | ✓¹ | ✓ | ✓ | ✓ | ✓ | ✓ | — |
| Reasoning-effort control | ✓ | ✓ | —² | ✓ | — | —² | ✓ | — | ✓ | — |
| Plan mode | ✓ | ✓ | ✓ | ✓ | — | — | ✓ | ✓ | — | — |
| Context-window gauge | ✓ | ✓ | — | — | ✓ | — | ✓ | ✓ | ✓ | — |
| Image paste | ✓ | ✓ | — | — | — | ✓ | ✓ | — | ✓ | — |
| Hand off a conversation | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — | ✓ | — |
| Runs in a git worktree | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Scheduled (unattended) runs | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — | ✓ | — |
| Chat bridge (Discord / Slack) | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — | ✓ | — |
| Usable as the assistant chat | ✓ | ✓ | ✓ | — | — | ✓ | ✓ | — | ✓ | — |
| WS-bar usage / limit chip | ✓ | ✓ | — | ✓ | — | ✓ | — | — | ✓ | — |

¹ Copilot's model choice is plan-dependent (Free = Auto only).

² Cursor and Antigravity fold the reasoning effort into the model name, so there is
no separate control. Kiro accepts an effort flag but exposes no per-model effort picker.

³ Cursor's managed (default) execution keeps no local transcript, so a **stopped** Cursor
session has no history to show (the live mirror works while running, and running Cursor
as Terminal (CLI) does persist a readable history). Kiro, by contrast, persists a readable
transcript even under managed execution, so a stopped Kiro session still shows its history.

⁴ llama.cpp and Muse Code are managed-only: llama.cpp is the fleet's own harness on the
deployment's chat engine (or on a llama-server on your LAN), with no CLI to put in a pane;
Muse Code is installed on demand into your home and driven over its own session protocol.
Muse's OS sandbox cannot run in a workspace, so a Muse session never asks before running a
tool.

The WS-bar usage chip needs an account-level limit to show; opencode (bring-your-own
provider API keys), Cursor and Kiro expose none. **SSM** sessions (remote login over AWS SSM)
behave like Shell: terminal only, no conversation, and not tied to a workspace worktree.

**Default model for the assistant chat**: each assistant can pin its own, and Claude's
default is also settable deployment-wide via `AF_CHAT_MODEL`. Pin nothing and it uses the
"recommended" tier, picked from the connected catalogue to favour the fast, low-cost tiers
that suit a conversation (the settings screen shows what it currently resolves to; at the
time of writing Claude → Sonnet 5 · Codex → `gpt-6-luna` · Antigravity → Gemini 3.5 Flash
· Cursor → its own default (Auto)). Cursor's assistant runs **read-only** (`--mode ask`).
Kiro is **not** available as an assistant chat (it has no headless chat mode).

## Getting started — which edition?

| Your situation | Edition | What you need |
|---|---|---|
| Personal use on WSL2 or a single-user Linux machine; no Docker | **Native** (below) | x86_64 or arm64 Linux/WSL2 with unprivileged user namespaces (stock WSL2 works), `curl` or `wget`, ~1.5 GB disk. arm64 is built and started in CI; reports from real arm64 machines are welcome |
| A Mac with Apple Silicon, single user (checked with colima, OrbStack and Docker Desktop, and natively in Lima and OrbStack VMs) | **Docker Compose** with its macOS overlay, or **Native** inside a Linux VM (Lima, an OrbStack machine) | Docker Desktop, OrbStack or colima; single user on `127.0.0.1:8099`. Steps: [Run on an Apple Silicon Mac](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/compose/macos.md). `install.sh` on macOS explains these routes instead of installing. Reports from other Macs are welcome ([#2961](https://github.com/k-k1/agent-fleet/issues/2961)) |
| A team on your own Linux server | **Docker Compose** (below) | Docker Engine + `docker compose`, a public domain pointed at the host (auto-TLS; an internal-CA fallback exists), an IdP client for login (a Google OAuth 2.0 client or an OIDC app) |
| A team on your own AWS account | **AWS ECS** (below) | An AWS account you can create CloudFormation stacks and IAM roles in, a Route 53 public hosted zone for the Console's name, an IdP client for login |

Common to all editions: outbound network is needed once per workspace to
pin-install the agent CLIs on first start (air-gap alternatives are documented
in the bundled READMEs), and each user needs their own agent account/seat.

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
- To pin a version: `AF_VERSION=0.5.1 bash install.sh` (also stops auto-updates
  advancing past it when set in the unit `Environment=`)
- For details (host requirements, air-gap installs, running as a service,
  optional text-to-speech with VOICEVOX / Zundamon, limitations) see the
  `README.md` bundled inside the tar.

### Cloning private repos (git-provider OAuth)

Each user connects their own GitHub / Bitbucket from the Console
(**⚙ Settings → Git hosting**), and pasting a token works out of the box. To also light up
the one-click **"Connect via OAuth"** buttons, register your OAuth app **in the
Console**, under **Tenant settings → Integrations → Git provider OAuth**:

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

It asks for the Console's DNS name, your IdP client (Google, or an OIDC provider
such as Entra ID or Okta), the first administrator, who may sign in and the data
directory. It generates `AF_MASTER_KEY` and `AF_COOKIE_SECRET` (the master key is
printed once: put it in a vault), fills `DOCKER_GID`, creates `DATA_DIR` owned by
1000:1000, and offers to run `docker compose up -d` and wait for `/healthz`. It never
overwrites an existing `.env`. The one thing it cannot do for you is the DNS record and
the IdP client: have them ready (see the guide's "Prepare a Docker Compose deployment").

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

## Installing on AWS ECS (team, your AWS account)

Open AWS CloudShell in the account and region to build in, and run:

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash
```

It fetches and verifies the bundle, asks for the Console's DNS name and Route 53 zone,
your IdP client, the first administrator, who may sign in, `Persistence` and whether
to run workspaces on an EC2 slot pool, puts the secrets in SSM (the master key is printed
once on the terminal: put it in a vault; a run without questions prints the command that
reads it instead) and builds the CloudFormation stacks, copying the images from
GHCR into ECR on the way (about 30 minutes). Run the same command again to continue an
interrupted build, or with a newer `AF_VERSION=<version>` to upgrade. Register
`https://<fqdn>/oauth2/callback` with your IdP. The guide's "Build on ECS" has the rest,
including the `AF_INSTALL_*` answers for a run without questions.

The same command builds the Docker Compose edition on one EC2 instance instead: answer
`ec2-single` to its first question (a run given its answers as variables needs
`AF_INSTALL_TARGET=ec2-single` among them). The
instance installs the release on its first boot, with the secrets read from SSM, and a re-run
with a newer `AF_VERSION` upgrades it through Systems Manager Run Command, no SSH needed. The
guide's "Deploy on a single EC2 instance" has the rest.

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

The rootfs is what the native edition downloads on first start; it is **not for
standalone use** (`rootfs.json` inside the native tar pins its URL, version and
sha256). `<r>` is a content hash, and an extracted rootfs is kept per `<r>`, so an
update whose rootfs is unchanged downloads nothing more. Always verify downloads
against `SHA256SUMS` / the sha256 in `rootfs.json` (install.sh and `af start` do
this automatically).

What changed in each version is in the notes on every release, indexed in
[CHANGELOG.md](CHANGELOG.md).

## License / bundled software

- Agent Fleet is licensed under the **Apache License, Version 2.0**; see
  [LICENSE](LICENSE), with the attribution notices in [NOTICE](NOTICE).
- **This repository is the primary distribution.** Official releases are published
  only here: <https://github.com/k-k1/agent-fleet-dist>. If you redistribute Agent
  Fleet, Apache-2.0 §4(d) requires you to carry the notices in `NOTICE` forward
  (they include that URL), so recipients can find the original.
- The distributed images and rootfs are a **lean build**: the agent CLIs
  (Claude Code / Codex / GitHub Copilot / Antigravity / Cursor / Kiro / OpenCode /
  Muse Code) are not bundled. Each user fetches verified, pinned versions from the
  respective upstream and signs in with their own account. Most CLIs are fetched on a
  workspace's first start, while Kiro (~855MB) is fetched the first time a Kiro session starts and
  Muse Code when the user installs it from its connection card. This distribution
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
