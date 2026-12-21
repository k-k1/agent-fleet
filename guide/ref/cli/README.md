---
audience: "anyone looking up the af- commands in a workspace"
source_of_truth: "each command's usage"
---

# Commands

English | [日本語](README.ja.md)

Agent Fleet commands are available to users and agents in the workspace terminal. Each reference lists the command syntax. Most commands display usage with `--help`.

| Command | Purpose |
|---|---|
| [af-arch-repair](af-arch-repair.md) | Reinstall user-installed pip, uv and npm packages at the same versions after a CPU architecture change |
| [af-aws-exec](af-aws-exec.md) | Run one command with the permissions of an AWS profile |
| [af-clean](af-clean.md) | List and remove the same regenerable build output and caches as the Console’s low-disk cleanup |
| [af-db](af-db.md) | Run PostgreSQL and MySQL in the workspace and print connection URLs |
| [af-gcloud-exec](af-gcloud-exec.md) | Run one command with a Google Cloud profile token |
| [af-memory](af-memory.md) | List memory changes, import, write back and lint Agent Fleet memory from a terminal |
| [af-ssm](af-ssm.md) | List your registered SSM hosts and open a Session Manager shell on one from a terminal |
| [af-scratch](af-scratch.md) | Move build output onto the working disk, on deployments that have one |
| [af-watch-hook](af-watch-hook.md) | Add a webhook to a private repository to notify watches |

## CLI authentication

These commands use connections configured in Settings. The same connections apply in sessions and terminals across all agent types. The CLI renews expiring tokens on use. Set up service connections in Settings. AWS and Google Cloud profiles also require a profile login. The service CLIs need no separate terminal login.

| Command | Connection | Guide |
|---|---|---|
| `git` | **Git hosting** (GitHub, Bitbucket, GitLab, Gitea / Forgejo) | [Connect a Git service](../../user/code/connect-git.md) |
| `gh` | **Git hosting**, GitHub | [Use the GitHub CLI](../../user/integrations/github-cli.md) |
| `bkt` | **Git hosting**, Bitbucket Cloud (bitbucket.org) | [Use the Bitbucket CLI](../../user/integrations/bitbucket-cli.md) |
| `glab` | **Git hosting**, GitLab | [Use the GitLab and Gitea CLIs](../../user/integrations/gitlab-gitea-cli.md) |
| `tea` | **Git hosting**, Gitea / Forgejo | [Use the GitLab and Gitea CLIs](../../user/integrations/gitlab-gitea-cli.md) |
| `jira` | **Issue tracker**, Jira | [Use Jira](../../user/integrations/jira.md) |
| `confluence` | **Issue tracker**, Jira (the same Atlassian connection) | [Use Confluence](../../user/integrations/confluence.md) |
| `af-aws-exec --profile <name> -- <command>` | **AWS profiles/SSM**, after you log in to the profile | [af-aws-exec](af-aws-exec.md) |
| `af-gcloud-exec --profile <name> -- <command>` | **Google Cloud**, after you log in to the profile | [af-gcloud-exec](af-gcloud-exec.md) |

Agent instructions select `bkt` for Bitbucket and `jira` by default for Jira. These CLIs read the saved connection on each call. If a connection must be reauthorized in Settings, the next CLI call uses it without restarting the session. An MCP connector with an expired login requires a session restart.
To have agents prefer an Atlassian MCP tool for Jira, see [Use Jira](../../user/integrations/jira.md#have-agents-use-the-atlassian-mcp-tool).

The other tools in a workspace, with their versions and licences, are in [What's in the workspace](../workspace-image.md).
