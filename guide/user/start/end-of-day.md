---
audience: "users wrapping up work for the day"
source_of_truth: "the Console's workspace action bar (the power button and the Restart needed badge)"
---

# Stop the workspace at the end of the day

English | [日本語](end-of-day.ja.md)

You can stop the workspace when you finish work. Stopping interrupts any running turns, while repositories and uncommitted changes in your home directory and your session histories are preserved.

## Before you stop

- Commit and push important changes. Uncommitted changes exist only inside the workspace ([Connect a Git service](../code/connect-git.md#push)).
- To let an active turn finish, wait until it completes before stopping the workspace.
- On deployments with a working disk, stopping deletes the contents of `/scratch`. Copy any needed files from `/scratch` to your home directory before stopping. If `target` or `build` points into `/scratch`, rebuild after starting ([af-scratch](../../ref/cli/af-scratch.md)).

## Stop the workspace

1. Press the power button on the workspace action bar.
2. Press **"Stop"** in the confirmation dialog.

When stopped, the following data is preserved:

| Preserved data | On next start |
|---|---|
| Cloned repositories and uncommitted changes | Ready to use. |
| Session list and history | Open a stopped session and press **"Resume and continue"** ([Stop and resume a session](../sessions/stop-resume.md)). |
| Logins to agents and Git services | Ready to use. |

- While the workspace is stopped, **Session history** in the left pane still lists all sessions. Start the workspace to act on them.
- Previews and opencode web are disconnected.

> [!TIP]
> If auto-stop is enabled on your tenant, the workspace stops automatically after a period of inactivity.
> To keep a long-running job from stopping automatically, see [Stop when done, or keep a session awake](../sessions/auto-stop.md).

## "A new version is available" and "Restart needed"

When the Console updates, an **A new version is available** notification appears.

- **"Update"** on the notification only reloads the browser; running sessions do not stop.
- When the update also includes workspace changes, a **Restart needed** badge appears on the workspace action bar.

![The Restart needed badge on the workspace action bar, pressed. It explains that the workspace runs on the backend from before the update, with Restart now and Later buttons](../../assets/start-restart-en-light.webp)

Press **"Restart needed"** and choose **"Restart now"** to stop and restart the workspace.

- As with manual stop and start, running sessions stop and can be resumed afterward. Your home directory is preserved, and on deployments with a working disk, `/scratch` is cleared.
- You do not need to restart immediately. Stopping at the end of the day and starting the next day applies the update as well, and the badge disappears once the workspace starts on the new version.

See the [release history](../../../deploy/release/notes/SUMMARY.md) for changes in each release.

## Related

- [Stop and resume a session](../sessions/stop-resume.md)
- [Stop when done, or keep a session awake](../sessions/auto-stop.md)
- [Recreate the workspace](../workspace/recreate.md): when stopping and starting does not resolve an issue
