---
audience: "Whoever wants every agent in the deployment to follow operating rules"
source_of_truth: "`workspace/workspace-notes.md`, `workspace/notes/` and the Workspace Agent's distribution code"
---

# Distribute the fleet policy

English | [日本語](fleet-policy.ja.md)

Deployment administrators can distribute operating rules and environment-specific constraints to workspace agents. Supported agents load the fleet policy at the start of each session.

## Distribution

The policy is baked into the image and delivered to every container.

| Agent | Where it reads it |
|---|---|
| claude | `/etc/claude-code/CLAUDE.md` (managed policy), every session. |
| codex, opencode, muse, agy, copilot, kiro | The same body is merged into each one's instruction file at every start. |
| cursor | Not delivered. |

Topic files sit in `/usr/local/share/agent-fleet/notes/` in the container.
For claude, codex, opencode and muse, the Workspace Agent also registers each topic as a skill named `af-<topic>` at every start.
The CLI's skill mechanism becomes a second way to the text. For the other agents, the index is the only way.

## Write the policy

Split it in two layers to keep the body short.

| Where | What |
|---|---|
| Main policy (`workspace-notes.md`) | Include essential rules agents need in advance. Examples include prohibitions on removing repositories and storing credentials in plaintext, environment constraints such as no root access or Docker and shared memory, and branch handling rules. |
| Topic files (`workspace/notes/<topic>.md`) | Document the remaining procedures and add a line for each topic to the index at the end of the policy. |

> [!WARNING]
> The main policy consumes context in every session. Keep it limited to information required in every session.
> Topic files consume context only when the agent reads them for the relevant task.

## Apply the policy

1. Edit `workspace/workspace-notes.md` (or a topic file).
2. Rebuild the workspace image.
3. It takes effect when a member recreates their workspace, or the next time a container is created.

## Instruction precedence

Members configure their own instructions in Settings → "**Agent instructions**".
When member instructions and the fleet policy conflict, the fleet policy takes precedence ([Write down how you work, once](../../user/agents/instructions.md#instruction-precedence)).

## Related

- [Upgrade](upgrade.md): how an image is replaced
