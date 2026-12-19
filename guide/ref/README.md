---
audience: "All readers"
source_of_truth: "this shelf, for capability facts (the axes are checked against the code)"
---

# Reference

English | [日本語](README.ja.md)

Look up supported features, settings, and limits. Capability tables are organized by feature, agent, repository provider, and deployment target.

| Page | Contents |
|---|---|
| [Features](features.md) | Available features and required roles |
| [Agents](agents.md) | Capabilities by agent |
| [Repository providers](repos.md) | Capabilities by repository provider |
| [Deployment targets](deploy-targets.md) | Capabilities by deployment target |
| [Deployment decisions](deploy-decisions.md) | Pre-installation choices and settings by target |
| [Roles](roles.md) | Permissions by role |
| [Settings](settings.md) | Settings locations and environment variables |
| [Limits and defaults](limits.md) | Limits and defaults by feature |
| [CLI commands](cli/README.md) | Purpose and options of each `af-` command |
| [Workspace image](workspace-image.md) | Bundled tools, versions, and licenses |
| [Workspace SSH](workspace-ssh.md) | Routes, signed requests, status codes, audit actions, limits and variables of Workspace SSH |
| [SSH helper](ssh-helper.md) | `af-ssh-helper` commands, exit codes, the `~/.ssh/config` block and the files it keeps |
| [MCP tools](mcp/README.md) | Tool purpose and availability to sessions, assistants, and external clients |
| [AWS profiles](aws-profiles.md) | Profile imports, shared sign-in, and roles |
| [SSM](aws-ssm.md) | Region resolution, AWS discovery, and `~/.ssh/config` imports |
| [Amazon Bedrock routes](bedrock-route.md) | Running Claude Code and OpenCode with AWS profiles, and reasons for rejected calls |
| [Glossary](glossary.md) | Correspondence between UI and implementation terms |
| [Browser pane](browser-pane.md) | Viewing and sharing running web apps |
| [Icons, badges, and menus](console-ui.md) | Console status indicators and menu items |
| [Release history](../../deploy/release/notes/SUMMARY.md) | Versions that introduced or fixed a feature |

## How to read these tables

Other guide pages link to these reference tables. If another page gives different information about a product capability, use the value in the reference table.

- For limits that have not been measured, see the relevant screen. See [Limits and defaults](limits.md) for details.
- A dash in the Details column of the [feature catalog](features.md) indicates that the feature currently lacks a procedure page. See the corresponding row for the feature’s availability and required role.
