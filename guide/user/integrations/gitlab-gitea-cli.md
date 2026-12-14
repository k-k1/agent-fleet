---
audience: "anyone who wants agents to work with GitLab merge requests or Gitea / Forgejo pull requests"
source_of_truth: "the glab and tea commands in a session (Agent Fleet's wrappers) and the Console's Settings > \"Git hosting\""
---

# Use the GitLab and Gitea CLIs

English | [日本語](gitlab-gitea-cli.ja.md)

Connect a GitLab, Gitea or Forgejo server so agents can work with merge requests, pull requests, issues and pipelines through `glab` ([GitLab CLI](https://gitlab.com/gitlab-org/cli)) and `tea` ([Gitea CLI](https://gitea.com/gitea/tea), which also speaks to Forgejo). You do not need to run `glab auth login` or `tea login add` inside a session.

Each call reads your saved connection, so a token you replace in Settings applies on the next call without restarting the session. Agents already know how to use both CLIs.

## Prerequisites

Connect the server in **⚙ Settings → "Git hosting"** ([Connect GitLab, Gitea or Forgejo](../code/connect-git.md#connect-gitlab-gitea-or-forgejo)). The CLIs use the same connection git uses to clone and push, including a server under a sub-path and a [certificate you trusted](../code/connect-git.md#a-server-with-its-own-certificate).

- `glab` uses a **GitLab** connection, `tea` a **Gitea / Forgejo** connection.
- The command is sent to the server of the repository it is about: the `-R` / `--repo` (glab) or `--remote` / `--repo` (tea) it names, otherwise the working copy's `origin`. Outside such a repository, the CLI uses your only connected server of its kind. With two or more, run it inside a repository or name one.
- The token never goes to another server. A command about a repository on a server you have not connected runs without it.

## Ask an agent

> Open a merge request for this branch

> Read the review comments on !42, fix them and push

> List the open pull requests on this repository

| Task | GitLab | Gitea / Forgejo |
|---|---|---|
| Create | `glab mr create` | `tea pr create` |
| List and read | `glab mr list`, `glab mr view 42` | `tea pr list`, `tea pr 7` |
| Issues | `glab issue list` | `tea issue list` |
| Pipelines and CI | `glab ci status` | `tea actions runs list` |
| Any API call | `glab api projects/:id` | `tea api /repos/{owner}/{repo}` |

Actions are recorded under your account and limited to what the token allows.

## Token permissions

The permissions a connection needs for git ([Connect GitLab, Gitea or Forgejo](../code/connect-git.md#connect-gitlab-gitea-or-forgejo)) let the CLIs read. To create, comment and merge, the token needs more:

| Server | Read (connection's permissions) | Create, comment, merge |
|---|---|---|
| GitLab | `read_api` | `api` |
| Gitea / Forgejo | `write:repository` (pull requests) | `write:issue` for issues and comments |

To add a permission, create a new token that has it, then **Disconnect** and connect again with it.

## Use your own setup

When you set a CLI up yourself, it uses your setup instead of the connection.

| CLI | Your setup |
|---|---|
| `glab` | `glab auth login` for that server, or `GITLAB_TOKEN`, `GITLAB_HOST` or `GLAB_CONFIG_DIR` set |
| `tea` | `tea login add` for that server, `--login`, or `GITEA_TOKEN` or `GITEA_INSTANCE_URL` set |

`glab auth`, `glab config`, `tea login` and `tea logout` always run as they are.

## Troubleshooting

### `glab` says no git remote corresponds to the host

The repository is on another server than the one connected. Check its `origin`, or name the repository with `-R`.

### `403` or "insufficient scope"

The token lacks the permission for that command; see [Token permissions](#token-permissions).

### The CLI asks you to log in

No connection of that kind matched the repository, or two servers of that kind are connected and the command ran outside a repository. Run it in the repository, or name it with `-R` (glab) or `--remote` (tea).

## Related

- [Connect a Git service](../code/connect-git.md): connecting a server, cloning and pushing
- [Use the GitHub CLI](github-cli.md): the same for GitHub
- [Use the Bitbucket CLI](bitbucket-cli.md): the same for Bitbucket Cloud
- [Commands](../../ref/cli/README.md#cli-authentication): all CLIs that use a saved connection
