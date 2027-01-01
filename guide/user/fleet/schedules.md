---
audience: "anyone who wants an agent to work at set times or intervals"
source_of_truth: "the Schedules view of the Console's left pane, and a schedule's Details / edit"
---

# Schedule tasks

English | [日本語](schedules.ja.md)

Use the Fleet Operator to schedule an agent task at a set time or interval. A run can wake a stopped workspace and report its result according to the schedule settings.

## Overview

| User action | Agent action |
|---|---|
| Specify the task and timing in the Fleet Operator chat. | Registers the schedule and confirms the interpreted time and next run. |
| Review schedules and run history in **Schedules**. | Runs the prompt when due and wakes a stopped workspace when the wake policy permits it. |
| Configure report destinations and completion behavior. | Delivers the result to the selected destinations. Reports failures in the notification center. |

## Create a schedule

Ask in a [Fleet Operator](operator.md) conversation.

> Every weekday at 9, review yesterday's changes and report the highlights

> Check dependency advisories every 6 hours

- A set time (cron), a fixed interval or a single run can all be registered. Time zones and daylight saving time are handled.
- When registering, the operator confirms how it read the schedule and when it runs next. Check that it matches what you meant.
- By default each run uses a new session. Ask it to "reuse the same session and build on the context" and it keeps one session going. You can also say how many runs or how long before it is recreated.

## Schedules and run history

The **Schedules** view of the left pane lists your schedules. Open a row for its run history.

| Field | Contents |
|---|---|
| Result | "Success", "Failed", "Skipped" or "Success (silent)" |
| Trigger | "Scheduled" or "Manual" |
| Session | The session that ran it. Click to open it. An archived one is marked **Archived** and does not open; restore it from the archive first |

Open the schedule's ⋯ menu or right-click its entry for these actions:

| Menu item | Action |
|---|---|
| Details / edit | Shows and changes what the schedule does |
| Open target session | Opens the reuse target, the assistant conversation, or the session from the latest run of a new-session schedule |
| Pause, Resume | While paused, the row shows **Paused** |
| Run now | Runs it once without waiting for the time |
| Delete | Removes the schedule |

When there is no target to open, the action is disabled and its tooltip gives the reason. For a new-session schedule, the Console reads the run history when the menu opens. It disables the action if the latest run started no session, the session is archived, or the Console cannot open it.

### Reuse targets

If the schedule reuses a session, open **Details / edit**. A session name under **Reuse target** is a link. A name under **Reuse session** is also a link if it differs from the target. Click a link to open that session. If you have unsaved edits, the **Return to editing** button with the schedule name brings you back to them. If the session is unavailable, the Console shows a warning and keeps the details open.

A reuse or assistant schedule whose target can no longer run shows a warning badge under its name, and the same state appears next to the target in **Details / edit**:

| Badge | Meaning |
|---|---|
| **Target archived** | The session is archived. A schedule with a fixed reuse target follows its **Missing target** setting: the next run is skipped, or starts a new session in its place. A schedule that adopted its session on the first run always starts a new one. The tooltip says which |
| **Handed over to** *session* | The conversation moved to another agent. The link opens the successor; the schedule still points at the old session until you press **Retarget to** *session* beside it |
| **Will not resume automatically** | The session was retired, so the Agent refuses to start it automatically, and a schedule's run will not resume it. **Open target session** opens it, but the mark only comes off when you resume the session yourself (for example with **Resume and continue**) |
| **Target missing** | The session is neither on the list nor archived; for an assistant schedule, the conversation is not in your conversation list |

**Retarget to** *session* appears for a schedule with a fixed reuse target. After confirmation, the next run uses the successor and the old target's run count resets. The Console checks the session list again after confirmation. Schedules that adopted their session on the first run have no fixed target and omit the button.

The button is disabled in the following cases. The tooltip identifies the reason.

- The workspace is stopped.
- The successor is missing from the session list or has itself been handed off.
- The schedule specifies a model route that the successor does not use.
- **Details / edit** has unsaved changes.

A session of a [project](../sessions/projects.md#pause-a-project) is not replaced while it is archived: the runs are skipped until you restore it or choose another target. The same goes for one that was deleted, so choose another target then. If Agent Fleet has no record of the deleted session's project, the **Missing target** setting applies instead. While the project is paused, they are skipped as **Skipped (project paused)**.

When a run is skipped because a fixed reuse target is archived and **Missing target** is set to skip, the run history says **Skipped (target archived)** and the notification says the session is archived; a deleted target keeps the plain "no longer exists" wording.

While the workspace is stopped, **Handed over to** remains visible because the handoff is already known. The Console omits **Target archived** and **Target missing** because it cannot read the archive. It also omits **Will not resume automatically** because the retirement state is read from a running workspace.

### Scheduled sessions

The sessions a schedule started are listed under its entry, newest first. Those of a schedule that is no longer listed are under **Scheduled sessions** below the list. Child sessions appear one level below the session that started them. Finished runs are collapsed into **Finished N**. Select an entry to open it. By default, scheduled sessions are omitted from **Sessions** and the repository tree.

Right-click a session (or press the Menu key / Shift+F10, or long-press on a touch screen) for the same session menu as in the other views.

The same on **Finished N** offers two bulk archives of that list's finished runs:

| Menu item | Action |
|---|---|
| Archive finished sessions… | Archives the sessions of every finished run |
| Archive all but the latest 5… | Keeps the five newest finished runs. A run and the sessions it started are kept or archived together. Disabled when there are five or fewer |

Both first show how many sessions will be archived and which are left, with the reason. Archived sessions can be restored from the archive, and the run history stays. Left as they are:

- every session of a run in which one still runs or waits for you
- every session of a run in which one cannot be archived: locked, being moved, a terminal, or a Managed session or OpenCode terminal, whose stop cannot be confirmed. Archive those one at a time from their menu
- a session a schedule reuses for its next runs. The sessions it started can still be archived; if the reused one is itself a session another started, its whole run is left

A run with more than 100 sessions is left too. Each run is checked again just before it is sent, and one that gained a session since you confirmed is left. A session resumed after that stays running, while the rest of its run may already be archived.

With a working set chosen, only what the view shows is counted and archived. The menus are not offered while the workspace is stopped.

The **Schedules** icon displays an amber count while a session awaits the user's response.

The conversation of a session it ran carries a **Scheduled** or **Manual fire** badge, so it is not mixed up with what you typed.

## Approve operator-created schedules

A schedule created from a session, which includes the Fleet Operator's, does not run until you approve it. Until then it does not run at its set time, does not wake a stopped workspace, and **Run now** is disabled. Approval lets the user inspect the schedule before unattended execution begins.

1. The row shows the **Awaiting approval** badge and a **Review & approve** button.
2. Press it. The details open: check the prompt and the time.
3. Press **Approve** in the details. The next run is worked out from that moment.

After approval, changes by a session to the prompt, label, time, target, delivery, policies, or query gate require approval again. Pausing, resuming, and updates that leave the settings unchanged preserve approval. Editing in the Console preserves the current approval state. For a schedule already awaiting approval, use the steps above to approve it. The operator reports when its new schedule awaits approval.

## Edit a schedule

Open **Details / edit** from the row's ⋯ menu.

![A schedule's Details / edit: label, type, spec, time zone, wake policy, agent and model; Model route; Report to assistant with Deliver to; Stay silent when there is nothing to report, Stop when done and Also show in the Sessions view; the prompt; the Gate; and the read-only fields below](../../assets/fleet-schedule-en-light.webp)

| Field | Value |
|---|---|
| Label | The name shown in the list |
| Type, Spec | For cron, a 5-field expression (`0 9 * * 1-5`); for an interval, seconds (`3600` is one hour); for a single run, an ISO 8601 date and time |
| Time zone | The time zone the spec is read in |
| Wake policy | `wake` (the default) and `catch_up` wake a stopped workspace and run. `skip` leaves it stopped and records the run as "Skipped" |
| Agent, Model | The agent that runs it, and its model |
| Report to assistant | Sends a completion report. Off by default |
| Deliver to | Where the report goes (next section) |
| Stay silent when there is nothing to report | Sends nothing when all is well (see below) |
| Stop when done | Stops the session when the run is done |
| Also show in the Sessions view | Lists the worktree sessions the runs start in the repository tree and the Sessions list too. Off by default |
| Prompt | The text sent each time |

Session mode, reuse target, rotation, overlap policy and the like cannot be changed here. Ask the operator in its conversation.

If the schedule changes after you open the details, for example in another tab or by the operator, saving is refused and the newer version stays as it is. Your entries remain in the form so that you can copy them. Close the details, open them again, and make the change on the new version. **Retarget to** *session* is also refused when the schedule changes while you are confirming it. Nothing is written, the list is read again, and the details close if you retargeted from there.

When only the schedule's next run moved while you were saving, the message says so ("The schedule's next run changed while this was being saved"): nothing was changed, and you can simply save again. A Console tab loaded before an upgrade cannot save edits at all and asks you to reload it.

## Report destinations

With **Report to assistant** on, combine the targets under **Deliver to**.

| Destination | Delivery |
|---|---|
| Assistant conversation (the default) | The completion report, in the conversation that registered it |
| Notification center | A notification |
| Discord, Slack | The run's answer, posted under a heading with the schedule's name, even when the connection is not in full-text mode |

- It posts to Discord or Slack only through your own connection, linked to your account on that service (the same link replies and buttons use), and only when you have not turned its notifications off.
- When it cannot post, the notification center says which connection it did not reach.
- A run with chosen targets goes only there. It does not also send the usual "answer arrived" copy to every chat connection.

To have the run itself write to a Microsoft Teams channel, permit it in **Details / edit** ([Let a schedule post by itself](../integrations/teams.md#let-a-schedule-post-by-itself)). While a schedule has that permission, a session cannot start or resume it; only you can, in the Console.

## Suppress empty reports

For a watching schedule such as "check the nightly jobs and tell me only if something failed", turn on **Stay silent when there is nothing to report**.

- The agent is told to answer just `[SILENT]` when all is well. A run that answers that sends no report, no notification and no chat post.
- The run history records "**Success (silent)**".
- The whole answer is compared (leading and trailing space removed, case-sensitive). A long answer that contains `[SILENT]` is delivered as usual.
- **Failures are never silent.** A run that errored, was interrupted or exited abnormally goes to the notification center whatever the targets.

Targets and `[SILENT]` apply to schedules that drive a session. A schedule that runs in an assistant conversation is itself a turn of that conversation, so they do not apply.

## Stop when done

With **Stop when done** on, the session stops when the run is done. Asking the operator, it is `stop_after_run`.

- The report comes first and the stop after it. The stopped session can be resumed.
- A session started at an hour nobody is watching does not keep holding memory after its run.
- The time the workspace itself stops does not change: a session that has finished its work already does not hold off the idle auto-stop.

## Also show in the Sessions view

Sessions a schedule starts stay out of the repository tree and the Sessions list; you reach them from the run's row in the Schedules view. When you want to follow up in the working copy of such a session (its pull request, a hand-over), turn on **Also show in the Sessions view** for that schedule.

- It applies to the sessions a run starts that have a working copy of their own. They appear in the repository tree under that working copy and in the Sessions list, the working copy is an ordinary row, the filter finds them, and they count in the Sessions badge instead of the Schedules one.
- The schedule's own session and children without a working copy of their own stay in the Schedules view. All of them are still listed there, so the run keeps its place.
- Off by default. Turning it off puts them back in the Schedules view alone.
- Asking the operator, it is `show_in_sessions`.
- It does not apply to a schedule that runs in an assistant conversation.
- It applies only to schedules that start a new session each run. On a schedule that reuses one session the box is disabled with a reason, because no working-copy child is ever started; a value stored earlier is kept, and you can untick it.

## Trigger on new work item query results

A schedule that would otherwise wake an agent just to find nothing (for example "pick up any issue labelled `agent`") can be **gated** on one of your saved work item queries. In **Details / edit**, turn on **Run only when a saved query has a new result** under **Gate**.

- At each scheduled time the query is checked first. A session starts only when the query matches something and the result differs from the one the gate last fired on.
- **Fires again when** chooses what counts as different: **the set of items changes**, or **the set changes or an item is updated**. Changing the query or this choice forgets what the gate last fired on.
- **Fires per day (max)** and **Gap between fires (min, seconds)** hold back a result that keeps changing. Blank means the defaults (2 per day, 6 hours).
- A stopped workspace is not woken to check, and a check that fails does not start a session. **Run now** ignores the gate.
- The line under the gate shows when it was last checked and what it decided. A failed check shows **Gate check failed** in the run history and is notified once.
- A gate needs a recurring schedule (cron or interval) that starts a new session each time. The query has to be one of your own **Saved queries** in the **Issue tracker** view ([Connect an issue tracker](../integrations/issue-tracker.md)).

## Schedules and memo auto-run

| Goal | Feature |
|---|---|
| The same prompt at set times or intervals | A schedule (this page) |
| The memos you collected, worked through by sessions following one instruction, whenever they are waiting or in a window | [Auto-run](../chat/memo-auto-run.md) |

## Troubleshooting

### It did not run at the set time

- If the row shows **Paused**, it is paused. **Resume** in the ⋯ menu brings it back.
- If the run history says "**Skipped**", the wake policy is `skip` and the workspace was stopped.
- When starting the workspace or the run fails, the notification center says so.

### A run is "Failed" and its reason starts with `resume 409 session_retired`

The schedule keeps using one session, and auto-run stopped that session when its run ended. A schedule does not start a session that auto-run stopped.

- Hover over the word "Failed" in the run history to read the reason. The notification center shows "A schedule did not run" without it.
- Start the session, then run the schedule again with **Run now**.

For resume behavior, see [Run memos automatically](../chat/memo-auto-run.md).

## Related

- [Delegate work to the Fleet Operator](operator.md)
- [Run tasks with memo auto-run](memo-auto-run-practices.md)
- [Connect Discord and Slack](../integrations/chat-bridge.md)
- [Use Microsoft Teams](../integrations/teams.md)
- [Stop when done, or keep a session awake](../sessions/auto-stop.md)
