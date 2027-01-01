---
audience: "anyone who wants agents to work with Confluence pages"
source_of_truth: "the confluence command in a session (Agent Fleet's wrapper) and the Console's Settings > Connections > \"Jira / Confluence\""
---

# Use Confluence

English | [日本語](confluence.ja.md)

Connect Jira so agents can search, read, create, and update Confluence pages with the `confluence` command over the same Atlassian connection. No separate Confluence setup or login is required.

`confluence` works in sessions of every agent kind. An OAuth token is checked on every call and renewed before expiration, so you never have to restart a session for token renewal.

## Prerequisites

Connect Jira in **⚙ Settings → Connections → "Jira / Confluence"**. See [Connect an issue tracker](issue-tracker.md#connect-jira) for the steps.

- With an API token connection, no extra setup is required.
- With an OAuth connection, the tenant's Atlassian app must include the Confluence scopes. Without them, the Jira card displays a warning.

| Jira card message | Unavailable operations |
|---|---|
| Confluence: not available. | Every `confluence` command |
| Confluence: search works, but … | Page commands such as `info`, `create-child`, and `copy-tree` (return 401) |

In either case, once a tenant administrator adds the scopes to the app and you reconnect Jira, the commands become available.

## Ask an agent

Ask in a prompt as usual.

> Find the "Release procedure" page in Confluence and sum it up

> Write this design note as a new page in the DEV space

> Add this bug to the "Known issues" section of page 123456

Agents use commands such as the following:

| Task | Example |
|---|---|
| Search pages | `confluence search "release notes"` |
| Read a page | `confluence read PAGE_ID --format markdown` |
| Look up a space | `confluence space-lookup KEY` |
| Create a page | `confluence create "Title" SPACE --content "…"` |
| Update a page | `confluence update PAGE_ID …` |

- **Actions are recorded under your account.** Agents can perform only what your Atlassian account permits.
- **Pages are read and written as Markdown.** Japanese text, emoji, tables, lists, and `code` or **bold** adjacent to Japanese text are preserved.
- **Concurrent edits are never overwritten.** If another user updated the page after it was read, the update is rejected; the agent reads the page again and reapplies the change.

## Use it yourself

It works the same way from a terminal. No `confluence init` is required.

```sh
confluence search "release notes"
confluence --help
```

## Troubleshooting

### "Reconnect Jira in Settings"

The connection has expired, was revoked, or lacks Confluence scopes. Check the Jira card in **⚙ Settings → Connections → "Jira / Confluence"** and reconnect Jira.

### "may or may not have been …"

The connection dropped after the request was sent, so it is unknown whether the write succeeded. Writes are never retried automatically; search by title or read the page before running the command again.

### Commands fail with "410", "401", or "403"

Page commands automatically switch to Atlassian's v2 API, but the following still fail:

- **With "410" (using an API Atlassian removed)**: listing comments, adding a footer comment or an inline comment with `--inline-properties`, `--inline-original-selection`, or `--inline-marker-ref`, attachments, page versions, and properties (front matter). Pass `--skip-attachments` to `export`.
- **With "401" or "403" on an OAuth connection (scopes intentionally not requested)**: `delete`, replying to a comment (`--parent`), an inline comment given only `--inline-selection`, and `comment-resolve`. An API token connection retains the token's own permissions.

When `info`, `create-child`, or similar commands return 401 and `confluence` prints a notice about newer scopes, your connection predates those scopes; see the table under [Prerequisites](#prerequisites).

### "--jq is not available"

`confluence api --jq` cannot be used with the saved connection. Pipe the output instead, such as `confluence api … | jq '…'`.

### Use Confluence Data Center

It cannot be connected from Settings. Configure it yourself using `confluence init`, `--profile`, or variables such as `CONFLUENCE_DOMAIN` and `CONFLUENCE_API_TOKEN`. `confluence` then uses your configuration instead of the saved connection.

## Related

- [Connect an issue tracker](issue-tracker.md): the Jira connection (shared with Confluence)
- [Use Jira](jira.md): Jira issues over the same connection
