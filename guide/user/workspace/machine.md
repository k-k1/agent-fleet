---
audience: "People who want to know their workspace's machine size and how its memory and disk are used"
source_of_truth: "The Console's Settings > Machine"
---

# See your machine and its usage

English | [日本語](machine.ja.md)

See what kind of machine your workspace runs on, how big it is, and how its memory and disk are used. A tenant
administrator decides the size, so when it is not enough you ask them. Disk space you can free yourself.

## Workspace resources

The **Machine** tab shows the instance type, vCPU count, memory, home disk capacity, and usage. A tenant administrator sets the instance size, which takes effect at the next workspace start. Where the tenant enables **Boost**, the next start uses the next larger size for the selected duration.

The disk tools include **Measure**, **Empty**, and **Delete** for identifying and reclaiming home disk space.

## Inspect machine configuration

Open **⚙ Settings → Machine**. **Machine and usage** under **Resources** in the workspace bar opens it too.

![This workspace's machine: instance type m7g.xlarge, architecture arm64, 4 vCPUs, memory 14.5 GiB (instance has 16.0 GiB) and a 100.0 GiB home disk, each marked "measured"](../../assets/ws-machine-en-light.webp)

| Row | Meaning |
|---|---|
| Instance type | On a cloud deployment, the kind of instance you were given |
| Architecture | `amd64` or `arm64` |
| vCPU | How many cores you can use |
| Memory | **The limit this workspace can use**. When it differs from the instance's RAM, both appear, as in `14.5 GiB (instance has 16.0 GiB)`. |
| home disk | The size of the home volume |

- Each value is marked **measured** (read inside the workspace) or **configured** (what the next start will use). While stopped, everything is configured.
- Whether a build gets killed depends on the limit in the Memory row. Part of the instance is held back for the host's own processes.
- The architecture decides which JDK, Node.js and agent CLIs are installed. A tool that cannot run on it is not installed ([Choose your toolchains](toolchains.md)).
- When the architecture changes, the next start reinstalls them, and the pip, uv and npm installs of your own that it detects, normally at the same versions. Build output under `~/repos` is left to you. What is and is not found: [af-arch-repair](../../ref/cli/af-arch-repair.md).

### Dedicated and shared instances

| Message | Description |
|---|---|
| "This instance is yours alone" | The vCPUs and memory are all yours, and so is the home disk figure. |
| "The host is shared with other members" | The vCPUs and memory are what this workspace was given. The disk row reads **Whole disk** and includes other people's files. |

## Request a size change

A tenant administrator decides the size and the kind of machine. When it is not enough, ask them, or [boost it yourself](#boost-the-next-start) for a while where the tenant allows it.

- A change applies **from the next start of the workspace**.
- Until you restart after a change, the tab says something like **The settings have changed. The next start will use m7g.2xlarge.**
- To apply it, stop and start the workspace from the workspace bar.

### Boost the next start

On a deployment where each workspace gets a whole instance, a tenant administrator can let members raise their next start one size up, in the same class, for a limited time. The **Machine size for the next start** part of the **Machine** tab shows it.

1. Choose the **Hours** (1 to 24, 4 to begin with).
2. Press **Boost to …** (the size it would use).
3. The workspace keeps its machine while it runs. To move now, press **Restart into the bigger machine** and confirm. This ends running sessions.

| Row | Meaning |
|---|---|
| **Next start** | The size the next start uses, and **boost until …** while a boost is on |
| **Running now** | The size the workspace runs on now |

- **Extend boost** sets a new end time. **End boost** restores the standard size at the next start.
- When a boost ends while the workspace runs, it is not shrunk. The usual size comes back at the next start.
- Where the tenant has not enabled it, there is no **Boost** button. When it is greyed out, the line under it says why: there is no bigger machine in the class, the next size is above a limit, the class is not allowed for the tenant, or this month's hours are used up.
- The tenant can set monthly hours per member. They count the hours your workspace ran on a boosted size this month (UTC), from start to stop, including after the boost ended while it kept running. Once the quota is exhausted, boosting and extending are unavailable until the next month. Running workspaces continue to run.
- When memory stays tight, the memory pressure part points at Boost too.

## See the usage

**Usage** shows memory and vCPU over time, and how much of the home disk is used.

- The charts take one point every 4 seconds, up to an hour. A gap in a line is time the figures could not be read.
- The ceilings are the values in the table above (memory against this workspace's limit, vCPU against the core count).
- If a process was killed for lack of memory in that window, **A process was killed for memory during this window** appears.
- On a machine of your own, you get one notification when the home disk falls below about 2 GiB free or goes past 90% used.
  The next one comes only after enough space came back (more than about 3 GiB free and under 85% used) and it filled up again.

### Memory pressure

The share of time the workspace's tasks were stalled waiting for memory (`some` and `full`), and how long the Agent took
to answer.

- It is a measurement only: nothing warns, refuses or stops because of it.
- When the machine cannot report it, **Cannot be measured on this machine** appears.
- On a workspace where the operator turned the measurement off, the row does not appear.

## Free up the home disk

### Home disk usage breakdown

**Measure** walks the whole home and shows how much is in each category. On a large home it takes a few minutes.

| Category | Contents | Cleanup method |
|---|---|---|
| Working copies: source | The working copies' files (git data included) | Delete merged worktrees from the cleanup screen |
| Working copies: build output | Untracked `node_modules`, `.next`, `target`, `.gradle`, `build`, `dist` | **Build output in dormant working copies** below (only `node_modules`, `.next`, `target`, `.gradle`) |
| Tool caches | `~/.cache`, `~/.npm`, `~/.gradle`, `~/.m2` and so on | **Tool caches** below |
| Runtimes, JDKs and tools | `~/.local`, `~/.nvm` and so on | Uninstall in [Choose your toolchains](toolchains.md) |
| `~/.af-work` | Sessions' work folders | **Leftover files** below |
| Trash | The cleanup trash | The **Trash** tab of the cleanup screen |

It counts the way `du -sx ~` does: hard links once, symlinks not followed, other disks such as `/scratch` not included.
Below it come the working copies with the most build output, and the folders in `~/.af-work`.

### Build artifacts in inactive worktrees

Open the cleanup screen (the **Drop build output…** button on a working-copy row in the breakdown above opens it). The last section, **Build output in dormant working copies**, drops `node_modules`, `.next`, `target` and `.gradle` from a working copy while keeping the working copy itself. `build` and `dist` are never touched.

1. Press **Check**. It only looks at the disk. Each working copy comes back graded **Regenerable** (with the folders and their sizes) or is listed under the ones left alone, with the reason.
2. Press **Preview** on a row. It checks again and lists exactly what would go, deleting nothing.
3. Press **Delete build output…** and confirm. **This cannot be undone and does not go to the trash**, and everything inside those folders goes, including files you put there yourself.

A working copy is offered only when nobody has touched it for 30 days, it has no uncommitted or untracked change, and no session or process is using it. Otherwise the row says which of these stopped it (a running session, uncommitted changes, recent activity, a deletion lock, build output in use). A symlink is unlinked, never followed. Nothing here runs by itself.

### Disk used by Agent Fleet

What Agent Fleet keeps in `~/.cache/agent-fleet` (generated images, thumbnails, pasted and attached files and so on).

- Generated images are removed after 30 days and thumbnails after 14 days.
- **Open cleanup** lets you clear what deleted sessions left and empty the trash ([Clear away finished sessions](../sessions/cleanup.md#restore-from-the-trash)).

### Tool caches

The caches go, npm (npx included), uv, pip, Maven and Gradle keep in your home. They grow without limit and are never removed
on their own, except the Go build cache while **Trim the Go build cache when home runs low** is on (below).

1. Press **Measure** to count them (it reads every file, so it runs only when you press it).
2. Press **Empty** and confirm to delete one.

- The next build or install that uses it is slower, once.
- A cache a running build or install is using shows **In use** and cannot be emptied until that finishes.
- Gradle appears as two rows, `gradle-caches` (`~/.gradle/caches/<version>`) and `gradle-wrapper` (`~/.gradle/wrapper/dists`). They hold only
  the Gradle versions that no `gradle-wrapper.properties` under `~/repos` (worktrees included) asks for. The shared
  caches (`modules-2` and so on), `gradle.properties` and `~/.gradle/jdks` are never touched.
- If `~/repos` cannot be read completely (an unreadable folder, a wrapper file without a recognisable version, a very large tree), the Gradle rows show **Not offered** and nothing is removed.
- "Not pinned" only covers `~/repos`: projects elsewhere, a plain `gradle` run without a wrapper, and a custom `GRADLE_USER_HOME` or `-g` are not looked at, so a version they use can be removed (the next build downloads it again, which fails offline).
- A removed Gradle version is downloaded again by the next build that needs it, which needs access to `services.gradle.org`.
- `~/.m2/repository` or `~/.npm/_npx` do not appear when they are symbolic links. Delete them from a terminal.

#### Automatic Go build cache cleanup

**Trim the Go build cache when home runs low** is on by default.

- The Agent checks free space every 10 minutes. When it drops below 15%, the Agent removes cache entries unused for at least a day, oldest first, until free space reaches 20%.
- Go rebuilds the entries it needs, so the next build takes longer once. Disable this setting to allow only manual removal.
- The Agent skips caches on the `/scratch` working disk because deleting them does not free space in the home directory.
- If cleanup ran since the Agent started, **Clean regenerable items…** shows the amount removed and when the cleanup ran.

### Leftover files

Files nothing will read again. Deleting them does not slow the next build.

| Category | Description |
|---|---|
| Chromium throwaway profiles | Left behind by headless Chromium that was killed |
| Work folders of ended sessions | `~/.af-work` folders whose session and working copy are both gone |
| Old Node.js versions | Replaced by a newer patch of the same major |
| Old Kiro versions | Neither the installed version nor the pinned one |
| Work folders of archived sessions | `~/.af-work` of sessions archived less than 7 days ago |

- They are removed every time the Agent starts and once a day after that. This section is for workspaces that run for weeks without a restart.
- **Measure** counts what can be removed now, and **Delete** removes one kind at once. There is no confirmation (except for the archived sessions' row).
- Anything in use, and anything changed within the last hour, is kept.

> [!WARNING]
> **`~/.af-work` is a throwaway place.** Keep files you want under `~/repos` or in a folder of your own in your home.

- At start, only the session folders the Agent created are removed. Folders you made yourself are counted here and go only when you press **Delete**.
- An archived session's folder is removed 7 days after archiving. A folder of a session with a delete lock stays.
- To remove them before the 7 days, use **Delete** on **Work folders of archived sessions**.
  They go at once after a confirmation and cannot be brought back. The sessions can still be restored, but their `$AF_WORK_DIR` starts empty.

#### Old folders in `~/.af-work`

Under the Leftover files rows, **Old folders in ~/.af-work** deletes the folders you made yourself, one by one, by age.

1. Enter a number of days (30 to start with) and press **Find folders**. Each folder that no session uses and that has not changed for that long is listed with its size and when it last changed. A folder's age is the newest change anywhere inside it.
2. Untick the folders you want to keep, then press **Delete selected**.
3. A confirmation lists the folders. They go at once and cannot be brought back.

- Only folders the Agent did not create are listed (the ones it created go by the rules above). A session's folder (an archived session's folder goes by its own row above), one in use, and one changed within the number of days are never listed or deleted.
- The Agent checks each folder again when you confirm. A folder that changed or was taken by a session in the meantime is skipped, and the message says how many.
- Links are never followed: a symbolic link inside a folder is removed as a link, and what it points to stays.

#### Clean up from the terminal

Run `af-clean` in the workspace terminal to list the same items as **Clean regenerable items…** in the low-disk notice. The list includes build artifacts in inactive worktrees and unused tool caches.

The command deletes nothing until you pass `--apply`. With that option it rescans and deletes only the items on the new list. Leftover files, `~/.af-work`, trash, and archives are excluded. See [af-clean](../../ref/cli/af-clean.md) for options and example output.

## Troubleshooting

### A build exits with status 137

The build exceeded the memory limit and was terminated. Check the limit in the Memory row and run fewer builds at once.
If databases are running, stopping them frees memory ([Run database-backed tests](databases.md)).
If that is still not enough, ask an administrator for a bigger machine.

### "Your home disk is nearly full"

A full home disk prevents installations and agents from running. Free disk space or ask an administrator to increase the home volume capacity.

### Disk usage changes little after cleanup on a shared host

On a shared host, the disk row is the whole filesystem you share with others. Cleaning up one home directory might show only a small change in the total.

## Related

- [Choose your toolchains](toolchains.md)
- [See running time and cloud cost](cost.md)
- [Recreate the workspace](recreate.md)
