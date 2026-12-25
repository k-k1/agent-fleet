---
audience: "Anyone starting work from a Jira issue, GitHub issue, or pull request"
source_of_truth: "The Issue tracker view of the Console's left pane, and an item's detail view"
---

# Start from an issue or a ticket

English | [日本語](from-issues.ja.md)

You can start a session from any issue or pull request listed in the **Issue tracker** view of the left pane with ticket metadata prefilled. The list and detail view also show who is already working on each ticket.

## Overview

| User action | Agent action |
|---|---|
| Open an item from the list and select the repository and location | Fetches the issue body and comments via `gh`, `jira`, or `bkt` using the key and URL in the initial prompt |
| Confirm the branch name and initial prompt, then launch | Investigates the context and proposes an approach before implementing |
| Post a work report comment on the ticket when done | Links the session to tickets via its branch and pull requests |

To populate the list, save a query first ([Connect an issue tracker](../integrations/issue-tracker.md#choose-what-the-list-shows)). The list can be viewed while the workspace is stopped.

## Read the list

![The Issue tracker view of the left pane. The heading shows 45, with the last fetch time, "2 updated" and a "Find in this list" box under it; the first 12 of the 45 rows are shown (the picture is clipped, the list continues below) — GitHub and Bitbucket rows carry unread dots, CI marks, a conflict mark and comment counts](../../assets/sessions-issue-list-en-light.webp)

| Display element | Meaning |
|---|---|
| Count beside the heading | Number of open/unfinished items; the line underneath shows the last fetch timestamp. |
| Dot and bold title | Indicates updates or new comments since you last viewed the item; `"N updated"` appears below the heading. |
| CI and conflict marks | For open GitHub and Bitbucket pull requests, shows CI state (failed, running, passed) and base conflicts as of the last read (list refresh, opening PR detail, or a watch read). Bitbucket fetches at most the 10 most recently updated PRs per refresh, so some rows may show no mark until a later refresh. GitLab and Gitea / Forgejo rows carry neither mark; open the detail to see them. Independent of whether you have opened the item, PRs whose CI has not been read never display a passing mark (nothing is drawn), an incomplete CI read never overwrites a known result, and any confirmed failure is always shown. |
| State marks | Jira rows show both the work-type icon and a separate workflow-state mark. GitHub issues show **In progress** or **In review** when set, otherwise open or closed. Done items have dimmed titles. |
| Comment count | Displayed on every row except Jira's. |
| 🔗 | Opens the item in the original tracker in a new tab. |
| Round badge | Indicates another session is already working on this item; click it to open that session and avoid duplicate work. |

- Rows display only fields that vary across the query; if every item shares the same assignee or repository, that field is omitted.
- Relative update timestamps appear only on rows unchanged for 24 hours or longer.
- Seen state is stored per browser; opening an item's detail marks it as read, and items appearing for the first time carry no unread dot.
- All matching rows are listed; scroll the left pane for long lists.
- The detail of a GitLab or Gitea / Forgejo row offers **"Start this ticket"** and **"Add to auto-run"** when its repository is cloned in the workspace. See [Items from GitLab, Gitea or Forgejo](#items-from-gitlab-gitea-or-forgejo).

### Search within the list

When more than 10 rows are listed, a **"Find in this list"** box appears to filter visible items by key, title, assignee, label, or repository.

- Separate required terms with half-width or full-width spaces. For example, `login 日本語 -draft` requires both positive terms and excludes matches for `draft` from the list.
- Clear the filter with `×` or `Escape`.
- When no rows match or a query only fetched a subset of results, click **"Search the tracker for “‹query›”"** to query the tracker directly (available only while the workspace is running).
- That search runs your saved queries with your words added. It is offered when at least one enabled query can take them. After a search, the queries that could not are named as "Not searched": Bitbucket's, and GitLab or Gitea / Forgejo queries that already set `search` or `q`.
- To find a GitLab item by its number, type `#12` for an issue or `!12` for a merge request. `!12` needs a saved `merge_requests` query that names the project. Other merge request queries are named as "Not searched". On Gitea / Forgejo, `#12` finds the issue or pull request with that number, and also items whose text contains 12.

### When it refreshes

While the workspace is running, the list refreshes automatically roughly every 5 minutes, or immediately via **"Refresh"** (`⟳`) on the heading.
While stopped, the Console shows the last fetched list with a note under the heading and never starts the workspace just to refresh the list.

## Start a session from a row

Click a row to open its detail view, showing state, type, source, assignee, source repository, labels, last updated time, and **"Open the original page"**.

![The detail of GitHub issue demo/webshop#312. Below its state, assignee and labels are "Sessions already on this", "Link a session…" and "Comment the work back", and under "Start this ticket" the Repository and "Where to work" choices with a Start button](../../assets/sessions-issue-en-light.webp)

1. Under **"Start this ticket"**, pick the **"Repository"** to work in. The query's default repository or the issue's source repository is preselected (Jira issues carry no repository metadata, so verify the selection here).
2. Choose an option under **"Where to work"**.

   | Choice | Behavior |
   |---|---|
   | **"Create a new working copy (worktree)"** | Creates a dedicated worktree for this ticket. |
   | **"Work in ‹repository› directly"** | Works in the original working copy on its current branch. |
   | **"Existing working copy: ‹branch›"** | Works in the selected worktree on its current branch without creating a new branch. |

3. Press **"Start"** to open the launch dialog prefilled with agent, model, and initial prompt.
4. Review the branch name and initial prompt, then launch.

### What the first prompt contains

The initial prompt contains only the key, title, URL, and the CLI command to fetch the body and comments; the body itself is never pasted.

| Source | Command the agent uses |
|---|---|
| GitHub | `gh issue view` (`gh pr view` for a pull request) |
| Jira | `jira issue view` |
| Bitbucket | `bkt pr view` and `bkt pr comments` |
| GitLab | `glab issue view` (`glab mr view` for a merge request) |
| Gitea / Forgejo | `tea issues` (`tea pulls` for a pull request) |

The detail view does not display the body either; the agent inside the session reads it directly.

### Branch names

Starting from an issue fills the launch dialog with a generated branch name and base branch derived from naming rules.

- By default, the prefix comes from the issue's type or labels, followed by its number and title (`feature/45-empty-list`, `fix/PROJ-123`).
- In repositories with git-flow or Bitbucket branch rules, those prefixes and base branches are applied, and the dialog displays which rule chose the base.
- If `origin` has `develop` without git-flow configured, the dialog suggests **"Initialize Git Flow…"** ([Initialize Git Flow](../code/git-flow.md)).
- Names outside the rules show a warning only and remain usable.
- Customize the template via "Branch name template" under Saved queries ([Choose the branch name](../integrations/issue-tracker.md#choose-the-branch-name)). Repository rules and your personal template take precedence over any team default set by a tenant administrator.

Agents follow the same rules via the `branch_name` af tool, so branch-creating skills produce the same branch names as the dialog.

### Items from GitLab, Gitea or Forgejo

- **"Start this ticket"** appears when the workspace is running and holds a clone of the item's repository from the item's own server. Only those clones are offered under **"Repository"**; a folder of the same name cloned from elsewhere is not.
- To get the section, connect the server and clone the repository ([Connect a Git service](../code/connect-git.md), [Clone a repository](../code/clone.md)). When you have several clones of it, pick one yourself.
- Starting a review of a merge request or pull request with **"Create a new working copy (worktree)"** checks its source branch out there. When the source branch is in another repository (a fork), or the request is merged or closed, the worktree gets a new branch `mr-‹number›` or `pr-‹number›` that starts at the submitted changes. Pushing that branch does not update the merge request.
- With **"Create a new working copy (worktree)"** selected, the review button stays disabled until the server has answered with the source branch.
- A review that starts at the submitted changes needs the reference the server keeps to them (the head ref). GitLab removes it 14 days after a merge request is merged or closed; after that, start the review in an existing working copy.
- For Gitea and Forgejo, the URL of `origin` has to name the item's repository itself. The launch is refused when only a git `insteadOf` setting leads there, because `tea` does not read that setting.
- An existing working copy stays on the branch it is on. Nothing is fetched into it.
- The launch is refused when your local branch of the source branch's name has diverged from the server's. Rename or delete the local branch, then start again.

### Add it to auto-run instead

To send the item to a memo category instead of starting a session immediately, press **"Add to auto-run"** at the bottom of the detail view. A link to the item is saved with an optional note (without copying the body), and when auto-run is enabled for that category, the launched session receives the item as its work item ([Run memos automatically](../chat/memo-auto-run.md#add-a-work-item)).

## Report the work back

Once work has started, **"Comment the work back"** appears in the detail view.

- The draft prefills only the branch name and changed files; no summary is generated, so describe your work before posting.
- Press **"Post"** to publish the comment directly to the ticket.
- On Bitbucket pull requests, this section appears only when the connection is confirmed to have the `pullrequest:write` scope ([Bitbucket scopes](../integrations/bitbucket-cli.md#scopes)).
- It also appears in the detail of a GitLab or Gitea / Forgejo item that a session is linked to, when the connection's token may comment ([Merge requests on session rows](../code/connect-git.md#merge-requests-on-session-rows)).

## How sessions and tickets are linked

In addition to the originating ticket, sessions are linked to tickets and pull requests under these conditions:

| Condition | Linked target |
|---|---|
| A session launched a child session | The child watches the parent's ticket. |
| The agent named its branch using `branch_name` for a ticket | Links that ticket (`working on`). |
| A pull request was opened from the session's branch | Links that pull request. |
| A branch name or pull request title contains a Jira key (`PROJ-123`) | Links that issue (uppercase keys belonging to projects in the connected Jira only). |
| A GitHub pull request closes an issue | Links that issue. |
| The agent called the `link_work_item` af tool | Links the specified ticket or pull request. |
| You linked a session [by hand](#link-a-session-by-hand) | Links that item in the role you chose. |

- Linked items appear on the session row (click to open detail) and persist even if the session switches branches.
- An item's detail lists linked sessions with their link role (`started for`, `created`, `working on`, `reviewing`, `watching`).
- Archived sessions can be inspected and restored from **"Sessions already on this"**: clicking one opens a restore confirmation dialog, and approving it restores the session and opens it once it appears in the refreshed list (if only the confirmation toast appears, open the session from the list once it has refreshed; if its working folder is missing, the conversation is read-only and cannot resume). Deleted sessions are marked "Deleted".
- Pull requests merged or closed as of the last read appear dimmed at the end of the row.
- While the workspace is stopped, links are shown as of the last time it ran.

### Link a session by hand

To put a session you already have on a ticket, open the item's detail and press **"Link a session…"**. Choose the session and **"Link as"**, then press **"Link"**. The session is listed in the detail and on the item's card in the [lane view](../fleet/overview.md#see-work-items-by-lane).

| Role | Effect |
|---|---|
| `working on` | The session drives the item's card. |
| `reviewing`, `watching` | The session appears on the card as a chip and does not move it. |

- The button appears while the workspace is running and a session is left to link. Running and stopped sessions are offered; archived ones are not.
- With **Tell sessions about their PR's feedback** on, a session `working on` a pull request can be sent its failed checks and change requests, which starts a stopped session ([Session routing](../fleet/pr-feedback.md#session-routing)).
- A reference whose kind could not be read offers no button; press **"Try again"** first.

### Unlink

In an item's detail view, press **"Remove"** beside a session to unlink it without affecting the session or its work.

- The item a session was started from cannot be unlinked.
- A pull request unlinked this way will not be re-linked automatically from the session's branch.

## Opening a pull request

Opening the detail of a pull request, or of a GitLab merge request, fetches fresh status on demand, displaying draft state, conflicts, reviews, CI, `base ← head`, and diff size.

![The detail of GitHub pull request demo/webshop#315. Under "This is the pull request as it is right now" are the author, the branches (develop ← fix/order-history-sort), no conflicts, the diff, reviews and passing CI, then "Link a session…", the folded "Review this pull request" and the Merge and Open in GitHub buttons](../../assets/sessions-pr-en-light.webp)

- The top line states whether you are viewing a fresh fetch or cached data; when the workspace is stopped, cached data is shown without fetching.
- If a fetch fails, press **"Try again"**.
- Data fetched in the detail view also updates CI/conflict marks in the issue list and the PR chip on session rows.
- For a GitHub pull request, the list refresh and a watch count fewer checks than the detail view: they do not see workflows held for approval, among others. While they count fewer on the same commit, the issue list keeps the CI mark the detail view read, so a wait that is already over can stay there until you open the detail view again. A new commit, more failures than the detail view saw, or a merge or close replaces it.
- GitHub Actions workflows that wait for a maintainer's approval, as on a pull request from a fork, show on the CI row as **awaiting workflow approval**, not as failing. While the detail view found nothing pending except those held workflows, and the session list still carries that read of the same commit, a pending PR chip on the session row says **CI waiting for approval** instead of "CI running" (a failing chip stays "CI failing"). Approve them on GitHub.
- When GitHub's check data could not be read in full, the CI row says **(last read incomplete; may be out of date)**, also when the read found no check at all. The note beside a disabled Merge button carries it too when the reason it gives comes from the CI line. An incomplete read never replaces a CI line that was read in full, except to show more failures than that line has.
- When some checks fail while others are still running, the CI row says so, for example "2 of 5 failing, 1 still running".
- While CI is running or awaiting approval, an open detail view auto-refreshes for roughly 3.5 minutes, after which the CI row offers **"Check again"**.
- Read code diffs and review comments on the provider using **"Open in GitHub"** or **"Open in Bitbucket"**.

### Merge

GitHub and Bitbucket pull requests that the connection has permission to merge display a **"Merge"** button. So do GitLab merge requests and Gitea / Forgejo pull requests, opened from the list or from a session's row.

1. Press **"Merge"** to open a confirmation dialog showing the PR, `base ← head`, and available merge methods.
2. Select a merge method allowed by the repository. GitHub preselects the first available among merge commit, squash, and rebase; Bitbucket preselects the destination branch's default strategy (or the first allowed strategy if the default is disallowed). Gitea / Forgejo preselects the repository's default style.
   - GitLab shows one method: the project's, with squash if the merge request has it on. Change it on the GitLab page.
3. On Bitbucket, **"Close source branch"** also appears. The Console remembers and prioritizes the choice you confirmed last on the same device, falling back to the pull request's setting only when no saved choice exists; check its state before confirming.
4. Press **"Merge"** in the confirmation dialog to merge immediately on the tracker.

- On GitHub, GitLab and Gitea / Forgejo, only the commit shown in the detail view is merged; if the branch advanced since then, the merge aborts and refreshes the detail.
- On Bitbucket, the head is re-checked right before merging and aborted if it moved (a push immediately after that check cannot be intercepted).
- With a Bitbucket merge queue or large merge, Bitbucket may still be processing after the confirmation closes; reopen the detail later to verify completion.
- GitHub branches are not deleted after merging; Bitbucket source branches close only when **"Close source branch"** is ticked. On GitLab the merge request's own setting decides, on Gitea the repository's. Forgejo keeps the branch.
- On GitLab and Gitea / Forgejo, the detail is read again right before merging. If the target branch changed, or a check is no longer green, nothing is merged.
- If the answer to a GitLab or Gitea / Forgejo merge is lost on the way, the Console says it could not confirm the merge. Check the state shown before merging again.
- Agents can also merge a Bitbucket pull request on request using `bkt pr merge` within your connection's write scope and account permissions ([Use the Bitbucket CLI](../integrations/bitbucket-cli.md#scopes)). Unlike the UI checkbox, `bkt pr merge` closes the source branch by default; ask for `--close-source=false` to keep it.

### Start a review

**"Review this pull request"** (**"Review this merge request"** on GitLab) is collapsed by default. Expand it and press **"Start review"** to launch a review session.

- The new worktree checks out the pull request's head branch instead of cutting a new branch.
- The initial prompt requests a code review rather than an implementation plan.
- If a worktree for that branch already exists, it is preselected by default.
- A source branch this clone has not fetched yet is still listed, marked **"not in this clone yet"**.
- If the request could not be read live, the panel says why.

## Open from an issue number in the conversation

In the mirror and assistant chats, issue references written by an agent become clickable links that open the detail view.

| Syntax | Link condition |
|---|---|
| `#956` | Resolved against the session working copy's `origin` (`github.com`, `bitbucket.org`), including merged and closed items. Ranges (`#573-#598`) link both endpoints. |
| `owner/name#956` | Linked even in chats without a working copy, except Bitbucket repository slugs. |
| `PROJ-123` | Linked when the list holds an issue from that project or the key matches a project visible to your Jira connection. |
| Backtick-quoted number or key | Linked only when present in the Issue tracker list. |

- In Bitbucket working copies, `#N` links only pull requests present in the list.
- Key-shaped tokens such as `UTF-8` or `SHA-256` are not linked unless a matching Jira project exists.
- `Ctrl`/`⌘`-click or middle-click opens the original tracker directly.
- Links work even when the left pane is collapsed. Readers viewing a shared session do not see links.

Issues not in the list still open a detail view with their key and link to the original page, allowing you to start a session from there (for GitLab and Gitea / Forgejo, when the repository is cloned). While the workspace is running, the item is fetched live from its service; while stopped, the detail shows "**The workspace is stopped, so … was not asked**".

For links inside opened files, see [View documents and diagrams](../files/view.md#links-in-documents).

## Troubleshooting

### No Merge button appears

The button is shown only when the connection is verified to allow merging.

| Connection | Condition for button visibility |
|---|---|
| Classic token (GitHub device-flow) | Has `repo` scope (`public_repo` suffices for public repositories). |
| GitHub App | Installation grants `Contents: write` on the repository and GitHub confirms push permission (hidden if unavailable due to error, rate limit, or timeout). |
| Fine-grained token | Never shown because GitHub does not expose token capabilities; merge on GitHub directly. |
| Bitbucket | Connection has pull request write permission (`Pull requests: Write` for OAuth; `write:pullrequest:bitbucket` for API token), Bitbucket confirms your account can merge, and the target branch allows at least one merge strategy (hidden if any check fails). |
| GitLab | The token has the `api` scope, your account can merge into the target branch, and the project does not use merge trains. |
| Gitea / Forgejo | The token has `write:repository`, your account can merge into the target branch, and the repository allows at least one merge style. |

### The Merge button cannot be pressed

The reason is displayed on its own line above the buttons.

| Reason | Resolution |
|---|---|
| Start the workspace to merge | The tracker's credentials live inside the workspace; start it and retry. |
| Blocked: required reviews or checks are not satisfied | Complete the required reviews and checks. |
| The branch is behind its base | Update the branch from its base first. |
| Conflicts must be resolved first | Resolve merge conflicts. |
| Some checks are failing | Fix failing checks. |
| Checks are still running | Wait for checks to finish, then reopen the detail view. |
| Workflows are waiting for approval | Approve the waiting GitHub Actions workflows on GitHub, then reopen the detail view. |
| A draft cannot be merged | Mark the pull request ready for review. |
| GitHub has not decided yet / Bitbucket has not decided yet / GitLab has not decided yet | Wait briefly and reopen the detail view. |
| GitLab or Gitea / Forgejo does not say this can be merged | It has conflicts, is still being checked, or the checks of its latest commit could not be read. Reopen the detail view after a moment, or look at its page. |

On Gitea / Forgejo, missing approvals, or a required check that has not reported yet, do not disable the button. The merge is then refused with that reason and nothing is merged.

A GitLab project that rebases automatically before merging still shows "The branch is behind its base". GitLab would merge rebased commits that no pipeline has run on. Rebase the merge request first, or merge it on its GitLab page.

### The issue body is not visible

Issue bodies are intentionally omitted from both the list and detail view; the agent inside the session fetches and reads them. To read the body yourself, press **"Open the original page"**.

## Related

- [Connect an issue tracker](../integrations/issue-tracker.md): Jira setup and list queries
- [Use Jira](../integrations/jira.md): working with Jira issues from agents
- [Use the GitHub CLI](../integrations/github-cli.md): working with pull requests via `gh`
- [Work in parallel with worktrees](worktrees.md): working copies and branches
