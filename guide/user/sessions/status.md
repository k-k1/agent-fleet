---
audience: "Anyone tracking running sessions and pending responses"
source_of_truth: "The session rows in the Sessions view of the Console's left pane, and its notifications"
---

# Read a session's state

English | [日本語](status.ja.md)

The session rows in the left pane's Sessions view and Console notifications show which sessions are actively running and which are waiting for your reply.

## Read the row marks

The colored icon at the start of each row identifies the agent kind, and the trailing mark shows the current state (hover over a mark to view its label). States requiring user action also display text beside the mark.

![Session rows under the repositories in the Sessions view: one with the text "Question", and rows with the stopped, working, ready and running marks](../../assets/sessions-status-en-light.webp)

| Display | Meaning | Action |
|---|---|---|
| Working… (a running cat, or a spinner when **Cat spinner** is off) | The agent is running a turn. | Wait for completion. |
| Ready (check mark) | The agent reached a stopping point and awaits input. | Send the next instruction. |
| Question | Waiting for an answer to a question. | Open the session and answer. |
| Plan ready | Waiting for plan approval or rejection. | Open the session, review the plan, and approve or reject. |
| Awaiting permission | Waiting for permission to edit files or run a command. | Open the session and allow or deny. |
| Running | A shell or SSM session is active. | None. |
| Stopped | Process is stopped and can be resumed later. | Resume when needed. |

For additional states (usage limits, spend limits, background work, handoffs, abnormal exits) and other row badges, see [Icons, badges and menus](../../ref/console-ui.md#session-states).

- Running sessions refresh every 4 seconds.
- Opening a Managed session displays its conversation directly; Terminal (CLI) sessions provide a **"Chat"** / **"Terminal"** toggle at the top so you can read formatted turns in Chat view.
- Opening a stopped session displays **"Viewing history (resume to type)"** in read-only mode.

## Get notifications

When a session's state changes while you are viewing another screen, a browser notification appears containing the session name (suppressed while that session is already open in front of you).

| Notification | Trigger |
|---|---|
| A reply is ready | Work reached a stopping point and the session awaits input. |
| A question is waiting | The agent asked a question. |

- `shell` and `SSM` sessions do not send these notifications.
- Configure per-kind browser notifications, voice readout, and red dots in [Settings › Notifications](../settings/notifications.md).

### The red dot

A session with unread notifications displays a red dot on the corner of its agent icon and bold text in the left pane.

- Showing the session in any pane clears the indicator.
- Pressing **"Mark all as read"** in the notification center also clears it (simply opening the bell menu does not).

### Terminal notifications

When a program inside a session emits a terminal notification escape sequence (OSC 9 / 99 / 777), it appears in the notification center as a **"Terminal notification"** and triggers a browser notification.

```sh
printf '\e]9;Build finished\a'
```

- Useful in shell sessions for signalling when a long build completes.
- Browser notifications are suppressed while the session is in the active pane or if browser notification permissions are denied.
- `claude`, `codex`, and `opencode` report turn completion natively and do not use terminal notifications, except for `claude`'s `PushNotification` tool (disabled by default in claude), whose alerts arrive as terminal notifications.

## Troubleshooting

### "Live updates paused — click to resume" is showing

If no session has an active turn or background task running and the Console receives no mouse, keyboard, or touch input for 10 minutes, live updates pause (idle sessions awaiting input or open shells do not prevent pausing). While paused, state changes and notifications stop arriving, even if a session waits on a question.

Click the banner, interact with the page, or refocus the browser window to reload state and resume live updates.

### No notifications arrive

- Verify that your browser allows notifications from the Console.
- Check that the notification type is enabled in [Settings › Notifications](../settings/notifications.md).
- If **"Live updates paused"** is displayed, click it to resume updates.

## Related

- [Icons, badges and menus](../../ref/console-ui.md): complete list of states and marks
- [Reply to a session](reply.md): answering questions, permissions, and plans
- [Start a session](start.md)
