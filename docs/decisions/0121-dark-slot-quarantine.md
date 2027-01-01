# 0121. Dark slots on `ecs-ec2`: the sweeper detects a slot whose agents went silent while it holds a home, rescues the home under the workspace's own lock, and quarantines only a box that goes dark twice

English | [日本語](0121-dark-slot-quarantine.ja.md)

- Status: **proposed** (2026-10-22). Documentation only: nothing below is built. The code facts
  were read from the tree on this date (`main` at `637379388`; the admin force-stop of #2449 is
  PR #2474 and is **not** in that tree). The AWS behaviour named under "Open questions" was
  **not measured**.
- Follow-ups: #2450
- Related: [0045](0045-ec2-persistent-workspace.md) decisions 3-3 (never stop a slot that holds
  a task ENI), 20 / 23 / 30 (quarantine keeps the evidence; nothing collects it; the operator
  terminates it), 22 (the idle-stop timer) / [0012](0012-go-internal-refactor.md) (the adapter
  holds no database, so state is tags and callbacks). Issues #2446, #2447, #2449, #2452, #2462.

## Context

A slot on `ecs-ec2` can stop answering while EC2 still says `running` and every status check
passes. Production, 2026-10-21: a slot thrashed for about twenty minutes under memory pressure
(EBS reads from ~100 to ~190k per five minutes, CPU 35–95 %); its ECS agent disconnected, its
SSM agent's last ping came a minute before the member's Stop, and the member could not start
again until an operator cancelled the pending umount and stopped the instance by hand. The
earlier incident of the same shape (docs/log/64 §64.40) is why `abandonLostSlot` exists.

What the tree already does about a dark slot, and where it stops:

| Where | What it does | Gap |
|---|---|---|
| `waitSlotRegistered` (a Start) | polls `registeredSlots` every 3 s for `slotLostAfter` (300 s, counted as 100 polls), then checks once that EC2 says `running`, and answers `errSlotLost` | only a Start that is *waiting on this slot* ever looks; nothing looks while the member is away. The 300 s is a poll count, not a measured continuous darkness |
| `abandonLostSlot` | tag `quarantined`, force-deregister the container instance, wait about 30 s for the task ENI to go, `StopInstances` with Force, detach the home once the box reads `stopped`, otherwise leave it attached for the owner's next Start (#7523; until then a forced detach was the fallback); every AWS write under the home's mount and claim locks and the Start's own ownership check (`underStart`, #2462), the waits between them without the locks | reachable only from that Start |
| `quarantineSlot` | for a failed mount: mount lock, bounded umount over SSM, tag `quarantined`, detach (only when the umount shows the home unused; otherwise the next release, normally the owner's Start, detaches it once the box reads `stopped`, #7504), graceful `StopInstances`, drop the claim. Where the mount failed inside the Start request, all of it runs in the background and the request answers with the mount error at once (#7524); only where the claim could not be written does it run before the answer, because nothing else would keep another Start off the slot. It does **not** deregister, and it detaches at once only with an answer over SSM | mount failures only; not usable on a dark box |
| `sweepVolume` | `if live workspace: leave it alone` (`DesiredCount`, `RunningCount` or `PendingCount` above 0) | a workspace that is nominally running on a dark slot is exactly what it skips |
| `sweepVolume`, dormant branch | stop the slot after `slotSleepAfter`, but never one that holds a task ENI (decision 3-3) | a dark slot keeps its task ENI, so this logs "leaving it running for now" forever |
| `sweepGhostInstances` | deregister container instances whose EC2 instance is **gone** (`ghostAfter`, 1 h) | not a running box |
| `stuckStoppingReason` (#2447, in `main`) | name a task stuck `STOPPING` on a disconnected slot as a blocked start phase | detection only |
| #2474 (open) | an operator stops one slot: cancel the CP's SSM commands, end the occupant's Start, `StopInstances`; the slot stays in service and the next Start wakes it. Its gate refuses a slot whose ECS agent is connected **and** SSM Online | manual; no ENI check, no deregistration |

So the missing piece is *the look while nobody is starting*, and what to do on seeing it. Four
things make that harder than it sounds, and the first three were all learned the hard way:

1. **A box that is not answering the cluster cannot be asked anything.** SSM is dark too, so
   every step that runs a command on it (umount) hangs; a Start that waits on it cannot finish
   inside the ingress's 60 s (#2446).
2. **Stopping it is not free.** A running task's ENI is still attached. A stop in that window
   brings the box back multi-ENI and, on a deployment without NAT, without egress, so its agent
   never reconnects (decision 3-3, reproduced through the sweeper's own path). The sweeper
   therefore refuses to stop such a box, which is why a dark slot sits there for hours.
   `abandonLostSlot` is the code that gets round it (deregister first, so ECS lets go of the
   ENI): it was written from the 2026-08 incident and the ENI half was observed by hand then;
   the rest of what deregistration does is **not** established (see the open questions).
3. **Whatever acts on the slot races the people who use it.** #2474 started as "quarantine the
   slot" and took four review rounds to find where that race lives (see decision 3); it was
   narrowed to "stop it, change nothing else" and the quarantine was moved here.
4. **The dark signal is cheap to fake.** An agent restart, a boot, a wake, an instance reboot
   all look dark for a while, and an anchor that is older than the darkness proves nothing.
   Acting on one of those throws away a healthy box.

## Decisions

### 1. Detection: one predicate, an anchor that proves continuous darkness, and the sweeper does not touch a slot a Start owns

A slot is **dark** at one sweep when all of these hold:

- EC2 `running` (a `pending` or `stopping` box is booting or being stopped, not dark);
- its ECS container instance is `ACTIVE` with `agentConnected=false`, or is not registered;
- SSM lists it with a `PingStatus` other than `Online` (`ConnectionLost`, `Inactive`), or does
  not list it;
- it was launched or started at least `darkBootGrace` ago (`LaunchTime`, which moves on every
  start; default 300 s, above the measured boot and wake waits of ~35 s and ~20 s);
- for a slot whose workspace service is **up** (`DesiredCount > 0`), a probe of the workspace
  Agent also fails. A container whose ECS agent is dark can still be serving its member, and
  stopping that is not a rescue. `State()` does not probe the Agent today (it derives the state
  from the volume, the claim and the ECS service), so this probe is a **new piece**; until it
  exists, a slot whose service is up stays at L0 (observe) and is never rescued automatically.

**A read that fails is not an answer.** An ECS, EC2 or SSM call that errors, throttles or times
out makes the pass *unknown* for that slot: it neither stamps, clears nor acts. "SSM does not
list it" is an answer only when the call succeeded.

**The anchor.** The first pass that finds the whole predicate true in a launch epoch writes the
instance tag `af-dark-since` as `<time>/<LaunchTime>`, *always* (not only as a fallback), because
other code excludes a slot by that tag (decision 3). A later pass acts when the predicate still
holds and `now − stamp ≥ darkAfter`. The stamp is cleared by a pass that finds the slot healthy,
and a stamp whose `LaunchTime` is not the current one is stale and rewritten, so every start
re-arms the clock.

**No external timestamp shortens the wait.** An SSM `LastPingDateTime` and a task's `StoppingAt` (#2447)
are *not* evidence of how long the whole predicate has held: `StoppingAt` is when the stop was asked, not
when the agent disconnected, and a `LastPing` can be days old on a box whose ECS agent was fine until a
minute ago. The only start of the clock is the first sweep that observed every condition at once, so the
first episode on a box is acted on `darkAfter` after that observation (at most `sweepEvery` later than the
box went dark). Both timestamps are shown on the pool view as explanation and used for nothing else. The
cost is up to one sweep interval of extra latency, and it buys that a short ECS disconnect on a box whose
SSM was already offline cannot read as ten minutes.

**Thresholds.** `darkAfter` defaults to **10 minutes** as an env value (`AF_ECS_EC2_DARK_AFTER_SEC`,
0 = off). It must be at least `darkBootGrace` and at least `slotLostAfter + sweepEvery`; a
deployment that sets them inverted is clamped up, with a log line, at start-up. It sits above every
wait a healthy box has (hot slot: the first poll; wake ~20 s; new box ~35 s) and above `slotLostAfter`
(300 s), which governs a Start already waiting. `placementBlockedGrace` (120 s) is about a
*message* for a wait the CP itself creates, and `ghostAfter` (1 h) is about a container instance
whose EC2 instance is **gone**; neither is reused. The default is a guess until the open questions
are answered.

**Who is in scope.** Only a slot with a **home attached and no live claim**, the same population
`sweepVolume` walks. A live claim means a Start is converging on it and owns the verdict through
`slotLostAfter`; the sweeper skips it exactly as `sweepVolume` does. A free dark slot has nobody
to rescue; it follows the ordinary free-slot rules, and the pool view marks it.

*Alternatives rejected.* A CloudWatch-driven detector: a second source of truth the CP does not
own, and the same race questions to answer. A short threshold: acts on boxes that are merely
waking. A CP-side miss counter: lost on restart. The anchor as the SSM or ECS timestamp alone:
see above.

### 2. The action ladder: rescue first, quarantine only for a box that goes dark twice or cannot be rescued

The member needs their home on a working box; the operator needs evidence only when the *box* is
at fault. Memory thrash is usually the *workload's* fault, and moving the same workload to a new
box thrashes there too, so quarantining on the first episode costs a root volume that bills until
an operator terminates it (decision 30), a slot under the cap and a longer Start, to preserve
evidence of something the logs already tell. So:

- **L0. Observe.** The stamp is written and the pool view shows "dark for N min". In the first
  release this is the whole behaviour (decision 5).
- **L1. Rescue**, once dark for `darkAfter`: take the home off the box and leave the box in service.
  Each step is a gate for the next, never a sequence to push through:
  1. **prepare**, under the claim lock alone (decision 4, lock order): take ownership, write the rescue
     marker, end any Start as a Stop does (`abortStarts`, desiredCount 0, claim dropped), and, still holding
     the claim lock with the token valid, **list the CP's own pending SSM commands on the box and fix that
     set of command ids**. Then release the claim lock. Nothing in this step waits for the mount lock;
  2. cancel exactly that set of ids, **with no home lock held**. They hold the home's mount lock for as long
     as they live, so the cancel has to be able to arrive before the rescue asks for that lock. The set is
     never re-listed afterwards: a later Start of the member sends commands after the token was taken, and
     those are not this rescue's to cancel. A resumed rescue may list again only by re-taking the claim
     lock and finding the count still `g_r`, and cancels only what that listing returns;
  3. take the mount lock with a bounded wait; if it is not had within the bound, stop for this pass (the
     marker stays, the next pass retries). Every destructive call from here runs under the mount lock and
     re-verifies the token under the claim lock nested inside it;
  4. write `deregistering`, then force-deregister the container instance, and **verify that the task ENI is physically gone**
     (`DescribeInstances`) within a bound. Deregistration is not assumed to do anything else: AWS
     documents that it does not stop the task's processes;
  5. only with the ENI gone, write `stopping` and call `StopInstances` (graceful; Force on a stop that has not finished,
     never on an instance started again since, as in #2474), and **verify `stopped`**;
  6. only with the box stopped, an ordinary detach of the home, preceded by the `detaching` marker phase
     (decision 4). The role stays `slot`; the finalizer of decision 4 then records the episode.

  If the ENI does not go, or the box does not stop, within the bounds, the rescue is **blocked**:
  nothing further is done, the box is left as it is, the marker keeps its phase, and the pool view
  and the audit say so. A blocked rescue is retried every pass, and is the operator's to resolve
  (the manual force-stop or the Terminate button) unless the next rung is enabled.
- **L2. Quarantine** instead of leaving the box in service when it goes dark **again** within
  `darkRepeatWindow` (default 24 h) of its last `af-wedge-at`, **or** when a rescue has been blocked
  for `rescueBlockedAfter` (default 30 min). Quarantine tags the box `af-role=quarantined` with a
  reason, keeps it, and never collects it (decision 30). For a blocked rescue it also permits one
  exception (which `abandonLostSlot` made too until #7523), a **forced detach** of the home from a box that will not
  stop. This is a last resort chosen as policy, not a safe operation: AWS documents that detaching a
  volume that is still in use can corrupt the filesystem and require a repair. The damage is neither
  bounded nor measured here, and recovery means a filesystem check and, if that fails, the home's most
  recent backup or hibernation snapshot (decision 17 keeps copies). The alternative is a member blocked
  indefinitely, and the choice between them is the operator's, made once per deployment by enabling
  `quarantine` mode, and only after the measurement and the recovery procedure of Open question 5 exist.

A task still `STOPPING` is **not assumed to be cleared** by the rescue. Whether it is, is Open question
4; if it persists, the member's next Start shows #2447's blocked-phase line. #2447's remedy (start the
old instance once so its agent reports) was measured on a box that had **not** been deregistered, and it
is not assumed to work on a deregistered container instance; that is an acceptance condition of Open
question 4.

*Alternatives rejected.* **Always quarantine** (the first design of #2474): the argument above and
decision 3. **Always force-stop and wake the same box** (what #2474 does for an operator): safe for a
box with no task ENI, but for a dark running workspace the ENI is attached, so the stop is the multi-ENI
trap and the wake can fail for lack of egress; fine as an operator's choice, wrong as the automatic
default. **Stop the instance and leave the home attached**: the member stays blocked, since the next
Start finds the home on a box with a stuck STOPPING task and waits on it (#2447). **Deregister without
stopping**: strands a running box from ECS, which then bills with no tenant.

### 3. Moving the home: every actor on an occupied slot, and the invariant

L1 and L2 both end with the home off the box, so every way anything can touch a slot that holds a
home has to be accounted for. `releaseSlot` and `terminateSlot` are the two verbs; this is every caller
in `runtime_ecs_ec2*.go`, the actor behind it, and what it shares with L1.

**Actors that reach an occupied slot**

| Actor | Verb on the slot | What serialises it with L1 | Rule for a dark slot |
|---|---|---|---|
| the occupant's own Start, same-type affinity (`placeHome`) | claims it, wakes it | the home's Start count and claim lock | the one actor a marker does not refuse: it overtakes L1 by moving the count, and L1 stops at its next check; its own `slotLostAfter` verdict stays for a slot it holds a claim on |
| the occupant's own Start, size/class mismatch (`placeHome` → `releaseAndReplace`) | `releaseSlotSince` in the background | `startSuperseded` at each boundary; the mount lock | same |
| the occupant's own Start, reserved/outdated (`replaceReservedSlot`) | `moveHomeOff` (`releaseSlot`) then `terminateSlot` on the **old** box | the same count and mount lock | same; `terminateSlot` refuses a quarantined box (rule 4) |
| another member's eviction (`evictLongestIdle`) | `victim.releaseSlot` on the longest-idle occupant | the victim's own runtime: its mount lock and Start count | **refused** at `releaseSlotSince` while a rescue marker exists (rule 2); skipped at selection as an optimisation |
| another member's `makeRoom` | `victim.releaseSlot`, then the **caller's** `terminateSlot` of the box | the victim's mount lock and count; the terminate itself is not fenced | **refused** the same way, and its `terminateSlot` re-reads the box's marker and stamp (rule 2); a dark dormant occupant has no running task, so `tasks[id] > 0` does not exclude it |
| the golden baker (`ReleaseForBake`, and the seed's and probe's Start/Stop) | `releaseSlot` on the seed's or probe's home | the same home locks and count; the baker's own bake lease does **not** serialise it with L1 | no special case: the seed and the probe are ordinary workspaces; a rescued one fails the bake, which the baker's own deadline already handles |
| hibernation (`hibernate`, from the reaper) | `releaseSlot` as its first step | the same | **refused** the same way and retried; after L1 the home is detached and hibernation proceeds |
| `Destroy`, `EraseHome` (a member or admin action) | `Stop` then `releaseSlot` | the same; the `Stop` moves the count | their `Stop` overtakes L1; their umount then waits on a box that cannot answer, as today. L1 cancels the CP's pending commands first so the lock is not held for the umount's life |
| `sweepVolume` drift and terminate stages | `releaseSlot`, then `terminateSlot` | the same | **refused** the same way (the dark scan runs first in the pass) |
| `sweepFreeSlots` | stop / terminate a slot with no home | none needed | a free dark slot is not an L1 target; the pool view marks it |
| #2474, the operator's force-stop | the occupant's `Stop`, cancel, `StopInstances` | the same count protocol (decision 4) | allowed; it is the operator's call |

**Paths that choose a slot that holds no home yet** (and so cannot be a dark occupied slot):
`placeHome` free-slot attach (a list filtered on `af-role=slot` and `slotExcluded`; one re-read before
the attach, one after the attach and the claim), `growPool` → claim (a brand-new slot; no re-read), and
`adoptEarlier` (a slot an earlier attempt launched, including one that died before its claim was
written or whose claim expired; one re-read after the claim). Claim TTL (`claimTTL`, 300 s) is not an
actor: an expired claim is ignored by `claimLive`, which is what lets an overtaken Start leave a claim
behind, harmlessly, for at most one TTL.

**The invariant, in one sentence:** *every actor on a slot that holds a home reaches it through that
home's mount lock and Start count and re-reads the count before each destructive call; every automatic
releaser other than the occupant's own Start is refused, at its destructive entry and under that same lock, while
a rescue marker exists for the home; and a slot with no home is never an L1 or L2 target.*

That is why this design acts only on slots with a home and no live claim (decision 1), and why it
does not need a fence on the free-slot and new-slot paths. #2474's first version quarantined by a tag
and then read the holders, the right shape for a slot that **may be free**; its four rounds (findings
labelled R2–R9, as in that review) showed every place that shape has to be completed:

- **R3** (the tag was written after the occupant was stopped) has two halves. Another member choosing
  the slot cannot happen for an occupied slot (the table). A **new Start of the occupant's own
  workspace** can, and is exactly what the ownership protocol of decision 4 is for.
- **R3b** (a placement that listed its candidates before the tag and attached after it) and **R7** (a
  brand-new slot with no re-read after its claim) are free-slot and new-slot paths: unreachable for an
  occupied slot, and a slot younger than `darkBootGrace` is not dark.
- **R8** (a cleanup that deleted the home's claim by volume id and so deleted a *newer* Start's claim):
  every claim deletion by the sweeper is guarded by the ownership token of decision 4, which is
  read under the lock, never reused from the decision.
- **R9** (a quarantined replacement slot was retired like an unused one, which **terminates** it and
  destroys the evidence) and **R2** (a quarantined slot that also carried a replacement reservation was
  sent through `replaceReservedSlot`, which terminates the old box): rules 1 and 4 below.

Four rules follow for the code that will implement this, each cheap to test:

1. `slotTypeMatches` treats a quarantined slot as a plain mismatch **before** it reads the reservation
   or the template, so a home left attached to a quarantined box (an L2 whose detach failed) is
   released and re-placed rather than woken on a box the CP is no longer allowed to command
   (`SendCommand` is granted to `af-role=slot` only). `releaseSlot` waits for a box that is still
   `stopping` before it detaches.
2. The exclusion is **at the destructive entry, under the home's mount lock**, not at candidate selection.
   A candidate picked by `evictLongestIdle` or `makeRoom` before the rescue began, and a rescue that
   writes its marker after that, would otherwise meet in `releaseSlotSince`, which reads the count at its
   own entry and does not move it. So `releaseSlotSince` (the one entry every `releaseSlot` caller shares)
   refuses while a rescue marker exists for the home and the caller is not that rescue. The rescue writes its
   marker under the claim lock after confirming the home is still attached, and takes the mount lock only
   afterwards; a releaser that already holds the mount lock finishes first (its pending SSM commands are
   cancelled in step 2, so it cannot hold the lock for the life of an umount), and the rescue then finds the
   home gone and stops. For `makeRoom` the
   box's `terminateSlot` after the victim's release re-reads the box's marker and stamp (an automatic-intent
   refusal, rule 4); that is safe because a rescue needs a home attached under the lock, and the victim's
   home is gone by then. The one actor the marker does **not** refuse is the occupant's own Start, including
   `releaseAndReplace` and `replaceReservedSlot`: it overtakes the rescue by moving the count (decision 4),
   and the rescue then stops at its next check. Candidate-selection skips (`af-dark-since`) are an
   optimisation on top, never the fence.
3. Ownership follows decision 4, and the check and the destructive call share one lease. A lock that
   cannot be taken, a count that cannot be read, or a lease that lapsed **aborts** the step: the
   fallback of `ifOwned`, which runs the step unguarded when the lock cannot be taken, is not used.
4. `terminateSlot` takes an intent. **Automatic** callers (the sweeper's terminate stage,
   `replaceReservedSlot`, `retireUnusedReplacement`, `makeRoom`) refuse a box whose role is
   `quarantined`. The operator's `TerminateQuarantinedSlot` (decision 30), which is authorised and
   audited, is the one caller that passes the explicit intent, so the only evidence-deleting action
   still works.

*Alternatives rejected.* **Fence every placement path with a post-claim quarantine check** (what #2474
tried): correct, but it spreads one concern over seven call sites and each of four rounds found one
that was missed; with the occupied-slot rule those sites are unreachable, and an unreachable check is
dead code that is wrong the day the rule changes. **Reuse the replacement reservation tag as the
fence**: its two-sided checks are already there, but its end of life is `terminateSlot`, which destroys
the evidence L2 exists to keep. **Refuse `terminateSlot` for quarantined boxes everywhere**: breaks the
operator's Terminate button.

### 4. Who owns what, the ownership token, and what survives a restart

- **Start** owns the slot while it holds a live claim; its `slotLostAfter` is its verdict and
  `abandonLostSlot` its action. Unchanged.
- **The sweeper** owns a slot with a home and no live claim. It is a third party to the workspace.
- **The admin action** (#2474) is the same code from a person: it takes the same ownership and stops at
  the same gates (decision 2, steps 3 and 4). Moving it onto that code, so that it also refuses or
  deregisters first while a task ENI is attached, is part of the #2450 implementation: it is the
  same ENI gate, and the verification belongs with it. Today #2474's gate is only "ECS agent connected
  and SSM Online", and neither its guide nor its 0045 note mentions the ENI risk; switching its gate to
  `slotDark` (boot grace, durations, the Agent probe) is a behaviour change this record proposes, not
  one that exists.

**Lock order.** Everywhere, the mount lock (`homeLockMount`) is outer and the claim lock (`homeLockClaim`) is inner,
as in `quarantineSlot` today (mount, then `ifOwned`). Nothing waits for the mount lock while holding the claim lock:
the rescue's prepare step takes the claim lock alone and lets go of it before it asks for the mount lock, and the
cancel in step 2 needs neither. The marker and the token are what carry the fence across the gap between the
two; each destructive call re-checks the token under the claim lock nested inside the mount lock.

A third lock, the detach lock (`homeLockDetach`), sits between the two. An ordinary release holds it for its
detach, and a quarantine that could not have the mount lock holds it from its look at where the home is until the
slot is re-tagged, so that the tag cannot land on a slot another member has been given by then (#7597). It is not
the claim lock, because a Start and a Stop wait for that one on a request and a detach can be slow.

**The ownership token.** The decision pass records the Start count `g_d`, the home's volume id and the
launch epoch. To begin L1, **under the home's claim lock and lease, in one step**: read the count `g`;
require `g == g_d`; if so, bump it to `g_r` (the increment a Stop makes) and write the rescue marker
with `g_r`. Otherwise something has acted since the decision (a member's Stop, a new Start, a Destroy)
and the sweeper steps aside; the next pass decides again. Before each later destructive call, under the
lock and lease, require the count to be exactly `g_r` and the marker to be present and to name the same
home and launch epoch; any other value means somebody else owns the home now, and the rescue stops,
drops the marker and leaves the rest. Calling Stop and then checking the count would be wrong in both directions: if a new Start (`g_d + 1`) had
landed first, our Stop's own bump would abort it, and reusing `g_d` after our own bump would read our own
Stop as an overtaking. So the check of `g_d` and the bump are one locked step, and the token is the `g_r` it
produced.

**The rescue marker** is an instance tag,
`af-rescue = <home volume id>/<launch epoch>/<phase>/<g_r>/<began>/<blocked_since>`, written **before the first
side effect**. Phases: `begun`, `deregistering`, `deregistered`, `stopping`, `stopped`, `detaching`, `detached`. Every AWS
side effect on the box is preceded by the phase that names it (`deregistering`, `stopping`, `detaching`), written under
the strict conditions, so a crash between the call and the next write still leaves a marker that says the box
was acted on. The two times persist across a restart
(`rescueBlockedAfter` runs from `blocked_since`, written when a step first fails its bound; `af-dark-since` is
not that time). The marker is what survives a restart; the detection predicate cannot, because a box that is
`stopping` or `stopped`, or whose SSM came back after the deregistration, is no longer "dark" by definition.

A **resume scan**, separate from detection, lists every instance carrying a marker whatever its state and
continues the rescue's own steps only if all of these hold: the same volume is attached to this box; the box's `LaunchTime` equals the marker's epoch **in
every phase, `stopped` included**; and the Start count is still `g_r`. The phase is a record of what this
rescue did, not evidence of the box's present state: before any step that depends on the state of the box,
and in particular **immediately before the detach**, EC2 is asked and must say `stopped`. A box that was
stopped, restarted by an operator from the EC2 console (which moves `LaunchTime` and not the Start count),
and found by the scan is therefore never detached from while running. A marker that fails these conditions is
not discarded unread: it goes to the finalizer below.

**Ownership of the marker.** The rescue may only change or remove **its own exact marker**: a removal is a
conditional `DeleteTags` carrying the value that rescue wrote (EC2 deletes a tag by value only if the value
matches), and an update replaces a value it read. A scan that finds the count moved, the epoch changed or
the home gone removes that marker the same way, so a late-resuming old rescue can never delete a newer
rescue's marker (the R8 shape).

**Two jobs with two sets of conditions.** The *recovery* of a rescue (continuing a phase that touches the
box or the home) needs the strict match above: same volume, same `LaunchTime`, count still `g_r`, and EC2
saying `stopped` before the detach. The *finalizer* only records that an episode happened. It touches neither
the box's state nor the volume, only tags, so it needs no count or epoch match:

- Before each of the deregistration, the stop and the detach, the marker is advanced to the phase that names
  it (`deregistering`, `stopping`, `detaching`: the intent), under the strict conditions; after the call
  succeeds, to the completed phase (`deregistered`, `stopped`, `detached`, the last also recording `detached_at`).
- A marker whose phase is beyond `begun` (any intent or completed phase) means the box may have been acted on,
  so it is an episode whatever became of the rescue: the finalizer writes `af-wedge-at = marker.began`, **only if
  that is later than the `af-wedge-at` already there**, and then removes its own exact marker. A marker still
  at `begun` has taken no action on the box (its preparation touched the Start and the claim only) and is just
  removed. `CreateTags` overwrites unconditionally, so "only if later" needs a fence: every finalizer's read,
  compare and write of `af-wedge-at` runs under a per-instance lease (`ec2-slot-wedge/<instance id>`, from the
  same `cp_lease` store as the home locks), shared by all rescues of that box whatever the home or epoch, with
  the lease re-checked by the clock before the write. If the lease cannot be had the marker stays and the next
  pass retries, which serialises concurrent finalizers in the ordinary case. It does **not** fence a request already sent to AWS
  and delayed past the lease's expiry: see Open question 8.
- `detaching` with the volume no longer on this box is decided by the count: still `g_r` means nobody else
  could have moved it (every other releaser is refused while the marker exists, rule 2), so it was this
  rescue and it is complete; a moved count means the occupant's own Start moved it, and the episode is
  recorded the same way. Either way the repeat window is correct, and the rescue's own remaining steps are
  dropped.

So a crash between any two steps loses **no episode**; what is dropped, when somebody else got there first, is
the rest of the rescue, never the record that the box went dark. A rescue that has begun is not cancelled by
the agents coming back, only overtaken by a person or a Start. The home lease (`homeLeaseTTL`, 90 s)
expires on a dead CP, so the replica that resumes can take it.

- **Two replicas** both detect and both stamp the same value; ownership is taken in the locked step,
  so the second finds the count moved and steps aside. Every step is idempotent (`StopInstances`, a
  deregistration of an unregistered instance, a detach of a detached volume).
- **Audit** is a callback, because the adapter has no database: the same shape as
  `Config.OnSlotAutoReplace`, actor `system`, actions `pool.slot_dark_detected` (once per episode),
  `pool.slot_dark_rescued`, `pool.slot_dark_blocked`, `pool.slot_dark_quarantined`.

### 5. Surfaces and rollout

- **Pool view**: a slot's `dark_since` and the rung it is on (observing / rescuing / blocked / rescued
  / quarantined), next to the existing `stopping_task` of #2474; `registered` stays as it is.
- **Member**: a rescued workspace reads `stopped`; a Start behind a rescue reads #2447's blocked-phase
  line instead of `starting` for nothing. No new member screen.
- **Operator**: the audit actions above, one log line per rung, and the guide's pool section.
- **Rollout**, because the thresholds are a guess: `AF_ECS_EC2_DARK_SLOT_ACTION` is
  `off | detect | rescue | quarantine`, default **`detect`** in the first release (stamp, pool view,
  audit `detected`, no other AWS write). `rescue` is enabled per deployment once the detect-only
  window has shown no false positive; L2, including the forced-detach exception, is behind
  `quarantine`. The default changes in a release note, never silently.
- **IAM**: new instance tag keys (`af-dark-since`, `af-wedge-at`, `af-rescue`) in the CP role's
  tag-key allow-list (`20-platform`), beside the existing `af-slot-idle-since`;
  `ssm:DescribeInstanceInformation` (#2474 adds it already); `ecs:DeregisterContainerInstance` is
  already granted. Every `ec2:StopInstances` and `DetachVolume` call site is entered in
  `deploy/local/cfn-cp-ec2-scope-test.py`.

## Open questions (each needs a live run)

1. **A stop with a task ENI attached, on #2474's path.** Does a restarted box regain egress on a
   deployment with and without NAT? If not, the manual action must refuse or deregister first while an
   ENI is attached. The #2450 implementation owns this check and the change to #2474's action
   (decision 4); no separate issue is filed.
2. **Benign dark windows.** How long can the ECS agent or the SSM agent be silent on a healthy box
   (agent self-update, docker restart, an instance reboot, a short stall)? `darkAfter` 10 min is a
   guess until the detect-only window answers it.
3. **SSM freshness.** How often is `LastPingDateTime` refreshed, and when does `PingStatus` turn
   `ConnectionLost`? It no longer gates anything (decision 1 uses no external timestamp to shorten the wait), but the pool view shows it, and a corroborating signal would be welcome.
4. **What deregistration does to the task.** The 2026-08 incident observed the ENI going after the
   force-deregistration; whether a task stuck `STOPPING` is released, or its processes keep running as
   orphans (which is what AWS documents for deregistration), is not established here. #2447 observed
   that starting the box cleared it, on a box that had not been deregistered. Acceptance: on a deregistered container instance, does starting the box make its agent reconnect and report the task, or is the task already gone? The design relies on neither.
5. **Does a forced detach, or a Force stop, corrupt a home?** Measure an ext4 / XFS journal replay after
   each on a thrashing box. This gates `quarantine` mode.
6. **Is a workspace-Agent probe cheap and honest on a thrashing box, and where does the CP reach the
   Agent from?** Decision 1 needs it for a service that is up; if it times out slowly the sweep pass
   needs a budget.
7. **Do `MemoryMin` and the host reserve (#2452, the memory-pressure response) change the base
   rate?** If dark episodes become rare, L2's repeat rule may never fire and `darkRepeatWindow` can be
   dropped.
8. **A stale `CreateTags` landing after the lease expired.** The per-instance lease serialises the finalizers'
   read, compare and write, and the clock is checked before the write is sent, but neither cancels or fences a
   request AWS has already received. Scenario: finalizer A holds the lease, reads `af-wedge-at`, and sends
   `t1`; the RPC is delayed and the lease expires; another replica finishes that old episode and removes its
   marker; the next episode's finalizer takes the lease and writes `t2` (t2 > t1); A's request then lands and
   the tag reads `t1` again. The effect is on the repeat decision of rung L2: it reads an older time, the
   window `darkRepeatWindow` may then have passed, and a box that went dark twice is treated as a first
   episode (a missed escalation, never a wrong stop). EC2 tags have no conditional write, so a monotonic
   update needs something else, and the choice is open: an authoritative store with an atomic max (the
   CP's database, if the callback of decision 4 may write one), a record that cannot be overwritten (one tag
   or one audit row per episode, with the repeat test taking the maximum), or a fencing token that the
   write target verifies. The #2450 implementation has to settle this before `af-wedge-at` gates anything,
   and until then the repeat rule is advisory and `quarantine` mode is not to be enabled on its strength.

## Implementation notes

**2026-11-11 (first phase, #2450).** Only rung L0 is built: the dark predicate (decision 1), the
`af-dark-since` anchor and the audit event `pool.slot_dark_detected`, behind
`AF_ECS_EC2_DARK_SLOT_ACTION` (`off | detect`, default `detect`), `AF_ECS_EC2_DARK_AFTER_SEC` and
`AF_ECS_EC2_DARK_BOOT_GRACE_SEC` (code: `runtime_ecs_ec2_dark.go`). Where reality differs from the text above:

- `rescue` and `quarantine` are parsed but not implemented; they run as `detect`. L1, L2, the rescue marker, the
  resume scan, the finalizer, the Start-side background rescue and the pool view are not built.
- The stamp carries an optional third segment, `<time>/<LaunchTime>/detected`, set when the episode was reported, so
  that "once per episode" survives a restart without another tag.
- The workspace-Agent probe does not exist, so a slot whose service is up is observed like any other; that is
  safe only because nothing acts on the result yet.
- Since c92499764 and 78e422b29 a force-stop releases the task ENI and no longer quarantines. Moving the force-stop
  onto the shared gate (decision 4) stays with the rescue phase.
- The audit row's tenant is resolved by the Control Plane from the home's membership tag, because the sweeper's
  runtime for a home carries no tenant id.

**2026-11-12 (Agent probe, #3960).** Decision 1's last condition is built (`runtime_ecs_ec2_dark_probe.go`).
Open question 6 is answered by the #3908 / #2450 production observations: the probe is cheap and honest, because on
a thrashing box the CP's calls to the Agent on `:7700` through Service Connect failed fast (`connection reset`, `EOF`)
while ECS still reported the task healthy.

- The probe is one `GET /healthz` through the CP's shared Agent client (`healthzClient`, with the Cloud Map fallback),
  at the endpoint the CP proxy uses (`http://<container name>:7700`). `/healthz` is the Agent's open route, so no
  bearer token is sent and none can reach a log line.
- It returns `healthy`, `failed` or `unknown`. `failed` is only a connection that was made and then dropped (reset,
  EOF, broken pipe) or a Service Connect 502/503/504. A timeout, no route, a DNS error, a CP-side error, a cancelled
  context and an exhausted budget are `unknown`: a slow Agent is not called failed, so a thrashing box that hangs
  without resetting stays unjudged (the conservative side; revisit with the detect-only data).
- A slot is probed only when the ECS and SSM legs are already silent and its service has `DesiredCount > 0`. `failed`
  completes the predicate, `healthy` clears the stamp, `unknown` neither stamps nor clears. A slot whose service is
  down (or missing) is not probed and is dark as before. A failed read of the service is `unknown`.
- One pass has a probing budget (`AF_ECS_EC2_DARK_PROBE_BUDGET_SEC`, default 30) and each probe a timeout
  (`AF_ECS_EC2_DARK_PROBE_TIMEOUT_SEC`, default 5); slots behind an exhausted budget are `unknown` this pass.
- The latest result per slot, with its time, is read through `ecsEC2Factory.LastAgentProbe`, for the wedged
  predicate (#3963) to use as a signal of its own. Nothing acts on it yet (L1/L2 stay unbuilt).
- The service alias may resolve to a task on another box (a task replacement, the 30 s Cloud Map cache), so a slot is
  probed only when a task of its service is RUNNING on that EC2 instance and no other task that could still answer the
  alias is elsewhere: tasks desired STOPPED but not gone, and tasks stopped less than 2 minutes ago or with no stop time, count. The 2 minutes is
  a conservative operating margin over the 30 s Cloud Map cache, not a proof of endpoint identity (how long a pooled
  connection lives is not known) (`ListTasks` / `DescribeTasks` / `DescribeContainerInstances`); any read that fails, or a task elsewhere, is `unknown` and nothing is sent. Each pass
  starts with an empty `LastAgentProbe` map, so a slot the pass did not probe has no value.
- This supersedes the 2026-11-11 note's bullet that a service-up slot is observed like any other.

Follow-ups: #3908

**2026-11-12 (the fences, #3961).** Decision 3 rules 1, 2 and 4 and the `af-rescue` tag type are built, inert until a
rescue writes a marker (code: `runtime_ecs_ec2_rescue.go`). Where the code chose among readings of the text above:

- Rule 2 is `releaseGate`, called in `releaseSlotSince` right after the mount lock is taken. It lists the pool's instances
  carrying the `af-rescue` key (any state but terminated) and refuses when a marker names this home's volume. The default is
  refuse; the callers the decision exempts opt in on the context (`asHomeOwner`: `releaseAndReplace`, `moveHomeOff` for
  `replaceReservedSlot`, and `Destroy` / `EraseHome`, whose `Stop` has already moved the count; `asRescue`: a rescue's own
  releases, matched on volume, epoch and `g_r`, not on phase). So eviction, `makeRoom`, hibernation, the sweeper and the baker
  are fenced without touching their call sites, and a releaser added later is fenced until someone argues otherwise. A
  marker read that fails refuses, and a value that does not parse but starts with the volume id refuses.
- `makeRoom`'s victim is refused through the same gate; `evictLongestIdle` returns the refusal to its Start rather than
  trying the next candidate (candidate skipping stays the optimisation the text calls it).
- Rule 1: `slotTypeMatches` answers "mismatch" for `af-role=quarantined` first. `releaseSlotSince` did not wait out a
  `stopping` box (`instanceRunning` reads it as "not running" and skipped the umount); it now waits, bounded at 5 minutes
  under the lock, then fails the release.
- Rule 4: `terminateSlot(…, intent)` with `terminateAutomatic`, `terminateMakeRoom` (also refuses a box carrying `af-rescue` or
  `af-dark-since`) and `terminateOperator`. The gate re-reads the box; a failed read refuses. `makeRoom` now returns the
  refusal instead of waiting for a box that was never terminated.
- `makeRoom` does not choose a box that carries `af-rescue` or `af-dark-since`, and a box that gains one after the list was
  read is refused by `terminateSlot` (`terminateMakeRoom`) **before** its home is released and again at the terminate; a refusal
  moves on to the next candidate instead of failing the Start. The stamp alone protects a box: detect-only mode writes it with no
  marker anywhere, so "inert until a marker" holds for rescue, but a stamped box is deliberately not reclaimed by `makeRoom`.
- No IAM or tag-fence change: nothing in the Control Plane writes `af-rescue` yet, and reading it is `DescribeInstances`.
  The writer (#3964) adds its `CreateTags` / `DeleteTags` entries to `deploy/local/cfn-cp-tag-fence-test.py` and the role.

**2026-11-12 (rung L1, first phase, #3964).** `AF_ECS_EC2_DARK_SLOT_ACTION=rescue` now runs the preparation half of rung L1
(code: `runtime_ecs_ec2_dark_rescue.go`; the default stays `detect`). Built: the ownership token, the marker, the end of the
occupant's Start, the fixed set of pending SSM commands and their cancel, the guarded section (mount lock outer, claim lock
inner), the resume scan and the finalizer. **Not built, so no AWS call here deregisters, stops or detaches anything:** decision 2
steps 4-6, the audit actions `pool.slot_dark_rescued` / `_blocked`, `blocked_since` and the bounds that feed it. A rescue therefore
ends after its guarded check and removes its own `begun` marker; the next pass may begin again while the slot stays dark. Where the
code chose among readings of the text above:

- **Identity of the probed Agent: refuse.** The Agent's `/healthz` answers `{"ok": true, ...}` and carries no task or instance
  identity, so a probe through the shared Service Connect alias cannot say which task answered. Rather than rely on the 2-minute
  margin of the 2026-11-12 probe note, a slot whose service is up (`DesiredCount > 0`) is never rescued, whatever the probe says.
  The check is made again under the claim lock in the preparation step, not taken from the decision. Only a slot the member
  stopped (service at 0) is rescued. Lifting this needs the Agent to report its task identity (a follow-up issue).
- `g_d` is read before the legs of the predicate that need a call (SSM, the probe), per slot, in `rescue` mode only. The locked step
  requires the count to equal it and the home still to be on the same running box in the same launch epoch with no live claim.
- The marker is written first, naming `g_d + 1`, and the count is then bumped and must read back `g_d + 1`: under the claim lock
  nothing else can move it, and a marker written after the bump would leave a window in which the count says "somebody owns this"
  and nothing says who. A bump that does not read back, or any failed write or read before it, drops the marker (matched on its
  value) and aborts.
- Ending the Start is the bump plus clearing the phase and the claim. The service is not updated: it is already at 0 (checked under
  the same lock), and `markIdle` is deliberately not called, so a rescue that does not finish does not restart the dormancy clock.
- The set of pending commands is listed with a failed read as an error (unlike the force-stop's best-effort cancel) and fixed in
  the preparation step. A resumed rescue lists again only under the claim lock with the count still `g_r`.
- The mount lock has a bounded wait (`rescueMountBudget`); a rescue that does not get it keeps its marker and the next pass resumes.
  The token is re-verified inside the claim lock nested in the mount lock before any guarded step; a lock not taken, an unreadable
  count or a lapsed lease aborts the step. `ifOwned`'s unguarded fallback is not used.
- The resume scan reads each marker under the claim lock (so a rescue still preparing on another replica is waited for, not
  mistaken for one whose count never moved) and runs whatever the action is, short of `off`, because a marker outlives the setting
  that wrote it. A marker that matches and whose phase is `begun` continues while the action is `rescue`; every other marker is
  finalized. A marker that does not parse is left alone and still fences its home.
- The finalizer takes the per-instance lease through the same lease store as the home locks (`lockSubject`, key
  `ec2-slot-wedge/<instance id>`; process-local semaphore without a store). Open question 8 stays open: `af-wedge-at` is advisory and
  nothing gates on it.
- The pool view reads `rescuing` / `blocked` / `rescued` from the marker (`begun`..`detaching`; `blocked_since` set; `detached`).
- IAM: no change to the role (instance tag writes on this pool are already allowed except `af-pool` / `af-role`); the three new call
  sites are in `deploy/local/cfn-cp-tag-fence-test.py`. No new `StopInstances`, `DetachVolume` or `DeregisterContainerInstance` site
  exists yet, so `cfn-cp-ec2-scope-test.py` has nothing to add in this phase.

Follow-ups: #3993

**2026-11-12 (L1 first phase, review round 1).** The marker is first written with phase `preparing` (an eighth value, before `begun`) and
advanced to `begun` only after the bump has been read back. A count equal to `g_r` proves nothing while the marker is `preparing`: a
rescue that died between the marker write and the bump leaves a marker naming `g_d + 1`, and a member's next Start reaches that same
number. `preparing` is never resumed; the finalizer just removes it (like `begun`, no episode). The claim lease is also re-checked by
the clock before the bump, not only after it.

Round 2: the claim lease is also re-checked by the clock after the marker advances, before the claim is dropped (the read and delete are inlined with a check between), and after the command listing; a lapse aborts with the marker left for the resume scan, and the listed set is not used.

**2026-11-12 (the wedged predicate, #3963; owner's decision of the same day).** Decision 1 describes a slot whose agents
are silent. Production on 2026-11-12 showed the opposite shape: an 8 GiB slot thrashed for about an hour with its ECS agent
connected and SSM `Online`, the old task stayed `STOPPING` for more than 30 minutes, and the CP's calls to the Agent on `:7700`
failed fast (`connection reset`, `EOF`) while ECS reported the task `HEALTHY`. No rung above would have acted. An ordinary
background `releaseSlot` recovered it (umount 8 s, task `STOPPED` about 75 s later). Decisions 1–5 stand unchanged; this adds a
second predicate beside the dark one, with the same scope, the same anchor rules and the same rollout.

*The wedged predicate.* A slot is **wedged** at one sweep when all of these hold:

- EC2 `running`, launched or started at least `darkBootGrace` ago, with a home attached and no live claim (the scope of
  decision 1: a Start that holds a claim owns the verdict);
- its ECS agent is **connected**. "The agents still answer" is the definition, and it keeps the two predicates apart: a slot
  whose ECS agent is silent belongs to the dark scan (and to #2447's blocked-phase line), so one box never produces both
  episodes;
- **either** a task of the workspace service on this slot has been `STOPPING` (or `DEACTIVATING` / `DEPROVISIONING`) for longer
  than 120 s plus `wedgedStopGrace` (5 minutes; both constants). 120 s is the ceiling of every `stopTimeout` this repo registers
  (`AF_STOP_GRACE_SEC` is clamped to 1–120 s), so a task registered under a different setting than the CP's current one is not
  misjudged; a healthy stop ends within the timeout plus the agent's report, **or** the workspace Agent probe (`LastAgentProbe`, #3960 / PR #3971) is `failed`
  while ECS reports the task on this slot `HEALTHY`.

*What is not a signal.* A task stopping within 120 s plus the grace; a stopping task with no stop time (it cannot be
dated); a deployment rolling (more than one task, or a task on another box, or a task not yet `HEALTHY`); a probe that is
`healthy`; a probe that is `unknown`. Each of these leaves no stamp, and a probe that is `unknown` or a stopping task that
cannot be dated also leaves an existing stamp alone.

*A read that fails is not an answer*, as in decision 1: a failed service, task or container-instance read makes the pass unknown
for that slot, and so does a failed cluster read for the whole scan. Only reads that succeeded can say "not wedged" and clear the
stamp.

*Probe-identity caveat (from the #3971 review).* The Service Connect alias cannot prove which task answered. A probe result
speaks for a slot only when every task of the service that could still answer the alias is on that slot (tasks desired
`STOPPED` but not gone, and tasks stopped less than 2 minutes ago, count, as in the 2026-11-12 Agent probe note), and while a task
is being replaced the probe is **unknown**, not failed. The stopping-task signal needs no probe and no identity guess: it reads
the task's own container instance.

*The `mem-pressure` line.* The Agent's `mem-pressure` log line going silent was considered as a third signal and **not used**:
the CP has no cheap way to read an Agent's log (it would be a CloudWatch Logs read per slot per sweep, or an Agent endpoint
that does not exist), and the two signals above cover the observed incident. It can be added when a cheap source exists.

*The anchor.* The instance tag `af-wedged-since`, `<time>/<LaunchTime>[/detected]`, the shape and rules of `af-dark-since`: the first
pass that finds the predicate true writes it, a pass that finds the slot not wedged (or the box not running, or its ECS agent
silent) clears it, a stamp from another `LaunchTime` is rewritten so every start re-arms the clock, and `detected` is set when the
episode is reported so that "once per episode" survives a restart. `wedgedAfter`
(`AF_ECS_EC2_WEDGED_AFTER_SEC`, default 600 s, 0 = off) is clamped up like `darkAfter` to the larger of `darkBootGrace` and
`slotLostAfter + sweepEvery`. No external timestamp shortens it: a task's `StoppingAt` already gates the signal, and the clock
starts at the first sweep that saw the whole predicate.

*The action (decided here, not built).* The ordinary `releaseSlot` path on the slot's home: the SSM umount, the stop of the
task, the detach, with the slot left in service. It runs under the ownership token of decision 4 (taken under the claim lock,
checked before each destructive call), the same token the L1 rescue uses, and it does not touch the box (no deregistration, no
`StopInstances`), because the agents answer. It follows the wedged stamp reaching `detected`; it needs SSM `Online` for the
umount, and what a wedged slot with SSM offline does is for the implementation to settle (#3991).

*The flag.* A **sibling**, `AF_ECS_EC2_WEDGED_SLOT_ACTION` (`off | detect | release`, default `detect`; `release` is parsed and
runs as `detect` until the action exists), not `AF_ECS_EC2_DARK_SLOT_ACTION`. The two ladders end in different actions (a rescue
of the box against an ordinary release of the home), their detect-only windows have to show different false-positive rates before
either is enabled, and the wedged scan makes extra AWS reads (a service read, task lists and a container-instance read per scoped
slot per sweep), so an operator must be able to switch it off without losing the dark scan.

*Surfaces.* Audit `pool.slot_wedged_detected` once per episode (`workspace`, `volume`, `wedged_since`, `signal` =
`task_stopping` | `agent_probe_failed`); the pool view's `wedged_since` and `wedged_rung` (`observing` today) and a Console badge
beside the dark one; IAM: `af-wedged-since` needs no template change (the slot tag-write statement already allows any key but
`af-pool` / `af-role` on a pool resource; the key is entered in `deploy/local/cfn-cp-tag-fence-test.py`). Unlike `af-dark-since`
the stamp does **not** exclude the box from `makeRoom`: a wedged slot's remedy *is* the ordinary release, and `makeRoom`'s victim
release goes through it.

Follow-ups: #3991 (the release action).

**2026-11-12 (rung L1, second phase, #3964).** The destructive half of L1 is built (code: `runtime_ecs_ec2_dark_rescue_steps.go`), so
`rescue` now runs decision 2 end to end for a slot whose workspace service is stopped; the default stays `detect`. Where the code chose
among readings of the text above:

- Each stage starts from the marker's phase and re-reads the world instead of trusting it. The stages: (4) when a task ENI is
  attached, phase `deregistering`, force-deregister, then a bounded poll (15 polls of 2 s) that the ENI is gone, then `deregistered`
  (a box with no task ENI is not deregistered); (5) phase `stopping`, a graceful `StopInstances`, a bounded poll (90 polls of 2 s)
  for `stopped`, then `stopped`; (6) the box asked immediately before, under the locks, and required to say `stopped`, phase
  `detaching`, `DetachVolume`, then `detached` and the pool bookkeeping a release owes (`afterDetach`, shared with `releaseSlotSince`).
  The waits hold no lock. The detach is called directly inside the guarded section rather than through `releaseSlotSince`, which
  takes the mount lock itself and re-reads the count without the claim lock; `asRescue` is therefore not used by the rescue yet.
- Every destructive call and every phase write runs in `rescueGuarded` (mount lock outer, token re-verified under the claim lock
  inside), and is preceded by a clock check of the lease. A phase write that fails stops the step before its call: no side effect
  without its intent phase on the box.
- **Force** is decided by the marker: only when the phase is already `stopping`, the box is still `stopping` and `blocked_since` is
  set (the previous pass's bounded wait ran out). It is never sent on the first stop and never when the box's LaunchTime is not the
  rescue's epoch (that is an overtaking, not a stop).
- **Blocked**: a bound that runs out writes `blocked_since` once (kept across retries, cleared when a phase completes) and ends the
  pass; the next pass resumes the same phase. The audit event `pool.slot_dark_blocked` goes out when `blocked_since` is first set;
  `pool.slot_dark_rescued` when the detach completes, or when a resume finds `detaching` / `detached` with the home gone and the
  count still `g_r`. Both use the existing callback (`SlotDark.Action`). The pool view's `blocked` and `rescued` come from the marker.
- A resume continues any in-progress phase (except `preparing` and `detached`) while the action is `rescue`; a phase after `begun`
  does not list or cancel commands again. `rescueBlockedAfter`, the forced detach and quarantine (L2) are not built.
- A DetachVolume that succeeded but whose `detached` write failed still runs `afterDetach` and ends as rescued; the marker is then
  `detaching` with the home gone, which the finalizer records.
- IAM: none. `ecs:DeregisterContainerInstance`, `ec2:StopInstances` and `ec2:DetachVolume` are already granted; the two new call
  sites are in `deploy/local/cfn-cp-ec2-scope-test.py`. Not run against real AWS; Open questions 1, 4 and 5 stand.

Review round 1 (second phase): the deregistration is checked against both leases right before its `DeregisterContainerInstance` call (it waits on list and describe calls first; `deregisterContainerInstanceChecked`). Every destructive call asks both the mount and the claim lease (`rescueLeasesHeld`): they are taken at different times and lapse independently. The pool bookkeeping after the detach (`afterDetach`) runs inside the guarded section with both leases still shown to be held, as `releaseSlotSince` does, and is skipped (left to the sweeper) when one has lapsed.

Review round 2 (second phase): the post-detach bookkeeping asks both leases after its wait and before each write (`afterDetach` takes a check; the release path passes none). `rescueGuarded` takes the caller's marker by pointer and compares it with the box's marker under the locks: when another replica (or a lost write) made them differ it adopts the box's and stops with `errRescueStale`, so a stale snapshot never steps a phase backwards or blocks and reports a second time; the next pass decides on the fresh marker.

**2026-11-12 (the Agent reports its task id, #3993).** The workspace Agent's `/healthz` now carries an optional `task_id`, and the
probe checks it against the task the CP expects on the slot. Where the code chose among readings of the text above:

- **What is exposed: the task id, not the ARN.** `/healthz` is the Agent's one route that answers without the bearer token, to
  anything that can reach port 7700 (inside the VPC, through Service Connect). A task ARN contains the AWS account id, so the Agent
  reports only its last segment, read once from the ECS task metadata endpoint (`ECS_CONTAINER_METADATA_URI_V4`, `/task`). The
  lookup runs in the background (3 tries, 2 s each), never delays start-up and never fails it; outside ECS, or when it gives up, the
  field is omitted.
- **The probe** compares the reported id with the ids of the service's RUNNING tasks (the tasks it already lists). A match marks
  the observation `TaskProven`. A different id means another task answered the alias: the result is `unknown`. A missing id leaves
  the `healthy` answer standing, unproven. This deliberately differs from "missing = unknown": turning an old Agent's answer into
  `unknown` would stop it clearing a dark stamp, which changes detection for every Agent not yet updated. A failed probe has no body
  and never proves anything.
- **Rollout order.** Old Agents answer without the field, so nothing is proven and detection behaves as before; the CP may be
  deployed first or last. Only a consumer that requires `TaskProven` is affected, and none exists yet.
- **The rescue's refusal of a service-up slot is not lifted.** Identity can only come with an answer, and the verdict that makes a
  service-up slot dark is a probe that got none, so there is no identity to gate on. Which proof could replace it is
  follow-up #3998.

**2026-11-12 (the Start side of rung L1, #3965).** A member's Start whose home sits on a dark slot no longer waits on that box. It runs
only under `AF_ECS_EC2_DARK_SLOT_ACTION=rescue`; with `detect` the Start is unchanged (code: `runtime_ecs_ec2_start_dark.go`). The text of
decision 3 ("the occupant's own Start overtakes L1 by moving the count") stays true for a Start that meets a rescue it cannot read
(below); what this note adds is the handover for a Start that can.

*The handover: the Start yields.* The rescue's preparation step bumps the count to `g_r` and ends any Start, so a Start that counted itself
first would be aborted by the rescue it triggered, and one that counted after would overtake it. The Start therefore does not count in
those cases. `Start` replaces `beginStart` with `admitStart`, which under the claim lock, with the count `g` read, takes one of three roads:

1. **Nothing dark, no rescue** (the usual case, and every read that fails): it counts itself exactly as before.
2. **A rescue owns the home**: the box carries this home's marker in phase `begun` to `detaching`, `m.Gen == g` and the epoch is the box's
   `LaunchTime`. The Start does not count. It sets #2447's blocked-phase line and waits. A marker in `preparing`, for another home, with a
   moved count or another epoch is not an owner (the first because a count equal to its `g_r` proves nothing, see review round 1), so the
   Start counts itself and overtakes it as decision 3 says. Checking the marker in the same lock that bumps is what keeps a rescue the
   sweeper began a moment earlier from being overtaken by a Start that had looked before it.
3. **The box is dark**: the home's box is a running slot with no live claim, no marker, and an `af-dark-since` stamp of this launch epoch at
   least `darkAfter` old. The Start takes `g_d = g` under that lock, releases it, and runs the rescue's own preparation step
   (`rescuePrepare`, inline: a few AWS calls, no waits), which moves the count itself. The Start has not counted, so it cannot overtake
   its rescue. A preparation that steps aside (the count moved since the decision: a Stop, a newer Start) is decided again, up to
   `darkAdmitTries` (3) times, after which the Start counts itself. A preparation that fails fails the Start with the cause: a Start that
   cannot begin its rescue reports it instead of sitting in `starting`.

Either way the Start then ends its request with `nil`, and a background step carries on: when it began the rescue, it runs the rest of it
(the cancel, then steps 4-6 as the sweeper does; the sweeper's resume scan still finishes it if the process dies); in both cases it then
**waits** (`awaitRescue`, every 5 s, bounded by the background budget) and acts on what it reads:

- count no longer `g_r` (a Stop, a `Destroy` / `EraseHome`, which Stop first, or a newer Start): it ends. The work is theirs and the rescue,
  if still running, stops at its next check;
- home still on the box, marker present: it keeps the line up and refreshes it (a rescue with `blocked_since` reads "stopped at
  `<phase>`; retried automatically, an operator may have to stop the box"), so a blocked rescue is shown, never waited out in silence;
- home detached and the marker gone (the finalizer and the pool bookkeeping are done): the **follow-up Start**. It counts itself only
  if the count is still `g_r`, under the claim lock, then goes on as any Start (`startFrom`) and places the home like a homeless one;
- home still on the box and the marker gone with the count unmoved (the rescue dropped its preparation): it clears the line and ends.

The follow-up is automatic, and the member's own retry is the same thing without the wait: after the rescue it finds no marker and a
detached home and counts as usual. Two Starts in a row both yield, both wait, and the first follow-up to count wins; the other finds the
count moved and ends. `State()` clears the line once the home is off the box, so a waiter that gave up at its bound, or a Start whose rescue
the sweeper finished, does not leave the Console's dialog open on a stopped workspace.

*Confirmed: the service-up refusal (#3993) does not stand in the way.* A Start of a workspace that `State()` calls `stopped` has the service
at desired 0 (or none), which is the case `rescuePrepare` allows; a service that is up is `starting` or `running` and never reaches this path.

*Where the home goes.* The home is placed by `placeHome` on a homeless home, as any Start: a hot free slot first, then stopped ones. The
rescued box is left in service (decision 2), so it is a stopped free slot, the last choice; it is used only when nothing else is free, and
then it is a fresh boot.

*Not done.* The stamp is trusted as the sweeper left it (up to one sweep old): the Start does not re-ask SSM or the Agent, because the
service is down and the cost of a rescue of a box that came back is a slower Start, not a lost workspace. Not run against real AWS.

Follow-ups: #3965

**2026-11-12 (the wedged release, #3991).** The action decided in the wedged amendment is built (code: `runtime_ecs_ec2_wedged_release.go`), behind `AF_ECS_EC2_WEDGED_SLOT_ACTION=release`; the default stays `detect`. Where the code chose among readings of the text above:

- **One token, one marker.** The release takes the L1 rescue's token: `rescuePrepare` (claim lock: count equals g_d, marker `preparing`, bump to g_r, `begun`, the Start ended, the CP's pending SSM commands fixed and cancelled) and `rescueGuarded` (mount lock outer, token re-verified under the claim lock inside, both leases asked before every destructive call), and the same resume scan and finalizer. The marker gains an optional seventh field `wedged`; an older CP cannot parse it and so fences the home instead of running the dark ladder on it. A marker is continued only by the ladder that wrote it (`canContinue`): a `wedged` marker is finalized, not continued, when the wedged action is no longer `release`, and a dark marker is never continued by the wedged steps. One marker per home keeps the two ladders from both acting; they are also disjoint by definition (the wedged predicate needs a connected ECS agent, the dark one a silent one).
- **A guarded direct path, not `releaseSlotSince` with `asRescue`.** `releaseSlotSince` takes the mount lock itself, reads the count without the claim lock, and waits for the tasks with no bound before the umount; the gate would let it through, but none of the token checks, bounds or leases of decision 4 would run. The wedged release repeats its steps (umount through SSM, detach, `afterDetach`) inside `rescueGuarded` instead, as the dark rescue's detach does. `asRescue` stays unused.
- **The service.** The wedged predicate's own shape has the service up (a probe-failed task is `RUNNING`), where the dark rescue steps aside. Here `rescuePrepare` skips that check and instead re-asks the wedged verdict, with a fresh probe pass, under the claim lock; the probe-identity caveat is unchanged (the verdict only speaks when every task of the service is on the slot). Inside the guarded section the service is put at desired 0 as a Stop does (the bumped count has overtaken any Start), the home is unmounted, every task of the service is waited down to ECS `STOPPED` (60 polls of 2 s, read from the tasks themselves: the service's running and pending counts do not see a `STOPPING` task, and a host umount does not prove the container let go of its bind mount; the incident's task stopped about 75 s after the umount; the umount runs first because it is what let that task finish, the same point at which the ordinary release umounts), the token is checked again, and the home is detached. The box is never deregistered or stopped. Phases: `begun`, `detaching` (the intent, written before the scale-down and the umount), `detached`.
- **Bounds.** The umount runs under a 3-minute budget while the mount lock is held; past it the pending command is cancelled (so the lock is not kept waiting for it) and the release is blocked: `blocked_since` is written once, the home stays attached and unmounted (a Start mounts it), the next pass resumes `detaching`. A failed umount command blocks the same way. A task that does not stop within its polls blocks. A Start that lands overtakes the release at the next token check: the marker is finalized, nothing is detached.
- **SSM offline: reported blocked, not left to the dark scan.** The dark scan never sees a slot whose ECS agent is connected, so "leave it to the dark scan" would mean nothing ever acts. Before taking any ownership the release asks SSM; a slot not `Online` is not touched (no marker, no count bump, no scale-down) and is reported once per launch epoch as `pool.slot_wedged_blocked` with `reason=ssm_offline`. The once-per-epoch memory is in the CP's memory, so a restart reports it once more. It releases when SSM is back.
- **Entry.** After the stamp is `detected` and the slot is still wedged on a later pass (or in the pass that marks it detected, the wait having already passed), the scan reads g_d before the verdict's legs, as the dark scan does, and calls the release. A slot that already carries a marker is not acted on. The finalizer removes `af-wedged-since` of a wedged marker, so that the next home to land on the box does not meet an expired wait.
- **Surfaces.** Audit `pool.slot_wedged_released` and `pool.slot_wedged_blocked` (en and ja labels beside `pool.slot_wedged_detected`); the pool view's `wedged_rung` is `observing`, then `releasing`, `blocked` or `released` from the marker, and a wedged marker no longer shows on the dark `rung`. IAM: none (`ecs:UpdateService`, `ssm:SendCommand`, `ec2:DetachVolume` are already granted; the tag fence is unchanged; the new `DetachVolume` and `DeleteTags` call sites are inventoried in `deploy/local/cfn-cp-ec2-scope-test.py` and `cfn-cp-tag-fence-test.py`).
- Not run against real AWS. The live-run acceptance of #3991 (a detect-only window without a false positive, then one wedged slot released) is still open.

**2026-11-12 (the operator force-stop on the rescue's code, #3966).** The operator force-stop (`ForceStopSlot`, #2449) now runs on decision 4's token and guarded steps for a slot that holds a home (code: `runtime_ecs_ec2_force_stop_owned.go`). It stays an operator action: it is not behind `AF_ECS_EC2_DARK_SLOT_ACTION`. Where the code chose among readings:

- **The token.** The occupant's Stop ends the Start (desired 0, claim dropped) and gives the count; `rescuePrepare` then takes the token on that count (marker, bump to g_r, the CP's pending commands fixed and cancelled), and the ENI stage (`rescueENIStage`: deregister only when a task ENI is attached, bounded wait that it is gone) and the stop (`rescueStopSend`) run inside `rescueGuarded`, with both leases asked before each call. The override never skips the ENI stage. The pre-token direct path (`releaseSlotTaskENI`, `ifOwnedStrict`) remains only for a slot with no home (nothing to own) and for a stopping box with no marker (the second press that forces).
- **Unlike the rescue it does not detach or wait for `stopped`.** The reply has to fit one request (about 50 s) and the member's next Start wakes the same slot, as before. The graceful stop, the Force re-stop after 3 minutes and the Force on a second press are unchanged. When the stop has been sent the finalizer records the episode (`af-wedge-at`) and removes the marker; a failed attempt removes its own marker too, because the sweeper's resume scan would otherwise carry a marker of the operator's to a detach.
- **The gate.** `ErrSlotHealthy` now means "neither predicate holds as of now" (no waiting time): dark (both cluster legs silent and the Agent leg failed) or wedged (the ECS agent connected and `wedgedVerdictFor` says yes), and a slot inside the boot grace meets neither. A signal that cannot be read refuses; `override_healthy` passes. The audit detail gains `predicate=`. This is narrower than the old "not (connected and SSM online)": a slot whose ECS agent is silent but whose SSM is online (or the reverse) now needs the override. The Console no longer asks for the override on a slot already shown as wedged.
- **One marker per home, and a way out.** A marker on the box fences the action (`slot_rescue_active`) while the rescue runs. When it is blocked, or has run for more than `forceStopAdoptAfter` (10 minutes), the operator takes it over under its own token (the count is not bumped again, which would overtake it) and continues with the ENI check and the stop; a stale `preparing` marker is removed. A marker past the stop, or one this build cannot read or that names another home or epoch, still refuses. A blocked or old wedged-release marker (#3991) is taken over the same way, in any phase (its stuck `detaching` is what the operator is escaping), with the ENI stage run for it as for any other; the service was already put at 0 and the home stays attached.
- **Marker kind `operator` and the takeover under the lock (review round 1).** The marker's seventh field is `operator` for this action (`wedged` for #3991's), so an older CP cannot parse it and fences; the resume scan never continues it (`canContinue` is false) and leaves a young one alone, only finalizing one older than `forceStopAdoptAfter` (a crashed handler's), and a Start does not yield to it (it counts itself and overtakes, as it overtakes any operator action). Taking over a blocked or aged marker (`adoptRescue`) runs under the claim lock with the count, the marker string, the epoch and the home read fresh: it rewrites the marker as the operator's, puts the service at 0 and drops the claim as a Stop does (without bumping the count), fixes the set of the CP's pending commands, and re-reads the count after listing; only that set is cancelled, after a lease check. The Console offers the override after a `slot_healthy` or the new `slot_health_unknown` refusal, whatever the row said.
- **Open question 1 is not answered.** Whether a box stopped with a task ENI regains egress on restart, with and without NAT, needs a live run; the safe default (deregister and ENI gone before the stop) is kept, and the override does not bypass it.
- IAM: none new; the new `StopInstances` call site is inventoried in `deploy/local/cfn-cp-ec2-scope-test.py`. Not run against real AWS.

**2026-11-13 (rung L2, quarantine, #3967; owner's decisions of the same day).** `AF_ECS_EC2_DARK_SLOT_ACTION=quarantine` is built (code: `runtime_ecs_ec2_dark_quarantine.go`); it is `rescue` plus rung L2, and the default stays `detect`. The owner decided, and this note records, three things:

- **Open question 8 is settled as option (b): a record that is never overwritten.** `af-wedge-at` is no longer one overwritten tag. The finalizer writes one tag per episode, `af-wedge-at-<began, 20060102T150405Z>`, with the value `<began RFC 3339>/<kind>` (`dark`, `wedged`, `operator`), and the repeat test takes the maximum over the records that precede the episode being judged. A `CreateTags` that lands late adds only its own key, so it cannot move the maximum backwards; that is the whole point, since EC2 tags have no conditional write. The old single `af-wedge-at` is read as one more record (kind `legacy`), so a deployed box keeps its history, and nothing writes it any more. The set is bounded for EC2's 50 tags per resource: when it records an episode, the finalizer deletes the records older than `darkRepeatWindow`. Pruning is safe exactly because the maximum ignores a record that old: no episode that is still to begin can be within the window of it. (Rejected: (a) an atomic max in the CP database; (c) a fencing token, which tags cannot verify.) The per-instance lease still serialises the finalizer; it no longer carries correctness.
- **A dark slot whose service is up is still never rescued, and L2 does not cover it (#3998).** Quarantine runs only inside a rescue, and `rescuePrepare` still refuses a service that is up. That refusal is unchanged.
- **The forced-detach exception for a blocked rescue stays disabled** (Open question 5 is unmeasured). Quarantine never detaches a volume by force, and never stops or terminates the box.

What L2 does, where the code chose among readings of decision 2:

- **Two triggers, both on a dark rescue's marker.** *Dark again*: the rescue's `began` is within `darkRepeatWindow` (`AF_ECS_EC2_DARK_REPEAT_WINDOW_SEC`, 86400) of the latest earlier record that counts. *Blocked*: `blocked_since` is older than `rescueBlockedAfter` (`AF_ECS_EC2_RESCUE_BLOCKED_AFTER_SEC`, 1800). The first is evaluated between `stopped` and the detach (so the slot leaves the free list while it still holds the home, and no other Start can be handed it in the moment after the detach); the second after a pass that ended blocked.
- **Quarantine is a tag write, taken under the rescue's token.** `rescueQuarantine` runs in `rescueGuarded` (mount lock outer, token re-verified under the claim lock inside, no `ifOwned` fallback), re-reads the box there, asks both leases right before the one `CreateTags` (`af-role=quarantined`, `af-quarantine-reason`, `af-quarantine-at`, the keys the IAM fence already lists), and does not retry it. A write that fails aborts the step before the detach and the resume scan asks again. Because the call needs the rescue's marker on the box, a delayed or retried write cannot land after an operator returned the slot (an operator who removes `af-rescue` first, as the guide says, fences it). The rescue is not changed by the tag: a blocked rescue keeps being retried and detaches the home once the box stops. A box that is already quarantined is not written or reported again.
- **Everything that read `darkActionRescue` now reads `darkActs()`** (rescue or quarantine): the scan's `g_d`, the rescue entry, `canContinue`, and the Start handover of #3965. Quarantine mode is never a weaker rescue.
- **Surfaces.** Audit `pool.slot_dark_quarantined` (detail ends with `reason=`); the pool view's `rung` is `quarantined` for a quarantined box whose reason starts `dark-slot ` (a mount-failure quarantine keeps its own display; the prefix avoids a tag key outside the IAM allow-list); Console hint text for the quarantine list; the guide's slot-maintenance page says what quarantine means and how to terminate or return a slot.
- **Other paths, read and left as they were.** `slotTypeMatches` reads a quarantined box as a mismatch (rule 1), so a Start never wakes a home there; free-slot selection, the pool count, the idle-stop, the auto-replace and the sweeper's terminate walk all filter on `af-role=slot`; `terminateGate` refuses an automatic terminate; `TerminateQuarantinedSlot` refuses while a home is attached; the operator force-stop refuses a quarantined box (`ErrSlotQuarantined`). The cost: a box quarantined as blocked cannot be force-stopped from the Console, so the operator stops it in the EC2 console and the rescue then detaches the home.
- **Not decided here: whether a repeat of the WEDGED predicate counts toward L2.** The ADR says only "goes dark again". Implemented: only dark episodes (and legacy records) make a repeat, and a wedged release or an operator force-stop never quarantines. Each record carries its kind so that widening it is one function (`countsTowardDarkRepeat`). Follow-ups: #4015
- IAM: none. The new keys pass `Ec2TagPoolResources` (any key but `af-pool` / `af-role`) and the quarantine write is the existing `Ec2TagQuarantineSlot` statement's exact key list; the three call sites are inventoried in `deploy/local/cfn-cp-tag-fence-test.py`. No new `StopInstances` or `DetachVolume` site. Not run against real AWS (#3968).

Review round 1 (rung L2): (R1) a Start now yields to a live dark-rescue marker on a box that rung L2 quarantined (`darkAdmission` reads the marker before the role check, for an L2 quarantine only), so it cannot overtake a rescue whose box it cannot release; every other quarantine keeps the old behaviour. (R2) The earlier note's claim that the marker fences a delayed write was wrong: a tag write already sent cannot be conditional, so the protocol is that the request is never in flight without the locks. It carries a deadline no later than either lease and a 10 s budget, the SDK does not retry it, and a write of unknown outcome is waited out for 5 s with the locks held before anybody can finalize or re-place. The assumption (a request not applied that long after its deadline is not applied) is stated in the code and the guide's return procedure waits two minutes after removing `af-rescue`. (R3) The episode record deletes before it writes and drops the oldest records, even inside the window, when the box is at 50 tags (a missed escalation at worst); when nothing can be dropped the episode is logged unrecorded and the marker still goes. (R4) The operator force-stop is allowed on a box quarantined by this rung while it carries the rescue's marker and a home, through the unchanged token, epoch, ENI and lease gates; a mount-failure quarantine, or an L2 one with no marker, still answers `ErrSlotQuarantined`. This replaces the note's earlier "cost" sentence.

Review round 2 (rung L2): (R2) Withdrawn again: nothing in the code fences the quarantine write, and the previous round's deadline-plus-settle protocol did not either (the settle used the cancelled context, a lease cannot be shown to outlive it, the finalizer takes only the per-instance lease, and a client-side deadline is no contract about what EC2 has already received). The write keeps its short deadline, no SDK retry and an uncancellable settle, as a way to make a late write unlikely, and the code says plainly that it is not a fence. A late write costs a slot that reads quarantined until a Start re-places a home on it or an operator returns it. What guarantees that a returned slot stays returned is operational: the guide has the operator switch the action off on every replica and wait for the rollout before returning a slot. That safety is the owner's to accept before `quarantine` is enabled on a deployment. (R4a) The Console shows Stop (force) on a quarantined row while the pool view's `rescue_active` is set, the rung is `quarantined` and a workspace holds the box. (R4b) After the operator's stop on an L2-quarantined rescue the marker goes back to the dark rescue's own kind (began as before, blocked_since cleared), on success and on failure, so the sweep continues from the stop to the detach instead of finding no marker.

Review round 3 (rung L2): (R4b) A hand-back that cannot be written no longer falls back to finalizing: the operator's marker is kept (three tries first), and the resume scan converts an aged operator marker on an L2-quarantined box that still holds its home back into the dark rescue's marker, under the same token checks, so the next pass detaches. (R2) Not resolved in code, and not resolvable with tags: a late quarantine write can leave a healthy running box that reads quarantined with a live home and no marker, and the product cannot recover that itself (a Start cannot release it without SSM, the operator force-stop needs a marker, Terminate refuses a home). The guide's return procedure says what is and is not promised (switching the action off prevents a new write, it does not rule out one already sent) and gives the manual recovery. The claims that the cost is bounded or cheap are removed. Whether to accept that residual, add an in-product recovery for a quarantined box with a home, or keep `quarantine` from being enabled is the owner's decision, not made here.

**2026-11-13 (rung L2 redesigned: a token-fenced tag, not `af-role=quarantined`; owner's decision, #3967).** Three review rounds showed that the first L2 design, which wrote `af-role=quarantined`, has a defect no code can remove: an EC2 tag write is unconditional, so a request already sent can land after the leases expired, after the marker was finalized, after a Start moved the box on, or after an operator returned the slot. It leaves a healthy running box with a live home that reads quarantined, and because the CP role is granted SSM only on `af-role=slot` (the IAM cut-off that rule 1 of decision 3 relies on) the product can then neither release the home nor force-stop nor terminate it; the only way out was a manual change with other credentials. L2 therefore no longer touches `af-role`. This note supersedes the earlier L2 notes of this date where they differ (the role write, the deadline-and-settle protocol, the hand-back of a taken-over rescue, the Console's quarantined-row force-stop); decision 2's text is unchanged.

- **The tag.** `af-quarantine=<home volume>:<g_r>/<reason>/<RFC 3339>`, written once, inside the rescue's guarded section (mount lock outer, token re-verified under the claim lock, both leases asked before the call), by the same two triggers as before (dark again within `darkRepeatWindow`, between `stopped` and the detach; blocked for `rescueBlockedAfter`). The token is the ownership token of the rescue that decided it: the home it held and that home's Start count.
- **Readers fence on the token.** A quarantine is in force only if the tag parses and its token is the box's current one: a box with no home on it is held out (a late write that lands there at worst holds an idle box, which deleting the tag clears); a box with a home on it is held out only if that is the home named by the token and its Start count has not moved. Anything else (a malformed value, another home, an older count) is void: ignored by every reader (`slotTypeMatches`, the free-slot walk, the pool count, the sweeper's idle, retire and terminate walks, the make-room victim gate, replacement adoption) and deleted by the sweeper under the claim lock with the value matched exactly. Every path that hands the slot onward advances the token first: a Start bumps the count, and so does a rescue's own preparation; an operator's deletion of the tag needs no bump because it removes the only thing to read.
- **What this buys.** `af-role` stays `slot`, so the CP keeps SSM on the box and release, force-stop and Terminate work on it as on any slot (Terminate still refuses while a home is attached or being placed). The dark-slot and wedged scans, the resume scan and a Start's yield to a live marker are unchanged, so the earlier special cases for a quarantined-role box (a Start yielding, a force-stop hand-back) are gone. The write needs no deadline or settle protocol; there is none.
- **Trade-off.** L2 no longer has the IAM cut-off: `ssm:SendCommand` still reaches a held-out box, so a CP bug that ignored the tag could command it. The guard is the readers above, not the role. The mount-failure quarantine keeps `af-role=quarantined` and its cut-off.
- **IAM / CFN.** `af-quarantine` is already writable and deletable under `Ec2TagPoolResources` (any key but `af-pool` / `af-role`), so no policy statement changes and no `af-role` value is added; `deploy/local/cfn-cp-tag-fence-test.py` inventories the call sites (the template is unchanged: it has no room in its byte budget for a comment). #4015 is decided: only dark episodes count.
- **Not built.** A Console action that clears the tag (the guide's return procedure deletes it by hand). Follow-ups: #4019. Not run against real AWS (#3968).

Review round 4 (rung L2, token-fenced tag): (N4) The tag is one record per token, `af-quarantine-<home volume>-<g_r>`, not one key: a delayed write for an old token adds only its own, void record, and the cleanup of that record can no longer delete the quarantine in force. (N1) Every reader (`slotTypeMatches`, the free-slot walk, the pool count, bake capacity, the sweeper walk, the terminate gate, replacement adoption, the pool view) asks one test, `quarantineInForce`, which reads the owner's Start count through the owner's runtime. (N2) A Start or Stop that counts while its home is on a held-out box writes the record again for the new count first (the carry, under the claim lock), so the box stays a mismatch and the Start moves the home off it. This runs only under `quarantine`; a pool that has switched it off lets a Start overtake a held box. (N3) Kept as a narrowed window, not closed: the operator's Terminate on a role=slot box asks the no-home and no-claim check again right before `TerminateInstances`, but nothing locks out a Start that has chosen the box and not yet claimed it, as the sweeper's own terminate of a free slot has the same gap. Closing it needs a lock every picker takes, which the product does not have.

Review round 5 (rung L2, token-fenced tag): (N2a) The carry is now a required step: `carryQuarantine` returns an error for a failed read or write or a lapsed claim lease, and the Start fails when it does (superseded by Review round 6: the count is bumped first and the carry follows). (N2b) The carry sits in `bumpStartCount` as well as `beginStart`, so every path that counts carries the hold, including the rescue's own preparation (the operator force-stop counts twice, the Stop and the preparation). (N3) Withdrawn: the operator's Terminate is again only for `af-role=quarantined`. A rung-L2 slot keeps `af-role=slot`, nothing locks a picker that has chosen it out, and a Terminate there could end a box a home was just placed on; the owner's request that Terminate work on such a slot is not met by the product for that reason, and the guide has the operator terminate it from the EC2 console after checking that no workspace is on it and no start is in progress. The Console shows no Terminate on those rows. This supersedes the earlier Review round 4 line on N3 and the note's statement that Terminate works on an L2 slot.

Review round 6 (rung L2, token-fenced tag): (N5) The carry asks the claim lease after every answer it acts on (the home read, the slot read, the tag write) and a lapsed lease ends the attempts, so a handler whose lease lapsed during the carry writes nothing more. The count is bumped before the carry (N6 below), so no stale handler can move it past a newer Start by way of the carry. (N6) Closed by reordering, with a stated residual (owner's decision). The count is bumped first and the carry follows for the count that bump reserved, under the claim lock, tried 3 times with the lease asked after each answer (`carryAfterBump`). The number then belongs to this attempt alone, so a failed attempt's delayed write can only ever read as its own, never as a later Start's token. If all 3 attempts fail the Start fails loudly (the log names the box and the count) and the hold is lost: the count has moved and the box is an ordinary slot again, so the next Start may reuse it. Accepted residual: a persistent AWS or IAM failure at that moment loses the hold; if the box goes dark again the rescue ladder takes it again. This replaces the carry-before-bump of Review round 4.

**2026-11-14 (open question 4 answered: a deregistered slot does not come back by itself; #4086).** On the ECS sandbox an operator force-stop deregistered the container instance (`deregistered: true`) and stopped the box; the next Start woke the same slot, its ECS agent never re-registered, and after 5 minutes the Start abandoned it as lost, tagged it `af-role=quarantined` and re-placed the workspace about 5 minutes late. The assumption that "the next Start wakes the same slot" therefore holds only for a force-stop that did not deregister. Decision: a force-stop that deregistered the instance, on either path (with or without a home), reserves the slot for replacement (`af-slot-replace`, the operator's "replace this box") as soon as the deregistration stands and before the stop is sent (a Start can overtake the token once the guarded stop returns). Placement then skips the slot, and the occupant's next Start takes the existing replacement path: a new slot is launched, the home is detached from the stopped slot and moved there, and the sweeper retires the empty box. Why this one: it adds one tag write and reuses a path that is already tested and already keeps the home safe (launch first, detach after the box is not `stopping`, attach once), whereas retiring by terminate or quarantine would add a second home-moving path, and re-registering on wake would need new agent-side machinery. A force-stop that did not deregister is unchanged. If the tag cannot be written the stop still stands and the case degrades to the old behaviour (logged, `retired` absent from the audit line). Not run against real AWS.


**2026-11-14 (in-product return of an L2 slot; #4019).** The Console's pool view now has "Return to pool" on a rung-L2 row (quarantined, not terminable), backed by `POST /api/admin/ec2-pool/slots/{id}/return` (super admin only, audited as `pool.slot_return`). The view carries the in-force record's value as `quarantine_token`, and the Control Plane deletes that record with the value matched exactly (a re-quarantine under a new token is refused with 409, not undone). With a home of the token's volume on the slot it takes that home's claim lock, refuses on a live claim, and bumps the Start count after the delete when the record is in force; with no such home it takes the per-instance lease and moves no count. This adds the bump that the 2026-11-13 note judged unnecessary for an operator's deletion: it is what makes a rescue that still holds the same token, and a write already on its way, read as void instead of holding the slot again. The bump does not carry (a record that lands between the delete and the bump would otherwise be copied to the new count) and is skipped when the claim lease has lapsed since the delete (a newer Start may have counted). A bump that fails or is skipped after the delete is logged and does not undo the return; the late-write residual then remains, as it does with no home, and the operator returns the slot again. Role-quarantined slots are refused (they are Terminate's). The delete is the call `clearVoidQuarantine` already makes, inventoried in `deploy/local/cfn-cp-tag-fence-test.py`; no IAM change. Not run against real AWS; follow-up: #4019 (needs a sandbox run).

**2027-01-01 (what an exit during a quarantine leaves, and what recovers it; #7598).** `quarantineSlot` and `abandonLostSlot` keep their progress in memory, so a Control Plane that exits part-way finishes nothing, and a `StopInstances` that AWS refuses ends in the same states. Each state is recovered from the tags and the attachment:

| Where it ended | What is left | What recovers it |
|---|---|---|
| before the re-tag | `af-role=slot`, the home on it, normally a claim | once the claim expires (`claimTTL`), the owner's next Start lands on the slot again and, if the fault is still there, quarantines it. With no Start, the sweeper treats it as any slot with a home: the idle stop under its usual conditions, or a release after `releaseGrace` when there is no service |
| after the re-tag, the home still on it | `af-role=quarantined`, `running`, `stopping` or `stopped` | the next release of that home, normally the owner's Start, sends the stop again to a box that is still `running` (`stopIfQuarantined`) and detaches once it reads `stopped`. It sends no stop while the service is wanted up or a rescue holds the home, and detaches nothing while a task is left. The sweeper's idle stop can stop the box before that |
| `quarantineSlot` after the detach, before the stop | `af-role=quarantined`, `running`, no home (`detaching` at first), a claim until it expires | the sweeper's `sweepQuarantinedSlots` (new), once no live claim names the box. Until now nothing did: no home leads to the box, and the other walks that stop a box start from a home or from `af-role=slot` |
| `abandonLostSlot` after the stop, before the detach | `af-role=quarantined`, `stopping` or `stopped`, the home on it | the same release as in the second row. This path detaches only from a box that reads `stopped`, so it leaves no running box without a home that way |
| after the detach and the stop, the claim still there | a claim on a box that is stopping or stopped (`abandonLostSlot` keeps it on purpose while the home is placed elsewhere) | the claim expires, and the sweeper deletes the tag |

A stop that AWS refused leaves the box `running`: with the home on it that is the second row, without it the third. A quarantine that re-tagged the box and then found its home gone does not stop it either, because the box may be another member's by then. The same sweep settles that case: with a home or a live claim on it the box is left alone, without one it is stopped.

- **What the sweep stops.** A `running` instance of the pool with `af-role=quarantined`, whose `af-quarantine-at` is at least 5 minutes old, and that no home is attached to and no live claim names. For each box all of it is read again right before its stop: the box, the homes, and the box once more. A failed read leaves that box for the next pass. It is an ordinary stop, and a refused one is sent again on the next pass. The stage runs on a budget of its own, so it and the other stages do not cost each other their pass: 1 minute, the listing included, and at most 15 seconds a box, so that one stuck box leaves the rest of the minute to the ones after it. When the minute is over the stage ends, and the next pass lists again. Only a pass whose first read, the home volumes, fails ends before it.
- **The 5 minutes** are `quarantineSlot`'s own limit from its start to the end of its stop request. They keep the sweep from racing a quarantine that is still running; a second stop request would do no harm. `abandonLostSlot` has no such limit. There it is the home, which stays on the box until the box has stopped, that keeps the sweep away.
- **It never terminates.** The root volume is the evidence; ending the box stays the operator's `TerminateQuarantinedSlot`.
- **Left running on purpose.** A box started after its `af-quarantine-at` (`LaunchTime` is newer), because the product never wakes a quarantined box, so a person did, to examine it; and a box with no readable `af-quarantine-at`, which was tagged by hand. Whoever did either stops it. A box EC2 reports no `LaunchTime` for is left alone too.
- **Two clocks.** `af-quarantine-at` is the CP's clock and `LaunchTime` is EC2's. The comparison holds while they differ by less than a slot takes to boot and fail a mount, or to shut down and be started again. Both follow the Amazon Time Sync Service, and the code already relies on that (`slotClockSkew`, 5 s). A CP clock further off can stop a box a person has just started, or leave one running. The first costs another start, the second is what `main` did before; neither touches a home.
- **Not closed.** EC2 has no conditional stop, and the reads before it are not one atomic read. A change that lands after them, or that EC2's eventually consistent answers do not show yet, is not seen.
- **Task ENIs are not waited for**, as in `stopQuarantinedSlot`: no Start uses the box again.
- IAM: none. The CP may already stop an `af-role=quarantined` instance; the new call site is inventoried in `deploy/local/cfn-cp-ec2-scope-test.py`. Not run against real AWS.
