---
audience: "anyone who wants session notifications, delivered the way they choose"
source_of_truth: "the Console's Settings > \"Notifications\" screen"
---

# Get notified

English | [日本語](notifications.ja.md)

Receive notifications when a session is waiting for your input, when a pull request is ready to merge, and on other lifecycle events. For each notification kind, you can independently configure the unread dot, OS desktop notifications, and read-aloud announcements.

## Read the notification center

The bell on the top bar keeps the last 7 days of notifications. The row under its title shows "**All**", "**Sessions**", "**Projects**" or the "**Assistant**" alone, each with its own unread count.

![The notification center: the buttons "All", "Sessions", "Projects" and "Assistant" with their unread counts, above rows of which a project's start with the project's name](../../assets/notification-center-en-light.webp)

- A project's notification, from its coordinator or a session below it, starts with the project's name.
- "**Sessions**" holds everything that is neither a project's nor the Assistant's, workspace notices included.
- With "**Sessions**", "**Projects**" or "**Assistant**" chosen, "**Mark all as read**" marks the rows on screen and nothing else. With "**All**" it marks every notification.
- For each of the three, the list holds the 50 newest notifications and up to 50 unread ones, in order of time. Unread ones past those appear as you mark the shown ones read.

## Set up notifications

Open **⚙ Settings → "Notifications"**. The "**What each notification does**" table lists one row per notification kind.

![The "Notifications" tab of Settings: the "Allow desktop notifications" button, the "Session voice notifications" switch, the "Sessions" and "Projects" buttons, and a table with "Unread dot", "OS notification" and "Read aloud" switches for each kind of notification](../../assets/settings-notifications-en-light.webp)

1. Select "**Allow desktop notifications**" and approve the browser permission prompt. This button appears only if the browser has not requested permission yet.
2. To receive spoken announcements, turn on "**Session voice notifications**".
3. Toggle the three switches for each kind in the table. All switches are on by default.
4. To set a project's sessions apart, choose "**Projects**" above the table. A switch you have not changed there follows the one under "**Sessions**", except "**Turn finished (below the coordinator)**", which starts off: the coordinator collects those results.

| Column | When on | Scope |
|---|---|---|
| Unread dot | Adds a red dot to the session and increments the unread count. | Synced across all your browsers. |
| OS notification | Displays an OS desktop notification. | Applies to this browser only. |
| Read aloud | Announces the event by voice while "**Session voice notifications**" is on. | Applies to this browser only. |

- Turning off the unread dot marks incoming notifications of that kind as read immediately. They still appear as read entries in the notification center.
- You can configure OS notifications and read-aloud differently across devices, such as between a work computer and a phone.
- Notifications for the session currently shown in the active pane are suppressed regardless of the table settings.

### Kinds of notification

| Kind | Trigger |
|---|---|
| Turn finished | Sent when a session finishes its turn and waits for input. |
| Turn finished (child session) | Sent when a session launched via `create_session` finishes its turn; its parent collects the result. |
| Needs your answer | Sent for a question, plan approval, or permission request. |
| Usage limit reset | Sent when a previously hit Claude or Codex 5-hour or weekly usage limit resets. |
| Session report | Sent when a session posts a report to an assistant conversation. |
| Assistant | Sent when the [Assistant](../chat/assistant.md#see-what-waits-for-you) wrote its daily summary by itself while something waits for you, or wrote during the day about something that has no notification of its own. A summary's notification that falls in your quiet hours waits until they end. |
| Pull requests | Sent when a session's pull request becomes ready to merge, is merged or closed, hits a merge conflict, or receives CI or review feedback that could not be delivered directly to the session. |
| Rate limit | Sent when a session hits a rate limit or resumes after one. |
| Scheduled runs | Sent when a scheduled run finishes, fails, or is skipped. |
| Teams post of a scheduled run | Sent when a scheduled run posted to Microsoft Teams without a confirmation. |
| Problem with a scheduled run's Teams post | Sent when such a post failed or may not have arrived, or the run ended without posting and without saying why. |
| Teams post with an unknown result | Sent when a post you approved, or a reply you allowed for a watch, may or may not have arrived. |
| Handoffs | Sent when a handoff is offered, accepted, or expired, or when a session starts from a handoff you returned. |
| Cloud sign-in | Sent when AWS or Google Cloud requires sign-in, or an SSO session is about to expire. |
| An integration app's client secret expires | Sent to tenant administrators 30 and 7 days before the expiry date entered for the Microsoft Teams app, once it has passed, and when Microsoft refuses the secret as expired. |
| A sign-in method's client secret expires | Sent to tenant administrators at the same times for a sign-in method ([Renew the client secret](../../admin/access/signin-methods.md#renew-the-client-secret)). |
| Terminal notifications | Sent when a program inside a session emits an OSC 9, 99, or 777 notification. |
| Budget stops | Sent when a session stops because its estimated spend reached the budget limit. |
| Auto-run | Sent when a run is overdue, auto-run pauses or waits for input, or a run could not be confirmed ([Run memos automatically](../chat/memo-auto-run.md#notifications)). |
| Other notices | Sent for assistant chat pauses or context-limit warnings, submodule syncs, stop-after-turn events, aborted starts, and any new notice kinds. |

"**Needs your answer**", "**Handoffs**", "**Cloud sign-in**", and "**Budget stops**" require user action, so their unread dots cannot be turned off.

## Get push notifications on your phone

Web Push notifications reach your phone or computer even when the Console is closed. Configure them under "**Push to this device**" in **⚙ Settings → "Notifications"**. This section appears only on deployments where the administrator has enabled Web Push ([Switch on Web Push](../../operate/run/web-push.md)).

1. On an iPhone or iPad, first add the Console to the Home Screen and open it from that icon ([Use it on a phone](../start/phone.md#install-it-and-get-push-notifications)). No installation is needed on other browsers.
2. Turn on "**Push notifications on this device**" and grant notification permission in the browser prompt. If notifications were previously blocked, allow them in the browser's site settings first.
3. Under "**Send a push for**", choose which events trigger push notifications.

| Switch | Trigger |
|---|---|
| A question is waiting | Sent when a session prompts you with a question. |
| A plan is waiting for approval | Sent when a session requests plan approval. |
| A permission request is waiting | Sent when a session requests permission. |
| A turn has finished | Sent when a session finishes its turn and waits for input. |
| An auto-run turn has failed | Sent when an auto-run's own session turn fails. This switch is independent of "**A turn has finished**": disabling one does not stop the other. It follows the "**Auto-run**" origin setting below. |

4. Under "**Send a push for sessions started by**", select which session origins send push notifications. Each row provides two switches: "**The session**" (the session itself) and "**Sessions it starts**" (child sessions such as reviewers or helpers).

| Origin | Covered sessions |
|---|---|
| You | Sessions you started directly and the child sessions they start. |
| Auto-run | Sessions started by an auto-run and the child sessions they start. |
| Schedule | Sessions started by a schedule and the child sessions they start. |
| Projects | "**Coordinator**": the project's coordinator. "**Sessions below it**": everything it started, at any depth. |
| Assistant | "**Its messages**": the messages the [Assistant](../chat/assistant.md#see-what-waits-for-you) writes by itself, within its quiet hours and daily limit. |

![The "Push to this device" section of Settings, shown with this device not yet enabled and no devices listed: the "Push notifications on this device" switch, the "Send a push for" switches by kind, and under "Send a push for sessions started by" a row each for You, Auto-run, Schedule, Projects and Assistant with their switches](../../assets/settings-push-origins-en-light.webp)

- A push notification about a session is sent only when both its kind switch and its origin switch are enabled; the Assistant has its origin switch only. All kind and origin switches are on by default except "**Their finished turns too**", while per-device activation is controlled separately in step 2.
- Below a coordinator, only what needs an answer is pushed: a finished turn is not, because the coordinator collects the result. Turn on "**Their finished turns too**" in the "**Projects**" row to get those as well.
- Each of the two switches in the "**Projects**" row follows your "**You**" row until you flip that switch: "**Coordinator**" follows "**The session**", and "**Sessions below it**" follows "**Sessions it starts**".
- A push about the Assistant carries no text of its message, and none reaches your device once its quiet hours have begun. The daily limit counts a message when it is made, not when your device receives it, so one from late yesterday can arrive today. It needs a Workspace that is as new as this feature; an older one keeps the message in the notification center only.
- After you archive a project's coordinator, its repository sessions and their workers stay in "**Projects**"; other sessions it started count under "**You**".
- For example, turning off "**Sessions it starts**" under "**Auto-run**" keeps notifications from the auto-run session itself while suppressing notifications from reviewer child sessions it starts.
- Push notifications from an auto-run or a schedule prefix the title with a label such as `Auto-run · ` or `Scheduled · `; notifications from child sessions also add `Child · `. A project's carry the project's name, and the Assistant's `Assistant · `. Sessions you start directly carry no prefix.
- Kind and origin switches are stored on the server and apply across all your devices. Enabling or disabling push on this device affects only this device.
- Tapping a push notification opens the corresponding session in the Console; one from the Assistant opens the Assistant.
- Sessions currently open in the Console on another device do not generate push notifications. The Console reports the active screen approximately every 20 seconds, and each report remains valid for 45 seconds.
- By default, a push notification shows the session name and event type. Tenant administrators can allow question excerpts as well (see below).
- "**Devices**" lists all devices registered for push. Select "**Remove**" to stop sending push notifications to a device; signing out of the Console also stops push on that browser.
- A push already on its way can arrive after you sign out or someone else signs in on the same browser. When the browser can tell that the notification is for another account, it hides the session name and question text and opens only the Console when tapped. If the browser cannot identify the account, it can still show the notification details.
- If a device displays a notice that it was registered before the server's push key changed, toggle push off and back on for that device.

### Allow the question text (tenant administrators)

Because push notifications pass through Apple, Google, and Mozilla push services, question text is omitted by default. A tenant administrator can enable "**Include the question text in push notifications**" under **Tenant settings → "Limits & idle" → "Push notifications"**. Excerpts are truncated, and the setting applies to all members in the tenant.

## Be told by voice

Turning on "**Session voice notifications**" plays a brief spoken announcement with the session name whenever an unwatched session posts a reply or confirmation prompt.

- Plays only while the Console browser tab is visible.
- Works even when "**Read aloud**" under **⚙ Settings → "Read aloud"** is off. Voice and playback speed share the read-aloud settings.
- A usage-limit reset is the single exception: it sounds whenever "**Read aloud**" is on, rather than "**Session voice notifications**".
- The speaker button in the notification center toggles the same setting.

See [Use read-aloud](read-aloud.md) for how to choose a voice.

## Stop notifications to Discord and Slack

Under "**Service notifications**", you can pause forwarding to Discord or Slack without removing the connection.

- Disconnected services show "**Connect**".
- Switches cannot be toggled while the workspace is stopped.
- For setup instructions and per-event filtering, see [Connect Discord and Slack](../integrations/chat-bridge.md#choose-which-notifications-arrive).

## Read them in the notification center

Open the bell icon at the top of the screen to view the **notification center**, which retains notifications from the past 7 days. Select "**Mark all as read**" to clear all unread items at once. See [Read a session's state](../sessions/status.md#the-red-dot) for how the red dot clears.

## Troubleshooting

### No OS notification appears

- If the tab says "Desktop notifications are blocked for this site in the browser", allow notifications in your browser's site settings. The Console cannot override browser blocks.
- Confirm that "**OS notification**" is enabled for that notification kind.
- Notifications are suppressed for the session currently open in the active pane.

### Push notifications do not arrive

- If the "**Push to this device**" section is missing, Web Push is disabled on this deployment. Contact the deployment administrator.
- On an iPhone, push notifications work only on iOS 16.4 or later when the Console is opened from its Home Screen icon.
- Confirm that "**Push notifications on this device**" is on, the relevant kind and origin switches are enabled, and the device appears under "**Devices**".
- Sessions open on another device are not pushed. Close the session or navigate away on the other device; active-screen reports expire 45 seconds after the last heartbeat. Suppressed pushes are not sent later; delivery resumes with the next notification.

### Voice notifications stay silent

- Verify that both "**Session voice notifications**" and "**Read aloud**" on the relevant row are enabled.
- Voice notifications do not play while the Console tab is hidden in the background.

## Related

- [Read a session's state](../sessions/status.md): state marks and the red dot
- [Connect Discord and Slack](../integrations/chat-bridge.md)
- [Use read-aloud](read-aloud.md)
- [Use it on a phone](../start/phone.md)
- [Change the display and your account](display.md)
