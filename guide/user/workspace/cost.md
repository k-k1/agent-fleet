---
audience: "People who want to know when their workspace was running and what it costs in the cloud"
source_of_truth: "The Console's Settings > Running time and Cloud cost"
---

# See running time and cloud cost

English | [日本語](cost.ja.md)

Use the running-time and cloud-cost views to monitor workspace usage and identify periods when the workspace was left running.

## Available metrics

Select a date range and press **Apply** to display data for that period.

| Tab | Granularity | Data |
|---|---|---|
| Running time | One hour | Workspace uptime and open session count, without cost data |
| Cloud cost | One day | Cloud costs directly attributed to the workspace, available only as daily totals |

When one day costs more than the others, the running time of that day shows why. Token usage is on the **Agent usage**
tab.

## See the running time

Open **⚙ Settings → Running time**. It is a grid of 24 hours down and dates across; one cell is one hour.

| Cell | Meaning |
|---|---|
| Grey | Stopped |
| Coloured | Running. The darker, the more sessions were open at once |
| Blank | Not recorded (that hour was not being recorded) |

- Blank and grey mean different things. Hours before recording began stay blank and cannot be filled in later.
- **What the shading shows** switches between **Sessions open**, **Sessions working** and **Running time**.
- Hover over a cell to see that hour's breakdown (minutes running, the most sessions).
- Switch to **Table** for the same figures as numbers.
- Times are in the time zone chosen in **⚙ Settings → "Display"** (by default, your browser's).
- Recording samples every few minutes, so a cell is accurate to one sample.

Continuous overnight activity can indicate that the workspace was left running after work ended.

## See resource use by day

Below the grid, **Resource use by day and box** groups measurements by UTC day and by instance that hosted the workspace.

| Metric | Aggregation |
|---|---|
| Workspace uptime | Duration |
| CPU | p50 and p95, as a share of one core |
| Memory | p95 and maximum |
| Memory pressure (PSI) | Peak and minutes above the warning threshold |
| Refaults | Rate |

- Each figure shows how many minutes it was measured over. **not measured** means there were no samples, which is not the same as 0.
- Only ecs-ec2 workspaces keep this history, for 90 days.
- A tenant admin sees the same table for a member on the member's detail page, next to the running-time grid, and the whole tenant's rows are under **Operations → Running time** ([Read running time and cloud cost](../../admin/usage.md#review-resource-usage-by-member-day-and-instance)).

## See the cloud cost

Open **⚙ Settings → Cloud cost**. The tab exists only on deployments that run on AWS.

It shows **the cost attached directly to your workspace**.

| Included | Not included (shared infrastructure) |
|---|---|
| Slot hours, the persistent home volume, its snapshots | NAT, DNS, load balancers, databases, idle slots |

Shared infrastructure is not divided between members, so this amount is not the whole cost of running your workspace.

- It shows the total, the day-by-day trend and **What it was spent on**.
- Amounts are in the currency of the bill (US dollars) and are not converted.
- The figures are about 24 hours behind. The most recent days are not final yet and can still change.

## See the month-by-month trend

Both tabs show the totals for the last six months (**Running hours by month**, **Cloud cost by month**). They do not follow
the period picked above; they always cover the last six months.

- Months are cut in UTC.
- The change against the previous month appears as a percentage.
- A month that is not over, such as the current one, is marked **so far**.
- A month before cost allocation began shows **no data**, not zero.

## Troubleshooting

### There is no Cloud cost tab

The deployment does not run on AWS, or it does not collect costs. Running time is available on every deployment.

### "Nothing is available before …"

Cost allocation counts only from the day it was switched on. Earlier days are never filled in.

### Yesterday shows zero although you used it

Cloud costs arrive about 24 hours late. Look again a day later.

### "Cost Explorer could not be read, so these figures are stale or empty"

The costs could not be read, so the figures are old or empty. If it persists, tell an administrator.

## Related

- [See your machine and its usage](machine.md)
- [Recreate the workspace](recreate.md)
