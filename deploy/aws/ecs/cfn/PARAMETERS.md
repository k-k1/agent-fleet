# `30-ingress.yaml` — parameter reference

The long-form reasoning for every parameter of the ingress / Control-Plane stack. The
template itself keeps a one- or two-line `Description:` per parameter — enough to know what
to pass — and this file holds the rest: the measurements, the trade-offs and the traps.

**Why the split.** CloudFormation refuses a template body over **51,200 bytes** and
`30-ingress.yaml` crossed that line, so `env.sh` has to hand it over through S3
(see [Keep templates under the size limit](../../../../guide/operate/aws-ecs/template-size.md)).
The prose was 40% of the file — 21,630 bytes of the 54,681 — and prose is the one part that
does not have to travel to the API to do its job. YAML comments count toward the limit
exactly like `Description:` does, so moving a paragraph into a `#` comment would have saved
nothing; it had to leave the file. Nothing here was shortened in the move.

**Deploying by hand.** `30-ingress.yaml` is allowed to grow past 51,200 bytes (budget 64 KiB,
`deploy/local/cfn-cp-settings-env-test.py`), so every `aws cloudformation deploy` of it below
carries `--s3-bucket "$CFN_BUCKET" --s3-prefix cfn`, where
`CFN_BUCKET=$(aws cloudformation describe-stacks --stack-name <platform stack> --query "Stacks[0].Outputs[?OutputKey=='CfnTemplatesBucket'].OutputValue" --output text)`.
`standup.sh` / `update.sh` do this by themselves (`af_cfn_deploy`).

Order matches the template. Parameters not listed here are self-explanatory in it
(`NetworkStackName`, `PlatformStackName`, `CpPort`, `CpCpu`, `CpMemory`, …).

- [Images and workspace defaults](#images-and-workspace-defaults)
- [EC2 slot pool (`WsRuntime=ecs-ec2`)](#ec2-slot-pool-wsruntimeecs-ec2)
- [Scheduled execution](#scheduled-execution)
- [WAF](#waf)
- [Public host and preview subdomains](#public-host-and-preview-subdomains)
- [Control Plane task](#control-plane-task)
- [Sign-in](#sign-in)
- [Control Plane timers, GitHub sign-in extras and LAN / borrowed engines](#control-plane-timers-github-sign-in-extras-and-lan--borrowed-engines)
- [Alarms](#alarms)
- [MCP (`/mcp`) and MCP OAuth](#mcp-mcp-and-mcp-oauth)

## Images and workspace defaults

### `ImageTag`

Tag of BOTH the af-control-plane and af-workspace images in ECR (=VERSION;
`release-ecr.sh` pushes the pair under one version). Upgrade = push a new tag, then
re-deploy with only this parameter overridden: the CP service rolls to the new image;
workspaces pick it up on their next Start (running ones are untouched — the adapter builds
task definitions statelessly).

### `WsTaskCpu`

Default Fargate CPU units for a workspace task (1024 = 1 vCPU). Valid values are
256/512/1024/2048/4096/8192/16384 — Fargate accepts only specific (cpu, memory) pairs
(docs/log/63 §63.2). Per-user overrides are set in the Console and are snapped onto a valid
pair, so this is only the floor everyone starts from.

### `WsTaskMemory`

Default workspace task memory in MiB. Must be valid for `WsTaskCpu`: 1 vCPU allows
2048-8192 in 1024 steps, 2 vCPU 4096-16384, 4 vCPU 8192-30720; 8 vCPU steps by 4096 and
16 vCPU by 8192. A development workspace measured 1.12 GiB anonymous and 5.30 GiB peak
including page cache, so 2048 is tight for real use.

### `WsDiskGiB`

Default per-workspace WORKING disk in GiB. 0 keeps Fargate's free 20 GiB; 21-200 sets the
task's ephemeral storage (billed only above 20 GiB). This disk is wiped when the workspace
stops — only the EFS home persists.

It is also the switch for moving the small-file caches (go build cache, uv, go modules) and
build artifacts (node_modules, target, .venv) off EFS onto the task-local disk: the
entrypoint does that only when this is 30 or more, because the measured caches do not fit
alongside the image in 20 GiB (ADR 0044 decision 3). The default is 50 so that relocation is
ON — at 0 it can never arm, which is what shipped before and meant every deployment ran
builds on EFS at ~9x the cost. Roughly $2.9/month per workspace at 24/7, and only while the
task runs. Set 0 to opt out.

### `WsRuntime`

Which Runtime adapter the Control Plane uses. `ecs` = Fargate (the shipped default: two
resources per workspace, ~105s to start, home on EFS). `ecs-ec2` = a pool of EC2 slots with
a persistent per-user EBS home (docs/log/64 §64.12/§64.17, ADR 0045 decision 10/12).

Switch for I/O and persistence (small-file writes 8-30x faster than EFS, a home that
survives) and for sizes above Fargate's ceilings — NOT for start latency: measured 43-110s
against Fargate's ~105s. The price is six resource kinds per workspace on a substrate with
no production mileage. Requires the 40-ec2-pool stack and `Ec2SlotLaunchTemplate`. Falling
back is this one value.

### `WorkspaceSubnets`

The `WorkspaceSubnets` output of 00-network, passed to the CP as `AF_ECS_WORKSPACE_SUBNETS`
(#2716). Workspace task ENIs go there; the CP, the ecs-ec2 slot instances, the home task and
the engines stay in the private subnets. The two subnet kinds differ only in their route
table: the private one has the S3 gateway endpoint, whose policy admits only ECR layers, the
AL2023 repositories, the SSM Agent update and ECS agent download buckets and the models bucket; the workspace one has no endpoint route, so a
workspace's own S3 leaves through the NAT. On ecs-ec2 the image pull is made by the ECS
agent through the slot instance's ENI, so it stays on the endpoint. A Fargate workspace pulls
through its task ENI, so its pull crosses the NAT either way; it is moved too, because on the
private route table its own S3 would meet the endpoint policy, which refuses (AccessDenied)
rather than falls back to the NAT.

It is a derived fact, not a choice: `standup.sh` and `update.sh` pass the network stack's
output on every run (a rebuilt network has new subnet ids). Empty, the default, means
workspaces in the private subnets, which is only right on a network stack without the
endpoint. A deploy by hand must pass it: `WorkspaceSubnets=$(aws cloudformation
describe-stacks --stack-name <network stack> --query "Stacks[0].Outputs[?OutputKey=='WorkspaceSubnets'].OutputValue" --output text)`.

Every AZ of the private subnets needs a workspace subnet: the CP refuses to start a workspace
in an AZ without one rather than fall back to the private subnet, and puts no new home there.
An existing workspace moves on its next Start, which is why 00-network's `S3EndpointEnabled`
stays `false` until every running workspace has been restarted (README, NAT bullet).

### `EgressProxyAddr` / `EgressTokenSecretArn`

00-network's outputs of the same names, present only with `EgressRoute=gateway` (ADR 0122,
#2717; guide/operate/aws-ecs/egress-gateway.md). Derived facts like `WorkspaceSubnets`: `standup.sh` and
`update.sh` pass them (empty once the network is back on `nat-gateway`), and a deploy by hand
must too. With `EgressTokenSecretArn` set:

- the CP gets `AF_EGRESS_PROXY_ADDR` (the gateway interface's private address, `:3128`), so
  workspace task definitions on both runtimes carry the proxy variables, with the task-role
  credential and instance metadata addresses and the CP's internal host in `NO_PROXY`;
- the CP gets `AF_EGRESS_TOKEN` from that Secrets Manager secret (`Secrets`, never
  `Environment`; 20-platform's execution role reads `af-*-egress-token-*`), which turns on
  ingest, the policy endpoint and the address recorder (#2674);
- `EgressAgentConfig` writes `/af-egress/<NetworkStackName>/agent` (String: the CP image and
  the public URL, no secret), which the gateway's agent reads at boot and every 10 minutes, so
  a release reaches the agent without replacing the instance.

### The egress archive

`AF_EGRESS_ARCHIVE_URL` (#2699, ADR 0122) makes the CP write each past UTC day of raw egress
events to an object store before it purges them. The templates wire an optional bucket that
10-data owns (#2732); the default is no bucket and the archive stays off.

| Stack | Parameter | Default | Meaning |
|---|---|---|---|
| 10-data | `EgressArchive` | empty | `create` makes the bucket `af-<data stack>-egress-archive-<account id>-<region>` and outputs `EgressArchiveBucket`. `existing` outputs the same name without managing a bucket: it reuses the one a former `create` left. Capture and restore carry it like any other input. |
| 10-data | `EgressArchiveRetentionDays` | `365` | Days before S3 expires an archived day (prefix `egress/`). Only read with `EgressArchive=create`. |
| 20-platform | `EgressArchiveBucket` | empty | The 10-data output. Non-empty adds the managed policy `CpEgressArchivePolicy` to the CP task role. |
| 30-ingress | `EgressArchiveBucket` | empty | The same output. Non-empty sets `AF_EGRESS_ARCHIVE_URL=s3://<bucket>` on the CP. |
| 30-ingress | `EgressEventRetentionDays` | empty | Whole days the CP keeps raw events (`AF_EGRESS_EVENT_RETENTION_DAYS`, #3403). Empty sets no variable and keeps the CP's default, 30. `0` keeps them forever. Digits only (at most 5). A plain parameter: `update.sh` never overrides it, so it survives updates. |

**Retention and the archive are two clocks.** `EgressEventRetentionDays` is how long a raw event
stays in the CP's database; the purger archives each whole UTC day older than that, then deletes
it. `EgressArchiveRetentionDays` is how long S3 keeps an archived day. Both are minimum
thresholds, not exact lifetimes: with the archive on, the cutoff rounds down to a UTC midnight, so
the database keeps events up to about a day longer, and a slow purge or a failed archive write
keeps them longer still (the CP never deletes what it did not archive). The S3 clock is the
lifecycle rule's, measured from the object's own creation: a day object that already exists is
verified and reused, not rewritten, so it does not restart at the database delete. S3 expires
an archived day 365 days (the default) after the object was created, and the deletion itself can
lag that date; the time left after the database delete can be shorter than 365 days, since the
object may already be older. `0` never purges, so nothing is archived either; with no archive,
events are deleted from the cutoff on (the purger runs periodically, so not at that instant). The CP ignores a
value that is not a number and uses 30, so a typo cannot switch deletion off.
`EgressArchive=existing` does not manage the bucket, so `EgressArchiveRetentionDays` does not
apply to it: its lifecycle is whatever that bucket already has.

The two `EgressArchiveBucket` rows (20-platform and 30-ingress) are derived facts, like `WorkspaceSubnets`: `standup.sh` reads the data stack's
output after deploying it (never the capture, so a rebuilt data stack cannot leave a stale
name) and names it for both stacks even when empty (an omitted parameter keeps its previous
value), and `update.sh` passes it to the 20-platform change set and to 30-ingress, and clears
both when the data stack no longer has the output. Both stop when the output cannot be read:
the purger deletes events once the archive is off, so a failed read must not look like "none". A deploy by hand must pass it to both. The
CP writes keys that start with `egress/` itself, so the URL has no prefix of its own.

- **The bucket** blocks public access, encrypts with SSE-S3, has versioning off (the CP replaces
  a day's object whole and never deletes), expires `egress/` after `EgressArchiveRetentionDays`
  and aborts incomplete uploads after a day. A bucket policy refuses plain HTTP
  (`aws:SecureTransport`). Bucket and policy are `Retain`: stack deletion, or switching
  `create` to empty, leaves the archive behind, and `create` again would collide with it. Use
  `EgressArchive=existing` to take it back (`standup.sh` does this by itself when the capture says
  `create` and the bucket survived; it never deletes the archive). The name carries the region
  because S3 names are global and stack names are per region. A data stack name longer than 17
  characters does not fit S3's 63-character bucket name limit.
- **The CP grant** is `s3:PutObject` and `s3:GetObject` on `<bucket>/egress/*` (HeadObject is
  authorised by `GetObject`) and `s3:ListBucket` on the bucket, nothing else: no delete, and no
  list of its own. `ListBucket` has no `s3:prefix` condition because the permission that turns
  HeadObject on an absent key into a 404 instead of a 403 is checked without a prefix; the
  sink treats a 403 as an error, not as "absent". The bucket holds only the archive. The
  grant is a managed policy because the CP role's inline policies share IAM's 10,240-character
  total (#1576).
- **The S3 endpoint** (00-network) admits the same bucket by name pattern, because the CP runs
  on the private route table and a refusal there is AccessDenied, not NAT traffic. The
  statements `EgressArchiveObjects` and `EgressArchiveList` match
  `af-*-egress-archive-<account id>-<region>` (the data stack name is not known to 00-network) and
  require `s3:ResourceAccount` to be this account, as for the models bucket. An existing
  00-network stack has to be updated for them before the first archive write, or the CP gets
  AccessDenied and the purger keeps (does not delete) the events. Order: 00-network, 10-data
  (`EgressArchive=create`), then `update.sh` (20-platform and 30-ingress).
- **Bring your own bucket**: not supported by these templates. The endpoint policy would need a
  parameter in 00-network for it, and a bucket outside this account would also fail the
  `s3:ResourceAccount` condition. Use `file:///...` or an out-of-band setup if you need one.

## EC2 slot pool (`WsRuntime=ecs-ec2`)

### `Ec2SlotLaunchTemplate`

`SlotLaunchTemplateId` output of the 40-ec2-pool stack (lt-…). Required when
`WsRuntime=ecs-ec2` — the CP refuses to boot on that profile without it, rather than
silently running no workspaces.

### `Ec2SlotTypes`

The slot sizes the pool may run. A workspace lands on the smallest slot that holds its
memory REQUEST and gets the WHOLE instance (the task reserves neither cpu nor memory — on EC2
those are reservations against the instance). EC2 on-demand pricing is perfectly linear in
vCPU, so bigger slots are not more expensive per user (ADR 0045 decision 8). The vCPU field is
optional and display-only: the Console prints it so a tenant admin can see which instance a
memory number lands on, and omitting it just omits the label (ADR 0045 decision 21 — asking EC2
instead would mean an extra IAM action for a label). A fourth field, `type:memoryMiB:vcpu:baselinePct`,
declares a burstable rung's CPU baseline (percent of the whole box, 1-99) for the usage history's
"minutes above baseline" figure only (ADR 0139 decision 3).

Two shapes, and the old one is not deprecated (docs/log/70 §70.4.2):

```
instanceType:memoryMiB[:vcpu],…                one unnamed class, x86_64
id|label|arch|<ladder>[;id|label|arch|<ladder>] one class per entry
```

With more than one class, a tenant admin chooses WHICH KIND of machine per tenant and per
member, and the memory number still picks the rung within it. `arch` is `x86_64` or `arm64`
and is DECLARED, never guessed from the family name.

The template's default offers two x86_64 classes, because m6i needs NOTHING to work: same
architecture, so the same workspace image, the same AMI, the same golden snapshot, and a
member's home stays valid when they move (measured ap-northeast-1 2026-08-22: m6i is 4.8%
cheaper than m7i). It is the "cost over speed" choice that is available today.

⚠️ Changing this parameter moves nobody by itself — `Ec2DefaultSlotClass` decides where
members with no choice of their own land, and it defaults to the FIRST class. An existing
stack also keeps its own value on a redeploy unless you pass this parameter, so upgrading
does not add a picker to a running deployment.

Adding Graviton is a matter of appending a class. Measured in ap-northeast-1 on 2026-08-22
(price, and this repository's own build times on each family):

| Family | Price / hour | Build time | Verdict |
|---|---|---|---|
| m8g | -11.0% | 29% **faster** than m7i | strictly better than m7i |
| m7g | -19.0% | 10% faster | no reason to pick over m8g |
| m6g | -24.0% | 32% **slower** | cheapest per HOUR, not per unit of work |

```
…;arm|Faster and cheaper (Arm)|arm64|m8g.large:8192:2,m8g.xlarge:16384:4,m8g.2xlarge:32768:8
```

⚠️ m6g is the cheapest per hour and the most expensive per build. Which one is right depends
on the member: a slot bills for the wall-clock time it is RUNNING, and a workspace spends
most of that idle, so the hourly price is what a mostly-reading member pays — while a member
who builds all day pays in time. If you offer m6g, put the trade-off in its LABEL; "24%
cheaper" on its own will be read as free money.

⚠️ Unlike m6i, an arm64 class has TWO prerequisites, in this order:

1. a workspace image with an arm64 manifest. Without it the slot launches and the task
   cannot pull anything that runs on it.
2. `Ec2SlotAmiArm64`. The CP refuses to boot when an arm64 class is declared and that is
   empty, rather than showing a class in the admin UI that cannot launch.

⚠️ Adding a class moves nobody: `Ec2DefaultSlotClass` still decides where a member with no
choice of their own lands. Changing the class of a member who already has a home makes their
next start reinstall its architecture-dependent tools (docs/log/70 §70.5) — that is
expected, and it costs them one slow start.

### `Ec2SlotAmiArm64`

`SlotAmiIdArm64` output of the 40-ec2-pool stack. Required only when `Ec2SlotTypes` declares
an arm64 class — the CP refuses to boot otherwise, rather than showing a class in the admin
UI that cannot launch. **Initial and fallback value only** (#3318): the CP reads the current
arm64 AMI from Amazon's public SSM parameter itself, so this does not need updating to patch slots.

### `Ec2DefaultSlotClass`

The class id a member lands on with no per-user and no per-tenant value. Empty = the first
class declared in `Ec2SlotTypes`.

⚠️ Moving this on a running deployment moves EVERY member who has not chosen for themselves,
and each of their homes then reinstalls its architecture-dependent tools on the next start.

### `Ec2MaxSlots`

Hard cap on instances in the pool. A slot is one concurrently RUNNING workspace, so size
this like "how many people work at once", not "how many accounts exist". Start fails with a
clear error at the cap instead of growing the bill.

### `Ec2HostReserveMb`

How much of a slot is held back from the WORKSPACE so the instance's own daemons (dockerd,
containerd, the ECS agent, SSM, the EFS stunnel) cannot be starved by it.

- `auto` = a flat 2 GiB at every rung: an 8 GiB slot's workspace is capped at 6 GiB, and the Console prints
  that number with the instance beside it. A fifth (1.6 GiB) left an 8 GiB box about 1.2 GiB
  of real memory (the rung overstates MemTotal by ~5%), no more than its daemons use, and one
  thrashed with the ECS and SSM agents going dark (#2451).
- `off` = uncapped, which is what every deployment did before this existed — and what melted
  a live slot on 2026-08-27 (docs/log/64 §64.40): one workspace took enough anonymous memory
  that the kernel evicted all page cache, every daemon spent hours re-reading its own
  executable off disk, and the instance stopped answering the cluster while still looking healthy
  to EC2.
- A plain number is that many MiB. `0` reserves nothing and caps the workspace at the full rung (not the same as `off`, and not auto).

NOTE: this is part of the task definition, so changing it replaces the running task at the
owner's next start, exactly as an image change does.

### `Ec2SlotSleepSec`

How long a slot may sit with no running task before the instance is STOPPED (not terminated
— the image cache lives on its root volume).

NOT the same thing as the idle-stop the product already has: `AF_WS_IDLE_TIMEOUT` / the
per-tenant `ws_idle_timeout` watches the PERSON and stops their WORKSPACE on every runtime,
while this one starts counting after that has happened and puts the INSTANCE to sleep. They run
in series (person leaves → workspace stops → slot sleeps). A sleeping slot costs only its
root volume (~$9.6/month at 100 GiB) instead of ~$95 running, and its owner wakes it in
~110s.

It governs BOTH kinds of dormant slot, from this one value: a slot still holding its owner's
home (which stays ATTACHED while the slot sleeps — that is what keeps "the same user gets
the same slot"), and a slot holding NO home at all, freed by an eviction, a size/class
change, a Destroy, or the golden bake. No warm spare is kept: an empty RUNNING slot saves
the next arrival ~67s and costs a full instance-hour, and this deployment keeps the instance
STOPPED instead (docs/log/64 §64.31).

Set 0 to keep every slot running forever (fastest returns, highest bill).

### `Ec2SlotTerminateAfterSec`

The step AFTER `Ec2SlotSleepSec` on the same clock, and the only one that gives the ROOT
VOLUME back: past this the instance is TERMINATED rather than left stopped.

**Why you want it.** Nothing else ever removes an instance, so the number of retained roots only
grows and its ceiling is `Ec2MaxSlots`. Raising `Ec2MaxSlots` to serve more people therefore
also signs you up for `Ec2MaxSlots` × `SlotRootVolumeGiB` of gp3, permanently and whether or
not anybody is working — 30 × 40 GiB × $0.096/GB-month is ~$115 a month of stopped instances.
Measured on a live deployment; the only cure was terminating them by hand (docs/log/64
§64.32).

**What it costs your users.** 25 seconds, once, and only for the first arrival after the instance
is gone. Waking a dormant instance that still holds its owner's home is 110s; building a new one
from scratch is 135s. The image cache on the root volume saves the 32s cold pull, and
instance boot plus ECS re-registration spends it again.

There is deliberately NO warm floor ("keep N stopped instances"). A dormant instance is only reusable
BY ITS OWNER — for anybody else the wake, the attach and the mount SSM round trip come to
123-143s against 135s for a fresh instance — so a shared warm instance is worth about nothing, and a
floor would hold specific people's instances through weekends and shutdowns. The 92 seconds that
IS worth buying belongs to a RUNNING free slot, which costs ~$95/month, not $3.84.

0 (the default) = never terminate, which is what every deployment did before this existed.
It is a trade-off, not a recommended setting: a deployment that keeps stopped slots on purpose
for fast restarts wants 0, and one that wants the root-volume bill bounded picks a value —
14400 (4h) means come back the same day and you get the 110s path, come back tomorrow and you
pay 135s and the slot's root-volume caches. Must be ≥ `Ec2SlotSleepSec` to mean "sleep, then
terminate"; a smaller value simply skips the sleeping stage.

It is not the way to move retained slots onto a changed launch template: a slot below `$Latest`
is replaced at its workspace's next start by itself (switch: the CP env
`AF_ECS_EC2_AUTO_REPLACE_OUTDATED_SLOTS`, default on), and you can reserve slots for replacement in
the Console's Settings → Admin → Slots tab to force it; each workspace moves to a new slot at its next start (`guide/operate/aws-ecs/slot-maintenance.md`, "Move slots onto new user data").

### `Ec2HibernateAfterSec`

The DEPLOYMENT DEFAULT for how long a home may sit unopened before it is snapshotted and its
volume deleted; the next start restores it (ADR 0045 decision 4 and 13-2). A tenant overrides it
from the Console (Tenants → the tenant → "Hibernate unused homes"), so this is only what a
tenant that has not chosen gets.

⚠️ This is the only automatic path in the product that moves a user's HOME, which is why 0
(off) is the default and why it is reversible: hibernation snapshots first and deletes only
once the snapshot completes, so nothing is destroyed. What the user pays is the restore on
their next start (about 122s) and a slower first day (restored blocks hydrate from S3
lazily, ~2.3x on first touch).

What it saves: a home is billed on PROVISIONED size ($0.096/GB-month) and a snapshot on USED
blocks ($0.05/GB-month), so a 50 GiB volume holding 20 GiB goes from $4.80 to about $1.00 a
month. Judge it by last-opened date, not by size.

Until this parameter existed the value could not be set on an ECS deployment at all — there
was no CFN parameter and a hand-edited task definition is overwritten by the next deploy.
2160h (90 days) is a reasonable starting point; leave it 0 and set it per tenant if the
retention is theirs to choose.

### `Ec2HomeGiB`

Default size of a user's persistent home volume (gp3). Unlike EFS this is billed as
PROVISIONED ($0.096/GB-month vs EFS $0.36 for what you use), so the break-even fill rate is
26.7% — do not hand out volumes far larger than people fill.

## Scheduled execution

(docs/log/38)

⚠️ EMPTY means "keep the product default" for all four. The defaults live in the CP
(`control-plane/main.go`); copying them into the template would freeze this deployment on
whatever they were the day the stack was written. Until these existed the values could not be
set on an ECS deployment at all (a hand-edited task definition is overwritten by the next
deploy) — the same gap `Ec2HibernateAfterSec` closed.

### `SchedulerInterval`

Tick cadence of the scheduled-execution loop (Go duration, default 1m). `"0"` hard-disables
timed execution: nothing is ever woken by the clock, the Console hides the Schedules section
and the operator warns that a schedule will never fire. Set it only if unattended wakes are
unwanted for cost or policy reasons; the tick is one indexed due-query and is a no-op while
no schedule exists.

### `ScheduleWakeTimeout`

How long one fire waits for the woken workspace's Agent to answer (Go duration, default
300s = the window the platform already grants a boot to call itself "starting").

⚠️ Do not lower this on ecs-ec2 without measuring. The clock starts at the WAKE, ~20s before
the adapter's own "Agent healthy Ns after Start" clock (the slot's `StartInstances`, ECS
registration and mount run in the background convergence), so the budget is tighter than
that log line reads. Measured: the SAME workspace took 65-131s on consecutive mornings, so a
budget inside that spread makes a stopped workspace's morning fire land or drop at random
(docs/log/38, docs/log/64). A miss is retried for 15 minutes, but each retry re-wakes the
workspace.

### `ScheduleSettle`

How long a workspace woken by a schedule is held up afterwards so the reaper cannot stop it
out from under the session it just started (Go duration, default 5m). Also covers auto-turn
follow-ups and a user opening the Console right after.

### `ScheduleJitter`

Maximum deterministic spread applied to CRON fires so that everyone whose schedule says
09:00 does not wake at once (Go duration, default 2m; `"0"` = fire on the exact slot).
Derived from the schedule id, so it is stable across restarts and `next_run`, the read-back
confirmation and `{{time}}` keep showing the requested time. On ecs-ec2 every wake is also a
slot, so keep some spread if many people share one morning hour.

## Speech (the VOICEVOX engine)

Both default to empty, and empty is a complete configuration: the Control Plane keeps its
own defaults, no engine is managed, and `auto` routes every sentence — Japanese included —
to Polly. They are filled in only when the optional `50-tts` stack is deployed, and
`standup.sh` fills them from that stack's outputs rather than from the capture, because a
rebuilt stack produces new values. Background: ADR 0070.

### `TtsEcsService`

`AF_TTS_ECS_SERVICE` — the engine's ECS service name (`50-tts`'s `TtsEcsService` output).
Setting it is what puts the engine under the CP's control: the admin toggle then flips the
service's desired count between 0 and 1, and `GET /api/tts/status` reports
`running`/`starting`/`stopped` from ECS rather than from a stored setting. Cluster and
region are deliberately not passed alongside it — `tts_wiring.go` falls back to
`AF_ECS_CLUSTER` and `AF_ECS_REGION`, and the engine lives in the same cluster.

### `VoicevoxUrl`

`AF_VOICEVOX_URL` — where the engine answers (`50-tts`'s `VoicevoxUrl` output, a Cloud Map
DNS name such as `http://voicevox.af.internal:50021`). Unset leaves the CP on its
compose-era default of `http://127.0.0.1:50021`, where nothing listens on ECS.

⚠️ The two are separately meaningful, and a URL without a service name is a legitimate
combination: an engine somebody else runs and this deployment must not start or stop. The
reverse — a service name without a URL — is the misconfiguration to watch for, because
everything deploys cleanly and the toggle appears to work while synthesis goes on reaching
loopback.

## Self-hosted inference (the fleet's own engines)

### `EnginesSsmParam`

`AF_ENGINES_SSM_PARAM` — the name of the SSM parameter `60-engines` wrote its engine table
into (that stack's `EnginesSsmParam` output; `/af-ws/engines` by default). Empty, the
default, is a complete configuration: no engine is managed, `/engine/*` answers 404, and no
`llamacpp/…` model appears in any launch menu.

**One parameter for every engine, on purpose.** Six per engine — service, URL, health path,
models, idle window, start deadline — would take about a third of what is left of
`30-ingress`'s 51,200 bytes, and the number of engines is meant to grow (ADR 0071 decision 8).
So the stack writes one JSON document to SSM and hands the CP its name.

⚠️ **The name has to be under `/af-ws/`.** `CpTaskRole`'s SSM read is scoped to
`parameter/af-ws/*` (`20-platform`, Sid `SsmWorkspaceParams`), so a parameter anywhere else
deploys perfectly and then reads `AccessDenied` at CP start — with the engines simply absent
and no other symptom. The template's `AllowedPattern` refuses it rather than letting that
happen. Nothing else about the engines is a CFN parameter; the tuning is CP environment
variables (`AF_ENGINE_WAKE_TIMEOUT`, `AF_ENGINE_LLM_*`), documented in the deployment README.

Background, prices and every measurement: ADR 0071.

### `CivitaiRed`

`AF_ENGINE_CIVITAI_RED` — whether the model catalogue's search offers **Civitai Red**, the
sister domain Civitai split off on 2026-04-15 for NSFW browsing. `0`, the default, is what a
standard deployment gets: the source does not exist here, the tab is not drawn, the Console
shows no switch for it, and a search that asks for it anyway is refused (`403
engine_civitai_red_off`) — which matters because the ingest routes are reachable by a
tenant_admin of a tenant granted `allow_engine_ingest`, not only by the operator.

`1` offers it and hands the on/off to a super_admin, under **Admin > Engines > Tokens**. The
two levels answer different questions: this parameter is "may this deployment have it", the
Console switch is "is it showing" — so covering it up for a while is not a CloudFormation
update, and a deployment that never wanted it cannot be given it from a screen.

⚠️ **It is not a content filter, and must not be sold as one.** Measured 2026-09-14: the
plain Civitai tab's own default query answers models rated `nsfwLevel` 15–31 — only the
strongest levels are missing from it — and the cards draw Civitai's example images unblurred
with the rating beside them. What `0` buys is that the deployment does not OFFER NSFW
browsing. Two consequences worth knowing:

- Pasting a `civitai.red` URL into the ingest form still resolves, either way. Civitai's
  detail API is domain-blind and both hosts share model ids, so refusing the red spelling
  would only ask somebody to retype the `civitai.com` one for the same file.
- A model already taken in through the source keeps its `civitai.red` link in the catalogue.
  Switching the source off does not rewrite rows that exist.

## WAF

Optional, OFF by default.

⚠️ ONLY rate limiting and IP reputation. The signature rule sets (Core rule set, SQLi, XSS,
LFI) are deliberately NOT offered here: this product carries SOURCE CODE AND SHELL COMMANDS
in ordinary request bodies — chat messages, file writes, terminal input — so strings like
`'; DROP TABLE`, `../../etc/passwd` and `<script>` are legitimate traffic. Those rules would
403 real work at random, and it would look like a product bug rather than a WAF decision
(the expensive part is the hours spent before anyone suspects the WAF). WAF also inspects
only the first 8 KB of a body by default, so a signature set here buys less than it appears
to.

The cheaper, stronger control for a private deployment is upstream of this: 00-network's
`AlbIngressCidr`, which stops the traffic at the security group.

### `WafRateLimitPer5Min`

Requests per 5 minutes from one IP before WAF blocks it (0 = no WAF at all). Counts every
request including Console polling, so keep it well above what a whole office behind one NAT
produces — 3000 is a sane starting point.

### `WafIpReputation`

Add AWS's managed IP reputation list (known scanners/botnets). Matches on the SOURCE, not on
the body, so it cannot mangle legitimate agent traffic. Requires `WafRateLimitPer5Min` > 0
(that is what creates the web ACL).

### ALB header hygiene and `AlbAccessLogBucket`

The ALB always runs with `routing.http.drop_invalid_header_fields.enabled` set to `true`: a
header field the ALB considers invalid is removed and the request is still forwarded to the
Control Plane without it (the AWS default, `false`, passes such fields through). The request is
not rejected. Real browsers and the Agent's own clients do not send invalid fields. There is no
parameter for it, so reverting means editing the template.

`AlbAccessLogBucket` turns on ALB access logs. Empty (the default) = off: the template then states
`access_logs.s3.enabled=false` explicitly, so clearing the parameter on a stack that had logs on
turns them off (an attribute left out of the template keeps its current value). Give it the NAME of an S3 bucket (no `s3://`,
no prefix) in the same region as the stack, and the logs land under `AWSLogs/<account>/`. The
bucket is yours, not the stack's, and the ALB can only write if the bucket policy allows it:
for a region that has an ELB account id, grant `s3:PutObject` on
`arn:aws:s3:::<bucket>/AWSLogs/<account>/*` to that principal, and for regions from 2022 on to
the `logdelivery.elasticloadbalancing.amazonaws.com` service principal (AWS's "Enable access
logs for your Application Load Balancer" page has the exact statements). Without the grant, the
stack update fails when it applies the attribute. Logs hold client IPs and request paths, so
set a lifecycle rule on the bucket. SSE-S3 is the only bucket encryption the ALB can write to.

## Public host and preview subdomains

### `Fqdn` / `HostedZoneId`

`Fqdn` is the public host for the Console/API (ACM cert + Route53 alias), e.g.
`af.example.com`. `HostedZoneId` is the Route53 hosted zone id for its domain; the zone must
be in this account (ACM DNS validation and the alias record are created in it). Both are
required — pass your own domain.

### `PreviewDomain`

Parent domain for the per-start preview subdomains (docs/81), e.g. `pv.example.com`. A
workspace start mints a random slug and its services become reachable at
`https://{slug}-{port}.{PreviewDomain}` — a two-port setup such as 3000 and 8080 opens **each
at its own root**, not under a subpath.

Empty (the default) = the feature is OFF and nothing for it is created; only the existing
path-mode `/preview/{port}` exists.

★ Only one label is available. An ACM wildcard certificate covers a single label, so the port
is folded into the label itself as `{slug}-{port}` (`{port}.{slug}.…` would need `*.*.…`, which
cannot be issued — ADR 0062 decision 2).

⚠️ Use a **sibling of the Console FQDN, not a child** (`pv.example.com` against
`af.example.com`). As a child (`*.af.example.com`), an app running in a preview can write
domain cookies for `.af.example.com`, leaving room to overwrite or fixate the Console's own
cookies (ADR 0062 decision 13).

⚠️ Unless a zone containing this name is `HostedZoneId` (or `PreviewHostedZoneId`), ACM's DNS
validation never finishes and the stack **stalls rather than fails**.

### `PreviewHostedZoneId`

Route53 hosted zone id that contains `PreviewDomain`, when that is NOT the zone the Console
lives in. Empty (the default) = use `HostedZoneId`, which is right whenever `PreviewDomain`
sits inside the Console's own zone.

★ A sibling is what we recommend (above, ADR 0062 decision 13), but when the Console's zone is
itself a delegated subdomain (`af.example.com` is a zone of its own), `pv.example.com` falls
**outside that zone** — making it a sibling then needs a separate zone plus an NS delegation
from the parent, and you pass that zone's id here. Without this parameter the shape we
recommend cannot be expressed in this template at all.

⚠️ The Console side (`Cert` / `DnsRecord`) always stays on `HostedZoneId`; this only affects the
preview certificate's validation and the wildcard A record.

### Preview resources (`PreviewCert`, `PreviewDnsRecord`)

Never touch the existing `Cert`: adding a SAN replaces the certificate, rebuilding the TLS the
Console already serves just to add previews. A listener can pick extra certificates by SNI, so
`PreviewCert` is attached as a second one, and turning previews off is then only a removal
(ADR 0062 decision 4).

One wildcard record covers every workspace and every port. Never write a record per
workspace: that puts an API round trip and a propagation wait on every start and runs into the
record-count quota. Zero issuance cost and zero propagation wait are the one plain win host
mode has, and giving it up leaves only the complexity (ADR 0062 decision 5).

## Control Plane task

### `CpArch`

Which CPU architecture the Control Plane's own Fargate task runs on (docs/log/72). `arm64` =
AWS Graviton: same task sizes, ~20% cheaper per vCPU-hour, and Service Connect works on it
(AWS added Fargate/Graviton support to Service Connect in December 2022). Fargate platform
version 1.4.0 or later is required, which LATEST already is.

⚠️ The prerequisite is the IMAGE, and there is exactly one: the tag in `ImageTag` must carry
an arm64 manifest. Releases publish one only when publish-dist is run with
`control_plane_arm64` — it is off by default, so an ordinary release is amd64-only and
setting this to arm64 against it leaves the service unable to place its task at all. Check
before switching:

```sh
crane manifest <repo>/af-control-plane:<tag> | jq -r '.manifests[].platform'
# or: docker buildx imagetools inspect <repo>/af-control-plane:<tag>
```

⚠️ `ImageTag` is shared by the CP and the workspace image, and their architectures are
decided separately — this parameter for the CP, `Ec2SlotTypes` for the slots. A deployment
can perfectly well run an arm64 CP over x86_64 slots or the reverse; neither reads the
other's architecture.

This defaults to `x86_64` rather than to "unset" on purpose. Fargate assigns X86_64 when
`runtimePlatform` is omitted, so the default changes nothing about a running deployment —
but it is now WRITTEN DOWN. Left implicit, the day the image gains an arm64 manifest is the
day the architecture becomes a property of whatever Fargate happened to pick, and nobody
would see it in the template.

⚠️ **This parameter is spelled `x86_64` / `arm64`, the task definition carries the ECS enum's
`X86_64` / `ARM64`.** The template turns the case, so the value you write and the value you
read back from `describe-task-definition` differ. ECS accepts the lowercase spelling and
stores it verbatim, which is why a deployment whose task definition was registered before the
template turned the case gets **one new revision on its next update** — a rolling deployment
of the Control Plane, not an outage (old and new overlap for about 51 seconds, docs/log/72).
The parameter
itself is not raised to uppercase because every captured `params/30-ingress` holds the
lowercase value, and a stricter `AllowedValues` would reject it on the next update.

### `SsmPrefix`

SSM SecureString path prefix holding the CP secrets, created out of band before deploy (see
[Build on ECS](../../../../guide/operate/aws-ecs/install.md#1-put-the-control-planes-secrets-in-ssm)). Params: `cookie-secret`,
`master-key`, plus `google-client-secret` / `oidc-client-secret` / `github-client-secret`
depending on the IdPs in use.
Optional, each behind its own switch: `github-login-client-secret`, `comfy-api-key`,
`remote-engine-token`, `web-push-vapid-key` ([below](#control-plane-timers-github-sign-in-extras-and-lan--borrowed-engines)).

## Sign-in

### `GoogleClientId`

Google OAuth client id (not secret; the secret comes from SSM). Leave empty to sign in with
the OIDC provider instead.

### `OidcProviderId`

Enable an OIDC IdP (Entra ID / Okta / Keycloak / Auth0 / Cognito / GitLab) under this id —
UPPERCASE, e.g. `ENTRA` (it names the `AF_OIDC_<ID>_*` env). Empty = Google only. Its client
secret must exist at `<SsmPrefix>/oidc-client-secret`. docs/log/61.

### `OidcIssuer`

`AF_OIDC_<ID>_ISSUER`, e.g. `https://login.microsoftonline.com/<tenant-guid>/v2.0`.

★ Pin Entra to your tenant guid — with `/common/` or `/organizations/` every Microsoft
account in the world reaches the login and personal accounts can rewrite their own email, so
the CP refuses to start unless `OidcAllowedTids` is set.

### `OidcClientId` / `OidcLabelJa` / `OidcLabelEn`

`AF_OIDC_<ID>_CLIENT_ID` (not secret; the secret comes from SSM), and the login button
labels in Japanese / English (default is generated from the id).

### `OidcTrust`

`AF_OIDC_<ID>_TRUST` — why this IdP's email may be believed. `issuer` = the issuer is pinned
to one tenant (Entra ID, which never emits `email_verified`). `email_verified` = accept only
when the IdP asserts that claim (Okta / Keycloak / Auth0).

### `OidcAllowedTids`

`AF_OIDC_<ID>_ALLOWED_TIDS` — accepted Entra tenant ids. Required only when the issuer is
the `/common/` or `/organizations/` endpoint.

### `GithubAllowedOrgs`

`AF_GITHUB_ALLOWED_ORGS` — comma-separated GitHub orgs whose ACTIVE members may sign in.
Setting this is what enables the GitHub button; its OAuth App secret must exist at
`<SsmPrefix>/github-client-secret`, and the app needs the redirect URI
`https://<Fqdn>/oauth2/callback`.

★ If the org restricts third-party OAuth apps, an org owner must approve the app or everyone
is rejected. docs/log/61 §61.7.

### `GithubClientId`

`GITHUB_OAUTH_CLIENT_ID` (not secret; the secret comes from SSM). Sign-in only since
docs/log/71 — the Console's GitHub "Connect" button reads the OAuth app the TENANT
registered (Tenant settings → Integrations), not this one.

### `GithubAllowedDomains`

`AF_GITHUB_ALLOWED_DOMAINS` — strongly recommended. GitHub hands us the account's PRIMARY
VERIFIED address, which is a personal one for most people, and a personal address is a
different person here: they get a new empty workspace rather than their own. Empty = the
deployment-wide allowlist.

### `AllowedEmails` / `AllowedDomains`

`AF_OAUTH_ALLOWED_EMAILS` and `AF_OAUTH_ALLOWED_DOMAINS` (comma-separated addresses / email
domains) permitted to sign in. Somebody invited to a tenant in the Admin panel also gets in
without being listed here, so an invite-run deployment can leave both empty. Both empty AND
nobody invited ⇒ every login is denied (fail closed), which is what a fresh stack looks
like — set one to get your first admin in.

### `SuperAdminEmails`

`SUPER_ADMIN_EMAILS` (comma-separated). Read once at task start and treated as the only
source of truth — an account removed from this list also loses the role in the database on
the next start, so a handover completes for somebody who never signs in again. Changing it
needs a service redeploy.

### `AfProvision`

`AF_PROVISION` — what happens to somebody who signs in with no tenant membership yet.
`invite` (the default here) = they land on a "you haven't been invited yet" page until an
admin adds them; `auto` = they are given a membership of the default tenant on the spot, so
`AF_OAUTH_ALLOWED_*` is the only thing between a stranger and a workspace. A tenant's own
`auto_join_domains` is checked BEFORE either.

★ Switching an existing stack to `invite` does NOT affect anyone already working: an
existing membership is consulted first, so this only stops NEW auto-admissions. (The CP's
built-in default is still `auto` — it is this template that starts closed, so a deployment
that never set it keeps its behaviour until you redeploy.)

### `EfsBackup`

The data stack's daily EFS backup state, for the Console's admin warning. Not a setting:
`update.sh` / `standup.sh` write it after reading the data stack (`present` = `Persistence=retain`
with a vault and a plan selecting the file system, `missing` = `retain` without them, `off` =
`Persistence=delete`). It reaches the CP as `AF_EFS_BACKUP`, which warns on `missing` and
only on an ECS runtime. Empty (the default, so existing stacks need no new value) = never
filled or unreadable = no warning. It exists because the CP must learn this without new IAM:
importing a data-stack export would fail the deploy for a data stack older than 0.26.0.

### `AuthMode`

CP auth mode. Only `oauth` (default) = the CP-native login (Google and/or OIDC). `dev` (fixed
identity, NO login) is no longer accepted: this stack always sets an https `PUBLIC_BASE_URL`, and
the CP refuses `AUTH=dev` behind https (#3485). A stack still on `AuthMode=dev` must be updated
with `AuthMode=oauth` (and the OAuth parameters of this template), otherwise the CP does not start.

## Keys at rest

### `CustodianKmsKeyArn`

Empty (the default) = the local key custodian: the per-tenant keys that wrap every workspace's
DEK and the other sealed values are derived from `AF_MASTER_KEY`. A KMS **key** ARN = the kms
custodian (ADR 0005, 2026-10-04 addendum): the CP gets `AF_KEY_CUSTODIAN=kms` and
`AF_KMS_KEY_ID`, and `CpCustodianKmsPolicy` gives its task role `kms:GenerateDataKey` and
`kms:Decrypt` on that key only, and only with the custodian's encryption context
(`af:purpose=agent-fleet-custodian` plus `af:key_ref`). `10-data` with
`CustodianKmsKey=create` makes such a key and outputs its ARN; a key of your own works too, as
long as it is symmetric, in this account, and its policy lets the account's IAM grant use.

An alias ARN is refused by the pattern on purpose: IAM matches a key's calls against the key
ARN, so a grant on an alias would allow nothing.

⚠️ `AF_MASTER_KEY` stays required: values stored before the switch open with it until
`af-cp rewrap-keys` re-seals them, and it still derives the workspace DEKs and the signing keys
after that. Do not clear this parameter again while KMS-sealed values exist; the local
custodian refuses them. The operator's side is `guide/operate/keys/kms.md`, "Put the keys at rest
on AWS KMS".

### `WorkspaceDekRandom`

`off` (the default) or `on`. `on` sets `AF_WORKSPACE_DEK=random` on the CP task: each member's
home gets a random credential-store key sealed by KMS (ADR 0005 addenda, #1646). The CP refuses
that flag unless the custodian is kms ("AF_WORKSPACE_DEK=random needs AF_KEY_CUSTODIAN=kms",
`control-plane/dek.go`), so the template carries a Rule: `on` without `CustodianKmsKeyArn` fails
the stack operation when it runs and rolls it back with the assertion message. It does **not**
refuse at change-set creation: `create-stack` and `execute-change-set` are accepted (exit 0),
and `aws cloudformation deploy --no-execute-changeset` succeeds too; the failure shows up as stack
events. A plain `deploy` (which executes the change set and waits) is expected to exit non-zero
when the stack rolls back, but that was not measured; check the stack status, not only the
accepting call's exit code. The env var is also gated by the same condition on its own, so
the flag without a key is inert at the template level: no `AF_WORKSPACE_DEK` is set and the CP
could not crash-loop on it even without the Rule. Clearing `CustodianKmsKeyArn` is the normal
switch back to the local custodian. `deploy/local/cfn-workspace-dek-test.py` holds both.

Measured 2026-10-11 on throwaway stacks in a sandbox account (deleted afterwards):

- `create-stack` with `on` and an empty ARN returned exit 0; the stack went `CREATE_IN_PROGRESS`
  -> `ROLLBACK_IN_PROGRESS` -> `ROLLBACK_COMPLETE`, reason "Parameter validation failed:
  assertion error: WorkspaceDekRandom=on needs CustodianKmsKeyArn (AF_KEY_CUSTODIAN=kms)."
- `aws cloudformation deploy --no-execute-changeset` with `on` and an empty ARN exited 0
  ("Changeset created successfully"), and the change set carried `on` and `""`. Executing it
  exited 0, then the stack ran `UPDATE_IN_PROGRESS` -> `UPDATE_ROLLBACK_IN_PROGRESS` (same
  assertion text) -> `UPDATE_ROLLBACK_COMPLETE`, parameters back to their old values.
- A direct `update-stack` on a stack whose resources do not depend on the parameters answered
  "No updates are to be performed" and never evaluated the Rule. On `30-ingress` the task
  definition does change, so it behaves like the change-set case.

Before turning it on: kept homes keep the derived key until their first start with the flag;
turning it off only stops keys for new homes (homes that have one keep using it, no
reconnecting), while going back to a CP that does not know the home's key, or losing `home_dek`,
can need credentials reconnected (see `guide/operate/keys/home-keys.md#troubleshooting`); unmigrated homes and old snapshots are not shredded (#1956). The
per-workspace SSM parameter `secret-key-next` (deleted best-effort by the next start after confirm, or by Destroy) is under `/af-ws/*`: the CP role's
`SsmWorkspaceParams` (20-platform: Put/Get/Delete) and the workspace execution role's `ssm-read`
(GetParameters) already cover it, so no IAM statement was added. Operator view:
`guide/operate/keys/home-keys.md`, "Give each home its own key".

### Control Plane data root (`CpDataFileSystem`)

`WS_DATA` holds the internal git provider's bare repositories and LFS objects, the only copy of
what members push there, so it cannot be the task's own disk: every replacement emptied it while
the repositories' rows stayed in RDS (#4089). 10-data declares a file system for it alone, and
30-ingress mounts it at `/var/lib/af-cp` (`WS_DATA`) and sets `AF_DATA_DURABLE_REQUIRED=1`.

Not an access point on the shared `FileSystem`: its policy admits any client that names an access
point and its mount targets take NFS from the workspace SG, so a workspace task that learned the
id could mount every tenant's repositories. Here the mount targets take NFS only from `CpSg`, and
the file-system policy holds only Denies (no access point, no TLS, not through a mount target).
With a policy present EFS needs an Allow, so an anonymous client is refused and the only Allow is
the CP task role's identity grant (`CpDataEfsMount`), bound to the one access point. The role is
not named in the policy because 20-platform creates it after 10-data. The access point presents
uid/gid 0: the CP runs as root and git refuses a repository another uid owns, hence
`ClientRootAccess`.

The default deployment configuration overlaps the old and new CP task for a moment, so two tasks
share the repositories then. git's lock files hold on NFSv4.1, and gc and the fsck backfill take
their own.

**Upgrade order: 10-data, then 30-ingress.** `update.sh` stops before touching anything when the
data stack lacks the `CpDataEfsId` output. Rolling 10-data back removes the exports 30-ingress
imports, so roll 30-ingress back first. The first upgrade replaces the task whose disk holds every
repository created or pushed since it started: copy those out before it, then clear the orphaned
rows and push them back (`guide/operate/aws-ecs/upgrade.md`, "The Control Plane's data root").
Restoring from a recovery point needs its own path (`backup.md`, "Restore the Control Plane's
repositories"): the members' root-mount restore cannot reach this file system, and a restored
repository goes back only by a push through the CP, never a file copy, so the LFS ledger is written.

### Home task (volume root)

The file system ROOT, as uid 0, not the member's access point. A task definition's volumes
cannot be overridden per RunTask, so one declared here cannot name a member's access point, and
registering one per run would put RegisterTaskDefinition on this path and leave the RunTask
grant below fencing nothing. The access point would also be too little: it pins uid 1000, which
cannot remove the read-only trees toolchains leave (Go's module cache is 0555), and Destroy has
to remove the access point's own root directory. The confinement is in the command instead: it
refuses a membership id that is not one path element, refuses unless /mnt/efs is a mount, and
only ever removes under /home/<id> and /claude-config/<id>.

The mount is IAM-authorized under 10-data's HomeOpsEfsRole, the one principal the file-system
policy lets mount without an access point (every other mount needs TLS and an access point). A
task role and an `AuthorizationConfig: IAM: ENABLED` volume are the whole of it; the CP's
only addition is iam:PassRole on that role, to ecs-tasks, in the grant below.

**Upgrade order: 10-data, then 30-ingress.** `update.sh` does not deploy 10-data, so update the
data stack from the release's `cfn/10-data.yaml` with its current parameters first, then run
`update.sh` at once; `update.sh` stops before touching anything when the data stack lacks the
`HomeOpsEfsRoleArn` output. Between the two, the old home task (no IAM, no access point) is
refused, so Recreate, Clean home and Destroy fail; running workspaces, Start and Stop are
unaffected (they mount with an access point and TLS). A failed home operation leaves its marker
in place and is run again by the CP's reconciler or by retrying once 30-ingress has moved.
Rolling 10-data back removes the policy and the export, so roll 30-ingress back first.
A file-system policy applied by hand is replaced by the template's on the 10-data update.

### EFS: who may reach the mount targets

The file-system policy cannot bind a member to their own access points: the workspace task role
is shared, and EFS enforces only `aws:SecureTransport`, `aws:SourceIp`,
`elasticfilesystem:AccessPointArn` and `elasticfilesystem:AccessedViaMountTarget` for NFS
clients, so no tag or principal condition can tell two members apart. A task role per membership
would (IAM authorization with a condition on the member's access point ARNs), and was not
adopted: the CP task role would gain `iam:CreateRole` / `iam:PutRolePolicy` / `iam:DeleteRole`,
and the account's role quota (1,000, 10,000 at most) would become a ceiling on members.

On `ecs-ec2` the security groups do it instead. The CP mounts the member's access points on the
slot over SSM (`/af-efs/<membership>/<access point>`, TLS, `nosuid,nodev`) and the task
definition binds those directories; ECS-managed EFS volumes would be mounted through the task's
ENI. Three rules on 10-data's `EfsSg` decide who can open an NFS connection:

| Source | Declared in | For |
|---|---|---|
| `HomeOpsSg` | 10-data, always | the home task (30-ingress passes the group as `AF_ECS_HOME_OPS_SECURITY_GROUP`) |
| `SlotSg` | 40-ec2-pool, `SlotEfsIngress` | the slots; a rule rather than a second group on the launch template, so running slots get it |
| the workspace group | 10-data, only under `EfsWorkspaceIngress=allow` (default) | Fargate tasks, and ecs-ec2 tasks started before the slots mounted |

`EfsWorkspaceIngress=deny` is what closes the gap, and it is the operator's step: only they know
when the last workspace started before the upgrade has been restarted. `WsRuntime=ecs` must keep
`allow`, because Fargate mounts through the task's ENI; there a task that learns another member's
access point ID can still mount it.

A slot that cannot mount (no rule, wrong `DataStackName` on the pool stack) fails the Start with
the script's message in the CP log and is not quarantined: the cause is the deployment's, and a
quarantine would cost one slot per Start. Mounts are taken off when the slot is released;
a mount left behind by a failed unmount is reachable only by root on the slot.

**Upgrade order: 10-data, then `update.sh`**, as for the home task above: `update.sh` stops
before touching anything when the data stack lacks `HomeOpsSgId` or `EfsSgId`, then deploys
40-ec2-pool (naming this deployment's data stack) before the CP moves. Verified offline by
`deploy/local/cfn-efs-policy-test.py`; the slot-side mount has not been run on a real pool yet.

### Home task grant

The CP's grant for the home task: it lives in this stack because only this stack can name the
family. RunTask is fenced to that family (any revision: a stack update deregisters the old one,
and the CP runs the family by name) in this deployment's cluster. The execution role needs no new
PassRole (PassTaskRoles in 20-platform already lets the CP pass it to ecs-tasks); the task role,
10-data's HomeOpsEfsRole, is passed by its own statement here: that role only, to ecs-tasks only.
ListTasks and DescribeTasks are EcsDrive's, unscoped there already. The
task's cost tags (af-membership, af-role, af-tenant) are authorized as ecs:TagResource on the new
task: only as part of a RunTask (ecs:CreateAction), so no task that exists can be retagged, only
in this cluster, and only the keys EcsTagServiceOnCreate (20-platform) allows on a workspace
service. `deploy/local/cfn-cp-ec2-scope-test.py` holds the allowed calls and the denied ones.

### `MasterKeyKmsKeyArn` (20-platform): a customer-managed key for `/af-cp/master-key`

Empty (the default) = today's behaviour: the SecureString is encrypted with the AWS-managed
`aws/ssm` key and the template grants no `kms:*` anywhere. A KMS **key** ARN (symmetric, this
account and region; an alias or wildcard is refused by the pattern, because IAM matches a key's
calls against the key ARN only) adds one statement to `ExecRole`'s `ssm-read` policy:
`kms:Decrypt` on exactly that key, `kms:ViaService = ssm.<region>.amazonaws.com`, and
`kms:EncryptionContext:PARAMETER_ARN` = the `/af-cp/master-key` parameter ARN.

- **Only `ExecRole`.** The `AF_MASTER_KEY` secret is injected by ECS at task start, as the
  execution role; the CP task role (`CpTaskRole`) never reads the parameter and gets nothing.
  `WsExecRole` stays without any `/af-cp` or kms access.
- **Only the master key.** The context pins the grant to that one parameter; `cookie-secret` and
  the client secrets stay on `aws/ssm` (a CMK for them is a template edit, not a parameter).
- **Default `SsmPrefix` only.** The grant names `/af-cp/master-key`, like `ExecRole`'s own
  `/af-cp/*` read; a deployment with another `SsmPrefix` is not supported.
- **Standard partition only** (`arn:aws:`): the rest of the template assumes it.
- **In place.** The parameter changes one inline policy; no role is replaced, no export moves.
- Setting it does not touch the parameter: the existing value, still under `aws/ssm`, keeps
  working. Clearing it while the parameter is still under the CMK makes the next CP task fail to
  start (`ResourceInitializationError`: cannot retrieve the secret).

Operator steps, in this order so the CP never loses access:

1. Create a symmetric key in the deployment's account and region. Its key policy must let the
   account's IAM grant use (the default "Enable IAM policies" root statement) **or** name
   `af-<20-platform stack>-exec` (the `ExecRole`) with `kms:Decrypt`. Whoever runs step 3 also
   needs `kms:Encrypt` (and `kms:GenerateDataKey`) on it; whoever runs `standup.sh` to check the
   length needs `kms:Decrypt`.
2. Deploy 20-platform with `MasterKeyKmsKeyArn=<key ARN>` on the running stack. `update.sh` does
   **not** read the captured parameter file for 20-platform and `deploy` keeps the previous
   value of any parameter it is not given, so editing the capture and running `update.sh` does
   nothing (silently). Run it explicitly, then check the policy:
   `aws cloudformation deploy --stack-name <20-platform stack> --template-file deploy/aws/ecs/cfn/20-platform.yaml --capabilities CAPABILITY_NAMED_IAM --parameter-overrides MasterKeyKmsKeyArn=<key ARN>`
   (other parameters keep their values; `update.sh` passes `EgressArchiveBucket` itself, so keep
   it as is). Confirm with `aws iam get-role-policy --role-name af-<20-platform stack>-exec --policy-name ssm-read`
   that a `kms:Decrypt` statement is there before step 3. The captured file plus `standup.sh`
   is the rebuild path: put the value in the capture for the next stand-up.
3. Re-encrypt the value under the new key, keeping the value:
   `aws ssm put-parameter --type SecureString --overwrite --name /af-cp/master-key --key-id <key ARN> --value "$(aws ssm get-parameter --with-decryption --name /af-cp/master-key --query Parameter.Value --output text)"`
   (a fresh deployment just runs the README's `put-parameter` with `--key-id` and no `--overwrite`).
   Never generate a new value: everything sealed under the old one stops opening
   ([Put the keys at rest on AWS KMS](../../../../guide/operate/keys/kms.md)).
4. Start a new CP task (a new deployment) and check it reaches RUNNING. A running task already
   holds the value; only a start decrypts.

Back out in the reverse order: re-put the parameter without `--key-id` (the default `aws/ssm`),
check a new CP task starts, and only then clear the parameter, with the same explicit
`deploy ... --parameter-overrides MasterKeyKmsKeyArn=` (empty) command as step 2. Not verified on a live deployment
(#3470): the encryption-context name and the grant come from the SSM documentation and the
offline test `deploy/local/cfn-exec-role-split-test.py`. If a task start is `AccessDenied` on
`kms:Decrypt`, the first suspect is the `PARAMETER_ARN` condition.

## MCP (`/mcp`) and MCP OAuth

### `McpEnabled` / `McpOAuth` / `McpOAuthTrustedHosts`

All three are off / empty by default and emit **no** environment entry when off, so a stack
that predates them gains parameters and nothing else: the CP task keeps serving no `/mcp`.

| Parameter | Values | CP variable it sets |
|---|---|---|
| `McpEnabled` | `off` (default), `on` | `AF_MCP_ENABLED=true` (the CP accepts exactly `true`) |
| `McpOAuth` | `off` (default), `on` | `AF_MCP_OAUTH=1` (the CP accepts exactly `1`) |
| `McpOAuthTrustedHosts` | empty (default) or a comma list of host names | `AF_MCP_OAUTH_TRUSTED_HOSTS` |

`McpOAuth=on` needs `McpEnabled=on`: the CP serves the OAuth endpoints only when
`AF_MCP_ENABLED=true`, `AF_MCP_OAUTH=1` and an `https` `PUBLIC_BASE_URL` all hold, and a Rule
fails the stack operation for `McpOAuth=on` without `McpEnabled=on` rather than leaving every
OAuth path answering 404. `PUBLIC_BASE_URL` here is always `https://<Fqdn>`.

`McpOAuthTrustedHosts` empty = the CP's built-in list (`claude.ai,claude.com,chatgpt.com`).
A super admin can override the list at runtime in the Admin modal (Deployment > MCP sign-in
hosts); the saved list wins and this parameter is the fallback while nothing is saved. `none`
leaves loopback clients only. Operator view: `guide/operate/secure/mcp.md#sign-remote-mcp-clients-in-with-oauth`.

Turning it on (`update.sh` overrides only `ImageTag` and the facts it reads from the other
stacks, so it is not the way to set these):

```
aws cloudformation deploy --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
  --capabilities CAPABILITY_NAMED_IAM --parameter-overrides McpEnabled=on McpOAuth=on
```

Parameters not named in `--parameter-overrides` keep the stack's previous value, so nothing
else moves. Unknown or new parameters on `update.sh`'s own run get the template default (off).

## Workspace SSH

### `Ssh`

| Parameter | Values | CP variable it sets |
|---|---|---|
| `Ssh` | `off` (default), `on` | `AF_SSH=1` (the CP accepts exactly `1`) |

`off` emits no environment entry, so a stack that predates the parameter gains a parameter and
nothing else. `on` adds exactly `AF_SSH=1` to the CP task and changes nothing else. It turns on the
operator side of Workspace SSH (ADR 0152): the sign-in and approval pages, device registration and
the relay. It does **not** open SSH for anybody by itself: each tenant must also opt in with its own
switch in the Console, and until then no member of that tenant can connect.

There is no Rule that refuses `Ssh=on`. The CP serves no SSH route unless `PUBLIC_BASE_URL` is
`https`, and in this stack it is always `https://<Fqdn>` (the ALB listener and its certificate are
part of the same template), so the condition a Rule would check always holds. On a stack where it
did not, the CP would serve no SSH route and log why.

The Workspace side needs nothing: the CP sets `AF_WS_SSH` and `AF_WS_INCARNATION` on each Workspace
runtime itself, and `AF_WS_SSHD` / `AF_WS_SSH_DIR` are Agent defaults. Do not add them anywhere.

```
aws cloudformation deploy --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
  --capabilities CAPABILITY_NAMED_IAM --parameter-overrides Ssh=on
```

Parameters not named in `--parameter-overrides` keep the stack's previous value.

### `SshHelperMin` / `SshHelperLatest`

| Parameter | Values | CP variable it sets |
|---|---|---|
| `SshHelperMin` | empty (default) or a semantic version such as `1.4.0` | `AF_SSH_HELPER_MIN` |
| `SshHelperLatest` | empty (default) or a semantic version such as `1.4.0` | `AF_SSH_HELPER_LATEST` |

Both are optional. Empty emits **no** environment entry, so a stack that predates them gains two
parameters and nothing else; a set value reaches the CP verbatim and changes nothing else. Neither
needs `Ssh=on` to be accepted, and neither does anything while `Ssh` is `off` (the CP serves no
SSH route then).

- **`SshHelperMin` is normally empty.** Empty refuses nothing. A value makes the CP answer every
  helper below it with `426 helper_too_old` before anything else happens, which cuts off each member
  who has not run `af-ssh-helper update`. Raise it only for a vulnerability in older helpers or when
  an old wire format is dropped, after announcing it to members and while `update` works for them. It
  is **not** tied to the Control Plane version: a new `ImageTag` never calls for a new minimum, and
  the stack does not set one for you. It is a way to make members update, not a security boundary
  (a client can report any version).
- **`SshHelperLatest` is advisory.** The CP sends it as a hint header on every helper answer and the
  helper prints a one-line "update available" message from its commands. It never refuses anything.

The pattern: `AllowedPattern` is the CP's own strict semantic-version expression
(`control-plane/internal/sshsrv/helper.go`, `sshSemverRE`) with the empty string allowed, so `1.4.0`,
`1.4.0-rc.1` and `1.4.0+build.5` pass and `v1.4.0`, `1.4`, `01.4.0` and a value with a space do not.
CloudFormation refuses the stack operation for a value that fails it. That is the point: the CP
itself logs a warning and **ignores** a value that is not a semantic version (no minimum is
enforced, nothing is announced), so without the pattern a typo would be accepted by the stack and
then do nothing. The test `deploy/local/cfn-ssh-env-test.py` fails when the pattern drifts from the
Go expression.

The pattern checks syntax and is stricter than the CP in one place and looser in another. The CP
trims spaces around a value; the pattern refuses them (so on the other targets, where nothing checks,
a valid value with spaces takes effect without a warning, and here it never gets that far). The CP
also accepts only a major, minor and patch that each fit in an unsigned 64-bit integer, and the
pattern does not count digits: a number that does not fit passes the stack and the CP then logs a warning and ignores
that one variable. Either way a bad value affects its own variable only.

What the pattern cannot catch: a well-formed but wrong value. A `SshHelperMin` above the newest
published helper refuses every member, and a `SshHelperMin` above `SshHelperLatest` is not checked
either. Read the version off the helper release before setting it.

```
aws cloudformation deploy --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
  --capabilities CAPABILITY_NAMED_IAM --parameter-overrides SshHelperLatest=1.4.0
```

To drop a value again, deploy with the parameter set back to empty (`SshHelperMin=`); the entry
disappears from the task. `deploy/aws/ec2-single/cfn.yaml` has no pass-through for Control Plane
settings, so there the two variables go into the instance's `.env` like `AF_SSH`.

### `McpCatalog`

| Parameter | Values | CP variable it sets |
|---|---|---|
| `McpCatalog` | `on` (default), `off` | `off`: `AF_MCP_CATALOG=off`. `on` emits nothing, and the CP's catalog is on by default |

The CP's MCP catalog (ADR 0150) reads `registry.modelcontextprotocol.io` and `mcporigin.dev` over
HTTPS. A deployment whose CP may not reach them turns it off in the update that brings the
version, so no CP with the catalog on ever runs:

```
VERSION=<v> ./update.sh --profile <p> --region <r> --mcp-catalog off
```

`--mcp-catalog` adds `McpCatalog=<value>` to the same `30-ingress` deploy as `ImageTag`; later
`update.sh` runs leave it out, so the stack keeps it. The AWS CloudShell command
(`install-ecs.sh`) passes it for `AF_INSTALL_MCP_CATALOG=on|off`, and writes it to
`params/30-ingress` on a first build from answers. A parameter directory sets `McpCatalog=off`
in its `params/30-ingress`. Operator view:
`guide/operate/secure/mcp.md#the-mcp-catalog`.

### `McpCatalogFeatured`

| Parameter | Values | CP variable it sets |
|---|---|---|
| `McpCatalogFeatured` | `on` (default), `off` | `off`: `AF_MCP_CATALOG_FEATURED=off`. `on` emits nothing, and the featured list is on by default |

The featured list's own switch (ADR 0150 decision 4). Off, the CP does not fetch mcporigin's
shortlist (`mcporigin.dev/v0/shortlist.json`), does not read ahead the Registry versions it lists,
and applies nothing automatically; members see no featured list, and the rest of the catalog
keeps working. `McpCatalog=off` wins over it. Set it with
`update.sh --mcp-catalog-featured off`, in the same `30-ingress` deploy as `ImageTag`; later
`update.sh` runs leave it out, so the stack keeps it.

Template-size note: the template may exceed the 51,200-byte inline limit (it then goes
through S3, see the README); `deploy/local/cfn-cp-settings-env-test.py` fails above 64 KiB.
Keep prose here rather than in the template all the same. Write new
parameters in block style (`Default:` on its own line): `standup.sh`'s preflight reads
required parameters line by line and reports every flow-style one as missing.

## Provided routes

### `ProvidedRoutes`

Off by default, and off adds nothing: no environment entry, port mapping, Service Connect
entry, security-group rule, role or output, so an existing stack is unchanged. `on` is the
acceptance switch of ADR 0129 phase Q1 (Bedrock the deployment pays for, within budgets its
administrators set). It does four things.

- **The switch.** `AF_PROVIDED_ROUTES=1` (the CP accepts exactly `1`) and
  `AF_PROVIDED_ROUTE_DEADLINE=15m`, the upstream deadline that the timeouts below are held to.
  The CP's log says `provided routes: on (AF_PROVIDED_ROUTES=1)` once it takes effect.
- **The route role**, `DeploymentRouteRole`. It allows `bedrock:InvokeModel`,
  `bedrock:InvokeModelWithResponseStream` and `bedrock:GetInferenceProfile` and nothing else;
  the CP narrows every assumed session further, to the registered model list. It trusts only
  the CP task role, for `sts:AssumeRole` with `sts:TagSession`. An assume without the
  `af-membership` session tag, or with a tag other than `af-membership` / `af-tenant`, is
  refused, so every call is billed to a principal carrying the member's tags (ADR 0129 D5).
  `CpAssumeRoutePolicy` gives the CP task role those two actions on this role alone. The
  output `DeploymentRouteRoleArn` is the `role_arn` a super_admin registers:

  ```
  PUT /api/admin/provided-routes/deployment
  {"role_arn": "<DeploymentRouteRoleArn>", "region": "us-east-1", "models": ["us.anthropic.claude-opus-5-5"]}
  ```

  **Budgets are held to reservations.** A call is admitted only when its whole reservation
  fits under the member's budget and the tenant's ceiling (ADR 0129 D4). The reservation is the
  model's whole context window at its dearest input rate, plus the requested output cap at its
  dearest output rate. On a 200,000-token Haiku 4.5 that is $0.44 with a one-token cap and $0.62
  for the 32,000 tokens Claude Code asks for. So a $0.50 budget admits nothing claude sends.
  - The policy, member and grant PUTs refuse an amount above zero that no call of any listed
    model can fit under.
  - They save one that only small calls fit under, and answer it with `warnings`.
  - `GET /api/admin/tenants/{slug}/provided-routes/deployment` lists each model's reservation
    (`reservations`, `floor_micro`) to size budgets by.
  - Zero is always accepted and means no use.

  The stack grants the IAM only. The deployment source itself (Region, model list) is the
  super_admin's, and the grants and budgets per tenant are set over REST
  (`/api/admin/tenants/{slug}/provided-routes/deployment/...`). Until a tenant is granted with
  a ceiling and its members have a budget, nobody can use the route.
- **The internal CP path.** ADR 0129 D2 offers a provided route only when every hop between the
  Agent and the CP idles out later than the CP's upstream deadline. The public path does not
  meet that: the ALB idles out at 60 s and the NAT gateway at 350 s. With `on`:
  - the CP serves its workspace listener (`AF_CP_INTERNAL_LISTEN=0.0.0.0:8098`) as a Service
    Connect server `af-cp-internal:8098`, with `IdleTimeoutSeconds: 960` and
    `PerRequestTimeoutSeconds: 0` (none);
  - every Workspace started from then on gets `AF_CP_INTERNAL_URL=http://af-cp-internal:8098`.
    The Workspace services are already Service Connect clients of the namespace (for the CP's
    calls to their Agent), so no change to their task definitions is needed;
  - `CpInternalFromWs` admits the workspace security group to 8098 on the CP's.

  `AF_CP_INTERNAL_URL` moves every Agent → CP call onto that path, not only the model calls
  (ADR 0106 decision 8): the workspace listener serves only the token-authenticated routes the
  Agent calls (`control-plane/workspace_listener.go`). The hops were reasoned about from the
  template and the AWS documentation, not measured: Agent → its Service Connect proxy → the
  CP's proxy → the CP. Only the ECS sandbox gate verifies them: a stand-in that stays silent
  until just before the deadline must complete.
- **Running Workspaces** keep the environment they started with: Stop → Start each one after
  turning it on (a Workspace started before has neither the gate nor the issuing token, and its
  creates on the route fail at the Agent until then).

```
aws cloudformation deploy --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
  --capabilities CAPABILITY_NAMED_IAM --parameter-overrides ProvidedRoutes=on
```

`deploy/local/cfn-provided-routes-test.py` checks all of the above offline. The CP needs an
AWS identity from its environment for this (the task role here). `ec2-single` has none and does
not offer provided routes (`guide/operate/aws-ec2-single.md`, "Protect the instance metadata").

### `ModelRouteCeiling`

Empty by default, and empty adds nothing: no environment entry, so an existing stack is
unchanged. A value becomes `AF_MODEL_ROUTE_CEILING`, the operator's credential ceiling (ADR 0138
D9): the outermost layer of the policy on which model routes members may use. Administrators can
only narrow it from the Console, never widen it. The value is `key=value` pairs separated by `;`,
with list values separated by `,`:

| Key | Value |
|---|---|
| `classes` | credential classes allowed (`member-key,provided`), or every class but those listed, each prefixed with `-` (`-subscription`) |
| `destinations` | destinations allowed (`aws-bedrock`), or every one but those listed with `-` (`-opencode.ai`) |
| `except` | route ids allowed although the classes or destinations above would not (`copilot-login`) |
| `deny` | route ids forbidden although they would be allowed |
| `endpoints` | host patterns that may be approved as self-hosted endpoints at all: an exact host (an IP literal counts as one) or `*.suffix`, no port (`*.corp.example,10.0.0.5`). Unset under a `destinations` restriction, none may be. A tenant_admin approves exact hosts inside what is left; an approved endpoint is the destination `self-hosted` |

For example, `classes=-subscription;destinations=-opencode.ai` is "No subscriptions", and
`destinations=aws-bedrock` is "Bedrock only". An unparsable value, an unknown class,
destination or route id, a per-connection route (`member-llamacpp`, `custom-api`) in
`except`, or an endpoint pattern that is malformed, covers a public suffix (`*.com`) or a vendor's
hosts (`*.openai.com`) stops the Control Plane at start instead of reading as "allow all": a failed
deployment rolls back rather than running unrestricted. The ceiling is shown read-only to
super_admins, with its source.

### `SessionTtl` / `CookiePurposeKeys` / `GithubAllowedEmails` / `KmsDataKeyCacheTtl`

Pass-throughs for CP variables the operator guide calls configurable and that had no ECS
route. All four default to empty, and the CP treats an empty value as unset (`envx.DurationOr`,
`envx.EmailSet`, `kmsCacheTTL`). `CookiePurposeKeys` is the exception to "behaves as before": unset now means on.

| Parameter | CP variable | Empty means |
|---|---|---|
| `SessionTtl` | `AF_SESSION_TTL`, a Go duration (`72h`), how long the signed sign-in cookie stays valid | 168h |
| `CookiePurposeKeys` | `AF_COOKIE_PURPOSE_KEYS`, `0` opts out of signing the session / sign-in state / preview cookies with one key per purpose, for one release. Update every task to 0.42.0 or later before this release; see `guide/operate/secure/deployment-keys.md#per-purpose-cookie-keys` | on (one key per purpose) |
| `GithubAllowedEmails` | `AF_GITHUB_ALLOWED_EMAILS`, comma list admitted by GitHub sign-in besides the org / domain lists | nobody by email |
| `KmsDataKeyCacheTtl` | `AF_KMS_DATA_KEY_CACHE_TTL`, a Go duration, `0s` = no cache (kms custodian only) | 5m |

`GithubAllowedEmails` only matters while GitHub sign-in is on, which the template decides by
`GithubAllowedOrgs`.

## Control Plane timers, GitHub sign-in extras and LAN / borrowed engines

### Timers

| Parameter | CP variable | Empty means |
|---|---|---|
| `SessionIdleTimeout` | `AF_SESSION_IDLE_TIMEOUT`: idle time before a session is stopped | 1h |
| `InteractionIdleTimeout` | `AF_INTERACTION_IDLE_TIMEOUT`: the same while the session waits on a human decision | the session timeout |
| `WsIdleTimeout` | `AF_WS_IDLE_TIMEOUT`: idle time before a Workspace is stopped | 2h |
| `PresenceIdleTimeout` | `AF_PRESENCE_IDLE_TIMEOUT`: how long a terminal with no keystrokes still counts as presence | 30m |
| `BackgroundHoldMax` | `AF_BACKGROUND_HOLD_MAX`: upper bound on background work holding a Workspace awake | 2h |
| `WorkspaceStartDeadline` | `AF_WORKSPACE_START_DEADLINE`: a start with no task running longer than this is stopped | 30m |
| `UsageSampleInterval` | `AF_USAGE_SAMPLE_INTERVAL`: the usage sampler (also runs the start deadline) | 5m |
| `AgentSilentStopAfter` | `AF_AGENT_SILENT_STOP_AFTER`: stop a Workspace whose Agent stays flagged Not responding this long (minimum `10m`) | off |

Go durations (`90m`). `0` turns a timer off where the CP reads it with `intervalOff` (the first
seven; `AgentSilentStopAfter` is off when empty or `0`);
an unparseable value falls back to the default, so a typo does not stop the task. The idle timers
only matter while the reaper runs (`AF_IDLE_SWEEP_INTERVAL`, not exposed). Behaviour:
`guide/operate/run/idle-stop.md`; defaults: `guide/ref/limits.md`.

`AgentSilentStopAfter` is the only one of these that is off by default. `update.sh` does not set
it, so turn it on (or change it) with
`aws cloudformation deploy … --parameter-overrides AgentSilentStopAfter=30m`; the next `update.sh`
keeps the value. To turn it off, deploy `AgentSilentStopAfter=0` (the CP reads `0` as off). Do not
pass an empty override: `deploy --parameter-overrides AgentSilentStopAfter=` did not clear a value on a
live stack; to return to empty use `clear-params.sh` ([Clear a parameter](../../../../guide/operate/aws-ecs/upgrade.md#clear-a-parameter)). It needs `AF_AGENT_SILENT_AFTER`
(default `3m`, not exposed as a parameter) to be on; see
`guide/operate/run/idle-stop.md#stop-a-silent-agent-automatically`.

### Claude telemetry gate variables

| Parameter | CP variable | Empty means |
|---|---|---|
| `ClaudeKeepTelemetryGates` | `AF_WS_CLAUDE_KEEP_TELEMETRY_GATES`: `1` keeps `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` and `DISABLE_TELEMETRY` set for claude sessions (no MCP skills, no Remote Control in claude) | off: claude starts without them |

Set it on the ingress stack **before** the update that ships the new default: `update.sh` introduces a new parameter
empty. The steps (deploy the new template at the live `ImageTag` with `ClaudeKeepTelemetryGates=1`, then run
`update.sh`) are in `guide/operate/aws-ecs/options.md`, "Keep Claude's telemetry gates through an update". A later deploy that omits the override keeps the stack's current value. It reaches Workspaces at their
next Start. Only the exact value `1` counts. See `guide/operate/secure/controls.md`.

### GitHub sign-in extras

`GithubLoginClientId` (`AF_GITHUB_LOGIN_CLIENT_ID`) and the switch `GithubLoginSecret=on`
(`AF_GITHUB_LOGIN_CLIENT_SECRET`, SSM `<SsmPrefix>/github-login-client-secret`) are a second OAuth
App used only for signing in. Set both: the CP disables GitHub login without both halves. With the
id set and the switch off, the CP falls back to `GITHUB_OAUTH_CLIENT_SECRET`
(`github-client-secret`, wired by `GithubAllowedOrgs`). With the switch **on**, the dedicated App is
the only one used: `github-client-secret` is then NOT injected (and `standup.sh` does not require
it), so a stack with only `github-login-client-secret` in SSM starts. `GithubLabelJa` / `GithubLabelEn` rename the
button (CP defaults: "GitHub でサインイン" / "Sign in with GitHub"; any value you pass is your input,
the template itself stays ASCII). `GithubMembershipTtl` (default 10m) is how long a positive org-membership
answer is cached and `GithubMembershipGrace` (default 1h) how long a stale one is still honoured when
GitHub cannot be reached.

### LAN and borrowed engines

`LlmUrl` (`AF_LLM_URL`), `ComfyUrl` (`AF_COMFY_URL`) and `RemoteEngineUrl` (`AF_REMOTE_ENGINE_URL`)
point the CP at engines somebody else runs; `RemoteEngineKeys` (`AF_REMOTE_ENGINE_KEYS`) is a comma
list of the roles to borrow (empty = every role the far deployment offers). **Reachability:** the CP
task runs in the stack's private subnets, so a LAN address works only when the VPC has a route and a
security-group path to it (VPN, peering, Transit Gateway); nothing here creates one. The engines of
`60-engines` are wired by `EnginesSsmParam` and need none of this.

Secrets have their own switch each and are NEVER derived from the URL beside them:

| Switch (default `off`) | CP variable | SSM SecureString read when `on` |
|---|---|---|
| `GithubLoginSecret` | `AF_GITHUB_LOGIN_CLIENT_SECRET` | `<SsmPrefix>/github-login-client-secret` |
| `ComfyApiKey` | `AF_COMFY_API_KEY` | `<SsmPrefix>/comfy-api-key` |
| `RemoteEngineToken` | `AF_REMOTE_ENGINE_TOKEN` | `<SsmPrefix>/remote-engine-token` |

A ComfyUI URL without a key is a valid setup (the key is only for a reverse proxy in front of it).
The CP borrows nothing (it logs the mismatch at boot) with only one of URL and token, so set `RemoteEngineUrl` and
`RemoteEngineToken=on` together. The switch is explicit because a `Secrets` entry whose parameter
does not exist stops the task from starting: create the parameter first
(`aws ssm put-parameter --type SecureString --name <SsmPrefix>/comfy-api-key --value …`), then turn
the switch on.

**IAM.** No change. The execution role (`20-platform`, `ExecRole`, policy `ssm-read`) already
grants `ssm:GetParameters` on `/af-cp/*` and `/af-ws/*`, with the AWS-managed `aws/ssm` key (no KMS
grant). With the default `SsmPrefix=/af-cp` the three names above fall under it, which
`cfn-cp-settings-env-test.py` checks. **A non-default `SsmPrefix` outside `/af-cp/` and `/af-ws/`
is not covered, and that was already true for `cookie-secret` and `master-key`:** widen the
execution role's `ssm-read` policy to your prefix (least privilege: the prefix, not `*`).

### Web Push

`WebPush=on` switches the CP's Web Push on (`guide/operate/run/web-push.md`, section "On ECS").
`off` (the default) adds none of the entries below, so the CP keeps Web Push off.

| Parameter | CP variable | Notes |
|---|---|---|
| `WebPush` (`off` / `on`) | `AF_WEB_PUSH=true`, and `AF_WEB_PUSH_VAPID_PRIVATE_KEY` from the SSM SecureString `<SsmPrefix>/web-push-vapid-key` | The switch. Create the parameter first: a `Secrets` entry for a missing one stops the task, and `standup.sh` refuses to run without it |
| `WebPushSubject` | `AF_WEB_PUSH_SUBJECT` | `mailto:you@example.com` or an `https://` URL. Required with `WebPush=on`: a Rule refuses an empty value, and `standup.sh` checks the format (`mailto:` with one plain address, or `https:` with a host and an optional numeric port) and refuses anything else; the CP has the last word and leaves Web Push off, with a log warning, for a value it rejects |
| `WebPushEndpointHosts` | `AF_WEB_PUSH_ENDPOINT_HOSTS` | Optional, comma list of extra push-service hosts. Empty = the CP's built-in list |
| `NotificationDrainInterval` | `AF_NOTIFICATION_DRAIN_INTERVAL` | Optional, a Go duration. Empty = the CP default (15s) |

The three knobs are read only while `WebPush=on`: with the switch off a value set in them reaches
nothing (the CP ignores them then, and the template does not pass them). The private key is the
only secret and, like the other `Secrets`, is never an `Environment` entry. Keep it stable: a new key
invalidates every member's subscription (`guide/operate/run/web-push.md`).

**IAM.** No change with the default `SsmPrefix=/af-cp` and the AWS-managed `aws/ssm` key.
`web-push-vapid-key` falls under the `/af-cp/*` grant of `ExecRole`'s `ssm-read` policy
(`cfn-cp-settings-env-test.py` checks it), the same as the three secrets above. A `SsmPrefix`
outside `/af-cp/` and `/af-ws/` needs the policy widened. A customer-managed KMS key on the
parameter needs a `kms:Decrypt` grant of its own: the role's existing one is for `master-key` only
(`MasterKeyKmsKeyArn`).

**Egress.** Nothing to open. The CP task leaves through the VPC's NAT gateway (the workspace egress
gateway governs workspaces only) and the NAT gateway lets HTTPS to the push services through.

### Not exposed: `WS_ENV`

`WS_ENV` is a free-form `KEY=VAL,KEY=VAL` list copied into every Workspace container. An
`Environment` entry would put whatever secrets it holds in the task definition in plain text, and
a pass-through would be a way around the per-Workspace settings. Compose, Kubernetes and native
keep it; ECS deliberately does not.

Setting any of these (`update.sh` overrides only `ImageTag` and the facts it reads from the
other stacks, `EfsBackup`, `WorkspaceSubnets`, `EgressProxyAddr`, `EgressTokenSecretArn` and `EgressArchiveBucket`, so it never does):

```
aws cloudformation deploy --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
  --capabilities CAPABILITY_NAMED_IAM --parameter-overrides WsIdleTimeout=4h ComfyUrl=http://10.0.0.5:8188 ComfyApiKey=on
```

## Alarms

### `CpAlarmEmail`

Where to send "the Control Plane cannot reach its database". Empty (the default) = no topic
and no alarm, and the only trace is the CP log.

⚠️ On 2026-09-01 that was the whole problem: the database went away, `/healthz` kept
answering 200, the ALB target stayed healthy, ECS stayed at steady state, and nobody found
out until a person tried to use the product. The metric is always collected; this parameter
is what makes it reach someone. Set it.

## Branding (telling this deployment apart)

### `BrandColor` / `BrandLabel`

Cosmetic, and worth setting the moment a second stack exists. `BrandColor` recolours the
favicon, the PWA / home-screen icons and the Android task-switcher colour; `BrandLabel` (≤16
characters) is prefixed onto the app name — `[staging] Agent Fleet` — in the browser tab, the
installed PWA, the login page and the Console's top bar. Nothing about access or data depends
on either.

`BrandColor` is one of `teal` (the shipped default), `blue`, `violet`, `magenta`, `red`,
`orange`, `green`, `slate`. The Control Plane recolours the shipped art when it serves it, so
no separate image build is involved.

Both are the stack's STARTING value. The same setting lives in the Console under **Admin >
Deployment > Appearance**, where it is stored in the database and **wins over these
parameters** — changing them in a later stack update moves nothing until the modal's "follow
the environment" is pressed. That is the point: recolouring a favicon should not need a
CloudFormation update.

The label is a PREFIX because both places it has to survive truncate the END: a crowded tab
strip and a phone launcher. Two caveats worth knowing before you rely on it:

- A PWA already installed on a phone keeps the icon and name it was installed with. Reinstall
  it to pick up a change.
- The login page carries the label too. That is deliberate — signing in to the wrong
  environment is what this parameter exists to prevent.

## `00-network.yaml` — notes moved out of the template

`00-network.yaml` is deployed by direct upload before the S3 hand-off bucket exists, so it
cannot fall back to `--template-url` and has to stay under CloudFormation's 51,200-byte limit
(`deploy/local/cfn-template-size-test.py` keeps 4 KiB of headroom). The explanations below used
to be comments in the template; the template keeps the one-line invariants at the resource they
guard and points here.

### Workspace subnets

The workspace task ENIs, and nothing else (#2716). They have a route table of their own because
routing is per route table: the private one keeps the S3 endpoint for image pulls (the ECS agent
on an ecs-ec2 slot pulls through the instance's ENI in a private subnet), while a workspace's own
S3 leaves through the NAT, later the egress gateway of ADR 0122, where it can be recorded. One
per AZ of the private subnets: the CP refuses a home in an AZ without one rather than fall back
to the private subnet.

### NAT egress address

One NAT gateway (single-AZ) is the main standing cost. Enough for a dev loop; a prod environment
would put one NAT per AZ. Workspaces egress to git and the model APIs through it.

`NatEip` is retained on purpose. With `EgressRoute=nat-gateway` the address is the deployment's
ONLY egress source IP (every workspace reaches git and the model APIs through it); with
`EgressRoute=gateway` workspaces egress from `GatewayEip` instead and the NAT address is the CP's
and the hosts' only, so a customer allow-lists BOTH addresses (#2728). Either way it is a value a
customer registers in a corporate firewall allow-list. Releasing it silently cuts everyone's outbound traffic and the
replacement is a different address, so the stack must never take it away: not on delete, not on
replacement. Retaining it is also what makes the address reusable: hand it back as
`NatEipAllocationId` and the rebuilt deployment egresses from the same IP.

### S3 endpoint

The gateway endpoint sits on the PRIVATE route table only (CP, ecs-ec2 slot hosts, engines,
home-op tasks). ECR stores layer blobs in S3, so an ecs-ec2 cold pull (made by the ECS agent
through the slot instance's ENI) stays off the NAT's data processing: about 918 MiB compressed per
workspace image (`deploy/aws/ecs/README.md`). Workspace tasks are not on this route table
(`WorkspaceRt`, which has the default route and no endpoint route; under `NatEnabled=false` the
NAT route goes with the private one), so the policy never decides their S3. Fargate workspaces
pull through their own task ENI and so still pull through the NAT.

Interface endpoints (ecr.api / ecr.dkr / logs / ssm) are deliberately NOT used: at $0.01 per AZ
per hour for each of 2 AZs they cost more than the NAT gateway they would relieve.

### S3 endpoint policy

Only what the stack itself needs is admitted. A request the policy denies does NOT fall back to
the NAT: the S3 prefix-list route is more specific than `0.0.0.0/0`, so a same-region S3 request
from a private subnet that the policy refuses is AccessDenied (S3 in another region is outside the
prefix list and still leaves through the NAT). That is acceptable only because nothing a user
drives runs on this route table. When the stack starts using another bucket from a private
subnet, add it to the policy (`deploy/local/cfn-s3-endpoint-test.py` pins the list).

- **`EcrLayerBucket`** — ECR serves layer blobs from an AWS-owned bucket in the region. This is
  the resource AWS documents for the endpoint policy in "Amazon ECR interface VPC endpoints (AWS
  PrivateLink)", section "Create a VPC endpoint for Amazon S3". Read-only.
- **`Al2023Repos`** — the Amazon Linux 2023 package repositories (dnf on the ecs-ec2 slot
  instances, which sit on the private route table). AWS documents the repo bucket as
  `al2023-repos-<region>-de612dc2` ("Amazon Linux 2023 User Guide", "Package repository").
  Read-only; nothing in the templates runs dnf today, so this keeps an operator's package install
  or an AMI refresh from needing the NAT.
- **`SsmAgentUpdate`** — SSM Agent updates on the slot and engine instances, which the CP drives
  through SSM (home mount, unmount, stop recovery). AWS-UpdateSSMAgent, also as a State Manager
  auto-update, reads the manifest and package from `amazon-ssm-<region>` and its document module
  from `aws-ssm-<region>` ("SSM Agent communications with AWS managed S3 buckets", Systems Manager
  User Guide). Without them the update is AccessDenied instead of using the NAT. The patching,
  Distributor and Windows buckets of the same table are left out: nothing here uses them.
- **`EcsAgentDownload`** — the ECS agent image, which ecs-init downloads before it starts the
  agent when the instance's cache is missing or empty (ecs-init `cache.go`, `AgentCacheStatus` /
  `DownloadAgent`): the partition bucket `amazon-ecs-agent` (in us-east-1, so on this endpoint
  only in us-east-1) and the regional `amazon-ecs-agent-<region>`.
- **`ModelsObjects` / `ModelsList`** — the optional models bucket of 60-engines
  (`af-<engines stack>-models-<account>`): the CP lists and reads it, the ingest tasks write it and
  the engine VMs read it. This stack cannot name the engines stack, so the stack-name part is a
  wildcard. The account id in the name is not an ownership proof (anyone can create
  `af-x-models-<this account id>` in their own account), so the statements also require
  `s3:ResourceAccount` to be this account, which AWS sets from the bucket's owner. Other stacks'
  buckets in this account match too; IAM on each role is what narrows them. The actions are the
  union of what those IAM roles hold (IAM still decides per role); multipart and tagging are what
  `aws s3 mv/cp` of a large model uses.
- **`EgressArchiveObjects` / `EgressArchiveList`** — the optional egress event archive bucket of
  10-data (`af-<data stack>-egress-archive-<account>-<region>`, ADR 0122): the CP puts and reads
  one object per UTC day under `egress/` and checks it with HeadObject. Same-account test as the
  models bucket, for the same reason.

### Egress gateway

The route follows instance replacement through a FIXED network interface: the workspace route
table points at `GatewayEni`, which this stack owns together with its Elastic IP, and each
instance the group launches attaches it at boot as its second interface. So the route target, the
proxy address the CP hands to workspaces and the egress address never change, and no instance
needs `ec2:ReplaceRoute` or address permissions. The price: the interface is bound to
`PublicSubnet0`'s AZ, so the group launches there only, and during a replacement the route
blackholes until the new instance has attached it (minutes).

`GatewaySg` admits all TCP (ports 0-65535) from the two workspace subnets and nothing else: 80/443
are redirected to Squid and the 443 relay, 3128 is the explicit proxy, and every other port goes to
`egress-relay --mode tcp`, which admits a destination an administrator named with a `tcp:` allowlist
entry and records the rest. A security group cannot name ports an organisation adds later and drops
without a record, so nftables' `input` chain admits only 3128 and the redirected flows. The group has
no egress rules (all outbound), which the relay needs to dial named ports (ADR 0122, addendum
2026-11-05; guide/operate/aws-ecs/egress-gateway.md). The template is within a few bytes of its size budget
(`cfn-template-size-test.py`): put prose here, not in the template.

The user data finds the hot-attached interface by MAC, and udev renames it (`eth1` to `ens6`) a moment
after it appears. A name read before the rename is gone when `networkctl reconfigure` runs
(`No such device`), and `set -e` then ends the script before Squid is installed (#4211). So every
lookup is preceded by a bounded `udevadm settle`; a timeout (nonzero status: the queue is not empty,
so the name may still change) counts as "not resolved yet" and is retried, never trusted. The name is resolved again after the route-metric drop-in is placed, and the drop-in and
`/etc/af-egress/dev` (read by `af-egress-route` on every boot) are redone if it changed. Under the
default network the drop-in must also sort after amazon-ec2-net-utils' `eni.conf`
(`/run/systemd/network/70-<dev>.network.d/`; drop-ins merge in file-name order whatever their
directory), which is why it is named `zz-af-egress.conf`.

### Egress gateway group

An Auto Scaling group of ONE: it replaces a failed instance, and the replacement attaches
`GatewayEni`. One AZ only (the interface's). Terminate before launch on every update: two
instances cannot share the interface. `GatewayEnabled=false` (`pause.sh`) makes it a group of
zero; the terminated instance releases `GatewayEni`, which keeps its address. `MaxSize` stays 1
either way: the rolling update requires `MinInstancesInService` (0) below `MaxSize`, and an update
to a paused group can carry a new launch template (the AMI is re-resolved).

### ALB rules

Workspaces reach the CP's public URL through the gateway now, and the agent ships to it, so a
narrowed `AlbIngressCidr` must still admit the gateway's address: removing this rule cuts
workspace -> CP and gateway agent -> CP. One rule per source of the
address: a handed-in allocation's address is a parameter (`GatewayEipAddress`).

### Egress token

The bearer the gateway's agent and the CP share (`AF_EGRESS_TOKEN`). Generated in 00-network,
never a parameter or an output: only its ARN travels (30-ingress `EgressTokenSecretArn`; the CP's
execution role reads `af-*-egress-token-*`, 20-platform). A deleted secret keeps its name for its
recovery window, so a name that repeated on gateway → nat-gateway → gateway would fail the second
create; the interface id makes it new each time the gateway is created.

The CP only holds the token once 30-ingress has been updated (`update.sh`) and a new CP task has
started. Until then `egresssrv.API.tokenOK` answers 401, the gateway agent never gets a first policy,
and its bootstrap mode stays closed (ADR 0122), which cuts every workspace off that is routed
through the gateway. So the route must not move first: `GatewayRouteEnabled=false` builds the
gateway (interface, token, instance, address) while `WorkspaceDefaultRoute` stays on the NAT
gateway; after `update.sh` and the agent's first policy, `GatewayRouteEnabled=true` moves it. The
default is `true`, the single-deploy switch, and `update.sh` warns when it finds the route on the
gateway while 30-ingress lacks the token. Closed-until-first-policy and `ip_forward=0` are
unchanged (#4399). A gateway recreate that replaces `GatewayEni` (a new `PublicSubnet0`, or
`EgressRoute` going away and back) makes a new token the same way, so it takes the same two
deploys. A replaced instance keeps the interface and the token. `standup.sh` forces `true`: a
rebuild has no workspace to cut off. 00-network is a few bytes from its size budget, so this
prose is here and not in the template.

## Execution roles

Two execution roles in 20-platform, because the secrets they read have different owners.

- `ExecRole` (export `ExecRoleArn`) is the Control Plane's: `/af-cp/*` (master key, cookie
  secret, OAuth client secrets), the RDS-managed password and the egress token. The CP task
  and the home task name it.
- `WsExecRole` (export `WsExecRoleArn`) reads `/af-ws/*` and receives the Secrets Manager grants
  for the Hugging Face and Civitai tokens from 60-engines. The CP passes this role to every new
  workspace task definition (`AF_ECS_EXEC_ROLE`). The 50-tts and 60-engines task definitions also
  name it, and the role has no access to `/af-cp/*`.

Before applying these templates to a deployment that still has the transitional grants, check
that each active workspace service and every 50-tts and 60-engines service uses a task definition
with `WsExecRole`. ECS replaces a failed task using its service's current definition. If a service
still uses the old role, move it to the new definition before removing the grants. A stopped
workspace picks up the new definition on its next start from the Console.

Scoping `WsExecRole` per workspace (`/af-ws/<name>/*`) is not done (#3469, decided 2026-11-08).
A shared role cannot be scoped per task: ECS injects `secrets:` by calling `ssm:GetParameters`
as the execution role itself, and no per-task value (session policy, session tag, task-definition
tag) reaches that request for a condition to compare with `/af-ws/<name>/`. The only per-workspace
option is a role per workspace, which would give the CP task role `iam:CreateRole`,
`iam:PutRolePolicy`, `iam:DeleteRole` and a wider `iam:PassRole`: a privilege-escalation surface
the CP does not have today (it only passes three fixed roles), so it was not adopted. This is
reasoned from the ECS/IAM model, not tested live; revisit if ECS gains a per-task value usable
in the execution role's IAM context.

The `ExecRoleArn` export still serves the Control Plane and home task definitions.

`SlotRole` (40-ec2-pool) carries an explicit Deny of `ssm:GetParameter*` on `/af-cp` and
`/af-ws` (inline policy `af-slot-deny-af-parameters`), because `AmazonSSMManagedInstanceCore`
allows parameter reads everywhere. A hand-applied inline policy named `af-deny-af-parameters` is
not touched by the template and can be removed by hand once the template update has landed.

## EC2 pool fence

Each action is authorized once per resource it names, and EVERY one must be
allowed: AttachVolume / DetachVolume name the instance and the volume,
CreateSnapshot the source volume and the new snapshot, CreateVolume the new
volume and, when restoring, the source snapshot. The create statements
are one action and one resource type each on purpose: if AWS presented the
request's tags when it evaluates the source too (the Service Authorization
Reference does not list aws:RequestTag there, so it probably does not), a
CreateVolume statement that also listed snapshot/* would let any snapshot in
the account be restored into this pool. One type each holds either way.


## `30-ingress.yaml` — comments moved out of the template

The template had 7 KiB of `#` comments and sat 427 bytes under the CI budget (#3550); now about 3.8 KiB. The
multi-line rationale below left the file so the next parameter does not need hand-trimming.
Each entry is the original text, keyed by the template line it sat above (the key is the
first words of that line). The template keeps a one-line version where it guards an invariant.
Nothing here changes a resource, a logical ID or a property.

### `HasGoogle: !Not [!Equals [!Ref GoogleClientId, ""]]`

Each IdP's client secret is pulled from SSM, and a Secrets entry pointing at a
parameter that doesn't exist stops the task from starting - so wire each one in
only when that IdP is actually configured.

### `HasGithub: !Not [!Equals [!Ref GithubAllowedOrgs, ""]]`

The org list, not the client id: GITHUB_OAUTH_CLIENT_ID also drove the git-connect
device flow, which many deployments set without wanting a login (docs/log/71).

### `HasPreviewZone: !Not [!Equals [!Ref PreviewHostedZoneId, ""]`

Set when the preview name lives in another zone (a sibling needs its own delegated
zone). Empty = the Console's zone, as before.

### `HasSchedulerInterval: !Not [!Equals [!Ref SchedulerInterval,`

Scheduled execution: each knob is passed ONLY when the operator set it, so an unset
parameter means "whatever the CP's own default is" rather than a copy frozen here.

### `CpArm: !Equals [!Ref CpArch, arm64]`

CpArch keeps the operator's spelling (arm64); ECS stores the case verbatim, so it is
turned here, never in AllowedValues (that would reject every captured value). TaskDef below.

### `LoadBalancerAttributes:`

Spelled out at the AWS default (60s): the hard ceiling on every CP request. Raise it
only for a NEW long-poll, never to let a handler block longer (docs/log/62 sec.62.5).

### `rate-limit`

Rate limit first: it is the one rule that protects the login endpoint and
the API from a flood, and it decides on the SOURCE rather than the body.

### `HostedZoneId: !If [HasPreviewZone, !Ref PreviewHostedZoneId,`

The zone the validation record `_xxx.{PreviewDomain}` is written into. The
`*.` is stripped, so what is needed is the zone containing PreviewDomain
itself, not the Console's zone.

### `CpDbUnavailableFilter:`

--- "the Control Plane cannot reach its database", made visible (guide/operate/aws-ecs/alarms.md) ---
The marker is control-plane/store_postgres_secret.go's logDBUnavailable: change both or neither.

### `CpDbUnavailableAlarm:`

One breach is enough: the CP rate-limits this line to one a minute, so a single
datapoint already means a whole minute of failing connections.

### `HomeOpsTaskDef:`

--- The home task: Recreate, Clean home and Destroy on an EFS home (ecs; #1260) ---
A one-shot RunTask of `af-cp efs-home-op` (the CP cannot mount EFS). Its task role is
10-data's HomeOpsEfsRole. PARAMETERS.md, "Home task (volume root)".

### `CpHomeOpsManagedPolicy:`

The CP's grant for the task above: PARAMETERS.md, "Home task grant".
Managed (inline total is capped, #1576); names are account-wide, hence the region.

### `CpCustodianKmsPolicy:`

The kms key custodian's grant (ADR 0005): this key, its two calls, its encryption
context only. deploy/local/cfn-cp-kms-scope-test.py.

### `DependsOn: [HomeOpsTaskDef, CpHomeOpsManagedPolicy]`

AF_ECS_HOME_TASK names the family as a string, which CloudFormation does not order by:
without this a fresh CP could offer Recreate before the family or its grant exists.

### `RuntimePlatform:`

Declared, not inferred: an omitted value is nowhere in the definition, so a CpArch
switch would be no new revision (docs/log/72, 70.8). The ECS enum's spelling (CpArm).

### `CP_ADDR`

ECS/awsvpc: the ALB reaches the task over its ENI, so CP must bind
non-loopback (the CpSg restricts 8099 ingress to the ALB SG - the
network isolation the compose loopback bind gives on a single box).

### `AF_DB_HOST`

MetadataStore = RDS Postgres (P3-7 stage 3a): survives CP task replacement.
The CP composes the DSN from these parts; the password arrives as a
secret (below) so it never sits in a plaintext URL/env.

### `AF_DB_PASSWORD_SECRET_ARN`

Where the CP re-reads the RDS password (rotated every 7 days, ADR 0065).
Environment, NOT Secrets: `secrets` is resolved once, at task start.

### `AF_PREVIEW_DOMAIN`

docs/81: parent domain for the preview subdomains. Empty and the CP registers
no host-mode routing at all (only the existing path mode remains).

### `AF_OIDC_PROVIDERS`

Generic OIDC IdP (docs/log/61). The redirect URI stays the single
https://<Fqdn>/oauth2/callback whether or not this is enabled.

### `AF_RUNTIME`

No BITBUCKET_OAUTH_* / workspace GITHUB_OAUTH_CLIENT_ID: git OAuth apps are
per-tenant rows (docs/log/71). AF_RUNTIME and AF_ECS_*: PARAMETERS.md.

### `AF_TTS_ECS_SERVICE`

--- Speech: the VOICEVOX engine of 50-tts (ADR 0070). Unset = Polly only. ---
AF_TTS_ECS_CLUSTER / _REGION are deliberately absent: tts_wiring.go falls back to
AF_ECS_CLUSTER and AF_ECS_REGION above, and the engine is in the same cluster.

### `AF_ENGINES_SSM_PARAM`

--- Self-hosted inference engines: the table 60-engines wrote (ADR 0071).
Unset = no engines, and the /engine/* gateway answers 404. Cluster and region
ride on AF_ECS_* above, as they do for the speech engine.

### `AF_ENGINE_CIVITAI_RED`

Unconditional, unlike the table above: this parameter has no empty state to
condition on -- "0" IS the answer, and it is the one that hides the NSFW
search source. PARAMETERS.md.

### `AF_ECS_WORKSPACE_IMAGE`

Start returns at desiredCount 1; the Agent readiness poll only feeds a log
line (AF_ECS_START_TIMEOUT_SEC, default 300s), so it may exceed the ALB idle timeout.

### `ServiceConnectConfiguration:`

CP as a Service Connect client so it can resolve workspace Agents by
<service>.<namespace> once the stage-2 adapter creates them.
