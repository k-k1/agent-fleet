---
audience: "whoever defends the deployment (IT / SRE with a shell on the host and the deployment administrator role)"
source_of_truth: "`SECURITY.md` (the threat model and the list of residual risks); the operating steps are this page"
---

# Understand the threat model and residual risks

English | [日本語](threat-model.ja.md)

Review Agent Fleet’s isolation boundaries and reduce residual risks through operational controls.

For the list of residual risks and their causes, see “Known residual risks” in `SECURITY.md`.

## Isolation boundary

Inside a workspace, the agent CLIs run arbitrary code, and skipping tool approval is the default.
The boundary is drawn on the assumption that a member's session runs untrusted code.

| | Trust | What it protects |
|---|---|---|
| Workspace | Low | — |
| The Control Plane and the infrastructure under it | High | Other members' data, the infrastructure itself, secrets, exfiltration |

- This boundary exists on the multi-user targets (`docker`, `ecs`, `ecs-ec2`).
- `native` has no such boundary: it has one user, and that user is the operator (`SECURITY.md`, "`docker` and `native`").

### Control Plane privileges

The Control Plane starts the workspaces and hands each its keys; on `docker` it drives the host's daemon through the mounted Docker socket.
So **a compromise of the Control Plane or the infrastructure under it breaks isolation for the whole deployment at once**.

### Per-organization deployments

Separate deployments per organization to contain the impact of a compromise.
On AWS, this isolation holds only when each deployment has its own AWS account.

### Scope of tool approvals

Skipping approval is a default, not a fixture. Members can turn approval back on per agent kind (Settings > Agents) or when they start a session.

- What changes is how likely an accident is, not where the boundary is.
- Only some kinds offer it, the mode can be switched back inside the TUI, and the CLI's own settings are not locked.

Tool approvals reduce the risk of unintended actions. The workspace boundary isolates code execution.

## Mitigate residual risks

| Area | Mitigation |
|---|---|
| Administrative access to the infrastructure | On `docker`, keep the people who can SSH, sudo or run docker on the host to a minimum, and consider fronting the Docker socket with a filtering proxy (such as `tecnativa/docker-socket-proxy`). On AWS, give each deployment its own account and limit its administrators. |
| `AF_MASTER_KEY` | Keep it in a vault separate from the database and the homes, and back it up separately. Never put it in the data directory or a backup archive (by design it is not included). |
| Backups | Limit who can reach the store, and always use encryption at rest. |

- Generating and keeping `AF_MASTER_KEY` is in [Install Agent Fleet](../install.md#2-generate-the-secrets); that a restore needs the same key is in [Back up and restore](../run/backup-restore.md#restore).
- A deployment without a key, what the keys must be and what changing them costs are in [Manage deployment keys](deployment-keys.md).

### Master key protection

By default the key protecting each workspace's credentials is derived from `AF_MASTER_KEY`, so the whole is as strong as that one key.
On AWS the key can be held by KMS ([Put the keys at rest on AWS KMS](../keys/kms.md)).

## Report a vulnerability

Report vulnerabilities through the private reporting channel. Public issues can expose other deployments to attack before a fix is available.

- See "Reporting a vulnerability" in `SECURITY.md` for the reporting channel and the information to include.
- See "Supported versions" in the same file for the versions that receive fixes.

## Related

- [Manage deployment keys](deployment-keys.md): what the keys must be, a deployment without a key, values stored before the key
- [Control outbound traffic](egress.md): narrow what can leave a workspace
- [Revoke access and transfer the super_admin role](offboarding.md)
- [Self-hosting at a glance](../overview.md): what the operator is responsible for
