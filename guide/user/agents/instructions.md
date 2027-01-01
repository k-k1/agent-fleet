---
audience: "anyone who wants agents to remember what they keep writing into prompts"
source_of_truth: "the Console's Settings > Agent instructions"
---

# Configure agent instructions

English | [日本語](instructions.ja.md)

Set workspace-wide user instructions for report language and tone, when to request approval and which tools to use. Supported agents receive the instructions each session without repeating them in prompts.

## Overview

| User action | Agent action |
|---|---|
| Save instructions in **⚙Settings → Agent instructions**. | New sessions follow the saved instructions. |
| Check for "In effect" under "Where it goes". | Each agent reads its instructions file. lcpp receives instructions every turn. |
| Turn off "Use my instructions". | New sessions no longer receive the user instructions. |

## Configure instructions

Open **⚙Settings → Agent instructions**. The instructions are files inside the workspace, so you can edit them only while the workspace is running.

1. Check that "**Use my instructions**" is on (it is by default).
2. Write in "**Instructions (Markdown)**". For example, "Report in English. Always confirm before anything destructive."
3. Press "**Save**".

After saving, the screen shows "**Saved (applies to new sessions; lcpp from its next turn)**".

- **It applies to sessions started afterwards.** A running session keeps what it read when it started. Only lcpp picks it up in running sessions, from the next turn.
- The instructions apply to the current user, are not committed to repositories and do not affect other members.
- If the instructions were changed on another screen since you opened this one, **Save** does not write. Your text stays in the box and the saved one appears below it: press **Save** again to replace it, or **Cancel** to take it. Changes to different parts, such as the text on one screen and a switch on another, are both kept.
- After the Console is updated, a page that was already open asks you to reload it before it can save.
- The limit is 8192 bytes. Keep instructions concise because they consume context in every session.

> [!WARNING]
> **Do not write secrets such as API keys or tokens.** It is plain text that several agents read.

## Instruction precedence

Agent instructions come in three layers, and this setting is the middle one.

| Layer | Scope | Configuration |
|---|---|---|
| The workspace policy | Common to everyone in the deployment | Managed outside this screen. The workspace policy takes precedence if it conflicts with user instructions. |
| **Agent instructions** | Current user | Edit the settings on this screen. |
| Repository instructions (`CLAUDE.md`, `AGENTS.md`) | The whole team (committed) | Edit the repository. |

The workspace policy can be read with "**Read the policy**" on the same screen.

## Verify delivery

"**Where it goes**" lists each agent with a switch to enable or disable delivery.

![The "Where it goes" list: Claude, Codex, Antigravity and others show the file written and "In effect"; Cursor reads "Unsupported (no user-level place to put it)" and llama.cpp "Added to the system prompt every turn"](../../assets/agents-instructions-en-light.webp)

| Display | Description |
|---|---|
| Dedicated file, Composed into a shared file, Referenced from config | Shows the delivery method and the destination file path. |
| Added to the system prompt every turn (running sessions too) | lcpp receives instructions in its system prompt. It does not use a file. |
| In effect / Not in effect | Shows the current status and the reason when instructions are not in effect. |
| Unsupported (no user-level place to put it) | Cursor does not support user instructions. |

"**Show the file**" shows the content of the file written. For lcpp, use "**Show the prompt**".

- opencode gets them through a marked block of its global `AGENTS.md`. It is rewritten on every save, so do not edit that block directly.
- Which agents receive them is the "Receives your agent instructions" row of the [Agents reference](../../ref/agents.md).

### Agent memory tool instructions

When agent memory is enabled, the instruction file includes a short description of the memory tools alongside the user instructions. Copilot and Kiro receive it in dedicated files, and lcpp receives it in the system prompt.

- The instructions contain no memory contents.
- Turning agent memory off removes only the tool description. User instructions are preserved.

## Troubleshooting

### It saved, but the row says "Not in effect"

Check the reason displayed for the affected agent. For "**Cannot apply because its config is not readable**", check that agent's configuration file is not broken.

### "Over the limit. Shorten it to save." appears

It is over 8192 bytes. Move repository-specific guidance that does not need to apply to every session into the repository's `AGENTS.md` or equivalent.

### A running session ignores the instructions

Restart the session so the agent reads the current instructions. For lcpp, changes apply from the next turn.

## Related

- [Bring your Claude Code setup](bring-claude-setup.md): skills, hooks and subagents
- [Set how memory is used](../memory/settings.md): configuration for memory shared across agents
- [Call a skill or a command](../sessions/skills.md#skills-agent-fleet-installs): the `af-` skills that carry the policy's procedures
- [Choose an agent](choose.md)
