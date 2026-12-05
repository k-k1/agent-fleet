---
audience: "People who want a finished session to stop, or a long job protected from idle auto-stop"
source_of_truth: "The Console's session ⋯ menu (\"Stop when this turn ends\", \"Keep awake\")"
---

# Stop when done, or keep a session awake

English | [日本語](auto-stop.ja.md)

You can schedule a session to stop as soon as its current turn ends, or protect a running job from idle auto-stop. Stopping uses the **resumable stop**, which keeps the conversation so you can resume later from where it stopped.

## Stop when it is done

Use this when you leave a long task running and want the session stopped once it finishes. Both methods below set the same stop reservation:

- **Ask the session**: Send "stop when this is done". The session arms the stop itself.
- **Set it from the menu**: Choose **"Stop when this turn ends"** in the session's ⋯ menu.

![The session row's ⋯ menu, with "Keep awake (4h)" and "Stop when this turn ends" near the bottom](../../assets/sessions-menu-en-light.webp)

Once armed, the session displays the **"Stops when the running turn ends (resumable)"** badge, and sends one notification when it stops.

- The stop takes effect **after the running turn ends**. The session will not stop while waiting on a question or while work continues.
- **Sending a new instruction clears the stop**, because the reservation applies to the task running when it was set.
- To cancel the reservation, choose **"Don't stop after this turn"** in the ⋯ menu. This also cancels a stop armed by the session itself.
- Only a running session can be armed.

### How Agent notices behave

- An Agent notice (a watch event, a notice when a parent session and all its children are idle, or a notice when background work finishes) does not clear the stop reservation, and no notice is delivered to a session armed to stop.
- A watch keeps its notice while the watch remains active and delivers it after the reservation is cleared or the session has stopped (the watch starts a stopped session).
- Notices about an idle parent session and its idle children, as well as background-work completion notices, may be skipped.

> [!NOTE]
> This feature is for tidying up, not cost control. An idle session that has finished its turn does not keep the workspace awake, so stopping it does not change when the workspace stops. You free its memory right away and make finished sessions clearly appear as stopped in the list. Idle auto-stop performs the same stop later, but it skips sessions you have open, so only this option stops a session while you are viewing it.

## Keep a session awake

An idle workspace stops automatically. Use this option when work must not be interrupted, such as a long build or SSM work left running with the terminal closed.

1. Choose **"Keep awake (4h)"** in the session's ⋯ menu.
2. The session displays **"Exempt from idle-stop (… left)"** with the remaining time.

- While active, neither this session nor its workspace is stopped for idleness.
- The exemption expires automatically after 4 hours. To end it early, choose **"Stop keeping awake"**.
- The 4-hour limit is intentional so a forgotten exemption does not leave a workspace running for a month.

## Related

- [Stop and resume a session](stop-resume.md)
- [Stop a session that spends too much with a budget](budget.md)
- [Clear away finished sessions](cleanup.md)
