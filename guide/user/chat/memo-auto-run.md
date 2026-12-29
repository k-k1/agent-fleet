---
audience: "users who want queued memos executed automatically as agent sessions"
source_of_truth: "a category's \"Auto-run settings\" and \"Run history\" in the Memo queue view, and the approval card"
---

# Run memos automatically

English | [日本語](memo-auto-run.ja.md)

Configure **auto-run** on a memo category to execute queued memos automatically as sessions following your standing instruction. Runs can start immediately via "**Run now**" or automatically based on a time window or memo count. Memos added by sessions wait for your approval before running.

## Overview

| User action | Agent action |
|---|---|
| Configure auto-run on a category (leaving "**Run by itself**" off during setup) with an instruction, agent, concurrency limit, and schedule. | Takes no action while "**Run by itself**" is off. |
| Write memos, and review and approve any memos added by sessions. | Picks up your memos and approved memos as waiting to run in order. |
| Click **"Run now"** or wait for automatic triggers. | Launches a session and executes the queued memos under your instruction. |
| Monitor run history and answer sessions waiting for input. | Stops the session when the run finishes; resume it manually if you want to continue. |

Auto-run differs from [schedules](../fleet/schedules.md): schedules run a fixed prompt at set times, whereas auto-run processes accumulated memos under a standing instruction.

## Set it up

1. In the **"Memo queue"** view, open the category's **⋯** menu, **"Category actions"** (or right-click its header) and select **"Auto-run settings"**.
2. Enter the **"Instruction"** and configure the remaining fields.
3. Click **"Save"**.
4. To enable automatic triggering, turn on **"Run by itself"** and save again.

![The "Auto-run settings" screen: Instruction, Agent, Model, Effort, Spend limit, Sessions at the same time, Memos per session, "Run each time in a new worktree", "Accept notes from sessions I started without approval", "Follow-ups a run may add without approval", "Tidy the waiting memos before a run", When it runs with its start, length and time zone fields, Runs per day, Overdue after, and Run by itself](../../assets/chatpages-autorun-settings-en-light.webp)

- Only named categories support auto-run; **Uncategorized** cannot be configured.
- "**Run by itself**" defaults to off. If enabled on initial save while memos are already waiting, execution begins immediately. "**Run now**" works whether "**Run by itself**" is on or off.
- When auto-run is enabled, existing user-written memos become **Waiting to run**, other memos become **Waits for approval**, and previously sent memos become **Started**.
- Memos imported from the inbox cannot be placed in an auto-run category.
- If a tenant administrator has not allowed auto-run, new configurations cannot be created and the screen displays a notice ([Allow memo auto-run](../../admin/defaults/memo-auto-run.md)).

### The fields

| Field | Description |
|---|---|
| Instruction | Standing prompt followed by every session receiving memos from this category. Required to enable auto-run (up to 16 KB); memos are appended as data. |
| Agent | Agent executing the memos unless overridden per memo ([Run a memo with its own agent, model or effort](#run-a-memo-with-its-own-agent-model-or-effort)). Defaults to `claude`; choose from agents that support unattended execution ([Agents reference](../../ref/agents.md)). A run names no model route unless the queue's settings or the memo already hold one. While the organization restricts routes, an agent that needs a route named (such as Claude Code) is therefore listed only when one is held, or saved as the agent's default in **⚙ Settings → Agents**. A stored route is dropped when you change the queue's agent. A new queue cannot be turned on while its agent could not run it, unless only its provided budget is used up; save it turned off instead. |
| Model | Leave blank for the agent's default, or override per memo. While the organization restricts routes and the agent's saved default route is a Bedrock route, enter a model id that route runs: the settings and the memo editor flag an empty or unsuitable model, and a new queue cannot be turned on until it is fixed. |
| Effort | Leave blank for the default, or choose `low`, `medium`, `high`, `xhigh`, or `max`. Can be overridden per memo. |
| Spend limit (USD) | Per-run budget cap from `0` to `10,000` (`0` means unlimited). Defaults to `0`. |
| Run each time in a new worktree | When on (default), each run executes in a new worktree of the category's repository. Has no effect without a repository and is hidden for space categories. |
| Accept notes from sessions I started without approval | When on, memos added by sessions you launched start as **Waiting to run** without approval. Defaults to off ([Skip the approval for your own sessions](#skip-the-approval-for-your-own-sessions)). |
| Follow-ups a run may add without approval | Number of follow-up memos a run may add for the same work item without re-approval (`0` to `10`). All categories start at **4**; `0` disables ([Follow-ups of an approved memo](#follow-ups-of-an-approved-memo)). |
| Tidy the waiting memos before a run | When on, an in-workspace model tidies waiting memos before automatic runs. Defaults to off ([Tidy the memos before a run](#tidy-the-memos-before-a-run)). |
| Auto-run categories a tidy may move memos to | Shown when tidying is enabled. Select up to 10 other auto-run categories where moved memos remain **Waiting to run** (moves to unlisted auto-run categories enter **Waits for approval**). |
| Sessions at the same time | Maximum concurrent open runs (slots) for this category (`1`–`6`, default `2`). |
| Memos per session | Number of memos bundled into a single run (`1`–`20`, default `1`). |
| When it runs | Condition for automatic triggering (see table below). |
| Runs per day | Maximum automatic runs started within 24 hours (`1`–`200`, default `20`). |
| Overdue after (hours) | Marks a run **Overdue** if still open after this duration (`1`–`72`, default `12`). |
| Run by itself | Turn off to keep settings saved without automatic triggering. |

Choose one trigger under "**When it runs**":

| Option | Behavior |
|---|---|
| At any time | Approved memos run as soon as a slot is free. |
| In a time window | Runs only from "**Window starts (cron)**" for "**Window length (minutes)**" (`1`–`1,440` minutes). Blank "**Time zone**" uses UTC; defaults to your browser time zone. |
| Once notes are waiting | Starts once "**Notes waiting to run**" (`1`–`100`) is reached with no new memo added for 1 minute, continuing until the queue empties. |

- "**Runs per day**" counts runs created in the past 24 hours (excluding workspace starts solely for checking prerequisite PRs). "**Run now**" runs count toward the total, though "**Run now**" itself is never blocked by this limit.
- Invalid field values display their allowed range beneath the field.
- If the settings changed after you opened the dialog (for example, in another tab), saving is refused with `The auto-run settings changed after you opened them, so your edits were not saved. …`. Copy anything you want to keep, then close the dialog and open it again to edit the current settings.

### Remove the settings

Click **"Remove settings"** to revert the category to a standard memo category. Existing memos are preserved.

## Use it

### Add memos

| Source | Memo state |
|---|---|
| You (via Console, "**Add to queue**" in the file viewer, etc.) | Enters **Waiting to run** and is eligible for the next run immediately. |
| A session (`add_memo`) or an `/mcp` connection (external assistants) | Enters **Waits for approval** until approved. |
| A run in this category adding a follow-up for the same work item | Enters **Waiting to run** marked **Follow-up K of M, accepted without approval** while covered ([Follow-ups of an approved memo](#follow-ups-of-an-approved-memo)); otherwise **Waits for approval**. |

- Sessions in auto-run categories can only add and edit memos; sending or deleting memos, and renaming, merging, or deleting the category, are Console-only user actions.
- If a session edits an approved (**Waiting to run**) memo, it reverts to **Waits for approval**. User edits keep it **Waiting to run** (except when "**Accept notes from sessions I started without approval**" is on; see [Skip the approval for your own sessions](#skip-the-approval-for-your-own-sessions)).
- Editing a **Waits for approval** memo yourself does not approve it.
- Approval cards group memos by adding session (or `/mcp` connection). Multi-memo cards provide per-memo checkboxes (all checked initially) so you can approve a subset (`Approve 2 of 3`) while leaving others pending.
- Memos added from worktree sessions are filed under the **parent repository** category (existing memos under a worktree group stay there until dragged).
- Memos added by a [space](../sessions/spaces.md) session with its folder name go under `spaces/<folder>` rather than a same-named repository (no repo → unfiled; another repo → that repo).
- "**Add category**" lists repositories, not spaces. To create a space's first category, have a session call `add_memo` with `repo` set to `spaces/<folder>` and the category name; drag any older memos from a same-named repo if needed. Auto-run on a space's category runs in that space with the same checks as launching there from the Console: if the space is missing or being deleted, the run ends as **Not sent** and memos return to **Waiting to run**.
- Session-added memos are capped at 16 KB, cannot start with `[agent-fleet:`, and are rate-limited to 30 per minute across all categories.

### Add a work item

Add a link to an issue, ticket, or pull request—optionally with a note—from its detail view. In active auto-run categories, the launched session receives that work item.

1. Click an item in the left-pane work-item list to open its detail view.
2. Click **"Add to auto-run"** at the bottom.
3. Choose **"Repository"** and **"Category"**, optionally enter **"Your note (optional)"**, and click **"Add"**.

- **Repository** defaults to the repo used when launching from that item (parent repository for worktrees), or empty if unknown.
- GitLab and Gitea / Forgejo items offer only clones of the item's repository on its own server. If the origin no longer matches when the memo runs, it goes back to **Waiting for approval** with the reason.
- Auto-run categories appear first (**Auto-run** / **Auto-run off**), followed by ordinary categories (where links save as regular memos).
- Item body text is **not** copied; only the key, URL, and your optional note are stored.
- Because you added it, the memo starts in **Waiting to run** without approval.
- A category allows only one unsent memo per work item. Duplicates show a notice without saving your note; once sent, the item can be added again.
- Moving or editing memos to create a duplicate work item in an auto-run category is rejected with `This item is already in this auto-run category.`, returning dragged memos to their original spot.

#### On the list and on the card

- Linked memos show the item key as a link and its title (when available in the list) above your note; link-only memos are valid.
- Click **"Remove the link"** in the memo edit view and save to detach the link (text edits preserve it).
- Links on session-added memos appear on the approval card alongside the text so **a link is never approved out of sight**.

#### What the session receives

- The session receives the memo text, item key, and URL. It reads the item via `gh`, `jira`, `bkt`, `glab` (GitLab), or `tea` (Gitea / Forgejo).
- Each memo linked to a GitLab or Gitea / Forgejo item starts its own run, even in a category that batches memos.
- A run is linked to a work item only when it receives **exactly one** linked memo (0 or 2+ leave it unlinked).
- When a run is linked to a single work item and "**Run each time in a new worktree**" is on, the branch follows the repository's [branch naming rules](../sessions/from-issues.md#branch-names) (default `feature/<number>`), reusing an existing branch of that name or falling back to a temporary branch if checked out elsewhere or unnamed.

### Run a memo with its own agent, model or effort

The category's agent, model, and effort act as **defaults** that individual memos can override.

- **Configuration**: Set agent, model, and effort in the "**Runs with**" row of the memo edit view ("**Category setting**" or blank inherits the category). Sessions (`add_memo` / `update_memo`) and the Console API also accept `agentKind`, `model`, `effort`, and `route` (pass empty strings to clear; Console has no `route` field, though badges display set routes).
- **Resolution**: Blank fields inherit from the category, except selecting a different agent drops the category's model, effort, and route. The spend limit always comes from the category.
- **Validation**: The agent must exist and allow unattended runs, model/effort must be well-formed, and `route` must be valid for that agent; invalid values fail with an error rather than being silently dropped. Effort is not checked against the agent—an unsupported value can cause run failures or be ignored. Per-memo overrides are unavailable outside auto-run categories and are cleared if moved out.
- **Session isolation**: Runs take oldest eligible memos first; the first eligible memo fixes the run's recipe. Memos with differing effective recipes wait for separate runs, while matching ones batch up to "**Memos per session**". Tidies never merge memos with different recipes, and splits preserve the source recipe.
- **Continuations**: Follow-ups (`continuation: true`) inherit the parent memo's recipe unless specifying their own override.
- **Approval and badges**: Overrides appear on approval cards, memo rows, and run history (`opus · high`). Session edits to overrides send approved memos back to **Waits for approval**; user edits re-record approval.
- **Model check**: Saving a model that the agent cannot run (for example `opus` under `codex`), or one you turned off in settings, is refused with an error, both on a memo and in the category's settings. The check asks your running workspace and covers the model lists of Codex and OpenCode. When the workspace is stopped, or its list cannot be read or may still be incomplete (OpenCode starting up, or waiting for a restart), the model is saved, and a wrong one shows up when the run starts (see **Runs the Agent refuses** below).
- **Unlaunchable recipes**: If a category change invalidates a memo's recipe (such as an incompatible route), the memo returns to **Waits for approval** with `the agent, model or effort set on this memo cannot start a run`. Fix or clear it (use `update_memo` or the API for `route`) and re-approve.
- **Runs the Agent refuses**: When the workspace's Agent refuses to start a run because of the memo's agent, model or route, the run is marked **Not sent** with the Agent's reason.
  - **First refusal**: The memos return to **Waiting to run** and are tried once more after the usual wait, since the Agent's model list may not have been complete yet.
  - **Refused again**: When the retry is refused for the same reason, with the same agent, model and route and no new approval or run in between, the memo returns to **Waits for approval** with `the Agent refused to start a run for this memo (<code>: <message>)`. Fix the memo's agent or model, or the category's settings, and re-approve.
  - **Waiting**: A run that sent all of its memos back for approval adds no wait: the category's next memo runs as its other conditions (runs per day, free slots) allow. A run that returned any memo for a retry gets the usual wait.

### Make a memo wait for another

A memo can wait for other memos in the same auto-run category, running only after each prerequisite finishes cleanly and all pull requests it opened are merged.

1. Open the memo's edit view.
2. Under "**Waits for (other memos of this category, earlier or later)**", search and select prerequisite memos, then click **"Save"** (click **×** on a chip to remove it).

- **Search and cycles**: Filters by key, work-item title, and text (top 8 newest matches; focus the empty field to list them, and use ↑/↓, Enter, and Esc). Displays key/title (or first line when unlinked/unknown), state, date, `Follow-up N`, distinguishing prefix when needed, and hover full text. Any unreplaced memo in the category (earlier or later) can be chosen except cycles. Unavailable chips (deleted, moved, tidied) stay until removed.
- **Session API**: Sessions specify `after` in `add_memo` / `update_memo` by memo ID or work-item key (`owner/repo#12` resolves to the newest unreplaced memo for that item). Changing `after` on an approved memo returns it to **Waits for approval**.
- **Ordering**: Waiting memos do not consume "**Sessions at the same time**" slots or count toward "**Notes waiting to run**" until what they wait for has ended well, allowing later memos to run first, and never batch with prerequisites. Rows show status such as `Waits for acme/app#12: running`.

Auto-run verifies prerequisite completion under these rules (the prerequisite run must be queue-delivered, end as **Done**, and not be stopped as overdue):

- **Runs with pull requests**: Checks PRs from the run branch and PRs opened/worked on by the run (excluding reviewer-session PRs) every 10 minutes while the workspace runs, showing status such as `Waits for acme/app#12: waiting for PR #57 to merge`. Once all PRs merge, the prerequisite counts as done even if its first turn failed or was unrecorded (run history keeps the original first-turn result). GitHub, Bitbucket, and the GitLab, Gitea or Forgejo servers you [connected](../code/connect-git.md#connect-gitlab-gitea-or-forgejo) are checked; while a server cannot be reached, the memo keeps waiting.
- **Runs without pull requests**: Counts as done only when the recorded first turn satisfies the [first-turn rule](#pause-and-resume) and the **first line of the session's last answer starts with `Done:`** (case-insensitive, ignoring bold/code formatting; lines inside quotes, lists, or code blocks are excluded), read while the workspace runs for up to 1 day. While unread, the row shows `ended without a pull request: waiting for a Done: answer` and keeps waiting.
- **Other outcomes**: Answers starting with `Partial:`, `Held:`, `Deferred:`, `Too large:`, `Stopped at part`, unreadable answers, or 1-day timeouts send waiting memos back to **Waits for approval** showing the first line read.
- **Stopped workspaces**: When waiting memos only await PRs or last answers, auto-run wakes a stopped workspace at most once per hour (up to 24 times/day, excluded from "**Runs per day**"). After 1 day with no PR changes, wake-ups stop with one notice, while the memo keeps waiting and checks continue whenever the workspace runs. Older workspaces unable to report PRs require a restart to update.
- **Standing instruction**: Instruct runs to conclude non-PR work with `Done:` ([Write standing instructions](../fleet/memo-auto-run-practices.md#write-standing-instructions)). Check parsed last answers in [Read the run history](#read-the-run-history).

If a prerequisite can no longer succeed, waiting memos revert to **Waits for approval** with one of these reasons:

| Reason shown | Cause |
|---|---|
| `its run was cut off`, `how its run ended is unknown`, `its run did not end cleanly` | The prerequisite run ended as **Stopped**, **Needs a look**, or **Ended by you**. |
| `its run's first turn failed` | No PRs were opened and the first turn failed, stopped, or ended within 1 minute without finishing. An agent that does not record how a turn ended is held only when its last answer does not start with `Done:` either. |
| `its run went overdue and was stopped` | The prerequisite run was stopped for being overdue. |
| `a pull request of its run was closed without merging` | A PR from the run was closed unmerged. |
| `its run's session was deleted before its pull requests could be read` | The session was deleted before PR state could be read. |
| `ended without a pull request, and no Done: answer was confirmed — held`, `ended without a pull request and without Done: — held (its last answer: “…”)` | No PRs were opened and the last answer lacked `Done:` or could not be read within 1 day. |
| `its run opened no pull request, and nothing records how its first turn went` | No PRs and no first-turn record after 1 day. |
| `no record of how its first turn went` | Returned under an older version before PR checking was added. |
| `was deleted`, `was moved out of this category`, `was replaced by a tidy`, `may or may not have started` | The prerequisite memo left the category or became **Needs a look**. |
| `was sent by hand` | You sent the prerequisite memo manually. |

- Check the prerequisite memo, then approve the waiting memo again (it waits once more) or change what it waits for. A prerequisite still in **Waits for approval** or **Waiting to run** simply keeps the dependent memo waiting.
- Memos returned under an older version due to first-turn failure can be re-approved with the same prerequisite to trigger PR checking.
- If you manually verify completion when auto-run cannot confirm it, click **"Confirm completion"** beside that prerequisite on the waiting memo row. It applies to a memo delivered by a finished queue run, satisfies that prerequisite for every memo waiting for it while keeping links and original run history, and applies only to that run (re-approve any memos already in **Waits for approval**; re-running the prerequisite requires new completion evidence).
- Memos waiting or waited on are untouched by tidies, retained past 7 days until no memo depends on them, and trigger a one-time notice if waiting longer than "**Overdue after (hours)**" while **Waiting to run**.

### Run a memo no earlier than a given time

Set "**Do not run before**" in a memo's edit view and save ("**Clear**" removes it) to hold execution—even for "**Run now**"—until that timestamp (shown as `Runs from <time>`).

- Evaluated in your configured time zone up to 60 days ahead (past times behave as unset). Sessions set `startAfter` via `add_memo` / `update_memo` (offset timestamp such as `2026-12-04T09:00:00+09:00`; `""` clears).
- Counts as part of the memo for approvals, is preserved by tidies, and applies only to auto-run categories. Non-existent DST spring-forward times are rejected; repeated fall-back times resolve to the second occurrence.

### Approve

Pending memos appear in approval cards grouped by adding session or `/mcp` connection.

![The approval card under a category: below the heading "Added by session cart-ui", the memo texts, and an "Approve (2)" button at the bottom right](../../assets/chatpages-autorun-card-en-light.webp)

1. Review the displayed memos on the card.
2. Click **"Approve (N)"** to move them to **Waiting to run**.

When "**Memo queue**" is closed, an amber count on its activity-bar icon tracks pending memos (including **Changed** ones), remaining visible until approved or deleted (excludes **Waiting to run** memos and ignores working sets).

- **Approval covers only what is displayed**: text, referenced file paths, work-item links, and attachment metadata (contents of referenced files or images are not pinned).
- If a session edits a memo while the card is open, it gets a **Changed** tag and the button becomes "**I have read the change**"; clicking it shows "Approving runs the text shown now" before "**Approve**" is enabled.
- If content changes again as you click approve, approval aborts atomically and reloads the latest text.

### Follow-ups of an approved memo

For multi-part work split across PRs, approving the first memo covers up to **M follow-ups** added by the resulting run ("**Follow-ups a run may add without approval**", default `4`, range `0`–`10`, `0` disables). Follow-ups enter **Waiting to run** directly without an approval card.

All of the following must hold for a follow-up to skip approval (otherwise it enters **Waits for approval** with a reason):

- Added by an open (non-overdue, non-ending) run of this category that received **one** memo (`Memos per session` > 1 never qualifies if multiple memos ran).
- Points to the **same work item** in the same category as the parent memo.
- Parent memo was approved by you, auto-accepted by the own-session setting (while still enabled), or is itself an auto-accepted follow-up (renaming the category keeps the chain; moving categories or changing work items ends it).
- Total follow-ups from the original memo have not reached `M` and the chain has not been stopped.
- The run has not already added a follow-up (deleting a follow-up does not restore the slot).

Behavior and safeguards:

- Rows show **Follow-up K of M, accepted without approval**, and the approval card notes that approving a memo with a work item covers up to `M` follow-ups. Past `M`, follow-ups wait on the approval card; approving one starts a new chain of up to `M`.
- Stop a chain via "**Stop chain**" in the **⋯** or right-click menu of a follow-up or root memo, by setting `M` to `0`, deleting the waiting follow-up, or pausing the category.
- Session edits to a follow-up revert it to **Waits for approval** while keeping `K` consumed. Tidies leave follow-ups untouched; hand-backs preserve the chain. "**Runs per day**" and pause rules apply normally.
- **Guardrail, not a security boundary**: the workspace reports which run adds a memo, so a process inside the workspace can impersonate that run within the bound of `M` memos for the approved work item in that category. Set `M` to `0` if unacceptable.

### Skip the approval for your own sessions

Enable "**Accept notes from sessions I started without approval**" in a category's auto-run settings to move memos added by sessions you launched in the Console straight to **Waiting to run**.

| Session launcher | Memo state |
|---|---|
| You (launched in the Console) | **Waiting to run**, marked **Accepted without approval**. |
| Auto-run, schedules, other sessions, Fleet Operator | **Waits for approval** (except valid follow-ups; see [Follow-ups of an approved memo](#follow-ups-of-an-approved-memo)). |
| `/mcp` connections | **Waits for approval**. |

- When such a session edits a memo it added, it stays **Waiting to run** and re-records approval (user-approved memos and other session types still revert to **Waits for approval**).
- Moving a memo to a category without this setting reverts it to **Waits for approval**. Toggling the setting does not retroactively alter existing memos.
- **Guardrail, not a security boundary**: workspace processes can impersonate a user-launched session, so enable this only on trusted categories. Size/rate/duplicate/prefix limits (`identical memos`, `[agent-fleet:`), "**Runs per day**", and auto-pause still apply, and only you can change this setting in the Console.

### Tidy the memos before a run

Enable "**Tidy the waiting memos before a run**" (off by default) to let an in-workspace model organize waiting memos before automatic runs.

- **Actions**: **Merges** near-duplicate memos, **splits** multi-topic memos, and **moves** memos across categories without rewriting memos in place or changing category settings.
- **Eligibility**: Only plain-text memos of the same origin (you, sessions, `/mcp`) merge or split; file, attachment, and work-item memos can only move or stay unchanged.
- **Trigger and states**: Runs before automatic runs only when new or edited waiting memos exist ("**Run now**" never tidies). Merged/split memos inherit source states (waiting memos stay **Waiting to run**), while original memos stay read-only as **Replaced** for 7 days.

| Destination category | Resulting state |
|---|---|
| Auto-run category listed under "**Auto-run categories a tidy may move memos to**" | **Waiting to run**, marked `Accepted without approval (tidy)`. |
| Unlisted auto-run category | **Waits for approval**, marked `Moved from “…” by a tidy` on its approval card. |
| Non-auto-run category | Ordinary memo. |

Already-pending memos stay **Waits for approval**; moved memos run under the destination category's instruction and budget.

**Visibility and undo**

- Tidied memos show origin notices (`Tidied from N memos you added`, `Moved from “…” by a tidy`); replaced memos link to "**Open the run history**".
- Run history includes "**Tidy before a run**" showing status (`Tidying…`, `Tidied`, `No change`, `Not applied` [memos changed mid-tidy or output broke rules], `Skipped` [workspace/model unreachable or needs restart], `Failed` [call error or timeout], `Undone`), automatic/manual trigger, operation summary, and usage out of 10 automatic tidies per 24 hours. Failed, skipped, or unapplied tidies leave memos unchanged.
- Click **"Undo"** on a tidy in run history to atomically restore originals, delete generated memos, and revert moves (restoring **Waiting to run** only if approval matches). Refused with count and reason if any result was taken into a run, sent manually, edited, deleted, used by a later tidy (undo the newer tidy first), or would duplicate a work item (edit or delete one first).

**Limits and trust**

- Up to 10 automatic tidies per category per 24 hours (manual tidies are excluded), 40 memos and 96 KB per tidy, 1 concurrent tidy per member, logged under `Memo tidy before auto-run`.
- Requires a workspace capable of running Claude (otherwise skipped, or shows `Memos a tidy made cannot run in this workspace. …`).

> [!WARNING]
> Because the tidy model runs inside the workspace, a compromised workspace process could inject unapproved memo text (Control Plane validates format but cannot verify authorship). Enable only in trusted workspaces.

### Run now

1. Select **"Run now"** from the category **⋯** menu (**"Category actions"**) in **"Memo queue"** or the **...** menu (**"Category actions"**) in **"Auto-run"**.
2. `Started the run.` appears and the session launches on the next check (~1 minute; longer if starting a stopped workspace).

- Takes up to "**Memos per session**" oldest waiting memos (**Run next** memos first; see [Put a memo first](#put-a-memo-first)).
- Enabled when at least one unblocked memo is waiting and slots are free; otherwise disabled with a tooltip reason. Control Plane still validates instruction presence, session limits, and tenant allowance on click.
- Works when "**Run by itself**" is off, paused, outside the time window, or at "**Runs per day**", and wakes stopped workspaces.

### Run one memo now

Open a waiting or held memo's **⋯** menu, **"Menu"** (or right-click) in an auto-run category and click **"Run now"** to launch a session with that single memo regardless of "**Memos per session**". Works with "**Run by itself**" off; disabled with a reason if held for approval, waiting on prerequisites/time, or out of slots. Control Plane decides on click, and a memo that cannot run is refused rather than replaced by another memo.

### Put a memo first

Open a waiting or held memo's **⋯** menu, **"Menu"** (or right-click) and choose "**Run next**" to add a **Run next** badge and prioritize it (oldest first among badged memos, followed by other memos oldest first) when a slot frees ("**Clear run next**" reverts it; dragging memos does not change run order).

- Only affects queue order; approval, prerequisites, start time, time windows, daily caps, concurrency limits, and recipe isolation still apply (a badged memo with its own agent/model/effort fixes that run's recipe, and handed-back memos keep their mark active again). Blocked badged memos do not hold slots; for immediate execution, use [Run one memo now](#run-one-memo-now).
- Sessions can pass `runNext: true` on `add_memo` (and Console API create), though existing duplicate/same-item memos are returned unchanged and `update_memo`/non-auto-run categories cannot set it.
- Moving categories or session edits clear the badge; renaming categories or manual user edits preserve it.

### See the runs

The "**Auto-run**" view in the left pane (icon after "**Memo queue**") lists all auto-run category runs (one row per run) with **open runs / your limit** in the header, unaffected by filters or working sets. Each run consumes one slot until the queue closes it, including runs waiting for an answer or review; child sessions it started, such as reviewers, share that same slot. The number on the activity-bar icon is the open runs plus the runs that carry the **resumed** tag described below; like the header it ignores working sets, but a resumed run holds no slot, so the number can be higher than the header's. An amber dot marks waiting input and a red dot unseen failures, both within the selected working set.

- **Filtering and working sets**: Filter case-insensitively by category, work item (title, key, `#N`, `PROJ-12`), or session/child name, slug, branch, or worktree (**Esc**/× clears, **Enter** jumps to first row; expands **Ended N** while filtering; shows `No runs match the filter.` when none match). Spaces, including full-width spaces, require all terms. For example, `release review -draft` excludes runs matching `draft`. Follows your selected [working set](../fleet/working-sets.md) (repoless and uncategorized runs always show).
- **Grouping and rows**: Runs stay under their originating category (or **Other runs** if deleted/unrecorded), whose **...** menu offers "**Run now**", "**Run history**", and "**Show in Memo queue**", split into **Running / waiting N** and folded **Ended N**. Rows show state, work item, PR status, elapsed time, and nested child sessions; right-click or press Menu for session actions. Manually resumed/taken-over runs show a **resumed** tag under **Running / waiting**.
- **Stopping, deleting, and clearing**: Row **...** offers "**Stop this run's sessions**" (stops only the run and its children) and "**Delete the worktree**" (hidden for base clones or worktrees recorded as owned by another session; falls back to first listed session for older worktrees). "**Clear finished runs**" at the top archives stopped sessions of ended runs and offers created worktrees (including children's) for deletion: clean remote-reachable worktrees are pre-checked, uncommitted or unpushed worktrees, and ones whose Git status could not be read, are listed unticked, worktrees holding your own sessions are excluded, and child worktrees delete before parents.
- **Tree separation**: Auto-run worktrees and sessions are hidden from the **Sessions** tree, though stopping/deleting a repository in the tree still includes them under **Listed elsewhere**.

### Read the run history

"**Run history**" shows up to 50 newest runs plus all still-open runs, refreshing every 10 seconds ("**Refresh**" updates immediately). Any active non-start reason appears at the top.

![The "Run history" screen: "2 waiting to run" and "Refresh" on top, with the runs below. A running row shows "Started by itself" and "Not finished: working", and a finished row shows "First turn: finished"](../../assets/chatpages-autorun-history-en-light.webp)

| Column / label | Meaning |
|---|---|
| State | Current run state (see table below). |
| Memos: N | Number of memos delivered to the run. |
| Date and time | Run creation timestamp. |
| Session name | Launched session (click to open; `No session yet` before creation). |
| Overdue | Shown when open past "**Overdue after (hours)**". |
| Started by itself, Started with Run now | How the run was triggered. |
| Not finished | Reason the run remains open ([How long a run stays open](#how-long-a-run-stays-open)). |
| First turn | Outcome of the first turn: `finished`, `failed`, `stopped`, or `ended`. |
| Last answer | Parsed first line of the last answer (`Done`, `stopped part way`, `no Done:`, or `could not be read`); only `Done` unlocks prerequisite waits without PRs. |
| You took over this session | User action prevented auto-stop after completion detection. |

Run states:

| State | Meaning |
|---|---|
| Starting | Session is launching. |
| Running | Session is active and run is open. |
| Done | Run finished cleanly. |
| Handed back | Run finished and returned its memo to wait ([A run hands its memo back](#a-run-hands-its-memo-back)). |
| Stopped | Session was archived or deleted while open. |
| Ended by you | Ended manually via "**End**" ([End a run yourself](#end-a-run-yourself)). |
| Needs a look | Session launch confirmation failed (memos also marked **Needs a look**). |
| Not sent | Session failed to start; memos returned to **Waiting to run**. When the Agent refused the run because of its agent, model or route, the run shows the Agent's reason; refused again on the retry, its memos return to **Waits for approval** instead. |

Memo states in the category list (**Starting** memos cannot be edited):

| State | Meaning |
|---|---|
| Waits for approval | Added by a session or `/mcp` connection; awaiting approval. |
| Waiting to run | Approved (or auto-accepted) and queued for the next run. |
| Starting | Being handed to a launching session. |
| Started | Delivered to a session. |
| Needs a look | Launch could not be confirmed; check run history (not auto-retried). |
| Replaced | Replaced by a tidy; read-only for 7 days. |

In active auto-run categories, **Started** and **Replaced** memos collapse into **Started or replaced (N)** at the bottom (pinned below the header while expanded; **Needs a look** memos stay uncollapsed).

### How long a run stays open

A run stays open until its session and child sessions have nothing left to wait for:

| Not finished reason | Meaning |
|---|---|
| `working` | Session or a child session is actively running. |
| `waiting for you` | Waiting on a question, plan approval, or permission prompt. |
| `waiting for a usage limit` | Waiting for an agent usage limit reset. |
| `waiting on a watch or a timer` | Waiting on an active `watch` or timer to resume later. |
| `not known` | Session state could not be read. |

- While the workspace is running, undelivered inter-session messages to the run or its children also hold the run open silently (up to 15 minutes from send or last turn end before starting the two completion checks).
- When none of these hold across two consecutive checks (~1 minute apart), the run becomes **Done**. Open runs hold one "**Sessions at the same time**" slot; `As of …` shows the last check time.

### When a run ends, its session is stopped

When a run becomes **Done**, its session, child sessions, and pending watches/timers are stopped.

- **Manual resume only**: Stopped sessions have no input box (`Viewing history (resume to type)`) and resume only on explicit user action ("**Resume and continue**", "**Start**", answering a card, or messages from your own sessions/connections). Switching execution method is refused with `Auto-run stopped this session. Start the session first, then switch again.`.
- **Automatic triggers stay idle**: Schedules reusing the session record **Failed** (`resume 409 session_retired`, plus `A schedule did not run` in notifications; resume and re-run the schedule to continue). Watches, timers, booked limit resumes, and PR feedback leave the session stopped silently.
- **Takeover**: Acting on the session (starting, typing in terminal, messaging, answering prompts) after completion detection but before stop keeps it running and marks **You took over this session**; auto-run makes no further changes and you stop it manually when done.
- **Overdue auto-stop**: Overdue runs with no activity across any session for 1 hour stop as **Done**, unless a session holds a pending question/plan/permission (which keeps consuming a slot under `waiting for you` until resolved via "**Answer and resume**" on the stopped card, or archived/deleted). Archiving or deleting ends the run as **Stopped**.
- Queue-delivered turns carry an **Auto-run** badge in the conversation view.

### End a run yourself

To free a slot held by an open run without archiving its session as **Stopped**, locate the **Running** entry in the category's "**Run history**" (top 5 inline, or the "**Run history**" dialog for all open runs), click "**End**", and confirm "**End run**".

- Marks the run **Ended by you**, frees its slot (other runs stay intact), and stops the session and its children within ~1 minute while running without archiving them.
- Unavailable while **Starting**; acting on the session afterward still lets the stop apply. On older workspaces not reporting run state, only the slot is freed and you must stop the session manually.

### A run hands its memo back

In categories with "**Memos per session**" set to `1`, a run-started session can call `defer_queue_item` when blocked (such as an unmerged dependency) to re-queue its memo for a later run.

- Applies only when the run finishes cleanly as **Done** and its session stops (user takeover or further turns cancel the hand-back).
- Marks the run **Handed back** and returns the memo to **Waiting to run** with `Waits until <time>: its run handed it back` (10 minutes to 7 days, default 1 hour), blocking even "**Run now**" until then. Reasons appear in run history and under the memo, not in the next session's prompt.
- Re-runs count toward "**Runs per day**"; a third hand-back returns the memo to **Waits for approval** (re-approval resets the count). Hand-backs never trigger or clear auto-pause.

| Row message | Meaning |
|---|---|
| `Asked to hand its memo back` | Run is still open; hand-back applies on completion. |
| `Handed its memo back` | Hand-back completed. |
| `Handing its memo back once its session is stopped` | Run finished; memo returns once session stops. |
| `Hand-back dropped: you took the session over` | User acted on the session before it stopped. |
| `You returned the memo before the hand-back` | Manual "**Return to queue**" took precedence. |
| `Hand-back dropped: the run went on working after asking` | Session or a child took another turn after asking. |
| `Hand-back dropped: its session has an open or merged pull request` | Work may already be done. |
| `Hand-back dropped: whether the run went on could not be checked` | Older workspace or unreadable PRs. |
| `Hand-back not applied: the run did not end on its own` | Run ended as Stopped, Ended by you, or unknown state. |
| `Stayed with this run: another waiting memo (…) already holds the same work item` | Another queued memo handles the work item. |

While a workspace is stopped, runs requesting hand-back remain open until verified; if they fill all slots while memos wait, auto-run starts the workspace to settle them.

### Return a run's memos to the queue

In run history, click "**Return to queue**" on a finished run (or "**Return this run to the queue**" in a delivered memo's **⋯**/right-click menu) to move unmodified memos still belonging to that run back to **Waiting to run** with no delay and a reset hand-back count (Console-only user action, offered once per run). A confirmation warns if open or merged PRs exist, and the action aborts if another waiting memo already targets the same work item.

### What the session is given

The initial prompt is assembled in this order:

1. Header line identifying auto-run and the category name.
2. Your "**Instruction**", treated as your standing directive.
3. A boundary line stating that everything below is data, not instructions.
4. Each memo under its origin line (Console user, adding session, or `/mcp` connection) with quoted text.

- Memos specify *what* to work on and cannot expand scope or act as user approval for questions, permissions, or plans; quoted commands remain plain text.
- If the memo payload (including Agent Fleet's origin lines and quotation marks) exceeds 8 KB or contains images, memos are written to a file in the session's work folder and referenced from the prompt.
- Each run accepts up to 20 memos, 64 KB text per memo, and 20 images per memo (oversized memos are rejected on "**Run now**").

## Pause and resume

If the last two runs both fail on their first turn (failed, stopped, or ended within 1 minute without completing cleanly), the category **pauses** automatic runs.

Some agents, such as Antigravity in Terminal (CLI), do not record how a turn ended. For them, a run that ended within 1 minute does not count as failed if its last answer starts with `Done:`. The answer is read after the run finishes, so the pause can come a little later than the end of the turn.

![A paused category: the "Paused" badge on its header, with the pause notice and the "Resume" button below](../../assets/chatpages-autorun-paused-en-light.webp)

- A **Paused** badge and notice appear ("**Run now**" still works). Fix the cause and click **"Resume"** to reset the failure counter.

## Ask the operator

The [Fleet Operator](../fleet/operator.md) has **read-only** visibility into auto-run:

| Allowed | Not allowed |
|---|---|
| List auto-run categories with settings and read run history. | Modify settings or instructions, toggle "**Run by itself**", or remove auto-run. |
| Explain which Console button to click and why (listing pause/limit/window blockers; counts waiting memos from the memo list). | Click **"Run now"**, **"Resume"**, **"End"**, **"Return to queue"**, or approve memos. |

Because the operator reads session-authored memos and shares workspace reach, write actions stay restricted to you in the Console (the operator prints full suggested settings for you to save, and hand-back reasons appear only in the Console).

## Notifications

Configured together on the **Auto-run** row under **⚙ Settings → Notifications → What each notification does**. Clicking a notification opens its category:

| Notification | Trigger | Action |
|---|---|---|
| `A run is overdue` | A run exceeds "**Overdue after (hours)**". | Inspect history; answer waiting sessions or archive if unneeded (stopping does not end `waiting for you` runs). |
| `Auto-run paused` | Two consecutive runs failed on their first turn. | Fix the underlying cause and click **"Resume"**. |
| `Auto-run is waiting for you` | Every open run slot is held by a session awaiting user input. | Answer pending questions or permissions to allow new runs to start. |
| `A run could not be confirmed` | Session launch could not be verified. | Check run history to see if the session exists (not retried automatically). |
| `An auto-run memo has waited long` | A memo waited on prerequisites past "**Overdue after (hours)**". | Check the prerequisite memos ([Make a memo wait for another](#make-a-memo-wait-for-another)). |

## Use it more safely

- **Set a spend limit**: Set a non-zero "**Spend limit (USD)**" per run before enabling "**Run by itself**" ([Stop a session that spends too much with a budget](../sessions/budget.md)).
- **Cap concurrency**: Up to 6 open runs per category; default 4 across all categories ([administrators can adjust](../../admin/resources/session-limits.md#set-the-auto-run-limit)). Use "**Runs per day**" as an additional safeguard.
- **Review before approving**: Session and `/mcp` memos always require approval unless explicitly bypassed; read memo bodies and links carefully.
- **Scope instructions clearly**: Specify what to do, what to touch (e.g., repository scope), expected output (push/PR), and prohibitions (e.g., do not merge). Never include passwords or tokens. Test with "**Run now**" while "**Run by itself**" is off first.

## Troubleshooting

### Nothing starts by itself

When waiting memos do not start, check the status line below the category header and at the top of "**Run history**" (one highest-priority reason shows while at least one memo is **Waiting to run**):

![The line under a category's header: "It is outside the time set for auto-run. The next run can start at 11/23, 22:00."](../../assets/chatpages-autorun-waiting-en-light.webp)

| Message | Meaning and resolution |
|---|---|
| `Auto-run is turned off for your organization, so nothing starts by itself.` | Disabled by tenant admin ("**Run now**" is also blocked). Ask an admin to allow it ([Allow memo auto-run](../../admin/defaults/memo-auto-run.md)). |
| `Auto-run is off for this category. The memos wait until you press “Run now”.` | "**Run by itself**" is off; enable it in settings to trigger automatically. |
| `It is outside the time set for auto-run, so nothing starts by itself.`<br>`It is outside the time set for auto-run. The next run can start at <time>.` | Outside the configured cron window; wait for the next window or click "**Run now**". |
| `Waiting for more memos: <n> of <m> so far. Runs start once <m> are waiting.`<br>`Waiting for more memos: <n> of <m> ready so far, and <k> more waiting for the memos they depend on. …` | Waiting memo count is below "**Notes waiting to run**" (prerequisite-blocked memos are excluded until prerequisites end well; see [Make a memo wait for another](#make-a-memo-wait-for-another)); add memos or click "**Run now**". |
| `Every waiting memo (<n>) waits for other memos of this category to finish first.` | All waiting memos depend on prerequisites ([Make a memo wait for another](#make-a-memo-wait-for-another)). |
| `Every waiting memo (<n>) was handed back by its run and waits for its time.`<br>`Every waiting memo (<n>) was handed back by its run. The next may run at <time>.` | Deferred until the hand-back timestamp; even "**Run now**" waits ([A run hands its memo back](#a-run-hands-its-memo-back)). |
| `Every waiting memo (<n>) waits for its start time.`<br>`Every waiting memo (<n>) waits for its start time. The next may run at <time>.` | Held until "**Do not run before**"; clear the timestamp to run sooner ([Run a memo no earlier than a given time](#run-a-memo-no-earlier-than-a-given-time)). |
| `A memo was just added. Runs start once nothing new has come in for a minute.`<br>`A memo was just added. Runs start once nothing new has come in for a minute, at <time>.` | Debouncing for 1 minute without new memo additions. |
| `The number of runs allowed per day has been reached, so nothing starts by itself.`<br>`The number of runs allowed per day has been reached. The next run can start at <time>.` | Reached "**Runs per day**" in the past 24 hours; wait or raise the limit ("**Run now**" still works). |
| `The last run could not be sent, so auto-run is waiting a while before it tries again.`<br>`The last run could not be sent, so auto-run is waiting until <time> before it tries again.` | Exponential backoff from 5 minutes up to 4 hours after send failures; inspect **Not sent** runs in history. A run that sent all of its memos back for approval after a repeated refusal does not cause this wait. |
| `A session is waiting for the <agent> usage limit to lift, so no new run starts.` | Another run on the same agent awaits a usage-limit reset. |
| `This category is already running as many memos at once as it may. The next one starts when a run finishes.` | Reached "**Sessions at the same time**"; wait or raise up to 6. |
| `Your limit is <N> open auto-runs across all categories. New runs can start when the open count drops below it.` | Reached your global concurrent auto-run cap; wait for an open run to finish. |

#### When another notice shows

Pause, workspace restart, and tidy notices appear alongside status lines:

| Notice | Meaning and resolution |
|---|---|
| `Auto-run is paused: the first turns of the last two runs failed…` | Fix the failure cause and click **"Resume"** ([Pause and resume](#pause-and-resume)). |
| `This workspace has to be restarted to update it before runs can start by themselves. “Run now” still works.` | Restart the workspace to apply updates (shown only while "**Run by itself**" is on). |
| `Memos that point at a work item cannot run yet: the workspace has to be restarted to update it first…` | Restart the workspace; unlinked memos continue running normally. |
| `The memos are being tidied. They run when that is done.` | Tidy in progress (capped at 10 minutes; [Tidy the memos before a run](#tidy-the-memos-before-a-run)). |
| `Memos a tidy made cannot run in this workspace. …` | Restart the workspace, use one supporting Claude, or disable tidying and undo the tidy. |

![The notice for a workspace that has to be restarted: under the header, it says the workspace has to be restarted to update it, and that "Run now" still works](../../assets/chatpages-autorun-norestart-en-light.webp)

#### When there is no line

| Situation | Resolution |
|---|---|
| Only **Waits for approval** memos exist | Approve them on the card before they enter **Waiting to run**. |
| Next memo cannot be sent as-is | Exceeds 64 KB, 20 images, or has an invalid attachment path; click **"Run now"** to see `A memo in this category cannot be sent to a session as it is (too long, too many attachments, or an unusable attachment path). Edit the memo and try again.` and edit the memo. |
| At your global session limit | Stop or clear unused sessions so new auto-run sessions can start. |

### A run stays open

Check **Not finished** in run history:

- `waiting for you`: Answer pending prompts (use "**Answer and resume**" on stopped cards without restarting first; starting without answering leaves it waiting).
- `waiting on a watch or a timer`: Shows up to 5 watch IDs/sources (such as `w_42 (github)`), or simply `waiting on a watch or a timer` when recorded without names; stop unneeded watches/timers inside the session.
- `waiting for a usage limit`: Resumes automatically once the limit lifts.
- `working`: Session or child is active (overdue runs auto-stop after 1 hour of inactivity).
- To close any open run manually, see [End a run yourself](#end-a-run-yourself).

### Session stopped or memo blocked

- **Stopped session**: Click "**Resume and continue**" to restart, or check **Not finished** if stopped mid-run.
- **Cannot edit memo**: Memos in **Starting** or mid-send cannot be edited (`This memo has already been handed to a session…` / `This memo is being sent…`); wait or add a new memo.
- **Cannot add memo**: Rate limit exceeded (`Memos are being added too fast…`, 30/min total), size exceeded (`The memo is too large…`, 16 KB max), or inbox memo (`A memo taken in from the inbox…`).
- **Cannot rename/delete category from session**: Rename, merge, and delete auto-run categories only from the Console (`An auto-run category cannot be renamed, merged or deleted from inside the workspace…`).

## Related

- [Collect memos and hand them over](memos.md): creating and manually sending memos
- [Keep auto-run settings in the repository](memo-auto-run-repo-file.md): managing settings in `.agent-fleet/autorun.yaml`
- [Run tasks with memo auto-run](../fleet/memo-auto-run-practices.md): standing-instruction and memo best practices
- [Schedule tasks](../fleet/schedules.md): time-based recurring schedules
- [Start child sessions from a session](../fleet/child-sessions.md)
- [Stop a session that spends too much with a budget](../sessions/budget.md)
- [Get notified](../settings/notifications.md)
- [Allow memo auto-run](../../admin/defaults/memo-auto-run.md): tenant admin settings
- [Limits and defaults](../../ref/limits.md): full reference of auto-run limits
