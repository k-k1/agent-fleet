---
audience: "a deployment administrator of an AWS ECS deployment who tunes how workspaces are woken at a set time"
source_of_truth: "the parameters of `deploy/aws/ecs/cfn/30-ingress.yaml` and the Control Plane's scheduler (`control-plane/main.go`)"
---

# Turn on timed wakes

English | [日本語](schedules.ja.md)

Let members' schedules wake a stopped workspace at the appointed time and run the prompt.
The scheduler is on by default. This page covers switching it off, and giving a slow-booting deployment more time.

## Overview

The scheduler checks schedules every minute and does nothing when there are none. Set `SchedulerInterval=0` to stop all timed wakes and hide "Schedules" in the Console. Increase `ScheduleWakeTimeout` to allow slow-starting workspaces to respond on the first attempt.

For instructions on creating and using schedules, see [Run at a set time](../../user/fleet/schedules.md).

## Parameters

`30-ingress` has four parameters. **Leave one empty to keep the product default.** A copy pinned in the stack stops following the product when its default changes.

| Parameter | Control Plane variable | Default | Description |
|---|---|---|---|
| `SchedulerInterval` | `AF_SCHEDULER_INTERVAL` | `1m` | Interval between scheduler checks. `0` disables the scheduler entirely: nothing fires, and the Console hides "Schedules". |
| `ScheduleWakeTimeout` | `AF_SCHEDULE_WAKE_TIMEOUT` | `300s` | Time each scheduled run waits for the woken Agent. See the warning below. |
| `ScheduleSettle` | `AF_SCHEDULE_SETTLE` | `5m` | Time the workspace is held against idle stop, counted from before the wake, to prevent idle stop during a turn. |
| `ScheduleJitter` | `AF_SCHEDULE_JITTER` | `2m` | Deterministic offset within this range for each cron schedule, preventing simultaneous wakes at 09:00. `0` runs at the scheduled time. |

## Do not shorten the wait on `ecs-ec2`

On `ecs-ec2`, do not lower `ScheduleWakeTimeout` without measuring. When increasing it, also make sure `ScheduleSettle` is long enough to cover the wait.

- Its clock starts at the **wake**, roughly 20 seconds before the Control Plane's own `Agent healthy Ns after Start` log line: the slot's start, ECS registration and home mount all run in the background.
- On one deployment the same workspace, on the same schedule and the same slot, took **65 to 131 seconds** on five consecutive mornings. A 90-second budget silently dropped three of the five.
- A budget inside that spread makes a stopped workspace's morning schedule run inconsistently.
- An undelivered run is retried on later scheduler checks for 15 minutes, but each retry wakes the workspace again, so make the budget big enough to succeed on the first attempt.

## Related

- [Run at a set time](../../user/fleet/schedules.md): members create schedules
- [Use idle stop and force-stop](../run/idle-stop.md)
- [Set the default workspace size](workspace-size.md)
