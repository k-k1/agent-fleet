# Agent Fleet — self-hosted operations for AI coding agents

English | [日本語](README.ja.md) · [agent-fleet.org](https://agent-fleet.org)

Agent Fleet runs AI coding agents on your infrastructure and lets you manage their
sessions from a browser. Members work in dedicated workspaces with persistent home
directories. They can run agents in parallel in Git worktrees or start sessions in
spaces without a repository. Sessions can keep running on the server while the browser is closed.

Agent Fleet supports Claude Code, Codex CLI, GitHub Copilot CLI, Antigravity CLI,
Cursor CLI, Grok Build, Kiro, OpenCode, Muse Code, Pi, and a built-in agent for llama.cpp.
Members use their own agent accounts where required. Execution methods and features
vary by agent. See the [agent capability matrix](guide/ref/agents.md).

![Agent Fleet Console showing repositories, live sessions, a chat mirror, and the Git commit graph](docs/img/console-en.webp)

## Install a release

Published packages are available in the [distribution repository](https://github.com/k-k1/agent-fleet-dist).
For prerequisites and a comparison of targets, see [Choose where to deploy](guide/operate/choose.md).

| Target | Where it runs | Installation guide |
|---|---|---|
| Docker Compose | One Linux host with Docker | [Start from a published release](guide/operate/compose/install.md#1-start-from-a-published-release) |
| Single EC2 (`ec2-single`) | Docker Compose on one AWS EC2 instance | [Install from AWS CloudShell](guide/operate/aws-ec2-single.md#build-from-aws-cloudshell). The installer has offered the `ec2-single` target since v0.54.0. |
| Amazon ECS (`ecs` / `ecs-ec2`) | AWS, with task-level workspace isolation | [Build on ECS](guide/operate/aws-ecs/install.md) |
| Native package | Single-user Linux or WSL2 without Docker | [Install the native package](guide/operate/native/install.md) |

For single-user operation on Apple Silicon, see [Run on a Mac](guide/operate/compose/macos.md).
For Kubernetes and other deployment options, see the [operator guide](guide/operate/README.md).

## Work with agent sessions

- Run sessions in parallel and see which ones are active or waiting for input. Answer questions, review plans, and respond to permission prompts from the Console.
- Open the Assistant for a daily summary of what waits for you, from questions and pull requests to uncommitted work.
- Delegate reviews to child sessions and inspect their relationships in the fleet graph.
- Write instructions and a list of repositories once in a [project](guide/user/sessions/projects.md), for work that spans several of them. Sessions started there with a first task get both.
- Schedule sessions or run work from memo queues. Supported sessions can resume when usage limits reset.
- Respond from a mobile browser or from a connected Slack or Discord thread. Deployment administrators can enable Web Push notifications.
- Share Agent Fleet memory across agent kinds by opting in. View reported token usage by feature, agent, and model. Calls without token counts are tracked separately.

It also connects to the services your team uses:

- [Git hosting](guide/user/code/connect-git.md): GitHub, Bitbucket, GitLab, and Gitea or Forgejo.
- [Microsoft Teams](guide/user/integrations/teams.md): once a tenant administrator sets it up, agents read channels and threads as the signed-in member, and by default post only after that member approves.
- [MCP servers](guide/user/integrations/mcp-servers.md): add your own, or find them in the MCP catalog where it is enabled.
- [Workspace SSH](guide/user/workspace/ssh.md) (preview, off by default): reach your own workspace with `ssh`, `sftp`, or a desktop agent app.

![Demo showing two agents working in separate Git worktrees, a permission request answered on a phone, and the session list and changed files in the Console](docs/img/demo-day-en.webp)

The demo uses the Console with fictional data and a recreated Slack thread.

## Console views

| | |
|---|---|
| ![Launch dialog showing the agent, model, reasoning effort, and Git worktree options](docs/img/launch-en.webp) | ![Chat mirror showing a question card with selectable answers](docs/img/mirror-en.webp) |
| Start a session with the agent and settings you choose. | Follow a session and respond to its questions in the browser. |
| ![Split panes showing the chat mirror, terminal, and file changes](docs/img/split-en.webp) | ![Git commit graph and a selected commit's diff](docs/img/scm-en.webp) |
| View the conversation, terminal, and file changes side by side. | Inspect history and diffs, stage changes, and commit. |
| ![Usage view with a token chart and breakdowns](docs/img/usage-en.webp) | ![Terminal pane showing a build and Git status](docs/img/terminal-en.webp) |
| Track reported token usage over time. | Open a live terminal for a shell or a session using Terminal (CLI). |
| ![Overview of active sessions grouped by repository](docs/img/overview-en.webp) | ![Fleet graph showing parent and child sessions on a timeline](docs/img/fleetgraph-en.webp) |
| Check session states across repositories. | See when sessions started and how they interacted. |
| ![Start screen with options for a space, a repository, and other session types](docs/img/start-en.webp) | ![Active view grouping running and waiting sessions by repository and space](docs/img/active-en.webp) |
| Start a session in a space or a repository. | Find sessions running now or waiting for a response. |

The Console is available in English and Japanese. Each member can choose their display language.

## Self-hosting and security

Each organization runs its own deployment. Agent Fleet stores deployment and workspace
data on infrastructure that organization manages. Agent and integration features can connect
to external services, including model providers, Git hosts, and chat services, depending
on the accounts and configuration in use.

Workspace isolation depends on the target. Docker Compose uses per-member containers,
ECS uses tasks, and Kubernetes uses pods. All three set CPU and memory limits per workspace.
The single-user native package uses a bubblewrap sandbox without cgroup limits.
See [Deployment targets](guide/ref/deploy-targets.md) for the differences.

A compromise of the Control Plane or its infrastructure breaks
workspace isolation within that deployment. On AWS, use a separate AWS account for
each organization’s deployment.
See the [threat model](guide/operate/secure/threat-model.md) and
[outbound traffic controls](guide/operate/secure/egress.md).

## Documentation

| Reader | Where to start |
|---|---|
| Members | [User guide](guide/user/README.md) |
| Team administrators | [Tenant administration guide](guide/admin/README.md) |
| Deployment administrators | [Self-hosting and operations guide](guide/operate/README.md) |
| Contributors | [Contributing](CONTRIBUTING.md) and [developer documentation](docs/README.md) |

See [Terms and the big picture](guide/user/start/concepts.md) for workspaces, sessions,
and Git worktrees.

## Develop from source

Follow the [development guide](docs/build/10-development.md) to run a local development
stack with [`deploy/local/run-dev.sh`](deploy/local/run-dev.sh). To build and run the
Compose images from a checkout, follow [Build from source](guide/operate/compose/install.md#2-build-from-source-for-contributors).

The repository contains the Workspace Agent and image in [`workspace/`](workspace/),
the Control Plane in [`control-plane/`](control-plane/), and the web Console in
[`console/`](console/). See [Detecting upstream CLI breakage](docs/build/10-development.md#detecting-upstream-cli-breakage)
for how CLI versions are pinned and tested.

## License

[Apache License 2.0](LICENSE). See the [security policy](SECURITY.md) for reporting vulnerabilities.
