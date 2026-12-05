---
audience: "anyone who wants visibility into teammates' agent usage limits when delegating work"
source_of_truth: "The Console's Settings > \"Limit board\""
---

# Show each other where you stand on usage limits

English | [日本語](usage-limits.ja.md)

Share how close you are to your agent usage limits with members of the same tenant so teammates can judge who has capacity before assigning work. Values update while the workspace is running and a Console tab is open.

The limit board does not pool quotas, transfer credentials, execute tasks under another person's account, or rank members by remaining allowance. Whether sharing capacity aligns with your provider agreements is your organization's decision.

## Configure sharing

1. Open **⚙ Settings** → "**Limit board**".
2. Select "**Who sees it**" and "**How much**".
3. Click "**Save**".

![Settings' Limit board tab: Who sees it "Everyone in the tenant" and How much "Band", your own values (Claude and Codex), three members' values (one "Unknown"), and the table of what is collected](../../assets/team-limits-en-light.webp)

| Who sees it | Audience |
|---|---|
| Hidden | Visible to nobody (default). |
| Everyone in the tenant | Visible to all members of this tenant. |
| Chosen members | Visible only to members selected from the list. |

| How much | Shared detail |
|---|---|
| State only | Shows only whether a session hit a limit, spend limit, block, or sign-in issue (no usage is shared). |
| Band | Shows utilization per quota unit in bands: under 50%, under 80%, under 95%, or 95% or more (units are never combined). |
| Exact | Shows exact utilization percentages and reset timestamps. |

- Settings are stored per tenant. If you belong to multiple tenants, each tenant has its own configuration and all published tenants appear on the tab.
- Provider email addresses, plan tiers, and error messages are never exposed. Administrators do not have a view aggregating all members' values either.
- A tenant administrator can disable the limit board tenant-wide; while disabled, no values are collected and the tab displays a notice.

## Read teammates' status

"**Members**" on the same tab displays what teammates share with you, while "**Your values (only you see this)**" shows your own figures.

| Display | Meaning |
|---|---|
| "at least 42% (10 min ago)" | Last value reported by the provider; treated as a lower bound because usage only increases within a window. |
| "stale" | More than 60 minutes have passed since the last report. |
| "reset not yet observed" | The quota window reset after the last report; the stale figure is never displayed as 0% or "available". |
| "Unknown" | No data received yet, unsupported agent, or the member does not share with you. |

A member who hides their status cannot be distinguished from a member whose metrics have not yet arrived; both display "**Unknown**".

For the exact metrics collected per agent, see "**What is collected**" on the tab and [Limits and defaults](../../ref/limits.md#limit-board-collection-and-behavior). Agents absent from that table always show "**Unknown**".

## See how your own limits moved over time

"**Subscription limits**" under **⚙ Settings** → "**Subscription usage**" (a dedicated tab next to "**Agent usage**") graphs remaining quota over time per provider account for Claude, Codex, Muse, and Antigravity. Open it directly from the "**Limit history**" link on the quota chip. This history is private to you and excluded from the limit board, shares, and exports.

- **Levels and resets**: Flat segments represent stretches with one observed value, connected by dotted steps between observations (unobserved intervals). Lines break with a reset marker at each window reset; hatched intervals indicate periods when the limit board was disabled.
- **Multiple provider accounts**: Signing in with a different provider account creates a new line series, with the active account marked. Series are labeled by your nickname ("**Rename**"), otherwise a masked account name from the workspace (such as `k1***@example.com`), or `Account 1`, `Account 2` in order of appearance. Recreating the workspace starts new series.
- **Masked name storage**: Masked account names are fetched while the workspace runs and cached on the current device per membership; signing out clears them.
- **Forecast lines**: Dashed lines project the active window using the overall window pace and (when enough samples exist) the last hour's pace, estimating when the quota runs out or showing "used up". Estimates disappear once the latest reading is over an hour old or the window resets.
- **Tenant-wide disable**: If a tenant administrator turns the limit board off, history is hidden and collection stops.

## Troubleshooting

### Values stay stale

Metrics update only while the workspace is running and a Console tab is open. When either condition is unmet, values become stale.

### Previously visible values disappeared

Signing in again with a different provider account clears display of the previous account's metrics.

### "A tenant administrator has turned the limit board off for this tenant"

The tenant administrator disabled the limit board. Contact your administrator if you want to use it.

## Related

- [Limits and defaults](../../ref/limits.md#limit-board-collection-and-behavior): collected metrics and value rules
- [Check prices and usage](../agents/usage.md): check your own remaining quota
- [Ask a teammate through the inbox](inbox.md): delegate work to a teammate with available capacity
