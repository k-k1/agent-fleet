---
audience: "All readers"
source_of_truth: "This table for permissions and the Control Plane for guide distribution"
---

# Roles

English | [日本語](roles.ja.md)

Agent Fleet defines three roles. Unknown roles receive the lowest privileges. New roles require an explicit access scope.

| Role | Console display | Access scope |
|---|---|---|
| member | — (the default; no badge) | their own workspace |
| tenant administrator | "Tenant admin (tenant_admin)" | everyone in one tenant |
| deployment administrator | "super_admin (whole deployment)" | every tenant, and the host |

Tenant administrators usually also work as members. Use **Settings** for personal settings and **Tenant settings** for team administration. The shield-icon **Admin** item appears only for deployment administrators.

## Permissions by role

| Operation | member | tenant admin | deployment admin |
|---|:--:|:--:|:--:|
| Own sessions, repositories and files | ✓ | ✓ | ✓ |
| Own connections and settings | ✓ | ✓ | ✓ |
| See every session in the tenant | — | ✓ | ✓ |
| Force-stop another member's workspace | — | ✓ | ✓ |
| Rotate another member's internal git token | — | ✓ | ✓ |
| Add and remove members | — | ✓ | ✓ |
| Per-member session limits | — | ✓ | ✓ |
| Make a member's home bigger; choose the machine a member's workspace runs on | — | ✓ | ✓ |
| Choose which members may use the self-hosted engines (within what the tenant is allowed) | — | ✓ | ✓ |
| Switch the limit board on or off for the tenant | — | ✓ | ✓ |
| Tenant-wide limits, sizing and idle auto-stop | — | —¹ | ✓ |
| Register a sign-in method for the tenant | — | ✓² | ✓ |
| Approve a sign-in method | — | — | ✓ |
| Sign-in rules (join mode, domains) | — | —¹ | ✓ |
| Restrict where members may connect from | — | ✓ | ✓ |
| Register the tenant's integration app OAuth | — | ✓ | ✓ |
| Distribute integration servers to the team | — | ✓ | ✓ |
| Allow or block outside apps (MCP OAuth) and outside use of members' memory, for the tenant | — | ✓ | ✓ |
| Set the team's branch naming rules and the agent new members are pointed at | — | ✓ | ✓ |
| Read the audit log | — | ✓ | ✓ |
| Running time and cloud cost | — | ✓ | ✓ |
| Egress control, speech engine, shared dictionary, the MCP sign-in hosts, the development OIDC IdP switch, the deployment's colour and label | — | — | ✓ |
| Replace or force-stop slots on `ecs-ec2`, keys at rest (KMS), pausing an idle deployment | — | — | ✓ |
| Allow a tenant the self-hosted engines (llm / image), take models in, API tokens | — | —³ | ✓ |
| Create tenants and grant admin rights | — | — | ✓ |
| Install, upgrade, back up, restore | — | — | ✓ |
| A shell on the host | — | — | ✓ |

¹ Read-only. Tenant administrators can inspect effective values and the reason an operation was rejected.

² Registration requires deployment administrator approval. Adding an organization or changing how accounts are matched returns the sign-in method to pending approval.

³ A deployment administrator can grant model import to tenant administrators through the tenant limits. Model activation, engine modes, engine access, and API tokens remain restricted to deployment administrators.

## Adding administrators

Only a deployment administrator can make someone a tenant administrator.

- The deployment administrator presses **Make an admin of this tenant** under **Permissions** in the member detail, and **Revoke admin** to take it away again.
- The rights they grant apply inside that tenant only; other tenants are not affected.
- A tenant administrator adding people with "Add member" can add plain members (`member`) only.
- A removed administrator who is added back returns as a plain member; only a deployment administrator can make them an administrator again.
- Deployment administrators are set in the deployment's configuration (`SUPER_ADMIN_EMAILS`) and carry a star on the roster.

## Administrator responsibilities

Deployment administrators handle operations that affect multiple tenants or could lock users out of the deployment. These include tenant creation, permission grants, sign-in rules, sign-in method approvals, and egress controls.

Tenant administrators handle operations within their tenant, including offboarding. The sequence is member removal, workspace shutdown, and home directory cleanup.

Deployment administrators also handle backups, upgrades, and host incident response. In many organizations, IT or SRE staff hold this role.

## Guide distribution

Every container receives the same guide. The [user](../user/README.md), [tenant administration](../admin/README.md), [operations](../operate/README.md), and [reference](README.md) sections provide starting points by audience. All roles can follow links within the guide.

Developer documentation, including design notes, decision records, and work journals, is excluded from the distribution.
