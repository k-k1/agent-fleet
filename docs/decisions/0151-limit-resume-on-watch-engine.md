# 0151. Keep the usage-limit resume in the Agent, deliver it through the watch engine, and let the Control Plane only wake the Workspace

English | [日本語](0151-limit-resume-on-watch-engine.ja.md)

- Status: **proposed** (2026-12-08). Documentation only: nothing is built. The Context facts were read from the
  code on 2026-12-08 at `09f55ea0e`; none of them was reproduced on a running deployment.
- Related: [0133](0133-external-watch-engine.md) (the engine, its built-ins, the `time` source and the wake-only
  target) / [0021](0021-scheduled-execution.md) (the scheduler, and its notes of 2026-11-26 and 2026-12-03 on the
  usage-limit booking) / [0030](0030-turn-abort-auto-resume.md) (resuming a cut-off turn) /
  [0137](0137-message-queues.md) (message queues and retire) / [0115](0115-move-session-to-another-agent.md) (moves)

## Context

### How the resume works today

When a session stops on a usage limit, the Agent's one-minute sweep opens an episode, reads the reset instant and
books a `once` schedule on the Control Plane (`POST /internal/schedules/limit-resume`): `session_mode=reuse`,
`wake_policy=wake`, `overlap_policy=skip`, with a fixed prompt. The schedule can start a stopped Workspace and a
stopped session. The mechanism that wakes is therefore not missing anything.

What it costs is that the resume is held in two places. The Agent owns the episode, the Control Plane owns the
booking, and each change to one has to be reconciled with the other:

- a read route to learn how a booking ended (`GET /internal/schedules/{id}/outcome`) and the verdicts built on it;
- a durable list of cancellations still to be confirmed;
- a refusal at `/input` for a booking that was cancelled but fired anyway;
- a rebooking path for a fire that a session move refused;
- an exemption from the approval hold for this one token write, with fixed prompts copied into the Control Plane;
- a fire that finds the session busy is skipped, and a `once` schedule has no second fire.

### What the watch engine already does, and what it does not

ADR 0133's engine keeps subscriptions on the Agent's disk, starts a stopped owner (one at a time), waits until it
can take input, claims on disk before delivering and releases a failed claim. A `time` watch asked for with `wake`
books a hidden, prompt-less schedule on the Control Plane (`POST /internal/wakes`), and the engine cancels any
booking that no live subscription needs.

It cannot carry the resume as it is:

1. **A limited session never becomes ready.** Delivery requires `DriveState` to read `idle`
   (`peerDeliveryReady`). A session at its limit reads `limited`. For `claude` that lasts until 30 minutes after
   the reset instant. For `codex` Managed and `muse` it comes from the last turn's error held in memory, which
   only a new turn clears.
2. **One candidate per owner.** `candidatesLocked` offers one notice per session per tick. An older pending
   notice that has to wait for `idle` would be picked every tick, and the resume behind it would never be asked
   about.
3. **Built-in subscriptions have no time and no wake.** `BuiltinSpec` has neither, and a built-in is never polled
   by a source: its feature feeds it what it observed.

## Decision

### 1. The episode is the only record of a resume

The Agent's usage-limit episode holds the reset instant, whether a resume is owed, when it was delivered and
whether it was cancelled. Everything else (the engine's subscription, the Control Plane's wake) is derived from it
and may be rebuilt from it. Detection, the reset instant per kind, the menu dismissal and the settings
(`rateLimitAutoResume`, `claudeLimitResumeMode`) do not change. `claude`'s own wait (`native`) and `off` still
book nothing.

A session cannot call `watch` for this itself, because it has no quota left to call anything with.

### 2. The sweep states a built-in subscription; the engine delivers it

The rate-limit sweep keeps one built-in purpose, `limit-resume`, with one subscription per session that is owed a
resume (`SyncBuiltins`), subject `limit:<session>`. Once the reset instant has passed it observes one event,
`limit.reset`, whose version names the episode, the instant and the attempt (`ObserveBuiltin`). An observation
with no event withdraws a resume that is no longer owed.

The built-in counts against no watch limit and is not in `list_watches`. Its owner is the session, with no member
fallback and no cap.

### 3. Two changes to delivery, for this purpose only

- `Sink.Ready` is asked with the purpose. For `limit-resume`, `limited` counts as ready alongside `idle`.
  Everything else still blocks: the limit menu, expired login, spend limit, a question, plan or permission
  prompt, a running turn, `claude`'s own wait, a session that is moving, retired or archived.
- A `limit-resume` candidate is picked before the same owner's other candidates while that resume is pending, so a
  notice that waits for `idle` cannot hold it back. Other notices keep waiting for `idle`, as today.

Before it sends, the injection reads the episode again, under the session's lifecycle lease and the episode lock.
If the episode is gone, cancelled, already delivered, of another version, or the session has run a turn since it
opened, nothing is sent and the event is consumed. This one check replaces the cancellation bookkeeping that
exists because a booking on another machine can fire late.

The prompt is the one used today, including its first line
`[agent-fleet:notice kind=limit-resume reply=none]`, worded at delivery time. The turn is recorded as a notice,
not as a scheduled run, and the `rate-limit-resumed` notification is written on a successful injection.

### 4. The engine books the wake

`BuiltinSpec` gains `WakeAt`. The engine books `POST /internal/wakes` for it, records the id with the others it
reconciles, and books the replacement before it lets go of the old id when `WakeAt` moves (an early reset). A
built-in that is retired, or whose event for that instant has been delivered, no longer needs its booking and the
existing reconcile cancels it. A revived retired record never reuses its old booking id.

If the wake cannot be booked (scheduler turned off, a Control Plane without the route, a limit), the resume still
fires while the Workspace runs and is delivered late at the next start otherwise. Booking is retried by the sweep.
Today the same deployment never fires the resume at all.

The row's `rateLimitResumeAt` keeps its meaning: it is shown for a stopped session only when a wake is booked.

### 5. How long a resume is owed

- A resume is withdrawn on positive evidence that the session moved on: a turn that completed, or a turn that
  started and left the session no longer at its limit. This applies before and after the reset instant. Being
  stopped, or the in-memory limit error being lost in a restart, is not evidence.
- A busy session is waited for, not skipped.
- A resume not delivered within **24 hours** of its reset instant is dropped, and the member is notified. Without
  a bound, a Workspace started days later would continue work nobody expects to continue.
- The limit state shown to people and read by the memo queue keeps today's bound (30 minutes past the reset
  instant), so a resume that is still owed does not hold queue runs of that kind for a day.
- If a delivered resume is refused and the session is at its limit again, a new episode opens with a new instant.
  If the delivery started no turn at all, it is offered again no sooner than 12 hours later, as today.
- The engine claims before it delivers, so a crash in between loses that attempt. The sweep sees an event told
  with no delivery recorded on the episode and observes the next attempt.

### 6. Cancelling

The session's watches panel in the Console lists the pending resume with its time and the same end control as a
watch. Ending it marks the episode cancelled, so the sweep does not make it again for the same stop. Retire,
archive, move and route switch remove or cancel the episode as they do today; the injection check of decision 3
covers the race.

The resume no longer appears in the scheduled-execution list. **While the Workspace is stopped, a pending resume
cannot be cancelled** without starting it.

### 7. Upgrade

- An episode that still holds a Control Plane booking is converted on the first sweep: state the built-in, book
  the wake, then cancel the old row. The `/input` refusal of a cancelled booking stays for one release, for a row
  that fires during the conversion.
- The Control Plane keeps `/internal/schedules/limit-resume`, the outcome route and the held-row release for
  Agents that have not been upgraded, and removes them later.
- An Agent rolled back to a previous version finds an episode without a schedule id and books one the old way. The
  orphaned wake fires once and deletes itself.

### 8. Steps

1. Engine: `BuiltinSpec.WakeAt`, the purpose in `Sink.Ready`, candidate priority.
2. Move the resume onto it, with the conversion, the Console panel entry and the guide pages.
3. Remove the Control Plane's booking routes and the Agent's booking, outcome and cancellation code, once no
   supported Agent calls them.

## Rejected

- **Only stop the limited session at once.** It frees memory sooner and leaves both records in place. It can be
  done independently.
- **A session `time` watch made with `Subscribe`.** It counts against the session's limits, the session could end
  it, and its notice has the watch wording rather than the resume prompt.
- **The sweep injects by itself and books `cpWaker` directly.** Smaller change to the engine, but it repeats what
  the engine already does: starting stopped sessions one at a time, claiming before delivering, and reconciling
  wake bookings.
- **Treating `limited` as ready for every notice.** Each PR or CI notice would spend a turn that the provider
  refuses.
- **A prompt on the wake schedule.** The Control Plane would hold the resume again, which is what this removes.

## Open questions

- Is 24 hours the right bound for a late resume?
- Is losing cancellation while the Workspace is stopped acceptable? The alternative is a Control Plane surface for
  pending wakes, with a flag the Agent reads at the next start.

## Consequences

- The resume has one owner. Cancellation, early reset and delivery become local writes; the Control Plane learns
  only an instant.
- A resume that meets a busy session, a refused start or a Workspace quota is delivered later instead of being
  lost with a spent `once` schedule. A refused wake still leaves the Workspace stopped until something starts it.
- The engine gains a purpose-dependent readiness rule, which every later change to readiness has to keep in mind.
- A lost wake reply leaves one extra booking that starts the Workspace once.
- Until step 3, both paths exist in the Control Plane.
- Needs a live check on a real limit: that each of `claude`, `codex` Managed, `muse` and `agy` accepts input
  while it reads `limited`.
