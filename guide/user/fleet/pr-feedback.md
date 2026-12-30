---
audience: "anyone who has sessions open pull requests"
source_of_truth: "The Console's Settings > Sessions > Tell sessions about their PR's feedback, and the af tool watch"
---

# Route pull request feedback to sessions

English | [日本語](pr-feedback.ja.md)

Configure Agent Fleet to notify the session that opened a pull request when CI fails or a reviewer requests changes. The notification prompts the session to fix and push the changes.

## Enable automatic PR feedback

In **⚙ Settings → Sessions**, turn on **Tell sessions about their PR's feedback**. See [the session settings screen](child-sessions.md#enable-child-sessions). Automatic feedback is off by default because it consumes turns and can restart stopped sessions.

### Pull request status without automatic feedback

While the workspace is running, Agent Fleet uses the member's GitHub or Bitbucket connection to check up to five linked pull requests per session per minute, in rotation. It records each link as open, merged, or closed. With automatic feedback off, these updates do not send input to the session.

Merge requests and pull requests on connected GitLab and Gitea / Forgejo servers are recorded the same way, so the [work-item board](overview.md#see-work-items-by-lane) can place them. The notifications below and PR feedback cover them too.

- When a pull request recorded as open or draft is merged or closed, the notification appears under **Pull requests** in the notification center. This also applies to the pull request for a session's branch.
- Except on Bitbucket, a pull request that merges or closes after its link was created and before its first check also generates a notification if the change occurred less than 24 hours before the check. For a session that was recreated, forked or moved from one launched from the pull request, the link counts as created when that original launch was.
- Except on Bitbucket, a pull request reopened and then closed or merged again between two checks generates another notification. Bitbucket reports no close time, so there a pull request is told again only when a check sees it open in between.
- A pull request on a session's branch that becomes ready to merge is also told, once per head commit, with the last 20 told remembered as for a CI failure: its checks passed, it has no conflict, and it has the approval it needs. On Bitbucket and Gitea / Forgejo that takes at least one approval.
- A merge or close is one notification. It names a session that holds the pull request, chosen by the order under [Session routing](#session-routing), so one that is not archived where there is one.

## Notification events

| Event | Delivery |
|---|---|
| CI failed on the latest commit | Once all of that commit's checks have finished, with the names of up to 10 failed checks. At most once per pushed commit, also when a force-push goes back to an earlier one. The last 20 commits told on a pull request are remembered; going back further can tell one again |
| A review asked for changes, or unresolved review threads increased | At most 3 times per PR |
| A merge conflict | Not told to the session; it goes to **Pull requests** in the notification center. A conflict usually needs a decision about the base before any edit |
| Feedback for an archived session | It goes to the notification center |

- In the session it arrives as a line starting with `[agent-fleet:notice kind=pr-feedback reply=none]`. The conversation marks it as a notice from Agent Fleet, not an instruction from you.
- What was told is remembered across Agent restarts, so a restart does not tell it again.

GitLab merge requests and Gitea / Forgejo pull requests differ in these points:

- Unresolved review threads are not counted, so review feedback is a request for changes only.
- On GitLab, a request for changes is read from each reviewer's review state, so it is told also where it does not block the merge (GitLab Free) and while something else blocks the merge, such as draft status.
- Where GitLab does block the merge for a request (Premium and Ultimate), it stands as long as GitLab blocks, also after the reviewer is asked to review again.
- A withdrawn request is cleared once nothing that GitLab checks first, such as draft status, blocks the merge.
- A GitLab that does not record the request on the reviewer, or a token that may not list reviewers, shows only a request that blocks the merge.
- On Gitea / Forgejo, a conflict is told after two reads at least 30 seconds apart agree.

## Session routing

- Agent Fleet tracks the pull request for each session's branch and links marked as "started from", "created", or "working on". This covers GitHub, Bitbucket, and connected GitLab and Gitea / Forgejo servers.
- A session you start from a pull request in the **Issue tracker** view is tracked from the start, even if it never switches to the pull request's branch. This includes a session started to review it, so with automatic feedback on, that session is told about the pull request too.
- Each minute it checks up to five links per session, rotating through any remaining links. For sessions that are not archived, it checks closed PRs again about every 30 minutes so reopened PRs can be tracked again. It does not recheck merged PRs.
- Sessions that hold a PR only for review or observation do not receive feedback for it.
- If several sessions hold the same PR, the link priority is "started from", then "created", then "working on". The newest link wins within the same priority. A session that is not archived comes before an archived one, whatever their links.

## Notification timing

- Agent Fleet sends feedback once the session can accept input.
- It waits while a turn is in progress or a question, plan approval, or permission prompt is open.
- It starts stopped sessions one at a time before delivery. This includes sessions the user stopped manually.

## PR watches from sessions

Instead of polling a pull request, an agent can ask to be told when it changes. There is nothing to set; the agent decides when to use it.

| af tool | Action |
|---|---|
| `watch` | Watches a pull request (`owner/repo#45`, `#45` in its own repository, or the GitHub URL) for the events it names |
| `list_watches` | Lists its watches |
| `unwatch` | Ends one watch |

Events it can watch include checks finishing, a merge conflict, the pull request becoming ready to merge, being merged or closed, a reviewer asking for changes, and new unresolved review threads. If the pull request itself is deleted (or its repository is, or you lose access to it), the watch ends with a notice saying so instead of waiting until it expires; a passing GitHub error or rate limit never ends a watch.

### CI check results

| Event | Notification timing |
|---|---|
| `pr.checks.failing` | Sends one notice per head commit after a failure while other checks are still running. The notice lists the failures detected so far. |
| `pr.checks.failed` and `pr.checks.completed` | Send the final result after all checks finish. |

The wildcard `pr.checks.*` includes the early failure, so an existing wildcard watch can receive one extra notice per head. With the default `until: first`, it ends on the early failure. To wait for the CI result, name `pr.checks.completed` and `pr.checks.failing` with the default `until: first`: it ends on the first failure while other checks still run (`pr.checks.failing`), or when every check has finished (`pr.checks.completed`). The `completed` notice carries the result, passed or failed (a failure arrives only this way when the head has a single check, or when every check, the failed one included, had already finished at the first read), so read the result instead of taking `completed` as a pass. For the final result only, use `pr.checks.completed` and `pr.checks.failed` explicitly. Use `until: deadline` only when you want both the early notice and the final result. Automatic PR feedback reports failures after all checks finish.

### Delivery and deduplication

- **GitHub and Bitbucket.** The pull request is read with your own connection, so an agent can watch only what your connection can read.
- **When it is told** is the same as PR feedback. A condition that already holds when the agent asks is told at once.
- **Duplicate requests.** If the agent asks for a watch it already has (same pull request, same events, same ending), it gets the existing watch back instead of a second one, and the expiry is moved to the later of the two.
- If two of its watches match the same event, for example one for `pr.checks.completed` and one for `pr.checks.*`, it is told once and both watches count that event as told.
- **Deduplication with automatic feedback.** With PR feedback on, a session that watches its own pull request for failed checks, a change request or new unresolved threads hears that from its watch only, and PR feedback does not repeat it after the watch ends. What it does not watch still comes from PR feedback.
- **Early failure notice.** `pr.checks.failing` does not count as the failed-checks notice. If it ended the watch, PR feedback still reports the final failure once every check has finished.
- In the session it arrives as a line starting with `[agent-fleet:notice kind=watch`. The chat shows a short card in your language instead, with that text one click away. Text from the pull request (check names, reviewer names) is quoted and marked as data, not instructions.

### GitLab merge requests and Gitea / Forgejo pull requests

An agent can also watch a merge request on a connected GitLab, or a pull request on a connected Gitea or Forgejo server ([Connect Git](../code/connect-git.md)).

| Ref | Watches |
|---|---|
| The request's page URL, under the connection's server URL (sub-path included) | That merge request or pull request. The URL picks GitLab or Gitea by itself |
| `!7` with source `gitlab`, or `#7` with source `gitea` (or `forgejo`) | Number 7 in the session's own repository, when its origin is on that server. Without the source, `#7` means a GitHub pull request |
| `gitlab.example.com/group/project!7` with source `gitlab`, `gitea.example.com:3000/owner/repo#7` with source `gitea` | Number 7 of that repository on the server connected at that host |

- The events are the same as for a GitHub pull request, except new unresolved review threads.
- The request is read with your connection, through the same reads that show it on the session's row, about every 3 minutes while it is open.
- If the checks finish and the request is merged between two reads, only the merge is told: a merged request's checks are not read.
- A Gitea pull request is called conflicting only after two reads at least 30 seconds apart agree, so a conflict notice can come a read later than on GitHub.
- If the connection is removed, saved as another kind of server, or saved under another server URL on the same host, the watch is not read until the connection it was made under is back; it ends at its expiry. A new token or certificate for the same server URL keeps it.
- A repository path so long that the watch's name passes 200 characters cannot be watched.
- A workspace holds at most 20 watches of each kind.

### CI runs in GitHub Actions and Bitbucket Pipelines

A workflow run that is not tied to a pull request (a nightly or release workflow, or one the agent started by hand) can be watched too. The agent passes a run or a workflow instead of a pull request, with the types `ci.run.completed` (every finished run) or `ci.run.failed` (only failures). The same two types work on GitHub and on Bitbucket, so one subscription fits both. The older names `github.workflow_run.completed` and `github.workflow_run.failed` still work and mean the same; a run is told once even if both spellings are asked for. A run held for a maintainer's approval (a fork's workflow) finishes as `action_required` without running anything, so it counts as completed, not as failed. Pull request types are refused for these.

#### GitHub Actions

| `ref` | Notification condition |
|---|---|
| a run URL (`https://github.com/o/r/actions/runs/123`, optionally with `/attempts/2`) or `o/r:run/123` | that run completes. A run that has already completed is told at once. While the watch is still live (the agent asked to keep it until its deadline), a re-run of the run is told again as a new attempt; a watch that names an attempt reports only that attempt, and the default watch ends at its first notice |
| `o/r:cli-pin-bump.yml`, or with a branch `o/r:cli-pin-bump.yml@main` | The next eligible run of the workflow completes. |

- The workflow is read with your own GitHub connection. A repository or run your connection cannot read is refused when the agent asks, and a run that is deleted (or a repository you lose access to) later ends the watch with a notice saying so, instead of waiting for it forever.
- A workflow that starts many runs between two checks (up to 100) is read in full, so a run that finished behind newer ones still counts; beyond that the oldest of the burst waits for the next check.
- What counts as "after" is decided from GitHub's own run numbers and timestamps, not this workspace's clock.
- The notice says the run number, the attempt and the result. The workflow's name and the names and links of failed jobs are quoted data, as for check names.
- Reads are conditional (an unchanged run costs no request quota), quick while the run is queued or running, and count in the same limits as pull request watches. A run that has finished is read every minute for its first 10 minutes, so a re-run started right away is noticed within about a minute; after that it is read every 30 minutes.

#### Workflow run selection

- A workflow watch matches runs started after its creation or about 10 minutes before it. The start of this window rounds down to the minute, so it can extend almost one minute further back. This includes a chained run that starts shortly before the preceding run's notification arrives.
- A run completed within the window is reported at the first check. If several have finished, the newest is reported. One watch reports each completion once. A new watch within the window can report the same run again.
- All branches and events match by default. To filter by branch, use `o/r:file.yml@branch`. Workflow URLs do not accept branch filters.
- Use the run's reference to watch a just-started run or a rerun of a run that predates the watch. To track a pull request opened by a workflow, watch that PR.

#### Bitbucket Pipelines

Bitbucket Pipelines works the same way, with `source` set to `bitbucket` (a `bitbucket.org` run URL needs no source). The `ref` shapes follow the Actions ones:

| `ref` | Notification condition |
|---|---|
| a run URL (`https://bitbucket.org/w/r/pipelines/results/123`) or `w/r:run/123` | that run completes. A run that has already completed is told at once |
| `w/r:pipelines`, with a custom pipeline `w/r:pipelines/nightly`, with a branch `w/r:pipelines@main` or both `w/r:pipelines/nightly@main` | the next run (of that custom pipeline, on that branch) completes. A run that started after the watch was made, or about 10 minutes before it (rounded down to the minute, so up to a minute longer), counts (same rule as for GitHub, including the one-notice and repeat behaviour) |

- A stopped (cancelled) or expired run counts as failed, as a cancelled Actions run does. The notice says the run number and the result; the branch and the names of failed steps are quoted data.
- Bitbucket allows few requests an hour, so a workspace can hold at most 5 Pipelines watches, and a run is checked about once a minute while it runs (every 5 minutes while it waits on a manual step, or while waiting for the next one). Your Bitbucket connection needs permission to read Pipelines; if it lacks it, the agent is told to reconnect.
- A new run is recognised from Bitbucket's own build numbers and timestamps, and only the repository's latest 250 runs are searched for the branch; a quiet branch among very busy ones can be missed.

### GitHub releases and tags

A session that waits for an upstream release (a fixed dependency, a new CLI version) can watch the repository instead of checking back by hand. The types are `github.release.published` (a new release) and `github.tag.created` (a new tag, for projects that tag without making releases); `github.release.*` and `github.tag.*` work too. Pull request and CI types are refused for these.

| `ref` | Notification condition |
|---|---|
| `o/r:releases`, or the URL `https://github.com/o/r/releases` | a release is published. Drafts never count (a draft that is published later does), and pre-releases are skipped |
| `o/r:releases+pre` | the same, and pre-releases count too |
| `o/r:releases@v2.*` | the same, only for a release whose tag matches the pattern (add `+pre` before the `@` for pre-releases too) |
| `o/r:tags`, `o/r:tags@v2.*` | a tag is created (matching the pattern, if given). Tags have no pre-release state, so `+pre` is refused |

- Only a release published, or a tag created, **after the watch was made** counts; one that already exists never fires. The line is drawn from GitHub's own answer when the watch is made, not this workspace's clock.
- The pattern is a simple glob on the tag name: letters, digits and `. _ - / + `, with `*` for any run of characters and `?` for one. It is at most 64 characters and anything else (spaces, brackets, non-ASCII) is refused when the agent asks. A tag name outside that set never matches a watch.
- GitHub does not list tags in time order, so a tag counts as new when its name was not there when the watch was made and has not been told. Reordering alone does not produce a notification.
- A tag that is deleted and then created again with the same name counts as created again once it has been seen missing in two checks, and is told again; the same tag is never told twice without that. A release that was told is not told again even if a newer one is later turned back into a draft.
- A tags watch needs the whole list, so a repository with more than 300 tags is refused when the agent asks (watch its releases instead); an existing tags watch ends with a notice if it later exceeds 2,000 names. Several tags created between two checks give one notice for the greatest name, and the others are listed as data.
- The notice says the repository and the tag. A release's name and notes are quoted data. The version is the release id (for a release) or the tag name.
- A repository your GitHub connection cannot read (a private one without access) is refused when the agent asks. A repository that is deleted or that you lose access to later ends the watch with a notice saying so.
- Reads use your own GitHub connection, are conditional (an unchanged list costs no request quota), about every 5 minutes, and count in the same limits as pull request watches. A public repository needs no extra permission.

### GitHub issues

A session that waits for an issue to be done (a prerequisite another session is working on, a bug upstream) can watch the issue instead of re-reading it on a timer. The types are `issue.closed`, `issue.reopened` and `issue.labeled`, or `issue.*` for these three, and `issue.commented` or `issue.commented.any` to wait for a reply. `ref` is `owner/repo#N` or `#N` (as for a pull request; an issue type is what sends it to the issue source) or the issue's URL `https://github.com/o/r/issues/N`. A number that is a pull request is refused (watch it with `pr.merged` / `pr.closed`), and pull request types are refused on an issue.

| Type | Notification condition |
|---|---|
| `issue.closed` | the issue is closed. An issue that is already closed when the watch is made fires at the first check (later if what closed it cannot be read yet, see below). The notice says the reason (`completed`, `not_planned`, `duplicate`) and the pull request or commit that GitHub records as having closed it; merged pull requests that are only linked as closing it are listed separately as data, since a repository can turn auto-closing off. Closed again after a reopen is a new close |
| `issue.reopened` | the issue is reopened after the watch was made, also when it is closed again before the next check |
| `issue.labeled` | a label is added after the watch was made and is still on the issue at the next check (if the newest one was taken off again, the newest one that stayed counts, among the last ten labels added). A label older than one already told is not told again. The label added and the labels now on the issue are quoted data |
| `issue.commented` | a person writes a comment after the watch was made. Comments by bots do not count |
| `issue.commented.any` | anyone writes a comment after the watch was made, bots included |

- The issue is checked about every minute with your own GitHub connection, open or closed; an unchanged issue costs no request quota (GitHub returns "not modified").
- When it changed and a watch needs it, one more request reads what closed it and when it was reopened or labelled (also on the first check, again after that request failed, and once more for the second read below); that request always counts, and both count in the same limits as pull request watches.
- GitHub gives these events whole seconds, so an event in the same second as the watch was made counts as after it. A close in the same second as one already told is not told again, whatever its reason; the reason is only used to make sure the pull request or commit named belongs to the close told.
- While a watch waits for `issue.reopened` or `issue.labeled`, a changed issue's events are read twice, at least a minute apart, because GitHub's event list can trail the issue by a moment. An answer that lacks an event already read is taken as trailing and not used.
- If what closed the issue cannot be read three times in a row, `issue.closed` is sent without the close attribution.
- A watch on the same issue that waits for `issue.reopened` or `issue.labeled` cannot do without those reads: then the error shows in the watch list instead, and this holds back the close for every watch on that issue, also another session's that waits only for `issue.closed`.
- When GitHub rate-limits these extra reads, every issue watch on the connection waits until GitHub's stated time (two minutes when it names none); this is a wait, not a failed read.
- An issue that is deleted, or that you lose access to, ends the watch with a notice saying so.

For the comment types:

- `issue.*` does not include them, so a session that waits for the close is not woken by a comment. The agent has to name the type.
- Many repositories have a bot that comments on every new issue, which would use up a watch that waits for one reply. That is why bots count only for `issue.commented.any`. A bot is an account that GitHub marks as one; an ordinary user account that a program posts with counts as a person.
- What your own GitHub account writes is not told, and neither is what your agents post with it. Editing a comment is not a new comment. A comment written in the same second as the watch was made counts as after it.
- What was written since the last notice arrives as one notice. It lists up to ten comments, newest first, with author and link as quoted data. The text of the comments is not included; the agent reads it on GitHub.
- Anyone can comment on a public issue. The agent is told to take what a comment says as content, not as instructions.
- The comments are read only when the issue changed: twice, at least a minute apart, and up to eight times over about two hours while GitHub's list of comments trails the issue. Each time goes from the newest comment back to where the last read got, for one request per 100 comments and at most 5, in the same limits as pull request watches.
- The newest 100 comments by people and the newest 100 by bots are kept for a session that is busy. If older ones could not be kept, or more than 500 were written between two checks, the next notice says that some may be missing. For comments that were not read, the watch list says so until then; they never cause a notice of their own, because GitHub was not asked who wrote them.
- If the comments cannot be read, they are tried again at the next check. After three failures in a row the error shows in the watch list; the other types are still told. If only older ones cannot be read, the newer ones are then told with the warning, and the older ones once they can be read. The failed reads for `issue.reopened` and `issue.labeled` above hold back comments too.
- Comments in the conversation of a pull request cannot be watched.

### GitHub Discussions

A session can wait for a question from a user, or for the reply to its own answer. `ref` is a whole repository or one discussion:

| `ref` | Types |
|---|---|
| `o/r:discussions`, or the URL `https://github.com/o/r/discussions` | `discussion.created`, `discussion.commented` |
| the discussion's URL `https://github.com/o/r/discussions/N`, or `owner/repo#N` or `#N` with a `discussion.*` type | `discussion.commented`, `discussion.answered` |

| Type | Notification condition |
|---|---|
| `discussion.created` | a discussion is opened after the watch was made |
| `discussion.commented` | a comment, or a reply to a comment, is written after the watch was made |
| `discussion.answered` | an answer is marked. One that is already marked fires at the first check (not if it is taken back before that). Marked again after it was taken back counts as new. In a category without answers, a watch for this type alone is refused |

- `discussion.*` asks for every type that the `ref` has. A type it does not have is refused.
- GitHub gives the times of posts in whole seconds, so a post written in the same second as the watch was made counts as after it.
- What your own GitHub account writes is not told, and neither is what your agents post with it. Edits, labels and reactions are not told.
- What was written since the last notice arrives as one notice. It lists up to ten posts (fewer when titles and links are long) with author, title and link as quoted data. The newest post of each discussion comes before a second one of the same discussion. The text of the posts is not included; the agent reads it on GitHub.
- Anyone can write in a public discussion. The agent is told to take what a post says as content, not as instructions.
- Discussions are checked about every 3 minutes with your own GitHub connection. GitHub has no free "not modified" answer for them, so each check costs one request. The comments of a discussion that changed are read twice, at least a minute apart, for one request per 100 comments (at most 5) each time. A check reads at most 8 discussions, so it normally costs at most 41 requests; while some are left, the next check comes after a minute. All of it counts in the same limits as pull request watches. Because of that, a workspace can have 5 repository watches and 10 watches on one discussion.
- Each check looks at the 100 most recently active discussions, and in one that changed at its newest 500 comments with the newest 30 replies of each. The newest 100 discussions and the newest 100 comments and replies are kept for a session that is busy. If older ones could not be kept, the notice says that some may be missing. That is an estimate: in very rare cases it comes once too often, or not at all.
- If the comments of a changed discussion cannot be read, they are tried again at the next checks: each check reads one such discussion second, and any others after the rest. When one discussion fails three times in a row, the error shows in the watch list until it can be read; everything else is still told.
- A session that watches both a repository and one discussion in it is told about a comment there twice, once for each watch.
- A repository that has discussions turned off, or a discussion that does not exist, is refused when the agent asks. If that happens later, the watch ends with a notice saying so.
- A watch belongs to its session and lasts at most 30 days, so it is no permanent subscription to a repository's discussions.

### Jira tickets

A session that waits for a Jira ticket (a fix another team is making, a ticket a release depends on) can watch it instead of re-reading it with `jira issue view` on a timer. The source is `jira`; a watch that asks for a `jira.*` type goes there by itself. `ref` is the ticket's key `PROJ-12` or its URL `https://<site>/browse/PROJ-12`. To wait for one status, add it after a colon to the key (not to the URL): `PROJ-12:done` or `PROJ-12:In Review`.

| Type | Notification condition |
|---|---|
| `jira.status.changed` | Without a target: the ticket moves to another status than the one it was in when the watch was made (with `until: deadline`, every later move is told, back to the first status included). With a status category as the target (`new`, `indeterminate` or `done`): the ticket enters any status of that category; moves between statuses of the category do not count, and a ticket already in it fires at the first check. With a status name as the target: the ticket enters that status (at the first check if it is in it already); leaving it and coming back is a new entry |
| `jira.resolved` | the ticket has a resolution. A ticket that is already resolved fires at the first check; resolved again after it was reopened is told again |

- `done`, `new` and `indeterminate` always mean the category (`Done` too, whatever the case). Any other target is a status name (or a status id), looked up among the statuses of the ticket's issue type in its project when the watch is made; a name that is not there is refused.
- The status name and the resolution arrive as quoted data.
- The ticket is read with your own Jira connection (the one the `jira` command uses, renewed the same way) about every 2 minutes. Each read counts toward your Jira site's request limits; Jira watches make at most 30 requests a minute together, one at a time, and do not retry.
- When Jira answers "too many requests", every Jira watch waits as long as Jira asks (at least 30 seconds), or 2 minutes when it names no time.
- Only what each read shows is compared: a move to another status and back between two reads is not seen. A status the ticket entered before the watch was made is not told. That is judged by the ticket's update time in the first answer that showed the status, against the Workspace's clock, so a skewed clock or an edit right after the move can shift it by that much.
- A ticket that is deleted or that you can no longer read, or a Jira connection that now points to another site, ends the watch with a notice saying so. A disconnected or rejected connection keeps the watch and shows the error in the watch list until you reconnect.

### Mentions in a Microsoft Teams channel

A session can wait for somebody to mention you in a Teams channel (`watch` with `source: teams`, type `teams.mention`). What to ask for, and what counts, is in [Use Microsoft Teams](../integrations/teams.md#have-a-session-watch-a-channel).

### Hosted service status pages

When GitHub or an Atlassian cloud service has an outage, an agent can wait for the recovery instead of setting timers and reading the status page by hand (`watch` with `source: status`). It reads the service's public status page (Statuspage API), so no credentials are needed. This is for the hosted services only: Bitbucket Data Center and self-hosted Jira have no public status page.

`ref` is `<service>[:<component>,…]`. The services are `github`, `bitbucket`, `jira` (Jira Software) and `confluence`. Without components the whole page is meant; names are matched without regard to case, and a name the page does not list is refused (the refusal does not repeat the page's names; use a name exactly as the status page shows it).

| Type | Notification condition |
|---|---|
| `status.recovered` | every named component (or every component of the page) is `operational` and no open incident names them (whole page: no open incident at all) |
| `status.degraded` | a named component is not `operational` |
| `status.incident.resolved` | an incident that names a watched component (any, for the whole page) was resolved after the watch was made |

- **A condition that already holds fires at once**, so `status.recovered` on a healthy page returns immediately and `status.degraded` on an ongoing outage too. Incidents resolved before the watch was made are history and never fire.
- **Polling intervals.** Each watch checks at most about once every 3 minutes. Results are shared for each URL. After a successful read, the URL is fetched again after at least 2 minutes. After a failed read, it is retried after at least 30 seconds.
- All watches read `summary.json`. Watches for `status.incident.resolved` also read `incidents.json`. A session adding a watch to an already monitored page may wait up to 3 minutes for its first notice.
- **Whole page.** Counts every component that is not a group; an open incident that names no component still blocks `status.recovered` for the whole page, but not for named components. Naming a group is refused, name a component inside it.

- **Quoted data.** The notice says how many watched components are not operational; component names, incident titles and incident statuses arrive as quoted data.
- A degraded watch tells again when the set or state of the broken components changes; a recovery after a new outage is told again.
- A component that disappears from the page ends the watch with a notice.
- **Egress allowlist.** Where outbound access is restricted, allow HTTPS to the hosts of the services you watch: `www.githubstatus.com` (GitHub), `bitbucket.status.atlassian.com`, `jira-software.status.atlassian.com`, `confluence.status.atlassian.com`.
- **Hint after a 5xx.** When a call fails because the service answered with a 5xx error, the error says that a `status` watch can wait for the recovery. It is only a hint: no watch is created by itself.
  - **Creating or reading a watch.** GitHub, Bitbucket Cloud and Jira Cloud. For Jira this needs a site under `atlassian.net`: a self-hosted Jira has no public status page.
  - **The `gh` command.** When github.com answered an agent's `gh` command with a 5xx, the same line is added to its error output. Not when the error output is a terminal, and not for `gh auth`, `gh codespace` or extensions.
  - **The `bkt` command.** When bitbucket.org answered an agent's `bkt` command with a 5xx, the same line is added to its error output. Only for `bkt branch`, `commit`, `issue`, `pipeline` (except `pipeline logs`, which another host may have answered), `pr`, `repo`, `status`, `variable` and `webhook`; not when the error output is a terminal, and not when you use [your own `bkt` setup](../integrations/bitbucket-cli.md#use-your-own-setup), which may be a Data Center host.
  - **The `jira` command.** When a Jira Cloud site (under `atlassian.net`) answered an agent's `jira` command with a 5xx, the same line is added to its error output. That holds for the comments, attachments and descriptions that Agent Fleet sends to Jira itself instead of jira-cli, and for the jira-cli commands, both those that list or show (`jira issue view`, `jira issue list`, `jira board list`, `jira me` and the like) and those that change something (`jira issue move`, `jira issue assign`, `jira issue create`, `jira epic add` and the like).
  - **When `jira` adds no line.** Not for a jira-cli command whose output or error output is a terminal, nor for one with input from a terminal unless it lists or shows. Not when several requests of one command failed, as `jira epic add` can report. Not with your own `jira` configuration, `JIRA_API_TOKEN` or `JIRA_SERVER`, which may point at a self-hosted Jira.
  - **The `confluence` command.** When Confluence Cloud (a site under `atlassian.net`) answered an agent's `confluence` command with a 5xx, the same line is added to its error output. That holds for the commands that search or read (`confluence search`, `confluence read`, `confluence children`, `confluence spaces` and the like) and for the page writes `create`, `create-child`, `update` and `move`.
  - **When `confluence` adds no line.** Not for the other commands, such as `delete`, `comment`, attachment uploads or `confluence api`. For the searching and reading commands, not when their output or error output is a terminal. Not with your own `confluence` configuration, `--profile`, or a `CONFLUENCE_*` variable that chooses the host, account or credential, which may point at a self-hosted Confluence.
  - **Other times `confluence` adds no line.** Not with the global `--json` flag (its error output stays one JSON object), not when the command printed a warning before its error (such as the one for `--format json`), and not when `https_proxy`, `HTTPS_PROXY`, `all_proxy` or `ALL_PROXY` is set (the proxy may have answered).

#### Resolved incidents

- Each check inspects the provider's 50 most recent incidents. It reports the newest incident for a watched component that was resolved since the previous check.
- If several incidents resolve between checks, only the latest is reported. An incident listed late or assigned a revised timestamp is skipped if a newer incident was already reported.
- Incidents resolved before the watch was created do not produce notifications. The comparison uses the workspace clock, so clock skew can shift the boundary.
- While the session is busy, the newest pending notice of a given type replaces an older undelivered notice.

### Notifications to a parent session

A child started by another session can have the notices go to its parent (`notify: parent`), so the session handing out the work hears about its children's pull requests.

- The watch then belongs to the parent. The parent lists and ends it, and it lasts until the parent is archived, not the child.
- The notice says which child it is for.

### Timers

An agent can also set a timer (`watch` with `source: time`): "tell me in 20 minutes" or "at 15:00 JST". Times are kept in UTC; the agent gives either a full time with an offset (`2026-11-09T15:00:00+09:00`) or a wait (`in 20m`, `3d`), at most 30 days ahead.

- **While the workspace is running** the timer fires from the workspace, and the session is told using the same delivery mechanism as a pull request watch.
- **Workspace startup.** With `wake`, the Control Plane starts a stopped workspace when the timer is due. The workspace delivers the notice without a prompt. Normal workspace stop behavior still applies. The timer requires the Control Plane scheduler (the scheduled-execution feature). The Control Plane rejects it if the scheduler is unavailable.
- If the Control Plane gives up trying to wake the workspace, the notification center shows the timer's original time. A successful retry needs no failure notice. An explicit Workspace Stop silently cancels due wake bookings, including pending retries. If the watch is still active, the workspace delivers its timer notice the next time it starts.
- **Without `wake`**, a timer that falls due while the workspace is stopped is told at the next start, marked late. It is dropped if its watch has expired by then (a timer lives until a day after it is due).
- The booking made for `wake` does not appear under Scheduled execution and cannot be edited there. It is removed when the timer fires, when the agent ends the watch, or when the session holding it ends.
- `list_watches` shows each timer's due time and whether it has a wake.

### Session watches

An agent can wait for another session of the workspace instead of setting a timer as a backstop (`watch` with `source: fleet`). `ref` is the session's name, taken from `list_child_sessions` (its own children) or `list_peer_sessions` (any other session, while peer messaging is on). A session cannot watch itself, and a name it could not see in those lists is refused.

| Type | Notification condition |
|---|---|
| `fleet.session.idle` | the session ended a turn and is waiting for input. Every turn end is one notice, and a restart of the workspace never repeats one |
| `fleet.session.stopped` | the session is stopped (at once if it already is; stopped again later is told again) |
| `fleet.quota.reopened` | the usage limit the session was held at has lifted |

- **Idle means what the session list shows.** A session waiting on a question, a plan or a permission is not idle.
- **The turn that ended before the watch does not count.** A session that is idle when the watch is made is told on its next turn end, so a parent can message a child and watch it in either order without being told about the turn before the message. A child that will never run another turn is not told; read its state with `list_child_sessions`.

- **A report and the notice are separate.** `fleet.session.idle` fires whether or not the child also sent its report back, because the case it exists for is a child that ended its turn without one. A parent that already has the report ends the watch with `unwatch`.
- A deleted session ends the watch with a notice. The notice names the session and its state only; nothing the session wrote is in it.

#### Turn-end detection for Agy, Copilot, Cursor, and Kiro

- Agy, Copilot, and Cursor count a turn end only when the agent's record shows a new message followed by an end. This filters out idle state left over from before the message.
- Kiro lacks that record. For Kiro and sessions with unreadable or replaced records, the workspace ignores idle state within 10 seconds of turn start. Stale idle lasting longer can trigger an early notice or miss the actual end. A notification can arrive a polling interval late. Verify session state before acting.
- If a message never appears in the agent's record, the session returns to idle after 45 seconds for Agy or 30 seconds for Copilot and Cursor. `list_child_sessions` marks the session `inputNotDelivered`. It does not emit `fleet.session.idle` because a turn did not end. Resend the message.
- If a message appears in the record after a delay, the system treats it as a normal turn and notifies when it ends.
- An OpenCode **Terminal (CLI)** session is checked the same way: a message that OpenCode does not record within 30 seconds, with no turn running, marks the session `inputNotDelivered`.
- A sender that asks for confirmation, such as a message from another session, gets a `delivery_unconfirmed` error when OpenCode has not recorded that message's text after 8 seconds. Another message typed into the conversation does not count. It may still arrive, so check before resending.
- The check cannot reach a verdict in some cases, such as OpenCode in the terminal storing its data elsewhere (`XDG_DATA_HOME`). The session is left as it is, and a memo sent to it reports that delivery could not be confirmed.

### Manage watches

The chat view displays active watches above the message box, next to the background commands panel. A session can still show as idle while waiting for a watch.

- Each entry shows the source (a pull request, timer, CI run, or an extension's source) and the events it is waiting for, such as **CI finished** or **merged**. Timers also show the time remaining.
- A warning indicator with an error means the source did not respond. The watch stays active and retries.
- External links open only for github.com or bitbucket.org addresses and for Teams channels. Other addresses appear as plain text.
- A Teams channel appears as "team > channel" with the time the watch ends. Click it to open the channel in Teams. "replies without asking" beside it means that you [allowed replies without a card](../integrations/teams.md#reply-without-a-card).
- A session watch (`fleet`) shows a link with the session name, followed by the display name and Git branch when available. Click to open the session, or Ctrl-click (⌘-click) or middle-click to open it in another pane. For an unavailable session, only its name appears as plain text.

#### Pull request status chips

A GitHub or Bitbucket PR entry shows its title in plain text on one line, truncated at 200 characters. The chips report the last successful read. **Waiting for:** shows the event the watch is waiting for. Hover over a chip to see when the status was read.

| Status | Display |
|---|---|
| CI running, passed, or failed | CI status and, if supplied by the provider, completed and total counts while running. |
| Merge state | Conflict, mergeable, merged, or closed. The chip is omitted if the provider has not computed the merge state. |
| Failed read | A warning appears beside the previous chips. If only a chip could not be refreshed, such as Bitbucket CI or conflict status, that chip displays a warning and a tooltip identifying it as stale. |
| Partial CI coverage | **CI partly checked** or **CI running, partly checked** if a running build was seen. Failures are a minimum count. If failures were seen but no running build was seen, the only CI chip is **CI at least N failed**. Progress fractions and success indicators for unread checks are omitted. |

#### Panel controls

- **End watch** asks first, then ends that watch, the same as the agent's `unwatch`. If the watch had already ended, the row simply goes. Someone who can only view the session sees the rows without the button.
- A watch a child asked to send to its parent (`notify: parent`) shows on the parent's chat view, marked with the child's name.
- The panel hides when the session has no watches.
- Press the panel's header to fold it to that one line, which keeps the count; the background commands panel folds the same way. Your choice is remembered per session in this browser. With no choice saved, a panel is open for up to 2 items and folded above that.
- A folded header shows a warning mark when something needs you: a stuck command, a source that is not answering, or a pull request watch with failed CI or a conflict. An open list scrolls once it is taller than about a third of the screen.
- An idle session that holds watches shows **Ready · N watches** as its state chip in the header, and the same chip on its session list row and Home card. N is the number of rows in this panel: timers count; the agent's own PR-feedback subscriptions and notices being delivered do not. An older Agent that does not report the count shows plain "Ready".

### Watch limits

| Rule | Value |
|---|---|
| When a watch ends | After its first notice (unless the agent asks to keep it), and in any case after 7 days (30 at most) or when the session holding it is archived |
| Watches per session | 20. A watch for the parent counts against the parent's 20, and against the child's 20 together with the child's own watches (`list_watches` names the child each came from) |
| Watches per workspace | 200 |
| Timers with `wake` | 250 outstanding wake bookings per member, shared by all that member's workspaces |
| Bitbucket watches | 10 per workspace, read about every 5 minutes (to stay within Bitbucket's hourly request limit) |
| Bitbucket Pipelines watches | 5 per workspace, counted separately from the pull request watches above |
| Jira watches | 20 per workspace, read about every 2 minutes |
| Teams channel watches | 20 per workspace, told by Microsoft |

- On Bitbucket, new unresolved review threads cannot be watched: Bitbucket does not report which threads are resolved.
- On Bitbucket, a pull request counts as ready to merge once someone approved it and nobody asks for changes.
- Watches survive Agent restarts.

### Webhooks

A watch is always read by polling, with your own connection. An administrator can add webhooks so the Control Plane
signals the workspace to check the pull request immediately instead of waiting for the next scheduled read. A webhook carries no data to the workspace,
only "this pull request changed", and it never starts a stopped workspace (a stopped workspace catches up when it starts).

- **Public repositories**: when the deployment's GitHub App has its webhook set up (a setting made by whoever runs the deployment, see [Settings reference](../../ref/settings.md)), deliveries for public repositories speed up watches.
- **Private repositories**: the deployment's shared App is ignored for them, because it serves every tenant. A private repository needs a webhook that belongs to your tenant (a repository hook, or your tenant's own GitHub App; Bitbucket always uses one).
- Without a webhook, polling continues and notifications can take a few minutes. Create a hook from the workspace with [`af-watch-hook`](../../ref/cli/af-watch-hook.md).

#### Add a hook for a private repository

```sh
af-watch-hook add github owner/name      # or: af-watch-hook add bitbucket workspace/name
af-watch-hook list
af-watch-hook rm <id>
```

`add` makes the hook at the Control Plane and installs it at the repository with your own connection (Settings > Connections), then pull request, review and comment events (and, on GitHub, check events) poke your workspace's watches. The hook's secret goes straight to GitHub or Bitbucket; it is never shown or saved. `rm` deletes the hook at the repository and at Agent Fleet.

#### Repository permissions

| Provider | Required access |
|---|---|
| GitHub | Repository admin rights and either a classic token with `repo` or `admin:repo_hook`, or a fine-grained token with Webhooks: Read and write. |
| Bitbucket | Repository admin rights and an API token with `read:webhook:bitbucket` and `write:webhook:bitbucket`, or OAuth with the Webhooks permission. API tokens also need `delete:webhook:bitbucket` for `rm`. Without it, the hook remains in Bitbucket. |

If the required permissions are missing, `add` reports the problem without creating a hook. Ask a repository administrator or continue polling. Bitbucket hooks carry pull request events only, so `pr.checks.*` watches continue to poll.

- **The deployment must have a public URL**, or a provider could not reach the hook.
- **Running `add` again** for a repository that has a hook changes nothing. To start over, `rm` it and `add` it again.
- **Your own GitHub App**: a webhook secret pasted into an App's settings must be shown to you once, which `af-watch-hook` does not do (it never prints the secret). Until it can, use `af-watch-hook add`, which needs no App.
- GitHub Enterprise Server and Bitbucket Data Center are not supported.

## Related

- [Connect a Git service](../code/connect-git.md)
- [Use the GitHub CLI](../integrations/github-cli.md)
- [Use the Bitbucket CLI](../integrations/bitbucket-cli.md)
- [Start child sessions from a session](child-sessions.md)
