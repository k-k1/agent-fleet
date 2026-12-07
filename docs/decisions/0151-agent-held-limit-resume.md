# 0151. Keep the usage-limit resume in the Agent, send it from the rate-limit sweep, and let the Control Plane only wake the Workspace

English | [日本語](0151-agent-held-limit-resume.ja.md)

- Status: **proposed** (2026-12-08). Documentation only: nothing is built. The Context facts were read from the
  code on 2026-12-08 at `09f55ea0e`; none of them was reproduced on a running deployment.
- Related: [0133](0133-external-watch-engine.md) (the wake-only schedule) /
  [0021](0021-scheduled-execution.md) (the scheduler, and its notes of 2026-11-26 and 2026-12-03 on the
  usage-limit booking) / [0030](0030-turn-abort-auto-resume.md) (resuming a cut-off turn) /
  [0137](0137-message-queues.md) (message queues and retire) / [0115](0115-move-session-to-another-agent.md) (moves)

## Context

### How the resume works today

When a session stops on a usage limit, the Agent's one-minute sweep opens an episode, reads the reset instant and
books a `once` schedule on the Control Plane (`POST /internal/schedules/limit-resume`): `session_mode=reuse`,
`wake_policy=wake`, `overlap_policy=skip`, with a fixed prompt. The schedule can start a stopped Workspace and a
stopped session. Waking is therefore not what is missing.

The resume is held in two places. The Agent owns the episode, the Control Plane owns the booking, and each change
to one has to be reconciled with the other:

- a read route to learn how a booking ended (`GET /internal/schedules/{id}/outcome`) and the verdicts built on it;
- a durable list of cancellations still to be confirmed;
- a refusal at `/input` for a booking that was cancelled but fired anyway;
- a rebooking path for a fire that a session move refused;
- an exemption from the approval hold for this one token write, with fixed prompts copied into the Control Plane;
- a fire that finds the session busy is skipped, and a `once` schedule has no second fire.

### What a limited session looks like

The kinds do not agree. `claude` reads `limited` from the episode and the transcript, until 30 minutes after the
reset instant, or up to two hours while the Control Plane still holds the booking. `codex` Managed and `muse` read
it from the last turn's error. `agy` can read `idle` while its pane carries the quota banner. A notice that waits
for `idle`, as every watch notice does, therefore cannot carry this resume.

### What already exists locally

The sweep opens and locks durable episodes and holds each kind's evidence. The abort resume (ADR 0030) already
sends a prompt from the Agent, counting the attempt on disk before it sends. ADR 0133 gave the Control Plane a
hidden, prompt-less schedule that only starts a stopped Workspace (`POST /internal/wakes`). As it is, that wake is
best effort: when the Workspace is already running it takes no keep-alive, and a fire refused by a Workspace quota
or by a competing idle stop deletes the row and writes only a server log.

## Decision

### 1. The episode is the only record of a resume

Detection, the reset instant per kind, the menu dismissal, the spend-limit branch and the settings
(`rateLimitAutoResume`, `claudeLimitResumeMode`) do not change. `claude`'s own wait (`native`) and `off` still book
nothing. An episode owed a resume is in one of these states, written to disk:

- **waiting**: before the reset instant;
- **due**: the instant has passed and the resume is still wanted;
- **sending**: attempt *n* has been recorded and the send is under way;
- **ended**, and why: sent, cancelled, expired, superseded (the session moved on) or uncertain.

An ended episode is kept for that stop, so detection that still sees the same failure does not open it again.

### 2. A paced sender, beside the sweep

Detection and menu dismissal stay in the one-minute sweep. Due resumes are sent by a separate worker, so that a
slow start or confirmation never delays another session's detection. It starts stopped sessions one at a time,
sharing the start slot with the watch engine.

For this prompt only, `limited` and `idle` are both ready. Everything else blocks: the limit menu, expired login,
spend limit, a question, plan or permission prompt, a running turn or queued input, `claude`'s own wait, a draft in
the composer, a session that is moving, retired or archived. A busy session is waited for, not skipped.

While a resume is ready to send or being sent, watch and PR feedback notices to that session are deferred without
spending a delivery attempt, so one of them cannot start the turn that supersedes it. Other notices, and anything a
person or a peer sends, are unaffected.

The prompt is today's, including its first line `[agent-fleet:notice kind=limit-resume reply=none]`, worded at send
time and recorded as a notice, not as a scheduled run.

### 3. One eligibility check, and one reservation for send and stop

One function answers, from the episode and the kind's evidence: **same stop**, **a new stop** (a later turn refused
by the limit: end this episode and open another), **moved on** (real progress), or **unknown** (stopped, or the
evidence lost in a restart: keep). The per-kind evidence of `docs/log/47` §4-16 is what it reads. It runs, with the
deadline of decision 5, before a stopped session is started and again at the send boundary.

Each session has one reservation, taken by the send and by everything that can end the session's runtime: halt,
archive, retire, move and route switch. Under it the sender re-reads the episode, runs the check, confirms the
target (Terminal: composer, prompt and menu, under the terminal send lock; Managed: an operation that accepts input
only when no turn runs and nothing is queued, behind the same credential-policy gate as any send) and sends.

The moment the input goes out is the commit point. A cancel or stop that takes the reservation first ends the
episode and nothing is sent; one that comes after is told the resume has already gone. The idle reaper marks its
halt as automatic, and the Agent applies it only if the session is still idle or limited and no resume was committed
in the last two minutes.

### 4. An attempt is sent once

Before sending, the episode records **sending** with what identifies this attempt: the conversation, its position,
and a client message id where the driver takes one. Delivery is confirmed only by the target's record of *this*
prompt after that position (the transcript, the rollout, or the driver's ledger). A turn that merely started is not
enough: a person may have typed. The `rate-limit-resumed` notification is written on confirmation.

Only an attempt that provably never left (refused at the boundary) is tried again. Anything else that cannot be
confirmed, including after an Agent restart and for a kind with no such record, ends as **uncertain** and the member
is notified. This drops today's second try 12 hours after a resume that did not land.

### 5. Deadline and what others see

A resume not sent within **24 hours** of its reset instant ends as **expired** and the member is notified. Without
a bound, a Workspace started days later would continue work nobody expects to continue.

The session still shows what its driver reports. The session row carries the reset instant and whether a resume is
still open, and the message queue reads them separately:

- new runs of that kind are no longer held once the instant is 30 minutes past, whatever the row's state says;
- a run whose session has an episode not yet ended stays open, including on its `turn-failed` and stopped-session
  close paths;
- retiring that run ends the episode.

### 6. The wake is a hold the Agent releases

The Agent books one wake for each waiting episode through a new route, `POST /internal/wakes/resume`, with the reset
instant and a key naming the episode and instant. Repeating a request returns the same row. The row carries no
prompt and no session name.

The Control Plane does not delete this row when it fires. From the instant on it keeps the Workspace reachable:
starts it if it is stopped and renews a keep-alive, until **the Agent cancels the row**, which it does when the
resume is confirmed, the episode ends, or the session is waiting for a person. Two bounds apply:

- once the Workspace is up, it is held for at most **one hour** for one resume;
- a start refused by a Workspace quota or a competing stop is retried with a growing interval (5 to 30 minutes)
  until the 24-hour deadline, and holds of one Workspace are combined.

When the Control Plane gives up, it notifies the member, naming only the instant. A resume that is still open is
sent if the Workspace runs later.

The Agent writes the wanted key and any superseded id to disk before it calls, settles an unanswered request with
the same key, and keeps a cancel it could not confirm until it succeeds. An early reset is detected from the episode,
whether or not a wake was booked. The 250-wake limit per member is shared with `watch`; when it is full, or the
scheduler is off, the resume is sent only while the Workspace runs (with the scheduler off, today it is not sent at
all).

Which transport an episode uses is written on it before the first request. Only a Control Plane that answers that
the new route does not exist (404 or 405) makes the Agent book the old way; a timeout or a refusal does not.

The row's `rateLimitResumeAt` keeps its meaning: it is shown for a stopped session only when a wake is booked.

### 7. Cancelling

The Console shows a pending resume with its time on the session, with a control to cancel it. It no longer appears
in the scheduled-execution list. **While the Workspace is stopped, a pending resume cannot be cancelled** without
starting it.

### 8. Upgrade, rollback and removal

- **No conversion.** An episode that exists at the upgrade, with or without a recorded schedule id, finishes under
  today's code, with paused, held and deleted rows respected.
- **Two releases.** The first ships an Agent that reads the new episode states, ends or leaves them alone correctly,
  and does not yet send by the new path. The second turns the new path on. Rolling back to the first is supported;
  rolling back further while an episode is open may send a resume twice or lose it.
- **Removal is gated on conditions, not on time**: no supported Agent, including a rollback target, can create a
  booking the old way, and no such row is live, paused or held. Until then the Control Plane routes and the Agent's
  `/input` refusal and cleanup stay.

### 9. Steps

1. Control Plane: the resume wake route and hold, the automatic-halt mark, the queue's reading of the new fields.
2. Agent: the episode states and their reader (first release).
3. Agent: the sender, the reservation, the Console control and the guide pages (second release).
4. Remove the old path when decision 8's conditions hold.

## Rejected

- **A built-in subscription of the watch engine.** This was the first draft. It needs `limited` to count as ready
  for one purpose, a priority over the owner's other notices (the engine offers one per session per tick), time and
  wake on built-ins, and a second disk record (`Pending`/`Told`) that has to be reconciled with the episode, which
  is the problem being removed.
- **A session `time` watch.** The session has no quota left to make it, and its notice waits for `idle`.
- **Only stop the limited session at once.** It frees memory sooner and leaves both records in place. It can be
  done independently.
- **Leaving the resume where it is** is the other live option: the problems above are known and handled today, and
  the cost of moving it is large. Accepting this ADR means judging one owner worth that cost.
- **Converting bookings that already exist.** Both paths could send, and a person's pause or deletion could be
  undone.
- **A prompt on the wake schedule.** The Control Plane would hold the resume again.

## Open questions

- Is 24 hours the right bound for a late resume?
- Is losing cancellation while the Workspace is stopped acceptable? The alternative is a Control Plane surface for
  pending wakes, with a flag the Agent reads at the next start.

## Consequences

- The resume has one owner, and the Control Plane learns an instant, not what to say to whom.
- **This is not a small change, and it is not clearly a simplification.** It removes the reconciliation between two
  records and adds attempt states, a reservation shared by send and stop, and a wake with its own hold and retry.
  Today the Control Plane sends and holds the Workspace in one place. Both paths exist for at least two releases.
- A resume that cannot be confirmed is reported to the member instead of being tried again.
- A resume that meets a busy session or a full Workspace quota is sent later instead of being lost.
- `claude`'s hold of up to two hours on a still-pending booking disappears for new episodes.
- `watch` timers with `wake` keep today's best-effort wake.
- Needs a live check on a real limit: that each of `claude`, `codex` Managed, `muse` and `agy` accepts input while
  it is at its limit, and that each leaves evidence decision 4 can read.
