---
audience: "users who want to clone and push private repositories"
source_of_truth: "the Console's Settings > \"Connections\""
---

# Connect a Git service

English | [日本語](connect-git.ja.md)

Connect GitHub, Bitbucket, GitLab, Gitea or Forgejo to clone private repositories and run `git push` without token prompts. Agents use the same connection when pushing changes.

## Overview

| User action | Agent action |
|---|---|
| Connect GitHub, Bitbucket, GitLab, Gitea or Forgejo. | Runs `git clone`, `git fetch`, and `git push` without prompting for a token. |
| Set the commit name and email. | Creates commits using the configured name and email. |

- The GitHub connection authenticates `gh` inside sessions, the Bitbucket Cloud connection authenticates `bkt`, and a GitLab or Gitea / Forgejo connection authenticates `glab` or `tea`. See [Use the GitHub CLI](../integrations/github-cli.md), [Use the Bitbucket CLI](../integrations/bitbucket-cli.md) and [Use the GitLab and Gitea CLIs](../integrations/gitlab-gitea-cli.md).
- Connecting GitHub also configures your connection for GitHub Copilot.

## Prerequisites

Connections are configured under **⚙ Settings → Connections**. Because authentication runs inside the workspace, start the workspace first.

Each service has its own page there. The list on the left has the services you connected, with their state; the others are under **Add a connection**. Choose a service to open its page.

![The Connections settings. The list on the left has Bitbucket, Subversion and the default commit identity with their state. The GitHub page is open: not connected, with Connect via OAuth and Connect with an access token, and what uses the connection](../../assets/code-git-hosting-en-light.webp)

## Connect GitHub

1. On the **GitHub** page, click **Connect via OAuth**.
2. Click **Copy the code**, then click **Open the link and paste** to authorize in GitHub.
3. Once approved on GitHub, the card displays **Connected** along with your account name and email.

To authenticate without OAuth, select **Connect with an access token** and paste a Personal Access Token.

| Token type | Required permissions |
|---|---|
| Classic | `repo` (or `public_repo` for public repositories only). |
| Fine-grained | `Contents: Read and write` under Repository permissions (`Read-only` for cloning only). |

- Token connections provide the same functionality as OAuth connections.

### Tenants using a GitHub App

If your tenant connects via a GitHub App, the card displays `This tenant connects through a GitHub App, …`. A GitHub App can access only the repositories where it is installed.

- Click **Install the app / choose repositories** to install it on your account or organization and select repositories.
- You can install and select repositories before or after connecting. Use the same link to grant access to additional repositories later.

## Connect Bitbucket

1. On the **Bitbucket** page, click **Connect via OAuth**.
2. Approve access on the Atlassian authorization page that opens in a new tab.
3. The card updates to **Connected**.

To authenticate without OAuth, select **Connect with an app token** and enter your Atlassian email address and API token.

- Create the token as an **API token with scopes** and choose Bitbucket as the app. Tokens without scopes are rejected.
- Grant the following scopes:

| Purpose | Required scopes |
|---|---|
| Listing and cloning | `read:account`, `read:workspace:bitbucket`, `read:repository:bitbucket` |
| Pushing | `write:repository:bitbucket` in addition to the above |
| `bkt pr create`, `bkt pipeline`, and issue tracking in sessions | `read:pullrequest:bitbucket`, `write:pullrequest:bitbucket`, `read:pipeline:bitbucket` (also add `write:pipeline:bitbucket` to start or stop pipelines) |

- For `af-watch-hook` (webhook watches), also grant `read:webhook:bitbucket` and `write:webhook:bitbucket` to register hooks, and `delete:webhook:bitbucket` to delete them. Without the delete scope, `rm` leaves the webhook registered on Bitbucket.
- OAuth completion succeeds only in the Console session of the member who started it. If the browser is signed in as another user or the Console session has expired, credentials are not saved.

## Connect GitLab, Gitea or Forgejo

gitlab.com, a self-managed GitLab, and Gitea or Forgejo servers connect with a personal access token. Each server you connect gets its own card, and the repository picker gets a tab for it.

1. On the **GitLab / Gitea / Forgejo** page, choose **GitLab** or **Gitea / Forgejo**.
2. Enter the server URL. GitLab comes with `https://gitlab.com` filled in. A URL can include a path when the server is served under one, such as `https://example.com/git`.
3. Paste a personal access token and click **Connect**. To create the token, follow the card's link to the server's token page. On GitLab the card has two links with the scopes already selected: **Open the token page: with comment and merge** and **Open the token page: without comment and merge**. On Gitea / Forgejo, **Open the token page** opens the page where you choose the permissions yourself.

| Server | Required token permissions |
|---|---|
| GitLab | `api`; or `read_api`, `read_repository`, `write_repository` to do without [commenting work back](../sessions/from-issues.md#report-the-work-back) and [merging](../sessions/from-issues.md#merge) |
| Gitea / Forgejo | `read:user`, `write:repository` |

On Gitea / Forgejo, also give the token `read:issue` if you want to list issues or pull requests in the **Issue tracker** view, or if agents will link issues to sessions. Without it neither can be listed, and an issue's detail cannot be read (a pull request's can). A token's scopes cannot be changed later: create a new one with it and connect again.

- The token is checked against the server before it is saved. The account name and email come from the server and are used as the default commit identity.
- Only `https://` URLs are accepted. Git over SSH is not set up by this connection.
- One connection per host and port. Two servers on the same host need different ports.

### Merge requests on session rows

A session working on a repository of a connected server shows the merge request (GitLab, `!N`) or pull request (Gitea / Forgejo, `#N`) of its branch on its row: its state, the CI result of its head commit, a conflict, and a reviewer asking for changes. Clicking it opens the request on the server. A session on the repository's default branch shows none.

- The token permissions above are enough.
- An agent can `watch` these requests ([Route pull request feedback to sessions](../fleet/pr-feedback.md#gitlab-merge-requests-and-gitea-forgejo-pull-requests)).
- An agent can link its session to an issue or merge request of a connected server with the `link_work_item` af tool: `<host>/<path>#N` for an issue (and a Gitea / Forgejo pull request), `<host>/<path>!N` for a GitLab merge request, or `#N` / `!N` in the session's own repository. The item shows on the session row; clicking it opens its detail with the title and state read from the server, and a link to its page.
- When the item's repository is cloned in the workspace, you can also [start a session](../sessions/from-issues.md#items-from-gitlab-gitea-or-forgejo) from that detail.
- If you connect another server at the same host under a different path, an item linked with `link_work_item` replaces the session's link to the earlier server's item of the same key. The detail view does not offer that session for linking until the old link is gone.
- From that detail you can also [comment the work back](../sessions/from-issues.md#report-the-work-back) when a session is linked to the item. This needs a wider token: `api` on GitLab, `write:issue` on Gitea / Forgejo. Without it **"Comment the work back"** does not appear. Create a token with the scope and connect again. On GitLab a line that starts with a quick action, such as `/close`, is posted as text and does nothing; inside a code block it shows a backslash in front.
- A merge request or pull request can also be [merged](../sessions/from-issues.md#merge) from that detail. On GitLab this needs a token with `api`; on Gitea / Forgejo the connection's `write:repository` is enough.
- The **Issue tracker** view lists a connected server's issues and merge or pull requests once you save a query for it ([Connect an issue tracker](../integrations/issue-tracker.md#choose-what-the-list-shows)).
- For a session that started from a merge request or pull request, created it or works on it, the request's state is kept on the link, so it counts toward the [work-item board](../fleet/overview.md#see-work-items-by-lane)'s lanes and the "all merged" offer. A Gitea / Forgejo pull request linked by hand gets a state only once a session has been on its branch. The notification center tells you when the request of a session's branch becomes ready to merge, and when a request is merged or closed ([Pull request status](../fleet/pr-feedback.md#pull-request-status-without-automatic-feedback)).
- With [PR feedback](../fleet/pr-feedback.md#enable-automatic-pr-feedback) on, the session is told about failed CI and requested changes.

### A server with its own certificate

When the workspace does not trust the server's certificate (self-signed, or issued by a private CA), clicking **Connect** shows the certificate chain instead of connecting.

1. Compare the SHA-256 fingerprint of the certificate in bold with the one your server's administrator gives you.
2. If they match, click **Trust this certificate and connect**.

- The certificate is trusted for that server only. Its fingerprint stays on the server's card.
- Verification stays on. A certificate issued for another host name, or one that has expired, is refused even when trusted, with the reason shown.
- To trust a new certificate after the server renews it, click **Disconnect** and connect again.

### A server the workspace cannot reach

gitlab.com is allowed by default. When your administrator restricts outbound traffic, a self-managed GitLab, Gitea or Forgejo server has to be added to the allowlist first ([Control outbound traffic](../../operate/secure/egress.md)). Until then, **Connect** fails with `Couldn't reach the server: …`.

## Choose the commit author

The page of each connected service, and the card of each connected server, has a **Commit identity (this provider's default)** field. When left blank, commits use the connected account's name and email.

| Setting location | Scope |
|---|---|
| **Change committer (override for this repo)** in the Changes pane | Applies only to that repository. |
| **Commit identity (this provider's default)** of the service or server | Applies to all repositories on that service or server. |
| **Default commit identity (all Git)** | Applies to repositories not tied to any provider (such as repositories with no remote). |

- Entries higher in the table take precedence.
- These settings apply to commits created both from a terminal and by agents.

## Push

Once connected, `git push` works without prompts from both terminals and agent sessions.

- Bitbucket OAuth tokens refresh automatically even after expiration.
- Uncommitted changes and unpushed branches exist only inside the workspace. Push changes frequently to keep them backed up remotely.

## Troubleshooting

### "Connect via OAuth" is not offered

Your tenant does not have an OAuth app registered for that service. The card displays `Connecting with OAuth isn't offered because this tenant has no OAuth app registered. …`.

- Ask a tenant administrator to register one under **Tenant settings › Integrations › Integration OAuth apps**.
- In the meantime, connect using an access token or app token.

### "GitHub could not renew this connection: …"

Authorization has expired or been revoked. Click **Disconnect** and connect again.

### Connected through a GitHub App, but the repository does not appear

The GitHub App is not installed on that repository. The same applies if you see `Connected, but the GitHub App is not installed on any account you can see, …`. Click **Install the app / choose repositories** to install it and select the repository.

### "… this workspace's Agent is too old to renew them. …"

GitHub App tokens expire after roughly eight hours, and the workspace's Agent version is too old to renew them automatically. Restart the workspace and reconnect GitHub.

### Bitbucket rejects the token

| Error message | Resolution |
|---|---|
| `Bitbucket rejected the token. …` | Recreate a scoped API token and enter your Atlassian email address as the username. |
| `The token is missing the read:repository:bitbucket scope. …` | Recreate the token with that scope included. |
| `Connected, but pushing needs the write:repository:bitbucket scope, …` | Cloning works. To enable pushing, recreate the token with that scope included. |

## Related

- [Clone a repository](clone.md)
- [Repository providers](../../ref/repos.md): capabilities of each connection
- [Use the built-in Git](internal-git.md): host repositories inside the tenant without an external service
- [Use a Subversion repository](svn.md): saved Subversion credentials appear on the same Settings tab
- [Use the GitHub CLI](../integrations/github-cli.md)
- [Use the Bitbucket CLI](../integrations/bitbucket-cli.md)
- [Use the GitLab and Gitea CLIs](../integrations/gitlab-gitea-cli.md)
