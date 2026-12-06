---
audience: "someone who has just become their team's tenant administrator"
source_of_truth: "the Console's tenant settings (if a screen disagrees with this guide, the screen is right)"
---

# Tenant administration overview

English | [日本語](overview.ja.md)

Use "**Tenant settings**" in the Console to manage members, resources, sign-in methods, and defaults. This page explains how to open Tenant settings, which permissions each administrator role has, and which controls to check when getting started.

## Tenant settings scope

Agent Fleet grants tenant access based on the member roster and provisions a workspace when a member signs in. Tenant settings show workspace metrics and report conditions such as low home disk space or installation failures.

Configured sign-in methods and allowed networks restrict access to the tenant. Agent Fleet applies team defaults, such as branch naming and the default agent, to each member's workspace and Console.

Tenant administrators can view members and sessions in their own tenant only. Use "**Settings**" for personal work and "**Tenant settings**" for team administration.

## Open tenant settings

Select "**Tenant settings**" from the account menu in the upper-right corner. The account menu button shows the signed-in email address.

- "**Tenant settings**" appears only for tenant administrators.
- "**Settings**" in the same menu opens personal settings.
- "**Admin**" appears only for deployment administrators.

The sidebar groups settings into Tenant, Sign-in, Integrations and Operations.

## Administrator responsibilities

Tenant administrators manage settings within their tenant, including the full member removal process. Deployment administrators manage settings that span tenants and approvals for changes that could prevent sign-in.

| Responsibility | Role |
|---|---|
| Adding and removing members, and the steps of removing one | Tenant administrator |
| Per-member session limits, home size, and the machine a member's workspace runs on (where the deployment offers it) | Tenant administrator |
| Force-stopping a workspace; reading the audit log, running time and cloud cost | Tenant administrator |
| Which members may use the inference engines (within what the deployment administrator allows your tenant), and taking models in when allowed | Tenant administrator |
| Whether the tenant uses the limit board | Tenant administrator |
| Distributing MCP servers, MCP OAuth connections, and allowing members' memory to be used from outside | Tenant administrator |
| Branch naming rules and the default agent for new members | Tenant administrator |
| Registering a sign-in method, allowed networks, integration OAuth apps | Tenant administrator (sign-in methods require approval) |
| Creating tenants, tenant-wide limits and idle auto-stop, granting admin rights | Deployment administrator |
| Changing the sign-in rules, approving a sign-in method, whether your tenant may use the self-hosted engines | Deployment administrator |
| Egress control, the speech engine, the shared dictionary, MCP sign-in hosts, the development OIDC IdP | Deployment administrator |
| Backups, upgrades, host incident response | Deployment administrator |

What each role may do is listed in [Roles and what they may do](../ref/roles.md).
For tasks that require deployment administrator permissions, see the [operator's guide](../operate/README.md).

## Initial checks

1. Confirm that "**Tenant settings**" appears in the account menu. If it is unavailable, ask a deployment administrator for access.
2. Under "**Operations → Members**", review the [member roster](members/roster.md).
3. Under "**Tenant → Limits & idle**", review the active limits. Tenant-wide limits are read-only for tenant administrators.
4. Review "**Audit**" and "**Running time**" under "**Operations**" to establish a baseline for later comparisons.

For routine monitoring, check "**Sessions**" each morning and export "**Running time**" at the end of each month.

## Related

- [Add a member](members/add.md)
- [Configure sign-in methods](access/signin-methods.md)
- [Roles and what they may do](../ref/roles.md)
