---
audience: "members looking up Console icons, badges, and menus"
source_of_truth: "the Console left pane, top bar, and pane context menus"
---

# Icons, badges and menus

English | [日本語](console-ui.ja.md)

This reference describes Console status icons, badges, and context menus. Available items depend on the target type, target state, permissions, and workspace state. Follow the links for instructions.

## Session states

Each session in the left pane has a status icon at the end of its entry. Hover over the icon to display the status name. See [session status](../user/sessions/status.md) for details.

### Running sessions

| Shown | Meaning |
|---|---|
| Working… | The agent is working. |
| Compacting… | The agent is compacting the conversation. |
| Ready | The agent is waiting for the next instruction. |
| Ready · running in background | It accepts input, but background work is still running. |
| Ready · subagent running | It accepts input, but a subagent is running. |
| Ready · background command running | It accepts input, but a background command is running. |
| Ready · handoff to launch | The latest handoff proposal has not been launched. The session list shows **Handoff**. |
| Input not delivered · resend or check the terminal | The last input did not reach the CLI. The session returned to waiting without starting a turn. |
| Ready · 3 watches | The session accepts input while waiting for watch notices. |
| Question | It waits for an answer to a question. |
| Plan ready | The agent is waiting for plan approval or rejection. |
| Awaiting permission | It waits for permission to run a command or make an edit. |
| Waiting for limit reset · 19:50 | A usage limit stopped the turn. The time appears when automatic resume is scheduled. |
| Limit reached — action needed | The session is paused in the usage-limit menu. Continue in the terminal. |
| Spend limit — needs a raise | The session reached a spend or balance limit and stays paused until you raise the limit or add credits. |
| Login expired — sign in again | The agent's sign-in expired. Sending a message cannot start a turn ([Fix an agent's login or a missing model](../user/troubleshooting/agents.md#login-expired-sign-in-again-and-sending-starts-nothing)). |
| Running | A shell or SSM session, which reports no state, is running. |

#### Status details

**Not delivered** is the short label in the session list for GitHub Copilot, Cursor, Antigravity, and OpenCode **Terminal (CLI)** sessions. Resend the input or open the terminal to check the CLI output. The label clears on resend or at the start of the next turn. Background work takes precedence over **Not delivered**, which takes precedence over a pending handoff and the watch count.

The watch count comes from the chat watch list and includes timers. It excludes the agent's own PR feedback subscriptions and notices in delivery. It also appears in the session list and on Home cards. Background work and pending handoffs take precedence. An older Agent that does not report a count displays **Ready**. See [managing watches](../user/fleet/pr-feedback.md#manage-watches).

- In Claude sessions with background commands, the commands appear individually above the input field. A command that spends about 30 minutes using almost no CPU displays **may be stuck**.
- **Stop** ends the command and its child processes. The agent receives a notification and may start a new turn in response.
- Launch or discard a handoff proposal from its card in the conversation. See [handing off to another session or agent](../user/sessions/handoff.md).

### Stopped sessions

| Shown | Meaning |
|---|---|
| Stopped | The process is stopped. It can be resumed later. |
| Stopped · question | It stopped with a question unanswered ([Answer the cards a stopped session left](../user/sessions/reply.md#answer-the-cards-a-stopped-session-left)). |
| Stopped · approval | It stopped with a plan not yet approved. |
| Stopped · permission | It stopped with permission not yet given. |
| Stopped · auto-resume 19:50 | An automatic resume after the usage limit is scheduled for the displayed time. The session list shows only the time. |
| Stopped · handoff to launch | The latest handoff proposal was still pending when the session stopped. |
| Folder missing — can't resume | The working folder is gone, so the same conversation cannot be resumed ([Stop and resume a session](../user/sessions/stop-resume.md#folder-missing-cant-resume-and-the-row-will-not-open)). |
| Ended (out of memory) | The process was killed for lack of memory. |
| Force-killed | The process ended on SIGKILL. |
| Crashed | The process ended on a signal or a non-zero exit status. |

- Hover over the session entry to see the reason it ended.

## Session icons

| Icon | Meaning |
|---|---|
| Colored icon at the start of the entry | The agent's kind (`claude`, `codex`, `shell`, `ssm` and so on). |
| Red dot on the icon's corner, and a bold name | An unread notification remains. Display the session in any pane or select **Mark all as read** in the notification center to clear it ([Read a session's state](../user/sessions/status.md#the-red-dot)). |
| Outline around the session entry | The session is waiting for a response. The outline remains until you respond. |
| Colored line on the left edge of the entry | A parent session and the child sessions it started. |
| Warning and a branch name | The working copy switched to a branch other than the one it started on ([Stop and resume a session](../user/sessions/stop-resume.md#the-row-shows-a-warning-icon-and-a-branch-name)). |
| Speaker | This session's reply is being read aloud. |
| Wand | The session is attached to an image studio. Select it to open the studio ([Finish an image in the studio](../user/images/studio.md)). |
| Inbox | The session started from an inbox request. Hover to see the sender ([Ask a teammate through the inbox](../user/team/inbox.md)). |
| Lock | A deletion lock protects the session from manual deletion and automatic cleanup ([Clear away finished sessions](../user/sessions/cleanup.md#lock-something-against-deletion)). |
| Pause mark | **Keep awake** is active. Hover to see the remaining time ([Stop when done, or keep a session awake](../user/sessions/auto-stop.md)). |
| Stop mark | The session is scheduled to stop when the current turn ends ([Stop when done, or keep a session awake](../user/sessions/auto-stop.md)). |
| Pulse | The session stopped when its estimated spend reached its budget ([Stop a session that spends too much with a budget](../user/sessions/budget.md#when-it-stops)). |
| Broadcast | The conversation is shared with other members ([Share a conversation](../user/team/share.md)). |
| Colored number | The number identifies a pane displaying the session. Select it to open that pane. |

### Session links

Related links can appear below the session name.

| Shown | Meaning |
|---|---|
| Pull request | The pull request of the branch the session works on. The icon shows open, draft, merged or closed, and an open one also shows its CI result. For GitLab it is the merge request. Select it to open the page on the Git hosting service. |
| Linked items | Tickets linked to the session. Select a ticket to open its details ([Start from an issue or a ticket](../user/sessions/from-issues.md#how-sessions-and-tickets-are-linked)). |
| Merged | Every pull request of the session is finished (at least one merged) and the session is not working. Select it to archive the session after confirmation. |
| A port such as `:5173` | A port the session's processes listen on. Select it to open a preview ([See a web app you started](../user/preview/browser-pane.md)). |
| Moved to … · Move to … unfinished | A session moved to another agent ([Hand off to another session or agent](../user/sessions/handoff.md#move-to-another-agent)). |

- The pull request appears only when origin is github.com or bitbucket.org and that service is connected under ⚙Settings → "Connections". It does not appear on the default branch.
- Marks for requested changes or a conflict can follow the pull request.
- It is re-read every few minutes, so a merge takes a moment to show.

In the Console details for an open Bitbucket pull request, **Blocking merge checks** can appear even when the branches have no conflicts. The list can show missing approvals or successful builds, unresolved tasks, a source branch that is too far behind, a merge permission failure, or a custom check. If a permission check fails, check access to the destination branch and whether the source repository still exists. When the details give only a general block or say the check results are unavailable, use **Open in Bitbucket** to investigate.

## Repository badges

See [Launch a session from a repository](../user/code/launch-from-repo.md#entry-badges).

| Badge | Meaning |
|---|---|
| Uncommitted | Uncommitted changes |
| = parent | Same commit as the parent |
| parent +N · FF ok | Parent ahead by N commits and eligible for fast-forward |
| unmerged N | N commits unique to the worktree |
| diverged N↕M · no FF | Unique commits in both the worktree and the parent |
| n/a | Relationship to the parent unknown |
| ↑N | N commits ahead of origin |
| ↓N FF ok | origin ahead by N commits and eligible for fast-forward |
| ↑N ↓M needs merge | Divergence from origin |
| `●N` | The number of running sessions |
| Number without an icon | The number of stopped sessions |
| Lock · broadcast | Locked against deletion · shared |

- A collapsed repository includes sessions in its worktrees in the counts.
- A collapsed repository displays the newest session for that working directory below its name.

## Inference engine status

When the deployment runs or borrows inference engines, the top bar shows status by role (**Chat** and **Images**). Select a status to open its details.

| State | Meaning |
|---|---|
| In use | The engine is processing a request. |
| Ready | The model is loaded and can respond. |
| Running | The instance is running and the model is loading. |
| Starting | The instance is starting. |
| Stopping | The instance is being stopped. |
| Stopped | The engine is stopped. The first request starts it, which can take a few minutes. |
| Available | An external or borrowed engine is available. |

The status and its details can also show the following information.

| Shown | Meaning |
|---|---|
| ×N | Number of engines serving the same role |
| in 12 min | Time left until the automatic stop |
| N queued | Number of pending requests |
| External · Borrowed | Engine that this deployment cannot start or stop |
| Model: … | Currently loaded model (omitted if no model is loaded) |
| Last used 2 min ago | Time of last use, while the engine is idle |
| Stops at 11-11 19:50 · in 12 min | Scheduled automatic stop (omitted if no stop is scheduled) |

- When you set your own llama.cpp endpoint under ⚙Settings → "Model credentials", the **Chat** status shows that endpoint's state ("**Connected**", "**Not reachable**", "**Checking**") instead ([Use lcpp](../user/agents/lcpp.md)).
- The image generation pane uses different status labels from the top bar ([Generate images](../user/images/generate.md)).

## Other badges

| Shown | Where | Meaning |
|---|---|---|
| AWS and Google Cloud marks | Workspace action bar | The login state of your profiles ([AWS profiles reference](aws-profiles.md#aws-badge), [Use Google Cloud](../user/integrations/gcloud.md#the-google-cloud-badge-in-the-ws-bar)) |
| Restart needed | Beside the power button | The workspace still runs the version from before an update. Select it to display **Restart now** ([Stop the workspace at the end of the day](../user/start/end-of-day.md#a-new-version-is-available-and-restart-needed)) |
| Moves to a new slot | Beside the power button | An administrator marked this workspace's machine for replacement. The next start is a little slower; files and logins carry over |
| Not responding | Beside the power button | The Agent has not answered for several minutes ([Fix a workspace that will not start or has stopped](../user/troubleshooting/workspace.md#not-responding-appears-beside-the-power-button)) |
| Number on the inbox button | Top of the screen | New inbox items plus handoffs waiting for you to accept them ([Ask a teammate through the inbox](../user/team/inbox.md)) |
| Open for 14+ days | Inbox | An unfinished request |
| A handoff is waiting | Shared session | A handoff addressed to you is waiting |
| N pending approval(s) | Shared session | Suggestions from the people you shared with wait for approval ([Share a conversation](../user/team/share.md)) |
| Untracked · Added · Modified · Renamed · Deleted | File changes | The kind of Git change |
| LFS pointer | File | Only the Git LFS pointer is there, not the content |
| Awaiting approval · Approved · Rejected · Decided | Plan card | The decision on a plan |
| Question left unanswered at stop · Plan awaiting approval at stop · Permission requested at stop | Card in the conversation | What was on screen when the session stopped. Answering resumes a stopped session and delivers it; on a session already running again it only delivers it ([Reply to a session](../user/sessions/reply.md#answer-the-cards-a-stopped-session-left)) |
| Paused | Schedule row | A paused schedule ([Run at a set time](../user/fleet/schedules.md)) |
| Awaiting approval | Schedule row | A session registered or changed it; it does not run until you approve it with "Review & approve" ([Approve operator-created schedules](../user/fleet/schedules.md#approve-operator-created-schedules)) |
| Auto-run · Auto-run off | Memo queue, category header | The category has auto-run settings. "Auto-run off" means "Run by itself" is off ([Run memos automatically](../user/chat/memo-auto-run.md)) |
| Paused | Memo queue, category header | Auto-run stopped starting runs by itself after two failed runs. "Resume" lifts it ([Run memos automatically](../user/chat/memo-auto-run.md#pause-and-resume)) |
| "It is outside the time set for auto-run. …", "Waiting for more memos: …" and the other lines that say why nothing starts | Memo queue, under the category header and at the top of the run history | Why memos waiting to run do not start by themselves, and what to do ([Run memos automatically](../user/chat/memo-auto-run.md#nothing-starts-by-itself)) |
| This workspace has to be restarted to update it before runs can start by themselves. … | Memo queue, under the category header and at the top of the run history | The workspace is still on the version from before the update. Restarting it lets runs start by themselves. "Run now" works ([Run memos automatically](../user/chat/memo-auto-run.md#when-another-notice-shows)) |
| Memos that point at a work item cannot run yet: the workspace has to be restarted to update it first. … | Memo queue, under the category header and at the top of the run history | The workspace is still on the version from before the update and cannot take memos that point at an item. Memos without one still run ([Run memos automatically](../user/chat/memo-auto-run.md#when-another-notice-shows)) |
| Waits for approval · Waiting to run · Starting · Sent · Needs a look | Memo row in an auto-run category | The state of the memo ([Run memos automatically](../user/chat/memo-auto-run.md#read-the-run-history)) |
| Accepted without approval | Memo row in an auto-run category | The memo is waiting to run without your approval, because the category accepts notes from sessions you started ([Run memos automatically](../user/chat/memo-auto-run.md#skip-the-approval-for-your-own-sessions)) |
| Replaced | Memo row in an auto-run category | A tidy replaced the memo. It is read-only and stays 7 days ([Run memos automatically](../user/chat/memo-auto-run.md#tidy-the-memos-before-a-run)) |
| Tidied from N memos … · Moved from “…” by a tidy · Accepted without approval (tidy) | Memo row in an auto-run category, and the approval card | A tidy made the memo from other memos, moved it from another category, or put it in "Waiting to run" ([Run memos automatically](../user/chat/memo-auto-run.md#tidy-the-memos-before-a-run)) |
| Tidy before a run | Run history of a category | Actions and outcome for each tidy, with **Undo** ([Run memos automatically](../user/chat/memo-auto-run.md#tidy-the-memos-before-a-run)) |
| Starting · Running · Done · Stopped · Needs a look · Not sent · Overdue | Run history of a category | The state of a run, and whether it is overdue ([Run memos automatically](../user/chat/memo-auto-run.md#read-the-run-history)) |
| You took over this session | Row in a category's run history | You acted on the session after the run was seen to have ended, so it was not stopped and keeps running ([Run memos automatically](../user/chat/memo-auto-run.md#when-a-run-ends-its-session-is-stopped)) |
| Safe · Review · Keep | Cleanup screen | Cleanup eligibility ([Clear away finished sessions](../user/sessions/cleanup.md#tidy-up-in-bulk-cleanup)) |

### Prompt sources

Chat displays a source label on prompts delivered outside direct member input.

| Shown | Source |
|---|---|
| From operator | The Fleet Operator ([Hand work to the Fleet Operator](../user/fleet/operator.md)) |
| Scheduled · Manual fire | A schedule ([Run at a set time](../user/fleet/schedules.md)) |
| Auto-run | A memo category's auto-run, by itself or with "Run now" ([Run memos automatically](../user/chat/memo-auto-run.md)) |
| Auto-resume | An automatic resume after an interruption |
| From … · From another session | A message from another session ([Let sessions message each other](../user/fleet/messages.md)) |
| From Slack · From Discord | Input that arrived as a chat reply |
| Via MCP: … | Input an outside assistant or client sent over an MCP connection. It never stands in for your approval |
| Started by … · Started by another session | The first prompt of a session another session started ([Start child sessions from a session](../user/fleet/child-sessions.md)) |
| Stalled-tree notice | An automatic notice to the parent session when all child sessions are waiting |
| Watch notice | Automatic notice of a change to a watched PR or another watched event ([PR watches from sessions](../user/fleet/pr-feedback.md#pr-watches-from-sessions), [Start child sessions from a session](../user/fleet/child-sessions.md)) |
| PR feedback | Automatic notice of new review feedback on a pull request ([Tell a session about its pull request's review](../user/fleet/pr-feedback.md)) |
| Background work | Automatic notice that background work has finished, asking the agent to continue |
| Missing tools | Automatic notice that a session is running without the Agent Fleet tools ([Start child sessions from a session](../user/fleet/child-sessions.md#notifications-to-the-parent)) |
| Shared working copy | Automatic notice that another session now works in this session's working copy |
| Notice | Any other automated notice from the agent |

Automatic notices appear as a short card that says what happened, with links to the pull request, checks, posts or sessions concerned. An address on a host other than GitHub, Bitbucket, Microsoft Teams or your connected GitLab or Gitea server is not a link. **Full text given to the agent** opens the prompt the agent received. Copy copies that full text. A notice recorded by an earlier version, or of a kind the Console does not know, shows the full text directly. In a shared conversation, the card leaves out the names of the Teams team and channel.

## Right-click menus

Right-click an item to open its menu. With the item focused, you can also press the menu key or Shift+F10. If the menu is missing, see
[Fix the terminal, keys and phone layout](../user/troubleshooting/terminal-phone.md#a-menu-does-not-appear).

### Sessions

The session's **⋯**, right-click, the session tab, and cards in the sessions overview all open the same menu. Separators divide the items into six groups.

| Group | Items |
|---|---|
| Run | Resume · Re-login and resume (SSM) · Stop (resumable later) · Switch to terminal execution / Switch to managed execution · Open the remote session |
| Display and names | Generated images (N) · Menu of repository {name} · Open working directory · Open work folder ($AF_WORK_DIR) · Copy the ID ({name}) · Rename · Rename the branch (worktree sessions) |
| Handoff and export | Move to another agent… · Hand off to a member… · Share… · Export as Markdown (three ways) |
| Working sets | Assign to working sets (sessions that belong to no repository) |
| Behavior | Lock against deletion / Unlock (allow deletion) · Keep awake (4h) / Stop keeping awake · Stop when this turn ends / Don't stop after this turn · Spend budget… ("Raise budget & resume…" once the budget stopped it) |
| Cleanup | Archive (remove from the list) · Delete (shell and SSM) · Recreate working copy (worktree)… · Recreate (current conversation goes to the archive) · Delete the working copy (worktree sessions) |

![The right-click menu of a session row](../assets/sessions-menu-en-light.webp)

| Item | Notes |
|---|---|
| Generated images (N) | The images the session made ([Use the image gallery](../user/images/gallery.md)) |
| Menu of repository {name} | Opens the menu of that repository in the left pane. Not on a phone, nor while the workspace is stopped |
| Open working directory · Open work folder ($AF_WORK_DIR) | Shows the session's working copy, or its temporary work folder, in the **Files** view. Not on a phone, nor while the workspace is stopped |
| Move to another agent… | Once moved it becomes "Open the session it moved to" and "Resume here anyway…"; while unfinished, "Retry or cancel the move…" ([Hand off to another session or agent](../user/sessions/handoff.md#move-to-another-agent)) |
| Export as Markdown | "Conversation only (no tools)", "Tool names only", "Including tool output" ([Save a conversation as Markdown](../user/sessions/export.md)) |
| Keep awake · Stop when this turn ends | [Stop when done, or keep a session awake](../user/sessions/auto-stop.md) |
| Spend budget… | [Stop a session that spends too much with a budget](../user/sessions/budget.md) |
| Recreate working copy (worktree)… | On a stopped session whose worktree was deleted ([Stop and resume a session](../user/sessions/stop-resume.md#folder-missing-cant-resume-and-the-row-will-not-open)) |
| Archive · Recreate | [Clear away finished sessions](../user/sessions/cleanup.md) |
| Delete the working copy | Opens the list of working copies to delete ([Delete one job's working copies](../user/sessions/cleanup.md#delete-one-jobs-working-copies)) |

- A session with a missing working folder cannot be resumed, handed off, or recreated.

### Headings in the Active view

A repository or space heading in the **Active** view has its own menu. A long press opens it on touch.

| Heading | Items |
|---|---|
| Repository | Archive stopped sessions in worktrees… (only while the workspace is running) |
| Space | Open the folder, Copy the path, Copy the directory name |

While the workspace is stopped, **Open the folder** cannot be selected. **Copy the path** is available only when the Console has the space's details.

### Repositories and worktrees

See [Launch a session from a repository](../user/code/launch-from-repo.md#right-click-menu).

The Git menu can include the following items. The groups follow the menu's separators.

| Menu group | Items |
|---|---|
| Repository | Open commit graph, Open the folder, Commit changes, Switch branch, Copy the branch name, Copy the directory name, Fast-Forward, Initialize Git Flow, Repository settings…, Skills…, Share… |
| Shell | Launch Shell |
| Image studio | Start an image studio |
| Working sets (menu heading) | One toggle per working set |
| Session management | Stop the sessions below, Archive all stopped sessions, Archived sessions of this working copy |
| Deletion | Lock against deletion / Unlock (allow deletion), Delete the working copy |

Subversion working copies have a provider-specific set of items in place of the Git operations. It includes **Show log**, **Local changes**, **Update (svn)**, **Clean up lock (svn)**, and **Re-authenticate (svn)**. See [using a Subversion repository](../user/code/svn.md).

Select a repository entry to expand or collapse it. Ctrl/⌘+click or middle-click opens its commit graph in a new pane.

### Files and folders

See [See and download files](../user/files/browse.md#right-click-menu).

| Item | Shown for |
|---|---|
| New file · New folder · Copy the name · Copy the relative path · Rename · Delete | Everything |
| Show log | Inside a Subversion working copy |
| Open the folder | A file not directly in home |
| Open shell here | A folder |
| Open folder in gallery | A non-image file not directly in home |
| Open in gallery | A folder or an image file |
| Open in reader · Download · Translate with assistant · Summarize with assistant | A file |
| Download as zip | A folder |

- On a touch screen, press and hold a folder to open its menu.

### Links in replies and documents

This menu applies to file and folder links in agent replies, assistant chats, the document viewer, and Markdown previews ([View documents and diagrams](../user/files/view.md#links-in-documents)). A long press opens it too.

| Item | Shown for |
|---|---|
| Open in pane · Open in new pane | A file |
| Show in Files | A path inside home |
| Read-only file and folder menu items | A path inside home |
| Copy the path · Download (file) · Open shell here (folder) | A path outside home (`/…`) |

- The Console checks the target when the menu opens. A missing file displays a notice and has no menu.

### Image gallery cards

How to use them is in [Use the image gallery](../user/images/gallery.md#act-on-a-card).

| Card | Items |
|---|---|
| Image | Send to a session / assistant… · Copy the path · Copy the file name · Open {name}, the session that generated this · Rename the file · Delete the file |
| Folder | Open in another pane · Download the folder as zip · Copy the path · Copy the folder name · Open {name}, the session that generated this · Rename the folder · Delete the folder |

- "Open {name}, the session that generated this" appears only while that session still exists.

### Assistants

| Target | Items |
|---|---|
| An assistant in the "+" list | New chat · Open in a new pane · Edit and Delete (assistants you made only) |
| A chat row | Copy ID ({id}) · Rename · Working sets · Lock against deletion / Unlock (allow deletion) · Delete this chat |

- Built-in assistants are read-only and cannot be deleted.

### Commit graph

Right-click a commit to open the following menu ([Commit in the commit graph](../user/code/commit.md)).

| Item | Shown when |
|---|---|
| Show details | Always |
| Start work on {name}… | No other working copy has the local branch checked out |
| Switch branch: {name} | No other working copy has the local branch checked out |
| {name} is in use by {folder}; open it | Another working copy has the local branch checked out |
| Check out (detached HEAD) | No local branch points at the commit |
| Switch to remote branch: {name} | A remote branch points at the commit |
| New branch from this commit… | Always |

- For a submodule, the available item is **Show details**.

## Pane buttons

Pane headers provide these controls ([Split the screen into panes](../user/start/panes.md)).

| Button | Behavior |
|---|---|
| Pane number at the left end | Drag it to swap with another pane. |
| Open in a new tab | Moves the pane to another browser tab. Not shown on a pane that cannot move. |
| Wrap lines · Disable line wrap | File and diff panes only. |
| Close | Closes the pane. A middle click or Ctrl+click closes it without asking. |

- In the tabbed layout, right-clicking a session's tab, or the tab of an image studio bound to a session, opens the same menu as the left-pane row. Other tabs, and any tab while the workspace is stopped, get the browser's own menu.
- A card in the sessions overview opens the same menu from right-click, the card's `⋯` or the menu key ([Card actions](../user/fleet/overview.md#card-actions)).

## Field help

In forms and dialogs, hover over the **ⓘ** next to a field label or focus it with the keyboard to read the field description. Text below a field describes its current state, such as a warning or a locked value.

## Related

- [Find your way around the screen](../user/start/console-tour.md)
- [Read a session's state](../user/sessions/status.md)
- [Launch a session from a repository](../user/code/launch-from-repo.md)
- [Fix the terminal, keys and phone layout](../user/troubleshooting/terminal-phone.md)
