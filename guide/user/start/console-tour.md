---
audience: "someone opening the Console for the first time"
source_of_truth: "the Console's screen (top bar, workspace action bar, activity bar, left pane, main area)"
---

# Find your way around the screen

English | [日本語](console-tour.ja.md)

The Console screen is divided into five areas: the top bar, the workspace action bar, the activity bar, the left pane, and the main area. Knowing what sits where makes instructions such as "in the left pane" or "on the workspace action bar" easier to follow.

## Screen layout

| Area | Contents |
|---|---|
| Top bar | Inbox, notifications, Appearance, and the account menu. |
| Workspace action bar | Workspace start and stop, Start, pane splitting, and Preview. |
| Activity bar | The vertical column of icons along the left edge. Selects the left-pane view and opens Home and other panes. |
| Left pane | Shows one view at a time: Sessions, Active, Shared sessions, Terminals, Assistants, Issue tracker, Memo queue, Auto-run, Memory, Schedules, or Files. |
| Main area | Displays open sessions, files, and the commit graph. Can be split into multiple panes. |

![The Console. The top bar and the workspace action bar across the top, the activity bar and the left pane (the Sessions view) on the left, and in the main area a session's conversation and the commit graph in two panes](../../assets/start-tour-en-light.webp)

## Field help (ⓘ)

Forms place field descriptions behind an **ⓘ** icon next to the label. Hover over or focus the icon to read the explanation. Text displayed directly below a field reports current state, such as warnings ([Icons, badges and menus](../../ref/console-ui.md#field-help)).

## Top bar

| Item | Function |
|---|---|
| ≡ (leftmost button) | Shows or hides the left pane while keeping the activity bar visible. Double-click to switch how the left pane opens (push or overlay). |
| Inbox | Views requests and messages from other members. |
| Notifications (bell) | Views notifications such as finished turns and questions. |
| Appearance | Changes language, main area layout, theme, and colors. |
| Account menu (address at top right) | Switches **"Tenant"** and opens **"User guide"**, **"Getting-started guide"**, **"Settings"**, and **"Sign out"**. |

References to "⚙ Settings" in this guide refer to the screen opened from **"Settings"** in the account menu. Selecting **"User guide"** opens this guide on the documentation site in a new browser tab.

## What signing out removes from the browser

**"Sign out"** in the account menu removes what the Console had kept in this browser about you, in every open Console tab: text you typed and did not send, attachments not sent yet, your settings copy and screen layout. What stays:

- how this screen looks (theme, colors, contrast, pane layout, left pane);
- which left-pane sections you folded. These records carry your account's address, the tenant and repository names, although another account is not shown them;
- a few records with no name in them.

The other Console tabs are covered by a sign-out notice, and store nothing until they are reloaded.

The browser is cleared before the server is asked to sign you out, so it is cleared even when that request fails. A tab closed at the very moment you signed out is cleaned up the next time the Console opens.

A sign-out from the sign-up confirmation page (choosing another account there) and a sign-in that expires remove nothing by themselves, so that your drafts are there when you sign in again. When somebody else then signs in, what was kept is removed before their Console is shown. On a shared computer, sign out.

## Workspace action bar

| Item | Function |
|---|---|
| Power button and state | Starts and stops the workspace. Status appears as "Running", "Starting…", "Stopped", and similar states. |
| ＋ Start | Starts a session, chat, or shell ([Start a session](../sessions/start.md)). |
| Split right, Split down, Close all | Three icons next to Start that add or close panes in the main area ([Split the screen into panes](panes.md)). |
| Preview | Opens a web app running in the workspace in the browser. |

## Activity bar

The upper group of icons selects which view appears in the left pane. Hover over an icon to see its name.

| Icon | Left pane contents |
|---|---|
| Sessions | Starts with your [projects](../sessions/projects.md#open-a-project-from-the-left-pane), then lists cloned repositories with their sessions, followed by **Other sessions** (agents running in home). Shells and SSM sessions appear under **Terminals**, and memo auto-run executions appear under **Auto-run**. |
| Active | Lists running sessions and sessions needing attention as cards grouped by project, repository or space. Child sessions collapse under their parent, all headings collapse, and the **Auto-run** and **Schedules** groups at the bottom list active unattended runs ([Active view in the left pane](../fleet/overview.md#active-view-in-the-left-pane)). |
| Shared sessions | Lists conversations shared by other members and handoffs waiting for a decision (count shown on the icon). |
| Terminals | Lists all shells under their opening location (home, repository, or space) and all SSM sessions under their target host. Use the header to start a shell or SSM session and tidy stopped entries ([Find your shells and SSM sessions](../sessions/terminals.md)). |
| Assistants | Opens the [Assistant's summary of what waits for you](../chat/assistant.md#see-what-waits-for-you) from the first row, and lists chats that do not use a repository, along with **+**. |
| Issue tracker | Lists issues from connected Jira or GitHub accounts ([Connect an issue tracker](../integrations/issue-tracker.md)). |
| Memo queue | Lists recorded instructions. |
| Auto-run | Lists one entry per run for each memo auto-run category, showing state, work item, pull request, and elapsed time. Click an entry to open its session ([See the runs](../chat/memo-auto-run.md#see-the-runs)). |
| Memory | Displays agent memory, including tidy-up suggestions, memory entries, search, and filters ([Read and correct agent memory](../memory/overview.md)). |
| Schedules | Displays scheduled session runs and sessions launched by them. Shown only when enabled on the deployment or while scheduled sessions still exist. |
| Files | Displays the workspace file tree. |

- Click the active view's icon to collapse the left pane. Click any icon to restore it.
- Badges on activity bar icons indicate activity in views that are not currently open.

| Badge or icon | Meaning |
|---|---|
| Amber number on Sessions | Number of sessions waiting for a reply. Remains until answered. |
| Red dot on Sessions or Assistants | Indicates unread items. |
| Amber number on Shared sessions | Number of handoffs waiting for a decision. |
| Red number on Issue tracker | Number of issues or pull requests updated since the view was last opened. |
| Red dot on Schedules | Indicates that the latest run of a schedule failed. |
| Amber number on Schedules | Number of schedule-launched sessions waiting for a reply. |
| Amber number on Auto-run | Number of runs whose session is waiting for a reply. Remains until answered. |
| Red dot on Auto-run | Indicates a run ended in failure. Clears when the view is opened. |
| Amber number on Memo queue | Number of memos waiting for approval in an auto-run category. Remains until approved or deleted ([Run memos automatically](../chat/memo-auto-run.md#approve)). |
| Amber number on Memory | Number of memory suggestions waiting for a decision. Remains until approved or rejected. |
| Small sparkle at lower right of icon | Part of the icon for session-listing views (Sessions, Shared sessions, Auto-run, and Schedules); not a notification. |

The remaining icons open a pane in the main area without changing the left pane: **Home** at the top, and **Sessions overview**, **Images**, and **Open generated images** at the bottom. **Images** appears only when the deployment has an image engine.

### Choose which icons the bar shows

Right-click the activity bar (long-press on a phone, or press the context-menu key on an icon) to open a list of views with checkmarks next to visible icons. Select a view to toggle its icon on or off. The selection is saved with your display settings and applies across browsers.

- The currently open view and the last remaining icon cannot be hidden. Views unavailable on the current deployment (such as Schedules when no scheduler exists) appear greyed out with the reason.
- **"Reset to the default icons"** restores all default icons.
- Vertical swipes on a phone or tablet and Up/Down keys on a keyboard move only through visible icons.
- Hidden views remain reachable: any action that reveals an entry in a hidden view opens the view and temporarily shows its icon while open.
- When a hidden view has items waiting for action (sessions paused for input, or handoffs, memos, or suggestions waiting for a decision), a small amber dot appears below the icon column. Click it to open the list showing what is waiting in each view. Activity-only marks ("new" and "unread") are not shown for hidden views.

## Left pane

The left pane displays the view selected on the activity bar.

- The **Sessions**, **Terminals**, **Assistants**, **Schedules**, and **Files** views begin with the working-set bar ("All"). Select a named group to filter items, or "All" to show everything. Activity bar badges count only items in the selected working set.
- In the Sessions view, click the **"Other sessions"** heading to collapse or expand it. The Shared sessions view displays a message when nothing is shared.

While the workspace is stopped, **Session history** replaces **Other sessions** in the Sessions view and displays all sessions in a single list. You can browse the list, though acting on a session requires starting the workspace.

Session status badges are documented in [Read a session's state](../sessions/status.md).

## Main area

Opened items appear as panes in the main area. When no pane is open, **Home** is displayed.

### Home

| Heading | Contents |
|---|---|
| Waiting for you | Sessions waiting for an answer, permission, or plan approval. |
| Continue | Sessions you can resume, ordered most recent first. |
| At a glance | Tiles for machine specs, running time, agents, model usage, and usage limits. Each tile opens its detailed view. |
| Start something | Quick buttons for Start and Start chatting. |

- On first use, the "Welcome to Agent Fleet" card appears at the top ([Start your first session](quickstart.md)).
- "At a glance" can be collapsed, and its state is saved in this browser. On a phone, it starts collapsed.
- Closing all panes returns to Home. You can also open Home via **"Home"** at the top of the activity bar or leader key followed by `g` `h`.

## Related

- [Use the keyboard and the command palette](shortcuts.md)
- [Split the screen into panes](panes.md)
- [Use it on a phone](phone.md)
- [Icons, badges and menus](../../ref/console-ui.md): meanings of screen marks and menus
- [Settings](../../ref/settings.md): full list of settings tabs
