---
audience: "anyone who wants agents to work with Bitbucket pull requests and pipelines"
source_of_truth: "the bkt command in a session (Agent Fleet's wrapper) and the Console's Settings > Connections > \"Bitbucket\""
---

# Use the Bitbucket CLI

English | [日本語](bitbucket-cli.ja.md)

Connect Bitbucket Cloud so agents can create, read, and comment on pull requests and check pipelines with `bkt` ([Bitbucket CLI](https://github.com/avivsinai/bitbucket-cli)). You do not need to run `bkt auth login` inside a session.

`bkt` reads your saved connection on every call and renews expiring tokens on use, just like git. If a permission is missing, the agent reports it and stops. Agents already know how to use `bkt`, so no command instructions are required.

## Prerequisites

Connect Bitbucket Cloud (bitbucket.org) in **⚙ Settings → Connections → "Bitbucket"**. It shares the same connection git uses to clone and push; see [Connect a Git service](../code/connect-git.md#connect-bitbucket).

- Bitbucket Data Center cannot be connected from Settings; configure it manually under [Use your own setup](#use-your-own-setup).
- When connecting with "**Connect with an app token**", include the scopes `bkt` requires ([Scopes](#scopes)).

## Ask an agent

Ask in a prompt as usual.

> Open a pull request for this change, with the description in English

> Read the review comments on PR 123, fix them and push

> Find out why the pipeline on main is failing

Agents can run operations such as the following:

| Task | Example |
|---|---|
| Create a pull request | `bkt pr create` |
| List and read pull requests | `bkt pr list`, `bkt pr view 123` |
| Read comments | `bkt pr comments 123` |
| Merge a pull request (when asked) | `bkt pr merge 123` (closes the source branch unless `--close-source=false` is passed) |
| Check pipelines | `bkt pipeline` |

- **Actions are recorded under your account.** Agents can perform only what your account and connection permit.
- **Agents use `bkt` instead of an MCP server.** Because the CLI reads the connection on every call, an expired login never requires restarting a session.

## Scopes

`bkt` can only perform operations permitted by the connection. The base scopes required for the connection itself (`Account: Read` and `Repositories: Read/Write` for OAuth; `read:account`, `read:workspace:bitbucket`, and `read:repository:bitbucket` for an API token) are not enough for pull requests or pipelines.

| Operation | OAuth connection | API token connection |
|---|---|---|
| Pull requests (create, comment, merge) | Pull requests: Read and Write | `read:pullrequest:bitbucket`, `write:pullrequest:bitbucket` |
| View pipelines | Pipelines: Read | `read:pipeline:bitbucket` |
| Start or stop pipelines | Pipelines: Write | `write:pipeline:bitbucket` |

- **OAuth permissions are configured by a tenant administrator** on the Bitbucket OAuth consumer. After adding permissions, reconnect Bitbucket to pick them up.
- **API token scopes are selected when creating the token.** Write does not imply read. If a scope is missing, paste a new token that includes it.
- The same permission enables "**Comment the work back**" on Bitbucket pull requests in the Issue tracker detail view. The button appears only when the connection is confirmed to have pull request write permission.
- Merging also requires your account to have permission to merge into the destination branch. With the same permission, **Merge** is offered on a Bitbucket pull request in the detail view ([Merge](../sessions/from-issues.md#merge)).

## Use your own setup

When you configure `bkt` yourself, it uses that configuration instead.

| Condition | Behavior |
|---|---|
| `bkt auth login` was run, or `BKT_HOST` and `BKT_TOKEN` are set | `bkt` uses your configuration and ignores the Agent Fleet connection. |

- A local `bkt` setup also applies to bitbucket.org even if intended only for a Data Center host. Delete `~/.config/bkt/config.yml` to use the Agent Fleet connection on bitbucket.org.

## Troubleshooting

### `bkt` says "lacks a scope for this command"

The connection lacks the permission needed for that command. The error message names the missing permission.

- **OAuth connection**: Ask a tenant administrator to add the permission, then reconnect Bitbucket in **⚙ Settings → Connections → "Bitbucket"**.
- **API token connection**: Create a new token with the required scope and paste it into Settings.

Retrying with another credential does not resolve this. A token without pull request scopes can still list repositories, but `bkt pr list` returns `403 Forbidden`.

### `bkt` says you are not logged in

No connection exists, or the connection is no longer valid. Check that the Bitbucket card in **⚙ Settings → Connections → "Bitbucket"** reads "**Connected**".

- If Bitbucket was connected with a non-email username (a legacy app password), git works but `bkt` does not. Reconnect using "**Connect with an app token**".
- While [your own setup](#use-your-own-setup) is present, the Agent Fleet connection is not used.

### "Comment the work back" does not appear

The connection is not yet known to have pull request write permission. Add the permission as described in [Scopes](#scopes) and reconnect Bitbucket. Bitbucket issues are not listed, so only pull requests can be commented on.

## Related

- [Use the GitHub CLI](github-cli.md): the equivalent workflow for GitHub
- [Connect a Git service](../code/connect-git.md): connecting Bitbucket, cloning, and pushing
- [Connect an issue tracker](issue-tracker.md): list pull requests in the Issue tracker view
- [Commands](../../ref/cli/README.md#cli-authentication): all CLIs that use a saved connection
