---
audience: "Tenant administrators who want to check who changed what in their tenant"
source_of_truth: "The Console's Tenant settings → \"Operations\" → \"Audit\", and the Control Plane's audit log"
---

# Read the audit log

English | [日本語](audit.ja.md)

Review the time, actor, target, and action for changes in your tenant, including irreversible operations such as offboarding a member or destroying a workspace. Tenant administrators can view members, sessions, audit records, and running time for their own tenant. Deployment administrators can view this information across the deployment.

## Open the audit log

1. Open "**Tenant settings**" from the account menu at the top right.
2. Under "**Operations**" on the left, choose "**Audit**".

![Audit in Tenant settings. A search box, the refresh button and a count at the top; below them, records in four columns: time, action, actor and target](../assets/admin-audit-en-light.webp)

Each row represents one operation.

| Column | Description |
|---|---|
| Time | Time of the operation |
| Action | Action name, such as `git.commit` or `session.create` |
| Actor | Email address, external MCP client, or the system (for example, for auto-stop) |
| Target | Affected file, repository, session, or member |

## Search and refresh

- Enter an action, target, or user in the search field to search all records, including older entries. An empty result means no records match.
- The Console shows up to 200 records, newest first. A notice appears if there are more matches than the Console can show. Narrow the search to find older records.
- Press the refresh button to reload records. The Console does not refresh automatically.

The Console shows summary information. To read details such as deleted items or error messages, use `tail_audit` from an MCP client connected as a tenant administrator. It returns up to 500 records with details.

## Recorded actions

Only operations that change state are recorded.

| Action prefix | Events |
|---|---|
| `fs.*` | File uploads, creation, renames and deletes |
| `git.*` | Commits, checkouts, fetches and so on |
| `repo.*` | Repository clones, creation and deletes, and the delete lock (`repo.lock`) |
| `session.*` | Session creation, fork, delete, move and sharing, the spend cap (`session.spend_cap`) and the delete lock (`session.lock`) |
| `connection.*` | Credential saves, deletions, and completed sign-ins (one record for the call that completes each sign-in) |
| `mcp.*` | MCP servers created, updated, deleted, and their secrets (personal registrations and tenant distributions), outside apps' OAuth connections, and members' answers to MCP confirmation cards (`mcp.elicitation`: the server and tool, accept or decline, and the session when it is known) |
| `inbox.*` | Inbox request events, including sending, accepting, declining, and completing requests |
| `membership.*`, `member.*` | Members added and removed, roles, limits |
| `tenant.*`, `limit_board.set` | Tenant settings changes (`tenant.external_memory`, `tenant.watch_sources` and so on) |
| `pat.*` | Tokens issued in this tenant, created and revoked |
| `ssh.*`, `tenant.ssh` | Workspace SSH devices registered and revoked, connections opened, closed and refused, and the tenant switch ([Allow Workspace SSH for a tenant](access/workspace-ssh.md#read-the-audit-log)) |
| `workspace.*` | Workspace stop, cleanup, and destruction, Agent unresponsiveness, recovery and auto-stop, and queue-triggered startup requests |

### Queue-triggered startup requests

| Action | Reason for startup request | Detail |
|---|---|---|
| `workspace.queue_settle_wake` | Settle a memo auto-run | Queue category and runs that required startup |
| `workspace.queue_pr_wake` | Read pull requests that a waiting memo depends on | Queue category and runs whose pull requests are read |

Both actions request startup of a stopped workspace and use actor `system`. The record describes the request, even if the workspace fails to start.

### Record details

- Secret values are excluded. A credential row's target is the Git host, variable name, or MCP server ID.
- A write that returns a workspace error has no audit record.
- When a tenant or deployment administrator changes tenant settings, the record belongs to the affected tenant.

## Excluded data

- Read-only operations, such as viewing a file or browsing a list, leave no audit record.
- Terminal input and output, including typed commands, are excluded because they can contain passwords and tokens.
- Inbox request bodies are excluded.

## Audit records for irreversible operations

For the operations below, a `<action>.requested` row (for example `workspace.destroy.requested`) is written before the operation runs, and a second `<action>` row when it ends.

- Cleaning a home, deleting a home's backups, destroying a workspace
- Removing a member, deleting a member for good, deleting a tenant
- Terminating a pool slot, purging an inference engine model's files
- Deleting a tenant sign-in method, deleting and renaming a built-in repository

| Result | Meaning |
|---|---|
| A result row after `.requested` | The operation ended. The result detail shows what it did and which items it could not remove. |
| `.requested` with no result row | The result record was lost. Check the target to see whether the operation took effect. |
| The operation was refused with "the audit log could not record who asked for it" | The operation did not run. Retry after the database recovers. |

## Related

- [Read running time and cloud cost](usage.md): who used how much workspace time
- [Roles — who may do what](../ref/roles.md): what tenant and deployment administrators can do
