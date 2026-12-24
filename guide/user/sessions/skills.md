---
audience: "Anyone who wants to invoke skills or slash commands from a session's input box"
source_of_truth: "The input box in the Console's chat view of a session (the mirror)"
---

# Call a skill or a command

English | [日本語](skills.ja.md)

From a session's input box, you can browse and insert any skill or command available to that session. Rather than memorizing names, you can read descriptions and argument hints while picking an item.

## Open the list

Click the button to the left of the input box to open the picker. The button icon reflects the agent's trigger character:

| Agent | Button | Prefix typed at the start of input |
|---|---|---|
| Kinds with a one-character trigger | **`/`** or **`$`** | Same character (full-width `／` and `＄` from Japanese IMEs are also accepted). |
| Pi | **`/`** | `/skill:` (`／skill:` is also accepted). |
| Kinds without a trigger character | **✦** | None (open via the button). |

![The list opened from the "/" button to the left of the input box. /handoff and /proofread are listed with their descriptions, followed by "Show 8 more bundled with the CLI"](../../assets/conv-skills-en-light.webp)

- Each item displays a description, argument hint, and source (**user**, **CLI**, or **shared**).
- When the list also has other items, those bundled with the CLI are collapsed initially; press **"Show N more bundled with the CLI"** to expand them.
- Check the "Skill / command picker" row of the [Agents reference](../../ref/agents.md) to see which agent kinds provide this picker.

For Pi, the launch form and stopped sessions list the workspace guide’s skills. Once Pi is running, its picker also shows the personal skills that Pi loaded from `~/.agents/skills`.

## Pick and send

Selecting an entry **only inserts it into the input box without sending.** Add any required arguments, then submit.

| Key | Behavior |
|---|---|
| **↑↓** | Move through items. |
| **Enter** (or **Tab**) | Insert into the input box. |
| **Esc** | Close the picker. |

## Use a skill written for another agent

Skills in the repository written for a different agent kind are included in the list. Selecting one inserts `"Read ‹file› and follow that skill's instructions."`, enabling agents without native skill loading to follow the same instructions.

## Skills Agent Fleet installs

The skills folders for claude, codex, opencode, and muse contain built-in skills starting with `af-`. These package the workspace policy procedures so agents can consult the relevant guide automatically when needed (they are read by the agent on its own judgment, not invoked manually by you from the picker).

| Skill | When the agent reads it |
|---|---|
| `af-environment` | Checking workspace behavior (what survives stop/recreate, memory limits, missing tools) |
| `af-worktrees` | Touching another session's working directory or sharing dependencies |
| `af-build` | Running JVM or Node builds/tests or recovering from out-of-memory failures |
| `af-browser` | Inspecting UI screens, taking screenshots, or handing off a browser |
| `af-aws` | Running AWS commands under your profile |
| `af-gcp` | Running Google Cloud commands under your profile |
| `af-agent-fleet` | Starting sessions, sending messages, handoffs, adding MCP servers, and similar operations |

- These skills mirror the workspace policy, readable in full under **⚙ Settings → "Agent instructions" → "Read the policy"**.
- They are rewritten on workspace start and whenever you save agent instructions, so manual edits are overwritten. Customize procedures in [your agent instructions](../agents/instructions.md) instead.
- Your own skills—including personal skills starting with `af-`—are never touched.
- These are separate from agent-authored skills starting with `afa-`.

## Restore an archived agent skill

Skills authored by an agent itself (folder names starting with `afa-`) may be archived by the Agent if unused for 30 days (active only when skill curation is enabled; user-written skills are never touched). Archived skills are moved to `.archive/` inside the skills folder rather than deleted.

To restore one, ask any session to `"list the archived skills"` and then `"restore afa-foo"`. The session uses the `skill_restore` tool:

| Request | Action |
|---|---|
| List | Displays each archived skill's name, archive timestamp, and source skills folder. |
| Restore | Moves the skill back under its original name and marks it recently used so the next curation pass does not re-archive it immediately. |

Restore operates only on your own skills folders. If a skill with the same name already exists, it refuses without modifying anything; rename or delete the existing skill first, then try again.

## Troubleshooting

### The list is empty

`"No skills/commands for this session"` means no skills or commands are available to that session. Add personal skills in **⚙ Settings → "Skills"**.

### No trigger button appears

That agent kind does not support the picker. Check the "Skill / command picker" row of the [Agents reference](../../ref/agents.md).

## Related

- [Reply to a session](reply.md): using the input box
