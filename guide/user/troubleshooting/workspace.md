---
audience: "anyone whose workspace will not start, has stopped, or says its disk is nearly full"
source_of_truth: "the Console's workspace power button and its badges, and the notification center"
---

# Fix a workspace that will not start or has stopped

English | [日本語](workspace.ja.md)

Diagnose and resolve workspace issues using the badge beside the power button or messages in the notification center. In all cases below, your repositories and files are preserved.

## "Restart needed" appears beside the power button

The backend was updated while your workspace was running. Nothing is broken and no immediate action is required.

- Select the badge and choose **"Restart now"** to restart the workspace on the new version and clear the badge.
- Running sessions become stopped and can be resumed afterward.

## "Not responding" appears beside the power button

The workspace is running, but the Agent inside it has not responded for several minutes. In most cases, it ran out of memory and froze. Nothing responds until the workspace is restarted.

![The "Not responding" badge beside the power button, opened: the explanation, then "Stop workspace" and "Later"](../../assets/ws-agent-silent-en-light.webp)

1. Open the badge and select **"Stop workspace"**.
2. Start the workspace again.

- Running sessions become stopped and can be resumed afterward.
- If the Agent recovers on its own, the badge clears automatically.
- Tenant administrators are also notified and can force-stop the workspace from the member details screen.
- On deployments where the operator has enabled automatic stop, a workspace that remains unresponsive for the configured duration stops automatically with the notification **"Your workspace was stopped because it stopped responding"**. Start it again to continue.

To prevent out-of-memory conditions, inspect memory consumption in [See your machine and its usage](../workspace/machine.md) and reduce the number of concurrent builds.

## The start turned into "stopped" by itself

A workspace startup that does not complete within the configured timeout (30 minutes by default) is stopped automatically. The notification center (bell icon) shows **"Workspace start stopped automatically"** along with the last completed startup step. On AWS deployments, this message often includes the reason no instance could accommodate the workspace.

- Select **"Start workspace"** to retry.
- If startup fails the same way repeatedly, contact your tenant administrator. The member list displays the same failure reason until the next startup attempt.

## The workspace has stopped without you noticing

After a period of inactivity, the workspace stops automatically. Start it again to restore your session list, repository clones, and connections. To prevent the workspace from stopping during a long-running task, see [Stop when done, or keep a session awake](../sessions/auto-stop.md#keep-a-session-awake).

## "Your home disk is nearly full"

This warning appears when less than 2 GiB is free or disk usage exceeds 90 %. When the disk fills completely, tool installations and agents fail to run. See [See your machine and its usage](../workspace/machine.md#free-up-the-home-disk) to free up space. If you cannot reclaim enough space yourself, ask your tenant administrator to expand the home disk.

## "This agent's CLI could not be installed"

Starting a session is refused with **"This agent's CLI could not be installed when the workspace started …"**. The CLI installation failed during the latest workspace startup; the remainder of the message states the cause.

| Message suffix | Action |
|---|---|
| … because the home disk is full | Free up disk space, then restart the workspace. |
| … because of a network error | Restart the workspace and try again. |
| … because the download did not match its checksum | Restart the workspace and try again. |
| … See Settings › Toolchains and the workspace log | Inspect the error details as described in [Choose your toolchains](../workspace/toolchains.md#check-the-tool-versions). |

## Problems persist after restarting

If restarting does not resolve the issue, you can recreate the workspace from the latest image. Because recreating removes certain local state, read [Recreate the workspace](../workspace/recreate.md) beforehand.

## Related

- [See your machine and its usage](../workspace/machine.md)
- [Choose your toolchains](../workspace/toolchains.md)
- [Recreate the workspace](../workspace/recreate.md)
- [Frequently asked questions](faq.md)
