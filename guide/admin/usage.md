---
audience: "Tenant administrators who want to know how much workspace time the team used, and what it cost"
source_of_truth: "The Console's Tenant settings → \"Operations\" → \"Running time\" and \"Cloud cost\""
---

# Read running time and cloud cost

English | [日本語](usage.ja.md)

Review each member's workspace running time and attributable cloud costs by date range and month. Both views are scoped to your tenant and support CSV export for internal chargeback or reporting.

## Read running time

Open "**Operations**" → "**Running time**" in Tenant settings.

Running time measures how long workspaces run. It is estimated from samples collected about every five minutes. Members pay agent fees, such as Claude fees, through their own plans. The running time figures exclude those fees.

1. Under "**Period**", pick "**This month**", "**Last month**" or "**Last 30 days**". For any other period, enter dates in "**From**" and "**To**" and press "**Apply**".
2. "**Total running**" and the number of "**Members**" appear at the top, and each member's running time as a bar below.
3. Press "CSV" to download the data for the period shown.

Day and month boundaries use UTC.

## Review monthly trends

The monthly views show the last six months regardless of the selected period.

!["Running hours by month". Six months of bars, each month's total and its change against the previous month; the current month is marked "so far"](../assets/admin-usage-monthly-en-light.webp)

- "**Running hours by month**" shows each monthly total and change "**vs previous month**". The current month is labeled "so far".
- "**Running hours by member and month**" lists six months per member. Under "**Sort by**", select "**Total**", "**Latest month**", "**Change vs previous month**", or "**Name**".
- If there are more than 50 members, the Console displays only the top 50 and shows "Showing the top 50 of N members."

## Review resource usage by member, day, and box

Below the hourly grid, "**Resource use by member, day and box**" lists usage by member, UTC day, and box for the selected tenant and period.

| Metric | Values |
|---|---|
| Running time | Time the workspace ran |
| CPU | p50 and p95 as a share of one core |
| Memory | p95 and maximum |
| Memory pressure (PSI) | Peak and minutes above the warning threshold |
| Refault rate | Rate of memory page refaults |

- "**not measured**" indicates that no samples were collected. A measured zero is displayed as 0.
- This history is available only for `ecs-ec2` workspaces and is retained for 90 days.
- The list scrolls within the panel. Each member's details also show their own entries.

## Read cloud cost

Open "**Operations**" → "**Cloud cost**" in Tenant settings. This view is available only on AWS deployments. Cost allocation tags assign eligible AWS charges to members.

The period selector and monthly views ("**Cloud cost by month**", "**Cloud cost by member and month**") work the same way as the running time views.
Member details show the same figures for one member, including daily trends and a cost breakdown.

### Cost indicators

| Display | Meaning |
|---|---|
| "**Attributable to members**" | This includes slot hours, the persistent home volume, and its snapshots. Shared infrastructure such as NAT, DNS, the load balancer, the database, and idle slots is excluded. The view shows a subset of the team's costs and does not serve as an invoice. |
| "Cost Explorer runs about 24 hours behind." | Recent daily totals are provisional and can change. |
| "Nothing is available before …" | The Control Plane has no records for these dates. Missing days outside the refresh window (the last 7 days by default) are not backfilled. |
| "no data" on a month | The cost is unknown because the month predates cost allocation. |
| "est." on a month | The month is provisional. |

Amounts are in the bill's currency, with no conversion.

## Related

- [Read the audit log](audit.md): who changed what
