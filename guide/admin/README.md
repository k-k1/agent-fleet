---
audience: "a tenant administrator — someone responsible for a team's members, limits and integrations"
source_of_truth: "the Console's tenant settings — if a screen disagrees with this guide, the screen is right"
---

# Administering a tenant

English | [日本語](README.ja.md)

Use this guide to manage tenant members, access, resources, defaults, and integrations.
For member workflows, see [Find what you want to do](../user/README.md).

## Getting started

| Page | Tasks |
|---|---|
| [Tenant administration overview](overview.md) | Access to Tenant settings, administrator responsibilities, and initial checks |

## Members

| Page | Tasks |
|---|---|
| [Check on your members](members/roster.md) | Workspace, disk, and session status in the roster and member details |
| [Add a member](members/add.md) | Roster enrollment by email address, invite-only access, and automatic enrollment |
| [Remove a member](members/remove.md) | Offboarding, access revocation, home and backup deletion, and roster removal |
| [Replace a member's Git token](members/git-token.md) | Replacement of a potentially exposed built-in Git token |

## Sign-in

| Page | Tasks |
|---|---|
| [Configure sign-in methods](access/signin-methods.md) | IdP or GitHub organization registration and sign-in rules |
| [Restrict tenant access by network](access/networks.md) | Allowed source address ranges |
| [Allow Workspace SSH for a tenant](access/workspace-ssh.md) | The tenant switch, what turning it off does, network rules, audit entries and the idle-stop hold |
| [Choose the OAuth apps for integrations](access/oauth-apps.md) | OAuth app selection for GitHub, Bitbucket, Jira, and Microsoft Teams |
| [Register the Microsoft Teams app in Entra](access/teams-entra.md) | A page to hand to the Entra administrator: app registration, permissions and consent, limiting who can use it, secret renewal |
| [Choose which models members may use](access/model-access.md) | Model availability and policy owners, credential and prompt destination restrictions, self-hosted server approval, and provided-model budgets |

## Resources

| Page | Tasks |
|---|---|
| [See how resources are used](resources/overview.md) | Member resources, active sessions, and performance troubleshooting |
| [Set session limits](resources/session-limits.md) | Per-member session limits, tenant-wide limits, and the limit board |
| [Choose who may use the inference engines and which models](resources/engines.md) | Member access to self-hosted engines and model imports where permitted |
| [Set the workspace size](resources/workspace-size.md) | Memory, CPU, disk, machine selection, and home volume expansion |
| [Stop workspaces left idle](resources/idle-stop.md) | Idle-stop status and force-stop controls |
| [Start the workspace at sign-in](resources/start-at-signin.md) | Automatic workspace startup when a member opens the Console |

## Team defaults

| Page | Tasks |
|---|---|
| [Set the branch naming rules](defaults/branch-rules.md) | Proposed branch names and base branches for issue-based work |
| [Set member defaults](defaults/members.md) | Default agent for new members |
| [Allow memo auto-run](defaults/memo-auto-run.md) | Member access to memo auto-run and conditions for enabling it |

## Audit and usage

| Page | Tasks |
|---|---|
| [Read the audit log](audit.md) | Tenant change records by time, actor, target, and action |
| [Read running time and cloud cost](usage.md) | Per-member running time and cloud cost by date range and month, with CSV export |

## Outside connections

| Page | Tasks |
|---|---|
| [Distribute an MCP server to everyone](mcp-distribute.md) | Tenant-wide MCP server distribution and OAuth access controls for external apps |
| [Check Google's terms before you distribute Google Workspace](google-workspace-mcp.md) | Google's AI tool requirements for app publishing, memory, and deletion |
| [Allow memory use from outside](memory-outside.md) | Member access to memory from external agents |
| [Allow MCP servers as watch sources](watch-sources.md) | Member MCP servers as sources for the `watch` tool |
| [Allow MCP servers as sources of the Assistant](assistant-sources.md) | Whether the Assistant may read members' MCP servers |

For a complete permissions reference, see [Roles and what they may do](../ref/roles.md).
