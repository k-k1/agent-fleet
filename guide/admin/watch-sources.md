---
audience: "Tenant administrators who decide whether members may use their own MCP servers for watches"
source_of_truth: "The Console's Tenant settings → \"Operations\" → \"Watch sources\", and the workspace's watch engine"
---

# Allow MCP servers as watch sources

English | [日本語](watch-sources.ja.md)

Allow members to register their MCP servers as sources for the `watch` tool. Sessions can then receive events from systems outside the built-in sources, such as a ticket queue or an internal deployment tool.

## Tenant policy

| Setting | Behavior |
|---|---|
| "**Block**" (default) | Prevents members from enabling watch sources and pauses existing sources. |
| "**Allow**" | Lets members enable watch sources for individual servers. |

The workspace watch engine periodically calls the servers members select. The default policy blocks member-selected code from running through the engine until the tenant allows it.

## Configure watch sources

1. Open "**Operations**" → "**Watch sources**" in Tenant settings.
2. Select "**Allow**" or "**Block**". The setting is saved immediately.

!["MCP servers as watch sources". Below the explanation, the Allow / Block switch, followed by a line on the current state](../assets/admin-watch-sources-en-light.webp)

Each member must opt in by turning on "**Watch source**" under "**Advanced**" → "**Used by**" for each server in **⚙ Settings → Connections → "MCP servers (used by sessions)"**.

Each change is recorded in the audit log as `tenant.watch_sources`, with `enabled=true` or `enabled=false` ([Read the audit log](audit.md)).
Only tenant administrators and the deployment administrator can switch it.

## Eligible servers and runtime limits

- Only servers registered by the member are eligible. Tenant-distributed servers are excluded.
- A source's events reach only that member's own sessions (or the member), as quoted data. They are not sent to other members, other workspaces or the Control Plane.
- The workspace calls a source with at most 20 subjects at a time, each subject at most once a minute, and at most 10 seconds per call.
- After five failures in a row, or 20 malformed replies in a row, the source pauses. It resumes when the member edits the server or enables it again.
- A local (stdio) server starts with a restricted environment containing `PATH`, `HOME`, `LANG`, `TMPDIR`, and its own variables.

## Behavior when watch sources are blocked

- Each workspace receives the setting through the same five-minute fetch as distributed MCP servers.
- Existing sources pause within five minutes and remain registered. They resume when the tenant returns to "**Allow**".
- If the policy cannot be read, the workspace uses its last known setting. Without a cached setting, it runs no watch sources.

## Related

- [Add an MCP server to your sessions](../user/integrations/mcp-servers.md#use-a-server-as-a-watch-source): the member's setting
- [PR watches from sessions](../user/fleet/pr-feedback.md#pr-watches-from-sessions): how the `watch` tool is used
- [Distribute an MCP server to everyone](mcp-distribute.md)
