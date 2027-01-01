---
audience: "Tenant administrators who decide how many sessions a member may run at once"
---

# Set session limits

English | [日本語](session-limits.ja.md)

Set, per member, how many sessions they may run at once. The deployment administrator sets the tenant-wide limits, and tenant administrators can check them.

## How it works

| Action | Result |
|---|---|
| Set "**Max sessions**" in a member's detail. | It applies from that member's next new session. |
| Check the tenant-wide limits under "**Limits & idle**". | The values in force appear. The deployment administrator changes them. |
| Decide whether to use the limit board. | The setting determines whether members may show each other where they stand on usage limits. |

There are two kinds of limit: "**tenant-wide**" and **per member**.

| Limit | Who sets it | What it counts |
|---|---|---|
| Max workspaces | Deployment administrator | Counts workspaces running at once in the tenant. |
| Max sessions (tenant) | Deployment administrator | Counts sessions one member runs at once. Applies to members with no limit of their own. |
| Max sessions (member) | **Tenant administrator** | Counts sessions that member runs at once. |

## Set a member's limit

1. Pick a member under "**Tenant settings → Members**" to open the member detail.
2. On the "**Size and limits**" card (just below the resource meters), press "**Change**". Where the card has a "**Session limit**" row of its own, press the one on that row.
3. Enter a number in "**Max sessions**" under "**Session limit**", and press "**Save**".

The whole form is shown in [Set the workspace size](workspace-size.md#change-the-size).

- A member with a limit shows it on their roster card, like `s≤4`.
- What counts is running agent sessions, including those that a session or the assistant started. Terminal (shell) and SSM sessions are not counted and still open when the limit is reached.
- A member's own limit replaces the tenant-wide max sessions for them. It may be higher than the tenant's.
- Saving `0` removes the member's own limit, and the tenant-wide max sessions applies. If that is `0` too, there is no limit.
- On a deployment where Agent Fleet is installed on one machine, session limits are not enforced at all.

What a member sees at the limit is in [See how resources are used](overview.md#what-members-see-when-a-limit-is-hit).

## What the limit stops

The limit covers sessions that sessions start, not only what a member opens in the browser. It guards the Workspace's resources against what Agent Fleet's own tools and automatic features start; it is not a security boundary, and it does not stop a program that a session runs on its own.

| At the limit | Result |
|---|---|
| A member creates or forks a session, or hands one off. | Refused. |
| A session or the assistant starts a new session, or resumes a stopped one (a message to a stopped session included). | Refused. The session that asked is told why, and to wait, stop a child session or tell the member. |
| A watch, a pull request notice, an automatic plan review or a scheduled send wakes a stopped session. | Not started. A watch or a notice waits and tries again. A scheduled run into an existing session is retried for a while and then recorded as failed. |
| A member presses Start, or sends a message to a stopped session. | **Allowed**, even over the limit. |
| A schedule opens a new session. | Allowed, as before. |

A changed limit reaches a running workspace within about a minute. A workspace that cannot reach Agent Fleet's server keeps the last value it received; one that has never received a value applies no limit to what sessions start. A workspace that was started before this feature applies it after its next restart.

## Set the auto-run limit

One member's open memo auto-runs share a limit across all categories. A deployment administrator can set the tenant default from 1 to 10 under "**Admin → Tenants → Limits & idle**", in "**Default open auto-runs per member**" (its own "**Auto-run**" group of the form). The default is 4.

To set a member's override, open "**Tenant settings → Members**", pick the member, then press "**Change**" on "**Size and limits**" as above. Enter 0 to 10 in "**Max open auto-runs**"; 0 uses the tenant default, as for the session limit. An override shows as a `runs≤N` chip on the member's card; an inherited value shows nothing. Changes appear in the audit log.

If you lower the limit, existing runs continue. Automatic starts and both "**Run now**" actions wait for the open count to drop below the new limit. The category limit still tops out at 6, and the session limit also applies where the deployment enforces it.

## Check the tenant-wide limits

Open "**Tenant settings → Tenant › Limits & idle**".

![Limits & idle: next to the tenant name, "a deployment administrator sets the tenant-wide caps", then the member count, the running workspaces and "Limits — Workspace: 4 / Session: 8"](../../assets/admin-res-limits-en-light.webp)

- "**Limits — Workspace: X / Session: Y**" are the values in force. `∞` means no limit.
- "**Open auto-run limit**" shows the tenant default for members with no override.
- To change these values, ask the deployment administrator. They cannot be changed from this screen.
- Where the deployment offers a choice of machine, the tenant's "**Default machine**" is on the same screen ([Choose the machine](workspace-size.md#choose-the-machine)).

The deployment administrator also sets the following per tenant. Their values do not appear on this screen. Ask the deployment administrator if you need them.

| Setting | Where it is explained |
|---|---|
| Max internal repositories, max LFS size | [Use the built-in Git](../../user/code/internal-git.md) |
| Per-workspace memory cap | [Set the workspace size](workspace-size.md) |
| Idle auto-stop | [Stop workspaces left idle](idle-stop.md) |
| Start at sign-in | [Start the workspace at sign-in](start-at-signin.md) |
| Inference engine use and model ingest | [Choose who may use the inference engines and which models](engines.md) |

Creating an internal repository or uploading LFS content beyond these limits is refused.

## Decide whether to use the limit board

The limit board is where members show each other where they stand on their agents' usage limits.
Under "**Tenant settings → Tenant › Limit board**", "**Use the limit board in this tenant**" decides whether the tenant uses it.

- It is on by default. Even when it is on, each member stays hidden until they choose to publish.
- Turning it off stops collection and empties everyone's board. Organizations that do not want remaining quota shown at all should turn it off.
- This screen does not show an administrator any member's values.
- Switching it is recorded in the audit log.

Agent Fleet does not ask which subscription a member has, and never pools limits.
Whether those subscriptions allow sharing is for the tenant to decide. The member's side is in [Show each other where you stand on usage limits](../../user/team/usage-limits.md).

## Related

- [See how resources are used](overview.md)
- [Set the workspace size](workspace-size.md)
- [Limits and defaults](../../ref/limits.md#tenant-level-limits)
- [Roles — who may do what](../../ref/roles.md)
