---
audience: "anyone who wants an agent to work at set times or intervals"
source_of_truth: "the Schedules view of the Console's left pane, and a schedule's Details / edit"
---

# Run at a set time

English | [日本語](schedules.ja.md)

Ask the Fleet Operator something like "every weekday at 9, review yesterday's changes", and you get a **schedule**: an agent works at the set time.
It wakes the workspace if it is stopped, runs, and reports the result.

## How it works

| What you do | What the agent does |
|---|---|
| Tell the operator when and what | Registers it as a schedule and confirms how it read the time and when it runs next |
| See the list and run history in the Schedules view | At the set time, wakes a stopped workspace too and runs the prompt |
| Choose where reports go and what happens afterwards | Sends the result where you chose. A failure goes to the notification center |

## Register a schedule

Ask in a [Fleet Operator](operator.md) conversation.

> Every weekday at 9, review yesterday's changes and report the highlights

> Check dependency advisories every 6 hours

- A set time (cron), a fixed interval or a single run can all be registered. Time zones and daylight saving time are handled
- When registering, the operator confirms how it read the schedule and when it runs next. Check that it matches what you meant
- By default each run uses a new session. Ask it to "reuse the same session and build on the context" and it keeps one session going. You can also say how many runs or how long before it is recreated

## See the list and run history

The **Schedules** view of the left pane lists your schedules. Open a row for its run history.

| In the run history | What it shows |
|---|---|
| Result | "Success", "Failed", "Skipped" or "Success (silent)" |
| Trigger | "Scheduled" or "Manual" |
| Session | The session that ran it. Click to open it |

The row's ⋯ menu (also opened with a right-click) offers:

| Menu | What it does |
|---|---|
| Details / edit | Shows and changes what the schedule does |
| Open target session | Opens the session a reuse schedule drives, the conversation of an assistant schedule, or the session of a new-session schedule's latest run. It is greyed out, with the reason as its tooltip, when there is nothing to open (for a new-session schedule the Console reads the run history when the menu opens, and the item is greyed out if the latest run started no session, its session is archived, or it cannot be opened) |
| Pause, Resume | While paused, the row shows **Paused** |
| Run now | Runs it once without waiting for the time |
| Delete | Removes the schedule |

If the schedule reuses a session, open **Details / edit**. A session name under **Reuse target** is a link. A name under **Reuse session** is also a link if it differs from the target. Click a link to open that session. If you have unsaved edits, the **Return to editing** button with the schedule name brings you back to them. If the session is unavailable, the Console shows a warning and keeps the details open.

A reuse or assistant schedule whose target can no longer run shows a warning badge under its name, and the same state appears next to the target in **Details / edit**:

| Badge | Meaning |
|---|---|
| **Target archived** | The session is archived. A schedule with a fixed reuse target follows its **Missing target** setting: the next run is skipped, or starts a new session in its place. A schedule that adopted its session on the first run always starts a new one. The tooltip says which |
| **Handed over to** *session* | The conversation moved to another agent. The link opens the successor; the schedule still points at the old session until you press **Retarget to** *session* beside it |
| **Will not resume automatically** | The session was retired, so the Agent refuses to start it automatically, and a schedule's run will not resume it. **Open target session** opens it, but the mark only comes off when you resume the session yourself (for example with **Resume and continue**) |
| **Target missing** | The session is neither on the list nor archived; for an assistant schedule, the conversation is not in your conversation list |

**Retarget to** *session* appears for a schedule with a fixed reuse target. After you confirm, the schedule sends to the successor from its next run, and the count of runs on the old target starts over. It is greyed out, with the reason in the tooltip, while the workspace is stopped, when the successor is not on the session list or has itself been handed over, or when the schedule is bound to a model route the successor does not run on. The session list is checked again after you confirm. In **Details / edit** it is also greyed out while you have unsaved edits. A schedule that adopted its session on the first run has no fixed target to move, so the button is not shown.

When a run is skipped because a fixed reuse target is archived and **Missing target** is set to skip, the run history says **Skipped (target archived)** and the notification says the session is archived; a deleted target keeps the plain "no longer exists" wording.

While the workspace is stopped the archive cannot be read, so **Target archived** and **Target missing** are not shown rather than guessed. **Handed over to** is still shown, because it is already known; **Will not resume automatically** is not, because the retire mark is read from the running workspace.

Below the list, "**Scheduled sessions**" shows the sessions schedules started, newest first, with the sessions they started one level under. Finished ones are folded into "**Finished N**". Press a row to open it. They are not listed in the "Sessions" view or the repository tree. The Schedules icon shows an amber number while one of them waits for your answer. A session does not say which schedule started it, so they are not grouped by schedule; the run history of a row names the session of each run.

The conversation of a session it ran carries a **Scheduled** or **Manual fire** badge, so it is not mixed up with what you typed.

## A schedule the operator registers waits for your approval

A schedule created from a session, which includes the Fleet Operator's, does not run until you approve it. Until then it does not run at its set time, does not wake a stopped workspace, and **Run now** is disabled. A schedule keeps running without anyone watching, so you see it first.

1. The row shows the **Awaiting approval** badge and a **Review & approve** button
2. Press it. The details open: check the prompt and the time
3. Press **Approve** in the details. The next run is worked out from that moment

After approval, a session that changes what the schedule runs (the prompt, label, time, target, delivery, policies or the query gate) puts it back on hold. Pausing, resuming and an update that changes nothing do not. Editing a schedule yourself in the Console does not put it on hold, but it does not approve a schedule that is already on hold either: approve it as above. The operator tells you when what it registered is waiting.

## Change what it does

Open **Details / edit** from the row's ⋯ menu.

![A schedule's Details / edit: label, type, spec, time zone, wake policy, agent and model; Model route; Report to assistant with Deliver to; Stay silent when there is nothing to report, Stop when done and Also show in the Sessions view; the prompt; the Gate; and the read-only fields below](../../assets/fleet-schedule-en-light.webp)

| Field | What it holds |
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

## Choose where reports go

With **Report to assistant** on, combine the targets under **Deliver to**.

| Target | What arrives |
|---|---|
| Assistant conversation (the default) | The completion report, in the conversation that registered it |
| Notification center | A notification |
| Discord, Slack | The run's answer, posted under a heading with the schedule's name, even when the connection is not in full-text mode |

- It posts to Discord or Slack only through your own connection, linked to your account on that service (the same link replies and buttons use), and only when you have not turned its notifications off
- When it cannot post, the notification center says which connection it did not reach
- A run with chosen targets goes only there. It does not also send the usual "answer arrived" copy to every chat connection

## Stay silent when there is nothing to report

For a watching schedule such as "check the nightly jobs and tell me only if something failed", turn on **Stay silent when there is nothing to report**.

- The agent is told to answer just `[SILENT]` when all is well. A run that answers that sends no report, no notification and no chat post
- The run history records "**Success (silent)**"
- The whole answer is compared (leading and trailing space removed, case-sensitive). A long answer that contains `[SILENT]` is delivered as usual
- **Failures are never silent.** A run that errored, was interrupted or exited abnormally goes to the notification center whatever the targets

Targets and `[SILENT]` apply to schedules that drive a session. A schedule that runs in an assistant conversation is itself a turn of that conversation, so they do not apply.

## Stop when done

With **Stop when done** on, the session stops when the run is done. Asking the operator, it is `stop_after_run`.

- The report comes first and the stop after it. The stopped session can be resumed
- A session started at an hour nobody is watching does not keep holding memory after its run
- The time the workspace itself stops does not change: a session that has finished its work already does not hold off the idle auto-stop

## Also show in the Sessions view

Sessions a schedule starts stay out of the repository tree and the Sessions list; you reach them from the run's row in the Schedules view. When you want to follow up in the working copy of such a session (its pull request, a hand-over), turn on **Also show in the Sessions view** for that schedule.

- It applies to the sessions a run starts that have a working copy of their own. They appear in the repository tree under that working copy and in the Sessions list, the working copy is an ordinary row, the filter finds them, and they count in the Sessions badge instead of the Schedules one
- The schedule's own session and children without a working copy of their own stay in the Schedules view. All of them are still listed there, so the run keeps its place
- Off by default. Turning it off puts them back in the Schedules view alone
- Asking the operator, it is `show_in_sessions`
- It does not apply to a schedule that runs in an assistant conversation
- It applies only to schedules that start a new session each run. On a schedule that reuses one session the box is disabled with a reason, because no working-copy child is ever started; a value stored earlier is kept, and you can untick it

## Run only when a work item query has something new

A schedule that would otherwise wake an agent just to find nothing (for example "pick up any issue labelled `agent`") can be **gated** on one of your saved work item queries. In **Details / edit**, turn on **Run only when a saved query has a new result** under **Gate**.

- On each due tick the query is checked first. A session starts only when the query matches something and the result differs from the one the gate last fired on
- **Fires again when** chooses what counts as different: **the set of items changes**, or **the set changes or an item is updated**. Changing the query or this choice forgets what the gate last fired on
- **Fires per day (max)** and **Gap between fires (min, seconds)** hold back a result that keeps changing. Blank means the defaults (2 per day, 6 hours)
- A stopped workspace is not woken to check, and a check that fails does not start a session. **Run now** ignores the gate
- The line under the gate shows when it was last checked and what it decided. A failed check shows **Gate check failed** in the run history and is notified once
- A gate needs a recurring schedule (cron or interval) that starts a new session each time. The query has to be one of your own **Saved queries** in the **Issue tracker** view ([Connect an issue tracker](../integrations/issue-tracker.md))

## A schedule or auto-run?

| You want | Use |
|---|---|
| The same prompt at set times or intervals | A schedule (this page) |
| The memos you collected, worked through by sessions following one instruction, whenever they are waiting or in a window | [Auto-run](../chat/memo-auto-run.md) |

## When it goes wrong

### It did not run at the set time

- If the row shows **Paused**, it is paused. **Resume** in the ⋯ menu brings it back
- If the run history says "**Skipped**", the wake policy is `skip` and the workspace was stopped
- When starting the workspace or the run fails, the notification center says so

### A run is "Failed" and its reason starts with `resume 409 session_retired`

The schedule keeps using one session, and auto-run stopped that session when its run ended. A schedule does not start a session that auto-run stopped.

- Hover over the word "Failed" in the run history to read the reason. The notification center shows "A schedule did not run" without it
- Start the session, then run the schedule again with **Run now**

More on what starts a stopped session: [Run memos automatically](../chat/memo-auto-run.md).

## Related

- [Hand work to the Fleet Operator](operator.md)
- [Run work unattended with memo auto-run](memo-auto-run-practices.md)
- [Connect Discord and Slack](../integrations/chat-bridge.md)
- [Stop when done, or keep a session awake](../sessions/auto-stop.md)
