---
audience: "anyone who wants agents to work with GitLab merge requests or Gitea / Forgejo pull requests"
source_of_truth: "the glab and tea commands in a session (Agent Fleet's wrappers) and the Console's Settings > Connections > \"GitLab / Gitea / Forgejo\""
---

# Use the GitLab and Gitea CLIs

English | [日本語](gitlab-gitea-cli.ja.md)

Connect a GitLab, Gitea or Forgejo server so agents can work with merge requests, pull requests, issues and pipelines through `glab` ([GitLab CLI](https://gitlab.com/gitlab-org/cli)) and `tea` ([Gitea CLI](https://gitea.com/gitea/tea), which also speaks to Forgejo). You do not need to run `glab auth login` or `tea login add` inside a session.

Each call reads your saved connection, so a token you replace in Settings applies on the next call without restarting the session. Agents already know how to use both CLIs.

## Prerequisites

Connect the server in **⚙ Settings → Connections → "GitLab / Gitea / Forgejo"** ([Connect GitLab, Gitea or Forgejo](../code/connect-git.md#connect-gitlab-gitea-or-forgejo)). The CLIs use the same connection git uses to clone and push, including a server under a sub-path and a [certificate you trusted](../code/connect-git.md#a-server-with-its-own-certificate).

- `glab` uses a **GitLab** connection, `tea` a **Gitea / Forgejo** connection.
- The command is sent to the server of the repository it is about: the `-R` / `--repo` (glab) or `--remote` / `--repo` (tea) it names, otherwise the working copy's remotes. glab uses `origin` first.
- tea uses the remote tea itself picks: the one `--remote` names, else the default remote in tea's own settings, else the remote `main` (or `master`, `trunk`) tracks, else `upstream`, else `origin`. It reads the remote's URL as written, without git's `insteadOf` rewriting. When that remote is on a server you have not connected while another remote is on a connected one, tea runs without the connection; name the remote with `--remote`.
- Outside such a repository, the CLI uses your only connected server of its kind. With two or more, run it inside a repository or name one.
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

The CLIs can do what the connection's token allows. The permissions a connection needs for git ([Connect GitLab, Gitea or Forgejo](../code/connect-git.md#connect-gitlab-gitea-or-forgejo)) cover only part of it:

| Server | Operation | Token permission |
|---|---|---|
| GitLab | Read merge requests, issues and pipelines | `read_api` (part of the connection) |
| GitLab | Create, comment, merge | `api` |
| Gitea / Forgejo | Read, create and merge pull requests | `write:repository` (part of the connection) |
| Gitea / Forgejo | Read issues | `read:issue` |
| Gitea / Forgejo | Create issues, comment on issues and pull requests | `write:issue` |

To add a permission, create a new token that has it, then **Disconnect** and connect again with it.

## Use your own setup

When you set a CLI up yourself, it uses your setup instead of the connection, for every server.

| CLI | Your setup |
|---|---|
| `glab` | Any login or custom header in glab's configuration (`glab auth login` for any server), or a variable that sets glab's server, API, TLS or token, such as `GITLAB_TOKEN`, `GITLAB_HOST`, `GITLAB_REPO`, `GITLAB_API_HOST` or `GLAB_CONFIG_DIR` |
| `tea` | Any login in tea's configuration (`tea login add`), `--login`, or `GITEA_TOKEN` or `GITEA_INSTANCE_URL` set |

`glab auth`, `glab config`, `glab alias`, `tea login` and `tea logout` always run as they are. To go back to the connection, remove your login (`glab auth logout`, `tea logout`).

## Commands that run without the connection

Some commands would send the token past the connected server or write it where it can be read, so they run without it:

| Command | Why |
|---|---|
| `glab api` with a full URL, `--hostname`, `--placeholder`, or a placeholder other than `:id` (such as `:fullpath` or `:repo`) | The token would go wherever the URL points |
| `tea api` with a full URL, `--repo`, or `{owner}`, `{repo}` or `{branch}` in an endpoint that does not start with `/` | An `http://` URL or another path on the host would get the token |
| `tea clone`, `tea pr checkout`, `tea pr clean`, `tea pr create --agit` | tea hands the token to git on its command line |
| `tea` with `--debug` | The debug output prints the token |
| Any `glab` or `tea` command with `--` | Which command the arguments after it belong to cannot be told safely |

For these, use git directly (the connection authenticates git), give `glab api` / `tea api` a path such as `projects/:id` instead of a URL, or set the CLI up yourself.

While glab uses the connection, it runs on a configuration of its own that names only the connected server, so your glab aliases and settings do not apply to that call. A connection whose URL path has characters other than letters, digits and `. _ ~ / -` cannot be given to glab that way, so glab runs without it.

## Troubleshooting

### `glab` says no git remote corresponds to the host

The repository is on another server than the one connected. Check its `origin`, or name the repository with `-R`.

### `403` or "insufficient scope"

The token lacks the permission for that command; see [Token permissions](#token-permissions).

### The CLI asks you to log in

No connection of that kind matched the repository, or two servers of that kind are connected and the command ran outside a repository. Run it in the repository, or name it with `-R` (glab) or `--remote` (tea). The command may also be one that [runs without the connection](#commands-that-run-without-the-connection), or [your own setup](#use-your-own-setup) is present.

## Related

- [Connect a Git service](../code/connect-git.md): connecting a server, cloning and pushing
- [Use the GitHub CLI](github-cli.md): the same for GitHub
- [Use the Bitbucket CLI](bitbucket-cli.md): the same for Bitbucket Cloud
- [Commands](../../ref/cli/README.md#cli-authentication): all CLIs that use a saved connection
