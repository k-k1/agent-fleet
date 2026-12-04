---
audience: "everyone; most often a member asking \"why did it stop?\" and an administrator asking \"what should I set?\""
source_of_truth: "this table for the fixed values; the limit's own screen for anything a tenant or deployment sets"
---

# Limits and defaults

English | [日本語](limits.ja.md)

This page collects the limits in one place because a limit is only ever met at the worst possible moment,
and the reader then needs three things at once: what the ceiling is, who can raise it,
and what happens when it is reached.

## Fixed in the product

These do not vary by deployment.

| Limit | Value | What happens at it |
|---|---|---|
| Session title | 80 characters | Control characters are stripped and the title is truncated. **Enforced identically at every layer on purpose**; see below |
| Browser pane: Chromium processes | 1 per workspace | — |
| Browser pane: concurrent pages | 2 per workspace | A third cannot be opened until one is released |
| Browser pane: viewport | 1600×1200 (DPR 1) | Larger is clamped |
| Browser pane: frame rate | 12 fps while visible (JPEG quality 70) | Not usable for video |
| Browser pane: hidden page retention | 60 seconds | After that the page is released and rebuilt from the saved port and path on return |
| Browser pane: console messages kept | 200 | Oldest are dropped; this is not a persistent log |
| Folder zip download: files / folders / depth | 20,000 / 4,000 / 32 levels | Refused with 413 and a message naming the limit; nothing is truncated |
| Folder zip download: bytes read | 512 MiB | Counted on the bytes actually read, not the listing, so a file that grows mid-build is caught; refused with 413 |
| Folder zip download: entries looked at / summed name length | 100,000 / 4 MiB | Refused with 413 |
| Folder zip download: reading time | 45 s | Refused with 413 (below the load balancer's 60 s idle timeout, because nothing is sent until the archive is built). Cooperative: checked between reads and after the last one, so a call already stuck on a hung volume holds the build slot until it returns |
| Folder zip download: transfer time | 15 min | The connection is closed; a stalled client cannot hold the one build slot longer |
| Folder zip download: concurrent builds | 1 per workspace | A second press waits up to 2 s, then 503 "busy"; each build holds a temp file of up to the byte limit on the home volume |
| A "working" session with no sign of life | 1 hour | It stops keeping the Workspace awake. Only for the session kinds whose progress the Agent observes; the time counts from the last output, state change or (for some kinds) running tool, not from the start of the turn. A session whose progress cannot be read keeps holding, and the "do not auto-stop" pin and background work are exempt ([Use idle stop and force-stop](../operate/run/idle-stop.md#what-keeps-a-workspace-awake) lists the kinds) |
| A question, plan or permission left by a stopped session | 14 days | The carried card is dropped ([Reply to a session](../user/sessions/reply.md#answer-the-cards-a-stopped-session-left)) |
| Agent memory: one memory | 200 KiB body, 2,000-character description | Refused ([Read and correct agent memory](../user/memory/overview.md)) |
| Agent memory: the index a session receives | described part 24 KiB by default (the `memory_index` tool's `budget` takes 4–64 KiB), each description cut to 150 characters; then names only, within 8 KiB | Past the names budget the rest is only counted ("and N more") |
| Agent memory: Changes / Forgotten | the Console's Changes view shows the newest 100 and the memory history 300, and **Load older changes** pages back to the first change; `af-memory changes` lists 30 by default and `--limit` up to 300; the forgotten list shows 300 at a time with **Load older forgotten memories** | Nothing is out of reach in the Console; `af-memory changes` does not page |
| Jumping to an older turn from a search hit | 8,000 transcript positions back, in at most 4 requests | The turn is not reached; a notice says it is too far back, and scrolling up loads it |

> **Why the title limit is worth naming.** It once differed per layer: a handoff
> proposal accepted 512 bytes, showed it on the card and in the launch dialog and let
> you edit it, and then session creation alone refused it at 80, surfacing only as
> "failed to start worktree: title is too long". A limit enforced at different values
> in different layers produces failures that appear only at one specific moment, which
> is the hardest kind to diagnose. So there is one value, kept in one place.

## Memo auto-run

For [Run memos automatically](../user/chat/memo-auto-run.md). The settings' ranges are checked when you save, and the Console shows them.

| Limit | Value | What happens at it |
|---|---|---|
| Open runs per category ("Sessions at the same time") | 1 to 6, starts at 2 | "Run now" is refused. Nothing starts by itself until a run ends |
| Open runs across all of a member's categories | 4 by default, configurable from 1 to 10 ([Set the auto-run limit](../admin/resources/session-limits.md#set-the-auto-run-limit)) | New runs can start when the open count falls below the limit |
| Memos per run ("Memos per session") | 1 to 20, starts at 1 | A run takes no more than this many |
| Instruction | 16 KiB | Saving is refused. An instruction is also required to turn auto-run on or to "Run now" |
| Spend limit per run | 0 to 10,000 USD, starts at 0 (no limit) | Saving is refused outside the range |
| A memo a session or an `/mcp` connection adds to an auto-run category | 16 KiB. The text cannot start with `[agent-fleet:` | The memo is refused |
| Memos a session or an `/mcp` connection adds | 30 a minute in total, across a member's categories | The memo is refused until the minute has passed |
| A memo when it is run | Text up to 64 KiB, up to 20 images, a file path up to 4,096 bytes | "Run now" is refused and says to edit the memo. A run by itself does not start while that memo is the next one to run |
| Memos typed into a session's first prompt | Up to 8 KiB for the memo part, counting the origin lines and quotation marks added around the memos, with no image | Beyond it, or with an image, the memos go to a file in the session's work folder and the prompt points to it |
| Length of a time window ("Window length (minutes)") | 1 to 1,440 minutes | Saving is refused |
| Number that starts a run ("Notes waiting to run") | 1 to 100, and no new memo for 1 minute | Starts once reached. It keeps going until none is left |
| Runs per day | 1 to 200, starts at 20, counted over the last 24 hours | Nothing starts by itself until older runs pass 24 hours. "Run now" is not stopped, but its runs are counted |
| Overdue after (hours) | 1 to 72, starts at 12 | The run is marked "Overdue" and you are notified. When none of its sessions has shown a sign of work for an hour, they are stopped |
| Runs in a row that pause auto-run | 2 | The category is paused. "Resume" lifts it, and counting starts again |
| Wait after a run that was "Not sent" | 5 minutes, doubling with each one in a row, up to 4 hours | Nothing starts by itself during the wait. "Run now" is not held |
| Checks that end a run | Nothing holding the session on 2 checks in a row, about a minute apart | The run becomes "Done" and its session is stopped |
| Run history | The latest 50 runs, refreshed every 10 seconds | Older runs are not listed |

## Set by the deployment

Defaults are the Control Plane's own; `deploy/compose/.env.example` annotates most of them.

| Limit | Default | Set by |
|---|---|---|
| Workspace memory | 1g (the Compose example and the local scripts set 5g; on ECS it comes from the `WsTaskMemory` parameter, 2048 MiB) | `WS_MEMORY` |
| Workspace working disk (Fargate) | 50 GiB | `AF_ECS_WS_DISK_GB` |
| Per-user home volume (EC2 target) | 50 GiB | `AF_ECS_EC2_HOME_GB` |
| Graceful stop | 30 s | `AF_STOP_GRACE_SEC` |
| Start timeout (AWS targets) | 300 s | `AF_ECS_START_TIMEOUT_SEC` |
| Stopped session kept in the list | 7 days | Each user's **Settings → Sessions** (1 / 3 / 7 / 14 / 30 days, or off); `AF_SESSION_STOPPED_TTL` is the deployment default for users who leave it at Default; after that it moves to the archive, never deleted, and its working copy stays; a session locked against deletion stays in the list |
| Cloud-cost window | 7 days | `AF_CLOUD_COST_WINDOW_DAYS` |
| A parent session and all its live children quiet, before the parent gets one notice naming the idle children | 15 minutes | `AF_STALLED_TREE_MINUTES` in the workspace's environment; `0` turns it off |
| Idle sweep | on | `AF_IDLE_SWEEP_INTERVAL`: **`0` switches the reaper off entirely**, so nothing is ever stopped for being idle |
| Memory import: size of a bundle or tar.gz | 64 MiB; at most 128 MiB | `AF_MEMORY_IMPORT_MAX` (bytes) in the workspace's environment. A larger value is clamped to 128 MiB, with a warning in the Agent log, because the Control Plane spools at most 130 MiB of an upload and answers 413 beyond it; an upload over the cap is refused with "too large" ([Restore memory from a snapshot](../user/memory/snapshots.md#import)) |
| Idle session halted after | 1 hour | `AF_SESSION_IDLE_TIMEOUT`; `0` turns it off |
| Session waiting on a decision (question, approval) halted after | the session value | `AF_INTERACTION_IDLE_TIMEOUT` |
| Idle Workspace stopped after | 2 hours | `AF_WS_IDLE_TIMEOUT`; `0` turns it off |
| Background work keeps a Workspace awake for | 2 hours | `AF_BACKGROUND_HOLD_MAX`; `0` = unbounded |
| A terminal with no typing still counts as someone there for | 30 minutes | `AF_PRESENCE_IDLE_TIMEOUT` |
| A Workspace still starting is stopped after | 30 minutes | `AF_WORKSPACE_START_DEADLINE`; `0` turns it off ([Use idle stop and force-stop](../operate/run/idle-stop.md#stop-starts-that-never-finish)) |
| A Workspace whose Agent stays silent is stopped after | off | `AF_AGENT_SILENT_STOP_AFTER` (minimum `10m`; [Use idle stop and force-stop](../operate/run/idle-stop.md#stop-a-silent-agent-automatically)) |
| Home and state volumes (kubernetes) | 50 GiB and 5 GiB | `AF_K8S_HOME_GIB`, `AF_K8S_STATE_GIB` |
| Raw egress events (one per workspace connection through the egress gateway) kept for | 30 days | `AF_EGRESS_EVENT_RETENTION_DAYS`; `0` keeps them forever. The per-host daily counts stay; on AWS set the 30-ingress parameter `EgressEventRetentionDays` (empty keeps 30) ([Control outbound traffic](../operate/secure/egress.md#keep-the-records)) |

The self-hosted engines' own auto-stop is not in this table: **Stop after** is set per role under
Admin → Inference engines, and a saved value wins over the engine stack's default from the
controller's next pass ([Run inference engines on your own GPUs](../operate/engines/gpu.md#set-the-idle-stop)).

## Set per tenant

There is no fixed number to quote: a deployment administrator sets them per tenant, and the
screen shows the values in force. Read the screen rather than this page.

- A tenant administrator sees, under **Tenant settings → Limits & idle**, the workspaces per
  tenant, the default open auto-runs per member, and the sessions per member ("**Limits — Workspace: X / Session: Y**", `∞` for no limit),
  next to the tenant's **Default machine** where the deployment offers a choice (which they pick
  themselves). The other values below are not on their screen; they ask the
  deployment administrator ([Set session limits](../admin/resources/session-limits.md#check-the-tenant-wide-limits))
- A deployment administrator sees and edits the tenant-wide values in the same place. The size of
  each member's workspace is not there: it is set in that member's detail
  ([Set the workspace size](../admin/resources/workspace-size.md#change-the-size))

What is set per tenant:

- Workspaces per tenant, sessions per member, and the default open auto-runs per member
- A cap on each workspace's memory (**Per-workspace memory cap**). The CPU, memory and disk of a
  member's workspace are set per member, within that cap, where the target supports it;
  see [deploy-targets.md](deploy-targets.md)
- Idle auto-stop: session halt, halt when awaiting a decision, the background-work hold and the
  Workspace stop; `0` is off (unbounded for the hold). An empty field takes the deployment default
  above, except halt when awaiting a decision: empty, it follows the tenant's own session halt when
  that is set, and only otherwise the deployment default ([Stop workspaces left idle](../admin/resources/idle-stop.md#how-idle-auto-stop-works))
- Whether members' stopped workspaces start when they sign in ([Start the workspace at sign-in](../admin/resources/start-at-signin.md)),
  and the quiet time before an automatic image refresh (empty takes the deployment default, 15 minutes unless the deployment changed it; `0` never;
  [Restart onto a new image automatically](../admin/resources/idle-stop.md#restart-onto-a-new-image-automatically))
- Whether the tenant's administrators may take engine models in (off unless granted), and whether
  the tenant may use the self-hosted engines at all, per role (llm / image): allowed unless
  switched off

## The limit board: what it collects and how it reads

The limit board (**Settings → Limit board**, [Show each other where you stand on usage limits](../user/team/usage-limits.md))
shows where members stand on their agents' usage limits. This is its full coverage; anything not
in the table is **unknown**, never "available".

| Agent | Account quota | Session limit state |
|---|---|---|
| Claude | 5-hour and weekly windows | yes |
| Codex | 5-hour and weekly windows | Managed sessions only |
| Muse | its windows, with their length | yes |
| Copilot | credit pools | unknown |
| Antigravity (agy) | not collected: reading it means scraping the agent's screen | Terminal (CLI) sessions only |
| every other agent | unknown | unknown |

Session limit states are: hit a limit (with the automatic resume time when one was scheduled),
spend limit (never with a resume time: waiting does not clear it), blocked, and sign-in needed.
A session that hit a limit says nothing about other models or agents.
For agy, a recognised quota banner (including one that carries an `Error ID` line) shows **Waiting for limit reset**.
The session resumes after the reset when automatic resume is on and the banner gives a reset time.

A booked resume that has not run yet (the Control Plane was down at the time) is kept, and the session keeps showing the limit, for up to 2 hours after the reset time; after that it is booked again. A resume someone paused in the schedule list is left alone. A resume that ran but did not reach the session (the session was stopped or moving, or the input was refused) is not booked again right away for the same stop: the session waits for you. Once you send it something, or it hits a new limit, the next limit is booked as usual. A stop that never moves becomes eligible to be booked again after 12 hours.

| Rule | Value |
|---|---|
| A value is | the provider's last real observation, a lower bound: "at least X% (N min ago)" |
| Marked stale after | 60 minutes |
| Past the reset time | "reset not yet observed", never 0% |
| Bands | under 50% / under 80% / under 95% / 95% or more, per unit, never combined |
| Roster page | 50 members (at most 100) |
| Members named in one audience | 100 |
| Default | hidden, per tenant membership; the tenant switch is on |

Where values come from: while a workspace runs, the idle-stop sweep reads what the agents have
already captured, at its own interval (one minute by default); an open Console tab also sends
what its usage chips read. **Neither is promised**: a workspace the sweep does not reach (it is
stopped, the deployment runs no sweep, or the tenant has none of the idle-stop, hibernate or
backup features on) with no browser open is not updated, and its values turn stale or stay unknown.
A failed refresh never makes an old value look new, and signing in to another provider account
drops the previous account's values.
