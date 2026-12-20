---
audience: "a tenant administrator who decides which model routes the team's members may use, and the deployment administrator who sets the restrictions above"
source_of_truth: "the Console's tenant settings, Operations › Model access, and the admin modal's Deployment › Model access"
---

# Choose which models members may use

English | [日本語](model-access.ja.md)

Configure which model routes members can use. For example, block subscriptions, allow only Amazon Bedrock, or allow metered keys from all but one provider. Blocked routes are hidden from the launch dialog, agent and credential settings, image generation, and the assistant.

## Model routes and policy precedence

A "**route**" is where an agent's model calls go and with which credential: a Claude subscription, an Anthropic API key, Amazon Bedrock through the member's AWS profile, and so on.
Every route has a "**type of credential**" and a "**destination**" (where its prompts go), and a restriction is written with those two:

| Type of credential | Means |
|---|---|
| Subscriptions and logins | A plan or account login (a Claude or ChatGPT subscription, Copilot, Cursor, Kiro, an opencode.ai account) |
| Members' API keys | A metered key the member stores (Anthropic, OpenAI, Gemini, OpenRouter and so on) |
| Members' cloud accounts | Amazon Bedrock through the member's own AWS profile |
| Provided by the deployment or tenant | A route the Control Plane holds the credential for |
| Self-hosted | This deployment's engine, and self-hosted servers you approved |

The destination is who receives the prompts: Anthropic, OpenAI, Google, Amazon Bedrock, this deployment's engine, an approved self-hosted server, and the other vendors.

Each policy can further restrict the policies above it.

| Policy | Owner |
|---|---|
| Operator setting (fixed) | Operator (deployment configuration, read-only in the Console) |
| Restriction for all tenants | Deployment administrator (all tenants) |
| Deployment admin's restriction on this tenant | Deployment administrator (one tenant) |
| This tenant's restriction | Tenant administrator |
| A member's own switches | Individual member |

A route is usable only when all policies allow it.

## Tenant controls

Open "**Tenant settings → Operations → Model access**". The page has three tabs.

| Tab | Purpose |
|---|---|
| "**Overview**" | Available routes and policies that block other routes |
| "**Restrictions**" | Policy configuration |
| "**Provided models & budgets**" | Spending limits for deployment-provided Amazon Bedrock, where available |

Policy propagation timing is displayed above the tabs. Switching tabs preserves unsaved edits. The ● indicator marks a tab with unsaved changes.

## Check route availability

![The Overview tab: "What members can use" lists each agent with ✔ or ✖ and who stops it; "Who restricts what" gives one line per restriction, top first](../../assets/mpol-guide-tenant-overview-en-light.webp)

"**What members can use**" lists each agent, image provider, and assistant chat backend. A ✔ indicates at least one available route. A ✖ indicates that all routes are blocked and the item is hidden.
Expand an entry to see each route's availability and the policies blocking it. Different policies can block different routes for one agent. Hover over a route name to see the ID used in Control Plane rejection messages.

| Status | Meaning |
|---|---|
| ✔ with "Usable on 3 of its 4 routes" | Members see the item with the allowed routes only. |
| ✖ with who stops it | The item is hidden from all members. To restore it, choose at least one route and update every policy that blocks that route. |
| "no approved self-hosted server" on a member's own llama.cpp or custom endpoint | All policies permit the route on approved hosts, but no host is approved. Approve a host on "**Restrictions**" without changing the route policies. |
| Hidden items only, with an explanatory notice | The Control Plane version does not report which routes each agent can use. |
| List unavailable | The Control Plane did not return the list, so availability is unknown. |

Member-level switches, such as a disabled agent, are stored in the member's workspace and are unavailable to the Control Plane.

"**Who restricts what**" lists the operator policy, deployment administrator policies for all tenants and for this tenant, and the tenant policy, in that order. Each entry summarizes the policy, for example "11 of 13 destinations (all but OpenRouter, Sakana AI)".

The tenant policy entry also lists configured self-hosted servers with ✔ or ✖ and identifies any policy that blocks approval.

## Configure tenant restrictions

![The Restrictions tab: "Common choices", "Type of credential" with a line under each type, "Where prompts go", the folded "Individual changes" and the self-hosted servers as rows](../../assets/mpol-guide-tenant-restrictions-en-light.webp)

1. On "**Restrictions**", under "**This tenant's restriction**", optionally select one of the "**Common choices**": "**No restriction**", "**No subscriptions**", "**No plan logins**", "**Amazon Bedrock only**", "**Provided models only**". A preset fills in the fields and displays ✓ while they match it. Existing server entries are preserved.
2. Then set:
   - "**Type of credential**": "**No limit (new ones too)**", or "**Only these**" with the types you allow. Each type says what it covers.
   - "**Where prompts go**": "**No limit (new ones too)**", or "**Only these**" with the destinations you allow.
   - Under "**Individual changes**" (closed until you open it), "**Allowed individually**": a route your types or destinations would forbid, which you still allow. "No subscriptions except Copilot" is the type restriction plus Copilot here.
   - Under "**Individual changes**", "**Blocked individually**": a route your types and destinations would allow, which you still forbid. A route in both lists is blocked.
3. Press "**Save**".

"**Only these**" with nothing ticked allows nothing; it is not the same as "**No limit**".
A ⚠ indicates a restriction at a higher level. Selecting the option cannot enable it for members. Hover over the icon to identify the policy.
Routes are shown by name; hover one for the id the Control Plane's refusals use.
If the Control Plane rejects a restriction, the reason appears above "**Save**" and the edits remain available for correction.
Every save is recorded in the audit log with the restriction before and after ([Read the audit log](../audit.md)).

If someone else saved the same restriction after you opened the page, your save is refused with "Someone else changed this rule after it was loaded", nothing is saved, and your edits stay on screen. Reopen the page to see their version, then redo your change.

## Approve self-hosted servers

Agent Fleet cannot verify member-configured servers, including llama.cpp. When a restriction applies, using such a server requires approval of its host.

1. On "**Restrictions**", under "**Self-hosted servers (host names)**", type an exact host (no wildcard, port or scheme) and press "**Add**". Each entry shows the host status and an × control to remove it.
2. Press "**Save**".

Approval requires all higher-level restrictions to allow the host.

- Model vendor hosts are ineligible for approval.
- The editor rejects link-local addresses (`169.254.0.0/16`, `fe80::/10`) and instance metadata addresses such as `fd00:ec2::254`. An existing entry for one of these addresses stays marked "**Not approved**" until removed and is never sent to workspaces.
- Loopback addresses (`127.0.0.1`, `::1`) are eligible. If a higher-level policy specifies an endpoint list, that list must include the address.

To let members use an approved server, allow "**Self-hosted**" for both the credential type and destination.

## Configure Amazon Bedrock budgets

Some deployments pay for Amazon Bedrock themselves and offer it to tenants as a **provided route**. Where the deployment does not, the "**Provided models & budgets**" tab is not on the page.

![The Provided models & budgets tab: "Usable in this tenant" with the tenant's monthly pool, this month with when it resets and a bar against the pool, then the members' budgets with each member's month](../../assets/mpol-guide-tenant-provided-en-light.webp)

The deployment administrator grants access with a tenant-wide monthly budget pool. The tenant administrator grants member access and sets individual budgets within that pool.

### Source status and usage

- The tab shows **Usable in this tenant** and the monthly pool when access is granted. Without a grant, it shows **not usable yet**. Budgets remain editable and apply when access is granted.
- When the source is "**switched off**" or **not registered yet**, its banner replaces the tenant status and no usable models are listed. A deployment administrator must enable the source and grant access if needed. Saved grants and budgets apply once the source is enabled.
- The usage bar shows spending and reservations for in-flight calls against the monthly pool. The month uses UTC, and the reset time is displayed in local time.
- When a policy blocks "Amazon Bedrock (this deployment)", a banner names the policy. Select "**See restrictions →**" to open the restrictions tab. Members need policy approval even if they have a budget.

The source banner is absent if the Control Plane version does not supply source status or the read fails.

### Member budgets

1. Under "**Who may use them**", choose "**Every member**" or "**Granted members only**".
2. Enter "**Members' monthly budget (default, dollars)**", then press "**Save**".
3. In "**Each member's grant and budget**", tick a member to grant them, or enter a budget of their own (leave it empty for the default), then press "**Save**" on that row.

A member whose budget is zero cannot use the route, and their row says so; with a default of zero, only members with a budget of their own can. Each member's row shows this month against their budget. Amounts are estimates at Bedrock's list price and reset at the start of each month (UTC).
A budget so small that no single call fits is refused, with the reason beside the button; one that fits only calls with a small output is saved with a warning ([Budgets and reservations](../../ref/bedrock-route.md#budgets-and-reservations)).

## Policy propagation

- A change reaches members' new launches within 30 seconds.
- A running session on a newly blocked route stops within 30 seconds plus one reconciliation cycle.
- An offline workspace applies changes after its next successful policy fetch. If the member is already restricted or the deployment has a policy ceiling, new launches are rejected after 15 minutes without a successful fetch. Running sessions continue during the outage.
- A stored credential whose every route is forbidden is kept, not deleted, and is hidden from the member. Loosening the restriction makes it usable again without signing in again.

## Enforcement scope

Model access policies apply to launches managed by Agent Fleet. Members can still sign in to a model and run it manually from their workspace terminal.

## Deployment controls

Open "**Deployment → Model access**" in "**Admin**" to configure deployment policies.

| Tab | Purpose |
|---|---|
| "**Overview**" | Deployment policy owners and precedence |
| "**Restrictions for all tenants**" | Policy configuration for all tenants |
| "**Per tenant**" | Tenant policy summary and configuration |
| "**Provided models**" | Deployment-provided Bedrock source settings, where available |

![The admin Overview tab: "Who decides what" with the operator setting, the restriction for all tenants and the restrictions on each tenant, each with a button to its tab; below, the provided-model source and whether it is in use](../../assets/mpol-guide-admin-overview-en-light.webp)

### Review operator settings

Under "**Overview → Who decides what**", review "**Operator setting (fixed)**", "**Restriction for all tenants**", and "**Restrictions on each tenant**", in precedence order. Use "**See the setting's value**" to view the read-only operator configuration loaded at startup. Each policy entry has a button to open the relevant tab. Where available, the Bedrock source name, Region, and usage status appear below.

### Restrict every tenant

"**Restrictions for all tenants**" has the same editor as a tenant's, with the same "**Common choices**". It applies to every tenant.

The 🔒 icon marks options blocked by the operator policy. Before saving, the editor identifies any disallowed options the proposed policy would enable and blocks the save. "**Match the operator setting**" narrows the editor fields without saving. For example, a policy that blocks the Cursor login route (`cursor-login`) also inherits the operator's destination restrictions. That route controls access for both Cursor and Grok Build. Members authorize each agent on its own card.

#### Self-hosted server patterns

Add one pattern per entry under "**Self-hosted servers that may be approved**". Use an exact host, a wildcard such as `*.example.com`, or a private IP range such as `10.20.0.0/16` or `fd12:3456::/32`.

- A range matches IP addresses only. Hostnames that resolve to addresses in the range do not match.
- A range must be entirely within private address space and exclude cloud metadata addresses. For example, `fd00::/8` is rejected.
- Host bits must be zero. Use `10.20.0.0/16` in place of `10.20.5.7/16`.
- Tenant administrators still approve each exact host individually.

"**No limit**" defers to the higher-level policy. "**Only these**" with an empty pattern list blocks all host approvals.

### Configure per-tenant policies and Bedrock access

![The admin Per tenant tab: a table of the tenants with the deployment admin's restriction on each, its own restriction and its provided-model month, and Open → on each row](../../assets/mpol-guide-admin-tenants-en-light.webp)

"**Per tenant**" is a table of the tenants, each with the "**Deployment admin's restriction**" on it, its "**Tenant's own restriction**" and, where the deployment pays for Bedrock, its provided-model grant and this month. The Console loads the list when you first open the tab, 20 tenants at a time. "**Open →**" on a row opens **Admin → Tenants → [tenant] → Model access**, the tenant's own page. If there are unsaved changes, the Console asks for confirmation before opening the page.

The tenant page has two cards available only to deployment administrators.

- On "**Restrictions**", above the tenant's own restriction, the "**Deployment admin's restriction on this tenant**". It has the same 🔒 marks and "**Match the operator setting**" as the restriction for all tenants, and marks with ⚠ what the restriction for all tenants already stops.
- On "**Provided models & budgets**", "**Grant to this tenant and monthly pool**": "**Grant to this tenant**" with the "**Tenant's monthly pool (dollars)**". A grant requires a pool above zero. Register the Bedrock source first. A grant saved without a source remains saved, but calls are blocked until a source is registered.

To find out why a tenant's members cannot see something, open the tenant and read its "**Overview**", as above.

### Register the deployment's Bedrock source

"**Provided models**", where the deployment pays for Bedrock, has the "**Source (the IAM role that calls Amazon Bedrock)**": the IAM role the stack created, the one Region it calls, the models it may use, and "**Use this source**". Switching it off keeps its spend and sessions on record. Grant it to a tenant from the tenant's own page.

## Related

- [Read the audit log](../audit.md)
- [Budgets and reservations of the deployment's Bedrock route](../../ref/bedrock-route.md#budgets-and-reservations)
- [Choose who may use the inference engines and which models](../resources/engines.md)
