---
audience: "users who want assistants for file translation or purpose-built workflows"
source_of_truth: "the Console's file context menu, the Create assistant screen, and the Settings > AI assistance screen"
---

# Use translation and purpose-built assistants

English | [日本語](purpose-assistants.ja.md)

Right-click any file to have an assistant translate or summarize it, or create custom assistants with a defined role and tone for recurring tasks. Configure workspace-wide helpers such as title and reply suggestions under [Settings › AI assistance](#set-up-ai-assistance).

## Translate or summarize a file

1. Right-click the file in the "**Files**" view of the left pane.
2. Select "**Translate with assistant**" or "**Summarize with assistant**".
3. A new chat opens with the request and file path prefilled in the input box. Review and send.

| Option | Output |
|---|---|
| Translate with assistant | Returns only the translation. Direction (Japanese ↔ English) is inferred from the source text, preserving Markdown formatting. |
| Summarize with assistant | Returns bulleted key points in the same language as the source file. |

- Translation ignores "**Reply language**" under **⚙ Settings → Assistant**; direction always follows the source text.
- To write translations to a new file or process large files in sections, use a session instead ([Start a session](../sessions/start.md)).
- Translating session replies into your display language is handled separately ([Read an answer in your own language](../sessions/translate.md)).

## Make your own assistant

1. Click **+** in the "**Assistants**" view and select "**Create assistant**" at the bottom of the list.
2. Fill in the fields below and click "**Create**".
3. Select the new assistant from the **+** list to start a chat. Use the pencil button to edit or the trash button to delete (existing conversations are preserved after deletion).

![The "Create assistant" dialog with Name, Description (greeting shown at start), Icon, Agent, Model (optional), Read-aloud voice, Persona (system prompt), Tool permissions, MCP servers (optional) and Knowledge directories](../../assets/chatpages-create-en-light.webp)

| Field | Value |
|---|---|
| Name | Display name shown in the assistant list. |
| Description (greeting shown at start) | Self-introduction shown before the conversation starts. Summarize in one line what it can do. |
| Icon | Icon shown in the assistant list. |
| Agent | CLI used to generate responses. |
| Model (optional) | When empty, uses the model configured for that agent under "**Assistant models**" in **⚙ Settings → Assistant**. |
| Read-aloud voice (optional) | Voice used when reading this assistant's responses aloud. |
| Persona (system prompt) | Role, tone, and rules to follow. Leave empty for a general-purpose assistant. |
| Tool permissions | Access scope selected from the table below. |
| MCP servers (optional) | MCP servers attached to this assistant's chats, including built-in integrations and servers registered via [Add an MCP server to your sessions](../integrations/mcp-servers.md). |
| Knowledge directories (optional, one per line) | Absolute container paths to directories containing reference documents. |

For example, a translation assistant can use `"Send me text and I'll translate between Japanese and English."` as the description and `"You are a technical-document translator. Return only the translated text."` as the persona.

### Choose the tool permissions

| Tool permissions | Capabilities |
|---|---|
| None | No access to Agent Fleet. Sufficient for translation and summarization. |
| AF read | Reads your workspace's session list, states, and outputs (read-only). |
| AF write | In addition to reading, sends prompts to sessions. Grant only to trusted workflows. |

This choice is about Agent Fleet itself. The servers under "**MCP servers (optional)**" are separate: they are attached whatever you choose here.

The built-in Fleet Operator uses "**AF write**" ([the Fleet Operator](../fleet/operator.md)).

## Set up AI assistance

Configure workspace-wide assistance features across session chats, assistants, and the file viewer under **⚙ Settings → AI assistance**. Agents and models selected here run helper tasks such as title generation and translation; conversational assistants use the settings under **⚙ Settings → Assistant**.

| Setting | Description |
|---|---|
| Agent priority | Order of CLIs for assistance generation. Unconnected or rate-limited CLIs are skipped, and a request hitting a limit retries once on the next CLI. |
| Model for short labels | Model used for titles, branch names, and reply suggestions. |
| Model for prose | Model used for editor edit suggestions and work-plan updates (defaults one tier higher than short labels). |

- Because assistance runs frequently, you can prioritize fast, inexpensive CLIs separately from your interactive assistant settings.
- "**Recommended (currently: …)**" shows the resolved model. For `codex` and `agy`, the recommended short-label model is the lowest-priced listed model.
- `muse` uses its newest non-contributor model; if the model list cannot be read, assistance generation is skipped.

### Turn each feature on or off

"**Features that use AI assistance**" displays one card per feature. Disabled features hide their buttons from the UI.

| Feature | Where used |
|---|---|
| Session title suggestion | Automatic title suggestions after a few turns, and "**Ask AI to suggest**" under "**Rename**". |
| Chat title suggestion | "**Ask AI to suggest**" under "**Edit title**" in assistant chats (no automatic suggestion). |
| Branch name suggestion | Creating worktrees or renaming branches. |
| Reply suggestions (session) | The ✨ button in the session mirror input box (consumes tokens only when clicked). |
| Reply suggestions (chat) | The ✨ button in the assistant input box (configured independently of sessions). |
| Edit suggestions (editor) | Suggests replacement diffs in the file editor from a selection and prompt. |
| Work-plan update | The "**Refresh**" button in an assistant's work plan. |
| Answer translation (mirror) | The "**Translate**" button on session replies written in a language other than your display language ([Read an answer in your own language](../sessions/translate.md)). |

- Each card can override the agent (default: "**Auto (priority order)**"). Selecting a specific agent also unlocks model selection for that feature.
- **Currently uses: …** shows the active agent and model for that card.
- "**Answer translation (mirror)**" includes "**Translate automatically**", which translates incoming replies in open sessions as soon as a turn completes. Off by default, it is the only translation option that consumes tokens automatically.
- History-based reply suggestions are a separate non-AI feature ([Use reply suggestions](../sessions/reply.md#use-reply-suggestions)).

## Related

- [Ask an assistant](assistant.md): starting chats, compaction, and work plans
- [Read an answer in your own language](../sessions/translate.md): translating session replies
- [Add an MCP server to your sessions](../integrations/mcp-servers.md): registering MCP servers for assistants
