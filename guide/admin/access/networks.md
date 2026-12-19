---
audience: "a tenant administrator who wants the tenant used only from the company network or other known places"
source_of_truth: "the Console's tenant settings, Sign-in › Allowed networks"
---

# Restrict tenant access by network

English | [日本語](networks.ja.md)

Restrict tenant access to known IP address ranges, such as a company network. The sign-in page remains reachable from outside the list. Users can sign in from those addresses, but tenant content remains inaccessible.

## Configure allowed networks

By default, users can access the tenant from any address that can reach the deployment.

1. Open "**Tenant settings → Sign-in → Allowed networks**".
2. Check "**Your address, as this deployment sees it**".
3. Under "**Allowed networks**", enter comma-separated CIDR ranges or individual IPv4 or IPv6 addresses.
4. Confirm that the list includes the range you are connecting from and press "**Save**".

![The "Source networks" screen: two ranges in "Allowed networks", then "Your address, as this deployment sees it" and notes on what the restriction covers](../../assets/admin-networks-en-light.webp)

> [!WARNING]
> Verify that the displayed address is in the list before saving. If access is blocked, tenant administrators also lose access to this screen. A deployment administrator can correct the entry because this restriction does not apply to that role.

- To remove the restriction, clear "**Allowed networks**" and save. The Control Plane checks the source address detected by the deployment.

## Scope and enforcement

- Workspace SSH connections follow this rule too, at every sign-in and every connection ([Allow Workspace SSH for a tenant](workspace-ssh.md#network-rules)).
- MCP and built-in Git requests originate in a member's workspace and are outside the restriction. To revoke access to them, [remove the member](../members/remove.md).
- Each tenant applies its own rules to users who belong to multiple tenants.
- For each request, the Control Plane validates the session and checks the detected source address against the list before granting access to tenant content. To block traffic before it reaches the Control Plane, ask a deployment administrator to configure the load balancer.
- "**MCP OAuth**" on the same screen controls [OAuth connections from external apps](../mcp-distribute.md#stop-outside-apps-from-connecting-with-oauth).

## Troubleshooting

### The source address cannot be determined

The Control Plane cannot tell where requests come from, so no rule can be applied.
Ask the deployment administrator to verify the trusted proxy count before entering a range. The message identifies the setting.

### Saving is blocked because a proxy is undeclared

When a proxy in front of the Control Plane is undeclared, every request appears to come from that proxy. Saving is blocked because allowing the proxy address would give every user access.
Contact the deployment administrator.

## Related

- [Configure sign-in methods](signin-methods.md)
- [Tenant administration overview](../overview.md)
