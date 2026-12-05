---
audience: "anyone whose session is missing, will not resume, or whose sharing or scheduled run does not behave"
source_of_truth: "the session rows in the Console's left pane and the messages they show"
---

# Find a missing session or one that will not resume

English | [日本語](sessions.ja.md)

Diagnose and resolve issues when a session disappears from the list, fails to resume, stops partway through a turn, or when sharing or scheduled runs do not behave as expected.

## Sessions or repositories have vanished from the left pane

First, verify that the filter bar at the top of the **Sessions** view is set to **"All"**. When a working set is selected, repositories, conversations, and sessions outside that set are hidden. Nothing is deleted; switching back to **"All"** restores them.

If the item is still missing, check the following:

- **Archived**: Restore it from the archive list.
- **Removed by cleanup**: Recover deleted sessions from the trash.

Both procedures are described in [Clear away finished sessions](../sessions/cleanup.md#archive-and-restore).

## "Couldn't refresh the list — showing the last known one"

This message appears under **"Repositories"** in the **Sessions** view. No data is lost; the latest repository list could not be fetched, so the most recent cached list is shown.

- If the workspace was temporarily unreachable, the Console continues retrying and refreshes the list automatically.
- If the workspace returned an error, automatic retries stop. When no cached list is available, **"Couldn't load the repository list"** appears. Reload the page or verify your access permissions for the workspace.

## "Folder missing — can't resume"

The working directory where the session started no longer exists, typically after deleting a repository along with its worktree. Recreating the missing worktree at its original path allows the session to resume. See [Stop and resume a session](../sessions/stop-resume.md#folder-missing-cant-resume-and-the-row-will-not-open).

## A claude session will not resume because its conversation log was deleted

Selecting **"Resume"** displays **"This session's conversation log was deleted, so it can't be resumed. …"** alongside **"Start a new conversation"**. Both claude's conversation log and Agent Fleet's backup are absent.

Under normal operation, Agent Fleet protects conversation logs in two ways:

- Workspace claude configuration disables age-based deletion of old logs.
- Agent Fleet backs up stopped session logs and restores them upon resume if missing, displaying **"This conversation was recovered from the Agent's backup because its log was deleted. …"**.

This error occurs if the log was deleted before the first backup was taken, or if you lowered `cleanupPeriodDays` in your personal claude `settings.json` (setting `cleanupPeriodDays` to `0` stops claude from saving conversations altogether).

- Select **"Start a new conversation"** to continue in the same session without prior context. Any remaining old log or backup is moved aside rather than deleted.
- If you lowered `cleanupPeriodDays` yourself, remove that setting.

See [Stop and resume a session](../sessions/stop-resume.md#resume-a-session) for resume steps.

> [!NOTE]
> For older sessions without a recorded completed turn, Agent Fleet cannot detect a missing log; they start with an empty conversation without warning.

## "Couldn't restore the conversation log from the backup"

A backup exists, but restoring it failed due to an unreadable folder, insufficient disk space, or a newly created log occupying the path. The backup remains preserved; resolve the underlying issue and resume again. Any obstructing empty log may have been moved aside as `.superseded.<number>`.

## A turn was cut off partway

A provider error, dropped connection, or usage limit can interrupt a turn mid-execution. A notification is sent so interruptions do not go unnoticed.

Transient interruptions are resumed automatically by the settings below, all of which are on by default ([Connect Claude](../agents/claude.md#behavior), [Connect Codex](../agents/codex.md#behavior)).

| Setting | Resumed targets |
|---|---|
| **"Auto-resume a cut-off turn"** in **⚙ Settings → Agents** | Resumes Claude turns interrupted by a dropped connection, temporary rate limit, or timeout (up to twice consecutively). |
| **"Auto-resume after a usage limit resets"** in **⚙ Settings → Agents** | [Claude](../agents/claude.md) supports AF scheduling, Claude's built-in continuation, or manual resume. Codex (Managed) can schedule one resume at reset time. A scheduled resume executed while the session was stopped or moving is not re-scheduled for 12 hours; send a message to continue. |
| **"Auto-resume interrupted turns"** in **⚙ Settings → Assistant** | Resumes turns of a session directed by the assistant (up to twice consecutively). |

Interruptions caused by the request content itself, exhausted credits, or oversized prompts fail identically on retry and are not auto-resumed. Check the notification or error message, fix the cause, and resend.

## "The first prompt for … was not sent"

A session started with an initial prompt (from the launch dialog, an issue, a schedule, or another session) can come up without receiving that prompt. A toast notification reports the failure once along with the cause if known.

| Toast message | Action |
|---|---|
| "…this workspace's Claude login has expired" (or another agent's) | Re-authenticate that agent ([Fix an agent's login](agents.md#the-agent-stopped-saying-its-login-has-expired)), then resend the prompt. |
| "…the session did not become ready in time" | Wait until the session is running, then resend the prompt. |
| "…was not sent. Send the task again." | Open the session and resend the prompt. |

The session itself remains running; only the initial prompt needs to be sent again.

## A session cannot be moved to another agent

A session that is actively working or waiting on a question, plan, or permission prompt cannot be handed off. Wait for the turn to complete or stop it, and answer any pending cards first.

- Stopped Managed Cursor sessions cannot be moved because their conversation state is not retained.
- `shell` and `ssm` sessions have no conversation to hand off.

See [Hand off to another session or agent](../sessions/handoff.md#which-sessions-can-be-moved) for eligibility criteria.

## Cleanup will not remove something

Cleanup leaves candidates rated **"Keep"** untouched. The reason is displayed next to each entry.

| Reason | Action |
|---|---|
| Running | Stop the session first. |
| Uncommitted or unpushed | Commit or push changes so the rating changes to **"Safe"** or **"Review"**. |
| Delete-locked | Remove the delete lock from the session's ⋯ menu. |

See [Clear away finished sessions](../sessions/cleanup.md#when-it-goes-wrong) for force-removal and recovery steps.

## You shared it, but the recipient sees nothing or only old conversations

- **Verify the shared scope.** A session share exposes only that single session. If each session uses its own worktree, share at **project** scope (the base repository and its child worktree sessions) so recipients can view everything.
- **Archived sessions drop from the recipient's list.** The share permission persists, so restoring the session from the archive makes it visible again.
- **Recipients cannot read history while your workspace is stopped.** Their screen displays a notice to that effect.
- Lists refresh periodically. Select **"Refresh"** in the shared session to update immediately.

See [Share a conversation](../team/share.md) for sharing instructions.

## You sent something from a shared session, but the agent does nothing

With **"Can propose"** permission, submitted prompts **do not reach the agent until approved by the owner**. The owner's shared session view shows **"N pending approval(s)"**; ask the owner to review and select **"Approve and send"**. With **"View only"** permission, no input composer is shown.

If delivery could not be confirmed, the prompt is not automatically retried to prevent duplicates. Use **"Check result"** to inspect delivery status ([Share a conversation](../team/share.md)).

## A scheduled run does not fire

Inspect the entry in the **"Schedules"** view.

| Indicator | Cause and action |
|---|---|
| **"Paused"** tag | The schedule is paused. Select **"Resume"** from the entry menu. |
| **"Skipped"** in **"Run history"** | The run was skipped because the previous run was still active, the target conversation was busy or missing, or the tenant reached its concurrency limit. Hover over the entry to view the exact reason. |
| **"Failed"** in **"Run history"** starting with `resume 409 session_retired` | The session reused by the schedule was stopped by auto-run. Start the session manually, then select **"Run now"** ([Run at a set time](../fleet/schedules.md)). |
| Wrong time or prompt | Edit the schedule under **"Details / edit"** in the entry menu. |
| No **"Schedules"** view | Scheduled runs are disabled on this deployment. |

Select **"Run now"** to test execution through the same path as a timed trigger; startup can take about a minute. See [Run at a set time](../fleet/schedules.md) for details.

## No notifications arrive

- Verify that your browser allows notifications from the Console.
- Notifications are suppressed while the target session is open in the active screen.
- `shell` and `ssm` sessions do not emit state notifications.
- A window displaying **"Live updates paused — click to resume"** has paused updates due to inactivity. Click the banner to resume.

Per-kind notification toggles are covered in [Read a session's state](../sessions/status.md#get-notifications).

## claude does not know `/list-agents`, or says it cannot message another session

Claude Code's native cross-session messaging is disabled in Agent Fleet because enabling it also re-enables Claude's usage telemetry.

Use Agent Fleet's built-in messaging instead: enable **"Messages between sessions"** in **⚙ Settings → Sessions** (off by default). This works across different agent kinds and reaches stopped sessions as well.

If it still fails after enabling, check whether the session was already running before the toggle changed. Because the setting applies starting with the next launched session, restart running sessions to apply it. See [Claude Code cross-session messaging](../fleet/messages.md#claude-code-cross-session-messaging) for a full comparison.

## Related

- [Stop and resume a session](../sessions/stop-resume.md)
- [Clear away finished sessions](../sessions/cleanup.md)
- [Read a session's state](../sessions/status.md)
- [Hand off to another session or agent](../sessions/handoff.md)
