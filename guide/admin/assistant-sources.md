---
audience: "Tenant administrators who decide whether the Assistant may read members' MCP servers"
source_of_truth: "The Console's Tenant settings → \"Operations\" → \"Assistant sources\", and the Workspace Agent"
---

# Allow MCP servers as sources of the Assistant

English | [日本語](assistant-sources.ja.md)

Decide whether the Assistant may read MCP servers that members turn on as sources, such as a calendar, a mailbox or a ticket system. This switch is separate from [watch sources](watch-sources.md).

## Tenant policy

| Setting | Behavior |
|---|---|
| "**Block**" (default) | No workspace reads a source, whatever was saved before. |
| "**Allow**" | Members' MCP sources may be read. |

1. Open "**Operations**" → "**Assistant sources**" in Tenant settings.
2. Select "**Allow**" or "**Block**". The setting is saved immediately.

Each change is recorded in the audit log as `tenant.assistant_sources`, with `enabled=true` or `enabled=false` ([Read the audit log](audit.md)).

Members then turn servers on in Settings → "**Assistant**" ([Turn on an MCP server](../user/chat/assistant.md#turn-on-an-mcp-server)).

## What happens with what a source returns

- The daily summary and "**New summary**" read the sources. The results go to a model in a call of their own, apart from the call about Agent Fleet's own facts, so a model cannot pass off a mail as coming from somewhere else. It goes to the destination the first message named.
- A record that holds what looks like a credential, a signed link included, is not shown and not sent.
- From them the Assistant suggests work. The only way to act on a suggestion is the launch dialog, and a draft stops working once the record it came from has changed or can no longer be checked.

## What a source is allowed to do

- A member turns a server on for the Assistant; that is the consent, and reads then start without a confirmation each time. It is bound to the server's definition and to the model it was shown with.
- A model chooses each server's tools and arguments, from the server's tool definitions and the member's words only. It never sees what a read returned, so no argument comes from a result. It is asked to choose lists and searches, but Agent Fleet cannot guarantee that a chosen read does not open a single item.
- A tool that declares it writes is refused. One that declares nothing is left out until the member allows it. The declaration is the server's own word, so a sign-in with limited access is the safer choice.
- What was chosen is chosen again when the words, an allowed tool, its sign-in or a tool's definition changes. A choice made without a change by the member is made at most once a day for a server, and all choices have a daily limit against loops.
- When the server's definition or the model changes, the chosen reads stop until the member agrees again.
- A local (stdio) server and a server with a key in a header are read only when a new summary is asked for, never for the daily summary.
- One summary makes at most ten of a member's chosen reads; sources saved with the earlier form are counted apart. A call lasts at most 10 seconds and a result is at most 256 KiB. After five failures in a row a source pauses. A server that asks for a confirmation is cut off.
- Raw results stay in the member's workspace and are replaced by the next read. They do not go into notifications or logs, and the Control Plane does not store them.
- Turning the switch off reaches each workspace with the same five-minute fetch as distributed MCP servers, and drops a call that is running.

## Related

- [Distribute an MCP server to everyone](mcp-distribute.md)
