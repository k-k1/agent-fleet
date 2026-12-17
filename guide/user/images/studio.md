---
audience: "anyone who wants to refine image prompts in conversation with an agent"
source_of_truth: "the Console's image generation pane (the studio)"
---

# Finish an image in the studio

English | [日本語](studio.ja.md)

Attach an agent to a studio to refine the image generation form (the draft) through conversation. Instructions such as "read `docs/chars/aoi.md` and place her in a harbor at dusk" or "make it darker" let the agent read your files and update the draft directly.

## Overview

| User action | Agent action |
|---|---|
| Attach an agent to the studio. | Receives its role prompt and reads the draft through the studio tools. |
| Describe the desired image or changes. | Reads reference files and updates the prompt and parameters. |
| Request a trial run in conversation. | Runs a single trial of the current draft, only when asked. |
| Share feedback on generated results. | Applies feedback to the next draft revision and updates knowledge notes when asked. |

- **Only you press the generate buttons.** The agent never launches multiple batches autonomously.
- Generating runs through the same queue described in [Generate images](generate.md).

![The image generation studio. Left, the conversation with the agent and a "Draft updated" card; middle, the draft with the prompt outlined and the negative locked; right, the latest trial, the queue and the finished pictures](../../assets/images-studio-en-light.webp)

## Prerequisites

- The image generation pane is available ([Generate images](generate.md#prerequisites)). Studios work whenever the deployment's image engine and models are available, even if the **Image generation** toggle for sessions is off.
- Commit any reference files the agent needs to read. Uncommitted files are not visible inside a Git worktree.

## Attach an agent

Start from either location:

| Entry point | Action |
|---|---|
| Image generation pane | Press "**Attach an agent**". |
| Repository or worktree entry in the Sessions view (▼ menu or right-click) | Select "**Start an image studio**" to open a new studio in that directory. |

Configure the session options in the dialog as you would for a regular session:

| Field | Configuration |
|---|---|
| Execution method | Choose "**Terminal (CLI)**" or "**Managed**". |
| Agent, "**Agent model**", effort, permission prompts | Same as starting a regular session. |
| "**Image model**" | Select the draft's model. Prompt conventions differ by model, so an image model is required before starting. |
| "**Place (repository or space)**" and subfolder | Directory where the agent reads reference material. You can choose "**Home (no repository)**", a new space, or an existing space (a new space is the default without a repository). Spaces with an active session are listed but disabled. |
| "**Open in a worktree**" | Default depends on the directory type (see below). |

- **Model routes**: The dialog names no model route. While the organization restricts routes, an agent that needs a route named (such as Claude Code) is offered only when you saved a usable default route for it in **⚙ Settings → Agents**.
- **Saved defaults**: If the AWS profile or llama.cpp endpoint that default names is gone, the dialog says so. With a Bedrock default, the dialog asks for the model the route runs on: a Bedrock model ID for Claude Code on your AWS profile, one of the listed models on the organization-provided route, or an `amazon-bedrock/` model for OpenCode.
- **No initial prompt box**: The studio sends the initial role prompt automatically. Until delivery completes, the pane displays "Sending the agent its role…"; "**Resend**" appears only if delivery fails.
- **Same as last time**: Previous selections fold into one "**Same as last time**" entry for quick launch.
- Opening the pane alone does not create a session. If session startup fails, the studio and draft remain intact.

### Supported agents and execution methods

Some agents cannot yet report which studio session they belong to, restricting available combinations:

| Message shown | Affected combination |
|---|---|
| "Not under Managed: another session in the same folder could rewrite the draft (Terminal works)" | `opencode` under Managed |
| "Under Managed the session cannot be told apart yet; Terminal only for now" | `copilot`, `cursor`, and `kiro` under Managed |
| "Not yet: it cannot reach the studio's tools" | Agents not yet supported by studio tools |

See the "Bound to an image studio" row and footnote in the [Agent reference](../../ref/agents.md) for the full compatibility matrix.

### Worktree behavior

- **Regular clones**: Open in a new Git worktree by default so the agent can reliably identify its studio.
- **Worktree entries**: Open directly in that worktree.
- **Non-worktree locations**: Home, spaces, and directories that cannot create worktrees run without a worktree.
- **Disabling worktrees**: Only Terminal (CLI) sessions and `lcpp` allow turning off worktrees. Other combinations display "This combination needs a worktree to tell the session apart."

### Switch agent

Use "**Switch agent**" at any time to bind the studio to another session (for example, switching from `sonnet` to `opus` or from `claude` to `codex`).

- The current session stops and the new session binds to the studio.
- Drafts, edit history, and versions belong to the studio and are preserved.
- Opening a session bound to a studio opens the studio pane rather than the regular mirror.

## Refine the draft in conversation

The pane uses three columns: conversation on the left, draft in the middle, and results and history on the right. In narrow panes, these collapse into "**Chat**", "**Settings**", and "**Results**" tabs.

| Field | Editable by |
|---|---|
| Prompt, negative, `steps`, `cfg`, `sampler`, `scheduler`, `clip skip`, `guidance`, `shift`, size, LoRAs, operation, reference images, "How much of the input to change" | Agent and user |
| Model, `seed` and seed policy, pictures, `batch_size`, "Full steps", output folder, label, mask, locks | User only |

- Fields modified by the agent remain outlined until you edit them or run a trial or batch ("**Outlined fields were changed by the agent**").
- The agent can suggest switching models, but only you can change the model because doing so changes supported fields, default sizes, and startup wait times.
- After you switch models, the agent rewrites the prompt to fit the new model's syntax.
- Each agent update posts a "**Draft updated**" card in the conversation.

### Lock a field

Click the lock toggle (🔒, "**Lock (keep the agent from changing it)**") on any field.

- Writes from the agent to a locked field are rejected for that field alone, and the agent receives the reason.
- Fields are never locked automatically.

### Mobile layout

- While typing, headings, tabs, and suggestion chips hide so the draft strip (the first line of the prompt and "**Trial run**") remains above the keyboard.
- The "N pictures are ready" banner remains beneath the tabs until you view the results or dismiss it.

## Trial runs and enqueueing

| Action | Allowed for |
|---|---|
| Trial run | User and agent |
| Enqueue N pictures | User only |

- An agent's trial renders **one image of the exact draft currently on screen**; the agent cannot override trial parameters.
- Disable agent-triggered trials with "**Let the agent run a trial**" (on by default) under the gear icon's "**Studio settings**". Changes take effect on the agent's next trial attempt; while off, the agent is informed that trials are disallowed.
- Inside a studio session, the `generate_image` tool is disabled so all generation goes through the studio pane. Built-in CLI image tools (such as `codex`'s built-in tool) are outside this restriction.

## History and versions

| Record | Behavior |
|---|---|
| "**Edit history**" | Logs each draft modification with timestamp, author, and before/after values. Press "**Back to this point**" to restore. |
| Versions | Captures a snapshot of the draft whenever "**Trial run**", "**Enqueue**", or an agent trial is triggered. Edits alone do not create versions. |
| "**This studio's pictures**" | Lists generated images newest first, each linked to the version that produced it. |

- "**Back to this point**" is also available directly on "**Draft updated**" cards in the conversation.
- Restoring an earlier state never erases history; the restore itself is recorded as a new entry. Because restoring is a user action, locked fields revert as well while keeping their locks active.

Each image in "**This studio's pictures**" provides three buttons:

| Button | Behavior |
|---|---|
| "**Back to this picture's settings**" | Restores the draft that produced that image. |
| "**Use as reference**" | Sets that image as the reference input for the next edit. |
| "**Fix this part**" | Switches the operation to inpaint on that image and opens the mask painter. |

## Manage multiple studios

Create as many studios as needed and switch between them using "**Studio**" at the top of the pane.

- "**+ New studio**" ("**New image studio**" in the command palette) opens an empty studio in an adjacent pane (or the current pane on mobile).
- Unnamed studios are labeled with their creation timestamp (for example, `Studio 9/27 14:05`). Rename studios from the gear menu.
- "**Delete studio**" deletes the draft, edit history, and versions. **Generated images are preserved.**
- Results and trial slots display only jobs triggered from the active studio.
- Selecting "**Open in image generation**" in any image's properties creates a new studio pre-populated with that image's settings.

## Grow the knowledge notes

Each model and model family has a shared note file maintained by you and the agent. Open it from "**Notes**" in the pane.

| Section | Contents |
|---|---|
| Summary | Short overview returned whenever the studio state is read. |
| Settings | Parameters that produced good results. |
| Prompts | Effective prompt patterns. |
| Records | Dated observations appended over time. |

- Notes are stored under `~/imagegen-knowledge/` as `families/<family>.md` and `models/<model>.md` (by family and model ID). Because this sits outside `~/repos`, Recreate preserves these files.
- The agent writes to notes only when explicitly asked to remember something or given feedback on a result, and only to the note for the active model or its family.
- You manage deletions directly: notes are plain Markdown files editable from the file tree.
- In deployments where the file tree hides the home directory, edit all four sections in the pane's "**Notes**" view.

## Troubleshooting

### The chat input box is disabled

No image model is selected. Choose an image model first (at the top of the "**Settings**" tab on narrow screens).

### "Could not send the agent its role"

The initial role message failed to deliver. Press "**Resend**".

### The agent cannot read reference files

The studio is running in a worktree and the files are not committed yet. Commit the files, then ask the agent to read them again.

### The agent does not modify a field

That field is locked or restricted to user edits. The agent receives the reason and reports it in conversation; unlock the field or update it manually.

## Related

- [Generate images](generate.md): detailed reference for form fields, trials, enqueueing, and editing
- [Use the image gallery](gallery.md): browse generated images in one place
- [Agent reference](../../ref/agents.md): agents compatible with image studios
