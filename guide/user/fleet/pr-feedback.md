---
audience: "anyone who has sessions open pull requests"
source_of_truth: "The Console's Settings > Sessions > Tell sessions about their PR's feedback, and the af tool watch"
---

# Tell a session about its pull request's review

English | [日本語](pr-feedback.ja.md)

When a pull request's CI fails or a review asks for changes, Agent Fleet tells the session that opened it and prompts it to fix and push.
The session no longer sits idle until you notice.

## How it works

| What you do | What the agent does |
|---|---|
| Turn on "Tell sessions about their PR's feedback" in Settings | It receives the PR's CI failures and review comments, fixes them and pushes |
| Decide on merge conflicts yourself, from the notification | — |
| (nothing to set) | It watches a pull request it cares about and is told when it changes |

## Turn it on

In **⚙ Settings → Sessions**, turn on **Tell sessions about their PR's feedback**. The screen is shown in [Start child sessions from a session](child-sessions.md#enable-child-sessions).

It spends turns and starts stopped sessions without your asking, so it is off by default.

Even with it off, Agent Fleet reads the pull requests your sessions hold, with the same limits as below (5 per session a minute, in turn), and records whether each is open, merged or closed on the session's link. Nothing is told to the session, and it keeps a merged pull request from showing as still open. When a pull request recorded as open or draft is seen merged or closed, that reaches **Pull requests** in the notification center, as it does for the pull request of a session's branch. On GitHub this also covers a link whose pull request merged or closed after the link was made but before its first read, when that first read comes less than 24 hours after the close; and a pull request reopened and closed again between two reads is told again. The reads use your own GitHub or Bitbucket connection and happen only while your Workspace is running.

## What it tells

| Event | How it is told |
|---|---|
| CI failed on the latest commit | Once all of that commit's checks have finished, with the name of every failed check. At most once per pushed commit |
| A review asked for changes, or unresolved review threads increased | At most 3 times per PR |
| A merge conflict | Not told to the session; it goes to **Pull requests** in the notification center. A conflict usually needs a decision about the base before any edit |
| Feedback for an archived session | It goes to the notification center |

- In the session it arrives as a line starting with `[agent-fleet:notice kind=pr-feedback reply=none]`. The conversation marks it as a notice from Agent Fleet, not an instruction from you
- What was told is remembered across Agent restarts, so nothing is told twice

## Which session is told

- The pull request of the branch each session is on
- The PR links a session holds as "started from", "created" or "working on", read 5 at a time per session, once a minute; a session with more is read in turn, 5 a minute, so none of them is left out. For a session that is not archived, a PR recorded as closed is read again about every 30 minutes, so a reopened one is watched again; a merged one is not read again. Both GitHub and Bitbucket
- Not a session that holds the PR only to review or watch it
- When several sessions hold the same PR, the one with the strongest link is told: started from, then created, then working on, and the newer link on a tie

## When it is told

- Only while the session is idle and can take input
- A session that is working, or waiting on your answer (a question, a plan, a permission), is told once it is free
- **A stopped session is started, then told.** That includes sessions you stopped. They are started one at a time

## A session watches a pull request itself

Instead of polling a pull request, an agent can ask to be told when it changes. There is nothing to set; the agent decides when to use it.

| af tool | What it does |
|---|---|
| `watch` | Watches a pull request (`owner/repo#45`, `#45` in its own repository, or the GitHub URL) for the events it names |
| `list_watches` | Lists its watches |
| `unwatch` | Ends one watch |

Events it can watch include checks finishing, a merge conflict, the pull request becoming ready to merge, being merged or closed, a reviewer asking for changes, and new unresolved review threads. If the pull request itself is deleted (or its repository is, or you lose access to it), the watch ends with a notice saying so instead of waiting until it expires; a passing GitHub error or rate limit never ends a watch.

- **Failed checks, early or at the end.** `pr.checks.failing` is told once per head commit as soon as one check has failed while others still run, and names the checks failed so far. `pr.checks.failed` and `pr.checks.completed` still come only when every check has finished. The pattern `pr.checks.*` includes `pr.checks.failing`, so an existing watch on it can hear one extra notice per head. With the default `until: first` such a watch ends on `failing` and never hears the final result: to wait for the final result, ask for `pr.checks.completed` and `pr.checks.failed` by name; to hear both the early failure and the final result, use `until: deadline`. PR feedback is unchanged and still tells a failure only after every check has finished
- **GitHub and Bitbucket.** The pull request is read with your own connection, so an agent can watch only what your connection can read
- **When it is told** is the same as PR feedback. A condition that already holds when the agent asks is told at once
- **Asking twice is harmless.** If the agent asks for a watch it already has (same pull request, same events, same ending), it gets the existing watch back instead of a second one, and the expiry is moved to the later of the two. If two of its watches match the same event, for example one for `pr.checks.completed` and one for `pr.checks.*`, it is told once and both watches count that event as told
- **No double notice.** With PR feedback on, a session that watches its own pull request for failed checks, a change request or new unresolved threads hears that from its watch only, and PR feedback does not repeat it after the watch ends. What it does not watch still comes from PR feedback
- In the session it arrives as a line starting with `[agent-fleet:notice kind=watch`. Text from the pull request (check names, reviewer names) is quoted and marked as data, not instructions

### CI runs: GitHub Actions and Bitbucket Pipelines

A workflow run that is not tied to a pull request (a nightly or release workflow, or one the agent started by hand) can be watched too. The agent passes a run or a workflow instead of a pull request, with the types `ci.run.completed` (every finished run) or `ci.run.failed` (only failures). The same two types work on GitHub and on Bitbucket, so one subscription fits both. The older names `github.workflow_run.completed` and `github.workflow_run.failed` still work and mean the same; a run is told once even if both spellings are asked for. Pull request types are refused for these.

GitHub Actions:

| `ref` | Fires when |
|---|---|
| a run URL (`https://github.com/o/r/actions/runs/123`, optionally with `/attempts/2`) or `o/r:run/123` | that run completes. A run that has already completed is told at once. While the watch is still live (the agent asked to keep it until its deadline), a re-run of the run is told again as a new attempt; a watch that names an attempt reports only that attempt, and the default watch ends at its first notice |
| `o/r:cli-pin-bump.yml`, or with a branch `o/r:cli-pin-bump.yml@main` | the next run of that workflow completes. A run that started after the watch was made counts, and so does one that started about 10 minutes before it (the window is rounded down to the minute, so up to a minute longer) (a run chained from the one you just waited for starts a few seconds before your notice arrives); one inside that window that has already finished is reported at once, and the same watch never repeats a completion (if several runs finished by the first check, the newest is reported). A new watch made inside the window reports the same run again. A run that started before the window never counts. Without a branch, runs on every branch and event count; add `@main` to narrow it. A branch can be given only in the `o/r:file.yml@branch` form, not with the workflow URL. A re-run of a run that existed before the watch is not reported; watch that run directly. To follow a run you started a moment ago, watch that run instead. If what you wait for is a pull request the run opens, watch that pull request instead of the workflow |

- The workflow is read with your own GitHub connection. A repository or run your connection cannot read is refused when the agent asks, and a run that is deleted (or a repository you lose access to) later ends the watch with a notice saying so, instead of waiting for it forever
- A workflow that starts many runs between two checks (up to 100) is read in full, so a run that finished behind newer ones still counts; beyond that the oldest of the burst waits for the next check
- What counts as "after" is decided from GitHub's own run numbers and timestamps, not this workspace's clock
- The notice says the run number, the attempt and the result. The workflow's name and the names and links of failed jobs are quoted data, as for check names
- Reads are conditional (an unchanged run costs no request quota), quick while the run is queued or running, and count in the same limits as pull request watches. A run that has finished is read every minute for its first 10 minutes, so a re-run started right away is noticed within about a minute; after that it is read every 30 minutes

Bitbucket Pipelines works the same way, with `source` set to `bitbucket` (a `bitbucket.org` run URL needs no source). The `ref` shapes follow the Actions ones:

| `ref` | Fires when |
|---|---|
| a run URL (`https://bitbucket.org/w/r/pipelines/results/123`) or `w/r:run/123` | that run completes. A run that has already completed is told at once |
| `w/r:pipelines`, with a custom pipeline `w/r:pipelines/nightly`, with a branch `w/r:pipelines@main` or both `w/r:pipelines/nightly@main` | the next run (of that custom pipeline, on that branch) completes. A run that started after the watch was made, or about 10 minutes before it (rounded down to the minute, so up to a minute longer), counts (same rule as for GitHub, including the one-notice and repeat behaviour) |

- A stopped (cancelled) or expired run counts as failed, as a cancelled Actions run does. The notice says the run number and the result; the branch and the names of failed steps are quoted data
- Bitbucket allows few requests an hour, so a workspace can hold at most 5 Pipelines watches, and a run is checked about once a minute while it runs (every 5 minutes while it waits on a manual step, or while waiting for the next one). Your Bitbucket connection needs permission to read Pipelines; if it lacks it, the agent is told to reconnect
- A new run is recognised from Bitbucket's own build numbers and timestamps, and only the repository's latest 250 runs are searched for the branch; a quiet branch among very busy ones can be missed

### GitHub releases and tags

A session that waits for an upstream release (a fixed dependency, a new CLI version) can watch the repository instead of checking back by hand. The types are `github.release.published` (a new release) and `github.tag.created` (a new tag, for projects that tag without making releases); `github.release.*` and `github.tag.*` work too. Pull request and CI types are refused for these.

| `ref` | Fires when |
|---|---|
| `o/r:releases`, or the URL `https://github.com/o/r/releases` | a release is published. Drafts never count (a draft that is published later does), and pre-releases are skipped |
| `o/r:releases+pre` | the same, and pre-releases count too |
| `o/r:releases@v2.*` | the same, only for a release whose tag matches the pattern (add `+pre` before the `@` for pre-releases too) |
| `o/r:tags`, `o/r:tags@v2.*` | a tag is created (matching the pattern, if given). Tags have no pre-release state, so `+pre` is refused |

- Only a release published, or a tag created, **after the watch was made** counts; one that already exists never fires. The line is drawn from GitHub's own answer when the watch is made, not this workspace's clock
- The pattern is a simple glob on the tag name: letters, digits and `. _ - / + `, with `*` for any run of characters and `?` for one. It is at most 64 characters and anything else (spaces, brackets, non-ASCII) is refused when the agent asks. A tag name outside that set never matches a watch
- GitHub does not list tags in time order, so a tag counts as new when its name was not there when the watch was made and has not been told. A reordered list is not news. A tag that is deleted and then created again with the same name counts as created again once it has been seen missing in two checks, and is told again; the same tag is never told twice without that. A release that was told is not told again even if a newer one is later turned back into a draft
- A tags watch needs the whole list, so a repository with more than 300 tags is refused when the agent asks (watch its releases instead); if a tags watch later outgrows what it can track (2000 names), it ends with a notice saying so rather than guessing. Several tags created between two checks give one notice for the greatest name, and the others are listed as data
- The notice says the repository and the tag. A release's name and notes are quoted data. The version is the release id (for a release) or the tag name
- A repository your GitHub connection cannot read (a private one without access) is refused when the agent asks. A repository that is deleted or that you lose access to later ends the watch with a notice saying so
- Reads use your own GitHub connection, are conditional (an unchanged list costs no request quota), about every 5 minutes, and count in the same limits as pull request watches. A public repository needs no extra permission

### GitHub issues

A session that waits for an issue to be done (a prerequisite another session is working on, a bug upstream) can watch the issue instead of re-reading it on a timer. The types are `issue.closed`, `issue.reopened` and `issue.labeled`, or `issue.*`. `ref` is `owner/repo#N` or `#N` (as for a pull request; the `issue.*` type is what sends it to the issue source) or the issue's URL `https://github.com/o/r/issues/N`. A number that is a pull request is refused (watch it with `pr.merged` / `pr.closed`), and pull request types are refused on an issue.

| Type | Fires when |
|---|---|
| `issue.closed` | the issue is closed. An issue that is already closed when the watch is made fires at the first check (later if what closed it cannot be read yet, see below). The notice says the reason (`completed`, `not_planned`, `duplicate`) and the pull request or commit that GitHub records as having closed it; merged pull requests that are only linked as closing it are listed separately as data, since a repository can turn auto-closing off. Closed again after a reopen is a new close |
| `issue.reopened` | the issue is reopened after the watch was made, also when it is closed again before the next check |
| `issue.labeled` | a label is added after the watch was made and is still on the issue at the next check (if the newest one was taken off again, the newest one that stayed counts, among the last ten labels added). A label older than one already told is not told again. The label added and the labels now on the issue are quoted data |

- The issue is checked about every minute with your own GitHub connection, open or closed; an unchanged issue costs no request quota (GitHub answers "not modified"). When it changed and a watch needs it, one more request reads what closed it and when it was reopened or labelled (also on the first check, again after that request failed, and once more for the second read below); that request always counts, and both count in the same limits as pull request watches
- GitHub gives these events whole seconds, so an event in the same second as the watch was made counts as after it. A close in the same second as one already told is not told again, whatever its reason; the reason is only used to make sure the pull request or commit named belongs to the close told
- While a watch waits for `issue.reopened` or `issue.labeled`, a changed issue's events are read twice, at least a minute apart, because GitHub's event list can trail the issue by a moment. An answer that lacks an event already read is taken as trailing and not used
- If what closed the issue cannot be read three times in a row, `issue.closed` is told without it rather than held back. A watch on the same issue that waits for `issue.reopened` or `issue.labeled` cannot do without those reads: then the error shows in the watch list instead, and this holds back the close for every watch on that issue, also another session's that waits only for `issue.closed`
- When GitHub rate-limits these extra reads, every issue watch on the connection waits until GitHub's stated time (two minutes when it names none); this is a wait, not a failed read
- An issue that is deleted, or that you lose access to, ends the watch with a notice saying so

### Jira tickets

A session that waits for a Jira ticket (a fix another team is making, a ticket a release depends on) can watch it instead of re-reading it with `jira issue view` on a timer. The source is `jira`; a watch that asks for a `jira.*` type goes there by itself. `ref` is the ticket's key `PROJ-12` or its URL `https://<site>/browse/PROJ-12`. To wait for one status, add it after a colon to the key (not to the URL): `PROJ-12:done` or `PROJ-12:In Review`.

| Type | Fires when |
|---|---|
| `jira.status.changed` | Without a target: the ticket moves to another status than the one it was in when the watch was made (with `until: deadline`, every later move is told, back to the first status included). With a status category as the target (`new`, `indeterminate` or `done`): the ticket enters any status of that category; moves between statuses of the category do not count, and a ticket already in it fires at the first check. With a status name as the target: the ticket enters that status (at the first check if it is in it already); leaving it and coming back is a new entry |
| `jira.resolved` | the ticket has a resolution. A ticket that is already resolved fires at the first check; resolved again after it was reopened is told again |

- `done`, `new` and `indeterminate` always mean the category (`Done` too, whatever the case). Any other target is a status name (or a status id), looked up among the statuses of the ticket's issue type in its project when the watch is made; a name that is not there is refused
- The status name and the resolution arrive as quoted data
- The ticket is read with your own Jira connection (the one the `jira` command uses, renewed the same way) about every 2 minutes. Each read counts toward your Jira site's request limits; Jira watches make at most 30 requests a minute together, one at a time, and are never re-sent. When Jira answers "too many requests", every Jira watch waits as long as Jira asks (at least 30 seconds), or 2 minutes when it names no time
- Only what each read shows is compared: a move to another status and back between two reads is not seen. A status the ticket entered before the watch was made is not told. That is judged by the ticket's update time in the first answer that showed the status, against the Workspace's clock, so a skewed clock or an edit right after the move can shift it by that much
- A ticket that is deleted or that you can no longer read, or a Jira connection that now points to another site, ends the watch with a notice saying so. A disconnected or rejected connection keeps the watch and shows the error in the watch list until you reconnect

### Waiting for a hosted service to recover (status pages)

When GitHub or an Atlassian cloud service has an outage, an agent can wait for the recovery instead of setting timers and reading the status page by hand (`watch` with `source: status`). It reads the service's public status page (Statuspage API), so no credentials are needed. This is for the hosted services only: Bitbucket Data Center and self-hosted Jira have no public status page.

`ref` is `<service>[:<component>,…]`. The services are `github`, `bitbucket`, `jira` (Jira Software) and `confluence`. Without components the whole page is meant; names are matched without regard to case, and a name the page does not list is refused (the refusal does not repeat the page's names; use a name exactly as the status page shows it).

| Type | Fires when |
|---|---|
| `status.recovered` | every named component (or every component of the page) is `operational` and no open incident names them (whole page: no open incident at all) |
| `status.degraded` | a named component is not `operational` |
| `status.incident.resolved` | an incident that names a watched component (any, for the whole page) was resolved after the watch was made |

- **A condition that already holds fires at once**, so `status.recovered` on a healthy page returns immediately and `status.degraded` on an ongoing outage too. Incidents resolved before the watch was made are history and never fire
- **Gentle reads.** Each watch is read about every 3 minutes at most, and one URL is fetched at most once per 2 minutes after a success, however many watches use it (a failed read is remembered for 30 seconds, so a page that keeps failing is tried again after that). A watch reads `summary.json`, and `incidents.json` only when it asks for `status.incident.resolved`. A second session that watches a page someone else already watches can wait up to 3 minutes for its first notice
- **Whole page.** Counts every component that is not a group; an open incident that names no component still blocks `status.recovered` for the whole page, but not for named components. Naming a group is refused, name a component inside it
- **Resolved incidents** come from the provider's recent incident list (the latest 50). Each read tells the newest incident resolved since the last one that names a watched component; if several resolve between two reads only the newest is told, and one that the provider lists late, or whose time is edited, is not told after a newer one. A watch is never told an incident that was resolved before the watch was made (compared with this workspace's clock, so a clock that is off by seconds moves that line by seconds). If the session is busy when a notice is due, the newest pending notice of a type replaces an older one that has not been delivered yet
- **Quoted data.** The notice says how many watched components are not operational; component names, incident titles and incident statuses arrive as quoted data
- A degraded watch tells again when the set or state of the broken components changes; a recovery after a new outage is told again
- A component that disappears from the page ends the watch with a notice
- **Egress allowlist.** Where outbound access is restricted, allow HTTPS to the hosts of the services you watch: `www.githubstatus.com` (GitHub), `bitbucket.status.atlassian.com`, `jira-software.status.atlassian.com`, `confluence.status.atlassian.com`

### Send the notices to the parent

A child started by another session can have the notices go to its parent (`notify: parent`), so the session handing out the work hears about its children's pull requests.

- The watch then belongs to the parent. The parent lists and ends it, and it lasts until the parent is archived, not the child
- The notice says which child it is for

### Timers

An agent can also set a timer (`watch` with `source: time`): "tell me in 20 minutes" or "at 15:00 JST". Times are kept in UTC; the agent gives either a full time with an offset (`2026-11-09T15:00:00+09:00`) or a wait (`in 20m`, `3d`), at most 30 days ahead.

- **While the workspace is running** the timer fires from the workspace, and the session is told the same way as for a pull request
- **`wake`** also asks the Control Plane to start the workspace if it is stopped at that time, so the agent can be told then. It does nothing else: no prompt is sent, and the workspace may go back to stopped afterwards as usual. It needs the Control Plane's scheduler (the scheduled-execution feature) to be running; where it is not, the agent's request is refused rather than accepted and never fired
- **Without `wake`**, a timer that falls due while the workspace is stopped is told at the next start, marked late. It is dropped if its watch has expired by then (a timer lives until a day after it is due)
- The booking made for `wake` does not appear under Scheduled execution and cannot be edited there. It is removed when the timer fires, when the agent ends the watch, or when the session holding it ends
- `list_watches` shows each timer's due time and whether it has a wake

### Waiting for another session

An agent can wait for another session of the workspace instead of setting a timer as a backstop (`watch` with `source: fleet`). `ref` is the session's name, taken from `list_child_sessions` (its own children) or `list_peer_sessions` (any other session, while peer messaging is on). A session cannot watch itself, and a name it could not see in those lists is refused.

| Type | Fires when |
|---|---|
| `fleet.session.idle` | the session ended a turn and is waiting for input. Every turn end is one notice, and a restart of the workspace never repeats one |
| `fleet.session.stopped` | the session is stopped (at once if it already is; stopped again later is told again) |
| `fleet.quota.reopened` | the usage limit the session was held at has lifted |

- **Idle means what the session list shows.** A session waiting on a question, a plan or a permission is not idle
- **The turn that ended before the watch does not count.** A session that is idle when the watch is made is told on its next turn end, so a parent can message a child and watch it in either order without being told about the turn before the message. A child that will never run another turn is not told; read its state with `list_child_sessions`
- **Best effort for kiro, and where the record cannot be read.** agy, copilot and cursor count a turn end only when the agent's own record shows the new message and then an end, so a stale idle right after a message is not taken for its end. kiro has no such record, and neither does a session whose record cannot be read or was replaced; for these the workspace ignores an idle within 10 seconds of the turn starting, and a longer-lasting stale idle can be taken for the new turn's end, which gives an early notice or misses the real one. A notice can also come a poll later than the end. The agent should check the session's state after a notice before acting on it.
- **A message the agent never took is not a turn end.** For agy, copilot and cursor, a turn counts as ended only when the agent's own record shows the new message and then an end. If the message never shows up there (lost on the way, swallowed by the agent), the session returns to idle after 30 to 45 seconds (agy 45, copilot and cursor 30) and `list_child_sessions` marks it `inputNotDelivered`, but no `fleet.session.idle` notice is sent, because no turn ended. Send the message again. A message that is only slow and shows up later is a normal turn, told when it ends.
- **A report and the notice are separate.** `fleet.session.idle` fires whether or not the child also sent its report back, because the case it exists for is a child that ended its turn without one. A parent that already has the report ends the watch with `unwatch`
- A deleted session ends the watch with a notice. The notice names the session and its state only; nothing the session wrote is in it

### Seeing and ending a session's watches

A session waiting on a watch looks idle, so the session's chat view lists its live watches in a panel just above the message box, next to the one for background commands. Each row shows what it watches (a pull request, a timer, a CI run, or an extension's own source) with the events in words ("CI finished", "merged"). A timer shows the time left. A warning mark with the error means the source is not answering right now; the watch stays and is read again. A row links out only when its address is on github.com or bitbucket.org; everything else is plain text. A watch on another session (`fleet`) shows its session name as a link, followed by its display name and, when available, its Git branch. Click the name to open the session. Ctrl-click (⌘-click) or middle-click opens it in a new pane. If the session is unavailable, the row shows its session name as plain text.

- A GitHub or Bitbucket pull request row also shows the PR's title (plain text, one line, up to 200 characters; a longer title is cut there) and, as chips, what the latest successful read saw: CI running (with the finished/total count where the provider gives one), passed or failed, and a conflict or mergeable state. Merged and closed pull requests show that. The chips are what was seen, not what the watch waits for (those are the event words beside them, labelled "Waiting for:"); hover for how long ago it was read. A merge state the provider has not computed yet shows nothing, and a failed read keeps the previous chips next to the warning mark, and chips that the latest read could not refresh (Bitbucket's CI or conflict check failing on its own) show a warning mark and say they are as seen before. When a provider has more checks than one read covers, the chips say the CI is partly checked ("CI partly checked", or "CI running, partly checked" when a running build was seen), count failures as "at least" (a failure seen with no running build seen reads only "CI at least N failed") and show no progress fraction; unread checks are never shown as passed
- **End watch** asks first, then ends that watch, the same as the agent's `unwatch`. If the watch had already ended, the row simply goes. Someone who can only view the session sees the rows without the button
- A watch a child asked to send to its parent (`notify: parent`) shows on the parent's chat view, marked with the child's name
- The panel hides when the session has no watches
- Press the panel's header to fold it to that one line, which keeps the count; the background commands panel folds the same way. Your choice is remembered per session in this browser. With no choice saved, a panel is open for up to 2 items and folded above that. A folded header shows a warning mark when something needs you: a stuck command, a source that is not answering, or a pull request watch with failed CI or a conflict. An open list scrolls once it is taller than about a third of the screen
- An idle session that holds watches shows **Ready · N watches** as its state chip in the header, and the same chip on its session list row and Home card. N is the number of rows in this panel: timers count; the agent's own PR-feedback subscriptions and notices being delivered do not. An older Agent that does not report the count shows plain "Ready"

### Limits on watches

| Rule | Value |
|---|---|
| When a watch ends | After its first notice (unless the agent asks to keep it), and in any case after 7 days (30 at most) or when the session holding it is archived |
| Watches per session | 20. A watch for the parent counts against the parent's 20, and against the child's 20 together with the child's own watches (`list_watches` names the child each came from) |
| Watches per workspace | 200 |
| Timers with `wake` | 250 outstanding wake bookings per member, shared by all that member's workspaces |
| Bitbucket watches | 10 per workspace, read about every 5 minutes (to stay within Bitbucket's hourly request limit) |
| Bitbucket Pipelines watches | 5 per workspace, counted separately from the pull request watches above |
| Jira watches | 20 per workspace, read about every 2 minutes |

- On Bitbucket, new unresolved review threads cannot be watched: Bitbucket does not report which threads are resolved
- On Bitbucket, a pull request counts as ready to merge once someone approved it and nobody asks for changes
- Watches survive Agent restarts

### Faster notices with webhooks

A watch is always read by polling, with your own connection. An administrator can add webhooks so the Control Plane
tells your workspace to read a pull request right away instead of waiting for the next scheduled read. A webhook carries no data to the workspace,
only "this pull request changed", and it never starts a stopped workspace (a stopped workspace catches up when it starts).

- **Public repositories**: when the deployment's GitHub App has its webhook set up (a setting made by whoever runs the deployment, see [Settings reference](../../ref/settings.md)), deliveries for public repositories speed up watches.
- **Private repositories**: the deployment's shared App is ignored for them, because it serves every tenant. A private repository needs a webhook that belongs to your tenant (a repository hook, or your tenant's own GitHub App; Bitbucket always uses one). Without it the watch stays on polling, a few minutes at most behind. Create it from the workspace with [`af-watch-hook`](../../ref/cli/af-watch-hook.md).

#### Add a hook for a private repository

```sh
af-watch-hook add github owner/name      # or: af-watch-hook add bitbucket workspace/name
af-watch-hook list
af-watch-hook rm <id>
```

`add` makes the hook at the Control Plane and installs it at the repository with your own connection (Settings > Connections), then pull request, review and comment events (and, on GitHub, check events) poke your workspace's watches. The hook's secret goes straight to GitHub or Bitbucket; it is never shown or saved. `rm` deletes the hook at the repository and at Agent Fleet.

- **You need admin rights on the repository.** GitHub: a classic token with the `repo` (or `admin:repo_hook`) scope, or a fine-grained token with Webhooks: Read and write. Bitbucket: an API token with `read:webhook:bitbucket` and `write:webhook:bitbucket` (and `delete:webhook:bitbucket` for `rm`; without it the hook stays at Bitbucket), or the OAuth Webhooks permission, and repository admin. Bitbucket hooks carry pull request events only, so a `pr.checks.*` watch on a Bitbucket pull request keeps polling. Without them `add` says so and leaves nothing behind. Ask a repository admin, or keep polling
- **The deployment must have a public URL**, or a provider could not reach the hook
- **Running `add` again** for a repository that has a hook changes nothing. To start over, `rm` it and `add` it again
- **Your own GitHub App**: a webhook secret pasted into an App's settings must be shown to you once, which `af-watch-hook` does not do (it never prints the secret). Until it can, use `af-watch-hook add`, which needs no App
- GitHub Enterprise Server and Bitbucket Data Center are not supported

## Related

- [Connect a Git service](../code/connect-git.md)
- [Use the GitHub CLI](../integrations/github-cli.md)
- [Use the Bitbucket CLI](../integrations/bitbucket-cli.md)
- [Start child sessions from a session](child-sessions.md)
