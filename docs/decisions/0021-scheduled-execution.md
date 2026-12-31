# 0021. Scheduled execution: a resident scheduler on the CP wakes a stopped workspace and drives it, riding entirely on the existing create_session and docs/30

English | [日本語](0021-scheduled-execution.ja.md)

- Status: **in design** (2026-07-22). The implementation plan is [docs/38](../log/38-scheduled-execution.md).
- See also: [docs/30](../log/30-session-report.md) (completion reports — where results are delivered),
  docs/27 (the managed driver — the sessions being executed are one kind of it),
  the reaper (`control-plane/reaper.go` — it competes with this),
  the memo queue (`memo_bridge.go` — the precedent for an operation surface that queues on the CP and is drained by an agent),
  session_idempotency (`workspace/agent/session_idempotency.go` — absorbing double firing).

## Context

The operator (the `af_write` assistant) wants to set up "run this prompt every morning at 9"
tasks from a conversation. There is no foundation for it: the only periodic processing today is
a single deployment-wide singleton goroutine on the CP (the reaper and friends); there is no
mechanism for "wake and run" triggered by the clock, and no schedule-definition database.

The decisive constraint is that **while a workspace is stopped, the workspace-agent inside the
container is gone entirely**. Session execution, notifications and reports all live inside the
agent, so while stopped nobody can drive anything. What is alive while stopped is the CP and the
home disk, and **only the CP's `ensureWorkspaceStarted` can wake a workspace** (though today it
has no clock-triggered wake).

## Decision

1. **The scheduler is resident on the CP.** The CP, the only thing running while a workspace is
   stopped, takes on watching the clock, waking, and injecting. An in-workspace cron loop (the
   `fetch_loop.go` shape) only runs while the workspace is running and cannot satisfy "runs even
   while stopped", so it is not adopted.
2. **The default when the workspace is stopped is to wake it and run.** Truly scheduled
   execution is the default. Because of the resource and OOM risks, however, it **can be
   overridden per schedule to `skip` or `catch_up`**.
3. **Each firing goes into a brand new session** (`create_session`) by default. Reusing a
   long-lived session invites context bloat (depending on docs/33 compaction) and overlap, so it
   is left to a future extension.
4. **Execution and reporting ride entirely on existing assets.** Execution uses `create_session`
   (which already has report_to, an idempotency key and resume-after-stop), and reporting uses the
   report seam from docs/30 (`recordSessionNotification` → `/chat/report` → role="report" plus a
   notification plus an automatic turn) as is. No execution or reporting machinery is built
   specifically for scheduled runs.
5. **The operation surface has the same shape as the memo queue.** The operator MCP
   (`create_schedule` and friends, gated on `af_write`) → the Agent → CP internal (an internal
   token route modelled on `cpMemoDo`) → the CP database. The canonical definition lives in the CP
   database (only the CP can read anything while stopped, so a `~/.config` proposal is not
   adopted).
6. **Coordinate explicitly with the reaper.** A firing has no open Console connection, and left
   alone the reaper would stop the workspace immediately after injection, killing the session and
   the report. The scheduler registers a keep-alive with the reaper while running and keeps the
   workspace out of reclamation until "the target session reaches idle and the report is
   delivered". **A workspace that we woke (i.e. was stopped) goes back to stopped after a settle
   grace period** (so that follow-on automatic turns, or a user action right afterwards, are not
   dropped). A workspace that was already running is never stopped on account of a schedule.
7. **The spec may be entered in natural language.** The operator translates it into a structured
   spec (cron/interval/once plus tz) at registration time and confirms its interpretation and the
   next firing with the user. The canonical form in the database is the structured spec; the
   natural language stays as a `spec_label` for display (to avoid non-determinism and silent
   failure from parsing at execution time).
8. **`run_now` (manual firing) is in v1.** It goes through exactly the same path as a scheduled
   firing (wake policy, idempotency, keep-alive), so a manual run does not slip past the
   safeguards.
9. **Unattended failures are not silent.** When an expired credential, exhausted usage, or a
   failed wake/injection is detected, an error kind is added to the report seam and reported to the
   operator. Where possible, check the rate limit before firing and skip with a "skipped" report.
10. **Template variables in the prompt are fixed metadata only.** Only `{{date}}` / `{{time}}` /
    `{{datetime}}` / `{{tz}}` / `{{schedule_id}}` / `{{schedule_label}}` / `{{last_run}}` —
    non-data values the scheduler computes deterministically at firing time — are allowed. "Data"
    such as report bodies, the previous session's output, or git/workspace state is not carried
    (so as not to open an injection surface where attacker-influenced data flows into an
    unattended run). Expansion happens on the scheduler side at firing time, and an undefined
    `{{foo}}` passes through literally. Extending the whitelist may be considered in future, as
    long as it does not cross the line of "non-data values fixed at registration or by the
    scheduler".

## Results (expected, and the constraints accepted)

- Scheduled tasks can be set up from the operator conversation; a stopped workspace wakes when
  the time comes and runs, and the result is reported back into the conversation automatically
  (the automatic turn carries it on into follow-up processing).
- New implementation is limited to four things: the CP scheduler goroutine, the schedule
  database, an internal authentication route for a clock-triggered wake (generating
  membership→resolved internally), and the operation MCP. Execution and reporting already exist.
- Constraints accepted:
  - **Waking competes head-on with scale-to-zero.** A thundering herd at a popular time is a host
    OOM risk (with real damage on record). Mitigated by jitter, a cap on concurrent wakes and
    respecting the `max_workspaces` quota — and even so, the trade-off of "punctuality chosen over
    frugality" remains.
  - **The security surface of a powerful primitive**: since it can be set up to "wake a stopped
    workspace and run an agent unattended", the persona explicitly requires user confirmation
    before registering anything on the basis of a report body (attacker-influenced data) — an
    extension of the docs/30 guard.
  - **Firings across a CP restart** are handled by persisting `next_run`/`last_run` in the
    database and a deterministic idempotency key of (schedule_id + firing slot), which absorbs
    both double firing and missed firing (an in-memory ledger is not enough).
  - v1 goes as far as injecting one prompt on cron/interval/once. Workflow DAGs, GUI creation,
    long-lived reuse and sub-minute frequencies are out of scope (later phases in docs/38).

## Addendum (2026-10-03) — delivery targets and the silent sentinel

A schedule chooses where its result goes, and may stay quiet when there is nothing to say (#1560). Decision 4
stands: nothing here is a delivery path of its own. The run's row in the report ledger
([0035](0035-session-report-v2-ledger.md)) carries the schedule's choice, the reconciler settles it like any row,
and only the sink routes it differently. Decision 10 is untouched: the prompt's template variables are unchanged.

- **Targets** (`deliver_to`, with the report on): any of the operator conversation (the default, and what
  `report=true` meant before), the notification center, and the member's own Discord / Slack connection, reusing
  the bridge's send path ([0020](0020-chat-bridge.md)). No new integration and no free-form webhook. A schedule
  that asks for nothing beyond the operator conversation sends the Agent exactly the body it sent before.
- A chat post goes only through a connection that is connected, not muted, and **bound to its member** (0020
  decision 5's identity binding). The connection lives in the member's workspace, so the Agent checks it at
  delivery time, not the Control Plane at registration. A connection that cannot take the post is named in a
  notification instead of being skipped. The post carries the answer whether or not the connection is in
  full-text mode: naming the connection for this schedule is the explicit opt-in that mode exists to ask for.
- A run that names its targets reaches **only** them. The broadcast copies every chat connection otherwise gets
  (the turn's answer-ready, the operator report's notification) are not raised or not bridged for it. A chat
  post is queued once per run, report kind and connection, across restarts, and a queue that cannot be written
  never holds back the notification center.
- **Each run's answer is its own, read from the session's transcript** through the kind's agent, Terminal and
  Managed alike (a Managed driver hands its turn end over with no text). The run is matched to its own prompt
  (the delivered text, oldest run first, each prompt claimed once), so two open runs of a reuse session never
  share an answer, and a later `[SILENT]` cannot hide an earlier alert. The sink waits up to two minutes for the
  answer to appear; past that it delivers without a body, never as silent.
- **Each run's outcome is its own too.** A turn end records clean / failed / aborted for the run it ended. A
  Managed driver names that run by the input it started the turn with (the instruction row id); only a turn
  started without one in hand (a Terminal session's hook, a Managed turn taken over across a restart) falls back
  to the run whose prompt precedes the instant the end was seen. The outcome is kept until the ledger save that
  consumes the row has landed, and
  the sink trusts that over the reason the reconciler settles with (a later run's end can settle an earlier
  run). A failure is never washed out by a later clean end, and a run is silent only on its own recorded clean
  end. The verdict a turn end called for (routed / silent) is kept by its completion key, so a hook that runs
  after the rows were consumed still does not broadcast.
- **Silent sentinel** (`silent`): a run whose final answer, trimmed, is exactly `[SILENT]` (case-sensitive)
  delivers nothing — no report, no notification, no chat post — and the Agent asks the Control Plane to record
  the run as `fired_silent`, which the history shows. Only schedules that enable it tell the agent about it, in a
  note ahead of the prompt. A wrong match would hide an alert and a wrong miss costs one message, so the match is
  the whole answer, never a substring.
- **Failures are never silent**: a failed or cut-off turn, an abnormal exit, and a run reported unconfirmed reach
  the notification center whatever the targets say (a run dropped before it ran is already notified by the
  Control Plane).
- Out of scope: runs in `session_mode=assistant` (the run is itself a turn in the conversation, so the Control
  Plane refuses targets and the sentinel there), script-only runs, and chaining one run's output into the next.

## Addendum (2026-11-10) — gated schedules, slice 1 (#1763)

A fire used to be clock-only: every tick starts a session and spends a turn whether or not there is anything to do
(the silent sentinel above hides the answer, not the cost). A schedule may now carry a **gate**, a cheap check the
scheduler runs first. The existing new-session path fires only when the check says so **and** its result differs
from the one the gate last fired on. Decisions 3, 4 and 10 stand; decision 10 is amended in one place, below.
Slice 1 is the declarative gate only. Later slices (probe wakes, a workspace-side script gate, an inbound trigger)
stay in #1763.

- **Gate kind `work_items`**: one of the member's saved work-item queries ([0061](0061-work-item-inbox.md)),
  resolved by the running Agent through the existing `POST /work-items/fetch`. No code runs, no new credential,
  no new route and no inbound endpoint. The query must belong to the schedule's owner, at save and again at every
  evaluation. A gate applies to recurring `session_mode=new` schedules only (reuse and assistant fires have no
  per-slot idempotency, and a `once` has nothing to poll).
- **What "differs" hashes**: the sorted, de-duplicated item keys (`fingerprint=keys`), or key plus `updated_at`
  (`keys+updated`, which also fires on an edit). Titles and bodies never enter it. It is compared with the
  fingerprint of the last *fired* result, not the last seen one, so a red that flaps red/green/red does not
  re-fire. An empty result is `clear`.
- **Claim, then inject**: one conditional write (on `next_run` and the stored fingerprint) advances the ledger and
  records the fingerprint, and only then is the session injected. Of two ticks that listed the same row exactly
  one wins. A crash between claim and inject loses that one fire (at-most-once), deliberately: a missed triage
  leaves the red red for the next change or a run-now, while a duplicate burns quota and files duplicate issues.
  A failed inject is final for the same reason, with the usual error notification. The claim stores the verdict
  `claimed` and recording the fire turns it into `fire`, so a tick that still finds `claimed` knows a crash lost
  the previous fire and raises one `error:gate:not_delivered` notice (the fire itself is not redone).
- **Fail closed**: an error from the check (the query gone, the tracker rejecting it, an Agent without the route, an
  unreadable spec) never fires. It is stored on the row (`gate.last_verdict = error:…`) and, once per streak of
  consecutive errors, written to the run history and the notification center. An Agent that does not answer, and a
  workspace that is not running, are silent skips: slice 1 never wakes a workspace to check.
- **Skips leave no run row**: `clear`, `unchanged`, `not_running`, `unreachable` and a hit cap only update
  `gate.last_eval_at` / `gate.last_verdict`, because at a 2 hour cadence the 50-row history would otherwise
  hold four days of nothing. A fire is an ordinary fire in every other respect (`deliver_to`, the sentinel,
  the report ledger are unchanged).
- **Caps**: `max_fires_per_day` (default 2, in a rolling 24 hour window opened by the first fire) and
  `min_fire_gap_s` (default 21600), checked only for a result that differs from the last fire.
- **A run-now bypasses the gate**: it is the member's own press, so it fires whatever the gate would say, and carries
  no `{{gate.refs}}`. It does not touch the gate ledger, so the next tick may fire the same red once more.
  Changing the gate's query or fingerprint mode, or removing the gate, clears the ledger.
- **Amendment to decision 10**: a gated schedule's prompt may use `{{gate.refs}}`, the matched item keys, at most
  20, sorted. Each key must match `owner/repo#N`, `PROJ-123`, or a GitLab or Gitea / Forgejo item's
  `host/path#N` or `host/path!N` (#6297); any other key is dropped. This is the only
  variable that carries data, and the data is structured identifiers, never text a third party wrote. On an
  ungated schedule the token stays literal.
- **Data model**: additive columns on `schedule` (`gate_kind`, `gate_spec` JSON, and the ledger: fired fingerprint,
  fired-at, window start and count, last evaluation and verdict). The API carries them as `gate` on the schedule.
- **Not in this slice** (#1763 follow-ups): the Console form and display, the `create_schedule` / `update_schedule`
  arguments and persona text, a notice when a cap holds a changed result back, backoff of a failing gate,
  `stop_after_run` defaulting to on for a gated schedule, `refire_after`. Follow-ups: #3809.

**Note (2026-11-11, #3809):** the `create_schedule` / `update_schedule` `gate` argument and the operator persona text had
already landed. The Console now has the gate section in the schedule detail modal (query picker over the member's saved
work-item queries, fingerprint mode, the two caps, and a read-only "last checked" line from `gate.last_eval_at` /
`gate.last_verdict`). The modal sends `gate` only when it was edited, and then always whole, because the CP rebuilds the
stored spec from it. Still open: the cap-held-back notice, gate backoff, `stop_after_run` default, `refire_after`, and the
live run (#3809).

**Note (2026-11-14, ADR 0137):** [ADR 0137](0137-message-queues.md) amends decision 10, and the 2026-10-03 addendum's
exclusion of "chaining one run's output into the next", for queue fires only. A queue fire's prompt is the queue's
standing instruction, which a person registered, followed by the queued messages marked as data, or by the path of a
file in the workspace that holds them when the batch is over the size cap or has attachments (0137 §5). Each message
names its origin and reached the queue in one of three ways: the member wrote it, the member released it, or the
member turned on that queue's standing switch for sessions they started, which is a guard rail and not a wall
(0137 §3). A tidy step may rewrite those messages before the fire, by a call that has no tools and whose reply is
validated (0137 §8). Schedules are unchanged: a schedule's prompt still carries only the fixed variables and
`{{gate.refs}}`. Nothing of 0137 is built yet (#4148).

**Note (2026-11-23, #4631):** the decision above is unchanged. `AF_SCHEDULE_TOKEN` is still set on the workspace
environment, so any session process can reach `POST /internal/schedules`. What changed is what a write on that face
does. A schedule created through the token starts held (`approval_pending`): the due query skips it, it does not wake
a stopped workspace, and run-now is refused until the member approves it in the Console (`POST /api/schedules/{id}/approve`,
member face only). A token-face edit that changes the run shape (prompt, spec, time zone, target, delivery, policies) or
the gate puts an approved schedule back on hold; pause and resume do not. A generation counter makes an approval apply
only to the version the member looked at. The token-face answer carries `approval_pending` and a warning, and the
operator persona and tool descriptions tell the user that the schedule waits. The Fleet Operator is not told apart from
a session (same token), so its schedules wait too (#4853).

**Note (2026-12-17, #5492):** the same generation counter is a precondition on a Console edit.
`PATCH /api/schedules/{id}` must carry the `generation` the member saw. A missing one is 400, an old one is 409
`schedule_changed`, and the Console then reads the list again before the member retries, so a form or a retarget
confirmation left open in one tab cannot overwrite a change from another. On the token face the field is optional.
A write that only met a change of the next run on the same version (a run, a run-now, a gate check) is 409
`schedule_run_raced`, which the same form may send again.

**Note (2026-12-18, #5492):** the pin and the reuse ledger move together. The UPDATE that changes `reuse_target` or
`session_mode` empties the ledger in the same statement, and a fire saves its ledger only while the row still has the
pin, the mode and the ledger session that fire read. A fire already under way still delivers to the old target; the
next one goes to the new target.

**Note (2026-11-26, #5212):** one write on the token face is no longer held: the Agent's usage-limit auto-resume booking.
Held, the resume of a limited session never fired on its own, and a queue run that reached the limit kept its slot
until a person approved a card that was already past its time. The exemption is not a flag the caller sets. The Agent
posts `session`, `resume_at`, `agent_kind`, `locale` and `tz` to `POST /internal/schedules/limit-resume`, and the CP
builds the row itself: `once`, `reuse` into that session, `missing_target_policy=fail`, `overlap_policy=skip`, `wake`,
no report, no gate, one of two fixed prompts picked by `locale`, and a time no more than eight days ahead. The token
does not say which session its caller is, so "that session" can only be any session of the member's own membership.
Every other token write, including the same shape sent to `POST /internal/schedules`, stays held; delete needed no change,
and a token cannot run-now or resume such a row, so it fires once at its time.

**Rolling updates (#5217).** The CP checks held bookings at startup and on scheduler ticks, including rows written
by an older CP during rollout. Eligible rows have legacy provenance, an untouched version, the fixed resume shape and
label, a prompt an older Agent would book, and a slot within eight days of creation. The CP arms them at the original
slot or removes them once the scheduler's retry window has elapsed. A dedicated retry of an eligible held booking
whose slot is still ahead reuses its ID and releases it in the booking transaction. These writes check the row's
generation. Current generic writes carry distinct provenance and remain held for member approval.

When two or more eligible holds for the same membership and session have overlapping reset slots
(less than five minutes apart, the same window as a booking retry), the CP leaves them held and
records that they need a pending ID. The scheduler asks the running Agent for the ID in its saved
limit episode. If the reported booking is inside the automatic retry window, the CP arms that
booking at its original slot and removes the duplicates in the same transaction. Without a match,
the rows stay held through expiry and restarts for the member to resolve in the Console. A member
can choose one to approve and remove the others. If the slot has passed, the member can move the
chosen booking to a future time before approval. An ambiguous booking retry cannot select a hold
or arm a new booking for that window.

During a rollout, an older CP may still process a booking retry or member edit using the previous
rules. Apply the recovery guarantee once all CP instances that handle scheduling and booking
writes run the new version.

The CP stores the unprefixed wording for new bookings and sends it for previously prefixed bookings too, so an Agent
rolled back to before notice prefixes can still recognise a resume. The current Agent matches the scheduled input's ID
to its pending booking, adds `[agent-fleet:notice kind=limit-resume reply=none]` to the session input and uses the same
ID check before recording the resumed notice.

**Note (2026-12-03, #5693):** the token face has one more read, `GET /internal/schedules/{id}/outcome`, so the Agent can
learn whether its usage-limit resume ran and how it ended instead of guessing from the clock. A booking whose time has
passed may still be waiting for a tick (a CP that was down or starting) or be inside the retry window. The answer is
classified from one read of the schedule row:

- `pending`: the row is armed (enabled, with a `next_run`, not held for approval), whatever its time. It does not say
  that this CP runs a scheduler; `scheduler_off: true` says its scheduler is turned off (`AF_SCHEDULER_INTERVAL=0`).
- `paused`: not armed, and either never run or armed again by a person after its last run and then stopped (run-now,
  resume or approval, then pause). A new column, `rearmed_after_run`, records the second case. Only the writes that arm
  a row set it (resume, run-now, approval, an edit that arms it, a moved time, a restore), and the scheduler clears it when
  it records a run. A write that arms nothing new (an empty PATCH, a new label, an approval that leaves the row disabled,
  an edit or resume that keeps an armed row's `next_run`) keeps the last run's result. It runs only
  if a person acts.
- Otherwise the result of the last run: `fired`, `skipped` (`skipped_*`, and `fired_noop`, which delivered nothing) or
  `failed` (`error:*`, and any status this build does not know), with `status` and `fired_at`.

The run history is not read: its rows are keyed by a one-second fire time two fires can share. The one correction only
the history holds, a not-executed report, comes from the Agent itself. So `fired` is the CP's account of the fire: the
Agent accepted the prompt, which for a Managed session may mean it queued it behind a running turn. Someone else's
row, a missing one and a wake-only row answer 404 `not_found` in JSON. Any other answer, such as the bare 404 or the
Console page of a CP without the route, is to be read as "unknown".

**Note (2026-12-24, #6936):** the token face has one more delete, `DELETE /internal/schedules/{id}/unless-paused`. A row
the outcome read would call `paused` is kept, and the answer is 409 `schedule_paused`; the check and the delete are one
statement. The Agent gives up its usage-limit bookings this way, so one a person paused stays. It is a route of its own
because a CP from before it would ignore a parameter and delete the row: such a CP answers a bare 404 or 405 or its Console
page, and nothing is deleted. The Agent then reads the outcome first and sends the plain delete. When that CP cannot say
either, a booking the Agent gave up is deleted, and one a newer limit replaced is kept and asked about again.

**Note (2026-12-25, #6941):** the Agent learns a booking's id only from the answer to `POST /internal/schedules/limit-resume`,
so a lost answer left a row it could neither keep nor cancel. The request may now carry `op`, an id the Agent makes and
writes down first. The row keeps the `op` of the last request it answered (`booking_op`), and
`GET /internal/schedules/limit-resume?op=…` returns that row's outcome without creating anything. No such row, another
member's row, and a row a person has made into another schedule all answer 404 `not_found` in JSON. A CP from before the route
ignores `op` and answers the read with a bare 404 or 405 or its Console page. The Agent then treats the row as not
found and relies on the resend window, as it did before.

**Note (2026-12-25, #6993):** a second conditional delete, `DELETE /internal/schedules/{id}/limit-resume?session=…`, ends the
bookings of a session that is archived, retired, moved or switched to another route. An edit keeps a row's id, so the id
the Agent holds can name a schedule a person has made of the booking. The row goes only while it is that session's
usage-limit resume, paused or not; any other row is kept with 409 `not_limit_resume`. The check and the delete are one
statement, and it is a route of its own for the reason above. A reuse fire's `/input` also carries `limit_resume`: whether
the row was a usage-limit resume as the fire read it. The Agent refuses a late fire of a cancelled booking, and by the id
and the text alone it could not tell one from a fire of the person's schedule. Against a CP from before it, the Agent sends the plain
delete, as it did before.

**Note (2026-12-25, #7030):** the Agent now sends `unless-paused` with `?session=…`, for a booking it gives up while the session
goes on. The row then goes only while it is not paused and is still that session's usage-limit resume, again in one
statement. A row a person has made into another schedule is kept with 409 `not_limit_resume`, paused or not. This is a
parameter and not a third route: a CP that has the route but not the parameter ignores it and checks the pause alone, which
is what the Agent would fall back to anyway. Without the parameter the route answers as before, for older Agents.

**Note (2027-01-01, #7059):** a session of a project ([0158](0158-projects.md) decision 15) gets no replacement, whatever `missing_target_policy`
says, and is not rotated. Before a reuse fire the scheduler asks the Agent, `GET /sessions/{name}/scheduled-run`, which
answers for an archived or deleted session too: `{at, paused, of_project}`. While the project is paused nothing is sent and
the run is recorded as `skipped_project_paused`. A session of a project that is gone is recorded as `skipped_target_archived`
or `skipped_target_missing`. Both notify like the other skips. The halt, start, input and stop after the run carry
`scheduled_run=<at>`, and the Agent refuses each of them with 409 `project_paused` when a pause has come since, also one that
is lifted again. An Agent from before the route answers 404, and the fire goes on as before; one that cannot tell answers an
error, and the run fails. No take-up of what a pause left waiting brings a run back: its prompt that still waits in a Managed
session's queue is dropped, and the Agent reports it as not executed with the reason `project_paused`, which the history
shows as `skipped_project_paused` as well. It repeats the report for some minutes while the history has no such run yet. A prompt that a CLI in a
Terminal session holds in its own queue is lost with any stop, as before, and its run stays recorded as fired. A
restart (overlap) whose halt is refused sends nothing. When the session does not become ready, the scheduler asks the Agent about the
run again, with `scheduled_run`. The stop after the run is armed only while the run's prompt is the session's last one and the session has not been stopped since. An Enter that a person types in the
terminal, or a line break in what they paste there, counts as a prompt here,
also one of the last 10 seconds before the run's own Enter, as it may reach the pane later. The arm names the run, and an Agent that restarts meanwhile no longer honours it: the session then stays up until it is idle. A
session of a project is deleted only once the Agent has noted its project.
