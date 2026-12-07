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

### 2. The sweep sends it

The sweep takes due episodes one at a time and starts a stopped session at the same pace the watch engine uses, so
the two never start sessions at once. For this prompt only, `limited` and `idle` are both ready. Everything else
blocks: the limit menu, expired login, spend limit, a question, plan or permission prompt, a running turn or queued
input, `claude`'s own wait, a draft in the composer, a session that is moving, retired or archived. A busy session
is waited for, not skipped.

While a resume is due or sending, automatic notices to that session (watch, PR feedback, stalled tree) wait.
Otherwise one of them could start the turn that supersedes the resume.

The prompt is today's, including its first line `[agent-fleet:notice kind=limit-resume reply=none]`, worded at send
time and recorded as a notice, not as a scheduled run.

### 3. One eligibility check, at both ends

One function answers, from the episode and the kind's evidence: **same stop**, **a new stop** (a later turn refused
by the limit: end this episode and open another), **moved on** (real progress), or **unknown** (stopped, or the
evidence lost in a restart: keep). The per-kind evidence of `docs/log/47` §4-16 is what it reads.

It runs, with the deadline of decision 5, **before a stopped session is started** and again **at the send
boundary**:

- Terminal: inside the terminal send lock, next to the composer and prompt checks.
- Managed: a driver operation that accepts the input only when no turn is running and nothing is queued, rather
  than queuing behind another turn.

Cancel, retire, archive, move and route switch end the episode under the episode lock; the check at the boundary
reads it there. The episode lock is never held across a send. A cancel that arrives after the boundary reports that
the resume has already gone.

The idle reaper marks its halt as automatic, and the Agent refuses such a halt while that session is sending.

### 4. An attempt is never repeated on a guess

**sending** is written before the send. Success needs the target's own evidence: the transcript or turn marker for
a Terminal session, a started turn for a Managed one. The `rate-limit-resumed` notification is written then, once
per attempt.

An Agent that restarts and finds **sending** looks for that evidence. Found means sent. A kind whose record shows
the prompt never arrived gets another attempt. A kind that cannot tell ends as **uncertain** and the member is
notified; nothing is sent twice.

A send that is accepted but starts no turn is offered once more no sooner than 12 hours later.

### 5. Deadline

A resume not sent within **24 hours** of its reset instant ends as **expired** and the member is notified. Without
a bound, a Workspace started days later would continue work nobody expects to continue.

The limit state shown to people, and used to hold new queue runs of that kind, keeps today's bound of 30 minutes
past the reset instant. A queue run whose session still has a due resume stays open past that, through a separate
field on the session row, until the resume is sent or ends.

### 6. The wake

The Agent books one wake for each waiting episode, at its reset instant, and records its id on the episode. It
sends `purpose: "limit-resume"` and a key naming the session's episode and instant, so a repeated request after a
lost reply returns the same row. An early reset books the replacement before it cancels the old one. Ending the
episode cancels it.

For this purpose the Control Plane:

- takes the keep-alive when the Workspace is already running too;
- retries, within the 24 hours, a fire refused by a Workspace quota or by a competing stop;
- notifies the member when it gives up, naming only the instant;
- echoes `purpose` in its answer.

The row still carries no prompt and no session name. A Control Plane that does not echo `purpose` does not have
these guarantees, so the Agent books the old way there. With the scheduler turned off, the resume is still sent
while the Workspace runs and late at the next start otherwise; today it is not sent at all.

The row's `rateLimitResumeAt` keeps its meaning: it is shown for a stopped session only when a wake is booked.

### 7. Cancelling

The Console shows a pending resume with its time on the session, with a control to cancel it. It no longer appears
in the scheduled-execution list. **While the Workspace is stopped, a pending resume cannot be cancelled** without
starting it.

### 8. Upgrade and rollback

- **No conversion.** An episode that already holds a Control Plane schedule finishes under today's code, with its
  paused, held and deleted rows respected. Only episodes opened afterwards use the new path.
- **Rollback.** Ended states are also written in the field today's Agent reads as "do not book this stop again", so
  it does not revive a cancelled or sent resume for 12 hours. A waiting episode is booked again by the old Agent
  where it can recompute the instant (`claude`, `codex`); for a stopped `muse` or `agy` session **the automatic
  resume is lost**. An orphaned wake starts the Workspace once.

### 9. Steps

1. Control Plane: the wake purpose, the automatic-halt mark, the queue's pending-resume field.
2. Agent: episode states, the due pass, the send boundary, the wake, the Console control and the guide pages.
3. One release later: remove the booking and outcome routes, the held-row release, and the Agent's booking, outcome
   and cancellation code.

## Rejected

- **A built-in subscription of the watch engine.** This was the first draft. It needs `limited` to count as ready
  for one purpose, a priority over the owner's other notices (the engine offers one per session per tick), time and
  wake on built-ins, and a second disk record (`Pending`/`Told`) that has to be reconciled with the episode, which
  is the problem being removed.
- **A session `time` watch.** The session has no quota left to make it, and its notice waits for `idle`.
- **Only stop the limited session at once.** It frees memory sooner and leaves both records in place. It can be
  done independently.
- **Converting bookings that already exist.** Both paths could send, and a person's pause or deletion could be
  undone.
- **A prompt on the wake schedule.** The Control Plane would hold the resume again.

## Open questions

- Is 24 hours the right bound for a late resume?
- Is losing cancellation while the Workspace is stopped acceptable? The alternative is a Control Plane surface for
  pending wakes, with a flag the Agent reads at the next start.

## Consequences

- The resume has one owner, and the Control Plane learns an instant and a purpose, not what to say to whom.
- This is not a small change. It removes the reconciliation between the two records and adds attempt states, a
  send boundary and a stronger wake. Until step 3 both paths exist.
- A resume that meets a busy session or a full Workspace quota is sent later instead of being lost.
- `claude`'s hold of up to two hours on a still-pending booking disappears for new episodes.
- The same weaknesses of a best-effort wake remain for `watch` timers with `wake`.
- Needs a live check on a real limit: that each of `claude`, `codex` Managed, `muse` and `agy` accepts input while
  it is at its limit, and that each leaves evidence decision 4 can read.
