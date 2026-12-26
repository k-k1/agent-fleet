---
audience: "Tenant administrators who decide a member's workspace memory, CPU, disk and machine"
---

# Set the workspace size

English | [日本語](workspace-size.ja.md)

Set, per member, the workspace's memory, CPU and disk, and on some deployments the kind of machine.
When a member reports that their home is full, some deployments let you grow it on the spot.

## How it works

| Action | Result |
|---|---|
| Set the size under "**Size and limits**" in the member detail. | The workspace has that size from its next start. |
| Make the home disk bigger. | On some deployments the home grows on the spot, while it runs. |
| Choose the machine. | From the next start, the workspace lands on that kind of instance. |
| Allow boost. | Members can raise their own next start one size up for a while. |

## Change the size

1. Pick a member under "**Tenant settings → Members**" to open the member detail.
2. On the "**Size and limits**" card, press "**Change**".
3. Enter the values under "**Workspace size**" and press "**Save**".

On a deployment where a workspace gets a whole instance, the card has three rows instead, "**Machine**", "**Workspace home (persistent)**" and "**Session limit**", each with its own "**Change**" and "**Save**". There you pick the instance itself ([Choose the machine](#choose-the-machine)).

| Field | Unit | When 0 |
|---|---|---|
| Memory | MB | Deployment default |
| CPU | 1024 = 1 vCPU | Deployment default |
| Disk | GB | Deployment default |

- The three are set independently. The "**Size**" buttons (S / M / L / XL / 2XL) are a shortcut that fills all three at once.
- On AWS Fargate only certain memory and CPU pairs exist. A pair that does not fit is raised, at start, to the smallest valid size that holds it. That is why raising CPU can raise memory too.
- A value above the deployment's or the tenant's ceiling stops at the ceiling. CPU or disk above the deployment's ceiling is refused when you save.
- "**Session limit**" on the same form is in [Set session limits](session-limits.md#set-a-members-limit).

### When it takes effect

Memory, CPU and the machine apply **from the next start of the workspace**. A running workspace keeps its size.
The member sees "The settings have changed. The next start will use…", so ask them to stop and start it again.

Disk is the exception: on a deployment that can grow a home, growing starts when you save ([Grow the home](#grow-the-home)).

### What the disk field means

What the disk field refers to depends on the deployment. The field's name and the line under it say which.

| Field name | What it is |
|---|---|
| "**Workspace working disk**" | It is a working disk for build intermediates and caches. **Its contents are wiped when the workspace stops.** |
| "**Workspace home (persistent)**" | It is the home (`~`) itself. Raising it grows the home they already have. |
| Workspace working disk (with "Reported for reference only; nothing enforces it.") | It is a figure for reference only. The disk size does not change. |

On a deployment with a working disk, the workspace puts regenerable output there by itself:

| What | When |
|---|---|
| The Go build cache, the Go module cache and uv's cache | The workspace moves these caches at every start if the working disk is writable and has at least 30 GiB. |
| `target` (Rust, Maven) and `build` (Gradle) next to the project file of a working copy | The workspace moves these directories when it clones a repository or creates a Git worktree. The working disk size does not matter. |

Either move is skipped when it cannot be done safely, for example a `target` or `build` that git tracks or that is
already a symlink. `node_modules` and npm's cache stay in the home;
`.venv` and other build output move only when a member moves them with [af-scratch](../../ref/cli/af-scratch.md). On AWS, where the home is network storage, this is what makes builds faster.

The links to `target` and `build` stay in the home across a stop, while the working disk comes back empty. At every
start, before any session runs, the workspace recreates the directories they point to, empty, so builds keep working.
What was built before the stop is gone, and the next build starts from scratch. The limits (very many links, links from
before this was added) are in [af-scratch](../../ref/cli/af-scratch.md#artifact-paths).

## Grow the home

When someone asks for more home space, a deployment whose disk field reads "**Workspace home (persistent)**" lets you grow it on the spot. There is no need to ask the deployment administrator.

1. Under "**Size and limits**" in the member detail, press "**Change**" on the "**Workspace home (persistent)**" row.
2. Enter a bigger number (GB) than now and save.
3. When the card shows something like **Growing the home from 50 to 80 GiB. The workspace keeps running.**, it has been accepted.

The bigger size reaches the member's screen within a few tens of seconds. Nothing in the home is lost.

| What the card shows | Meaning |
|---|---|
| "Growing the home from N to M GiB" | It is growing |
| "The existing home stays at N GiB" | You saved a smaller number. The home does not shrink; the number is used the next time the home is created |
| "The home could not be grown" | One disk can only be changed once every 6 hours. The setting is saved, so save again later |
| "There is no home yet" | It has never started. The home is created at that size |

- Making the home smaller means discarding it. Contact the deployment administrator.
- A member whose home is nearly full, or whose last start could not install a CLI, appears under "**Needs attention**" in the roster ([Needs attention](../members/roster.md#attention-conditions)).
- How members free up space themselves is in [See your machine and its usage](../../user/workspace/machine.md#free-up-the-home-disk).

## Choose the machine

On a deployment where a workspace gets a whole instance, press "**Change**" on the "**Machine**" row of "**Size and limits**", pick one row and press "**Save**".

![Size and limits with Change opened on the Machine row: one row per instance grouped by kind, then Current setting and From the next start, the Save button, and the home and session limit rows below](../../assets/admin-res-size-en-light.webp)

- Each row is one instance: the memory the workspace can use, the vCPU count, and the instance type under it. The instance itself has a little more memory, which its own services use.
- "**Tenant default**" follows the tenant's default kind, on its smallest instance. The row says which one that is now.
- Above "**Save**", "**Current setting**" and "**From the next start**" show what changes. For a boosted member the boost has its own line, and a warning appears when the new choice ends it.
- "**Keep the saved setting**" appears only when what is stored matches no row, for example a memory amount entered in an earlier version. It stays as it is until you pick another row.
- When the saved kind is no longer available to the tenant, the form says so and names the instance used instead.

Where the deployment offers several kinds, the rows are grouped by kind. Each kind has its own price and speed, and the names and what they mean are set by the deployment administrator. When unsure, keep the default.

| Where you choose | What it affects |
|---|---|
| "**Default machine**" under "**Tenant settings → Limits & idle**" | Every member who has not chosen a machine |
| "**Machine**" in the member detail | That member only. "**Tenant default**" follows the tenant's default |

- A member's own choice wins over the tenant default. Changing the tenant default does not affect members with their own machine.
- The roster card shows the instance type the member lands on at their next start. Hover for the machine's name.

**A machine that is cheaper per hour is not necessarily cheaper.** You pay for the time the instance runs, so a slower machine takes longer for the same work.

| How the member spends their time | Machine that suits |
|---|---|
| Running builds and tests all the time | A fast one. A cheap one loses the saving to the extra time. |
| Mostly reading, thinking, waiting for the agent | A cheap one. It is cheaper by that much. |
| Hard to say | One that wins on both, if there is one. Otherwise the default. |

### When the CPU family changes

Choosing a machine of a different CPU family, such as Intel and Arm, shows a warning on the form and makes the next start a few minutes longer.

- The home is kept. What in it was built for one family is reinstalled automatically at start.
  - Reinstalled: the agent CLIs, Chromium, the selected JDK and node, and what the member installed (`pip install --user`, `uv tool`, `npm i -g`) as far as it is detected, normally at the same versions.
- The following are not restored automatically:
  - `node_modules` / `target` / `.venv` under `~/repos` are kept, but must be reinstalled with `npm ci` and the like.
  - Binaries placed straight in `~/.local/bin` are not restored automatically.
- A notification names those directories and binaries when they are detected. Detection has limits.
- A failed reinstall is retried at up to 3 later starts and named in the notification only after that ([af-arch-repair](../../ref/cli/af-arch-repair.md)).
- JDK and node versions that are not selected are not restored either. The member reinstalls them from [Toolchains](../../user/workspace/toolchains.md) if needed.

## Let members boost

On a deployment where each workspace gets a whole instance, you can let members raise their own next start one size up, in the same class, for a limited time (1 to 24 hours at a press), instead of asking you. Their side is in [Boost the next start](../../user/workspace/machine.md#boost-the-next-start).

Open "**Tenant settings → Limits & idle**"; the "**Boost**" card is under the default machine.

| Field | Meaning |
|---|---|
| "**Allow members to boost**" | Off initially. Nothing can be boosted while it is off. |
| "**Highest size a boost may reach**" | The largest size a boost can land on. "**The top of the class**" puts no cap below the class's largest. |
| "**Monthly budget per member**" | Boosted running hours per month. Set this to 0 for no monthly limit. |

### How the monthly budget is counted

- It counts the hours a member's workspace ran on a boosted size this month (UTC), from the start (its boot included) to the stop. This includes hours after the boost ended while the workspace kept running.
- Hours granted but never started, and a start that never came up, do not count.
- With `AF_USAGE_SAMPLE_INTERVAL=0` the hours are not counted and the budget is not enforced.
- Once the hours reach the budget, the member cannot boost or extend a boost until next month. A boost already on still applies until it ends, and a running workspace is not stopped.

### Boost behavior and display

- A boost applies at the member's next start only. A running workspace is never restarted or shrunk by it.
- It is checked again at every start; when it no longer fits (the tenant switched it off, the class changed, the size is above a ceiling), it is not applied and the member's usual size is used.
- The roster card shows "**boosted**" next to the size a member's next start uses.
- Under the fields, the card lists this month's boosted running hours (UTC) of every member who has any, most first, against the budget. A member at the budget is marked "**budget reached**", and one past it "**over by**" the hours.
- A workspace already running on a boosted size is not stopped at the budget, so the hours can pass it.
- The list stays after boost is switched off, for the hours run earlier in the month. Where the hours are not counted it is not shown.
- The member detail shows the same member's hours as a "**Boost this month**" line under the cloud cost card.
- On a deployment with no machine sizes to boost between, the card says so and there is nothing to set.

## Related

- [See your machine and its usage](../../user/workspace/machine.md) (the member's screen)
- [Set session limits](session-limits.md)
- [See how resources are used](overview.md)
- [Limits and defaults](../../ref/limits.md#deployment-defaults-and-limits)
