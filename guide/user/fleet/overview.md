---
audience: "anyone running several sessions at once"
source_of_truth: "The Console's sessions overview pane"
---

# View sessions as cards

English | [日本語](overview.ja.md)

Use the sessions overview to inspect running sessions by repository. Cards for sessions awaiting a question response, plan approval, or tool permission are tinted. To include stopped sessions, turn on **Show stopped** in the header.

## Open the sessions overview

Use any of these:

- Select **Sessions overview** at the bottom of the activity bar on the left.
- Press the leader keys `g s` or `s l`.

The overview supports pane splits, the tab layout, and detaching into a separate browser tab. Reloading preserves the pane.
On a phone, open the left pane with **≡** to reach the activity bar.

![The sessions overview pane: cards with state chips under the payments-api, picture-book, platform-infra and webshop headings, the card with a question tinted](../../assets/fleet-overview-en-light.webp)

## Card details

| Location | Information |
|---|---|
| Top left | Colored agent icon and session name |
| Top right | State, such as **Idle**, **Working…**, **Has a question**, or **Stopped** |
| Second line | Repository and branch, including status relative to the parent (for example, "parent +2 · FF ok" or "unmerged 3"), as in the repository entry in the left pane |
| Third line | Context usage and tokens per reply, using the same graph as the chat view |
| Fourth line | Model, start time, waiting time, and last answer time where available |
| Bottom | Start of the latest message, with the full text on hover |

- The model is the one that last answered. Until an answer records a model, the card shows the configured model in italics with "(selected)".
- The fourth line shows "started …" and "waiting …", or "… since your reply" after a reply. Waiting time comes from notifications and this browser's records. If neither is available, the waiting time is omitted.
- For agents that record answer timestamps (currently Muse and Agy), the card shows "last answer … ago". Agy records when the answer starts, so a long answer can appear older. On narrow cards, waiting time takes priority.
- The message preview is omitted until the session produces a message. It remains visible for stopped sessions with a message.

## Grouping and sort order

- Repository headings follow repository-name order and remain fixed. Base checkouts, Git worktrees, and clones in other folders share a heading when their remote URL matches.
- Sessions outside a checkout appear last under **Other sessions**.
- Within a heading, parent-child groups stay together. Sessions started by handoff or as child sessions appear directly below the parent in launch order. Stopped children remain under the parent.
- Groups with sessions waiting for a user response appear first. Other running groups follow, newest first, then groups with only stopped sessions. Groups move only when they begin or finish waiting.
- Each heading displays the running and total counts as "N running / M total".

## Filters and views

| Goal | Action |
|---|---|
| Include stopped sessions | Turn on **Show stopped** in the header. Stopped cards are dimmed. Each pane remembers the setting. |
| Hide child sessions | Select **Collapse child sessions** on the parent card. The **+N** badge counts all hidden descendants. Select **Expand child sessions** to show them. |
| Filter by piece of work | Switch [working sets](working-sets.md) in the left pane. The overview uses the same filter. |
| View the timeline | Select **Graph** in the header to open the [fleet graph](graph.md) in the same pane. |

## Card actions

- **Click** to open the session in a pane beside the overview. If it is already open, focus moves to that pane.
- **Ctrl (⌘)-click** or **middle-click** opens it in another pane, whatever the screen size.
- **Right-click, the ⋯ button or the Menu key** opens the same menu as the session entry in the left pane, with actions such as stop, rename, handoff, share, and archive.

### Mobile navigation

- There is no pane beside it, so a tapped session opens in the same pane. Your device's back button returns to the overview.
- The Show stopped switch is kept when you come back.
- In tab layout, a tap opens a new tab and the overview stays as a tab.

## See work items by lane

Turn on **By lane** in the header to group your work into lanes instead of grouping sessions by repository. Each pane remembers the setting.

A card is one issue, ticket or pull request, with the pull requests and sessions linked to it. A session with no work item keeps its ordinary card. Cards come from your saved queries in the **Issue tracker** view and from [the links of your sessions](../sessions/from-issues.md#how-sessions-and-tickets-are-linked).

A card is in the first of these lanes that fits it. The screen lists **Done** last.

| Lane | The card is here when |
|---|---|
| **Done** | No pull request is open, and the tracker says the ticket is done or a pull request is merged. When only a merged pull request says so, the ticket stays out of **Done** while a driving session is running, or is stopped waiting for an answer or approval that resuming it can still take. A pull request's own card is done once it is merged. |
| **Needs you** | A session working on it waits for you, or an open pull request has failed CI, requested changes or a conflict. |
| **Ready to merge** | It has an open pull request, and every open one is ready to merge. |
| **In review** | An open pull request is not a draft. |
| **In progress** | A session started from it, works on it or created it, or its pull request is a draft. |
| **To do** | It is in your list, with no such session and no pull request. A session that only watches or reviews it does not count. |

- Only the sessions that started from the item, work on it or created it drive a card. A session that watches or reviews it appears as a chip, although what it observed about a pull request still counts toward the lane.
- You cannot drag a card, and nothing on the board writes to the tracker.
- GitLab merge requests and Gitea / Forgejo pull requests count like GitHub's. A Gitea / Forgejo pull request is ready only once someone approved it, and one you linked by hand has no state until a session has been on its branch.
- **as of …** is the oldest observation that put the card in its lane. A card with no such time shows none.
- While the workspace is stopped, the board shows what was last recorded.
- A **Ready to merge** card leaves the lane when, after the session last found its pull request ready, the issue list shows that the pull request was updated on its host, or shows CI waiting, running or failing, or a conflict, on it. An update is a new commit or a review, and also a comment or a label.
- The card comes back when a session reads the pull request again and finds it ready, which can take about 10 minutes. It can also come back when nothing in the issue list for that pull request still shows CI waiting, running or failing, a conflict, or an update since that reading. A review that asks for changes shows once a session reads the pull request.

| Goal | Action |
|---|---|
| Open the details | Select the card title or a pull request. The panel starts a session, lists the item's sessions, [links](../sessions/from-issues.md#link-a-session-by-hand) or [removes](../sessions/from-issues.md#unlink) one and opens the pull request on its host. |
| Start work on a To do card | Select **Start…**, then start the session in the panel. |
| Merge | Select **Merge…** on a **Ready to merge** card. The panel's [Merge button](../sessions/from-issues.md#merge) can be disabled or absent. |
| Open the item in its tracker | Select the arrow icon on the card or next to the pull request. |
| Open a session | Click its line or chip. It opens as from a session card. On the line of a driving session, right-click or **⋯** opens its menu. |

### Keep a large board short

Inside a lane, the most recently updated card comes first. The time is the tracker's last update of the item or its pull requests. A card that your issue list does not hold is placed by when its newest session started.

| Goal | Action |
|---|---|
| See the rest of **To do** | **To do** shows its first 12 cards. Select **Show N more** below them, and **Hide N again** to go back. |
| Collapse a lane | Select its heading, and again to expand it. The heading keeps the count. |
| Show one repository or Jira project | Choose it in the header. A Jira ticket belongs to its Jira project, and any other item to its repository. A session with no work item belongs to the repository of its working copy. If you reload while the workspace is stopped, such a session is listed under its folder name. **All cards** removes the filter. |

Each pane remembers these. Counts, and the 12 cards of **To do**, are those of the chosen repository or Jira project.

The header switches also apply here. With **Show stopped** off, a stopped session that has no work item and nothing to answer is hidden. A working set hides a card whose driving sessions are all outside it. A card that no session drives stays, even when a session outside the set watches or reviews it.

## Active view in the left pane

Select **Active** in the activity bar to see session cards in the left pane. This view leaves the main pane available for other content.

![The Active view with repository and space headings, cards with state chips, and collapsed auto-run queue headings](../../assets/active-view-en-light.webp)

### Headings and launch controls

Project headings come first, then repositories, followed by spaces, **Other sessions**, auto-run queues, and **Schedules**. Each heading appears while it has sessions to show. Select a heading to collapse or expand it. The browser remembers that state. A collapsed heading displays running and total counts and the number of running sessions awaiting a user response.

A [project](../sessions/projects.md#open-a-project-from-the-left-pane) heading lists that project's sessions, the coordinator first, and they are not listed again under their repository. Its button opens the project's pane. A session whose project is unknown stays under its repository.

Repository headings include the split launch button from **Repositories**, even when collapsed.

| Control | Behavior |
|---|---|
| **Launch** | Opens the repository launch dialog from the base checkout. |
| ▼ | Select an agent to start it without a prompt. If the agent requires a setting available only in the launch dialog, such as a route, the dialog opens with that agent selected. |

If several local clones share the remote, both controls first ask which folder to use. Both are unavailable while the workspace is stopped or if the base checkout is missing.

Space headings have the same split button, and it starts the session in that space. **Launch** opens the Start screen with the space selected. ▼ starts the selected agent or a shell without a prompt. For an agent, the Start screen opens instead when the launch needs a choice there, such as a route, or when an AI session is already [running in the space](../sessions/spaces.md#concurrent-session-protection); in the latter case, starting from that screen asks you to confirm **Start here anyway**. A shell starts without asking. Both are unavailable while the workspace is stopped or if the workspace's list of spaces does not include the space.

### Session cards

The view includes running sessions and sessions that stopped within the last 24 hours. A stopped session remains visible regardless of stop time if it has an unanswered question, plan approval, permission request, or untaken handoff. Child sessions of visible sessions are included even if stopped. They appear below the parent when they share a heading, or under their own repository or space.

- A parent card starts with children in the same group collapsed. **+N** counts hidden sessions. The question-mark count shows how many of those are running and awaiting a response. Use the left arrow to expand or collapse children. The browser remembers expanded parents.
- Click to open the session in the current pane. Ctrl (⌘)-click or middle-click to open it in another pane. When the screen is split, select a pane number to focus the pane showing the session.
- An expanded heading shows a count below its cards for sessions that stopped more than 24 hours ago or have no recorded stop time and are excluded from the view. Find them in **Sessions**.
- Cards retain the same menu. The heading identifies the repository, except under a project heading, where a card names it. Cards omit the token graph and start time.
- A project's coordinator stays listed after it stopped, however long ago.

### Unattended runs

Running memo auto-run and scheduled executions appear at the bottom of **Active** and in **Auto-run** and **Schedules**, respectively. The groups start collapsed.

When the queue list loads or changes, a run can move between **Other runs** and its queue's heading. If the run was under an expanded heading, the heading it moves to expands too, unless you had collapsed that one yourself.

- Memo runs are grouped by `repository / category`, or category alone for a queue with no repository, as in **Auto-run**. Within a repository, groups follow category order. Review and support sessions share their parent run's heading.
- **Other runs** groups runs without a known queue, such as older runs with no recorded category or runs from a deleted queue. This heading has no repository name.
- Scheduled runs appear under **Schedules**. For a schedule with **Also show in the Sessions view** enabled, its runs still appear in the **Schedules** view. Their Git worktree sessions appear once under the regular headings and are omitted from the **Schedules** group in **Active**.

### Counts and filters

- The **Active** icon counts running sessions awaiting a user response. It excludes stopped sessions and sessions in the auto-run queue and **Schedules** groups.
- **Auto-run** has a separate count of runs awaiting a response. Each run counts once regardless of the number of sessions waiting inside it.
- When the **Active** icon is visible, **Sessions** omits the session count. Hiding **Active** returns the count to **Sessions**.
- Shell and SSM sessions appear in **Terminals**. The selected working set filters **Active** as it does other views. The view is empty while the workspace is stopped.

## Related

- [Read a session's state](../sessions/status.md): what the state marks mean
- [See how sessions relate over time](graph.md)
- [Icons, badges and menus](../../ref/console-ui.md): every menu item
