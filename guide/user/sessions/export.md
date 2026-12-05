---
audience: "Anyone who wants to save or share a session's conversation as a file"
source_of_truth: "\"Export as Markdown\" in the Console's session ⋯ menu"
---

# Save a conversation as Markdown

English | [日本語](export.ja.md)

Download a session's entire conversation as a Markdown file with your choice of how much tool-call detail to include. Strings resembling tokens or passwords are automatically masked, though you should review the file before sharing it because masking uses pattern matching.

## Export a conversation

From the **⋯** menu of any session that has a conversation, select one of the three options under **"Export as Markdown"**. The workspace converts the conversation to Markdown and downloads the file.

![The "Export as Markdown" part of a session's ⋯ menu: "Conversation only (no tools)", "Tool names only" and "Including tool output"](../../assets/conv-export-en-light.webp)

| Option | Included content |
|---|---|
| **"Conversation only (no tools)"** | Messages, questions, and plans from the user and agent, without tool calls. |
| **"Tool names only"** | Everything above, plus each tool call condensed to one line. |
| **"Including tool output"** | Everything above, plus command output and edit diffs. |

- The **entire conversation** is exported, not only the portion currently loaded in the chat view.
- Thinking blocks and subagent internal exchanges are excluded.
- The workspace must be running, though the session itself may be stopped.

## Output file specification

| Item | Specification |
|---|---|
| File name | `<session>.md`, or `session.md` if the session name looks like a secret |
| Header metadata | Session name, agent, working folder, branch, and export timestamp |
| Footer | Any unanswered question the agent is still waiting on |
| Timestamps | **"Time zone"** from **⚙ Settings → "Display"** (browser time zone by default, matching the chat view) |
| Label language | Console display language, not browser language |

## Secret masking

Strings matching token or password patterns are replaced with `[secret redacted]`. Because pattern matching can miss sensitive values, **inspect the exported file before sharing it**.

## Troubleshooting

### Export failed

The notification reports the error message or HTTP status. If the workspace is stopped, start it and retry the export.

## Related

- [See what a session changed](changes.md): list modified files
- [Read an answer in your own language](translate.md): translate individual agent replies
