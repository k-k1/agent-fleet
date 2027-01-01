---
audience: "anyone who wants to start work from a Jira issue or a GitHub issue"
source_of_truth: "the Console's Settings > Connections > \"Jira / Confluence\" and the Issue tracker view's \"Saved queries\""
---

# Connect an issue tracker

English | [日本語](issue-tracker.ja.md)

Connect Jira and save a query so the **Issue tracker** view in the left pane lists your issues and pull requests, ready to start a session directly from any item. The same connection also lets agents run the `jira` and `confluence` CLIs.

Agent Fleet fetches the list directly; agents never read the list themselves.

| Source | Where to connect |
|---|---|
| Jira | **⚙ Settings** → Connections → "**Jira / Confluence**" |
| GitHub issues and pull requests | Reuses the GitHub connection in **⚙ Settings** → Connections → "**GitHub**". |
| Bitbucket pull requests | Reuses the Bitbucket connection in **⚙ Settings** → Connections → "**Bitbucket**". |
| GitLab issues and merge requests, Gitea / Forgejo issues and pull requests | Reuses each server's connection in **⚙ Settings** → Connections → "**GitLab / Gitea / Forgejo**" ([Connect GitLab, Gitea or Forgejo](../code/connect-git.md#connect-gitlab-gitea-or-forgejo)). On Gitea / Forgejo the token also needs `read:issue`. |

## Connect Jira

Open **⚙ Settings → Connections → "Jira / Confluence"**. If the workspace is stopped, select "**Start workspace**" first (connection credentials are stored inside the workspace).

![The Jira / Confluence page of Settings. Jira is not connected yet, and "Ways to connect" has the buttons "Connect with OAuth" and "Use an API token"](../../assets/tracker-settings-en-light.webp)

Two connection methods are available:

| Button | Action |
|---|---|
| Connect with OAuth | Opens an Atlassian approval page in another tab. Once approved, the card turns **Connected**. |
| Use an API token | Enter your site URL (`https://….atlassian.net`), Atlassian account email, and API token, then select "**Connect**". |

- Create the API token in your Atlassian account settings using "Create API token". Tokens created with "Create API token with scopes" are rejected ("Jira rejected the credentials"); Agent Fleet connects to the site URL, which only accepts classic tokens.
- If "**Connect with OAuth**" is disabled, the tenant has no Jira OAuth app registered. Ask a tenant administrator to register one or connect with an API token.
- If one approval covers multiple sites, select the target site under "**Site**" in "**Settings of this connection**".
- To disconnect, select "**Disconnect**" on the card. Stored credentials are removed from the workspace.

### When the card shows a warning

With an OAuth connection, the card may display warnings depending on the scopes granted to the Atlassian app. Each warning clears once a tenant administrator updates the app and you **reconnect Jira**.

| Card message | Unavailable operations |
|---|---|
| Boards, sprints and epics: not available. | Board, sprint, and epic commands of `jira`, and `jira init` |
| Confluence: not available. | Every `confluence` command |
| Confluence: search works, but … | Page commands of `confluence` such as `info`, `create-child`, and `copy-tree` |

Administrator setup steps are in [Choose the OAuth apps for integrations](../../admin/access/oauth-apps.md#register-an-app-for-bitbucket-or-jira).

## Choose what the list shows

Select "**Saved queries**" in the header of the **Issue tracker** view, select "**Add a query**", and fill in the source, display name, and search query.

- **Nothing is fetched until you save a query.** The list contains only items matching your queries rather than syncing everything in bulk.
- Write search queries in the source's native syntax.

| Source | Syntax | Example |
|---|---|---|
| Jira | JQL | `assignee = currentUser() AND statusCategory != Done` |
| GitHub | GitHub search syntax | `is:open (is:issue OR is:pull-request) involves:@me` |
| Bitbucket | Picker from connected repositories, or manual query | Pick an option such as "For my review" under "What to list", then pick the repository (or the workspace for pull requests you authored). |
| GitLab, Gitea / Forgejo | Picker from connected servers, or manual query | Tick the lists you want under "What to list", such as "My issues" or "For my review". Pick the server if you connected several, and the repository for "Repo's …". |

### Tips for GitHub queries

- `assignee:@me` alone returns no pull requests because GitHub does not assign pull request authors automatically.
- Always include a type (`is:issue` or `is:pull-request`); some accounts reject queries without one.
- The default `involves:@me` matches items you authored, are assigned to, were mentioned in, or commented on. **Reviews requested of you are excluded**, so add `is:open review-requested:@me` as a second query. Items matching both are deduplicated into one entry.

### Write a GitLab or Gitea / Forgejo query yourself

Select "**Write the query myself**" to add filters the picker does not offer. A query is the server, the list, and filters after a `?`:

| Query | Lists |
|---|---|
| `gitlab.com issues?scope=assigned_to_me&labels=bug` | GitLab issues labelled `bug` and assigned to you |
| `gitlab.com/acme/web merge_requests?target_branch=main` | Open merge requests of one project into `main` |
| `git.example.com pulls?review_requested=true` | Gitea / Forgejo pull requests waiting for your review |
| `git.example.com/acme/web issues?labels=bug&assigned_by=@me` | Your open issues labelled `bug` in one repository |

- Filters have the names the server's own API uses. A filter Agent Fleet does not know is refused with the list of the ones you can use.
- Only open items are listed unless you set `state` (`state=all` or `state=closed`, and `state=merged` for GitLab merge requests).
- Across a whole GitLab server, only items you created are listed unless you add `scope=assigned_to_me` or `scope=all`. GitLab.com refuses `scope=all` for issues (merge requests are fine): name a project instead.
- Label and milestone names on Gitea / Forgejo are case-sensitive.
- If a repository was renamed or moved, save the query again with its new path.
- `@me` is your account name when you connected. If you rename your account on the server, connect it again.

### Choose the branch name

"**Branch name template**" in "Saved queries" sets the branch name pattern for sessions started from an item.

- Blank defaults to `{prefix}{ref}-{slug}` (for example, `feature/45-empty-list` or `fix/PROJ-123`).
- Available placeholders are `{ref}`, `{num}`, `{key}`, `{project}`, `{type}`, `{prefix}`, and `{slug}`. A live example appears below the field.
- Repository-specific conventions (such as git-flow) take precedence.

## Start a session from the list

A GitLab or Gitea / Forgejo item can start a session once you have cloned its repository into the workspace ([Items from GitLab, Gitea or Forgejo](../sessions/from-issues.md#items-from-gitlab-gitea-or-forgejo)).

See [Start from an issue or a ticket](../sessions/from-issues.md) for how to read the list and start a session from an item. The initial prompt includes the issue key, title, and URL, and the agent reads the description and comments using `jira`, `gh`, `bkt`, `glab`, or `tea`.

## Troubleshooting

### The list is empty

- Verify that you saved a query. Nothing is fetched until a query is saved.
- If an entry shows "Couldn't fetch …", check the query syntax. Rejected GitHub, GitLab and Gitea / Forgejo queries display the reason inline.
- If a Gitea / Forgejo entry asks for `read:issue`, create a token with that scope and connect the server again. Pull requests need it too.

### "Connect with OAuth" never turns Connected

- Confirm that you approved the request on the Atlassian page in the other tab. After about 5 minutes without completion, the card displays "Couldn't confirm the authorization. Please try again."
- The connection completes only in the Console of the member who pressed the button. If the Console is signed in as another user or the Console session has expired, nothing is saved; sign in as yourself and reconnect.

## Related

- [Use Jira](jira.md): work with Jira issues using agents
- [Use Confluence](confluence.md): work with Confluence pages using agents
- [Start from an issue or a ticket](../sessions/from-issues.md): reading the list and starting a session from an item
