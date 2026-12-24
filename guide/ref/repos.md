---
audience: "everyone"
source_of_truth: "this table (maintained by hand — there is no single provider registry in the code)"
---

# Repository providers

English | [日本語](repos.ja.md)

This page lists supported repository sources and the operations available in the Console. Each provider determines the search options in the work-item inbox and the review actions available from pull requests.

## Capabilities

✓ = supported, — = not supported or not applicable.

| Capability | GitHub | Bitbucket | GitLab / Gitea / Forgejo | Internal Git | SVN | Local |
|---|:--:|:--:|:--:|:--:|:--:|:--:|
| Connect an account from the Console | ✓ | ✓ | ✓⁹ | ✓¹ | ✓² | — |
| Sign in with OAuth | ✓³ | ✓ | — | — | — | — |
| Sign in with a token / app password | ✓ | ✓ | ✓⁹ | ✓¹ | ✓² | — |
| Tenant-registered OAuth app | ✓ | ✓ | — | — | — | — |
| Browse and pick a repository | ✓ | ✓ | ✓ | ✓ | — | — |
| Private repositories | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Clone / checkout | ✓ | ✓ | ✓ | ✓ | ✓ | ✓⁴ |
| Push with automatic credential handling | ✓ | ✓ | ✓ | ✓ | ✓ | — |
| Branches and worktrees | ✓ | ✓ | ✓ | ✓ | —⁵ | ✓ |
| Commit graph and diff | ✓ | ✓ | ✓ | ✓ | —⁵ | ✓ |
| Large files (LFS) | ✓ | ✓ | ✓ | ✓ | — | ✓ |
| Issues in the work-item inbox | ✓ | — | ✓¹⁰ | — | — | — |
| Pull requests in the work-item inbox | ✓ | ✓⁶ | ✓¹⁰ | — | — | — |
| Start a review from a pull request (its head branch checked out) | ✓ | ✓⁶ | ✓¹⁰ | — | — | — |
| Search across repositories | ✓ | —⁷ | ✓¹⁰ | — | — | — |
| Comments on work items | ✓ | ✓⁸ | ✓¹¹ | — | — | — |
| Pull request chip in the session list (state, draft, checks) | ✓ | ✓ | ✓ | — | — | — |
| Notification when the branch's pull request is merged or closed | ✓ | ✓ | ✓ | — | — | — |
| Notification when the branch's pull request is ready to merge | ✓ | ✓ | ✓ | — | — | — |
| [Pull request feedback](../user/fleet/pr-feedback.md): failed checks and change requests to the session, conflicts to the notification center | ✓ | ✓ | ✓ | — | — | — |

¹ The deployment hosts Internal Git. Credentials are derived on demand per membership and are never stored. No manual connection is required.

² SVN uses a URL and basic authentication. Explicit trust for a self-signed certificate can be configured per checkout.

³ Connecting GitHub also connects the Copilot agent. Disconnecting GitHub disconnects Copilot.

⁴ **Local** covers Git working directories used without a provider connection, including new workspace folders and repositories cloned manually. Agent Fleet does not provide push with automatic credential handling for this category.

⁵ SVN checkouts are flat working copies. The Git branch, worktree, and commit graph views do not apply. SVN repositories offer read-only **Show log** for a linear list of revisions and per-revision diffs. **Local changes** displays the results of `svn status`.

⁶ Agent Fleet retrieves Bitbucket pull requests. It does not read the Bitbucket issue tracker.

⁷ Bitbucket's search API requires a workspace in the query and usually also a repository. The Console builds the query automatically. A query without a workspace returns the same empty result as a query with no assigned items.

⁸ Posting a comment on a Bitbucket pull request requires the `pullrequest:write` scope on the OAuth app. A tenant administrator must add the scope and every member must reauthorize. Read access is available without it. The Console displays the comment button only when the connection is known to have the scope. Otherwise the integration is read-only. The inbox lists no Bitbucket issues, so comments are available only on pull requests. See [Bitbucket scopes](../user/integrations/bitbucket-cli.md#scopes).

⁹ [Connect GitLab, Gitea or Forgejo](../user/code/connect-git.md#connect-gitlab-gitea-or-forgejo) with a personal access token over HTTPS. Each connected server gets a repository picker tab.

¹⁰ A saved query lists one connected server. On Gitea / Forgejo the token needs `read:issue`, for pull requests too. An item can start a session, a review, or an auto-run memo when its repository is cloned in the workspace. See [Connect an issue tracker](../user/integrations/issue-tracker.md#choose-what-the-list-shows).

¹¹ The token needs `api` (GitLab) or `write:issue` (Gitea / Forgejo). The comment button appears only when the token is known to have it.

## Issue trackers

Jira connects separately from Git hosting providers such as GitHub and Bitbucket.

| Tracker | Work items | Write access |
|---|---|---|
| GitHub | Issues and pull requests (one query) | Comments |
| Jira | Issues | Comments |
| Bitbucket | Pull requests | Comments (requires write scope⁸) |
| GitLab, Gitea / Forgejo | Issues and merge / pull requests | Comments (requires write scope¹¹) |

> [!NOTE]
> A provider may return HTTP 404 when a work item is missing or when the connection has no permission to see it. Treating every 404 as absence can cause the inbox to omit work items.

## Network access

Deployment egress settings determine whether a provider is reachable. See [deployment targets](deploy-targets.md) and the tenant settings.
