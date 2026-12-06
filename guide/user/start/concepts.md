---
audience: "someone about to start using Agent Fleet"
source_of_truth: "the Console's strings for screen terms, the glossary for definitions"
---

# Terms and the big picture

English | [日本語](concepts.ja.md)

This page defines the core terms used in the Console and this guide, and explains how tenants, workspaces, sessions, and agents relate.

## Hierarchy

Agent Fleet components nest inside one another as follows:

```
Deployment (one installation of Agent Fleet)
└─ Tenant (a team or department)
   └─ Workspace (a member's dedicated environment)
      ├─ Repositories (working directories, Git worktrees)
      │  └─ Sessions (one unit of work delegated to an agent)
      ├─ Other sessions (running in home or a shell)
      └─ Assistant chats (conversations without a repository)
```

The basic workflow works as follows:

1. Sign in to a tenant and start your dedicated workspace.
2. Place repositories in the workspace and launch sessions. Inside a session, the agent reads and writes that repository's working directory or worktree.
3. Log in to agents and external services through connections. The agent uses those connected accounts to access models and external services.

## Core terms

| Screen term | Meaning |
|---|---|
| Tenant | One team or department. Members of different tenants cannot see each other. |
| Workspace | A member's dedicated working environment. Repositories, uncommitted changes, and sessions live inside it and persist when stopped. |
| Workspace action bar | The bar containing workspace start/stop, Start, pane splitting, and related controls. |
| Activity bar | The vertical column of icons along the left edge. It selects the view in the left pane and opens Home and other panes. |
| Session | One unit of work delegated to an agent, bundling its conversation, working directory, and execution state. |
| Agent | The coding AI running in a session (such as Claude Code, Codex, or OpenCode). |
| Execution method | How a session runs: Managed (operated from the chat view) or Terminal (CLI) (operating the agent's interactive screen in a terminal). |
| Working directory | The repository folder inside the workspace that is actually edited (Subversion checkouts are referred to as working copies). |
| Worktree | An independent working directory that checks out a branch from the same Git repository. Assigning one per session keeps parallel work from colliding. |
| Assistant | A purpose-built chat that uses no repository. It is distinct from a session. |
| Memo queue | A place to record instructions and send them to a session together later. |
| Connection | Credentials registered in the Console (for agents, Git services, issue trackers, and similar). |
| Pane | One subdivision of the main area. Multiple panes can be arranged side by side. |

## Signing in vs. logging in

This guide distinguishes two terms by authentication target:

| Term | Target |
|---|---|
| Sign in | Authenticating to Agent Fleet (the Console) |
| Log in | Authenticating to an agent or external service (Claude, GitHub, AWS, etc.) |

## Related

- [Glossary](../../ref/glossary.md): mapping between screen terms and implementation terms
- [Find your way around the screen](console-tour.md)
- [Start a session](../sessions/start.md)
