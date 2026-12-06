---
audience: "anyone who wants to start work from a Jira issue or a GitHub issue"
source_of_truth: "the Console's Settings > \"Issue tracker\" and the Issue tracker view's \"Saved queries\""
---

# Connect an issue tracker

English | [日本語](issue-tracker.ja.md)

Connect Jira and save a query so the **Issue tracker** view in the left pane lists your issues and pull requests, ready to start a session directly from any item. The same connection also lets agents run the `jira` and `confluence` CLIs.

Agent Fleet fetches the list directly; agents never read the list themselves.

| Source | Where to connect |
|---|---|
| Jira | **⚙ Settings** → "**Issue tracker**" |
| GitHub issues and pull requests | Reuses the GitHub connection in **⚙ Settings** → "**Git hosting**". |
| Bitbucket pull requests | Reuses the Bitbucket connection in **⚙ Settings** → "**Git hosting**". |

## Connect Jira

Open **⚙ Settings → "Issue tracker"**. If the workspace is stopped, select "**Start workspace**" first (connection credentials are stored inside the workspace).

![The "Issue tracker" tab of Settings. The Jira card, not yet connected, has the buttons "Connect with OAuth" and "Use an API token"](../../assets/tracker-settings-en-light.webp)

Two connection methods are available:

| Button | Action |
|---|---|
| Connect with OAuth | Opens an Atlassian approval page in another tab. Once approved, the card turns **Connected**. |
| Use an API token | Enter your site URL (`https://….atlassian.net`), Atlassian account email, and API token, then select "**Connect**". |

- Create the API token in your Atlassian account settings using "Create API token". Tokens created with "Create API token with scopes" are rejected ("Jira rejected the credentials"); Agent Fleet connects to the site URL, which only accepts classic tokens.
- If "**Connect with OAuth**" is disabled, the tenant has no Jira OAuth app registered. Ask a tenant administrator to register one or connect with an API token.
- If one approval covers multiple sites, select the target site under "**Site**" on the card.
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

### Tips for GitHub queries

- `assignee:@me` alone returns no pull requests because GitHub does not assign pull request authors automatically.
- Always include a type (`is:issue` or `is:pull-request`); some accounts reject queries without one.
- The default `involves:@me` matches items you authored, are assigned to, were mentioned in, or commented on. **Reviews requested of you are excluded**, so add `is:open review-requested:@me` as a second query. Items matching both are deduplicated into one entry.

### Choose the branch name

"**Branch name template**" in "Saved queries" sets the branch name pattern for sessions started from an item.

- Blank defaults to `{prefix}{ref}-{slug}` (for example, `feature/45-empty-list` or `fix/PROJ-123`).
- Available placeholders are `{ref}`, `{num}`, `{key}`, `{project}`, `{type}`, `{prefix}`, and `{slug}`. A live example appears below the field.
- Repository-specific conventions (such as git-flow) take precedence.

## Start a session from the list

See [Start from an issue or a ticket](../sessions/from-issues.md) for how to read the list and start a session from an item. The initial prompt includes the issue key, title, and URL, and the agent reads the description and comments using `jira`, `gh`, or `bkt`.

## Troubleshooting

### The list is empty

- Verify that you saved a query. Nothing is fetched until a query is saved.
- If an entry shows "Couldn't fetch …", check the query syntax. Rejected GitHub queries display the reason inline.

### "Connect with OAuth" never turns Connected

- Confirm that you approved the request on the Atlassian page in the other tab. After about 5 minutes without completion, the card displays "Couldn't confirm the authorization. Please try again."
- The connection completes only in the Console of the member who pressed the button. If the Console is signed in as another user or the Console session has expired, nothing is saved; sign in as yourself and reconnect.

## Related

- [Use Jira](jira.md): work with Jira issues using agents
- [Use Confluence](confluence.md): work with Confluence pages using agents
- [Start from an issue or a ticket](../sessions/from-issues.md): reading the list and starting a session from an item
