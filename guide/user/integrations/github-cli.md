---
audience: "anyone who wants agents to work with GitHub pull requests"
source_of_truth: "the gh command in a session (Agent Fleet's wrapper) and the Console's Settings > Connections > \"GitHub\""
---

# Use the GitHub CLI

English | [日本語](github-cli.ja.md)

Connect GitHub so agents can create, read, and comment on pull requests and check CI with `gh` ([GitHub CLI](https://cli.github.com/)). You do not need to run `gh auth login` inside a session.

`gh` reads your saved connection on every call and renews expiring tokens on use, just like git. If a permission is missing, the agent reports it and stops. Agents already know how to use `gh`, so no command instructions are required.

## Prerequisites

Connect GitHub (github.com) in **⚙ Settings → Connections → "GitHub"**. It shares the same connection git uses to clone and push; see [Connect a Git service](../code/connect-git.md#connect-github).

- GitHub Enterprise cannot be connected from Settings; configure it manually under [Use your own setup](#use-your-own-setup).

## Ask an agent

Ask in a prompt as usual.

> Open a pull request for this change, with the description in English

> Read the review comments on PR 123, fix them and push

> Find out why CI on main is failing

Agents can run operations such as the following:

| Task | Example |
|---|---|
| Create a pull request | `gh pr create` |
| List and read pull requests | `gh pr list`, `gh pr view 123` |
| Read comments | `gh pr view 123 --comments` |
| Check CI | `gh run list`, `gh pr checks 123` |
| Call any other API | `gh api …` |

- **Actions are recorded under your account.** Agents can perform only what your account and connection permit.

## Fix a pull request's description

When the tenant connects through the built-in GitHub OAuth App, the token only has the `repo` and `workflow` scopes. With that token, `gh pr edit` can fail even on your personal repository:

```text
GraphQL: … The 'login' field requires one of the following scopes: ['read:org']
```

Agents are instructed to fall back to the REST API in this case. Use the same commands when editing manually:

```sh
gh api -X PATCH repos/<owner>/<repo>/pulls/<N> -F body=@<file>
gh api -X PATCH repos/<owner>/<repo>/pulls/<N> -f title="New title"
```

- The token settings link shown in the error does not apply to this OAuth token.
- An access token you pasted manually with the `read:org` scope does not hit this error.
- `gh pr edit` can also fail for other reasons, such as a team reviewer that is not visible to the token.

## Use your own setup

When you configure tokens or logins yourself, `gh` uses them instead.

| Condition | Behavior |
|---|---|
| `GH_TOKEN` or `GITHUB_TOKEN` is set | `gh` uses that token rather than the Agent Fleet connection. |
| `gh auth login` was run for a GitHub Enterprise host | `gh` uses the logged-in account for that host. |

- A `gh auth login` for github.com does not take precedence: while GitHub is connected in Settings, `gh` uses the connection's token.

## Troubleshooting

### `gh` says you are not logged in

No connection exists, or the connection is no longer valid. Check that the GitHub card in **⚙ Settings → Connections → "GitHub"** reads "**Connected**".

- If the card shows "GitHub could not renew this connection: …", disconnect and connect again.
- While `GH_TOKEN` or `GITHUB_TOKEN` is set, the Agent Fleet connection is bypassed.

## Related

- [Use the Bitbucket CLI](bitbucket-cli.md): the equivalent workflow for Bitbucket Cloud
- [Connect a Git service](../code/connect-git.md): connecting GitHub, cloning, and pushing
- [Connect an issue tracker](issue-tracker.md): list pull requests and issues in the Issue tracker view
- [Commands](../../ref/cli/README.md#cli-authentication): all CLIs that use a saved connection
