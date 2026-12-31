# 0045. Adopt the EC2 launch type for workspaces as "a pool of generic slots plus swapping a per-user EBS volume"

English | [日本語](0045-ec2-persistent-workspace.ja.md)

- Status: **adopted, in implementation** (2026-08-15. The design and the measurements are in
  [docs/64](../log/64-ec2-persistent-workspace.md)). Feasibility was **measured end to end** in an AWS
  sandbox (create from scratch → warm start → stop → terminate → move the volume → snapshot for
  hibernation → restore → resize, plus the second round of the pool model, hot swapping and the golden
  snapshot).
  ⚠️ **This ADR turned from "deferred with conditions" to "adopted" within the same day.** Decisions
  1–9 were written as the record of deferring; **the reason for turning and the shape adopted are in
  decision 10**. Decision 2 (not adopting it now) is overridden by decision 10, and decision 5 (the
  gate for starting) was passed by deciding **to start without waiting for it to be satisfied**.
  **Decisions 3, 4 and 6–9 are live** — they are the list of traps and shapes to carry into the
  implementation.
- Follow-ups: #1259, #1260
- See also: [64-ec2-persistent-workspace.md](../log/64-ec2-persistent-workspace.md) /
  [0044-workspace-sizing.md](0044-workspace-sizing.md) decision 4 (the homework that raised this ADR) /
  [63-workspace-sizing.md](../log/63-workspace-sizing.md) §63.4 (measuring EFS I/O) /
  [62-ecs-start-latency.md](../log/62-ecs-start-latency.md) §62.5 (rejecting (d) the EC2 launch type — revised by this ADR) /
  [0012-go-internal-refactor.md](0012-go-internal-refactor.md) (adapters hold no state in the CP)

## Context

ADR 0044 decision 4 said "Fargate has no 'fast and persistent'. When it becomes genuinely necessary
the answer is the EC2 launch type plus instance stop, to be considered as a separate piece of work."
This is that consideration. It also judges whether docs/62's "(d) EC2 launch type = rejected" still
holds.

## Decision 1 — it works technically (confirmed by measurement)

Within ECS, "one user = one instance plus a persistent EBS volume, stopped when unused" **can be
built**.

- A container instance joins the cluster **from user-data alone**, and the attributes it declares via
  `ECS_INSTANCE_ATTRIBUTES` are registered as they are. A service lands only on that instance with
  `launchType=EC2` plus the placement constraint `memberOf attribute:af-membership == <id>`.
  **Neither an ASG nor a capacity provider is needed** (`PlacementConstraint` cannot be used on
  Fargate, so this is a tool specific to the EC2 launch type).
- **Putting home on an additional EBS volume really does keep it** — through instance stop/start, and
  through **terminate → `AttachVolume` to a new instance** (`DeleteOnTermination=false`).
- **The image cache works** (pull 31.8s → **0.09s**).
- **Service Connect works on the EC2 launch type too** (verified from a Fargate client acting as the
  CP). `Endpoint()`'s contract does not have to change.
- **The CP can stay stateless** (ADR 0012). Instances, volumes and snapshots are all found by tag, and
  placement by ECS attributes.

## Decision 2 — ~~and yet we do not adopt it now~~ (continue with Fargate plus ADR 0044 decision 3)

> ⚠️ **Overturned by decision 10 (2026-08-15, the same day).** What follows is the record of the
> reasons at the time of deferring, and is not the current direction. Of the three reasons, (1) was
> already revised by decision 8 as "does not apply to the pool model", (2) is a comparison about the
> Fargate path, and only (3) (the operational surface going from 2 to 6 kinds) **remains as a price** —
> decision 10 takes it in the form of "run it in parallel as a separate adapter, so only deployments
> that use it pay".

Three reasons, all based on measurement.

1. **~~Startup does not get faster~~ (revised — see decision 8).** With one user = one fixed instance,
   stop→start→task RUNNING is **83.5s**, no different from Fargate's warm-home restart (**~84s** to the
   same point) — the 35 seconds saved on the pull are spent on instance start 19s, ECS re-registration
   1s and placement 13s. **But the pool model gives 22–27s**, so this must not be generalised into
   "EC2 does not make it faster". As grounds for deferring *this shape*, (2) and (3) remain.
2. **Decision 3 takes most of the benefit first.** The point of EC2 is I/O, but ADR 0044 decision 3
   (moving `node_modules` and the like to local storage) takes `npm ci` from 105s to 11s **with one line
   in the task definition and a branch in the entrypoint**. What is left for EC2 narrows to "the
   persistent areas (`~/repos`, `~/.local`) are fast too" and "no regeneration each morning".
3. **The operational surface goes from 2 kinds to 6.** Per workspace, from "a service plus an EFS
   access point" to "an instance, an EBS volume, a snapshot, a container instance registration, a
   service and a task definition". The ECS configuration has **zero production track record**, and this
   is not the moment to widen the surface.

**Cost is not a reason for deferring** — EC2 is in fact cheaper ($28.5 versus $39.6 at 160h/month with
a 45 GiB home; $7.7 versus $16.3 in a fully idle month). But since **EFS bills for what you use and EBS
for what you provision**, it is worth recording that the break-even fill rate is **26.7%**
($0.096 / $0.36).

## Decision 3 — what must be implemented if it is adopted (traps found by measurement)

These are pinned here because they will certainly be hit if forgotten when "we build it eventually".

1. **Resizing is a set of three steps.** Changing the type with `ModifyInstanceAttribute` while stopped
   makes the ECS agent **exit terminally** with `Container instance type changes are not supported` and
   never rejoin the cluster. You must do `DeregisterContainerInstance --force`, **delete
   `/var/lib/ecs/data/*`**, and `systemctl restart ecs` (measured at 46s to recover, with attributes
   preserved).
2. **Call `DeregisterContainerInstance` explicitly on deletion.** The SDK documentation states that a
   stopped or agent-disconnected instance is not deregistered automatically when terminated. Left alone,
   ghost registrations pile up.
3. **Do not depend on a public IP.** An awsvpc task ENI stays on an instance while the agent is
   disconnected, and in a multi-ENI configuration **no automatically assigned public IPv4 is attached at
   start**. In measurement that lost egress and the agent could not reconnect for 11 minutes.
   Production uses private subnets plus NAT so it is not exposed, but the premise is stated.
4. **The AZ becomes fixed.** EBS cannot cross AZs and a stopped instance retains its AZ, so if capacity
   is unavailable in that AZ the start fails. The only escape is recreating it in another AZ via a
   snapshot (30–40 minutes for 45 GiB).
5. **`State()` must be read together with the instance state.** A service's desired/running alone
   cannot say "the instance is starting" as `starting`.
6. **Keep the credentials alone on EFS, as a hybrid.** So that if a single-AZ, single-volume EBS is
   lost, the login information does not go with it (the seven items in `homeKeep` are under 100 MiB).

## Decision 4 — hibernation of long-unused users goes as far as a standard-tier snapshot; archive is not used

- Hibernation (stop the task → terminate → `CreateSnapshot` → delete the volume) and restoration
  (`CreateVolume` → a new instance → `AttachVolume`) both worked in measurement. **The only thing the
  user waits for is restoration's 122 seconds**; creating the snapshot (267s for 5.45 GB of real data =
  about 20 MB/s; 30–40 minutes for 45 GiB) can be asynchronous.
- The cost is **$4.80 → $1.00 for a user with 20 GiB used out of 50 GiB provisioned** (a snapshot bills
  only for used blocks).
- **It is 2.3× slower right after a restore** (reading 4 GiB at 57.4 MB/s versus a normal 135 MB/s).
  It applies only to what is touched, so it spreads out as "the first day is a bit heavy". It can be
  removed with `VolumeInitializationRate` (100–300 MiB/s, paid), but **Fast Snapshot Restore is
  $0.90/hour = $648/month** and is out of the question per user.
- **The archive tier ($0.0125/GB-month) is not adopted.** `RestoreSnapshotTier` takes **24–72 hours** to
  restore and carries a 90-day minimum charge. If it were ever used, it would be a feature stated
  explicitly in the Console as a separate state, "a dormant account", and could not sit on the
  continuum of automatic idle stopping.
- Hibernation is decided by **the last-used date, not by size** (the billing difference only matters for
  people who have not used it for a long time).

> **Decision 13 gave it one more role.** Hibernation was written as a cost measure, but it is also
> **the mechanism that makes automatic deletion reversible**. Making the retention sweep's action
> "hibernate" rather than "destroy" keeps the product in a state where **no path erases a home that
> nobody pressed a button for**.

## Decision 5 — ~~the gate for starting~~ (started without waiting for it)

> ⚠️ **Passed by decision 10.** **None of the five below can be said from measurement.** ADR 0044
> decision 5's implementation (hibernation enabled by default) went in, but with no re-measurement
> afterwards, **we started as a user's decision**. So this gate is not a record of "we proceeded because
> it was satisfied" but **a record kept so it is visible that we proceeded without satisfying it**.

After ADR 0044 decision 3 is implemented, proceed to the EC2 proposal **when any of the following can be
said from measurement**. Until then, do not start.

1. Even after decision 3, `git status` / `rg` on `~/repos` is observed to take over 5 seconds for one
   operation.
2. Regeneration each morning (`npm ci` plus the first build) exceeding 5 minutes becomes normal for some
   users.
3. EFS billing exceeds $10 per user per month.
4. **A request arrives that hits Fargate's size ceiling (16 vCPU / 120 GiB / ephemeral 200 GiB)** —
   this alone cannot be solved by decision 3, so it is a reason on its own.
5. **"Start in under 30 seconds" becomes a product requirement** (decision 8) — Fargate cannot
   structurally move from ~105s even with a warm home, and **only the pool model can produce 22–27s**,
   so it is a reason independent of the other four.

## Decision 6 — ECS Managed Instances is not an option

Confirmed against the type definitions in `aws-sdk-go-v2/service/ecs@v1.87.0`:
`InfrastructureOptimization.ScaleInAfter` **terminates** idle instances, `AutoRepairConfiguration`
**replaces** unhealthy ones, and `ManagedInstancesStorageConfiguration` **can only specify a size**
(there is no field pointing at an existing volume). **ECS owns the instance lifecycle, and the state
"stopped" does not exist.** Managed Instances is about "getting Fargate's ephemerality at EC2's price
and flexibility"; it is not about persistence.

## Decision 7 — revise docs/62's "(d) EC2 launch type = rejected"

There were four reasons at the time, but **the main one was wrong**, so it is rewritten (already
appended to docs/62 §62.5).

| The reason at the time | Verdict |
|---|---|
| **scale-to-zero's economics disappear** | ❌ **Wrong.** A stopped instance is not billed; only EBS is. EC2 is cheaper in the measured costs too |
| Capacity providers / ASGs / draining are added | ❌ **Not needed.** `launchType=EC2` works on a plain registered instance (measured) |
| AMI updates increase | ✅ **Valid.** This one remains (a long-lived instance holding an image cache needs a patch route) |
| It breaks "per-workspace means the CP is stateless" | ❌ It **does not break**, since everything is found by tag and ECS attribute. But the kinds of resource handled go from 2 to 6 |
| "The single-VM shape already exists as `ec2-single`" | ❌ **A different thing.** `ec2-single` is one all-in-one machine with no per-user isolation |

**The rejection itself stands as a conclusion (in the context of startup latency)** — measurement shows
83.5s versus ~84s, no difference, so it does not help docs/62's purpose. But **the reason is not
"scale-to-zero disappears" but "startup does not get faster".**

⚠️ **That applies only to the "one user = one fixed instance" shape.** Decision 8's pool model produces
**22–27s** and therefore **does help** even in the startup-latency context. docs/62's (d) is a record of
"that shape does not help", not "EC2 cannot be made fast". The axis for considering the EC2 launch type
is **I/O and persistence**, not startup latency, and those are handled by decisions 2 and 5 of this ADR.

**Note (2026-11-04, #3318): the AMI update route is now the Control Plane, not a stack deploy.** The "AMI
updates increase" row above stays valid; what changed is how the patch reaches the slots. The CP reads
Amazon's public ECS-optimized parameters (x86_64 and arm64) itself, passes the result as the `ImageId` on
every slot launch, and calls a slot outdated when its ImageId differs from the current AMI for its
architecture or when the launch template changed in more than its ImageId. The template version number
alone no longer decides. `SlotAmiId` / `SlotAmiIdArm64` / `Ec2SlotAmiArm64` remain as the initial and
fallback values.

## Decision 8 — if adopted, the shape is "a pool of generic slots plus swapping the EBS", not "one fixed instance per user"

We measured the shape in which **instances are not tied to users and only the per-user EBS is swapped**
(docs/64 §64.12).

- **`AttachVolume` to a stopped instance works** (3s). The path of waking from a stopped slot is start
  19s + registration 1s + attach/mount 8s + task 22s = **~50s**.
- **On a hot slot (left running), the swap is 22–27s** (24s to unload; the pull is 0.045s). **A quarter
  of Fargate's ~105s, and the only shape that also keeps a persistent home.**
- Placement needs only **the placement constraint `ec2InstanceId == i-xxx`** (no rewriting of
  attributes).
- Since the root volume (the image cache) is only needed **per slot**, storage is cheaper than the fixed
  model, which needs one root per user.

**A slot is exclusive to one user.** "Placing several users' tasks on one machine" did work technically
(mounting the EBS volumes on different devices with both tasks RUNNING; `MaximumEbsAttachments` is
**32** on the m7i family and is separate from ENIs), but **it is not adopted** — **EC2's on-demand price
is perfectly linear in vCPU** (m7i large / xlarge / 2xlarge are all **$0.0651 per vCPU-hour**), so
**packing them saves nothing at all on compute**. Co-tenancy only saves the per-slot root volume
(30 GiB = $2.88/month) and the amortised fixed host overhead (409 MiB measured), which does not balance
against sharing a kernel and a root. With exclusivity the pool model's advantages (Start 22–27s plus a
persistent home) survive intact, and since hot slots ≈ concurrently active users, **we pay for the same
amount of compute as running them concurrently on Fargate**. Note that with exclusivity the correct
thing is to **omit the task's `cpu` and let it use the whole machine** (on EC2, `cpu` is a reservation
of the instance's CPU units).

**The prices that remain even with exclusivity** (to be designed in if adopted):

1. **The root volume is shared with the previous user** — the container's write layer and `/tmp` remain.
   ECS's cleanup, `ECS_ENGINE_TASK_CLEANUP_WAIT_DURATION` (**3h in the agent README's default table**;
   there is also a `..._JITTER`), must be tightened.
2. **`/tmp` carries two risks, residue and shared capacity** — while running it is separated by a mount
   namespace, but it physically sits on the shared root volume and is readable by anyone who can reach
   the host (a route that did not exist with Fargate's per-task microVM). And one person filling it takes
   down everything on that slot. **On EC2 you can make `/tmp` a tmpfs with `linuxParameters.tmpfs`
   (`containerPath` plus a mandatory `size` plus `noexec,nosuid,nodev`)** (the Fargate revision sets no tmpfs, `runtime_ecs.go`) =
   nothing is written to disk, it vanishes at exit, and it has a cap. A quota on the write layer
   (overlay2 plus xfs prjquota) and deleting the container when the slot is returned go in alongside.
3. **A route is needed for the CP to run `mount` / `umount` on the instance** (measured with SSM
   SendCommand). **Always umount before detaching** (a forced detach corrupts the filesystem).
4. **A pool is needed per AZ** (EBS is AZ-bound).

**The speed/residue trade-off** (docs/64 §64.12.4): disposable slots (terminate on every return) leave
zero residue but **throw away the image cache too, returning to ~120s**. What we adopt is
**hot + exclusive + tmpfs + a short cleanup** (22–27s).

## Decision 9 — a new user's home is created from a "golden snapshot"

There is no need to make every new user pay for boot-install (4 CLIs 41s + rtk 1s + agy 6s = **48s**) and
a first `npm install` with an empty cache. **Bake one snapshot of a home that is boot-installed with a
warm cache, and create new users' EBS volumes from it** (measured in docs/64 §64.13).

- **`CreateVolume` (from the snapshot) plus attach plus mount is 17–20s.** The golden home's task is
  **RUNNING in 17s and ready 4s later** (`npm ci` 3.8s, no network needed). An empty home pays 15.3s over
  the network for the first `npm install`.
- **The lazy-hydration tax was zero for small files** — a full read right after a restore took 25.0s,
  **the same** as reading the source volume with the same contents after drop_caches (26.1s). The 2.3×
  tax seen in §64.7 shows up on **a 4 GiB sequential read**, and in home's access pattern (small files,
  IOPS-bound) hydration hides behind it. **A metadata walk over 23,012 files takes 0.118s.**
- **One golden for all users** (a snapshot can grow any number of volumes). The cost is $0.05/GB-month ×
  1.
- **Tie re-baking to releases.** When the image or a CLI pin is raised, re-bake the golden too (start one
  machine, run the entrypoint, take a snapshot). Forgetting means only new users start on old CLIs, so
  **the image tag is stamped on the golden and the CP reconciles it.**
  - **Addendum (2026-08-23, [docs/73](../log/73-dev-deploy.md) decision 3)**: reconcile by **contents**.
    In addition to `af-image` (a reference string), stamp **`af-image-fp` (a fingerprint made from the
    per-platform manifest digests)**; when both sides have it the fingerprint decides, and otherwise
    strings are compared as before. **A reference is not identity** — merely re-placing the same digest
    under a different tag triggers a re-bake (10 minutes and two slots in docs/72 §72.6.4), and
    conversely pushing new contents to a mutable tag leaves the strings matching while **an old home is
    distributed to new members**.

### 9-1 — the CP does the re-baking (2026-08-21, docs/64 §64.29)

The "if you forget to re-bake" above was **a promise kept by procedure**, and the only way to notice it
had not been kept was "a warning keeps appearing in the CP's log". **The trigger is not "we deployed"
but "the workspace image changed", and the CP already holds that judgement** (`goldenSnapshot()`
reconciles `af-image` and rejects an old golden). We turn a judgement it already holds into action.

- **The shape is the same as hibernation (decision 4). One step per tick, with state on AWS tags**
  (ADR 0012). Baking takes minutes, so no loop may wait on it. If the CP dies part-way, the next tick
  continues from where it stopped.
- **The seed is a reserved membership** (`af-golden-seed` in tenant `af-golden`) started **through the
  product's normal Start path**. Decision 9's proviso of not reimplementing the entrypoint applies here
  too.
- **★ Baking alone does not publish it.** It is first placed as `af-role=golden-candidate`, and **a
  different reserved membership with no history** (`af-golden-probe`) is started from that candidate;
  only once the Agent comes up is it promoted to `af-role=golden`. **A golden that cannot start looks
  entirely successful right up to "baked", and what breaks is the next new user, whose only symptom is a
  restart loop** (actually hit in docs/64 §64.28.3). The probe **must be a new membership**, because that
  fault only appeared **when the keep-side EFS was new**, and re-starting the seed would not catch it.
- **The brakes**: do not begin unless two slots are free (do not take them from real users; the price of
  having no golden is only a slow first start, which is no reason to evict anyone); give up after two
  failures on the same image; `AF_ECS_EC2_GOLDEN_AUTOBAKE=0` turns it off.
- **A rejected candidate is not deleted.** It is "why this deployment has no golden", and at the same
  time the tally for giving up. It is shown in the operations screen (the pool) too — a single log line
  flows past.

**An option not taken**: promoting the first real user's home to be the golden. It needs no seed and
looks neat, but it means snapshotting **a volume that already belongs to someone**, and "before they
touch it" becomes a race against time. Get it wrong and that person's data is distributed to everybody —
a silently broken pattern, so it is not adopted.

## Decision 10 — turn to adopting it. The shape is the pool model, **run in parallel as a separate adapter from the existing Fargate path**

**On 2026-08-15 we start, on the user's decision.** Decision 5's gate is not satisfied (none of the five
can be said from measurement). We proceed anyway because there are two things **we decided to go and get
rather than wait and measure**.

1. **Start 22–27s** (decision 8). Fargate cannot structurally move from ~105s even with a warm home.
   ⚠️ **That figure was revised downwards once the implementation was measured (decision 10-5). The
   22–27s was measured without Service Connect.**
2. **Lifting the size ceiling** (16 vCPU / 120 GiB / ephemeral 200 GiB). As in decision 5-4, this alone
   cannot be solved by ADR 0044 decision 3.

**So this start is not "demanded by measurement" but "led by a product judgement"** — decision 2's (3)
(the operational surface going from 2 to 6 kinds; the ECS configuration has zero production track record)
**remains as a price**, and it is taken by the two things below.

### 10-1. Run it in parallel as a separate adapter, `AF_RUNTIME=ecs-ec2` (not one line of the Fargate path changes)

`runtime_ecs.go` (Fargate) is **not touched**. The EC2 pool model is a new `runtime_ecs_ec2.go`, and
`ecs-ec2` is added to `newRuntimeFactory`'s profile branch.

- **The retreat being one line of profile** is the substantive substitute for the unsatisfied start gate.
  Branching on launch type inside one adapter would require a revert to retreat, and would put branch
  risk on the Fargate path too.
- **Common parts are factored out and shared** (the token/DEK in an SSM SecureString, `Endpoint()`'s
  Service Connect contract, `watchReady`, assembling the env). **Do not duplicate by copying.**
- Even with a different launch type, **`Endpoint()`'s contract does not change** (as in decision 1,
  Service Connect works on EC2 too).

### 10-2. P0 is the lifecycle only. The golden snapshot, hibernation and restoration come later

**P0 (the scope of this start)**: acquire a slot → `AttachVolume` → mount → place the task → `umount` →
`DetachVolume` → return the slot, plus `Start` / `Stop` / `State` / deletion. **Every trap from decisions
3 and 8 goes into P0** (making `/tmp` a tmpfs, `ECS_ENGINE_TASK_CLEANUP_WAIT_DURATION`, umount before
detach, a pool per AZ, `DeregisterContainerInstance`, no dependence on a public IP, the three-step resize,
the EFS hybrid, one user per slot). These are the kind of traps that cannot be "added later" — fix them
after hitting them and by that point a corrupted filesystem or someone else's `/tmp` residue really
exists.

**P1 onwards**: the golden snapshot (decision 9) / snapshot hibernation and restoration of long-unused
users (decision 4) / pre-warming and shrinking the pool.

### 10-3. The working disk `/scratch` is not injected on the EC2 adapter

ADR 0044 decisions 3 and 5 (moving artifacts to a working disk) address **EFS's small-file tax**, and on
the pool model home becomes a per-user EBS volume so **that tax disappears** (measured in decision 1:
creating 2,000 small files takes 30.7s on EFS versus 0.04s on EBS). The implementation is a complete
no-op unless `AF_WS_SCRATCH` is injected, so **the EC2 adapter does not inject it** — that is the default
judgement.

There is, however, **a different motive**: "keep the EBS home's snapshot and hibernation size small by
moving regenerable artifacts to the local root". That only starts to matter when P1 brings in the golden
snapshot (decision 9) and hibernation (decision 4), so **it is reconsidered then** (noting that decision
8's price 1, "the root is shared with the previous user", and the write-layer quota become design
constraints on `/scratch` directly).

### 10-5. What was learned by running the implementation on real AWS (details in docs/64 §64.16)

**"Start 22–27s", the grounds for adopting it, does not happen with Service Connect.** The 22–27s
decision 8 quoted was from the measurements in docs/64 §64.12, taken **with bridge networking and no
Service Connect**. The product uses Service Connect for CP → Agent reachability (`Endpoint()`'s contract,
decision 1), so as §64.4.3 says, **awsvpc plus SC adds roughly 20 seconds**. Measured through the
adapter, it is **a band of 13–95 seconds** (13.2s when everything is warm, 52–94s when moving an existing
home, 82s for a new home).

**It is still faster than Fargate's ~105s, but it is not "a quarter".** Decision 5-5 ("Start in under 30
seconds" being a requirement is a reason to start on its own) **cannot be met in this shape** — meeting
it would require dropping Service Connect and changing `Endpoint()`'s contract (having the CP resolve the
instance's private IP and a fixed port itself), which is a separate decision. The persistent home, the
I/O and the lifted size ceiling are obtained as originally expected, so the adoption itself stands.

The implementation was wrong in four places against measurement (docs/64 §64.16.2). Two of them were
design holes:

- **Putting a `PosixUser` on an EFS access point makes the task fail to start on the EC2 launch type**
  (ECS hands EFS to Docker, and the `lchown` in the stage where Docker replicates the image's ownership
  information is rejected). Fargate mounts EFS itself and has no such path.
  → EC2 uses a dedicated access point with no `PosixUser` (`rootDirectory` is shared, so the contents
  continue across a profile switch).
- **Reading "attached but no service" as `starting` makes Start a permanent no-op** (Start returns early
  on `starting`, so nobody can start a workspace that died between the attach and the CreateService).
  → Only **a claim tag with an expiry** is allowed to declare that convergence is in progress.

The other two are handling AWS's eventual consistency (a device is released 8–9 seconds after the detach
response; a window where `DeleteVolume` returns `VolumeInUse`).

### 10-4. Two decisions that moved once implemented (details in docs/64 §64.15.9)

1. **Drop `noexec` from `/tmp`'s tmpfs by default.** Decision 8 said `noexec,nosuid,nodev`, but in a
   development container installers and test runners execute from `/tmp` every day, and `noexec` breaks
   that in the shape of "Permission denied". What decision 8 actually wanted —
   **"nothing is written to the shared root" and "there is a cap"** — both hold without `noexec`.
   The default list is therefore `exec,nosuid,nodev`: `exec` has to be named, because Docker mounts
   every tmpfs `noexec,nosuid,nodev` and only an option listed after that overrides it, so a list
   that merely omits `noexec` still yields a noexec `/tmp` (#3682). `AF_ECS_EC2_TMP_OPTS` replaces
   the list; `noexec,nosuid,nodev` restores decision 8.
2. **The occasion for decision 3-1 (the three-step resize) disappears in the pool model.** Users are not
   tied to instances, so a resize becomes **"move onto a slot of a different size"** (Stop → attach to a
   different pool → Start) and never calls `ModifyInstanceAttribute`. Trap 1 was the kind that
   **disappears the moment the shape is chosen**. The procedure itself stays in decision 3, for "changing
   a slot's type operationally".

## Decision 11 — a slot is "put to sleep, not returned" (deferred return + idle stop + eviction only at the cap)

Running the implementation on real AWS (decision 10-5) showed that **Start's speed is decided by whether
home is already on the slot** (13.2s if it is, 52–94s if it must be moved). So **do not detach on Stop**.
Details in docs/64 §64.17.

1. **Deferred return**: `Stop` only sets the service's desired to 0, leaving home attached.
   **The affinity is the attachment itself**, so there is no need to remember "which slot last time"
   separately — the same person naturally returns to the same slot, on the fastest path (keeping
   ADR 0012 intact).
2. **Idle stop**: the sweep loop issues **`StopInstances`** at `AF_ECS_EC2_SLOT_SLEEP_SEC` (15 minutes by
   default) — never terminate, so the image cache stays on the root. A stopped slot **bills only for the
   root EBS** ($9.6/month versus $95 running), and the person's return takes ~90s.
   ⚠️ **This also fixes a design omission in P0** — P0 never shrinks, so it **paid for the peak
   concurrent machine count 24/7**.
   ⚠️ **It is a different thing from the existing reaper** (`AF_WS_IDLE_TIMEOUT` / a tenant's
   `ws_idle_timeout`). That one **watches people and stops the workspace** (runtime-independent). This is
   **a second tier that takes effect after it** and **stops the instance of a stopped workspace**. They are in
   series, so the actual wait is "the reaper's setting + 15 minutes". They are named differently so as
   not to be lumped together as "idle".
3. **Eviction only at the cap**: below the cap, grow the pool (with idle stop in place, the waiting cost
   of the extra machines is just the root EBS). Only at the cap is a slot taken from **the longest-dormant**
   user. **A running one is never chosen.**
   ⇒ `AF_ECS_EC2_MAX_SLOTS` decides "how many slots are held" and `AF_ECS_EC2_SLOT_SLEEP_SEC` decides "how
   many of them are running" — a division of roles.
4. **No pre-warming of hot free slots** (the user's decision). The first person in the morning pays ~90s
   (waking a stopped slot) or 135s (the pool is empty).

**Do not umount when detaching from a stopped slot** — SSM does not reach it, and the mount is already
gone (stopping an instance is a normal shutdown and systemd unmounts). Waiting on an umount that cannot be
delivered would make a sleeping slot permanently unreclaimable.

## Decision 12 — remove startup time from the reasons for adopting (a second downward revision by measurement)

Decision 10-5 corrected it to "22–27s was without SC; measurement gives 13–95s", but **re-measuring with
deferred return in place gave 43–110 seconds** (docs/64 §64.17.5). And §64.16's 13.2s **appeared once in
three runs under the same conditions and does not reproduce** (most naturally read as having hit a window
where the previous task was still counted in `RunningCount`).

**Against Fargate's ~105s warm restart, there is almost no startup-time advantage.** The 35s saved on the
pull is eaten by awsvpc's ENI plus Service Connect (about 20s), the CP's mount (an SSM round trip of
10–20s) and the propagation of the service update.

> ⚠️ **Correction (docs/64 §64.38, 2026-08-26)**: the "SSM round trip 10–20s" was an estimate; measured in
> production it is **2–4 seconds** (`af-mount` itself has a median of 0.6s, n=37). What eats the time is
> not the mount but **ECS's task placement and container start (90–120s)**. **The conclusion (almost no
> advantage; the reasons for adopting are I/O, persistence and size) is unchanged.**

> ⚠️ **It turned out we were creating 40 seconds of it ourselves (fixed; docs/64 §64.39, 2026-08-26)**: of
> that, **40 seconds** are made not by ECS but by **how we issue the request**. `upsertService` issues
> "`desiredCount` 0→1" and "swap the task definition" in **one `UpdateService`**, so ECS **satisfies the
> increment against the old revision's deployment first** — if the slot the old revision points at is
> alive, **a task on the old image runs for one or two minutes and sits alongside the real one in Service
> Connect**, and if it is gone it **spins for about 41 seconds** because `MemberOf` is unsatisfiable.
> **40% of starts (6 of 15) on the production deployment** hit it, and the difference is a consistent
> +39.7 to +40.7 seconds.
> The fix (implemented) is (1) update only the td first → (wait for the `ACTIVE` old deployment to
> disappear, measured at 10–23 seconds, overlapping the 18s wait for the slot's ECS registration) → (2)
> `desiredCount=1`. The A/B is measured (one call = 2 tasks; split = 1 task). ⚠️ **Sending
> `ForceNewDeployment` in (2) puts it back.** The saving differs by path: waking or building saves the
> whole ~40 seconds, while **moving onto a running free instance exposes the wait and saves 20–30 seconds**.
> Alongside that, **the fingerprint is baked into the revision's docker labels so a `lastTaskDef` miss is
> re-asked of AWS** (`serviceTaskDefIfFingerprint`). A process-local cache is always lost on a CP restart
> = on every deployment, and it **registered a new revision and rolled the service even when the contents
> were identical**.
> ⚠️ **Verified on a real-hardware harness** (docs/64 §64.39.8): after the fix, both a Start that changes
> the task definition and a Start simulating a CP restart produce **one task**, the latter with **zero new
> revisions**.
> ⚠️ **The biggest error found there was the wait's cap** — it had been 25 seconds so as to fit inside the
> Start HTTP request, but real retirement takes **53–55 seconds**, and the 25-second version cut it short,
> scaled up and **stood up two tasks on the spot**. The wait was moved **outside the request** (`bg`) and
> the cap raised to 90 seconds.
> ⚠️ **The only racy part was "whether one combined call creates that condition"** (§64.39.10).
> **Given the condition (raising the count while an `ACTIVE` exists) plus `maximumPercent 200`, two tasks
> is deterministic**, and an A/B on the same substrate split 2/2 versus 2/2.
> ✅ **So the real fix is the service's `deploymentConfiguration`** — changing the default 200% to
> **`maximumPercent 100` / `minimumHealthyPercent 0`** (`ec2SingleTaskDeployment`) means **ECS cannot
> stand up a second task for this service**. §64.39's mechanism disappears structurally, so **the
> retirement wait (53–55 seconds on real hardware) was deleted entirely**.
> ⚠️ **Put the setting on all four call sites** (the default is on AWS's side, so services created before
> this change stay at 200 until somebody sends it). ⚠️ `minimumHealthyPercent 0` admits "running may reach
> 0 during a deployment", and it is the necessary counterpart because **at max 100% there is no room to
> stand the new one up first**. Two tasks at once on a workspace is **always harmful** (SC splits across
> both), so it is semantically right as well.
> ✅ **Passed on a real-hardware harness (docs/64 §64.39.11, 2026-08-27)**: a new service is `100/0`, and a
> task-definition-changing Start against **a service reverted to 200/100** (i.e. every production service)
> **returned to `100/0`, one task, and zero tasks on the demoted deployment**, on both runs. The ordering
> was measured too: **`max=100` costs +4s and `desiredCount=1` +6s** — **safe from the very first Start
> after deployment.**
> ⚠️⚠️ **`maximumPercent 100` cannot be sent on its own (§64.39.12; a production incident on 0.12.3)**:
> ECS's **AZ rebalancing rejects `maximumPercent <= 100`** (400), and `availabilityZoneRebalancing`
> **is fixed at creation time, with an omission in `UpdateService` meaning "keep the existing value"**.
> Services created by the new version pass because `CreateService` silently sets it to DISABLED, so
> **only services created by the old version become unstartable**. `ec2NoAZRebalancing` (DISABLED) is
> **sent on the same four call sites**. Since the task is pinned to one machine and home cannot leave that
> AZ, **there is nowhere to rebalance to** — DISABLED is the correct value, not a workaround.
> ★ **§64.39.11 was green because "the pre-upgrade state" was created with an `UpdateService` against a
> new service** — **a new thing you made and then edited is not an old thing.**
> ⚠️ But **"40 seconds" has not gone entirely**: the count first goes into the demoted `ACTIVE`, and moving
> to `PRIMARY` takes **29–42 seconds** (harmless, since no task can be stood up, but slow).
> ⚠️ What 100% caps is **one task in total**, not "one `PRIMARY`" — there is one observation of the demoted
> side taking that one first (it never becomes two at once).
> ⚠️ The Fargate side (`runtime_ecs`) is **in the same shape** — the surface this decision says it does not
> change. But **it reproduced once on real hardware** (two Starts giving 2 tasks then 1), so it is no longer
> speculation. Whether to fix it is left as a separate judgement (docs/64 §64.39.6.3).

So **the reasons for adopting the EC2 pool model narrow to two: "I/O and persistence" and "lifting the
size ceiling"**. Decision 5-5 ("Start in under 30 seconds" being a requirement is a reason on its own)
**cannot be met in this shape** — meeting it would require dropping Service Connect and changing
`Endpoint()`'s contract, which is a separate decision.

**The adoption itself stands** (a persistent home, 8–30× small-file I/O, and the lifted size ceiling are
all confirmed on real hardware). But **do not sell it as "faster"**.

> **Re-measuring in a production-equivalent setup (private subnets plus NAT) did not move it** (docs/64
> §64.19.2). A warm return is 84–97s. The network's shape does not affect startup time.

## Decision 13 — create a seam for "destroying" a workspace. **The automatic path only goes as far as hibernation**

Decision 10-5 implemented `Destroy`, but **there is no caller anywhere**. Trying to wire it up revealed
that this is not "connect it to an existing hole" but **creating a new operation, destroying a
workspace**.

**Three facts settled first** (confirmed by reading `control-plane`):

1. **Removing a membership is not the seam.** `DELETE /api/admin/memberships` is a **logical delete**
   (`status='inactive'`) and is **explicitly designed** as "keep the workspace, home and encrypted
   secrets; restoring is just re-inviting" (`removeMembership` in `tenants.go`). Adding destruction there
   contradicts the intent of decisions 22/27.
2. **ADR 0028 (the deletion lock) does not cover workspaces.** It protects sessions, working copies and
   conversations, and the lock lives **entirely inside home** (`~/.config/agent-fleet/`). In other words,
   **when destroying a stopped workspace the CP cannot read whether a lock exists**. docs/64 §64.15.9 (3)
   said "wiring is ADR 0028's homework", but what it actually meant was "there is no seam anywhere".
3. **The hole is not only in ecs-ec2.** Fargate too has two per-membership EFS access points, two SSM
   SecureStrings and an ECS service that outlive the membership. docker and native leave `dataDir`.
   **Even ecs-ec2's `Destroy` was incomplete** — it deleted the EBS but left the service, the access points
   and the SSM parameters (it did not fold up the `base`-side resources).

### 13-1. Split into two operations of different strength

| | Trigger | What it does | Reversible |
|---|---|---|---|
| **Hibernate** | An automatic sweep N days after stopping | Take a snapshot, then delete the volume. The next Start restores from the snapshot | ✅ |
| **Destroy** | Only when a person presses | Delete everything, including the hibernated snapshot | ❌ |

**The point of the split is that the automatic path is never irreversible.** "A home disappears though
nobody pressed anything" must not be in the product. **Decision 4's hibernation (a standard-tier snapshot,
decided by last-used date) becomes the automatic sweep's action directly** — decision 4 was written as a
cost measure, but **it is simultaneously the mechanism that makes automatic deletion reversible**.

### 13-2. Three triggers. Anything irreversible only when a person presses

1. **An explicit admin operation** (`DELETE /api/admin/workspaces {tenant_slug,user_key}`) — destroy.
   **It targets inactive memberships only** (so a stray click in the admin screen cannot erase the home of
   someone still employed). Recorded in the audit log.
2. **The retention sweep** — hibernation only. Off by default.
   > **It briefly fell to per-deployment, and decision 14 brought it back.** The sweep loop derives the
   > world from EC2 tags and can see neither tenants nor the CP's database (ADR 0012), so the first
   > implementation had only `AF_ECS_EC2_HIBERNATE_AFTER_SEC`. Resolved by moving the trigger up to the
   > reaper.
3. **`purge=true` on removing a membership** — destroy. For finishing an offboarding in one action.
   The default is false, and the current "keep the home" contract does not change.

### 13-3. `Destroy` is implemented in all four adapters

To avoid "the same button works or does not, depending on the environment". `runtimeDestroyer` moves to
`runtime.go` (the port side).

| Adapter | What is folded up | What remains |
|---|---|---|
| docker | the container, the network (Stop handles those), `dataDir` | nothing |
| native | the process (Stop), `dataDir` | nothing |
| ecs (Fargate) | the ECS service, two EFS access points, two SSM parameters | ⚠️ **the actual data on EFS** |
| ecs-ec2 | the four above plus returning the slot, the home EBS and its snapshots | nothing |

⚠️ **On Fargate the CP cannot delete home's actual data.** The EFS directories
(`/home/<membership>` and `/claude-config/<membership>`) cannot be deleted without mounting, and deleting
the access point leaves the data. **The billing remains too.** So that nobody "thinks they deleted it",
`Destroy` **reports the paths left behind as an explicit return value rather than an error**, and puts them
in the audit log. Actually emptying EFS would require running a throwaway task, which is a separate
decision.

### 13-4. Its relationship to the deletion lock

The inside of a stopped workspace cannot be read, so **destroying a workspace cannot respect ADR 0028's
lock**. That is not laziness but a structural consequence of where the lock lives (inside home).
Therefore:

- **Hibernation does not conflict with the lock** (it is reversible and the contents live on in the
  snapshot). That the automatic path only goes down this route is right on this count too.
- **State explicitly that destruction is an operation that overrides the lock.** Write it in the UI the
  admin presses.

## Decision 14 — put hibernation's trigger in the reaper (the sweep loop only "resumes" things)

Decision 13-2's "enable it in tenant settings", delivered in implementation. **The layer that decides
timing and the layer that does the work were separated.**

| | Decides | The world it can see |
|---|---|---|
| **the reaper** (`hibernateHome`, tier 3) | **when to begin** | the tenant, `limits`, `last_active_at` (i.e. the database) |
| **the sweep loop** (`sweepVolume`) | **how to advance what has begun** | EC2 tags only (as in ADR 0012) |

- The seam is `hibernatingRuntime` (`BeginHibernate`), **one method on an optional interface**. Like
  `runtimeDestroyer`, only ecs-ec2 implements it — on other runtimes **tier 3 does not half-work; it does
  not exist**.
- The setting is `limits.home_hibernate_after`, with the same resolution rule as the other two idle
  settings (empty = the deployment default `AF_ECS_EC2_HIBERNATE_AFTER_SEC`; `"0"` = do not hibernate for
  this tenant).
- **Tier 3 looks at stopped workspaces.** Tiers 1 and 2 return immediately for anything not `running`, so
  the trigger has to go **beyond** that return. Get this wrong and it never fires despite the setting being
  enabled.
- **Do not mix `bootTime` into tier 3's clock.** `idleBase` (tier 2) uses the process start time as a
  lower bound — correct at minute scale, but hibernation's window is days to weeks. **On a deployment
  where the CP restarts more often than that window, the deadline moves backwards forever** (it looks
  enabled and never fires). The only readable thing is the persisted `last_active_at`, and **if it cannot
  be read, do nothing**.
- **`BeginHibernate` only begins.** If `af-hibernating` is already stamped it does nothing — the reaper
  and the sweep loop advancing the same hibernation at once would run two `CreateSnapshot`s and leave an
  orphaned snapshot billing forever. The only authority on whether it is running is the tag on the AWS
  side.
- **The sweep loop no longer starts hibernations.** The branch that carries a running one to completion
  stays (without a gate) — so that turning the feature off part-way does not leave you paying for both the
  snapshot and the volume. **As a side effect, a deployment that stopped the reaper
  (`AF_IDLE_SWEEP_INTERVAL=0`) no longer hibernates.**

## Decision 15 — only "people not yet bound" can have their AZ re-chosen

Closing the hole found in docs/64 §64.20.4. A new home's AZ was hard-coded to `anyAZ()` = **the first of
the configured subnets in id order**, and if there was no capacity there `runSlot` simply failed —
existing users kept working while **only new users could not be started** (which does not look like an
outage from outside).

- **For new homes only, if `RunInstances` returns insufficient capacity, try the next AZ** (`growPool`).
  An existing home stays pinned to its own AZ and fails — **standing up a slot somewhere it cannot go only
  adds an instance that cannot be attached to**.
- **Do not retry on failures other than capacity.** An invalid launch template or a quota overrun fails
  the same way in every AZ, and trying three times buries the real reason in the last one.
- **The substance is a change to the order of creation.** Previously the AZ was decided and **the volume
  was created first**. As long as a free slot exists the answer is the same, but **on insufficient capacity
  the only way to try elsewhere becomes "delete the volume you created and start over"**. Harmless for an
  empty home, but **for a home restored from a snapshot the data is lost the moment it is deleted**
  (`createHomeVolume` deletes the source snapshot once the volume is usable). **Not creating anything until
  the destination is decided** removes the choice entirely.
- As a side effect, **eviction at the cap now crosses AZs**. Previously it was "the longest-dormant within
  an AZ chosen before anyone was looking", which could *evict someone who stepped away ten minutes ago
  while leaving a week-idle home in another AZ*.
- ~~**No spreading** (it stays hard-coded).~~ → **Overturned by decision 16.**
- ⚠️ **Unverified on real AWS.** Insufficient capacity cannot be induced deliberately in a sandbox. The
  fake imitates AWS's error strings, but **whether it actually arrives with that string has not been
  confirmed on real hardware**.

### 15-1. No operation is built to move a user to a different AZ (hibernation is that operation)

EBS cannot cross AZs and AWS has no "move" — in reality it is always recreation via a snapshot, **which is
the same procedure as hibernation (decision 4)**. So no dedicated operation is added:
**stop → hibernate → make room only in the target AZ → Start** (the procedure is in docs/64 §64.20.7).

⚠️ **The destination cannot be named.** All you can choose is "in which AZ to make room". For one person
with a named destination, do the same four steps directly with the AWS CLI (a note in §64.20.7).
If naming the destination is ever to become a product operation, first decide where it lives (the member
detail in the admin screen) and **what happens when a Start arrives mid-capture** (the same problem as
§64.18.3.1).

## Decision 16 — spread new homes across AZs (overturning decision 15's "do not spread")

Decision 15 said "new homes clustering in the same AZ is intentional", without looking at the consequence:
**when one AZ goes down, the blast radius is not half but nearly everybody.** A home cannot be evacuated
(EBS does not cross AZs), so the only available move is "do not put them in the same place to begin with".

- `growPool` tries AZs **in order of fewest homes**. Ties keep the previous stable order.
- ⚠️ **There is a price.** A home in 1a can only ride a slot in 1a, so free capacity in the other AZ is
  worthless to that person, and **the pool grows instead of being reused** (more instances for the same
  number of people).
- **`placeHome`'s "prefer a free slot" is untouched.** Spreading decides only **where to stand up a new
  slot**, not whether to use one that already exists.
- If counting fails (an API failure) it falls back to the previous fixed order. That is not a reason to
  stop placement.

## Decision 17 — take periodic spare copies of home (the only escape from losing an AZ)

An out-of-AZ copy of home **existed only for people who happened to be hibernating**. An availability
incident can be waited out, but **if an AZ is lost, that home is gone.** Snapshots are a regional resource,
so this is the only escape.

- The trigger is the reaper's **tier 4** (a tenant's `home_backup_every`). It runs **regardless of idleness**
  — what it protects does not wait for people to go home. The seam is the optional `backingUpRuntime`
  interface, implemented only by ecs-ec2 (other runtimes' homes are not bound to one AZ in the first
  place).
- **Taking it while in use = a crash-consistent copy.** Quiescing would mean taking a working person's home
  away on a timer, which is worse as a product. ⚠️ This is **the opposite judgement from `bake-golden.sh`'s
  "do not snapshot while attached"**, and for the opposite reason (the golden is everyone's initial state
  and has the right to be clean).
- **It is never restored automatically.** A spare is by definition older than home, and silently handing
  over an old home is exactly the failure this ADR has consistently avoided. Restoring is an operator
  action (the procedure is in docs/64 §64.21.4).
- **A third role, `af-role=backup`.** Every existing query filters on `af-role`, so it is caught by neither
  restoration, nor hibernation's cleanup, nor the golden search. **`Destroy` deletes the spares too** (being
  a different role they are invisible to the other cleanups, and left alone a leaver's spares bill
  forever).
- **No state in the CP.** When the next one is due is read from the latest spare's `af-backup-at`
  (ADR 0012). Two replicas firing in the same window make one extra, but it is incremental so it is cheap,
  and the retention count drops it soon.
- **The interval is the tenant's; the count is the operator's** (`AF_ECS_EC2_BACKUP_KEEP`, default 3). How
  far back you may roll is the tenant's judgement; how many you pay for is the deployment's.
  **Only completed ones are pruned** — so the count does not drop below the setting during a replacement.

### 17-1. Avoiding an AZ based on health is not done for now

With a failure that does not return a capacity error (instances start but never register with ECS), new
users flow into a dead AZ and wait. No automatic skipping was added — **an operator removing it from
`AF_ECS_SUBNETS` is more reliable and the judgement is explicit**. If it is ever added, "skip for a period
after consecutive failures" is the minimum, but the failure mode of a false positive narrowing the whole
pool is worrying.

⚠️ **Decisions 15–17 are all unverified on real AWS.** Neither an AZ failure nor insufficient capacity can
be induced in a sandbox.

## Decision 18 — bake the slots' image cache into an AMI (rather than a seed instance per AZ)

> ⚠️ **Withdrawn by decision 19, and the implementation removed.** Baking really does remove the pull
> (measured 31.8s → **0.185s**), but **the first start of a custom AMI costs more than that** (a new user's
> Start goes from 144.0s to 179–192s). What follows is kept as a record of the judgement — the design was
> right, and **what was wrong was the premise.**

A newly stood-up slot's root is always cold, so **the first person in an AZ, growing to the cap, and
standing one up in a new AZ under decision 16's spreading** each pay for the image pull (pull 31.8s → 0.09s,
decision 1). The idea of "keep one stopped instance per AZ to warm just the root" is **right in principle**
— stopping is cheap, the value is in the root, and it need not be in the pool — but what we want warm is
the root rather than the instance, and **the way to have a warm root with no instance is an AMI.**

| | A seed instance | **An AMI (adopted)** |
|---|---|---|
| Scope | only the first person in each AZ | **every slot creation thereafter** |
| Number of AZs | one machine per AZ | **a regional resource; one covers every AZ** |
| Pool bookkeeping | needs contrivances to keep it out of the cap and the free list | it never appears |
| Contention | needs arbitration (attaching home first and then promoting reuses the same arbiter) | does not arise |
| Change footprint | a promotion path in the adapter | **just swapping `SlotAmiId`**. The adapter is unchanged |

- ⚠️ **Delete `/var/lib/ecs/data/*` before baking.** Leaving it makes **every** instance from this AMI
  believe it is already registered — exactly the trap already hit in decision 3-1.
- ⚠️ **Do not bake with `af-role=slot`.** The CP builds its world from that tag, so somebody's home would
  land on the instance being baked. The script uses `af-role=bake`.
- **Staleness is handled exactly as for the golden (decision 9).** `af-image` is stamped on the AMI and the
  CP reconciles it and keeps saying so in the slots tab. Forgetting does not break anything, only slows it
  down, and there is nowhere else to notice. The reconciliation reads **from the instance's ImageId** (so
  that merely fixing the template is not reported as "improved"). On a mixture, it reports **the side still
  paying for the pull**.
- **The adapter does not choose the AMI.** The launch template does; the CP only reports.

### 18-1. The CP's task role had no snapshot permissions (fixed at the same time)

Found while adding `ec2:DescribeImages`. `Ec2SlotPool` in `20-platform.yaml` has
**no `DescribeSnapshots` / `CreateSnapshot` / `DeleteSnapshot` at all**. On a real deployment, hibernation,
spares and the golden would all fail, and since `createHomeVolume` first looks for the person's own
hibernation snapshot, **a new user's Start would not work at all**.

⚠️ **Why the real-hardware E2E did not catch it matters**: the harness runs with **the deployer's
credentials**, not the CFN task role. **"It worked on real AWS" is not "it worked with production's
permissions."** From now on this distinction is part of the practice of hardware verification.

**Addendum 2026-08-16 (the hole was closed)**: the harness now **extracts the policy of `CpTaskRole` from
`20-platform.yaml` verbatim**, creates a role with the same permissions, and runs **the product side only**
under that role (the test's own checks and cleanup stay on the deployer). The lifecycle E2E passed under it,
and the added snapshot permissions were confirmed to work on real hardware (docs/64 §64.23).
⚠️ **Not transcribing the policy by hand** is the crux. The moment you transcribe it, it stops being "the
permissions the template grants" and becomes "the permissions we think it grants", letting the same hole
through again.

## Decision 19 — do not bake into the slot AMI (withdrawing decision 18, from measurement)

Running `bake-slot-ami.sh` for real and standing up slots from the baked AMI, measurement showed that
**the aim was achieved and yet end to end it got slower** (a production-equivalent harness: NAT, two AZs,
m7i.large, compared within one session).

| | Plain ECS-optimized AMI | **The baked AMI** |
|---|---|---|
| A new user's Start (empty home, cold slot) | **144.0s** | **191.7s / 179.0s** (two runs) |
| Image pull at task start | 31.8s (decision 1) | **0.185s** (measured from the ECS agent's log) |
| Boot → registration with the ECS cluster (A/B, started simultaneously) | **21s** | **77s** |
| systemd's breakdown | loader 0.9s / initrd 1.0s / userspace 37.7s | loader 6.1s / initrd 8.9s / userspace **53.1s** |

**The reason is how an AMI is made.** A custom AMI's root is **lazily loaded from a new snapshot** (fetched
from S3 on first access) and is not warmed by wide use the way Amazon's ECS-optimized AMI is. And baking
adds real data (root usage 2.9G → 5.6G), so **there are more cold blocks**. It did not narrow on the third
machine either (77s to registration). The 30 seconds saved on the pull are paid back at boot, 30–56
seconds of it.

- **Stop.** `SlotAmiId` is faster left as the parameter for the plain ECS-optimized AMI.
- **Remove the implementation entirely** — `bake-slot-ami.sh`, the CP's `af-image` reconciliation
  (`readSlotAMI`, `ec2PoolStatus.SlotAmi*`), the Console's "slot image" panel and wording,
  `ec2:DescribeImages` on the CP task role, and the harness's cleanup. **"Mark it deprecated and keep it"
  is not adopted**: a feature not used by default is never run and rots quietly — and this time three
  errors in the script showed up **only on a real run** (the same shape as [[scratch-disk-inert-default]]).
  The record of the judgement stays in the docs and this ADR, so anyone who needs it can retrieve it from
  git history.
- **The only remaining reason for the effect is not speed** (not going to a registry at task start =
  independence from an ECR outage or pull throttling). That is not this ADR's reason for adopting, and
  **this pool does not terminate instances**, so the occasion to create a new slot is itself rare.
- **Startup time is not a reason for adopting in the first place** (decision 12). An optimisation for
  startup time that makes startup time worse has no reason to stay.

⚠️ **This too is an instance of "it does not run until you run it".** The script itself had two errors that
only appear on a real run (`--min-count/--max-count` do not exist in CLI v2; `rm -f /var/log/ecs/*` fails on
a directory — right after pulling 2.6GB). And **`SlotAmiId` takes an SSM parameter name, not an AMI ID**,
while the script and the README both told you to pass an AMI ID (i.e. the deploy would fail as written).
**Nobody thought any of the three were wrong at the time of writing.**

## Decision 20 — quarantine a slot that could not mount home

It happened on real hardware (docs/64 §64.24): the processes of a workspace whose home had been ripped away
fell into **uninterruptible sleep**, XFS froze trying to write back to a device that had gone, and the kernel
**kept holding the dead volume's NVMe namespace**. As a result the next volume attached did not appear in
`/dev` at all and `af-mount` failed with "no device". **And since the slot was still free, every subsequent
Start went there and failed the same way** — one machine's kernel jam silently became everybody's outage.

- **A slot that fails to mount is re-stamped `af-role=quarantined`.** Every pool query filters on that one
  tag, so **one write** removes it from the free list, from the cap's arithmetic and from placement, all at
  once. No state is added on the CP side (ADR 0012).
- **Detach home and drop the claim too.** So that the person's next Start can go to a different slot
  without waiting out the claim TTL.
- **Stop the instance.** Do not leave an instance that cannot accept tasks billing by the hour. Terminating is left to
  the operator's judgement (**🔴 correction, 2026-09-11: "this adapter has no `TerminateInstances`, §64.22.1" stopped
  being true with decision 23. It no longer means there is no way to terminate one, only that nothing does it
  automatically — the operator's hand is decision 30**). **Note that on real hardware
  this stop actually completed the stuck detach** (stopping → stopped returned the volume to `available`).
- **Keep it on screen.** It is removed from the pool's counts but not from the table — an instance that is still
  billing disappearing from the screen is a bill the operator cannot notice. The reason and the time are
  kept in tags too.
- Whether it can be repaired is outside the CP's remit (the kernel is jammed). **All it can do is stop it
  taking others down** — that is what quarantine is.

## Decision 21 — size stays "one axis, memory". The instance type is not chosen; **the instance it lands on is displayed as a result**

The same settings UI faces four runtimes (docker / native / ecs (Fargate) / ecs-ec2). Putting `ecs-ec2`'s
vocabulary (`m7i.xlarge`) in there adds an item meaningless to the other three. Conversely, as it stands
**two of the three axes on screen are lies on `ecs-ec2`** (below). Of three options we take (c) — **change
nothing about the storage form (three independent numbers, ADR 0044 decision 1); have the runtime declare
what those values become, and have the screen say exactly that.**

**First, the five discrepancies settled by reading the implementation** (the starting point of the design;
details in [docs/64](../log/64-ec2-persistent-workspace.md) §64.27):

1. **The CPU setting is discarded on `ecs-ec2`.** `fargateSize()` exists only on the Fargate path, and
   `slotTypeFor(memBytes)` looks only at memory. CPU does not enter the task definition either. **"Workspace
   CPU" on screen is an input field that does nothing on this runtime.**
2. **Memory is not a cap.** An EC2 task has only `memoryReservation: 512` (soft) with no hard limit
   (decision 8: one person per instance). `mem_limit` is **a "requirement" for choosing an instance**, not a cgroup
   cap. Someone who entered 4 GiB can use **the whole 8 GiB** of an m7i.large.
3. **The disk axis means a different thing.** On Fargate it is the working disk (ephemeral, lost on stop),
   but on `ecs-ec2` `homeGiB()` means **the persistent home's EBS size**. The on-screen note said "the
   working disk is lost when stopped; only home persists" — **the opposite of the truth**.
4. **The disk value only takes effect when home is created.** `ModifyVolume` is not in this adapter (a
   comment says "it can be grown online", but that is a property of EBS, not of the implementation).
   Changing an existing user's value does nothing. **And EBS cannot be shrunk.**
5. **The member detail's running indicator is always "stopped" on ECS.** `containerStats()` calls
   `docker inspect`, so on ECS variants where the CP has no docker it always returns `running:false`. As a
   result **"force stop" can never be pressed** (`disabled={!running}`). The same on Fargate.

**The two options not taken**:

- **(a) Let the instance type be chosen directly.** It would make tenant admins choose EC2 model numbers,
  and it cannot be displayed on the other three runtimes. Moreover **the choices are already closed by the
  operator via `AF_ECS_EC2_SLOT_TYPES`**, so the freedom the user has is only "which rung of the ladder" —
  and that is expressible as memory. (**In the operator-facing screen, the slots tab, the model numbers are
  shown** — that is where AWS's vocabulary is correct.)
- **(b) Make abstract sizes (S/M/L) the storage form.** S/M/L **already exist as presets**
  (`WS_SIZE_PRESETS`). Promoting them to the storage form would collapse docker's byte-accurate `--memory`
  and Fargate's 74 combinations into five names — which is exactly why ADR 0044 decision 1 chose independent
  numbers, and there is no reason to overturn it. **Presets stay "a presentation of valid combinations".**

**The specification of the adopted option (c)**:

- **The runtime declares the semantics of size.** `SizingProfile()` is added on the same optional interface
  as `WorkspaceImage()`, and `GET /api/admin/workspace-sizing` (available to tenant_admin) returns: whether
  the CPU axis has any effect, whether the memory axis is a "cap" or a "requirement", whether the disk axis
  is the working disk or home, the defaults, and — on `ecs-ec2` — the slot ladder. **The screen decides its
  wording and its fields from this declaration alone** (the same pattern as the existing use of `hasPool` to
  decide whether to show the hibernation and spare fields).
- **Do not show the CPU field on `ecs-ec2`.** Do not leave an input field that does nothing. But **send back
  the value that was read when saving** (so that hiding the field does not, as a side effect, zero a value
  configured for another runtime — a shape already hit with the disk field).
- **The memory field says "requirement" and shows the instance below it** (e.g. `→ m7i.large (8 GiB, dedicated)`).
  **0 (unset) means the smallest slot** — different from Fargate's "0 = the deployment default" — so that is
  stated too: "0 = the smallest slot (m7i.large)".
- **Presets are built from the ladder.** On `ecs-ec2` only, the slots' memory values are listed instead of
  S/M/L… (8 GiB / 16 GiB / 32 GiB). Do not recommend an intermediate value that does not exist.
- **The disk field says "home (persistent)" and states that it only takes effect at creation and cannot be
  shrunk.**
- **The ladder's vCPU is declared by the operator.** `AF_ECS_EC2_SLOT_TYPES` is extended to
  `type:memMiB[:vcpu]` (backwards compatible; the vCPU is not displayed when omitted). Adding
  `ec2:DescribeInstanceTypes` to ask AWS is not adopted — **adding one IAM permission to the CP's task role
  purely for a display** is not worth it against having the operator write one word they already know, and
  the latter can be verified without real hardware.
- **The member detail's running indicator comes from `State()`** (discrepancy 5). When docker's cgroup read
  returns nothing, ask the runtime again. This ends the state where "force stop" cannot be pressed on the
  ECS variants.

## Decision 22 — idle stop applies to "free slots" too, through the same single timer (a supplement to decision 11-2)

**Decision 11-2 only stopped slots dormant with a home attached.** The sweep loop's sleep check lives inside
`sweepVolume`, i.e. **inside a walk rooted at `af-role=home` volumes**, and **the moment a slot is
`releaseSlot`ed it leaves that walk**. After that no path issues `StopInstances` (`quarantineSlot` is only
for faulty instances, and `sweepGhostInstances` merely deregisters container instances **whose EC2 instance is
already gone**).

⚠️ **Hit on a real deployment** (the development deployment, 2026-08-23): **three `m*.large` machines with
zero tasks, running for over 24 hours**. In 24 hours of logs there is **not a single** `sleep` record. The
paths that hit it are (a) eviction, (b) a size or class change, (c) `Destroy`, and (d) **when the golden's
seed/probe finish**. The three machines on the development deployment were residue from (c) and (d), and
**they were burning ~$95/month each right next to `Ec2SlotSleepSec`'s description saying "~$9.6/month"**.

1. **Add a slot-rooted walk** (`sweepFreeSlots`). It looks at instances with `af-pool` plus `af-role=slot`
   that are running, and stops those with **no home attached, no live claim, and zero ECS tasks** after
   `slotSleepAfter`. Because it queries `af-role=slot`, **quarantined instances are naturally excluded**.
2. **⚠️ The `taskENIsAttached` guard must apply to the free path too.** Decision 3-3 says "stopping with a
   task ENI attached brings it back MULTI-ENI and silently loses the public IPv4 and egress", and that has
   actually been hit on real hardware. **Free slots are in the same window.**
   ⚠️ **"No home" is not the same claim as "nothing is on it".** There are paths where a task runs without a
   home, such as the baker's probe, so **ask both the EC2 side (volumes) and the ECS side (task count), and
   do not stop if either says "in use".**
3. **"Free since when" lives in the instance tag `af-slot-idle-since`** (RFC3339, UTC). Keeping ADR 0012
   (state lives on AWS) **leaves nowhere else** — a free slot has no home to write `af-idle-since` on.
   **It is written by `releaseSlot`** (the only place that knows the exact time), **and the sweep loop
   re-stamps it if missing** — the same "the actor writes it, the sweep loop repairs it" division as
   `af-idle-since`. **It is deleted when taken** (so a shorter-than-one-sweep occupancy does not leave the
   previous free time behind).
   ⇒ The answer is the same across a CP restart and across the two replicas that overlap for 51 seconds on
   every deployment (ADR 0053), and `StopInstances` is idempotent so a double call is harmless.
4. **Do not keep a single warm free instance** (extending decision 11-4's "no pre-warming" directly).
   Measurement (docs/64 §64.17.5) gives **a hot free slot 43.2s / waking a stopped slot 110.1s / growing the
   pool 135.4s**. **Keeping instances as stopped already buys "not paying the 135s"**, and leaving them running
   buys only **67 seconds** at a price of **$95 versus $9.6 a month**. The right way to put it is that the
   implementation so far was **unlimited pre-warming with nobody deciding the count**. A deployment that
   wants it can keep every machine warm with `Ec2SlotSleepSec=0`.
5. **Fix `Ec2SlotSleepSec=0` to mean "never sleep".** The description always said so, but the
   implementation was `idle < slotSleepAfter`, so **0 meant "stop at the first sweep" — the exact
   opposite**. It is aligned with `hibernateAfter`'s 0=OFF and, like §64.26's `AF_WS_IDLE_TIMEOUT=0`,
   **reads an operator's explicit off as off**.

6. **Both sides of the sweep loop treat "starting (a live `af-claim`)" the same** (docs/64 §64.31.6). The
   free side looked at it from the start, but **the home side (`sweepVolume`) only deleted expired claims and
   never looked at live ones**. `Start` runs `clearDormancy` first and `upsertService` last with the mount in
   between, so a sweep in that window (20–120 seconds; ⚠️ this originally said "the mount's SSM round trip,
   10–30 seconds", but measurement puts the mount at 2–4 seconds and most of the window is instance start
   plus ECS registration and placement — docs/64 §64.38) **re-stamps `af-idle-since` on a starting
   workspace**. It does not cause a premature stop (the clock goes backwards), but **the mark survives the
   start**, the operations screen shows a running workspace as "idle", and it becomes a candidate victim for
   `evictLongestIdle`.
   ⚠️ Its placement is **after the hibernation branch** (a claim must not stop a capture part-way), and
   **expired claims pass through** (`claimLive` looks at `af-claim-at`; writing "return if the tag exists"
   would let a dead launch pin a slot forever).

**What was not done**: a second grace parameter just for free slots (`slotSleepAfter` suffices; a free
slot's warmth is **worth less** than an occupied dormant one, so making it longer would be backwards).
~~**Terminating** (this adapter by design has no `TerminateInstances` — discarding an instance is the operator's
judgement, and discarding the image cache turns 110s back into 135s).~~
→ **Withdrawn (decision 23).** "Discarding an instance is the operator's judgement" also meant **the root volume
keeps billing until the operator notices and deletes it by hand**. That was hit on a real deployment
(docs/64 §64.32).

## Decision 23 — a stopped slot is **terminated** once more time passes (the next tier after decision 22, 2026-08-26)

Decision 22 made free slots sleep too, but **there is nowhere beyond sleeping**. This adapter has no path to
delete an instance, so **the number of retained root volumes grows monotonically and sticks at `Ec2MaxSlots`**.
Raising `Ec2MaxSlots` from 6 to 30 on the live `<prod-deployment>` was simultaneously signing up to "buying
30 roots indefinitely" (30 × 40 GiB × $0.096/GB-month = **about $115/month**). Three stopped slots were
**terminated by hand** to bring EBS back from 900 to 600 GiB.

**Add `AF_ECS_EC2_SLOT_TERMINATE_AFTER_SEC` / `Ec2SlotTerminateAfterSec` (default 0 = disabled), which
terminates an instance N after it stopped.** The recommended value is 4h.

- **Stopping and terminating stop different bills.** Stopped costs $0 for compute, but the root ($3.84/month)
  remains until the instance is gone. ⚠️ The root is `/dev/xvda` with `DeleteOnTermination: true` so **it cannot
  be deleted on its own** — "delete the root" *is* "terminate", and it is **one inseparable decision**.
- **What is lost is 25 seconds.** Waking a dormant instance is 110s versus creating a new one at 135s (§64.17.4),
  because the 32s of cold pull the image cache saves is eaten by instance start 19s plus ECS re-registration.
  Under an operating policy of "slower is better than unusable", that is affordable.
- ⚠️ **No warm floor (a minimum warm count).** An instance with a home attached is reported busy by
  `occupiedInstances` even when stopped, so it never appears in `freeSlots`, and **keeping it warm only helps
  the last N people**. Conversely, detaching home to make it generic means the next person pays wake plus
  attach plus mount = **115–117s** (⚠️ originally estimated at 123–143s using a 10–30s mount, i.e. about the
  same as a new one at 135s; replaced with the measured 2–4s, docs/64 §64.38), i.e. **taking 25 seconds from
  the owner to give 19 seconds to somebody else** — **a difference of 6 seconds**, not "nobody gets it".
  Even so the trade of giving up affinity is poor, and a fixed cost remains through the dormant period. The
  92 seconds worth buying are on **the running free instance** side ($95/month), and that is a reconsideration of
  decision 11-4's "no pre-warming", not this decision.
- ⚠️ **Detach home with `releaseSlot` before terminating.** With `DeleteOnTermination: False` it is not
  deleted either way, but if the owner Starts within terminate's ~60-second window, `placeHome`
  **derives placement from the attachment** and reads the shutting-down instance as "my slot", claims it, and then
  fails at `StartInstances`. `releaseSlot` is **anchored to the Start generation** so a racing Start falls
  back to re-mounting — `TerminateInstances` has no such undo.
- ⚠️ **Widen `sweepFreeSlots`'s instance-state filter to `running, stopped`.** While stopping was the last
  thing that happened to an instance, `running` alone was correct, but adding the terminate tier means **an instance
  disappears from the walk forever the moment it stops** — precisely the instances we want to collect.
- ⚠️ **When terminating ourselves, `DeregisterContainerInstance` (`Force: true`) first.** As decision 3-2
  says, the registration remains `ACTIVE / agentConnected=false`, and **a ghost that looks ACTIVE satisfies
  placement constraints**. `sweepGhostInstances` is the repair path for "instances that disappeared for other
  reasons"; there is no reason to leave the window open when we are the ones deleting it.

**As a result `Ec2MaxSlots` sheds one role.** It served as **A** the cap on concurrency, **B** the number of
retained roots, and **C** the eviction threshold, and A and B coincided only "because instances are never
terminated". The steady-state instance count now follows "activity plus the threshold", and **B falls away**.

**What was not done**: a warm floor (above). Separate thresholds for free and occupied (both answer the same
single question, "how many hours to keep an instance", and splitting them only adds operational surface).
Automatically terminating quarantined instances (`af-role=quarantined` is excluded from both walks — **the
evidence is deliberately kept**; the operator's own hand for that is decision 30).

## Decision 24 — eviction takes only "instances you can ride". But it **does cross tenants** (2026-08-26)

Two rough edges in decision 11-3 (eviction at the cap) found while working on decision 23. One is a bug, the
other an undocumented design judgement (docs/64 §64.33 / §64.34).

**(1) The type was not being checked (a bug; fixed).** `freeSlots` has filtered on instance-type from the
start, but `evictLongestIdle` filtered only on AZ and on itself. `placeHome` puts the home onto the instance won by
eviction directly with `attachHomeWithRetry` (it does not re-query `freeSlots`), so `slotTypeMatches` is not
consulted either. The result: **an xlarge user takes a large and lands on it, and ECS keeps refusing placement
with `no container instance met all of its requirements`** — stuck forever at desired 1 / running 0. The same
symptom as decision 21's "observed across architectures on real hardware".

**It survived because it is only exposed at the cap** (below the cap `growPool` runs, and a new instance is by
definition the right type). ⚠️ The fix is **making two copies into one** (`slotsOfMyType`) — as in §64.31.6,
the root cause is "the same judgement in two places, only one of which is right". A consequence is that
**the global longest-dormant is no longer necessarily the victim**.

**(2) It crosses tenants (left as is).** Tenant A's Start may reclaim tenant B's dormant slot. Forbidding it
produces the rule "tenant B cannot use an instance tenant A is not using", which creates "members who cannot start"
at the cap — the one outcome the operator stated they would absolutely avoid. What binds a tenant is
`max_workspaces` (how many may run **concurrently**), not which physical instance they land on. The victim's data
is not exposed (`releaseSlot` completes umount then detach; the root is "shared with the previous user" by
design anyway). ⚠️ **On a deployment where the sum of tenant caps exceeds the pool cap, this path surfaces as
"stealing from another tenant"**, but what should be closed is validation on the tenant-cap side, not a
restriction on eviction.

~~**What was not done**: terminating a wrong-type dormant instance while pinned at the cap and rebuilding the right
type.~~ → **Implemented in decision 26.** "Failing explicitly" still leaves **people who cannot start unable
to start**, which is the one outcome the operator explicitly said to avoid.

## Decision 26 — if the cap is filled with instances you cannot ride, clear one and rebuild (continuing decision 24, 2026-08-26)

Adding the type check to eviction in decision 24 turned "at the cap with every dormant instance the wrong type"
from "silently stuck" into "explicitly failing". Diagnosis became possible, but **from the user's point of
view both mean they cannot start**. The policy is "slower is acceptable, unusable is not", so this must not
fail.

A tier is added after ⑤ in `placeHome`: `evictLongestIdle` → (on failure) **`makeRoom`** → `growPool`. It tries
in order of speed (moving 109.7s → clearing and rebuilding 135s plus a terminate), and **the last one became a
"slow success" instead of a "failure"** — that is the whole of this decision.

- **Terminate rather than take.** The instance type is not an attribute a running instance can change.
  `evictLongestIdle` **has first refusal over every correctly sized instance**, so not finding one there means the
  rest are "instances that cannot be ridden however they are reused", and one of them is holding a slot.
  **The only way to free the slot is to delete the instance** (as in decision 23, the root cannot be deleted on
  its own).
- ⚠️ **Do not filter by AZ (the opposite of eviction).** Eviction **reuses** the instance and so is bound to
  home's AZ, whereas this **destroys an instance to buy a slot**, and since `Ec2MaxSlots` counts the whole pool,
  **freeing an instance in another AZ is worth the same**. Filtering would leave a requester stuck while an instance
  could have been freed.
- ⚠️ **Do not gate it on `Ec2SlotTerminateAfterSec`.** That is a knob for **idle cost**, where 0 means "keep
  the instance". This is about **people who cannot start**, and it only runs when the alternative is "the Start
  fails". The victim loses only the image cache (110s→135s next time) and not home (`releaseSlot` detaches
  first; `DeleteOnTermination: False`). And **the default is 0**, and **deployments with 0 are exactly the
  ones whose instances grow to the cap and stick there** (decision 23) — a gate would leave it ineffective on
  precisely the deployments that need this path most.
- **Take an empty instance before one with an owner** (it uses nobody's affinity, so it is free). Among owned
  ones, the longest dormant.
- **Do not take an instance with a live claim** (a landing Start has no attachment yet, and the claim is the only
  evidence). **Do not take one with even one ECS task** (a task can run without a home — the bake's probe).
  **Do not consider instances of your own type** (eviction has first refusal; destroying one would throw away a
  instance that could have been reused, and rebuild it). Quarantined instances stay out of both walks (decision 20).
- Right after terminating, `DescribeInstances` may still say `stopped`, so **wait until it drops out of
  `poolSize`** (`runSlot` re-reads the cap; without waiting, your own Start fails as "full" because of the
  slot you just freed).

**If there is not a single instance that can be cleared, return eviction's original error as it is** — "the pool
is full" is the one sentence that points at what the operator can do. That `makeRoom` does not become "delete
any instance at all" is pinned by tests. A stage was added to the launch dialogue too (`slot: making room`) —
**it is the longest wait in the product**, and falling back to something generic would leave the longest wait
the only one that does not name its reason.

## Decision 25 — reconcile the tenant caps against the pool cap. **A warning, not a refusal** (2026-08-26)

`setTenantLimits` validated only the terminal history retention days and the format of a time string; integer
quotas were **stored unchecked** (docs/64 §64.35). There are two ways it breaks, handled differently.

**(1) A negative number is refused (400).** Since 0 = unlimited, negative is not "a small cap" but **a cap
nobody can satisfy**. `max_workspaces = -1` makes `running >= limit` true before anyone starts, and that
tenant can never open a workspace again. A typo in a number field must not be something you discover through
a member's failed start.

**(2) Exceeding the pool cap warns (and still saves).** The capacity is **`Ec2MaxSlots` −
`bakeReservedSlots`(=2)** — a golden re-bake needs two slots at once, for the seed and the probe, and
distributing all of them means it can never bake again (the symptom being "new members' first start is slow",
noticed weeks later). The constant is shared with the baking side.

Why it is not a refusal:

1. **This endpoint cannot protect that invariant.** `Ec2MaxSlots` is a CP env, and **lowering it involves no
   API call**. A 400 that closes one direction only would be claiming a guarantee it cannot give.
2. **Oversubscribing is legitimate operation.** `max_workspaces` caps **concurrent** use, so deliberately
   exceeding it is right between tenants whose peaks do not overlap.
3. **A deployment already over the limit would be unable to edit any other field on this screen.** Saving
   unrelated settings would stop because of a condition they did not create.

⚠️ **0 means "unlimited", not "zero machines".** With even one such tenant the sum does not bind the cap, so
it is emitted as **a separate warning** from "exceeded" (`unbounded_tenants`).

⚠️ **The denominators differ.** `max_workspaces` counts *running/starting* workspaces, while `Ec2MaxSlots`
counts *instances that exist*, and **a stopped workspace holds an instance while counting against neither tenant's
allowance** (deferred return). So Σ ≤ capacity is **necessary but not sufficient**. Decision 23 narrows the gap
to "the last N hours" but not to zero. **Do not use one word for the two on screen either** — the cap field is
annotated "the number running concurrently", and the warning always carries this proviso.

It only applies **on runtimes that have a pool cap** (`slotCapacityReporter`). Elsewhere it is `ok=false`,
which means "there is no such question", not "everything is fine". There are two outlets, the save response and
the pool screen, and both **only carry it when there is a problem** (an "all fine" every time is not read when
it finally does appear).

## Decision 27 — put a time limit on "not registered yet". **If the instance's OS dies, discard it and re-place rather than wait** (a production incident, 2026-08-27)

Decision 20 quarantined "an instance that could not mount home". This time the same thing happened one step earlier,
**while ECS was being asked whether the instance could accept a task** — in a form nobody could notice.

It happened on real hardware (docs/64 §64.40): something inside a workspace held several GB of anonymous
memory, and **with zero swap the kernel's only means of reclaim was to shave the page cache**, so every process
thereafter kept re-reading its executable pages. **The root volume holds only 8.0 GB of data, yet it did
39.34 GB per 5 minutes for 3 hours** — **re-reading the disk's contents 4.9 times every five minutes** (refault
thrash). The instance's management stack (efs-utils' stunnel → the ECS agent → the SSM agent) **all died within 15
seconds**. All three EC2 status checks stayed `passed`, i.e. **from outside the instance was healthy**.

⚠️ **The OOM killer never fired once** (`hung_task` is 0 too; `OOMKilled=false`). **It does not fire in this
state** — because reclaim keeps succeeding, by destroying the cache.
★ **Do not read "no OOM" as "not memory".** During the investigation we did read it that way and once wrote the
**opposite conclusion**, "a hard memory limit will not help" (the history is kept in §64.40.2).

**So, in addition to decision 20 (quarantine), containment is needed**: `MemBytes` (a per-workspace RAM cap)
already exists and is used on the docker runtime, yet **only ecs-ec2 leaves `Memory: nil` and does not apply
it**. With a cap, the eviction pressure would have been **confined to that container's cgroup** and the instance's
management stack would have survived.
⚠️ But the "size" a user chooses is the instance's size, so putting `MemBytes` in directly makes the cap equal to
the whole instance and **leaves no headroom for the management stack**. It only means anything as
**"the instance's memory minus the management stack's share"**. (That containment is out of scope for decision 27
and is raised as a separate decision.) And with all three layers behaving correctly, the result was **a
deadlock nobody could recover from**: ECS cannot stop a task whose agent is gone → the task ENI is never
detached → the sweep correctly backs off with "do not stop an instance with an ENI" (decision 3-3) → Start reuses the
same instance by affinity and waits forever for registration → **the ingress cuts it at 60 seconds and the user gets
a 504.** Four presses gave four 504s, and the CP's log says only `500 1m0.0s` (two sides of the same event).

- **Add ECS registration to the `deferred` check.** The homeless path looked at `running && registered` from the
  start, but the affinity-reuse branch looked only at EC2's `running`. `deferred` is the flag deciding "run it
  on the caller's thread", and Start is inside a 60-second ingress. **On a healthy pool a running instance is
  registered, so this asymmetry is completely invisible in normal operation** — it only appears in an incident.
- **Once the grace (`AF_ECS_EC2_SLOT_LOST_AFTER_SEC`, default 5 minutes) has passed and EC2 still says
  `running`, the instance is not slow but lost.** `pending` instances are excluded — destroying an instance that is still
  booting turns "a slow Start" into "a broken Start", and the cost of being wrong is asymmetric (waiting too
  long only costs a few minutes).
- **Decision 20's teardown cannot be reused.** That was written on the premise that "nothing is running yet and
  the kernel is alive". On an instance whose OS is dead, every step quietly does the wrong thing — `DetachVolume`
  against a running instance never returns, an ordinary `StopInstances` waits for an ACPI shutdown nobody is
  listening for, and **stopping with a task ENI attached loses egress via multi-ENI (decision 3-3)**.
  So the order is reversed and one step is added at the front: **tag → force deregister → wait for the ENI to
  disappear → force stop → a normal detach after it has stopped.** Force deregistering is permissible because
  one slot means one home means one workspace, so **what disappears is only the caller's own (already
  unreachable) task**.
  **Amended (#7523):** the home comes off only once the instance reads `stopped`, never by force. An
  unreachable agent does not show that the container has stopped writing. An ENI that stays no longer holds the
  stop back, because the instance is quarantined and is not used again. An instance that does not stop
  keeps the home; the Start ends with that reason, and the next one moves the home once it has stopped.
- **Automate through re-placing home. The budget is one attempt.** Quarantine alone gives the user nothing here,
  unlike decision 20 (whose purpose was "stop it taking others down", with the person rescued by their next
  Start). Here the Start the person pressed is the thing failing, so we re-place and bring it back up.
  ⚠️ **The budget of one is the crux** — if the whole pool is broken for a reason this code does not
  understand, an unlimited budget would quarantine one instance per Start and **turn "a degraded deployment" into
  "an empty deployment"**. After two instances it gives up and returns to `stopped` (a state the user can retry
  from).
- **The claim is not dropped at quarantine time** (the only place this is the reverse of decision 20).
  `State()` looks at the claim and answers `starting`. Dropping it mid-re-placement would make the Console show
  `stopped` for a moment and invite a double Start. It is dropped when giving up, and if that is missed it
  expires on the claim TTL.
- ⚠️ **No state is added to the CP.** The grace is a poll count, the judgement is queries to EC2 and ECS, and
  the result is a tag — ADR 0012 as before.

⚠️ **The hole that remains is being unable to prove afterwards why memory ran out.** The slots have no host
memory metrics (neither CWAgent nor Container Insights is installed), and the journal is on tmpfs so dmesg and
any OOM killer record vanish the moment the instance is stopped. Even this time, memory exhaustion remained
**an inference from the shape of exploding EBS reads with zero writes**.

## Decision 28 — **detach the workspace from the instance**. The cap exists not to stop a runaway but to **stop the collateral damage** (2026-08-27)

Decision 8 said "an EC2 slot is used by one person, so the task reserves nothing", and decision 21 made size
"one axis, memory, with the instance it lands on as a result". Both are right, but **as a consequence of the two the
workspace's container can take the whole instance** (`Memory: nil`). The incident in docs/64 §64.40 happened there —
something inside the workspace held several GB of anonymous memory, and with zero swap the kernel's only reclaim
was shaving the page cache, so **the instance's management stack (dockerd / containerd / the ECS agent / SSM / efs
stunnel) kept re-reading its executable pages and all died within 15 seconds.**

★ **What we fix is not "stopping the runaway".** A user making their own workspace heavy is normal use of this
product and is not to be stopped. **What must be stopped is only the collateral damage.**

- **Put a cgroup limit (`Memory`) on the container.** It works because *where the pressure goes* changes:
  reclaim on exceeding the cap happens **inside that cgroup**. The management stack keeps its pages come what
  may, and a runaway is OOM-killed inside the cgroup and **visible from outside as `OOMKilled=true`** (a
  diagnosis rather than a mystery).
  ⚠️ **Put it on the container, not the task** — per task it would include the Service Connect sidecar ECS
  injects, whose size is not something the product may predict.
- ⚠️ **Protecting the management stack with `MemoryMin` cannot be the foundation** (judged on real hardware).
  docker's cgroup driver is systemd, so **the container also lands under `system.slice`**, and protecting the
  slice protects the workspace along with it. Per unit would work, but **the ECS agent is itself a container**
  and so falls into a transient scope where a systemd drop-in cannot be applied. It can help, but it cannot be
  the foundation.
- **The reserve is one fifth of nominal (clamped to 1024–2048 MiB).** ⚠️ **"Subtract 1 GiB" is not enough** —
  an m7i.large nominally at 8192 MiB actually has only 7784 MiB of `MemTotal` (measured), and the reserve must
  absorb **both** that ~5% and the management stack's measured 1.2–1.4 GiB. The real figure is available from
  `DescribeContainerInstances`, but **the task definition is assembled before the slot's registration is
  confirmed**, so using it would mean reordering `launch()` — a precision that a thicker reserve absorbs.
  If a rung is too small to share, **do not apply a cap at all** (leaving that deployment as it was is better
  than creating an unusable workspace).
- **Make the size display honest.** Before the cap, "8 GiB" meant both the instance and the workspace and was honest
  as one number. Afterwards they are different numbers, so **showing only the instance promises the person memory the
  cgroup will not give them**. `usable_mem_mib` is added, and the Console shows **what they can use first, with
  the instance in parentheses**. ⚠️ **Omit it on deployments with no cap** — there the instance is the answer, and showing
  two would be the lie.
- **The means of noticing only works once the cap is in.** The agent already returns `mem_used` / `mem_max` /
  `oom_kill_total`, and **`mem_max` is implemented to be deliberately dropped when the cgroup is unlimited**
  (docs/63 §63.9's "do not fill an unmeasurable axis with 0"). So on ecs-ec2 **only memory had no
  denominator**. Adding the cap **lights it up with the wiring already in place.**
  ⚠️ And **monitoring has to live outside what it monitors** — during the incident the agent was frozen, so
  self-reporting was useless. With the cap it does not freeze, which makes self-reporting trustworthy
  information.
- **The operator-facing alarms live in the substrate (CFN), off by default.**
  ⚠️ **What was missing was not measurement but an alarm** — `VolumeQueueLength` jumped from 0.005 to 2.0 in the
  incident's first minute, and `EBSByteBalance%` fell from 99 to 70. **The metrics were all there; nobody was
  looking.** ⚠️ But **CloudWatch cannot scope this to the stack** (the dimensions are VolumeId / InstanceId, and
  Metrics Insights cannot filter by tag), so it covers **the whole account**. That is why it is off by default.
  **Having the CP's sweep read CloudWatch is not adopted** — it needs a permission on the CP task role and
  introduces "a layer that interprets AWS metrics" into the product.

## Impact

- **Implement it** (P0's scope is decision 10-2). Add `control-plane/runtime_ecs_ec2.go` and add the `ecs-ec2`
  profile to `newRuntimeFactory` in `control-plane/runtime.go`. **`runtime_ecs.go` (Fargate) is not changed.**
- `deploy/aws/ecs/cfn/` — the slots' launch template, the instance profile (SSM plus joining ECS), user-data
  (`af-mount` / `af-umount`, `ECS_ENGINE_TASK_CLEANUP_WAIT_DURATION`), and EC2/SSM permissions on the CP task
  role.
- `workspace/workspace-notes.md` — the description of the persistence model (home becomes EBS, and `/scratch`
  does not exist).
- [docs/62](../log/62-ecs-start-latency.md) §62.5 — revise (d)'s rejection reasons (done).
- [docs/63](../log/63-workspace-sizing.md) §63.5.5 — a link to the conclusion of "to be considered in a separate
  session" (done).

**Surfaces added by decisions 23–25 (2026-08-26)**

- `deploy/aws/ecs/cfn/30-ingress.yaml` — `Ec2SlotTerminateAfterSec` (decision 23, default 0) and
  `Ec2HibernateAfterSec` (default 0). ⚠️ For the latter, **decision 4's feature existed from the start but had
  no CFN parameter, so on an ECS deployment there was no way to set the deployment default** (hand-editing the
  task definition is erased by the next deploy). "Default 0" was not a default but the only value that
  deployment could hold. A tenant's `home_hibernate_after` has been settable in the Console from the start, and
  that needs no deployment (docs/64 §64.36).
- `deploy/aws/ecs/cfn/20-platform.yaml` — `ec2:TerminateInstances` on the CP task role. Without it, every sweep
  is an AccessDenied that appears only in the CP's log while the bill keeps growing.
- `control-plane/limits.go` — `poolBudget` (decision 25). The tenant caps and the pool cap live in **the
  database and env** respectively and know nothing of each other, so the reconciliation can only live in the CP
  layer.

**Surfaces added by decision 27 (2026-08-27)**

- `control-plane/runtime_ecs_ec2.go` — `slotLostAfter` / `errSlotLost` / `abandonLostSlot` / `converge`'s retry
  budget. **No CFN parameter was added**: it is in the same family of "safe-side timeouts" as `CLAIM_TTL_SEC`,
  `WAIT_SEC`, `SWEEP_SEC` and `GHOST_AFTER_SEC`, a different lineage from the capacity and cost knobs
  (`Ec2SlotSleepSec` and friends). Enabled by default.
- No additional CP task role permission is **needed** — `ecs:DeregisterContainerInstance` has been there from
  the start for decision 3-2.

**Surfaces added by decision 28 (2026-08-27)**

- `control-plane/runtime_ecs_ec2.go` — `hostReserveMiB` / `workspaceMemCapMiB` / `slotRungFor`, and
  `container.Memory` in `buildTaskDef`. `AF_ECS_EC2_HOST_RESERVE_MB` = `auto` (default) | `off` | `<MiB>`.
  ⚠️ **An unreadable value falls back to auto** — this knob decides how much memory the user gets, and a typo
  must not be the reason "the cap disappeared" or "it will not start".
- `control-plane/workspace_sizing.go` / `console/.../adminShared.ts` — `usable_mem_mib` and `slotMemLabel`.
  The i18n key is `admin.ws_slot_usable`.
- `deploy/aws/ecs/cfn/40-ec2-pool.yaml` — `PoolAlarmEmail` (default "" = no alarms) plus an SNS topic and two
  alarms.
- ⚠️ **The cap goes into the task definition's fingerprint**, so the first Start on a deployment that changed
  the reserve registers a new revision and replaces the running task (the same behaviour as changing the image
  or the env).

## Decision 29 — cleaning up reserved workspaces follows **tags**, even with no database row (a real deployment, 2026-08-28)

Decision 9's bake (seed → snapshot → probe → promote) finishes by destroying the **workspace rows** of the seed
and the probe. On a real deployment that cleanup was missed (docs/64 §64.29.5) — the golden was published, yet
the seed's ECS service (desired 0) and its 50 GiB home remained on AWS, and **not one line appeared in the
log**.

★ **The cause is that the only entrance to cleanup was the database.** The things on the AWS side can be found
uniquely by tag (`af-workspace` / `af-tenant=af-golden` / `af-role=home`), yet cleanup can only act when it can
resolve membership → a workspace row. **The moment the row is gone, the tagged entities become findable by
nobody.** Since the row and the entity can break independently, a cleanup reachable from only one of them
creates a permanent leak.

- **Log every early return in `destroy`.** "There is no row (`!ok`)" and "it could not be read (`err`)" both
  returned silently, so **"cleaned up and there was nothing"** and **"could not clean up"** were identical in
  the log. It runs every tick, so a repeating failure is emitted once while the message stays the same.
- **When the row cannot be fetched, clean up by tag (`sweepOrphans`).** Limited to the reserved names
  (`af-golden-seed` / `af-golden-probe`, with the architecture suffix), the service and home are found by tag
  and deleted.
  ⚠️ **The drift sweeper cannot be trusted with this** — it walks homes by tag but **never deletes**. A
  detached home is indistinguishable from "a stopped workspace", and the only thing that can distinguish it is
  the baker, which holds the reserved names.
- **Safety is guaranteed in two tiers.** The caller confirms "a reserved name plus no row in the database", and
  the cleanup side refuses **a service carrying a task** and **a home that is attached or has a snapshot in
  progress**. EBS will happily let you delete a snapshot's source, so the latter is **our refusal**, not an API
  constraint.
- **Do not recreate under the name of a service being deleted (`DRAINING`).** Neither `UpdateService` nor
  `CreateService` works in that state, and throwing the latter gives `Create service is not idempotent`, which
  **reads as a bug in the caller**. It says "the previous service has not gone yet" and makes the existing retry
  wait.

⚠️ **A general rule**: when the entity is on AWS and the name is in the database, **a cleanup reachable only
from the database turns "only the row was deleted" into a permanent leak** — and while it leaks, the log looks
exactly like normal operation.

Code: `control-plane/golden_bake.go` (`destroy` / `sweep` / `warn`),
`control-plane/runtime_ecs_ec2_golden.go` (`sweepOrphans` / `snapshotInProgress`),
`control-plane/runtime_ecs_ec2.go` (`DRAINING` in `upsertService`).

## Addendum (2026-09-11) — decision 21's fourth finding is reversed: a home grows

Decision 21 listed five discrepancies between what the size editor said and what the runtime did, and
fixed four of them by making the runtime *describe itself*. The fourth it only described:

> **The disk value only takes effect when home is created.** `ModifyVolume` is not in this adapter (a
> comment says "it can be grown online", but that is a property of EBS, not of the implementation).
> Changing an existing user's value does nothing. **And EBS cannot be shrunk.**

Honest, and it left the request that actually arrives — *"please make my home bigger"* — with no answer
but destroy the workspace and recreate it, i.e. lose the home in order to enlarge it. **The implementation
is now the one the comment described.**

**What was added.** `ResizeHome` on the `ecs-ec2` adapter, probed as an optional capability the way
`MachineProfile` and `SizingProfile` are, and called by both writers of a quota row (the admin API's
`PUT /api/admin/user-limits` and the MCP `set_user_quota` tool) **after** the row is written.

**Six decisions, and the reasons that are not obvious:**

1. **It reports, it does not fail.** Every path returns a `HomeResize` and a nil error. The quota row is
   the administrator's *intent* and is kept whatever AWS can do with it today; failing the save would roll
   back an intent over something the save did not get wrong. The five outcomes are `growing` / `same` /
   `shrink` / `no_home` / `failed`.
2. **The Console switches on the outcome, never on the numbers.** `same` and `no_home` both present as two
   equal or absent figures and call for opposite sentences ("nothing to do" versus "this is the size the
   home will be created at"). A screen that derives the sentence from the numbers gets one of them wrong.
3. **Only one direction acts, and the asymmetry is EBS's.** A larger number grows the volume that exists; a
   smaller one is stored and reaches only the *next* home this member is given. There is no shrink to
   implement — so the disk axis is now declared `disk_grow_only` (replacing `disk_create_only`) and the
   field says which direction does what *before* anything is typed.
4. **`ModifyVolume` is synchronous, the filesystem is not.** The API call is the part that costs money and
   the part an administrator is standing in front of, so its refusal is visible; `xfs_growfs` cannot run
   until the modification reaches `optimizing` (seconds, occasionally minutes) and is handed to the
   background. **`optimizing`, not `completed`** — completed is EBS's background re-layout, which on a large
   volume runs for hours, while the capacity is already readable by the guest.
5. **`af-mount` runs `xfs_growfs` on every mount.** That is what makes losing the background step cheap: a
   home grown while it was *detached*, or one whose growfs did not land, catches up at the member's next
   start. Without it, a volume that grew and a filesystem that did not is the one failure mode that looks
   exactly like success — the member is told the disk went up and keeps seeing the old capacity.
6. **The volume is grown to the CLAMPED figure**, resolved through `resolveWorkspaceSize`, not to the number
   in the request body. The tenant cap (`max_workspace_disk_gb`, super_admin's to set) is otherwise enforced
   only at container start, and here it has to hold at the moment the money is spent.

**Two failures that are not ours and are surfaced verbatim.** EBS refuses a second modification of one
volume within **6 hours**, and a service quota can refuse as well. They are only distinguishable by their
message, so `HomeResize.Detail` carries AWS's text untranslated.

**The IAM statement is part of the feature.** `ec2:ModifyVolume` and `ec2:DescribeVolumesModifications` were
added to the CP's task role (`20-platform.yaml`). Without them the save stores the number, reports that the
volume is growing, and grows nothing — the same shape of silent `AccessDenied` as the missing snapshot
permissions in decision 4's note, and for the same reason: the live E2E runs as a deployer credential, not
as this role.

**And the screen was rearranged, by consequence rather than by "these are all buttons".** The member
detail's lower half was one *Operations* row in which "Set limits" stood between force-stop and wiping a
home, with the size editor unfolding *inside* that row of destructive controls. The control an
administrator reaches for weekly was mixed in with the four they must never press by accident, and the
form itself put the session cap — a different unit, mechanism and moment of effect — in the same pile as
the three size axes, because both happen to be stored on one quota row. Now: **Size and limits** is its own
card directly under the meters it explains, split into *Workspace size* and *Session limit* and still saved
by one request (the endpoint writes the whole row, so a separate save would erase the other half);
**Operations** holds force-stop, which is a pause and is no longer painted the danger colour; and clean
home / remove / discard / delete sit below a rule under **Cannot be undone**.

Code: `control-plane/internal/runtime/runtime_ecs_ec2.go` (`ResizeHome` / `growHomeFilesystem` /
`waitVolumeModified`), `control-plane/workspace_home_resize.go`,
`control-plane/internal/runtime/profiles.go` (`HomeResize` / `DiskGrowOnly`),
`deploy/aws/ecs/cfn/40-ec2-pool.yaml` (`af-mount`), `deploy/aws/ecs/cfn/20-platform.yaml` (IAM),
`console/src/features/settings/tenant/tenantMemberDetail.tsx`.

## Decision 30 — a quarantined slot is terminated **by the operator, from the Console** (2026-09-11)

Decision 20 stops a quarantined instance and keeps it as evidence, leaving the terminate to the operator's
judgement. Decision 23 decided not to automate that judgement (`af-role=quarantined` is excluded from both
walks). **What was left is that both of them assume an operator who deletes the instance, and nothing in the
product could delete one.**

It surfaced on a live deployment with one instance sitting quarantined. The screen says "terminate it once you have
taken what you need", the Console has no button for it, and the admin API has no route. An operator without
the AWS console — which is exactly what a super_admin handed only the Console is — has no move at all.

- **Add `DELETE /api/admin/ec2-pool/slots/{id}` (super_admin).** The adapter decides, re-reading the tags from
  AWS (ADR 0012). It accepts exactly four conditions — **this deployment's `af-pool`, `af-role=quarantined`,
  no home attached, no live claim** — and **refuses `af-role=slot` explicitly**: a working slot leaves through
  the dormancy series (decisions 22/23), and this route must not become a window where typing an instance id
  deletes a machine somebody is sitting on. Refusals come back as 404/409 with the reason; an operator's typo
  is an answer, not a fault.
- **Tasks are not a condition.** An instance `abandonLostSlot` gave up on can still hold the ENI of a task whose
  home has already been moved elsewhere — precisely the instance an operator comes to remove. `terminateSlot` calls
  `DeregisterContainerInstance(Force)` first, so ECS gives that task up.
- **Copy the quarantine reason into the audit log before deleting.** The reason exists only in the instance's
  tags and goes with the instance. That one line is what keeps decision 23's "the evidence is deliberately
  kept" true after somebody presses the button.
- **Still no automatic terminate.** A TTL that tidies up by itself (`…QUARANTINE_TERMINATE_SEC`) sits badly
  with evidence that lives only in tags and a deletion nobody performed. One hand is enough; a second one only
  adds operational surface.

⚠️ **A general rule**: a decision that says "this is left to the operator's judgement" has to check, in the
same breath, that the product contains a way to carry that judgement out. Without one it is not delegation but
a TODO nobody can execute — here it showed up as a 100 GiB root volume per instance (roughly $9.6/month on gp3 in
Tokyo) accumulating one instance at a time, indefinitely, on every mount failure.

Code: `control-plane/internal/runtime/runtime_ecs_ec2.go` (`TerminateQuarantinedSlot` / `terminateSlot`),
`control-plane/workspace_lifecycle.go` (`runtimeSlotTerminator`),
`control-plane/internal/tenantsrv/tenants.go` (`TerminatePoolSlot`), `control-plane/routes.go`,
`console/src/features/settings/tenant/ec2Pool.tsx`.

## Decision 31 — Clean home reaches the home: the administrator's deletes the volume now; a member's is not offered here yet (2026-09-30)

Recreate and both kinds of Clean home removed files under the Control Plane's own data directory. That is the
home on docker and native, and an empty `/tmp` in the CP task on AWS, where removing a path that does not exist
succeeds. On this target (and on Fargate) all three reported success and removed nothing: a member kept their
working copies, and an administrator's offboarding "Clean home" was audited as done while the leaver's home stayed
on its EBS volume.

- **The wipe is the adapter's.** `internal/runtime/home_wipe.go` declares `homeWiper` (a member's Recreate and
  Clean home, inside the member's request) and `homeEraser` (an administrator's Clean home, now, left stopped).
  An adapter that cannot reach its home claims neither. The CP refuses before it stops anything, with
  `home_wipe_unsupported`, and the Console reads `whoami.home_wipe` / `home_erase` and does not show the button
  (runtime.go: a button that works on one deployment profile and silently does nothing on another is worse than
  no button).
- **An administrator's Clean home deletes the home volume and its hibernation snapshots.** Emptying the volume
  needs it mounted, and a stopped workspace's home is usually on a slot that has gone to sleep, detached, or
  already a snapshot. `DeleteVolume` works in all of those states and takes the same time whatever the home
  holds. It is Clean home rather than Destroy because the seven `homeKeep` entries and the Claude state are on
  EFS (decision 3-6): the service, the access points and the secrets stay, and the next start builds a fresh
  home from the golden, as for a new member. The hibernation snapshots go because `createHomeVolume` restores
  the member's own snapshot first; one left behind would hand the erased home back. The pool sweeper advances a
  hibernation without the lifecycle lease, so a capture it started just before the volume went can be missing
  from an eventually consistent listing, and no wait makes a listing complete. The snapshots are listed twice
  (again after a short settle) as cleanup, and the guarantee is a record instead: `af-home-erased-volumes` on
  the member's keep access point, which outlives the erase, names the erased volumes, and the restore path never
  restores a snapshot of a named volume — it deletes it. A hibernation snapshot names the volume it was taken
  from, so this holds whenever the copy was taken and whether or not a listing saw it, and it never touches the
  copies of a home that was not erased. The record is written in two steps. Before anything is destroyed, the
  erase marks the home volume (and the volumes its listed snapshots came from) `pending:`; if that write fails,
  nothing is destroyed. Once the volume is gone the marks become plain ids. While a mark is pending the restore
  path restores nothing, because the volume may already be gone and any copy listed could be the home being
  erased; running Clean home again finishes the erase. An erase that fails with the volume still there takes its
  marks back, and if that write fails too, the member's next Start takes back every pending mark once it finds
  its live home among them. A Start holds the lifecycle lease, so no erase is running then, and while a mark is
  pending no home can be created, so a live home that is itself marked means no pending erase destroyed anything
  — not even the marks on older volumes a leftover copy came from. Until then the pool sweeper, which finishes a
  hibernation without the lease, keeps the volume: with a mark pending no copy would be restored, so deleting it
  would leave the home nowhere. Both halves are needed:
  an id written only after the deletion is lost whenever that one write fails, and a mark left on a home that
  survived would refuse its only legitimate hibernation copy. No id is ever dropped to make room, since a
  listing cannot prove that a copy of an erased volume is gone. A tag value holds 256 characters, about ten
  volumes; a full record refuses the next erase before anything is destroyed, and Destroy is then the way to
  remove that home. Measured on the sandbox account against the VolumeId EBS reports: a copy of an unrecorded volume is restored,
  the same copy is refused once its volume is recorded. The one thing it does not keep that docker keeps: a keep file a tool replaced since the last start
  (the entrypoint moves it to EFS at the next boot) goes with the volume.
- **Backups stay, and deleting them is a separate action.** A backup outliving the home is what decision 17
  made it for, so no cleanup takes one as a side effect. The member detail shows how many a member has and
  deletes them on the administrator's word (`GET/DELETE /api/admin/tenants/{slug}/members/{key}/home-backups`,
  audited as `workspace.delete_backups` when something was deleted). While the home still exists the backup
  schedule goes on taking copies of it — the reaper takes them without a lock — so the deletion lists twice as
  the erase does, and the offboarding order puts Clean home first. Destroy still deletes them too.
- **A member's Recreate and Clean home are not offered on this target yet.** Emptying a home in place needs a
  running slot — waking one, or attaching a detached volume, takes longer than the 60 s the ingress gives a
  member's request, and the handler starts the workspace right after. The shape that fits is to mark the volume
  and let the next Start wipe it after the mount and before the task runs. Fargate has neither a way to mount
  the EFS home nor a place to run one yet. Both are the follow-ups under the Status line.
- **The administrator's erase does not follow the request.** It can outlast the ingress idle timeout; cancelled
  halfway — slot released, volume not yet deleted — it would be reported as a failure while half of it had
  happened, and the audit entry would be lost with it. It runs under its own five-minute budget instead.

Code: `control-plane/internal/runtime/home_wipe.go`, `control-plane/internal/runtime/runtime_ecs_ec2.go`
(`EraseHome`, `HomeBackups`, `DeleteHomeBackups`), `control-plane/workspace_handlers.go`,
`control-plane/workspace_lifecycle.go` (`cleanHomeByMembership`, `homeBackupsByMembership`),
`control-plane/internal/tenantsrv/tenants.go`, `console/src/features/settings/workspace/DangerTab.tsx`,
`console/src/features/settings/tenant/tenantMemberDetail.tsx`.

**Note (2026-10-03, #1260): Fargate now has a place to run the removal.** The stack declares a one-shot task
(`HomeOpsTaskDef` in `30-ingress`) that mounts the EFS root as uid 0 and runs `af-cp efs-home-op` from the CP
image, so `homeKeep` has one definition. The CP starts it with `ecs:RunTask` (granted only for that family in
this cluster, `CpHomeOpsPolicy`) and reads the exit code with `DescribeTasks`. A marker parameter,
`/af-ws/<workspace>/home-task`, written before `RunTask` and holding the ARN after it, is the record of a task in
flight (RunTask, ListTasks and DescribeTasks are eventually consistent; GetParameter is not), so a Start or a
second operation is refused while one may run, across a CP restart. Only a task seen STOPPED releases it:
MISSING, errors and elapsed time prove nothing, so a marker that can never resolve is the operator's to delete. The wait for the workspace's own task needs
the service to count nothing running and every task it has seen (captured at Stop, or listed) described as
STOPPED; the running count alone drops while a task is still stopping, and a listing can lag. The root rather than the member's access point: a task definition's volumes cannot be overridden
per run, uid 1000 cannot remove read-only toolchain trees, and Destroy removes the access point's own root. The
command confines itself instead (a one-element membership id, a real mount, only `/home/<id>` and
`/claude-config/<id>`). A task takes minutes, so the member's Recreate and Clean home answer `starting` and
finish stop → task → start in the background under the lifecycle lease, and the administrator's Clean home and
Destroy answer 202 and write the audit outcome when the task ends. Destroy now removes both EFS directories
instead of returning them as leftovers, and a failed task keeps the workspace row for the retry. A stack
without the task keeps the old refusal, and `ecs-ec2` (whose Destroy runs this adapter's) never uses it. What
follows the task — the member's start, the audit outcome, Destroy's row deletion — lives in the CP process and
is lost if it restarts mid-task; the guide says how to finish by hand. Code: `control-plane/internal/runtime/runtime_ecs_home_task.go`,
`home_task.go`, `control-plane/workspace_handlers.go` (`memberHomeWipe`), `control-plane/workspace_lifecycle.go`.

**Note (2026-10-03, #1536 #1537 #1538): the same task on `ecs-ec2`, a failure that survives a restart, and its
cost tags.** `ecs-ec2` builds its runtime on the Fargate adapter and its Destroy ends in `base.Destroy`, so the
task was first switched off on its base: that Destroy was waited for inside the administrator's request, and the
task did not know the keep-list. Both are now handled and the switch is gone: the task also removes
`/home-keep/<id>`, Destroy on `ecs-ec2` answers 202 like `ecs` (`runtime.DestroyInBackground`; its own wipe and
erase still fit in the request), and only directories the task did not remove are still reported as leftovers.
The IAM is unchanged for that: `ecs-ec2` uses the same family and cluster. A member's background wipe that fails
is written to `workspace_auto_stop` (kind `home-wipe-failed`) instead of CP memory: that row already means "the
CP left this workspace stopped, and why", the tenant admins already read it, and the next start already deletes
it, so no migration was needed. The task's `RunTask` carries the workspace service's cost tags (`af-membership`,
`af-role=workspace`, `af-tenant`), granted as `ecs:TagResource` on a new task in this cluster only with
`ecs:CreateAction=RunTask` and the service's key list (`TagHomeOpsTaskOnRun`).

**Note (2026-10-03, #1544): the step after the task survives a CP restart.** Each home operation that runs the
task is now a row in `home_operation` (migrations 0082 / pg 0067), written under the lifecycle lease before
anything is stopped and holding its kind, the membership and workspace, the audit outcome an administrator's
action still owes, and the task's ARN once `RunTask` has answered. The row's id is the `RunTask` `clientToken`:
ECS keeps a token for 24 hours or the task's lifetime plus one hour, whichever is shorter, and answers a repeat
with the same parameters with the task the first call started (a repeat with other parameters gets a
`ConflictException` naming that task, read the same way). The step after the task begins by deleting the row in the
transaction that writes the audit outcome and, for Destroy, deletes the workspace row, so it is applied once. A
member's wipe that succeeded first moves the row to phase `start` (a claimed update), then starts the workspace
through a gate only its own row opens, and then deletes the row; a failure, of the wipe or of that start, is
written to `workspace_auto_stop` in the deleting transaction. A CP lost in between leaves the reconciler a start to
make, never the wipe to repeat. A reconciler on every CP (at boot, then every minute) takes each open row's
member lifecycle lease — the starter holds it for the whole operation and loses it within the lease's 30 s of
dying, which is what keeps the two from running together — and runs the operation again bound to the row: it
adopts the recorded task, or the one its own marker names (the marker carries the token, so a marker of another
operation or of a CP before this is never adopted, only waited for), asks `RunTask` again under the token when there
is none or ECS has forgotten it, and applies the step after it. It sends `RunTask` again only while no task started
by `af-home/<membership>` is listed running and, whether the answer was lost or the recorded task reads MISSING
(neither proves it stopped), while the first call is under 23 hours
old (`task_sent_at`, written before it): past that the token may start a second task beside the first, so the
operation stays open until an operator who has checked ECS deletes its marker (which this CP only ever drops when
nothing of it can run), and the log says so. A member's start is re-checked against an active
membership and the same workspace row. A start is refused while a row is open. An outcome the starter cannot read
(`runtime.ErrHomeTaskUnresolved`: a `RunTask` that may have placed a task, a wait that never saw it stop) leaves
the row to the reconciler instead of being reported as a failure. The SSM marker stays: the adapter has no
database and every Start passes through it, so it remains the guard; the row is what resolves it, and only a
marker no row covers (left by a CP before this) is still an operator's to delete. Code: `control-plane/home_operation.go`,
`control-plane/internal/store/store_home_operation.go`, `control-plane/internal/runtime/runtime_ecs_home_task.go`
(`HomeTaskBinding`, `runHomeTask`).

## Decision 32 — A member's Recreate and Clean home mark the home, and the next Start removes it (2026-09-30)

This replaces decision 31's "a member's Recreate and Clean home are not offered on this target yet". The shape
named there — mark the volume, and let the next Start wipe it after the mount and before the task — is adopted as
it stood.

- **The request only marks.** `ecsEC2Runtime.WipeHome` tags the home volume and its hibernation snapshots
  `af-home-wipe-repos` / `af-home-wipe-clean` and returns. It does not touch SSM, so it fits the ingress's 60 s
  whether the slot is asleep, the volume detached or the home hibernated. Each kind has its own key, and a mark is
  only ever added, never rewritten. With one key holding the stronger kind, a writer that had read `repos` — the
  sweeper's hibernation, which holds no lease — could overwrite a `clean` that landed after its read, and Clean home
  would silently shrink to a Recreate. With both keys present, `clean` is performed. A member with neither a volume
  nor a snapshot has no home yet, and the next Start builds a new one, so nothing is done.
- **Refused while a Start is converging.** A Start's background half holds no lifecycle lease. The handler's Stop
  does not stop it, and it raises the service to 1 with the placement it read before the mark existed, while the
  handler's own Start returns early on `starting` — the workspace runs on a home whose removal is still pending,
  and the next Start removes it together with the work done since. Re-reading the mark right before the scale-up
  still leaves a window between that read and `UpdateService`. So before it stops anything the handler asks
  `runtime.HomeWipeBlocked`, and while the claim is live it refuses with `home_wipe_while_starting` (409, nothing
  stopped). No Start can begin while the handler holds the lease, so the answer holds until the mark is written.
  The gate relies on the claim, so a Start that cannot write it ends with an error instead of going to the
  background (placeHome used to log the failure and go on); one that finishes inline does so inside the handler's
  lease and may go on without it. A
  Start that keeps converging past the claim's expiry (15 minutes by default) slips through; by then `State()`
  already answers `stopped`, which is the existing limit that also allows a second Start.
- **The removal is in the Start's background half, after the mount and before the task.** `placeHome` puts the
  volume's mark on the placement, and a Start that carries one always goes to the background, even on a hot slot
  that would otherwise finish inline — the removal takes as long as the home is big, and cannot sit on the
  request's thread. Right after the mount, `launch` goes through `waitTasksGone` (Stop only set desired to 0, and
  the old task still holds the home as its bind mount) → the removal over SSM → dropping the mark, and only then
  raises the service to 1. The mark goes only after the removal succeeded, and the task starts only after the mark
  is gone. A failure anywhere in between leaves the mark for the next Start to repeat, which is safe because no task
  has run since and nothing new is in the home. The reverse order would let an ordinary Start after a lost
  DeleteTags remove the work the member did since. On failure the claim is dropped, so the workspace is `stopped`
  at once rather than when the claim expires. What is dropped is the marks this removal covered: a Clean home drops
  a pending Recreate's mark with its own.
- **The mark goes through hibernation and restore with the home.** Hibernation's `CreateSnapshot` copies the
  volume's marks onto the snapshot's tags, and right before it deletes the volume after the capture completes, it
  adds the marks it read from the volume in that call as well (only adds, so a stronger mark already on the snapshot
  stays). `WipeHome` writes the volume before it lists the
  snapshots; hibernation reads the volume before it deletes it, and deletes it only once the capture has
  completed. A mark that lands after that read is therefore listed after a completed snapshot exists, and
  `WipeHome` marks it itself. However the two interleave, the mark reaches what the next Start builds the home
  from. `createHomeVolume` includes the restored-from snapshot's mark in the new volume's `TagSpecifications`, and
  returns the volume to `placeHome` with those tags rather than describing a volume created a moment ago.
- **The removal command begins with `mountpoint -q`.** An SSM command runs as root on the slot, so if the volume
  were not mounted there the removal would succeed on an empty directory of the root volume and report the home
  cleared with nothing removed. The home is `<mount point>/dev` (the task's bind-mount source). A home no task has
  booted yet has no such directory, and nothing to remove. Recreate removes `~/repos` alone; Clean home removes
  everything at the top level except the seven `homeKeep` entries, kept by name. Their type is not looked at:
  normally they are links into EFS, but a keep file a tool replaced since the last start is a plain file here until
  the entrypoint moves it at the next boot, and it is kept too (the administrator's erase loses it with the volume,
  decision 31). `rm` runs with `--one-file-system` and does not follow links.
- **Rejected.** Putting the mark on the EFS keep access point (where decision 31 keeps its erase record) would
  remove the need to copy it through hibernation and restore. But the mark would then be cut loose from the
  volume's generation, apply to a home created after an erase — one built from the golden — and remove the
  `~/.local` the golden provided. The mark belongs on the home it was meant for.
- The first start after Clean home is slow, because the entrypoint reinstalls `~/.local` (boot-install), as on
  docker. Backup snapshots are not on the restore path, so the mark is not copied onto them.

Follow-ups: #1259 (acceptance on real hardware — a sleeping slot, a detached volume and a hibernated home).

Code: `control-plane/internal/runtime/runtime_ecs_ec2_home_wipe.go` (`WipeHome`, `wipeMountedHome`,
`homeWipeCommand`), `control-plane/internal/runtime/runtime_ecs_ec2.go` (`Start`, `placeHome`, `launch`,
`hibernate`, `createHomeVolume`, `restoreSource`), `control-plane/internal/runtime/home_wipe.go`,
`console/src/app/WsStartingDialog.tsx`.

## Decision 33 — A slot can be reserved for replacement, and its workspace's next Start replaces it (2026-10-03)

A slot reads its user data only at launch, and a Stop → Start goes back to the same slot (decision 10's
affinity), so a change to the slot launch template never reaches a retained slot. The only route was
`Ec2SlotTerminateAfterSec` (decision 23), which is a standing, deployment-wide cost knob — not a one-off
migration tool: every stopped workspace then pays a new slot and loses the slot's caches, for good (#1473).

- **The mark is a tag on the instance, `af-slot-replace`**, set by a super_admin from the Slots tab — one slot,
  or every slot whose launch template version is below `$Latest` (a slot from another template counts as
  older; `$Default` plays no part, because the CP launches with `$Latest`; a slot whose version cannot be read
  is never selected). Each reservation is an intent-first audit pair naming the workspace it moves. The tag
  fits the existing `Ec2TagPoolResources` statement; the IAM changes are `ec2:DescribeLaunchTemplates` (in
  `Ec2SlotPoolRead`) and one create-time tag key, `af-replaces-home` (below).
- **Act at the next Start, as decision 32 does.** A reserved slot of a running workspace is untouched. On Start,
  `placeHome` launches a new slot of the workspace's class in the home's AZ **first** — so a failed launch
  (capacity, quota) fails the Start with the reason, leaves the home where it was and keeps the mark — and
  **claims the home for it at once**, so no other Start attaches there while this one waits. Then it releases
  the home with `releaseSlot` (unmount before detach, refused while a task runs) and confirms it is detached,
  and terminates the old instance after re-reading that nothing holds it. **It never falls back to the
  reserved slot**: the usual reason for a reservation is security. The reserved slot does not count against
  the cap during the swap. If the release fails, the new slot — holding nothing but that claim — is terminated
  before the claim is dropped, so the pool is back under its cap and the next Start can try again. **The claim
  is dropped only once the new slot is confirmed terminated or reserved**; on an unknown outcome it is kept
  (the workspace reads `starting` until the claim expires), because it is the link the next Start follows.
  The new slot also carries `af-replaces-home=<volume>` from `RunInstances` itself, so a slot whose launch
  answered — or was accepted with the answer lost — before the claim was written is still found and reused,
  never launched again over the cap. While that home is still on its reserved slot, the tagged slot is **kept
  out of every other placement** (`slotsOfMyType`, `makeRoom`), claim or no claim; once the home has moved,
  detached or gone, the link means nothing and the slot is ordinary again, so a stale tag cannot hold a box out
  of the pool (a successful launch also clears it). An earlier replacement is reused only if it is from the
  template's current `$Latest`, read authoritatively on every attempt: one from before a template change is
  terminated to give its place back, and one whose version cannot be judged is left alone.
- **A reserved slot takes nobody new.** `slotsOfMyType` drops it, so neither a free-slot placement nor an
  eviction picks it; `makeRoom` treats a reserved slot of the right size like one of the wrong size; and the
  sweeper terminates a free reserved slot with no grace, behind its usual fences (fresh occupancy, ECS tasks,
  task ENIs), even with both timers off. Because candidate lists are read before the attach, placement re-reads
  the reservation just before the attach and again after the claim, stepping off a slot reserved in between;
  the reservation endpoint reads the occupant only after writing its tag. So either the placement sees the
  reservation, or the reservation sees (and audits) the placement, which then moves at its next Start.
- **Rejected: terminate first, then launch.** Then a launch that fails leaves the home attached to nothing and
  the mark gone with the instance, and "the Start fails and the mark stays" cannot hold.
- **Not done here:** retiring a free or stopped slot on an operator's word right away. A reservation already
  covers the security case.

Follow-ups: #1473 (acceptance on a real ecs-ec2 deployment, both slot architectures).

Code: `control-plane/internal/runtime/runtime_ecs_ec2_slot_replace.go` (`replaceReservedSlot`,
`ReserveSlotReplacement`, `slotTemplateOutdated`, `SlotReplacePending`), `control-plane/internal/runtime/runtime_ecs_ec2.go`
(`placeHome`, `slotsOfMyType`, `makeRoom`, `sweepFreeSlots`, `PoolStatus`),
`control-plane/internal/tenantsrv/pool_slot_reserve.go`, `console/src/features/settings/tenant/ec2Pool.tsx`,
`console/src/app/WsBar.tsx` (`SlotMoveNotice`).

**Note (2026-10-03, #1592): decision 8's "umount before detach" now holds against a concurrent mount, and a
dead mount no longer quarantines a slot.** On a sandbox pool a golden seed's release and the next start of the
same seed drove one slot at once: the release's umount ran before the start's mount and answered "not mounted",
the mount landed, and the release's DetachVolume pulled it a second later. The mount left behind answers every
stat of `/af-home/<membership>` with EIO, so the next mount of that membership on that slot failed and decision 20
quarantined a healthy box (two slots, same membership). Three changes. A per-workspace lock in the CP holds every
mount of a home out of a release's umount-to-detach window, and a mount that gets the lock after the release
re-reads the attachment and fails without touching (or quarantining) the slot; the lock is process-local like
`startGen`, so two CP replicas are not serialised by it. The umount the CP sends succeeds only once nothing at all
is mounted at the path: the slot's `af-umount` took off one mount and treated a path whose stat failed as "not
mounted", so a stacked second mount or a dead one passed as success. And both the CP's mount and umount scripts,
and the slot's own `af-mount`, first lazily unmount a dead XFS mount at that exact path (its device confirmed gone
from `/sys/dev/block`), never one whose device is still there — even with an unreadable root, which may be an
attached home still in use — and never another path. The CP sends those lines itself,
so slots launched from an older template heal at their next mount without being replaced. Quarantine now also
unmounts (bounded, best-effort) before its detach. Code: `control-plane/internal/runtime/runtime_ecs_ec2_home_mount.go`,
`runtime_ecs_ec2.go` (`mountHome`, `releaseSlotSince`, `launch`, `quarantineSlot`), `deploy/aws/ecs/cfn/40-ec2-pool.yaml`.

**Note (2026-10-04, #1603): every Destroy that runs the home task has a record, and the golden auto-bake is
stepped by one CP.** During a rolling CP replacement on a sandbox pool, the old CP ran the golden seed's Destroy
through the home task and was stopped before it recorded the answer. The seed then stayed refused every minute by its
pending marker. The golden pipeline destroys in the tick (`destroyWorkspaceByMembership`), and only the background
Destroy opened a `home_operation` row. Now `beginDestroyWorkspace` opens one wherever the runtime runs the home task,
in the request or not, so the #1544 reconciler of the next CP finishes the seed's and the probe's Destroy too. Every
path that runs the home task now writes a marker carrying its record's token.

**Rejected: releasing a token-less pending marker on ECS's evidence.** ECS does not return a task's clientToken, so
the only link between such a marker and a stopped task is time: the task's `createdAt` (ECS's clock) against the
marker's `LastModifiedDate` (SSM's clock). The marker is written immediately before `RunTask`, so the marker's own task
is created within about a second of it. An earlier operation's task created shortly before the marker reads as
created after it once ECS's clock runs a few seconds ahead. A margin on both sides wide enough to absorb that also
excludes every legitimate task, and nothing bounds the skew. Such markers come only from a CP before #1544 or one
before this change, and they stay the operator's to release as before. Linking marker and task by the operation's id
(for example a task tag carrying the token, which needs an IAM tag-key change) would make that proof possible.

All the listings of a member's running home tasks now read every page: ECS may answer an empty page with a
`NextToken`.

Both CPs had also run the auto-bake at once (one created the seed's volume while the other released its slot), so
the loop now steps only under a lease (`cp_lease`, migrations 0086 / pg 0071). Its expiry is computed and compared by
the database's own clock, so CP clocks never enter it.
- The holder renews it every tick, and every third of its 3-tick lifetime while a step runs.
- A renewal succeeds only while the lease is still live.
- The holder counts its deadline from when it sent the request, so a slow answer cannot extend it.
- A timer separate from the renewals cancels the step at that deadline, so a renewal stuck on the database does not
  keep it running.

This guarantees less than "one CP only": it stops a second CP from starting golden steps. Cancelling a step does not
withdraw what the earlier holder already handed off: an AWS call already accepted, or ecs-ec2's background completion
of a seed or probe Start, which deliberately outlives its caller (`backgroundWithin`) up to its own bound. A process
paused past its lease also keeps acting until its timer fires. Those overlap with a new holder's steps the way any two
CPs' operations on one slot do, which is #1601's to close. Code: `control-plane/workspace_lifecycle.go`
(`beginDestroyWorkspace`), `control-plane/internal/runtime/runtime_ecs_home_task.go` (`runningHomeTask`),
`control-plane/golden_bake.go` (`tick`, `keepLease`), `control-plane/internal/store/store_cp_lease.go`.

**Note (2026-10-04, #1601): a home's mount, umount and detach are serialised across CP replicas.** The #1592
lock and the Start count it is checked against (`startGen`) were held in each CP process. A release on one replica
therefore neither kept another replica's mount out of its umount-to-detach window, nor saw a Start made on that
replica, and could detach the home a workspace was coming up on. Both now live in the store: each of the two
per-workspace locks (the mount lock, and the lock between a Start's count and a failed launch's claim delete) is also
a `cp_lease` row, and the Start count is a `cp_counter` row (migrations 0087 / pg 0072) that every replica bumps and
every release reads. A lease expires on the database clock (90 s past its last confirmed renewal, renewed every
30 s), so a CP that died holding one blocks the home for at most that long. The work under a lock runs on a context
that ends when its lease is lost, and a release checks it once more before `DetachVolume`; a mount cut off that way
fails like a mount that found the home gone (no quarantine, the claim dropped). Every replica now behaves alike: a
Start counted before a release's last check makes the release re-mount instead of detaching, and a Start's mount
that waits on a release finds the home gone and fails cleanly. This also covers the golden overlap the #1603 note
leaves here (a background seed or probe Start of the previous lease holder against the new holder's release). Every
irreversible step under a lock (a slot command, `DetachVolume`, a claim delete) first checks the lease's deadline by
the clock, not only the context a timer ends, so a process resumed from a pause past it sends nothing new; a mount
that answers success after its lease was lost reports the loss. A slot command whose caller stopped waiting keeps
the lock, renewed for up to five minutes, until SSM shows it ended, and one whose `SendCommand` answer was lost keeps
the lease until it expires: an `af-mount` still queued on the slot must not land between another holder's umount and
detach. What stays open: an AWS call already sent when a lease is lost is not withdrawn, and a slot command that runs
later than all of that has no fence on the slot itself. A quarantine waits at most 30 s for the lock; without it the
home stays attached to the box, which is still stopped. Code:
`control-plane/internal/runtime/runtime_ecs_ec2_home_lease.go` (`lockHome`, `startedSince`),
`runtime_ecs_ec2_home_mount.go` (`beginStart`, `unclaimIfOurs`), `runtime_ecs_ec2.go` (`mountHome`,
`releaseSlotSince`, `quarantineSlot`), `control-plane/internal/store/store_cp_lease.go`.

**Note (2026-10-09, #1934): a slot below `$Latest` is replaced at its workspace's next Start without a reservation.**
Decision 33's reservation left the hardening a release ships (#1927 / #1929) unreached on every slot nobody
remembered to reserve. Now `placeHome` also treats a slot whose launch template stamp is below `$Latest` (or from
another template; unreadable = not outdated) as reserved, through the same `replaceReservedSlot`, and the sweeper
terminates a free one as it does a reserved one. Differences, all deliberate: the move is **not announced** to the
member (the WS bar pill is driven by the reservation tag alone, and the phase reads "slot: creating", not
"slot: renewing", which blames an administrator); a new slot that cannot be launched **falls back to the old slot**
with nothing touched, and the workspace is not retried for 10 minutes (an in-process back-off, so a persistently
failing launch is not paid at every Start); a *reservation* keeps decision 33's no-fallback rule. The move is audited
as `pool.slot_replace_auto`, and the Slots tab says an outdated slot "will be replaced at next start". Switch:
the CP env `AF_ECS_EC2_AUTO_REPLACE_OUTDATED_SLOTS` (default on; `false` restores reservation-only). Not changed: a failure
after the new slot is claimed (release, detach) still fails the Start and retries at the next, as for a reservation.
Two fences: the sweeper writes its own `af-slot-retire` tag (not the operator's `af-slot-replace`, so a Start that wins the race stays an automatic move: no pill, capacity fallback) on a free outdated slot *before* its occupancy re-read (so placement's `slotNowReserved` and the re-read meet, as for decision 33), and it retires any `af-replaces-home` slot that no home claimed ten minutes after its launch, so a lost launch answer cannot leave a box behind, and the fallback re-reads the old slot's reservation first (a reservation made while the launch was failing still fails the Start); a launch whose answer was lost is adopted through `af-replaces-home` rather than left behind.
Code: `runtime_ecs_ec2_slot_replace.go` (`replaceReservedSlot(…, automatic)`, `slotRetiring`).

**Note (2026-10-20, #2383): a full home is now visible, and the boot-install no longer starts what cannot fit.** The
entrypoint records each CLI's boot-install outcome (ok / skipped / failed with a reason class `no_space` / `network` /
`checksum` / `other`) in `/tmp/af-boot-<uid>/install.tsv` (a private directory; not in home: a full home could not hold it), the Agent serves it on
`/env/tool-versions` as `bootInstall`, and Settings › Toolchains shows "install failed: <reason>" instead of `—`. On a
dedicated box the CP marks the stats frame `home_own`, and the Console raises one notice per crossing of less than 2 GiB
free or over 90% (re-armed above 3 GiB free and under 85%). The entrypoint prunes old CLI versions
(`workspace-agent prune-cli-versions`) before installing, and skips the npm install, keeping what is installed, when
home has under 300 MiB per package free. Measured with local tarballs: a failed `npm install -g` that replaces one
package and fails another rolls the replaced one back (the old version stays) but leaves the failing package's `bin`
link behind; a real ENOSPC during the rollback itself was not reproduced. Not done: flagging the member to the tenant admin,
refusing a session start with the reason (Follow-ups: #2398).

**Note (2026-10-20, #2398 part 1): the tenant admin now sees a full home and a failed boot-install.** The Agent adds
`boot_install_failed` (tool to reason, failures only, bounded to short CLI-name-shaped keys) to `/workspace/stats`, which
the CP already polls: one stat and one read of at most 8 KiB, nothing from home, no new per-member call. The CP bounds
the body it reads, keeps only valid names and the four reasons, and the usage sampler stores the outcome in its own table
`workspace_boot_install`, independent of the disk reading, so it is recorded (and withdrawn by a clean answer) on every
runtime, including those whose disk is not measured. The DB-only member list flags a start whose install failed, and a
stopped card keeps the last start's outcome. The member detail's poll serves the running workspace's own report (and stores it, stamped with when the read began, so a stop
before the next sweep keeps what was seen; the record is the last start observed, and a start that began and ended between two reads is not seen), else the
stored outcome (local docker never asks the Agent on that path), and the Console renders only that. The detail also flags
a home over the member notice's threshold (same numbers and hysteresis as `homeDiskPressure.ts`), only where `home_own`
is true and the workspace runs. The list's existing disk gauge keeps its own 85% / 95% levels. No admin notification.
Refusing a session start with the reason is still open (Follow-ups: #2398).

**Note (2026-10-20, #2398 part 2): a session start for a kind whose CLI did not install is refused with the reason.** The Agent asks
`cliInstallRefusal` (boot_install_status.go) wherever it would launch the CLI: create (after the idempotency claim, so a retry still replays
its session and a durable key ends as refused), `/start` of a stored session, every managed input that would start the runtime (turn, input, answer, bridge, carried: `resumeManaged`), a driver switch, fork and recreate (before the old session is archived). It refuses only when this
start's status file records the kind's tool as `failed` *and* the binary is not present now (an executable regular file on PATH, in the baked directory or
`~/.local/bin`, or an operator override of the launch such as `AGENT_<KIND>_CMD` / `_BIN`, so a stale failure stops blocking as soon as the CLI appears). `skipped`, `ok`, an unknown or absent status,
another tool's failure and kinds with no boot-installed CLI all proceed. The answer is 409 with code
`cli_install_<no_space|network|checksum|other>` and an English message naming the kind and the reason; the Console maps the code
to its own en/ja text (`err.cli_install_*`, shown without the English message), so the sentence follows the viewer's language,
and create_session / the scheduler get the English message. No new status source: the same file `/env/tool-versions` serves.
Not verified on a real full home.

**2026-10-21 note (decision 28, #2451):** the `auto` host reserve is now a flat 2048 MiB at every rung
(a fifth of an 8 GiB rung left ~1230 MiB of real headroom against daemons measured at 1.2-1.4 GiB, and a box thrashed).
`off` and explicit `<n>` are unchanged.

**2026-10-22 note (#2503):** an explicit `AF_ECS_EC2_HOST_RESERVE_MB=0` now means what the code comments always said: reserve nothing, cap the workspace at the full rung. It was being read as `auto` (2 GiB). `auto`/unset/unparseable are unchanged; `off` is still the only uncapped setting.

**Note (2026-10-21, #2448): Stop overtakes a Start that is still converging in the background.** `Stop` first moves the workspace's Start count on (`abortStarts`, under `homeLockClaim`), then scales to zero, clears the phase and drops the claim, so `State()` reads `stopped` at once. The background half (`converge`/`launch`) checks that count at each step boundary and, immediately before the call that raises desiredCount, under the same lock (`underStart`); an overtaken Start ends quietly without touching the claim or phase (`errStartSuperseded`). The home is left attached and mounted as after any Stop. Not covered: a Stop that lands inside `placeHome` itself can leave that call's fresh claim until its TTL. Not verified against live AWS.

**Note (2026-10-21, #2449): a wedged slot can be force-stopped from the pool screen, and it is not quarantined.** `POST /api/admin/ec2-pool/slots/{id}/force-stop` (super_admin) refuses a slot whose ECS agent is connected and SSM online unless the body overrides it (and a stopped or quarantined one), ends the occupant's Start with the runtime's `Stop` (`abortStarts` under `homeLockClaim`), cancels the CP's own pending SSM commands (comment `agent-fleet slot volume`), then `StopInstances` — graceful first (a wedged box may still have the home mounted; Force is a power cut), repeated with Force after 3 minutes only on an instance still `stopping` from the same launch (LaunchTime), or at once when pressed again on a `stopping` slot. **Decision: it does not quarantine and does not touch the Start path.** The slot stays `af-role=slot` with its home attached, so the member's next Start wakes the same stopped slot through the existing path; the reboot clears the thrash and the slot's ECS agent reconnects and reports a task still STOPPING on it (#2447). The ECS container instance is not deregistered; a task still STOPPING is shown on the pool screen (`stopping_task`), and clearing it is not automated. Keeping a box as evidence is what quarantine (decisions 20, 23) is for; routing dark slots there is #2450. IAM: `ssm:ListCommands`, `ssm:CancelCommand`, `ssm:DescribeInstanceInformation` (`SsmSlotForceStop`). Not verified against live AWS.

**Note (2026-12-29, #7332): the sign-ins inside a tree also survive an administrator's Clean home (decisions 3-6 and 31).** AWS SSO, gcloud, agy, Grok, Kiro and the opencode Console keep their login below the top level of the home (`homeKeepSignIns` in `home_keep.go`), so it went with the volume. They cannot be links into the keep volume like the seven `homeKeep` entries: gcloud's root is refused as a link, agy replaces its token by rename and signs out by removing it, and two are SQLite databases, which must not be used over NFS. `workspace-agent keep-sign-ins` (`workspace/agent/internal/keepsignins`), run by the entrypoint before any CLI, copies them to `.sign-ins` on the keep volume instead. An id on both sides decides the direction: when they match, the home is the member's own and wins, deletions included, so a sign-out is not undone; when they do not (a home from the golden or an empty one) the copies fill in what the home is not signed in to. A Clean home that empties the home in place keeps the id file (`homeKeepID`). Of the two databases only the schema, the migration table and the rows of the login (with the account opencode has selected) are copied, so the conversations still go with the volume. As with the replaced `homeKeep` files, a sign-in or sign-out made since the last start is not in the copy. A sign-in whose restore failed is tried again at the next start, and a login the member made and ended in between cannot be seen then, so the copy is restored over that sign-out. The same copy runs on `kubernetes`, which has a keep volume too. Checked with the real opencode 2.6.7 and kiro-cli on a scratch home; not verified against live AWS.
