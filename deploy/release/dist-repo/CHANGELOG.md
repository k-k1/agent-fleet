# Changelog

Release notes index for [Agent Fleet](https://github.com/k-k1/agent-fleet-dist). Each entry links
to the release, where the full notes are. 日本語は [CHANGELOG.ja.md](CHANGELOG.ja.md)。

## [0.65.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.65.0) — 2027-01-03

A project can now have a coordinator session that divides the work among sessions in its repositories, and the Assistant can read MCP servers you turn on and suggest work from them. All settings are on one full-screen screen with search, and settings changed on another screen are no longer overwritten.

## [0.64.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.64.0) — 2026-12-30

Projects give sessions shared instructions and a list of repositories for work that spans several of them. The Assistant now writes its daily summary and messages during the day with a model, and offers buttons to start work on a pull request or answer a session's question.

## [0.63.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.63.0) — 2026-12-28

The Assistant has a main conversation that shows what is waiting for you, and sessions can watch GitHub Discussions. On EC2 slot pools, administrators pick a machine from one list, and a pixel cat now runs while your agents work.

## [0.62.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.62.0) — 2026-12-26

The browser terminal can scroll back and copy a selection with Enter, and Pi can read files and images you attach. Child sessions can work in folders within their parent's space, and Microsoft Teams watches can reply to mentions with permission granted once per watch.

## [0.61.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.61.0) — 2026-12-24

Pi joins as a new agent in Managed sessions, on a Gemini API key, an OpenAI API key or a ChatGPT subscription. Microsoft Teams leaves preview: agents can find mentions of you, attach files, use your chats, watch a channel, and post from a schedule you permitted.

## [0.60.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.60.0) — 2026-12-22

Grok Build joins as a new agent, in Managed and Terminal (CLI), signed in with a Cursor account. Sessions can read Microsoft Teams channels and post to them after you approve each post (preview), and one computer can now keep Workspace SSH devices for several tenants and several Agent Fleet addresses.

## [0.59.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.59.0) — 2026-12-20

Members can now reach their own workspace over SSH from their computer, with `ssh`, `sftp`, Claude Code Desktop or Codex Desktop, once the deployment and the tenant turn the preview on. Plan buttons in Discord and Slack decide only the plan they were posted for, and several Terminal (CLI) sends that could be lost are now delivered or refused with the reason.

## [0.58.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.58.0) — 2026-12-16

GitLab and Gitea or Forgejo now work much like GitHub in the Console: merge request state on session rows, items in the issue tracker view, comments, merges, and sessions started from an issue or a merge request. The deployment's Bedrock route lets members pick a model and see their remaining budget, and prompts sent to an OpenCode terminal that is still starting are no longer lost.

## [0.57.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.57.0) — 2026-12-13

The Console can add and distribute MCP servers from the catalog, connect to GitLab and Gitea or Forgejo, and use read-only Zabbix connections. Single-EC2 installations support Graviton, and Docker Compose supports external TLS without starting bundled Caddy.

## [0.56.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.56.0) — 2026-12-09

The Console can group issues, tickets and pull requests by stage and link existing sessions to them. You can connect several Grafana, CloudWatch or AWS accounts, and the CloudShell installer can pause, resume and tear down single-EC2 deployments. The Workspace now defaults to Node.js 24 LTS.

## [0.55.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.55.0) — 2026-12-06

Sessions can now watch a GitHub issue or a Jira ticket, and the AWS CloudShell installer also pauses, resumes and tears down an ECS deployment, keeping its NAT Elastic IP for the next build. Codex sessions get Agent Fleet's own tools back, the account menu shows the running release on Docker Compose, and Compose backups and upgrades no longer trip over shell characters in `.env` secrets.

## [0.54.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.54.0) — 2026-12-04

A single command in AWS CloudShell now builds or upgrades an ECS or ec2-single deployment, and on Linux the Docker Compose installer now writes `.env`; Compose also gets a one-command `update.sh`. Deployment administrators are told when a newer release is out, MCP tool calls are counted with an optional daily limit per member, and the Terminals view shows cards you can duplicate.

## [0.53.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.53.0) — 2026-12-02

Claude Code sessions can now use skills served by MCP servers and Remote Control, because Agent Fleet no longer switches off Claude Code's feature-flag fetching by default. Settings gets a subscription limit history chart, the Active view can archive the stopped sessions of a worktree in one step, and Antigravity's quota handling and model pins follow its latest release.

## [0.52.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.52.0) — 2026-11-29

Distributed MCP servers can ask members to confirm a tool call on a card in the Console, and tenant administrators can distribute Google Workspace from one preset. Auto-run gets a per-member limit and per-category headings in the Active view, pull request status stays current across the Console, and Antigravity sessions show what they ran.

## [0.51.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.51.0) — 2026-11-27

Spaces now support more ways to start and hand off work, and share one Agent memory project. Distributed MCP servers can share a sign-in, the Active view shows recent stops, and Auto-run keeps tracking a session when you move it to another agent.

## [0.50.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.50.0) — 2026-11-25

Spaces give work that belongs to no repository a folder of its own, started from a reorganised
Start screen, and shells and SSM sessions get a Terminals view. A new Active view lists what is going
on now, the launch dialog picks agent, route and model in one strip under the first prompt, and
Web Push can be switched off per origin.

## [0.49.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.49.0) — 2026-11-23

Sessions can reach your phone or computer with Web Push while the Console is closed. Memo auto-run
memos can each name their own agent, model and effort and a start time, and a repository can carry
its queue settings in a file. Schedules that a session writes now wait for your approval.

## [0.48.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.48.0) — 2026-11-21

Agent memory gets its own view in the Console, and each memory opens and edits like a file. Memo
auto-run gets an Auto-run view of its runs, and queue messages can wait for one another or be
handed back. Members and tenant administrators can see a daily usage history, and Claude Code lets
you choose who resumes a session after a usage limit.

## [0.47.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.47.0) — 2026-11-18

Tenant and deployment administrators can now choose which model routes members may use, and
whatever they forbid disappears from members' screens. The Console's left pane becomes an activity
bar with one view at a time, memo auto-run can tidy the waiting memos and take work items, and an
ECS EC2 member can boost their next start one size up. On ECS, read the Upgrade notes before
running `update.sh`: `10-data` has to be updated first.

## [0.46.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.46.0) — 2026-11-16

Memo categories can now run their waiting memos as sessions, by a press or by themselves within
limits you set, once a tenant administrator allows it. Re-authenticating an agent keeps the current
login until the new one completes, and a quarantined ECS EC2 slot can be returned from the Console.
On ECS, read the Upgrade notes before running `update.sh`: `10-data` has to be updated first.

## [0.45.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.45.0) — 2026-11-13

`watch` can now wait for GitHub releases and tags, a PR's first failing check, and another
session going idle or stopping, and the mirror shows a session's live watches. Tenant
administrators can set launch defaults and team repositories for Start, and the ECS EC2 pool gains
wedged-slot detection, opt-in rescue steps for dark slots and a force-stop for registered slots.
Read the Upgrade notes if your sign-in or Git provider sits behind a redirect to another host.

## [0.44.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.44.0) — 2026-11-12

A schedule can now wait for a saved work item query to turn up something new before it starts a
session, and a chat thread can start a new session or move to another one with `!start` and
`!attach`. Bitbucket Pipelines runs can be watched like GitHub Actions runs, Settings › Machine can
clear build output, unpinned Gradle versions and old `~/.af-work` folders, and Muse Code's own
memory is versioned and imported like Claude Code's. Read the Upgrade notes if you run the ECS
templates or the deployment's Bedrock route.

## [0.43.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.43.0) — 2026-11-10

Sessions can now wait for a pull request, a review or a set time with the new `watch` tool, and an
opt-in memory tidy-up drafts fixes to agents' memories for you to approve. Workspaces can start at
sign-in or move to a new image on their own, and the Tool permissions switch in Settings › Agents
now does what it says. Read the Upgrade notes before updating: the Control Plane no longer starts on
a weak `AF_MASTER_KEY` or `AF_COOKIE_SECRET`.

## [0.42.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.42.0) — 2026-11-08

This release is mostly security hardening from an assessment of the Control Plane, the Agent and the
AWS templates, with stricter defaults for sign-in, cookies, tokens and the terminal clipboard. Idle
sessions are now halted even with a Console terminal left open, and the permission card's **Allow**
works again on long or multi-line Bash commands. Read the Upgrade notes before updating: `AUTH` must
now be set, and ECS deployments deploy `10-data` first.

## [0.41.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.41.0) — 2026-11-06

A Terminal (CLI) claude session can run on an Anthropic API key, and one that stops at its
subscription usage window can carry on there instead of waiting. Sessions can be told about their
pull request's CI failures and review feedback, the AWS egress gateway can pass SSH git and
database traffic to named destinations, and ecs-ec2 slots follow Amazon's AMI updates without a
stack deploy.

## [0.40.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.40.0) — 2026-11-03

Sessions can use Confluence through a bundled `confluence` CLI on the existing Jira connection, and
session rows now show when a pull request has requested changes or a merge conflict.
Background shells can be stopped one by one, a Start working draft can be set aside as a memo, and
Claude's idle compaction can be switched off.

## [0.39.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.39.0) — 2026-11-02

Sessions now link themselves to the issues, tickets and pull requests they work on, and tell you
when a pull request is ready to merge, merged or closed. Plans can be reviewed automatically for
several rounds, Home gets an "At a glance" section, and OpenCode 1.x is no longer supported.

## [0.38.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.38.0) — 2026-10-31

Settings AWS profiles on one IAM Identity Center portal can share a single login, every
`af-aws-exec` run shows in the session that made it, and your own `~/.aws/config`, `~/.ssh/config`
and gcloud configurations can be imported into Settings.

## [0.37.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.37.0) — 2026-10-30

A Mac with Apple Silicon is supported for a single user, terminal panes side by side no longer
garble each other's text, and a Cursor session on Default runs Auto, so a Free plan can use it.

## [0.36.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.36.0) — 2026-10-28

Agents' skills can now be browsed read-only, the assistant moves past a backend held up by a usage
or rate limit, and work items are marked when they have new activity.

## [0.35.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.35.0) — 2026-10-26

On AWS, workspace web traffic can now leave through an optional egress gateway that records it and
can enforce the allowlist. Tenant admins can distribute OAuth MCP servers, memory gets its own MCP
endpoint, and Toolchains keeps JDK and Node.js patches current.

## [0.34.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.34.1) — 2026-10-23

ECS deployments can now turn on the `/mcp` endpoint and MCP sign-in (OAuth) that 0.34.0 shipped.
0.34.0's template had no way to set them.

## [0.34.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.34.0) — 2026-10-23

MCP sign-in works in both directions. Remote MCP clients such as claude.ai and ChatGPT can connect to
Agent Fleet by signing in instead of pasting a token, and you can sign in to MCP servers that require
OAuth from Settings so your sessions can use them. EC2 pool slots get a force-stop and more memory
headroom for the host, and the Jira CLI copes with a flaky network.

## [0.33.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.33.0) — 2026-10-21

The tenant Members page shows each member as a card with live sessions, last activity, home disk,
memory and CPU. A full home disk or a CLI that failed to install is now reported to the member and the
tenant admin instead of surfacing as a broken session. The command palette searches Agent memory, and
loopback URLs in Markdown open the workspace preview.

## [0.32.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.32.1) — 2026-10-19

A fix release for 0.32.0: memory suggestions no longer run in the background unless you ask for it,
stopped opencode sessions show their history again, and the bundled Jira CLI creates issues without
`jira init`.

## [0.32.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.32.0) — 2026-10-18

A session can move to another agent, carrying its conversation and working state, and offers the
move when it hits a usage limit. Apps that sign in with Google can sign in on a preview host through a
development sign-in, the workspace bundles a Jira CLI, and opencode is now opencode 2. Agent memory
gets an experimental review that suggests memories from finished sessions, and can be used from
agents outside Agent Fleet.

## [0.31.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.31.0) — 2026-10-14

Members of a tenant can send each other messages and requests through a new inbox, opt in to
sharing their usage limits on a limit board, and land on a Home view that shows what is waiting for
them. Agent memory gets a browser in Settings with search, edit, restore and purge, and imports from
muse and memory bundles. The owner of a workspace can open any port it listens on in the preview
without registering it first.

## [0.30.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.30.0) — 2026-10-09

Follow-up prompts can wait in a per-session queue while a turn runs, folders download as zip,
and the Console terminal copies and pastes with Ctrl+C and Ctrl+V. Agent Fleet memory takes over
from claude's own memory while it is on, and can be written back to it. Expiring GitHub App and
Google Cloud tokens renew themselves, and Chromium works on ecs-ec2 workspaces.

## [0.29.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.29.1) — 2026-10-07

A fix release for 0.29.0: Agent Fleet's own MCP tools work again with the Claude Code version 0.29.0
ships, and a finished claude session no longer shows as in progress for up to a minute.

## [0.29.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.29.0) — 2026-10-07

SVN working copies get a Show log and a Local changes view, and claude's existing auto-memory can be
imported into Agent Fleet memory. A Terminal claude or Antigravity session that stops making progress
no longer keeps its workspace awake. Image generation through Antigravity and codex works again, Muse
Code questions can be answered, and the Console's Japanese wording follows one glossary.

## [0.28.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.28.0) — 2026-10-04

Past sessions' conversations can be searched from the command palette and by agents, and sessions can
be found by the issue or pull request they belong to. A session can carry a spend budget and stops
after its turn when it reaches it. Agents can share an Agent Fleet memory across every agent kind,
off until each member turns it on. GitHub can be connected through a built-in app, the inpaint mask
is painted on the picture, and a LAN ComfyUI can be set from the admin panel. On AWS, member secrets
can be sealed with a KMS key.

## [0.27.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.27.0) — 2026-10-03

Members can run Google Cloud commands as themselves with `af-gcloud-exec`, from profiles in Settings with
a Console login, as they already could for AWS. The WS bar shows which AWS and Google Cloud profiles are
signed in, and a single AWS profile can be logged out. Peer, operator and scheduled messages queued for a
Managed session now survive a stop or an Agent restart. On ECS, Recreate, Clean home and Destroy reach
the EFS home, and ecs-ec2 slots can be reserved for replacement at their next start. The CP task role on
ECS is narrowed further; operators of a custom AMI or a restricted deployer have something to check.

## [0.26.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.26.0) — 2026-10-01

Each version is now one GitHub Release that carries the workspace rootfs too, and the native package
ships for arm64 Linux as well as amd64. Stop in a Managed session now takes two steps: the first ends
the running turn and keeps what is queued, and a second also discards the queue. The mirror shows a
claude reply while it is being written. On AWS, Recreate and Clean home used to report success and
remove nothing; they now work on ecs-ec2 and are refused on ecs. AWS credentials of the workspace or
its host are no longer handed to agent sessions; operators of AWS and cloud Docker deployments have
steps to take.

## [0.25.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.25.0) — 2026-09-29

Branch names for a session started from a work item now follow the repository's own rules — its
git-flow settings, a `.agent-fleet/branches` file or Bitbucket's branching model. Open pull requests in
Work items show their CI status and conflicts. `af-aws-exec` runs your assume-role and
`credential_process` profiles, and Settings › AWS profiles/SSM logs in from the profile's row. A
Managed session that fails to start now shows what its CLI printed.

## [0.24.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.24.0) — 2026-09-27

The AWS profiles in Settings now work with the AWS CLI, SDKs and build tools in your workspace, and
the Console asks you to log in when one needs it. Deleted worktrees go to the trash and come back
at the same path with their uncommitted changes. Sessions that need you stand out, and **Alt+U**
jumps to the next one. The image studio is usable on a phone, starts from a repository row and runs
several studios at once. The model pickers show API list price, context window and retirement.

## [0.23.2](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.23.2) — 2026-09-25

Each terminal session gets its own scratch folder, removed along with the session, and
**Settings › Machine** can empty the caches go, npm, uv and pip leave in your home. Around them,
a child you asked not to be notified about no longer leaves a red dot behind, the working-copy
delete shows which sessions run in each copy, and the Files pane no longer shows Agent Fleet's own
data folder.

## [0.23.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.23.1) — 2026-09-24

An image studio, where a session's agent rewrites the generation draft as you talk and a person
presses generate, and session deletion that always goes through the trash and never takes a
worktree with it. Around them, a cleanup for the cache deleted sessions leave behind, a view of
the disk Agent Fleet uses, translation for questions and peer messages, and selectable text in PDFs.

## [0.23.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.23.0) — 2026-09-23

Two new kinds of session: **llama.cpp**, driven by the fleet's own harness on the deployment's
chat engine or on a llama-server of your own, and **Muse Code**, Meta's coding agent. Around them,
a fleet graph that draws every session as a lane on a time axis, picture editing by instruction
with masks and reference pictures, AI assistance that can be pinned per feature to an agent and a
model, and stopped sessions that move to the archive instead of being deleted.

## [0.22.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.22.1) — 2026-09-18

One fix, for `ecs-ec2` deployments that run the fleet's own inference engines. Taking a model
in failed before it fetched a byte on any deployment that never picked an engine tools image by
hand, and the only line that reached the Console pointed at the documentation instead of at the
cause.

## [0.22.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.22.0) — 2026-09-18

PostgreSQL and MySQL now run inside the workspace — one database per working copy, no
Docker, nothing to install by hand — driven from a terminal with `af-db` or from a
Databases tab in the settings. The model catalogue reads like a catalogue too: a model
carries the name its publisher gave it and the pictures it was shown off with, a
repository's quantisations say what fits the GPU before anything is downloaded, and
members pick a model by name rather than by id.

## [0.21.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.21.0) — 2026-09-16

Taking a model in is one press now: search, read the plan, confirm. The S3 bucket behind
the catalogue became the ledger, so bytes nobody declared are visible instead of billed
in silence. A deployment can also run several image engines at once, and every
member — not only an administrator — can see whether the engines are awake.

## [0.20.2](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.20.2) — 2026-09-16

One fix for a production outage first seen in 0.20.0 where the agent exhausted EFS
burst credits by sweeping all project directories on every transcript lookup.

## [0.20.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.20.1) — 2026-09-16

Two fixes for a production outage first seen in 0.20.0: every session row disappearing
from the left pane after a 5xx response, and Settings → Git hosting never finishing
its first load.

## [0.20.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.20.0) — 2026-09-13

Images are generated and browsed in the Console itself, every running session fits on one
screen, and the inference engine's instance is bought by the Control Plane from a list of offers —
one of which can be Spot.

## [0.19.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.19.0) — 2026-09-11

Model ingest opens to tenant administrators, image generation on the deployment's own
ComfyUI now edits and inpaints, takes LoRA and a seed, and the image engine can be bought on
Spot. A member's home disk can be grown without stopping it, and a pull request opened in
work items shows its review and CI state — with GitHub pull requests appearing again.

## [0.18.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.18.0) — 2026-09-10

A session can now start sessions of its own and look after them, models for the
self-hosted engines are found and taken in without leaving the Console, image generation
can run on the deployment's own ComfyUI, and a deployment can be given a colour and a name
so several environments are told apart at a glance.

## [0.17.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.17.0) — 2026-09-09

An ECS deployment can now run inference on its own GPU, on an instance that only exists while
somebody is using it: a model that appears in opencode's launch menu, and image generation
that needs no external account. Sessions can also be told to stop themselves once the work
is done, and image generation gained a second provider.

## [0.16.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.16.0) — 2026-09-07

Sessions that cannot draw can now generate images, and the pictures land in the
conversation. The Zundamon voice runs only while someone is listening instead of around
the clock, and Settings gains a Machine tab that says what your workspace is actually
running on.

## [0.15.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.15.1) — 2026-09-05

The workspace image is now published for arm64 as well as amd64, so an `ecs-ec2` deployment
can run Graviton slots on the official images. The code is identical to 0.15.0.

## [0.15.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.15.0) — 2026-09-05

The workspace image moves to Debian 13, the file list keeps up with the agent on its own,
and the settings behind AI assistance now have a tab of their own. The new base image also
moves Python from 3.11 to 3.13 — see Upgrade notes.

## [0.14.2](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.14.2) — 2026-09-01

A deployment backed by a managed database would start answering 500 to everything about a
week after it was deployed, and nothing said so. Uptime is now drawn as a heatmap, and the
preview settings have a screen of their own.

## [0.14.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.14.1) — 2026-09-01

A workspace setting could not be saved at all on a deployment backed by Postgres, and
the user guide would not open from inside a workspace. Preview settings now show the URL
you actually have.

## [0.14.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.14.0) — 2026-08-31

A web app running in a workspace can be opened at a URL of its own — a subdomain minted
on every start, behind sign-in by default and shareable with your tenant. The File pane
now renders PDFs and gives Office documents a text preview, and the user guide has become
a tree of its own in English and Japanese.

## [0.13.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.13.1) — 2026-08-28

A Bitbucket query in the issue tracker is now assembled from what you pick instead of a
string you had to invent, and a ticket that several queries return is listed once. A
Claude session no longer reports itself as waiting for input while it is still writing.

## [0.13.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.13.0) — 2026-08-28

Issues, pull requests and tickets from GitHub, Jira and Bitbucket appear in the left
rail, and a session starts from the one you picked. On `ecs-ec2`, a workspace now has a
memory limit of its own, so a heavy one can no longer take its machine down with it.

## [0.12.4](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.12.4) — 2026-08-26

A workspace on an `ecs-ec2` deployment could not start after upgrading to 0.12.3. This
release fixes that; upgrade straight to it.

## [0.12.3](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.12.3) — 2026-08-26

Importing a repository is an asynchronous job now, so a large clone or checkout no
longer looks like it succeeded when it did not. Settings can be carried to another
environment in one file, an `ecs-ec2` deployment keeps its outbound IP across a rebuild,
and a workspace that could not start — or started slowly — on `ecs-ec2` behaves.

## [0.12.2](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.12.2) — 2026-08-25

Agent memory can be imported with the history it came with, workspace resource figures
appear on ECS deployments, and the admin Egress screen works on Postgres.

## [0.12.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.12.1) — 2026-08-25

Three fixes found while bringing a real `ecs-ec2` deployment up on 0.12.0: a Graviton
Control Plane that quietly came up on x86_64, per-member cost figures that never
settled on a member account of an AWS organization, and agent memory that could not be
imported into a workspace that had just been created.

## [0.12.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.12.0) — 2026-08-25

A workspace no longer stays up — and billed — because a session is waiting for a
person. Questions, plan approvals and permission requests are kept when the session is
folded and answered afterwards in the session list, tool approvals are a choice rather
than always skipped, and a session can be handed to another member of the tenant.

## [0.11.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.11.0) — 2026-08-23

Tenant administrators register their own GitHub and Bitbucket OAuth apps, the Control
Plane can run on Graviton, and a set of `ecs-ec2` workspaces that hung on "starting" or
quietly kept costing money now behave.

## [0.10.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.10.0) — 2026-08-22

The machine a workspace runs on is something a tenant chooses per member, including
Graviton, and vendor icons in `.drawio` diagrams now draw. Administrators can delete
what they used to be able to create only, and a handful of sessions that looked broken
were not.

## [0.9.3](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.9.3) — 2026-08-21

One fix for administrators: you can now take yourself off a tenant's roster, as long as
it is not the last roster you are on.

## [0.9.2](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.9.2) — 2026-08-21

A follow-up to the EC2-backed persistent workspaces of 0.9.0, from running one as a
real deployment: a home created from the pre-baked *golden* snapshot could not start at
all, and baking a golden by hand ran into a step that never completes.

## [0.9.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.9.1) — 2026-08-21

A maintenance release for AWS deployments, from standing one up end to end: read-aloud
never worked on ECS at all, a workspace created after the Control Plane started could
not be reached from it, and the two screens a brand-new deployment shows first were
blank.

## [0.9.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.9.0) — 2026-08-21

Signing in is no longer tied to Google: any OpenID Connect provider or GitHub can be
enabled, and one deployment can be divided into departments that own their own sign-in
page, roster and permitted networks. On AWS there is a new runtime that keeps each
person's home on a disk that survives a stop, with the cloud bill shown per member
beside it. In the Console, `.drawio` files open as diagrams, every session lists the
files it changed, and passages of a conversation can be highlighted for the people you
shared it with.

## [0.8.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.8.0) — 2026-08-13

A session's conversation can be shown to another member of your tenant, a new session
can branch from any past message with the conversation copied as-is, the main area
lays out as a tabbed grid as well as split panes, and sessions can send each other a
one-line message without going through you.

## [0.7.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.7.0) — 2026-08-07

OpenCode signs in with your opencode.ai account from the Console and lets you choose
which plan its sessions run on, interrupted Claude turns pick themselves back up
without an assistant in the loop, and AWS's Agent Toolkit joins the built-in MCP
integrations.

## [0.6.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.6.0) — 2026-08-02

An agent can hand you the browser page it is driving, so you take over for the final
click, and the Console speaks English end to end instead of falling back to Japanese.
**Docker Compose installs change in this release: the container images are pulled from
GHCR instead of being loaded from an image tarball.**

## [0.5.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.5.1) — 2026-08-01

A rebuild that removes an internal string the Console bundle had been carrying, plus
the gate that will keep it from happening again. **The downloads for 0.1.0 through
0.5.0 have been withdrawn — please use this release instead.**

## [0.5.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.5.0) — 2026-08-01

Working sets split the Console's left pane by project, you can register your own MCP
servers, an agent's memory is versioned and portable, and the editor can propose a
change you review as a diff.

## [0.4.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.4.0) — 2026-07-27

Token usage is broken down by feature, files open for edit in the Console, things you
lock stay put, and a turn that dies mid-flight resumes itself.

## [0.3.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.3.0) — 2026-07-25

Kiro joins the agent CLI lineup, the composer offers reply suggestions, and the fleet
operator can answer questions and review plans on your behalf.

## [0.2.3](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.2.3) — 2026-07-24

Memos can be dragged straight into a session, plus a set of smaller fixes.

## [0.2.2](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.2.2) — 2026-07-24

Panes can be popped out into their own browser tab, schedules gained a detail and edit
view, and Cursor can back the assistant chat.

## [0.2.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.2.1) — 2026-07-23

Bitbucket connection fixes and a unified session handoff modal.

## [0.2.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.2.0) — 2026-07-23

The largest release so far: sessions can be driven from Discord and Slack, prompts can
run on a schedule, Cursor CLI joins the lineup, Subversion working copies are
supported, and the `native` host binary updates itself.

## [0.1.2](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.1.2) — 2026-07-21

A hotfix for the `native` runtime, where Claude sessions could become completely
unable to accept input.

## [0.1.1](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.1.1) — 2026-07-21

A documentation and packaging follow-up to the first release, plus one Console change.

## [0.1.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.1.0) — 2026-07-21

First public release. Agent Fleet is a self-hosted console for running AI coding
agents as a fleet: each member gets an isolated environment and drives agent sessions
from the browser.
