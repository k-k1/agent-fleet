---
audience: "everyone; most often a member asking why an action stopped or an administrator planning limits"
source_of_truth: "this table for fixed product values; each configuration screen for tenant- or deployment-level limits"
---

# Limits and defaults

English | [日本語](limits.ja.md)

This reference lists product limits, deployment defaults, and tenant-configurable caps, including who can change each value and what happens when a limit is reached.

## Product limits

These limits are fixed in the product and do not vary by deployment.

| Limit | Value | Behavior at limit |
|---|---|---|
| Session title | 80 characters | Control characters are stripped and the title is truncated. Enforced identically at every layer (see note below). |
| Browser pane: Chromium processes | 1 per workspace | — |
| Browser pane: concurrent pages | 2 per workspace | A third page cannot be opened until one of the two is released. |
| Browser pane: viewport | 1600×1200 (DPR 1) | Larger viewports are clamped to this size. |
| Browser pane: frame rate | 12 fps while visible (JPEG quality 70) | Not suitable for video playback. |
| Browser pane: hidden page retention | 60 seconds | The page is released after 60 seconds hidden and rebuilt from the saved port and path when reopened. |
| Browser pane: console messages kept | 200 | Oldest messages are dropped; this is not a persistent log. |
| Folder zip download: files / folders / depth | 20,000 / 4,000 / 32 levels | Refused with HTTP 413 and a message naming the exceeded limit; nothing is truncated. |
| Folder zip download: bytes read | 512 MiB | Counted on bytes actually read rather than directory listing, catching files that grow mid-build; refused with HTTP 413. |
| Folder zip download: entries inspected / total name length | 100,000 / 4 MiB | Refused with HTTP 413. |
| Folder zip download: reading time | 45 seconds | Refused with HTTP 413 (kept below the 60 s load-balancer idle timeout because nothing streams until the archive completes). Checked cooperatively between reads and after the last read, so a call stuck on a hung volume holds the build lock until it returns. |
| Folder zip download: transfer time | 15 minutes | The connection is closed so a stalled client cannot hold the single build lock indefinitely. |
| Folder zip download: concurrent builds | 1 per workspace | A second request waits up to 2 seconds and then returns HTTP 503 (`busy`). Each build stores a temporary file up to the byte limit on the home volume. |
| "Working" session with no sign of progress | 1 hour | Stops keeping the workspace awake. Applies only to session kinds whose progress the Agent observes; elapsed time is counted from the last output, state change, or (for supported kinds) running tool rather than turn start. Kinds whose progress cannot be observed, sessions pinned with "do not auto-stop", and background tasks continue holding the workspace awake ([Use idle stop and force-stop](../operate/run/idle-stop.md#conditions-that-defer-workspace-idle-stop)). |
| Pending question, plan, or permission on a stopped session | 14 days | The pending card is discarded ([Reply to a session](../user/sessions/reply.md#answer-the-cards-a-stopped-session-left)). |
| Agent memory: single memory | 200 KiB body, 2,000-character description | Refused ([Read and correct agent memory](../user/memory/overview.md)). |
| Agent memory: session index | 24 KiB default for described entries (`memory_index` `budget`: 4–64 KiB), descriptions truncated at 150 characters; names-only tail up to 8 KiB | Entries beyond the names budget are summarized only as a count (`"and N more"`). |
| Agent memory: Changes / Forgotten lists | Console: newest 100 Changes (300 history), 300 Forgotten per page; `af-memory changes`: 30 by default (`--limit` up to 300) | **Load older changes** and **Load older forgotten memories** page back to the beginning, so all entries remain reachable in the Console (`af-memory changes` does not paginate). |
| Jumping to an older turn from a search hit | 8,000 transcript positions back, up to 4 requests | Target turn is not reached; a notice states it is too far back, and scrolling up loads it manually. |

> [!NOTE]
> **Uniform session title enforcement:** Every layer enforces the same 80-character limit, so a title cannot pass one layer and fail at session creation.

## Memo auto-run

Applies to [Run memos automatically](../user/chat/memo-auto-run.md). Ranges are validated on save and displayed in the Console.

| Limit | Value | Behavior at limit |
|---|---|---|
| Open runs per category ("Sessions at the same time") | 1 to 6 (default: 2) | **"Run now"** is refused, and automatic runs wait until an open run finishes. |
| Open runs across all of a member's categories | 1 to 10 (default: 4; [Set the auto-run limit](../admin/resources/session-limits.md#set-the-auto-run-limit)) | New runs start only when open runs fall below the limit. |
| Memos per run ("Memos per session") | 1 to 20 (default: 1) | Each run takes at most this many memos. |
| Instruction | 16 KiB | Saving is refused. An instruction is required to enable auto-run or press **"Run now"**. |
| Spend limit per run | 0 to 10,000 USD (default: 0, no limit) | Saving is refused outside this range. |
| Memo added by a session or `/mcp` connection | 16 KiB; text cannot start with `[agent-fleet:` | The memo is refused. |
| Rate of memos added by sessions or `/mcp` connections | 30 per minute across all of a member's categories | Additional memos are refused until the minute elapses. |
| Memo at execution time | 64 KiB text, 20 images, 4,096-byte file path | **"Run now"** is refused and prompts to edit the memo; automatic runs pause while that memo is next in line. |
| Memos embedded in a session's first prompt | Up to 8 KiB (including origin lines and quotation marks), no images | Larger memos or memos with images are written to a file in the session's working folder and referenced from the prompt. |
| Time window length ("Window length (minutes)") | 1 to 1,440 minutes | Saving is refused outside this range. |
| Threshold that triggers a run ("Notes waiting to run") | 1 to 100 memos, plus 1 minute with no new memo | Starts once both conditions are met and continues until the waiting queue is empty. |
| Runs per day | 1 to 200 (default: 20), counted over the last 24 hours | Automatic runs wait until older runs age past 24 hours. **"Run now"** is not blocked, but its runs count toward the total. |
| Overdue threshold (hours) | 1 to 72 (default: 12) | Marks the run **Overdue** and sends a notification. If none of its sessions shows activity for 1 hour, those sessions are stopped. |
| Consecutive failed runs that pause auto-run | 2 | The category switches to **Paused**. Pressing **"Resume"** clears the pause and resets the failure count. |
| Cooldown after a "Not sent" run | 5 minutes, doubling with each consecutive "Not sent" run up to 4 hours | Automatic runs wait during cooldown. **"Run now"** is not blocked. |
| End-of-run completion checks | 2 consecutive checks (~1 minute apart) with nothing holding the session | The run transitions to **Done** and its session stops. |
| Run history | Latest 50 runs, refreshed every 10 seconds | Older runs are not displayed. |

## Deployment defaults and limits

Defaults live in the Control Plane; `deploy/compose/.env.example` documents most variables.

| Limit | Default | Configured by | Notes |
|---|---|---|---|
| Workspace memory | 1g | `WS_MEMORY` | The Compose example and local scripts set 5g; ECS uses `WsTaskMemory` (default 2048 MiB). |
| Workspace working disk (Fargate) | 50 GiB | `AF_ECS_WS_DISK_GB` | — |
| Per-user home volume (EC2 target) | 50 GiB | `AF_ECS_EC2_HOME_GB` | — |
| Graceful stop timeout | 30 s | `AF_STOP_GRACE_SEC` | — |
| Start timeout (AWS targets) | 300 s | `AF_ECS_START_TIMEOUT_SEC` | — |
| Stopped session retention in list | 7 days | User **Settings → Sessions** (1, 3, 7, 14, 30 days, or Off); `AF_SESSION_STOPPED_TTL` | `AF_SESSION_STOPPED_TTL` sets the deployment default for users who leave it at **Default**. After retention, sessions move to archive (never deleted; working directory preserved). Sessions locked against deletion stay in the list. |
| Cloud-cost aggregation window | 7 days | `AF_CLOUD_COST_WINDOW_DAYS` | — |
| Stalled-tree notice delay (parent and all live children idle) | 15 minutes | `AF_STALLED_TREE_MINUTES` (workspace env) | `0` disables the notice. |
| Idle sweep | Enabled | `AF_IDLE_SWEEP_INTERVAL` | `0` disables the reaper completely, so nothing stops for idleness. |
| Memory import bundle or `.tar.gz` size | 64 MiB (max 128 MiB) | `AF_MEMORY_IMPORT_MAX` (bytes, workspace env) | Values above 128 MiB clamp to 128 MiB with an Agent log warning because the Control Plane spools at most 130 MiB and returns HTTP 413 beyond it. Oversized uploads fail with "too large" ([Restore memory from a snapshot](../user/memory/snapshots.md#import)). |
| Idle session halt timeout | 1 hour | `AF_SESSION_IDLE_TIMEOUT` | `0` disables. |
| Session awaiting decision (question/approval) halt timeout | Matches session timeout | `AF_INTERACTION_IDLE_TIMEOUT` | — |
| Idle workspace stop timeout | 2 hours | `AF_WS_IDLE_TIMEOUT` | `0` disables. |
| Background work hold limit | 2 hours | `AF_BACKGROUND_HOLD_MAX` | `0` makes the hold unbounded. |
| Terminal presence timeout without keystrokes | 30 minutes | `AF_PRESENCE_IDLE_TIMEOUT` | — |
| Startup timeout for stuck workspace starts | 30 minutes | `AF_WORKSPACE_START_DEADLINE` | `0` disables ([Use idle stop and force-stop](../operate/run/idle-stop.md#workspace-startup-timeout)). |
| Silent-Agent workspace stop timeout | Disabled | `AF_AGENT_SILENT_STOP_AFTER` | Minimum `10m` ([Use idle stop and force-stop](../operate/run/idle-stop.md#stop-a-silent-agent-automatically)). |
| Home and state volumes (Kubernetes) | 50 GiB and 5 GiB | `AF_K8S_HOME_GIB`, `AF_K8S_STATE_GIB` | — |
| Raw egress event retention (per workspace connection via egress gateway) | 30 days | `AF_EGRESS_EVENT_RETENTION_DAYS` | `0` keeps events indefinitely (daily per-host counts are always kept). On AWS, set `EgressEventRetentionDays` in `30-ingress` (empty keeps 30; [Control outbound traffic](../operate/secure/egress.md#log-retention-and-archiving)). |

Self-hosted engine auto-stop is configured separately per role (`llm` / `image`) via **Stop after** under **Admin → Inference engines**; a saved value overrides the engine stack's default on the next controller pass ([Run inference engines on your own GPUs](../operate/engines/gpu.md#set-the-idle-stop)).

## Tenant-level limits

Tenant-level limits vary per tenant and are configured by the deployment administrator; check the Console for active values.

- **Tenant administrators**: Under **Tenant settings → Limits & idle**, view workspaces per tenant, default open auto-runs per member, and sessions per member (**"Limits — Workspace: X / Session: Y"**, where `∞` means unlimited).
  - Where supported by the deployment, select the tenant's **Default machine** on the same screen.
  - The other values below are not shown on their screen; ask the deployment administrator ([Set session limits](../admin/resources/session-limits.md#check-the-tenant-wide-limits)).
- **Deployment administrators**: View and edit tenant-wide limits on the same screen. Per-member workspace size is configured on each member's detail view ([Set the workspace size](../admin/resources/workspace-size.md#change-the-size)).

Configurable per-tenant settings:

- **Capacity caps**: Workspaces per tenant, sessions per member, and default open auto-runs per member.
- **Per-workspace memory cap**: Upper bound for each workspace's memory. Per-member CPU, memory, and disk are configured within this cap where the deployment target supports it ([Deployment targets](deploy-targets.md)).
- **Idle auto-stop**: Session halt, halt when awaiting a decision, background-work hold, and workspace stop (`0` disables, or makes the hold unbounded).
  - Empty fields inherit the deployment default above—except halt when awaiting a decision, which falls back first to the tenant's session halt if set, then to the deployment default ([Stop workspaces left idle](../admin/resources/idle-stop.md#how-idle-auto-stop-works)).
- **Start at sign-in and image refresh**: Whether stopped workspaces start automatically on sign-in ([Start the workspace at sign-in](../admin/resources/start-at-signin.md)), and the quiet period before automatic image refresh.
  - An empty quiet period inherits the deployment default (15 minutes unless overridden), and `0` disables automatic refresh ([Restart onto a new image automatically](../admin/resources/idle-stop.md#restart-onto-a-new-image-automatically)).
- **Self-hosted engine access**: Whether tenant administrators may ingest engine models (disabled unless granted), and whether the tenant may use self-hosted engines per role (`llm` / `image`; enabled unless switched off).

## Limit board: collection and behavior

The limit board (**⚙ Settings → Limit board**, [Show each other where you stand on usage limits](../user/team/usage-limits.md)) displays members' agent usage status. Anything outside the table below is reported as **unknown**, never "available".

| Agent | Account quota | Session limit state |
|---|---|---|
| Claude | 5-hour and weekly windows | Yes |
| Codex | 5-hour and weekly windows | Managed sessions only |
| Muse | Agent windows with duration | Yes |
| Copilot | Credit pools | Unknown |
| Antigravity (`agy`) | Not collected (requires scraping agent screen) | Terminal (CLI) sessions only |
| Other agents | Unknown | Unknown |

Session limit states are: **hit a limit** (with scheduled auto-resume time when booked), **spend limit** (no resume time, as waiting does not clear it), **blocked**, and **needs sign-in**. A session hitting a limit does not imply other models or agents are affected. For `agy`, a recognized quota banner (including banners with an `Error ID` line) displays **Waiting for limit reset**; if auto-resume is enabled and the banner provides a reset time, the session resumes after reset.

Automatic resume scheduling behavior:

- A booked resume missed while the Control Plane was down stays pending (and the session continues showing the limit) for up to 2 hours past the reset time, after which it is re-booked. Resumes paused by a user in the schedule list are left untouched.
- If an `agy` session is refused again by a quota whose reset time differs by 5 minutes or more (for example, after you switched models), the resume moves to the newer reset. A resume you paused stays in the schedule list as it is, and a new one is booked.
- If a resume fires without reaching the session (session was stopped, moving, or refused input), it is not immediately re-booked for that stop and the session waits for user input. Sending input or hitting a new limit resumes normal booking; an untouched stop becomes eligible for re-booking after 12 hours.

| Item | Specification |
|---|---|
| Value meaning | Last observed provider lower bound ("at least X% (N min ago)") |
| Staleness threshold | 60 minutes |
| Past reset time | "reset not yet observed" (never 0%) |
| Usage bands | Under 50%, under 80%, under 95%, 95% or more (per unit, never combined) |
| Roster page size | 50 members (max 100) |
| Members per audience | 100 |
| Default visibility | Hidden per tenant membership (tenant toggle enabled by default) |

Data collection sources: while a workspace runs, the idle-stop sweep reads agent-captured usage on its interval (1 minute by default), and open Console tabs also submit readings from their usage chips. **Neither source is guaranteed**: a stopped or unswept workspace (when the deployment disables sweeps or the tenant disables idle-stop, hibernate, and backups) with no open browser tab stops updating and becomes stale or unknown. Failed refreshes never make old values look current, and signing in with a different provider account clears the previous account's values.
