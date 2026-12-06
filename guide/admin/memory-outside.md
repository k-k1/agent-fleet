---
audience: "Tenant administrators who decide whether members' memory may reach agents outside Agent Fleet"
source_of_truth: "The Console's Tenant settings → \"Operations\" → \"External memory access\", and the Control Plane's /mcp and /mcp/memory"
---

# Allow memory use from outside

English | [日本語](memory-outside.ja.md)

Control whether members can access their Agent Fleet memory from external agents such as a local Claude Code installation or claude.ai.

## Tenant policy

| Setting | Behavior |
|---|---|
| "**Allow**" (default) | Lets members choose read-only or read-write access in their settings. |
| "**Block**" | Hides memory tools from all member tokens and connected apps, regardless of member settings. |

External memory access is off by default for each member. Returning the tenant setting to "**Allow**" restores each member's saved choice.

## Data handling

External access sends memory text outside the workspace to the client's model. Credential scanning blocks credentials, but memory text can still contain customer names or internal information. Select "**Block**" to prevent external access to that text.

## Configure external memory access

1. Open "**Operations**" → "**External memory access**" in Tenant settings.
2. Select "**Allow**" or "**Block**". The setting is saved immediately.

!["Memory from outside Agent Fleet". Below the explanation, the Allow / Block switch, followed by a line on the current state](../assets/admin-ext-memory-en-light.webp)

Each change is recorded in the audit log as `tenant.external_memory`, with `enabled=true` or `enabled=false` ([Read the audit log](audit.md)).
Only tenant administrators and the deployment administrator can switch it.

## Behavior when access is blocked

- `/mcp` and `/mcp/memory` list no memory tools (`memory_projects`, `memory_index`, `memory_search`, `memory_read`, `memory_save`, `memory_patch`, `memory_feedback`, `memory_forget`) for any tenant member and reject calls to those tools.
- The restriction applies to previously issued tokens on the next request. A restart is unnecessary.
- Members' settings are kept, so switching back to Allow restores each member's choice.
- Memory inside Agent Fleet (sessions, the Console's agent memory screen) and the other `/mcp` tools remain available as before.
- If the policy cannot be read, for example when the store is unavailable, external clients receive no memory tools.

## Member access requirements

External memory access requires all three settings below.

| Prerequisite | Role |
|---|---|
| Tenant policy set to "**Allow**" | Tenant administrator |
| Read-only or read-write in the member's **⚙ Settings → Agent memory → Settings** | The member |
| The scope (`read`, `write`) of the token or connected app | The member |

Stopping outside apps' OAuth connections altogether is a separate switch ([Stop outside apps from connecting with OAuth](mcp-distribute.md#stop-outside-apps-from-connecting-with-oauth)).
Deployment administrators can disable `/mcp` across the deployment.

## Personal access token lifetime

Deployment administrators set the maximum lifetime of member-issued personal access tokens (PATs) per tenant. The setting is available only to deployment administrators.

- The shorter of the deployment-wide cap and the tenant's cap applies, to newly issued tokens and to existing ones.
- Reducing the cap immediately invalidates tokens older than the new maximum.
- Token creation and revocation are recorded in the audit log as `pat.create` and `pat.revoke`.

To change the tenant's cap, contact a deployment administrator.

## Related

- [Use memory from an external agent](../user/memory/external.md): the member's setting and how to connect
- [Distribute an MCP server to everyone](mcp-distribute.md)
