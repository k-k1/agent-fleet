# 0151. The usage-limit resume stays a Control Plane booking

English | [日本語](0151-limit-resume-stays-a-booking.ja.md)

- Status: **accepted** (2026-12-08): keep the current mechanism. Moving the resume to the watch engine or into the
  Agent is **rejected**. The facts about the code were read on 2026-12-08 at `09f55ea0e`; none was reproduced on a
  running deployment.
- Follow-ups: #6079
- Related: [0133](0133-external-watch-engine.md) (the watch engine and its wake-only schedule) /
  [0021](0021-scheduled-execution.md) (the scheduler, and its notes of 2026-11-26 and 2026-12-03 on the
  usage-limit booking) / [0030](0030-turn-abort-auto-resume.md) (resuming a cut-off turn)

## Context

When a session stops on a usage limit, the Agent's one-minute sweep opens an episode, reads the reset instant and
books a `once` schedule on the Control Plane (`POST /internal/schedules/limit-resume`): `session_mode=reuse`,
`wake_policy=wake`, `overlap_policy=skip`, with a fixed prompt. The schedule can start a stopped Workspace and a
stopped session.

Once ADR 0133 gave sessions a `watch` on a time, the question was whether the resume should use it instead. The
motive is that the resume is held in two places, the Agent's episode and the Control Plane's booking, and keeping
them in step takes an outcome route, a list of unconfirmed cancellations, a refusal at `/input` for a cancelled
booking that fired anyway, rebooking after a session move, and an exemption from the approval hold. A fire that
finds the session busy is also skipped, with no second fire.

## Decision

Keep the Control Plane booking. It starts the Workspace, holds it and sends the prompt in one place. Every design
that moved the resume had to rebuild that across two components.

## Rejected

- **A session `time` watch.** The session has no quota left to make it. A watch notice also waits for `idle`, and a
  limited session reads `limited` (`claude`, `codex` Managed, `muse`), so the notice would not be delivered. It
  adds no ability to wake: the booking already starts a stopped Workspace and session.
- **A built-in subscription of the watch engine.** It needs `limited` to count as ready for one purpose, a priority
  over the session's other notices, time and wake on built-ins, and a second disk record to reconcile with the
  episode, which is the problem being removed.
- **The episode in the Agent as the only record, the sweep sending it, the Control Plane only waking the
  Workspace.** Smaller than the built-in, but it adds durable attempt states, one reservation shared by send and
  every operation that stops the session, a wake that holds the Workspace until the Agent releases it, and a
  two-release migration. A pending resume could no longer be cancelled while the Workspace is stopped. Three review
  rounds each found new gaps; the last drafted design would have cancelled the resume on an ordinary idle halt,
  restarted a Workspace the member had just stopped, and left a rolled-back Agent with an episode nobody sends.

## What would reopen this

Resumes observed to be lost or sent when they should not have been, often enough to pay that cost. Compare it
first with a smaller change to the current path, such as a bounded retry of a skipped fire or a stronger check in
the Agent before it accepts the booked prompt.

## Consequences

- The reconciliation between the episode and the booking stays, as does the skipped fire on a busy session.
- Stopping a limited session at once, to free its memory sooner, is independent of this decision.
- The review also found that the wake of a `watch` timer is weaker than the booking: with the Workspace already
  running it takes no keep-alive, and a fire refused by a Workspace quota or a competing idle stop deletes the row
  and writes only a server log (`control-plane/scheduler_wake.go`).
