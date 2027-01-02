---
audience: "Tenant administrators who decide whether the Assistant may read members' MCP servers"
source_of_truth: "The Console's Tenant settings → \"Operations\" → \"Assistant sources\", and the Workspace Agent"
---

# Allow MCP servers as sources of the Assistant

English | [日本語](assistant-sources.ja.md)

Decide whether the Assistant may read MCP servers that members pick as sources, such as a calendar, a mailbox or a ticket system. This switch is separate from [watch sources](watch-sources.md).

## Tenant policy

| Setting | Behavior |
|---|---|
| "**Block**" (default) | No workspace reads a source, whatever was saved before. |
| "**Allow**" | Members' saved sources may be read. |

1. Open "**Operations**" → "**Assistant sources**" in Tenant settings.
2. Select "**Allow**" or "**Block**". The setting is saved immediately.

Each change is recorded in the audit log as `tenant.assistant_sources`, with `enabled=true` or `enabled=false` ([Read the audit log](audit.md)).

Members then add sources in Settings → "**Assistant**" ([Add an MCP source](../user/chat/assistant.md#add-an-mcp-source)).

## What happens with what a source returns

- The daily summary and "**New summary**" read the sources. The results go to a model in a call of their own, apart from the call about Agent Fleet's own facts, so a model cannot pass off a mail as coming from somewhere else. It goes to the destination the first message named.
- A record that holds what looks like a credential, a signed link included, is not shown and not sent.
- From them the Assistant suggests work. The only way to act on a suggestion is the launch dialog, and a draft stops working once the record it came from has changed or can no longer be checked.

## What a source is allowed to do

- A source is one server, one tool and fixed arguments, saved only after the member ran exactly that call by hand. No model chooses a server, a tool or an argument.
- Only tools that read can be saved. A tool that declares it writes is refused; one that declares nothing needs the member's statement that it only reads. The declaration is the server's own word, so credentials that can only read are the safer choice.
- A source stops when the server definition, its sign-in or the tool's definition changes, until the member runs it by hand and saves it again.
- A local (stdio) server and a server with a key in a header are read only when the member presses "**New summary**", never for the daily summary.
- A call lasts at most 10 seconds and a result is at most 256 KiB. After five failures in a row a source pauses. A server that asks for a confirmation is cut off.
- Raw results stay in the member's workspace and are replaced by the next read. They do not go into notifications or logs, and the Control Plane does not store them.
- Turning the switch off reaches each workspace with the same five-minute fetch as distributed MCP servers, and drops a call that is running.

## Related

- [Distribute an MCP server to everyone](mcp-distribute.md)
