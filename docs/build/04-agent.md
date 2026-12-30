---
audience: "someone changing the workspace agent, or adding an agent kind"
source_of_truth: "the code (this is a map and a statement of intent)"
---

# 04. The workspace agent

English | [日本語](04-agent.ja.md)

## 4.1 What it is

A resident Go process inside each workspace, running unprivileged (`USER dev`) under an
init that reaps zombies (`--init` on docker, `InitProcessEnabled` on the ECS targets;
`native` has no container and no init). **From the CP's point of view it is the only
actor**: everything that touches the runtime, tmux, the working copies, the filesystem
or a CLI agent goes through it, and the CP only relays ([05](05-api.md)).

- Every endpoint except `GET /healthz` sits behind `httpx.RequireToken`, a bearer check
  against `AGENT_TOKEN` ([07 §7.5](07-security.md)). With `AGENT_TOKEN` unset the check
  is off, which is for local development only.
- Sharing the workspace's network namespace is what lets it reach in-workspace services
  over loopback: the preview relay (`/proxy/{port}/…`, `handlePreview`) and the browser
  manager's navigation (§4.10).

## 4.2 The session model

**A session is one logical slot binding a conversation, a working directory, settings
and execution state.** `kind` is the agent; `driver` is how it is controlled.

- **Only `driver=tui` owns a tmux session**, named `claude_<name>` for every kind
  (`session.TmuxName`).
- A `driver=managed` session has no pane. Its process depends on the kind's managed
  driver (§4.3): a daemon shared by the workspace, a child process per session, or code
  inside the agent.
- The internal id is deterministic, `session.UUID` over the directory and the name.
  **The agent's own conversation id is stored separately.**
- **The name is allocated by the server** (`allocSessionName`); a name in the create
  request is ignored. A caller that must not create twice sends an `idempotency_key`
  and can look it up with `GET /sessions-idempotency/{key}`. When a message
  queue's create took its durable key and was then refused because of its recipe (400
  `bad_model`, `model_hidden`, `bad_route`, `route_unsupported`, `route_model_mismatch`), the key
  keeps that answer, and the 404 `not_created` of the lookup and of `POST .../abandon` carries it
  as `refused` (`status`, `code`, `message`, and the `kind`, `model`, `effort` and `route` the
  request named). Any other refused key answers without it: one refused for another reason, one
  whose recipe is past 4 KiB or whose answer is past 1 MiB, or one an older Agent recorded.

### Metadata and the list

- **Metadata is persisted** in `~/.local/state/agent-fleet/sessions`
  (`session.MetaDir`, overridden by `AF_SESSIONS_DIR`). It is on the home volume and
  hidden from the file browser, so **the list and resumability survive stop and start**.
  - **A meta is written atomically.** `WriteMeta` (best effort, no fsync) and
    `WriteMetaChecked` (durable, fsync, returns the error) write a `.meta-*.tmp` file in the same
    directory (mode 0600) and rename it over `<name>.json`, under the delete guard, so a reader sees
    the old meta or the new one, never an empty or cut file. Walkers of the directory take only
    `*.json`, so a temporary file is not a session; one left by a crash is ignored.
  - **Readers that decide tell "absent" from "unreadable".** `session.ReadMetaState` and
    `ListMetasChecked` answer absent / unreadable / ok; `ReadMeta` and `ListMetas` stay for display.
    The retire (its tree list included), an automatic `/start` and the person-act record treat a
    meta that exists but cannot be read as in doubt (see the retire below).
- **A stopped session is auto-archived — never deleted — once its TTL is up**
  ([decisions/0097](../decisions/0097-session-retention.md)).
  - The TTL is the user's setting (`sessionStoppedArchiveDays`, which can be "never"),
    else `AF_SESSION_STOPPED_TTL`, else 7 days (`session.StoppedTTL`).
  - Locked sessions are exempt.
  - A session whose usage-limit resume is still booked waits (`archiveExpiredStopped`): the list
    that finds the TTL up may be the Control Plane's, made to deliver that resume. Once the
    booking is gone, or 24 hours past its instant, the next list archives a session still stopped.
  - The sweep runs inside the list handler; there is no timer.
- **A session can carry a spend budget** (`Meta.SpendCapUSD`, #1054). The report reconciler's tick
  prices each live capped session's transcript (`usage_spend.go`, cached 10 s), arms
  stop-after-turn when the estimate reaches the cap, and halts at once at 2× (`SpendCapHardFactor`).
  The default for a launch that names none is ui-prefs `sessionSpendCapUsd`
  ([ADR 0029 addendum](../decisions/0029-usage-accounting.md)).
- **The list is metadata-driven, merged with per-driver liveness**: the runtime handle
  for managed, tmux for tui (`HandleListSessions`).
  - Orphaned `claude_*` tmux sessions with no metadata are listed too. Their kind is
    sniffed from the pane's command (`tmuxx.PaneKind`, which knows claude, codex and
    opencode and calls anything else `shell`).
  - This deliberately closes the "it is running but not in the list" dead end.
- **The CP mirrors the list into its database** (`sessionsPayload`,
  `store.ReplaceSessions`). While the workspace is stopped, or the agent cannot be
  reached, the CP serves the mirror with `alive:false`
  ([06 §6.3](06-data.md)).

### Ending, deleting and restoring

| Operation | Endpoint | Effect |
|---|---|---|
| halt | `POST /sessions/{name}/halt` | stops the driver, keeps the metadata; the row stays as stopped and can be resumed |
| retire | `POST /sessions/{name}/retire` | ends everything the Agent holds that would start the session again, and the same for every session it started, then halts them all; see below |
| delete | `DELETE /sessions/{name}[?stop=1]`, or its old name `POST /sessions/{name}/stop` | moves the session **to the trash** (`trashSession`, [decisions/0101](../decisions/0101-session-delete-via-trash.md)); see below |
| archive / restore | `POST /sessions/{name}/archive`, `…/restore` | hides the row and brings it back as stopped. The shelf mark and the local clean-up after it (held inputs, pending peer messages, the graph row) run with the session's lifecycle gate held, and a restore takes the gate exclusively (`503 restore_busy` when it cannot within 10 s, or once the request has ended), so a restore lands before or after the whole clean-up; only the usage-limit booking cancellation runs outside it. The single archive holds the gate shared and goes ahead without it when it cannot have it (a moved or route-switching session, an unreadable meta, a move holding it past 10 s), as before; only then is a restore not ordered against its clean-up. A working-copy restore, which runs under the deletion gate and the cleanup lock, skips a session that no longer qualifies before waiting, and its sessions share one 2 s wait; past it a held gate fails that session (an incomplete restore, run again) and a free one is still taken. `/start` of an archived session, and a Managed input to one (live runtime or not), are refused with `409 session_archived`: it is restored first (#5590). With `?unless_run_child=1` (the Console's "Clear finished runs") the archive is refused with `409 run_child_listed` while any session the run started below it (origin=session edges as the session list projects them through queue moves, followed through archived sessions) is off the shelf, and with `503 session_list_unreadable` when a session meta cannot be read; the check runs once before anything is folded away and again under the meta lock right before the shelf mark, so a restore of a child is ordered against it (#5646) |
| archive stopped | `POST /sessions/archive-stopped` `{"names":[…]}` | archives each named session only while it is still stopped. The decision runs with the session's lifecycle gate held exclusively (`lifegate.Lock`; every start path, a managed reconcile and a new handoff proposal included, holds it shared), so a session resumed after the Console's preview is skipped, never stopped. Skips locked, shell / SSM, moving, route-switching or retired sessions; sessions whose stop cannot be proven (`unverified`: any OpenCode Terminal slot, whose turn can run on the shared serve without its pane, and every Managed slot, since a halt drops the handle without confirming the runtime ended the turn and a runtime can outlive the Agent); and those waiting for the member (a carried or pending exchange, even one whose file cannot be read, or an untaken or unreadable handoff). It carries and deletes nothing while it judges. A tmux that cannot answer fails that session with nothing written. Answers each outcome (`archived` / `skipped` with a reason / `failed`) and the counts. At most 100 names and 15 s per request; the shelved usage-limit bookings are recorded for cancellation before the answer when their locks come free within 0.5 s (else in the background), and the deletes are sent in the background (#5354) |
| recreate | `POST /sessions/{name}/recreate` | archives the old slot and starts a new conversation with the same directory, kind, driver and settings; if the launch fails, the old slot is restored |
| lock | `POST /sessions/{name}/lock` | refuses delete and TTL archiving (403); archive is still allowed |

- **The trash** writes an archive of the metadata and the transcript, then removes the
  metadata.
  - A running session is halted first with `?stop=1` (and by `/stop`); without it the
    delete is refused with `409 session_running`.
  - A locked session is refused (403). One that resumes while it is being moved gets
    `session_resumed`, and nothing is deleted.
  - `POST /cleanup/archives/{id}/restore` brings a trashed session back.
  - **Deleting never touches the working copy**, so a restored session does not come
    back to a missing folder.
- **What would start a session again, and retire** (ADR 0137 §6). A halt keeps a session's
  watches, timers and booked usage-limit resume, and each of them starts it again. The row
  of every live and stopped session says what it still holds:
  - `wakers: {watches, timers}` counts the subscriptions the session owns that can still start
    it or put input into it: built-in pull request subscriptions and one whose notice is being
    delivered count, a built-in told to the member does not, and a `notify: parent` watch counts
    on the parent. A `timers` entry is one with a due time. The field is omitted when both are
    zero. When the watch state cannot be read the row carries `wakersUnknown: true` and no
    `wakers`, never zeros the Agent is not sure of (`Engine.Wakers`,
    `internal/watch/owner.go`).
  - `pendingPeers: {count, newestAt}` counts the peer messages addressed to the session that have
    not reached it: the pending spool (waiting for its user), the one claimed from it and in
    `/input`, and held peer input a Managed runtime has not taken. `newestAt` is the newest one's
    queue time. A message being handed to a Managed runtime that queues it can be counted twice
    until `/input` returns, so the count is an upper bound. A spool file or directory that is there
    but cannot be read counts as one message at its modification time; one whose modification
    time cannot be read either (its parent directory lost its search permission) is not seen. The
    spool is read before the live state, so a message delivered from the pending spool while the
    row is built is either on it or its turn is. Held input has no such guarantee for one moment:
    a Managed driver takes it off the held spool when it commits it to the runtime
    (`TurnQueue.Commit`), and on codex, opencode, muse and copilot the row's state shows the turn
    only later (the recorded turn start, the serve's active session, the host's `turn/started`,
    the CLI's event log), so a row built in between shows neither; lcpp, cursor and kiro record a
    starting state their row reads first. A queue run closes only on two clear reads in a row, so
    this matters only when that moment is the first read after the message was queued. Omitted when there are none (`pendingPeersOf`,
    `internal/sessionx/peer_pending.go`, #5270, #5281).
  - `GET /sessions` carries `"queueReport": 1` beside `sessions`, so a Control Plane can tell an
    Agent that omits `wakers` because the session holds nothing from an older one that does not say.
    It carries `"queueRefs": 1` beside it when the Agent composes a delivery's prompt for items
    that hold a reference and names the branch as below; the Control Plane sends a delivery that
    holds a reference only to an Agent that says so (`queueRefsVersion`).
  - **A queue's create with a reference** (ADR 0137 §4, `session_queue.go`, `session_queue_branch.go`).
    An item may carry `reference: {provider, key, url}` (all three, or the create is refused as
    `bad_queue_delivery`). The prompt shows it as one quoted data line beside the member's note, and
    an item that is only a reference is never rendered empty; after the data label one sentence of
    Agent Fleet's own tells the session that nothing fetched the item and it should read it itself
    with `gh`, `jira` or `bkt`. The standing instruction stays the member's, and the items stay data.
    A create that carries `work_item`, asks for a worktree and names no branch takes the branch the
    member's naming rules give for the item (`QueueBranchName`, wired to the resolver behind the
    `branch_name` tool; the default rule gives `feature/<number>` or `feature/PROJ-7`) with the rules'
    base, as a Console launch from the item sends them. The item's title is not known, so a rule that
    needs its slug gives no name. When that branch already exists (an earlier run), it is checked out,
    as the Console's "work on the existing branch" does for the same clash; when another working copy
    holds it, or git refuses the name, or the resolver gives none, the session starts on the throwaway
    `temp/<slug>` branch: a name never fails a delivery. A create without `work_item`, or with a branch
    of its own, is unchanged.
  - **The memo relay** (`internal/memorelay`) forwards `reference` on a create and an update with the
    Control Plane's three meanings: absent (or `null`) leaves it, `{}` clears it, a full object sets
    it. The tools (`add_memo`, `update_memo`) pass the Control Plane's answer back as it came, so the
    session sees `existing` and the state; a call that sent a reference whose answer has none gets an
    error result saying the reference was not kept (an older Control Plane ignores the field).
  - **Tidying** (ADR 0137 §8, `internal/memotidy`). `GET /sessions` carries `"queueTidy": 1`, which says
    both that `POST /memos/tidy` exists and that a delivery may carry a `curator` item
    (`queueTidyVersion`; the Control Plane reads it with `>=`).
    `POST /memos/tidy` (Agent token, no Control Plane relay) takes `{run, trigger:"auto", queue:{id,label},
    items:[{id, kind:"text"|"file", text, file, group, merge, move}], destinations:[{id, name, queue}],
    limits:{mergeSources, splitParts, textBytes, operations}}` and answers `200 {run, operations, kind, model}`
    where `operations` are `merge{ids,text}`, `split{id,texts}`, `move{id,to}` and `keep{id}`. It makes one
    `chatx.OneShotDenyAll` call (usage feature `memo.tidy`, prose tier, trigger `auto`) and never falls
    back to a call that has tools or retries. The prompt is a fixed persona and task text followed by the
    queue, items and destinations as one line of JSON; the queue's standing instruction and the run id are
    not in it. The request is refused with `400 bad_tidy_request` beyond 40 items, 96 KiB of text, an id that
    repeats, a trigger other than `auto` or limits above 10 / 5 / 16 KiB / 80. The reply must be one JSON
    object (one surrounding code fence is allowed) of at most 256 KiB, with no unknown key, nothing after it
    and the shape and `limits` of each operation; the Control Plane validates the rules again. Codes:
    `409 tidy_busy` (one call at a time in the workspace), `422 tidy_malformed`, `502 tidy_failed` (the call
    failed, or the run's own output did not show the deny-all posture: the reply is discarded), `503
    deny_all_unavailable` (only `errors.Is(err, chatx.ErrDenyAllUnavailable)`: nothing reached a model and no
    ledger row was written), `504 tidy_timeout` (the whole handler is bounded at 120 s, probe included), and
    the credential policy's `403 route_forbidden` / `503 policy_unconfirmed` / `403 agent_disabled` unchanged (the last only when the kind was switched off between resolving and launching), and `500 tidy_failed` if the prompt cannot be built (a guard that a validated request does not reach). No reply text is
    returned or logged on an error.
    A delivery item with `provenance: "curator"` carries `sourceProvenance` (`member`, `workspace` or `mcp`),
    `derivedFrom` (the number of source notes, 1 to 100) and the sources' `producer` / `producerOrigin`; it is
    a text note with no reference, path or attachment, and the two fields are refused on any other
    provenance. Its origin line is written from those fields alone ("tidied by Agent Fleet from 3 notes your
    user added in the Console"); its text stays quoted data like any item's.
  - **PR snapshot** (ADR 0137, addendum 2026-11-19, part A step 2, `internal/sessionx/queue_pr_snapshot.go`).
    `GET /sessions` carries `"queuePRs": 1` (`queuePRsVersion`, read with `>=`). `POST /memos/pr-snapshot`
    (Agent token, no Control Plane relay) takes `{session, since}` for a first read, and answers the PR of the
    branch the session's working copy is on and of the branch it started on, plus its PR links held as
    `started`, `created` or `working`; later reads take `{since, prs:[{provider,key,url}]}` and answer those PRs
    by number, with no session needed. PRs of a connected GitLab or Gitea / Forgejo are included only when the
    request has `forges: true` (a Control Plane that cannot read them would refuse the whole answer). Their key is
    the link's, `<host>/<path>!N` or `<host>/<path>#N`, and `url` places it under the base path it was made for: a
    server not connected now, or connected under another base path, is a `503`. It answers `200 {prs:[{provider,key,state,url}], readAt}`, `[]` meaning
    no PR, built only from provider answers whose call was sent after `since` (`branchpr.Cache.FetchSince`).
    A key the provider did not answer, a provider error, a PR it cannot name, an unreadable meta, working copy or
    origin are `503` (`pr_snapshot_unanswered` / `pr_snapshot_unreadable`); an absent meta is
    `404 pr_snapshot_no_session`; a bad body is `400 bad_pr_snapshot_request`. Every answer carries
    `X-AF-PR-Snapshot: 1`.
  - **Hand-back** (ADR 0137, addendum 2026-11-19, part B). `GET /sessions` carries `"queueDefer": 1`
    (`queueDeferVersion`, read with `>=`) and every row `lastTurnStartAt`: when the session's latest turn started,
    by this host's clock (`status.TurnStart`, file `session-turn-start/<sid>.json`, written under the per-sid lock
    by the first-turn ledger's start rule, kept across a stop, swept with the first-turn orphans). Only a start writes
    that file: its later confirmation and completion go to files of their own, named after the start
    (`session-turn-outcome/<sid>@<start>.confirmed` / `.completed`), so a stalled writer cannot put back an older
    start, and the next start copies them into its file for an older Agent to read after a rollback. The MCP tool
    `defer_queue_item(reason, not_before, cancel)` is advertised only to a session whose meta carries
    `queueDelivery`; it calls `POST /memos/defer` (`memorelay.HandleDefer`) with the session's own name, which
    relays `{session, reason, notBefore, cancel, at}` to the Control Plane's
    `POST /internal/memo-deliveries/{delivery}/defer` for the delivery that meta names, `at` being this host's time
    of the call. A session with no delivery is `409 no_queue_delivery`; the Control Plane's answer is relayed as it
    came.
  - `POST /sessions/{name}/retire` ends all of that for the session and for every session it
    started at any depth (`origin == "session"` and the `originSession` chain, the walk
    `spendDescendants` makes), cancels their booked resumes, then halts them. The answer lists
    the sessions, what was ended for each and what could not be ended (a cancel the Control
    Plane did not confirm, which is retried). A session a person started while the retire ran is
    reported `released: true` with its real state (`running`), never `stopped`: a retire never
    touches a session whose meta carries its own id as `retireClearedID`, nor anything under it
    (the ancestors are read again under each member's gate; the walk does not descend below a
    released member). The response's `complete` is false when any session was released or has
    anything unended; the Control Plane must not read the delivery as ended then. A second call lists the same sessions and ends
    nothing more. There is no MCP tool.
    Retire is for roots only: a session another session started is refused with
    `409 retire_not_root` naming its root, so the trees of two retires are disjoint and an intent
    never meets a mark written by a retire of another root (the Control Plane retires a delivery's
    own session, which is always a root). At most one retire of a root runs at a time, from its
    intent to its end, and the start-up recovery takes the same per-root lock: a second request
    waits for the first and then runs; a request whose deadline passed while it waited (or as the lock came free) answers 503 `retire_wait_cancelled` and does nothing. A marked session with no intent is a finished retire and is left alone by the recovery.
  - **The act mark, and the conditional retire** (issue #4218). The Control Plane retires from a
    list it read a moment before; a person who starts the session or types into it in between must
    not be stopped. One number for the whole Agent orders the two. Every `GET /sessions` takes a new
    one *before* it reads anything and carries it as `"actMark": n` beside `queueReport` (omitted
    when its ceiling could not be written). It is never reused and never lower after a restart:
    the disk holds a ceiling (`act-mark/mark.json`, raised a block ahead) that every number handed
    out stays below, and a restart begins at the higher of that ceiling and the clock.
    An act reads the *current* number under the same lock the list takes a new one under, and
    writes it to the session's meta as `personActMark` (at most once per number and session, so a
    key press at an unchanged number costs a map lookup and no disk write), under the **read** side
    of that session's retire gate. So "the act came after that list" is exactly
    `personActMark >= n`. Order is decided by this number alone: no clocks are compared and nothing
    is inferred from the session's state.
    A key typed in a terminal pane does not wait for that write (#7069): it is an fsync under the
    lock every session's meta shares, taken by the first key after each list answer, and a busy disk
    held that key for as long as the fsync took. The key is recorded in memory under the read side
    and goes on; a goroutine (at most one at a time per session) writes the meta, and the retire judges the higher of
    the two. An act whose write had not finished when the Agent died is lost: a retire decided
    before it and carried out after the restart stops the session (the ordinary, resumable stop).
    `POST /sessions/{name}/retire` takes an optional body `{"ifNoActSince": n}`. Under each
    member's gate, before anything is marked, a member that carries no mark and whose
    `personActMark >= n` is released from this retire: the same write a person's start after the
    retire began makes (`retireClearedID` = this retire's id), so `releasedFrom` /
    `releasedAncestor` and the walk's exclusion of everything under it are the one path; the answer
    says `released: true` with the real state, a released root ends the retire, `complete` is false.
    A member this retire has already marked is not looked at again: an act that came after the
    mark found a retired session. So an act that races a retire ends in one of two states, released
    or retired with the act arriving at a retired session. The condition is kept in the retire's
    intent (`ifNoActSince`), so the start-up recovery applies the same one. No body, or 0, is the
    retire as before.
    What counts as an act (when in doubt it is one): `POST /start` unless it is automatic
    (the in-process mark, or `?origin=automatic`, which the Control Plane's scheduler sends; a caller
    that says nothing counts as deliberate, a relay of the Console's Start by an older Control Plane
    included); `/input` that carries none of the origin fields (`source` of any value,
    `peer_from`, `peer_intent`, `report_to`, `schedule_id`, `schedule_slot`, `schedule_delivery`, nor
    the `/mcp` stamp; `inputCarriesOrigin`, not the mirror's `typedByMember`), prompt, keys and seq alike; `/turn` start and steer; `/respond`,
    `/answer`, the permission and plan decisions (the automatic plan review sets `expect_plan` and
    is not one), a carried answer (to a stopped session it is a person's start, in `/start`'s order under the retire
    gate's read side: record the act, launch, then take the retired mark off after its own launch; a
    failed launch leaves the mark, and a mark that cannot be cleared answers `retire_clear_failed`);
    a driver switch and a route switch: these two go round `/start`, so each holds the retire gate's
    read side across the launch and is refused with `409 session_retired` on a session a retire has
    marked (resume it first); the chat bridge's replies and button clicks (`injectSessionPrompt` with a member origin);
    keystrokes in the terminal pane (`/ws/pty`, recorded before the lifecycle gate is taken), except
    a write made only of focus reports (`ESC [ I`, `ESC [ O`, one or several): a member who
    switches the browser tab sends one, and it must not release a session nobody touched. It is the
    only exception, because a byte grammar cannot tell the terminal's other replies from keys
    (xterm.js sends Shift+F3 as `ESC [ 1 ; 2 R`, a cursor position report by grammar) and no
    xterm.js key produces those two sequences. Every other write is an act, a focus report
    followed by any byte or cut across two writes included. Limit: a person who pastes the literal
    bytes `ESC [ I` or `ESC [ O` with bracketed paste off sends exactly a focus report, and it is
    not counted. Failing
    to get the gate's read side is not evidence that the session is marked (a pending retire also
    stops new readers while a long `/start` holds one), and a retired mark in the meta may be an
    older retire's: the key is held until it can record under the read side (on a session the retire
    has by then marked, the "act arrives at a retired session" state), and dropped after 30 s. Not acts: the watch wake, the plan-review reviewer's start,
    input with an origin (peer, schedule, `/mcp`, notice, auto-resume, a queue delivery's prompt).
    A retire whose `ifNoActSince` is above the Agent's own counter (a restored older state file)
    cannot be ordered here, so it reads as an act: the tree is released, never retired. The
    monotonic guarantee holds while the state file survives. Restoring an older copy of
    `act-mark/mark.json` is not enough to break that by itself, because a restart begins at the
    higher of the restored ceiling and the clock, but a number handed out before the restore can be
    reused when it is above both (the clock is behind it, or the restore falls inside the block
    reserved ahead of the clock), and a retire carrying such a number cannot be told from one that
    was reused. That case is closed by an **incarnation** (#4265): a random value made each time the counter
    is loaded (every Agent start), kept only in memory. It is deliberately **not** made when the
    state file is created: an older copy of the file would carry the same identity and the restore
    would go unseen, whereas a value that lives only in the process cannot be restored. The list
    carries it as `"actIncarnation"` beside `actMark` (only when the mark is sent), the Control Plane
    echoes it as `actIncarnation` in the retire body, and an act records it beside its mark
    (`personActIncarnation` on the meta; an act of another run is rewritten with this run's identity but
    keeps the higher number, so a caller that compares numbers only still sees it as after its list). Nothing is refused on a mismatch: each session of the tree is judged with what its own
    meta knows (`actAfterList`). **(a)** No identity sent, or this run's: the numbers are compared as
    before. **(b)** The list is of another run and the act was recorded in this one: a list of an
    earlier run was taken before this process started, so the act is after it, and the session is
    released whatever the numbers say (this is the restore case: the reused numbers are handed out in
    the run after the restore, and it is also the ordinary case of a person who starts a session
    after a restart while its retire is pending). **(c)** The list is of another run and the act
    carries that run's identity: the same run, the numbers are compared. **(d)** The act carries a
    third identity, or none (recorded before the upgrade): the numbers are compared as before. (d) is
    the remaining gap: it needs two restarts with the retire still pending and a rolled-back counter.
    A retire with no identity (an older Control Plane) is (a). The retire intent keeps the identity,
    so the recovery after a restart judges each session by the same rule.
  - **A meta that cannot be read is in doubt.** The retire decides, and writes the mark or the
    release, in one checked meta update on the meta that update reads under the meta lock, and ends
    subscriptions and stops only after the mark is written durably (a mark or release that could not
    be written, or a meta unreadable inside the update, ends and stops nothing: the member is
    reported in `unended`). A member
    whose meta exists but cannot be read, or whose ancestor's cannot, is neither marked nor stopped
    in that pass and is reported in `unended` (so `complete` is false and the Control Plane repeats);
    the start-up recovery keeps the intent of a root it cannot read. The same holds for the walk's
    list: a file in the sessions directory that cannot be read may be a child, so it is named in the
    root's `unended` and the answer is never `complete`; a retire of a root whose meta cannot be read
    is `503 meta_unreadable`, not 404. An automatic `/start` of such a session is refused with
    `409 session_retired` (also when the meta was already unreadable at the lifecycle gate; a person's start gets `503 meta_unreadable`), and a subscription is barred for it. The person-act record
    (`recordPersonAct`) returns an error for it instead of reading as "already recorded".
  - **A meta broken for good is set aside at Agent start** (`SetAsideBrokenMetas`, in `serve()` before
    anything is started or any request accepted). A `*.json` that cannot be read and has no tmux
    session of that name is renamed in place to `<name>.json.broken-<unix seconds>` (never deleted;
    no walker takes that name), and one line is logged. After that every reader sees the session as
    absent, so it no longer keeps a retire from answering `complete`. To repair it, fix the file and
    rename it back to `<name>.json`: it is a session again, and it carries no retired mark it was
    never given. A file whose tmux session exists is left in place and logged: something runs that
    the Agent cannot describe, so it stays in doubt (a tmux probe counts as "absent" only for exit 1 with tmux's own "can't find session" / "no server running" / missing-socket message; a timeout, another exit or e.g. "Permission denied" counts as "may be running"). The whole set-aside is also skipped, with one log line
    giving the number of files left in doubt, while any Managed runtime the Agent adopts after a
    restart may be up: the opencode `serve` daemon and the codex app-server (`MayBeRunning`: only a
    refused connection or a missing unix socket says "not running"). The other Managed kinds are the
    Agent's own stdio children or have no process, so they cannot be adopted. A new adoptable runtime
    needs a probe in `SetAsideBrokenMetas`'s call in `serve()`. The runtime checks above are not relaxed.
  - The mark `retiredAt` on the meta is what keeps the ended things ended: from the moment it is
    written, the watch sink never starts or injects into the session, a Managed input of an
    automatic origin is refused with `409 session_retired` (one of a deliberate origin starts the
    session, below), an automatic `/start` is refused, the session
    reserves no child slot, the engine refuses new subscriptions and built-ins for it, and a
    scheduled usage-limit resume is refused. A retire's intent (root and a retire id) is kept on disk and the Agent
    finishes an interrupted one (tree included) at its next start, reading each member under its
    gate: the mark of that retire is finished, the tombstone a person's start leaves in the same
    meta write (`retireClearedID`) is left alone, and a session with neither was never reached and
    is marked for the first time. The usage-limit booking path refuses a marked session, so the
    retire cancels whatever the episode holds. Lock order: a retire takes its root's lock first; every start and input
    takes the lifecycle gate, then the session's retire gate.
    `POST /sessions/{name}/start` clears it, so a person resuming the session from the Console
    makes it an ordinary session again.
  - **Input to a stopped Terminal session.** `POST /sessions/{name}/input` to a session with no
    tmux session answers `409 not_running`, or `409 session_retired` when auto-run stopped it
    (the retired mark). That includes `{"prompt", "when_ready": true}`, which used to answer
    `202` and drop the prompt after a silent wait. `when_ready` is refused only when no launch is
    in flight (`launching`, marked by `startSessionTmux` and by the route and driver switch
    handlers); from the launch itself (`startSessionTmux`) onward, and for the whole route and driver switch,
    it is accepted and waits for the pane; the gap before a create's launch and a start's wait on
    the lifecycle gate is not marked. A `202` marks `initialPromptState` pending unless it is
    already delivered or pending, and a give-up settles it `failed`; a session with no meta yet,
    or one already delivered, has the give-up in the log only. Only the delivery that marked it
    pending settles it: a follow-up while it is pending, or a carried answer, settles nothing. A prompt is not held for a later
    start. The MCP `send_to_session` resumes on `session_retired` as on `not_running`.
  - **What starts a retired session again** (#4249; ADR 0137 §6, note of 2026-11-16). A deliberate
    act does, and clears the mark: the member's (Start, a carried answer, a message typed to a
    Managed session) or one of the member's own sessions' or connections' (a peer or operator
    message, `resume_session`). What fires by itself never does (a schedule, a watch or timer
    notice, a booked usage-limit resume, pull request feedback, a plan-review reviewer): it is
    refused with `409 session_retired` and the mark stays. Both execution methods follow one rule.
    - `POST /start` is automatic when the in-process mark is on the request or the query says
      `origin=automatic` (`StartOriginQuery`, `startIsAutomatic`), or `peer_from=<an auto plan reviewer of
      the session>` (the start that precedes a peer message); anything else, an unknown value
      included, is deliberate. An automatic start records no act and is refused on a retired
      session. A Control Plane older than this sends no parameter (its schedule's start then reads as
      deliberate, as before); an Agent older than this ignores it.
    - A Managed input to a retired, stopped session (`resumeManagedAs`) is deliberate when the
      member typed it (no origin field; `discord`, `slack`), a peer sent it (`peer_from`), an operator
      sent it (`source` `operator`, or none with `report_to`), or it came over `/mcp` (`source`
      `mcp`, stamped by the route). It is automatic when it carries `schedule_id`, `schedule_slot` or
      `schedule_delivery` or any other `source` (`schedule`, `schedule-manual`, `notice`,
      `auto-resume`, `queue`, `spawn`, one nobody knows): in doubt it is not deliberate
      (`deliberateInput`, `deliberateOrigin`). A peer message from a reviewer the Agent runs for the
      session's own plan review is automatic (`planReviewerAutoReply`): the evidence is that the reviewer
      entry has an auto loop at all, not that it is enabled now, so a refused, spooled or late resend
      keeps its origin. The start that precedes a peer message to a stopped session says who sends it
      (`?peer_from=`, `StartPeerFromQuery`) and is refused the same way; the plan review's own
      follow-up to its reviewer is automatic whatever its body says (`autoInputKey`).
    - A deliberate Managed input follows `/start`'s order under the read side of the session's
      retire gate, taken inside `resumeManagedAs` and held from the check to the end of the launch:
      record the act, launch, then take the mark off. A launch that fails leaves the mark; a meta
      that cannot be read is in doubt (refused, not launched); a mark that cannot be cleared answers
      `retire_clear_failed`, as `/start` does. Lock order is the lifecycle gate, then the retire gate,
      and no path takes the read side twice. A message to a running session, or to a stopped one that
      is not retired, is judged as before: the member's own bare `/input` and `/turn` start/steer are
      recorded as an act by `notePersonAct`, a message that carries an origin (peer, operator, `/mcp`) is
      not. The start of a retired session is the one place such a message records an act.
    - Controls that deliver no message stay refused on a retired, stopped Managed session: an
      interrupt, a queue edit, a reply to an interaction by id, a settings read or change, a chat
      bridge button pick.
- **How a queue delivery's first turn ended** (ADR 0137 §7): `queueTurn: {outcome, ms, endedAt}`
  on the row of a session that has `queueDelivery`. `outcome` is `clean`, `turn-failed` or
  `turn-aborted`, the values a scheduled run records, and empty for a kind that records no
  reason. It lives in its own ledger (`status.FirstTurn`), armed before the prompt is delivered
  and settled by the first end that follows exactly one turn start (a driver's own turn start
  counts as one whatever the record said; the create's optimistic working write is confirmed only by
  the start of the delivery's own input, by its ClientMessageID, and any other start, a start with no
  id, or an Agent restart that finds it unconfirmed voids the ledger; the first prompt id is kept too), so a stop does not delete
  it and a later turn never changes it. When that cannot be shown (a start or an end was
  missed, the status deleted by a stop in between) the field stays absent for good.
  A first turn the person interrupts reads `turn-aborted`, so the breaker counts it: a Managed
  driver's cancelled end marks the open ledger (`status.NoteFirstTurnCancelled`; the status
  record's own end reason stays empty), and a Terminal claude session, whose Esc fires no Stop
  hook, is settled by the pane heal (`claude.HealIdle`) from the `[Request interrupted by user…]`
  record in the transcript, only when that record is not older than the turn's start. Kinds whose
  Terminal turn has no such evidence leave the field absent, or with no outcome, and the
  one-minute rule of the breaker covers them, unless the run's last answer says `Done:`.
  A create that fails to start its session (the tmux launch or the Managed runtime) removes the
  ledger it armed. A ledger that is still left (a meta that could not be written after the start,
  or an Agent that died in between) is removed at Agent start by `sessionx.SweepFirstTurnOrphans`:
  only when no session meta has its sid and it was armed more than a day ago, and never in a round
  where the meta directory or a meta file cannot be read or parsed (a missing meta directory counts: it may be
  a store that is not mounted, so a fresh Agent with no session yet keeps its old ledgers until the first meta exists).
- **Every path that folds a session away promotes its carried work first**
  (`PromoteCarriedFor`, before any kill or handle drop). A new path of that kind must do
  the same.

### Resuming

- `POST /sessions/{name}/start` resumes a stopped session without attaching, for both
  drivers.
- A managed session is reopened by its driver's `Resume`, following its process model:
  - codex and opencode resume the native id on the shared daemon;
  - copilot, cursor, kiro and muse start their per-session child and reopen the
    conversation recorded for the slot;
  - lcpp opens the slot's own store inside the agent.

  At agent boot, each kind's `ReconcileManaged` rebuilds the live handles.
- **An agent kind cannot resume if its working directory is gone** — it does not fall
  back to the home directory. `shell` does, and `ssm` always starts in the home.
- ⚠️ **claude is resumable only when its JSONL holds a real user or assistant line**
  (`claude.JSONLResumable`). With remote control on, **a `bridge-session` line is
  written before any conversation happens**, so treating "the file exists" as
  resumable makes `--resume` die immediately. A non-resumable file is dropped and the
  slot starts fresh with `--session-id`.
  - Related: the entrypoint seeds **remote control off**
    (`remoteControlAtStartup: false`) for a new workspace. An existing settings file
    without the key gets it once; **a value the user set explicitly is left alone**.
- ⚠️ **claude sometimes restarts itself, and when it does it drops the session id.**
  Switching to the full-screen TUI, restarting after sign-in, changing model: the
  restart argv is rebuilt **from the configuration flags only**, and structurally
  cannot contain `--session-id` or `--name` (measured on 2.1.239: both were on the
  launch command, neither was on the live process).
  - **A claude that lost its id starts a brand-new conversation under a random one**, so
    the deterministic transcript never appears again.
  - Without a remedy, the mirror sits at "no conversation yet" forever and the status is
    written under a different id. **The session vanishes from the Console entirely**,
    taking usage, abort detection and reporting with it.
  - The fix is the `claude-sid` **ledger** (`internal/agents/claude/sid.go`, an
    `agents.SidStore`), which maps the slot to claude's real id. It is recorded when a
    hook announces itself, keyed on `AF_SESSION_NAME`.
  - **That variable is part of the tmux session environment, so it survives the
    restart**, which is why it was chosen over guesswork like matching the working
    directory. The transcript location and the `--resume` target both go through
    `LiveSID()`.

### Conversation ids: captured and imposed

There are two ways to hold a conversation id, and they fail differently.

- **Captured**: the CLI mints the id and we re-record it on **every event**, so if the
  CLI moves to another session we follow on the next event.
  - codex (a hook), opencode (a plugin), agy and kiro (a disk scan).
  - Measured: zero drift (codex 58/58, opencode 16/16).
- **Imposed**: we mint the id and pass it in, and everything downstream assumes it is
  still in use — **which breaks silently the moment the CLI stops using it** (the
  claude case above).
  - claude and copilot (`--session-id`), cursor (`--resume`).
- muse is imposed at start: AF mints a UUIDv7 and MSP's `session/start` takes it
  verbatim. What AF records, though, is the id and path that reply returns
  (`museSession` in `internal/agents/muse`), so the stored id is the host's answer
  rather than an assumption. The store holding them is keyed on the slot.
- lcpp is neither: its store is keyed on the slot itself.

**When you add a kind that imposes an id, you must ship the recovery path with it.**

- claude has the hook-fed ledger above. copilot and cursor, which have no status hook,
  re-find the id on disk (`ResolveImposedSID`, `internal/agents/imposedsid.go`).
- Recovery runs only when the imposed id exists nowhere on the CLI's side.
- It adopts a candidate only when **exactly one** matches the directory, was created
  after the slot, and is not already claimed. **When it is ambiguous, do nothing**:
  showing somebody else's conversation is worse than staying stuck.
- The evidence: copilot's `session-state/<id>/workspace.yaml` (`cwd`, `created_at`);
  cursor's `projects/<cwd-slug>/agent-transcripts/<chatId>/`, whose directory mtime is
  the creation time (appends do not move it — measured).

### Other session operations

- ⚠️ **tmux target matching is a prefix match.** `claude_foo` matches `claude_foo-sh`,
  which can misidentify, and mis-kill, a session. **Every target reference in this
  repository uses the exact form** (`session.ExactTarget`, `=name`). Pane-level
  commands such as `capture-pane` and `send-keys` resolve the pane id first
  (`tmuxx.SessionPaneID`), because `=name` does not address a pane.
- **Fork** (`POST /sessions/{name}/fork`) branches a new slot carrying the
  conversation, with the same kind and driver.
  - An optional body `{"at": <anchorId>, "include": bool}` branches **from a past
    message** instead. The anchor is `transcript.Turn.AnchorID`, a kind-specific opaque
    id, and each kind's `ForkAtResolver` answers whether it can
    (`agents.ErrForkAtRoute` → `fork_at_unsupported`).
  - The mechanism differs by kind:
    - codex and opencode use the runtime's own parameter, so they need managed;
    - muse uses its runtime's cut point;
    - claude and copilot truncate a copy of the transcript, which works in a TUI;
    - lcpp truncates its own store.
  - Which kinds fork at all is [ref/agents](../../guide/ref/agents.md).
- **Switching driver** (`POST /sessions/{name}/driver`) stops and resumes the same
  conversation under the other driver. It applies to kinds that have both, it is
  refused mid-turn (`409 busy_switch`), and it keeps the kind, directory and native
  id.
  - codex goes from managed to Terminal only from a stopped session
    (`409 codex_stop_first`). A direct codex TUI cannot open a thread the shared app-server
    has loaded, and the server unloads one about 70 s after its last subscriber leaves.
    So `DropHandle` has the read-only observer let go of the thread as well as the writer,
    and a Terminal launch that would resume a thread still loaded is refused with
    `409 codex_releasing` (`codex/release.go`: one `thread/loaded/list`).
- **Model resolution at creation** (`resolveLiveModel`, for codex, copilot, opencode
  and lcpp) checks a requested model against the live catalogue and expands a picker
  label or a unique abbreviation into the full identifier.
  - **An ambiguous or unavailable model is refused with `400 bad_model` before the
    clone or worktree happens**. That closes the "it starts and then dies on an invalid
    model" trap. lcpp also refuses an empty model.
  - A model the user hid is refused for every kind (`model_hidden`).
  - If the catalogue cannot be read (offline, CLI not installed), the value is kept and
    the start proceeds.
  - ⚠️ copilot on the free plan has **no catalogue and only auto**, and **auto does not
    accept `--effort`**. So the launch code passes the flag **only for a concrete
    model**. Passing it with auto fails to start, which a free-plan user would hit every
    time. The Console's `useEffortOptions` offers only the default in that case.
- **Titles and branches**: `POST /sessions/{name}/title/{suggest,accept,dismiss,set}`
  proposes and sets the display name from the conversation (`suggest` is also what
  regenerates one). `suggest-branch` proposes a branch name from the conversation, and
  `rename-branch` applies one.

## 4.3 The pattern for integrating a kind

The kinds are the `Kind*` constants in `internal/session/session.go`: claude, codex,
cursor, opencode, agy, copilot, kiro, lcpp, muse, plus shell and ssm. Which of them
support Managed, Terminal (CLI) or both is [ref/agents](../../guide/ref/agents.md).
**Adding one is [20 Adding an agent kind](20-add-an-agent.md)**; this section is the
shape.

### Managed drivers and where the default comes from

The managed drivers are registered in `managedDrivers` (`internal/sessionx/session_turn.go`),
and each declares its process model in `Capabilities.ProcessModel`
(`internal/agents/<kind>/driver.go`):

| `ProcessModel` | Kinds | What runs |
|---|---|---|
| `shared-daemon` | codex, opencode | one daemon per workspace (codex's app server, `opencode serve`); a session is a thread on it |
| `per-session-child` | copilot, cursor, kiro, muse | one child process per session: ACP for copilot, cursor and kiro (`acp.go`), MSP for muse (`internal/msp`) |
| `in-process` | lcpp | code inside the agent; no child process |

- **The agent itself defaults an unspecified driver to `tui`**, except for a kind whose
  `Caps().ManagedOnly` is set (lcpp, muse), which defaults to `managed`
  (`HandleCreateSession`).
- **The "Managed by default" users see comes from the callers.** The Console's launch
  UI starts a kind whose registry entry has `managedDriver: true`
  (`console/src/agents/registry.ts`) as managed. The in-container MCP `create_session`
  sends `managed` for codex, opencode, copilot, cursor and kiro (`create_session` in `mcp_fleet_spawn.go`), and
  so do the CP's own callers: its MCP `create_session` (`control-plane/internal/mcpsrv/mcp.go`)
  and the scheduler's `agentkinds.InjectDriver` (`control-plane/internal/agentkinds/launch.go`). A bare
  `POST /sessions` with no driver gets `tui`.
- A new kind with both drivers must be added to all four callers.

### The surfaces a new kind fills

**A kind fills the surfaces of the drivers it supports**, and they are the same every
time. Each one is a contract in the code; claude, codex and opencode are the worked
examples below. Which kind supports which driver, and
how a user signs in to each, are [ref/agents](../../guide/ref/agents.md) (sign-in is
its [Sign-in methods](../../guide/ref/agents.md#sign-in-methods) section); the sign-in
flows are [08](08-integrations.md).

- **Launching in tmux, and holding the id** (kinds with a Terminal route): the kind's
  `BuildLaunch` returns an `agents.LaunchPlan`. Decide whether the id is captured or
  imposed first (§4.2). A managed-only kind (`Caps().ManagedOnly`: lcpp, muse) has no
  such surface; its `BuildLaunch` always refuses with `ErrNoTerminalRoute`.
  - claude imposes it: `--session-id` for a new slot and `--resume` through `LiveSID()`
    for an existing one, plus `--name`, `--model` and `--fork-session`.
  - codex captures it: `codex resume <id>` or `codex fork <id>`, launched directly and
    never through the shared app server; a hook re-records the id.
  - opencode captures it: `opencode --session <id>`; its plugin re-records the id.
- **Launching under managed**: a `Driver` registered in `managedDrivers`. What it drives
  follows its `ProcessModel` (the table above).
  - codex: the shared app server's `thread/start` / `thread/resume`.
  - opencode: the shared server's v1 session API and its event stream.
  - lcpp calls no external API: `Resume` builds the handle and opens its own store
    inside the agent.
- **The conversation's truth, and where the transcript is read from**: each kind
  decides both and gives the second a transcript reader of its own (§4.7).
  - claude, codex and opencode: the CLI's native store is both, for both drivers:
    claude's JSONL, codex's rollout JSONL, opencode's SQLite (`message` / `part`).
  - lcpp: its own store is both; there is no other copy of the conversation.
  - muse: **the muse host owns the conversation**; the transcript is read from a
    **mirror** in our store, written from the live item stream (`muse/transcript.go`).
    The mirror exists because the transcript must be a local disk read, never a spawned
    host, and the host's on-disk log is an internal runtime format with no stability
    promise. A failure to write the mirror is never fatal to the session. A turn that ran
    while the agent was not watching (it died mid-turn) is still on the host but missing
    from the mirror until the next resume, which appends what the mirror lacks from the
    host's folded history — the one `session/resume` carries, or `session/read` when the
    resume served none (`muse/backfill.go`). The backfill is never fatal either.
- **Live state** is normalised into the status store (§4.4) from whatever the kind
  emits.
  - claude: hooks plus a tmux probe.
  - codex: runtime events under managed. Under TUI, hooks for working / idle, and the
    rollout for a missed turn end and for a pending question.
  - opencode: server events under managed, the plugin under TUI.
- **Where credentials land** must be in the filesystem denylist (`fsDeny`, §4.6), along
  with anything else the kind writes state into.
  - claude: `CLAUDE_CONFIG_DIR`, moved out of the browsable home.
  - codex: `~/.codex`.
  - opencode: provider keys are kept in the encrypted store, and its own OAuth sign-in
    under `~/.local/share/opencode`. The keys reach a TUI session through
    `LaunchPlan.Env`. The shared `opencode serve` gets them as its process environment
    (`cmd.Env`) and reads them once, at start. So a key change waits for a restart of
    the daemon, which the Console offers (Settings → Agents,
    `POST /connections/opencode/serve/restart`); it drains running turns and cuts off
    any still running at the timeout, so it is never done on the agent's own
    initiative.

- ⚠️ **Environment reaches the process through `tmux new-session -e`**
  (`agents.LaunchPlan.Env`, applied by `startSessionTmux`). **Never prefix secrets onto
  the command**: a prefix lands in `/proc/*/cmdline` and in tmux's
  `pane_start_command`, readable by anything in the workspace. Only the non-secret
  toolchain exports (`toolchainShellPrefix`: `JAVA_HOME`, node, `TZ`) are prefixed.
- ⚠️ **Always reap child processes.** The agent is not PID 1, so nothing collects for
  you, and an un-waited child leaks a PID as `<defunct>` forever.
  - `Run`, `Output` and `CombinedOutput` wait internally and are safe.
  - **When you start a process yourself (`cmd.Start`, `pty.Start`), every path,
    including the failures, must reach a wait.**
  - The easy leak is "kill it on a start timeout and return", which really happened
    for the codex and opencode daemons.
  - The shared login-flow helper, `agents.Flow.Close()`, kills *and* waits
    (`internal/agents/flow_test.go`).
- ⚠️ **codex's hooks use the same nested schema as claude's**
  (`hooks.<Event>=[{hooks=[{type,command}]}]`). Written flat, they **parse but
  silently never fire**, and resume quietly starts a new conversation instead.
- **rtk, the token-saving proxy, is wired differently per kind** (`agent_rtk.go`),
  and only when rtk is in the image:
  - claude: a `PreToolUse`/`Bash` hook;
  - opencode: a plugin that rewrites commands;
  - copilot: a `preToolUse` hook;
  - codex and agy: **an instruction block in `AGENTS.md`, which is best-effort only**.

  On/off is the presence of that artefact. For codex, opencode, agy and copilot the
  persisted preference (`rtk.json`, `GET/PUT /agents/rtk`) is the truth and is
  re-applied at start. For claude it is the hook in its settings.

### The managed boundary

- The boundary is the `Driver`, `ThreadHandle` and `Capabilities` types in
  `internal/agents/driver.go`.
- `POST /sessions/{name}/turn` is driver-independent: managed dispatches to the
  structured API, TUI to the key-input path.
- `/respond` and `/settings` exist only for managed. A TUI session gets
  `501 respond_unsupported` / `settings_unsupported`.
- **Where the CLI keeps a readable native store, the conversation body is never copied
  into a store of our own.** The native store stays the read truth, and the transcript
  is normalised on the way out
  ([decisions/0015](../decisions/0015-agent-managed-driver.md)). lcpp (whose store is the
  conversation) and muse (whose store is a display mirror of the host's) are the
  exceptions described above
  ([decisions/0093](../decisions/0093-lcpp-agent-kind.md),
  [0095](../decisions/0095-muse-agent-kind.md)).

## 4.4 State badges

- The stored state (`internal/status`) is **working / idle / question**. Two refinements
  of question also exist: `plan` (a plan awaiting approval) and `permission` (a tool
  awaiting approval).
- A turn's end also carries a transition label that feeds notifications but is not a
  stored state: `failed`, `aborted`, `blocked`, `auth`, `limited`, `spend_limit`
  (`internal/agents/notify.go`).
- The store is one file per session under `~/.local/state/agent-fleet/session-status/`.

**Hooks fire the `session-status` subcommand** (`RunSessionStatusHook`):

- claude passes the state and reads its id from the hook's stdin;
- opencode's plugin passes the state and the id;
- codex passes the state, the id and `codex`.

**claude's hooks**:

- `UserPromptSubmit` → working;
- `Stop` → idle;
- `PreToolUse` with matcher `AskUserQuestion` → question, and `ExitPlanMode` → plan;
- the `permission_prompt` notification → permission;
- `PreModelSwitch` → a literal `printf` that prints `permissionDecision: "allow"`, so `/model` never stops on
  claude's "Switch model?" cache-warning dialog (#1920; read from the binary, not confirmed by a live run). The
  effort-level dialog does not go through this hook and is not handled;
- `MessageDisplay` → `message`, which leaves the state alone. It records the reply as it streams, line by
  line: the prose a pending question card shows above the question, and the reply still being written
  that `/messages?live=1` returns while a turn runs (`status/livetext.go`, #1250).

**The hooks merge additively** at start and before each claude launch
(`EnsureStatusHooks`). **`PreToolUse` is registered per matcher**, so the rtk hook
(`Bash`) and the state hooks coexist, and **toggling one does not break the other**.

Every managed driver writes to the same store from its runtime events. The Console polls
every 4 seconds, draws the badge, and raises a browser notification on the transitions
that need a human (working → idle, and into question).

### Terminal notifications (OSC 9 / 99 / 777)

A program can ask its terminal for a desktop notification with OSC 9 (iTerm2),
OSC 99 (kitty) or OSC 777 `notify` (rxvt / Ghostty). **The only place that sees those
bytes is the `pipe-pane` recorder** (`record-terminal`): the attach WebSocket carries
tmux's redraw, and tmux swallows the sequences. The recorder scans its stream
(`internal/oscnotify`) and puts a `terminal-notification` event in the outbox
(`sessionx.TerminalNotifier`). Measured on tmux 3.5a: plain OSC and the tmux
passthrough wrapper (`ESC P tmux; … ESC \`) both reach `pipe-pane` byte for byte.

- **Not a notification:** `OSC 9;<digits>…` is ConEmu's control family — `9;4` is a
  progress bar that agy and opencode emit every turn, `9;9` a shell's cwd — and kitty's
  `p=?` is a capability query.
- **Dropped for hook-driven kinds** (claude, codex, opencode; `terminalNotifyHasHooks`):
  their hooks already put answer-ready / question / permission in the outbox, so an OSC
  notification would report the same moment twice. cmux applies the same rule and sets
  claude's `preferredNotifChannel` to `notifications_disabled`.
- **Throttled per session**: the same text again within 30 s is dropped, and at most
  5 per minute are kept.
- Only 7-bit introducers and terminators are parsed; 0x9c/0x9d are UTF-8 continuation
  bytes of Japanese text, not C1 controls.

What each kind can emit, read from its binary (2026-09-27; no kind was captured live):

| Kind (version) | Emits | Notes |
|---|---|---|
| claude 2.1.283 | nothing by default | `preferredNotifChannel=auto` picks a method by terminal and finds none under tmux; `iterm2` / `kitty` / `ghostty` select OSC 9 / 99 / 777, wrapped in tmux passthrough when `$TMUX` is set. Not changed by us: hooks are authoritative. |
| codex 0.157.1 | nothing by default | `tui.notifications` with `notification_method = osc9 \| bel`. Not enabled: hooks are authoritative. |
| opencode | OSC 9;4 progress; OSC 99 code behind a `p=?` capability query | tmux does not answer the query. |
| agy | OSC 9;4 progress only | No notification while a prompt is pending (`agents/agy/pending.go`). |
| copilot, cursor, kiro | none found | — |
| shell | whatever the user runs | The main beneficiary. |

**claude's `PushNotification` tool comes through a hook instead.** The tool (2.1.286, behind
the `tengu_kairos_push_notifications` flag, off by default) raises its local notification only
through `preferredNotifChannel` — an OSC sequence, dropped above — and claude's Notification hook
does not fire for it. `EnsureStatusHooks` therefore adds a `PostToolUse` entry on matcher
`PushNotification` running `workspace-agent session-push-notification`, which puts
`tool_input.message` in the outbox
as a `terminal-notification` with `proto: "claude-push"` (`sessionx.recordPushNotification`).
The same approach as cmux.

- **Skipped** when `tool_response.disabledReason` is `user_present` or `config_off`: claude
  returns before notifying anything. `no_transport` means no *mobile* push only — the local
  notification went out — so it is forwarded.
- **Delivered once.** The OSC route drops claude, so the two routes never both deliver; a hook
  that fires twice for one call, even in parallel processes, is absorbed by `notice.PutOnce` keyed
  on `tool_use_id` (check, Put and marker run under a file lock, and the marker is written
  after the Put, so a process killed midway leaves a retry, not a lost event).
- **A subcommand of its own, not a `session-status` state.** `settings.json` can point at an
  older agent (`paths.ConfigExePath` prefers the installed binary), and an older `session-status`
  persists any unknown word as the session's state — measured: `state:"push"`. An older
  dispatcher rejects the unknown subcommand with exit 2 and writes nothing.
- **Inert on an unexpected payload**: no message, no event. The payload shape (`tool_input`
  `{message, status}`, `tool_response` `{message, pushSent, localSent, disabledReason, sentAt}`)
  was read from the binary, not captured from a live call.
- It never changes the session status; the catch-all `PostToolUse` heartbeat fires for the same
  tool as for any other.

## 4.5 Chat and assistants (a headless CLI)

- **Chat is not a tmux session.** It is a parallel subsystem driving a CLI in headless
  mode against its own conversation store (`~/.config/agent-fleet/chats/<id>.json`),
  streamed over SSE (`POST /chat/conversations/{id}/stream`; [05](05-api.md)). The
  backends are `chatx.ChatProviders`: claude, codex, opencode, agy, cursor, lcpp and
  muse.
- **claude's credentials are the same single file the interactive sessions use**
  (`CLAUDE_CONFIG_DIR`).
  - An older scheme of a symlink plus copy-back was removed. A refresh writes through a
    temporary file and a rename, **which turned the link into a real file**, and two
    processes could then hold different refresh tokens.
  - User and project settings are excluded with `--setting-sources ""`, and other MCP
    entries with `--strict-mcp-config` whenever a server is attached.
  - Transcripts from the old dedicated config directory are migrated once, create-only
    (`migrateLegacyChatClaudeProjects`).
- **The fallback is visible.** The conversation's `agent` is the one requested; each
  message's `agent` and the conversation's `active_agent` record **which backend
  actually ran**. The stream opens with an `agent` frame, so the UI follows a switch
  immediately rather than lying about it.
- **An in-container stdio MCP server** (`workspace-agent mcp-stdio`) is attached to
  chat. It needs no token and no egress; its identity is the workspace itself.
  - claude takes it through `--mcp-config`, codex through `-c mcp_servers.af.*`,
    opencode through `OPENCODE_CONFIG`, and agy through its server list. cursor, lcpp
    and muse chats get none.
  - **Read-only by default**. `--write` adds the writing tools: starting, steering,
    stopping and deleting sessions, memos, schedules, browser control, and cleanup.
  - Each tool is one `toolSpec` in its family's file (`internal/mcpx/mcp_toolspec.go`): its
    schema per surface, its call-side gate, how its arguments are decoded and its handler.
    The advertised lists and the dispatch are derived from it.
  - **The gate is the visible tool set, not a permission prompt.** This is deliberately
    a separate implementation and scope from the CP's MCP endpoint.
- **A second, narrower server is materialised into the interactive CLIs** as the
  `mcpreg` builtin `af`, which runs `mcp-stdio --self-report --chromium-attach`.
  - It always advertises the self-report tools: `af_report`, `af_stop_after_turn` and
    `propose_session_handoff`.
  - It also always advertises a small observation set: session status and usage, and
    the memo tools, and `branch_name`, which asks the branch-name resolver
    (`POST /repos/{name}/branch-name`) about the caller's own working copy unless told
    another. The seven Chromium attach tools come with `--chromium-attach`.
  - The user's preferences add `--peer-messaging`, `--image-gen`, `--fleet-spawn`,
    `--session-search` and `--agent-memory` (`builtinRunArgsFor`). `--session-search` defaults
    on and advertises `search_sessions` (ADR 0110). `--agent-memory` defaults off and advertises
    the five `memory_*` tools (ADR 0108): they call the Agent's loopback-only
    `/agents/memory/entries` routes with the caller's session name, which decides the author
    recorded and the project scope, and those routes refuse while the switch is off.
  - Anything not advertised is refused on call too (`mcpAdvertised`).
- **Unattended approval for codex**: a headless chat has no approval UI. Besides
  `-a never`, the attached MCP servers are set to
  `default_tools_approval_mode="approve"`; without it every call is cancelled.
  **The read-only sandbox (`-s read-only`) is kept**, so MCP works but shell and file
  changes do not.
- **Assistants** (`/assistants*`) are templates of persona, model, knowledge and tool
  scope (`af_read`, `af_write` or `none`). Asking one (`ask_assistant`) runs a single
  turn **with tools forced off**: one hop and no side effects, guaranteed structurally
  rather than by instruction.
- **Model resolution** (`ResolveChatModel`) snapshots a model into the conversation at
  creation and never rewrites it. That protects reproducibility from a provider changing
  its default.
  - The order is: an explicit model; the user's per-agent row (ui-prefs
    `assistantModels`); then a recommended model read from the live catalogue
    (`recommendedAssistantModel`).
  - But **the conversation holds one model, chosen for the agent it was created for**.
    When another backend actually runs (a fallback, or a mid-conversation switch),
    `chatModelFor` re-resolves the model from *that* CLI's setting. **Passing the
    stored value straight through would feed one vendor's model id to another.**
- **Switching agent mid-conversation** is `PATCH /chat/conversations/{id}` with
  `agent` (it also takes `title`). It is refused mid-turn (409) and for a kind without
  headless chat (400).
  - It changes the pin and the model and adds one notice. **The per-backend resume
    handles and message cursors are preserved**, so switching back continues the native
    session.
  - History the other backend has not seen is replayed on the next send
    (`syncProviderPrompt`), the same path as a fallback.
- **`POST /chat/ask`** is one stateless advisory turn with tools off. A request that
  names an assistant (id, then exact name) carries that assistant's persona, model and
  knowledge, and an unknown name is `404 chat_assistant_not_found`. A request that names
  none (the Console's memo Tidy and spoken summary) gets a plain turn: no assistant
  persona (the generic chat persona and output rules still apply), no knowledge, the default available headless agent and its default model.

### The facts of the renewed Assistant

`GET /assistant/facts` (`internal/assistfacts`, [ADR 0159](../decisions/0159-assistant-renewal.md)
decision 3) answers what waits for the member: sessions, working copies with unsaved work,
pull requests and ended sign-ins. No model runs. The main conversation (below) reads the same
collection; nothing calls the route itself.

- **What could not be read is said, never left out.** Each of the six `sources` tells
  whether it was read and names its gaps (`unreadable`, `never_measured`, `stale`, `busy`). An empty list
  alone does not mean "nothing to do".
- **A fact has a `key` (the subject) and a `version` (this occurrence).** The ledger
  `assistant-facts/versions.json` under `AgentStateDir` gives a state that went away and
  came back another version. A gap, a failed read or a condition that could not be
  judged ends no occurrence.
- **Extracts come only with `?extracts=1`**: the pending question or plan, then the final answers
  of the sessions at rest whose answer is less than a day old, newest first; at most 20 in all,
  and `extractsLeft` counts the rest. At most 40 logs are read for answers, those of turns the
  Agent saw first; a session beyond that is counted without knowing whether it has an answer. The
  whole text is scanned first and cut afterwards, and a finding drops all of it. The
  strings of a fact (title, folder, branch, display name, URL) are not scanned: pass each
  through `assistfacts.Clean` before it reaches a model or a notification.
- **A final answer is quoted only from the agent's own record that the turn completed**
  (`agents.FinalAnswerReader`), read together with the text:

  | Kind | Record of the newest turn | Text |
  |---|---|---|
  | claude | an `end_turn`, closed by a Stop summary that no hook blocked | that record |
  | codex, managed only | a `task_complete` without an error | its `last_agent_message` |
  | opencode, managed only | an `idle` that `succeeded` | the assistant message before it, finish `stop` |
  | muse | the `completed` terminal that the Agent stores | the turn's last message, unless shortened |

  What a CLI writes beside its turns is passed over: a compaction by hand, a local command, a
  model switch. Only the conversation recorded for the session is read, never another one of the
  same directory. agy, copilot, cursor, grok, kiro, lcpp and pi have no answer extract: nothing
  reads such a record for them. Nor have codex and opencode in a terminal, where the pane can show
  another conversation than the recorded one (#7401). An interrupted, failed, running or overtaken turn gives none
  either, nor does one that claude wrapped up at the usage limit.
- **The Agent's own turn records only take an answer away**, when they know of a later turn than
  the log; a fork needs a turn of its own. `missing` says why there is no text (`unproven`,
  `unreadable` or `withheld`), for a session whose turn the Agent saw start or end within the
  day. A session without such a record is left out when it has nothing to quote.
- **It is also a poll of the session list**, with the effects of `GET /sessions`: stopped
  sessions are stamped, a turn end seen first here is told, and pull requests are
  refreshed in the background. When tmux or the session records cannot be listed it stops
  before any of that.

### The main conversation

`internal/assistmain` keeps what the renewed Assistant said
([ADR 0159](../decisions/0159-assistant-renewal.md) decision 2). `POST /assistant/main` takes the
Control Plane's facts, joins them with the Agent's own, and answers the messages, everything that
waits in one fixed order, and the sources of both sides. `POST /assistant/read` records how far
the member has read; it never goes back.

- **One summary a day, by the member's local date, from 08:00 on.** It names at most three facts and
  counts the rest. `RunDay` writes it in the hour after that without an open view, once the member was shown the first
  message of version `dayTerms`, and unless they paused it. For that the Agent asks for the Control Plane's facts itself
  (`GET /internal/assistant-facts`); while it cannot get them it writes none, because a summary of one half would
  take the day's place. In every other case the first opening of the view after 08:00 writes it. An earlier one shows
  the last summary. The day is the one the
  request came in on, so a collection that runs past midnight does not take the new day's place.
  The run is notified, after the quiet hours if it falls into them, unless nothing waits. The events that a summary was
  written with are not told again during the day, also those it left to "To do". They are stored with the summary, as is
  the time zone of its day, which a change of the zone leaves as it is until that day ends.
- **A model writes it only where the member was told it would.** The Console shows a fixed first
  message that names the destination (agent kind and model route), and reports it as shown through the
  signed `POST /assistant/voice`. Until then, for any other destination, while the member has it
  paused, and when a call fails, the summary has the fixed wording. `chatx.OneShotDenyAllTo` compares
  the destination again with the route it resolved for the call itself, and asks for the member's choices
  once more after its probe, right before the text goes out. The request has to carry the Control
  Plane's member-origin mark: without it (an older Control Plane, a session of the workspace) the view is
  answered, and no model writes.
- **A call is claimed before it is made.** Its message is stored in fixed wording (`said.state` `writing`)
  before the call, which runs beside the answer; `GET /assistant/messages/{id}` follows it without a
  collection. A call that failed, or whose Agent ended, reads `failed` and is never made again.
  `assistant-main/claims.json` keeps the claims, of a press in fixed wording too, apart from the conversation, because a damaged one starts over and an
  older Agent saves it without the fields it does not know. While that file cannot be read, no model writes.
  "New summary" sends the id of its press as `refresh`, which writes one summary however often it
  arrives, also while the daily one is paused.
- **The call has no tools and gets data, and its reply is data.** It gets the facts under ids made for
  this call, never their keys, with the session extracts unless the member turned them off, and which facts an
  earlier message named. The reply is an opening and up to three proposals. One that names no fact of the
  input is dropped, each field is scanned before it is stored, and links and actions come from
  the fact alone. A first prompt is kept only for a fact that has an offer, and the Console shows it whole
  under the fixed one. Pausing, turning the extracts off or a new destination during the call discards
  its text.
- **During the day `RunDay` looks every two minutes and writes at most one message** about what is
  new: failed checks, a conflict, a pull request that is ready, a sign-in that ended, a failed turn (after three
  minutes, so that what happens together is one message), or a session that has waited 15 minutes. It collects
  nothing unless the member was shown the first message of version `dayTerms`; the one before it said that only
  summaries call a model. A model writes only for the destination which that message named; otherwise, and where no
  model can be used at all, the message has fixed wording. `assistant-main/day.json` claims the events (key and version) and a place in the
  day's limit before the call; the message is stored only after it, once its facts were collected again, so an Agent
  that ends in between costs a message and never repeats one. When one of the facts the model was given has
  changed, its text goes and the rest has fixed wording. They are also collected again after the probe, right
  before the text goes out. A collection or a notification that failed, or a source that could not be read again, is
  tried again at the next look, without a second call. What stood at the first look after the member turned these
  messages on is no news. Events beyond the limit stand in "To do" alone, on later days too. The
  date, zone and limit of a day are fixed as it begins. Nothing is written in quiet hours, nor about a session on screen, which the Console reports to
  `POST /assistant/screen` while somebody uses it (kept in memory for 90 seconds), nor about what a line of a thread tells of.
- **A message during the day is notified (`assistant-message`) only when one of its events has no
  notification of its own**: a blocked session, a sign-in other than AWS and Google Cloud, and failed checks and
  conflicts while the pull request feedback is off. The notification holds no text of it, and the Console marks it
  read once the message was on screen. An open view learns of the other messages by `latest` of
  `GET /assistant/voice`, and reads again with the `refresh` `look`, for which no summary is written.
- **What the member was told and chose is `assistant-main/voice.json`**, and for the messages during the day
  `day-voice.json` beside it, because an older Agent saves the former without the fields it does not know. A damaged file reads as
  paused, one that cannot be read sends nothing.
- **What the member hid is in `assistant-main/hidden.json`**: single occurrences (`POST /assistant/hide`, signed, by key
  and version, "Later" until the member's next midnight and "Not needed" until the version changes) and the sources
  that are off (`source` of `POST /assistant/voice`). None of it is in a new message or goes to a model. It is looked at again right before the text goes out, and
  before a reply is stored: text of a call that was given something hidden since is thrown away, and so is that of a call with an extract once anything more was hidden, but its place in the day's
  limit stays taken. An extract stays back when a hidden fact is about its session. The answer still holds these facts, with `hidden` and `voice.sources`
  beside them, because the Control Plane refuses an answer that lost one of its own; the Console draws them apart.
  A damaged file reads as everything off; while it cannot be read, the view is not answered.
- **Text keeps the names of the sources it was made from** (`from` of a summary and of a thread). Once one of them is off,
  what a model added to a first prompt is no longer shown, a press that still holds it is refused as stale, and the
  extracts of a session started with it go to no model. `from` also holds a short
  hash of each fact, up to 200, beyond which any hidden fact counts: the extracts of a session whose first prompt can tell of a fact hidden since stay back too. "Start" itself
  does not ask this, because the member reads the prompt there. Text of an earlier Agent, without `from`, counts as made from all.
- **Apart from what a model wrote, a message holds facts, not sentences.** The Console words them (`features/assistant/facts.ts`)
  in the display language, and compares each with the present one by `key` and `version`.
- **A source that did not tell everything is named in the summary too**, with the reasons of its
  gaps, so that a quiet day is not claimed for it.
- **A message is read once its end has been on screen.** One the member jumped over stays unread,
  with those after it, until they go back. The Console tells the Agent by itself, so that call is no
  activity that keeps the workspace running, and creates none (`passive` in the relay table).
- **"Start" runs once and only what was shown.** An offer (`offers`) stands for a pull request whose
  checks failed, that conflicts or that was asked for changes, when one working copy has its branch
  checked out and no session there is busy. It takes the settings of the newest session of that pull
  request (`sessionx.LaunchLikeOf`). `POST /assistant/start` is a member-origin signed route. It
  collects again and starts nothing when anything of the offer differs. The claim is written before
  the launch: only a refusal gives it back, and an outcome that is not known is never repeated.
- **An answer button gives one answer to one asking.** A question (`questions`) can be answered in the
  conversation when it is the only one, takes one choice, and its text can be shown whole
  (`sessionx.AskOfferOf`). The session has to be managed and running: in a terminal the answer
  would be keys, which go to whatever is on the screen when they arrive. A question that asks whether
  a tool may run, one with previews and a form are answered in the session.
  `POST /assistant/answer` is a member-origin signed route. The Agent compares the session's identity,
  the id of the asking and every word where it delivers the answer, and never resumes a session
  (`sessionx.AnswerAsk`). The runtime's driver takes one reply for an asking. The press is written to
  `assistant-main/answers.json` before it is sent: one that was refused is taken back, and one whose
  outcome is not known is never sent again (`given`). A question that still waits a minute after
  its answer was sent is not told as answered.
- **A thread is an ordinary session.** The conversation gets a line when it starts, waits and ends,
  written when the view is opened. The end is that of the first instruction's turn
  (`status.ReadFirstTurn`). A moved session is followed to the one that took its place.
- **The record is `assistant-main/conversation.json` under `AgentStateDir`**, limited to the newest 200
  messages. A damaged message is left out, and a file that is no JSON starts over; a file that cannot be read is an error, not an empty record.
- **The threads are in `threads.json` beside it**, kept for 90 days and as long as the occurrence they
  were started from stands. When this file or one thread in it cannot be read, the conversation is
  still shown and nothing can be started.
- **Two Agents can share the directory while a deployment rolls.** A file lock holds both files and
  each collection of facts against the other one (`fstore.Lock`). An Agent from before the lock keeps
  writing `main.json` and `ledger.json`; those are only read while the new files do not exist.

### Which language a prompt is written in

The reader decides ([decisions/0033](../decisions/0033-stored-text-locale.md)): a prompt
branches on the display locale when **a person reads what it produces**.

| The prompt | Treatment |
|---|---|
| The user reads its output — an answer, a summary, a title, reply suggestions, a report | branch on the locale and write each language natively (the persona and instruction functions take `lang`) |
| Only the model reads it — a tool description, an internal judgement | leave it as it is. The model understands either language, and keeping a second copy in step costs more than it buys |
| It is display and instruction at once — the body of a report card | separate the two first. Translated whole, the instruction to the operator changes with it |

- **The language of the output is a separate axis.** Branching changes the instruction,
  not what the output is written in. Reply suggestions follow the conversation's
  language — they are sent back into that session as they are, so switching them would
  flip that session's language too. Summaries and plans keep the conversation's main
  language, and a chat bridge follows its connection's notification language rather
  than the Console's. Tipping all of these to the display locale recreates the original
  bug in the other direction.
- **The operator persona is never machine-translated.** It carries the prompt-injection
  guard, so a mistranslation is a hole in the defence. Both versions keep the same
  paragraphs in the same order, and `TestOperatorPersonaInjectionGuardParity` pins every
  guard clause as a Japanese and English pair.
- **Reuse the Console's words.** The plan's English headings are the chat input's
  placeholder (`chat.plan.placeholder`); if the two differ, every plan update swaps one
  for the other.
- **A newly branched prompt owes a row in `workspace/agent/prompt_lang_test.go`**, which
  fails when the English side holds a single hiragana, full-width katakana, CJK unified
  ideograph, CJK punctuation mark or full-width ASCII character — `・` and full-width
  brackets included, which slip in by habit. Without the row, the Japanese survives on
  the English Console alone.

## 4.6 Git and the filesystem

- **Repositories**: clone with `GIT_TERMINAL_PROMPT=0` so it fails fast, with the name
  checked against a pattern. Also status (`git status --porcelain=v2`), branches,
  checkout, fetch, fast-forward and delete.
  - Submodules are best-effort after the clone, with SSH URLs rewritten to HTTPS.
  - **The parent clone deliberately does not recurse**, because an SSH-registered
    submodule would fail the whole clone.
- **Submodule sync** (`internal/gitx/git_submodule.go`) fetches into the worktree's own
  git directory (`.git/worktrees/<wt>/modules/…`), a clone separate from the parent's.
  - **Measured (git 2.39): killing an in-progress submodule update wedges it
    permanently.** The git directory is left without a HEAD and the working tree is
    empty. Every later update fails with "Unable to find current revision", **and
    nothing reports it**: status is clean and the submodule listing looks healthy.
  - So the rules are:
    1. Past the start budget (`submoduleWaitTimeout`, 10 s), the agent **stops waiting
       but does not kill**. The update continues in the background, and its outcome is
       logged and notified. Only the 60-minute `submoduleHardTimeout` kills git; that
       leaves a wedge the next launch repairs.
    2. Starting without the submodule is logged **and notified** (`submodule-sync`).
    3. An already-wedged submodule is repaired by the one recipe that was measured to
       work: `fetch` to complete the transfer, then `checkout --detach --force` of the
       recorded revision. **Only empty working trees are touched, so local changes are
       never destroyed.** A reused worktree is re-synced the same way.
- **Seeding from the parent** (`git_submodule_seed.go`) is what makes that separate
  clone cost almost nothing.
  - **Measured (git 2.47): make a submodule's remote unreachable and a fresh worktree's
    update fails**, even though the parent holds every object on the same disk; nothing
    links the two stores.
  - So before the update runs, each submodule is cloned locally from the parent's
    `.git/modules/<name>`. **Measured: 0.23 s for a 41 MB submodule with the remote
    offline.** The objects are hardlinked to the parent's, so the worktree's store cost
    168 KB rather than 41 MB, and N worktrees no longer cost N times the submodule's
    size.
  - `protocol.file.allow=always` is set **for that one invocation only**, and only for a
    path the agent computed itself. It is never set for a URL out of `.gitmodules`,
    which is where CVE-2022-39253 lives.
  - The URL override is passed with `-c`, not written to config. **The config file is
    shared with the parent and every sibling worktree**, so writing the local path
    there would redirect their fetches too.
  - Afterwards the submodule's origin is put back to the real remote, taken from config.
    `git submodule sync` would re-read `.gitmodules` and undo the SSH→HTTPS rewrite.
  - Anything the parent does not have is left to the normal update that follows.
  - **Nested submodules are seeded too**, by descending (at most 8 levels): a nested
    one's objects sit under its parent submodule's own store. It cannot be done in one
    pass, because a nested submodule is declared only inside its parent submodule, which
    does not exist until that one is cloned.
  - Submodules are fetched with `--jobs 4`; git's own default is one, strictly
    sequential.
- **The recursive update needs `--init` to reach a nested submodule at all.**
  - Measured (git 2.47): without it, `update --recursive` clones the top level and
    descends into it. There it finds the nested entry uninitialized and **skips it,
    with exit 0 and no output**. That leaves an empty directory which only
    `submodule status --recursive` reports as missing.
  - The initial `submodule init` cannot cover this. It expands the top-level
    `.gitmodules`, and a nested one is unreadable until its parent submodule is checked
    out.
  - This is also what makes the nested SSH→HTTPS rewrite rules
    (`submoduleInsteadOfArgs`) reachable.
- **SCM read and write**: changes, diff, log, graph, show, stage, unstage, discard,
  commit. Revisions are checked as hex, and responses are size-capped.
- **The filesystem API** (tree, file, upload, rename and the rest, rooted at the home)
  defends against traversal, re-checks a path after resolving symlinks, caps sizes and
  detects binaries.
- **The denylist** (`fsDeny` in `fs.go`) hides from listings, and refuses direct
  access to (400), everything that holds credentials or agent state:
  - the agents' own directories (claude, codex, opencode, agy, copilot, cursor, kiro,
    muse);
  - this product's configuration and state (`.config/agent-fleet`,
    `.local/state/agent-fleet`, `.local/share/agent-fleet`);
  - `.ssh`, `.git-credentials`, and `.aws` (the SSO token cache and generated config).

  One read-only exception serves codex's generated images.
- **LFS** is installed system-wide in the image, so clone and checkout smudge normally.
  A pointer left unsmudged is detected by the file API and badged in the viewer.
- Git authentication is one credential helper (`workspace-agent cred`) that decrypts on
  demand ([07 §7.6](07-security.md)).

## 4.7 Transcripts and usage

- Transcripts are returned as **a window at the tail with backward paging**
  (`GET /sessions/{name}/messages`, [decisions/0009](../decisions/0009-transcript-paging.md)).
- Each kind has a reader for its own storage format, and they all normalise to a common
  turn shape. **The parsers are deliberately not merged.**
- **The files a turn changed** come from the edit calls in the transcript
  (`transcript.FileEditsInTurn`). The Managed codex driver also compares the working copy across
  each turn (`internal/turnchange`), because a codex rollout does not name what a shell command
  wrote; `internal/sessionx/session_turnchanges.go` joins the two
  ([decisions/0049](../decisions/0049-session-changed-files.md)). `AF_CODEX_TURN_CHANGES=0` in the
  agent's environment turns the comparison off.
- Usage per kind has its own source:
  - `GET /claude/usage` and `/codex/usage`: the CLIs' local records, plus claude's
    captured status line;
  - `/copilot/usage`: GitHub's API;
  - `/muse/usage`: what the runtime last reported;
  - `/connections/agy/usage`.

  The cross-session ledger is `/sessions/usage` and `/usage/series`.

## 4.8 Secrets — the agent's responsibility

The agent owns the encrypted store, `secrets.enc` (AES-256-GCM, 0600, written through a
temporary file and a rename under a lock).

- **It supplies credentials through subcommands that never create a plaintext file**:
  `workspace-agent cred`, the git credential helper. `bitbucket-cred` is an alias of it.
- The key, `AF_SECRET_KEY`, is injected by the CP at start. The agent is indifferent to
  how it was provisioned ([07 §7.6](07-security.md)).
- Without a key (a CP with no master key injects none), the same code path writes a
  plaintext `secrets.json`.
- Old plaintext credentials are folded into the store at start and deleted
  (`migrateLegacySecrets`).

**One thing deliberately does not live here: a git provider's OAuth client secret**
([decisions/0052](../decisions/0052-tenant-git-oauth.md), decision 7).

- It is the *tenant's* credential. Keeping it in the CP avoids copying it into
  **every member's** store.
- The agent asks the CP to perform the refresh (`POST /internal/git-oauth/bitbucket/refresh`,
  and the same for Jira). **The user's own refresh token stays here.**
- The bridge's coordinates (`AF_CP_BASE_URL`, `AF_GIT_OAUTH_TOKEN`) are copied into the
  encrypted store at start (`seedGitOAuthBridge`), rather than read from the
  environment. **The credential helper is a separate process started by git, and its
  environment cannot be guaranteed.** The internal git provider's token is handled the
  same way (`seedInternalGit`).

## 4.9 The workspace image and its entrypoint

`workspace/Dockerfile` is multi-stage: a `golang:*-trixie` builder, then
`node:24-trixie-slim` (Debian 13, [decisions/0068](../decisions/0068-debian-13-base.md)).
**The image and the agent are common to every deployment target** — that is the point of
the split ([09](09-deploy.md)).

- **The agent CLIs arrive by one of two routes**, and **the distribution default is
  lean** (`BAKE_AGENT_CLIS=0`; [decisions/0037](../decisions/0037-registry-policy.md)).
  - **Lean**: claude, opencode, codex, copilot, cursor, agy and rtk are **not baked
    in**. That is the safe default, because it does not redistribute proprietary
    software.
    - The entrypoint **boot-installs the pinned versions** from the official sources
      into `~/.local` on first start.
    - The home persists, so later starts skip silently.
    - No network is a warning, not a failure, and the install retries on the next
      start.
    - When the user has not opted into self-update, a CLI that updated itself is put
      back to the pin.
    - kiro (about 855 MB unpacked) and muse are excluded even from that and installed
      on demand: kiro by its launch guard (`install-kiro --if-needed`), muse from its
      connection card (`install-muse`).
  - **Baked** (`BAKE_AGENT_CLIS=1`): an explicit knob for a deployment that wants a fast
    first start.
- **The version pins are the same build arguments on both routes**
  (`CLAUDE_CODE_VERSION`, `CODEX_VERSION`, … — the bump runbook is
  [10 §10.2.1](10-development.md)).
  - **Every pin is written to `/usr/local/share/agent-fleet/versions.json`**, whatever
    the knobs say. That covers the agent CLIs, the toolchains and the database servers.
  - The manifest is read by `GET /env/tool-versions` (Settings → Toolchains, "Tool
    versions"), the smoke test and the boot-install.
  - Two of the operations-tooling MCP servers **cannot be asked their version by
    running them**: `--version` starts one of them, and the other has no version flag.
    So their version is read from the installed package metadata instead
    (`toolSpec.PyDist`, `uvToolVersion`). **A new server of that kind must be handled
    the same way.**
- **Common tools** (`BAKE_OPTIONAL_TOOLS=1`, the default):
  - the Go toolchain (`GO_VERSION`, kept in step with `go.mod`);
  - build-essential and python3 (pip is allowed to install for the user);
  - git-lfs, tzdata and the usual command-line tools;
  - a pinned Debian Chromium with Japanese fonts.

  `BAKE_OPTIONAL_TOOLS=0` is the lean root filesystem for `native`: those tools are
  installed on demand instead (`install-chromium` and the like).
- **Chromium keeps its sandbox.**
  - The setuid sandbox helper is verified at build time. Every other setuid or setgid
    bit is stripped from the image.
  - Chromium runs with `--disable-dev-shm-usage`.
  - The docker runtime adds `SYS_ADMIN` to the bounding set so the helper can create
    namespaces; `dev` gets no effective capability. The ECS runtimes add none.
- **JDKs are outside the image**, in two roots:
  - a shared directory of Temurin JDKs, mounted read-only at `/usr/lib/jvm` on docker
    (⚠️ the JDKs' `cacerts` symlinks must be materialised when that directory is
    built, or the trust store is empty);
  - `~/.local/share/agent-fleet/jvm`, which `workspace-agent install-jdk` fills. On ECS
    nothing is mounted, so it is the only root there.

  `JAVA_HOME` follows the Settings → Toolchains choice, and the lookup prefers the
  workspace's own architecture (`jvmSearchDirs`). A major present in both roots resolves
  to the newer patch, so a re-run of `install-jdk` updates it (`javaHomeFor`; the
  entrypoint asks `workspace-agent java-home` rather than repeating the rule). Node is installed per version by
  `workspace-agent install-node` into nvm's layout.
- **Layer order**: the heavy, rarely-changing layers come first. The frequently-changing
  copies (the agent binary, the entrypoint, the plugin, the notes) come last, so a
  small fix does not bust the cache. `CMD` is the absolute
  `/usr/local/bin/workspace-agent`, so a copy in `~/.local/bin` cannot shadow it.
- **The entrypoint seeds only what is absent**:
  - claude's `settings.json` (the skip-permissions prompt, remote control, notifications,
    the rtk hook);
  - `~/.gradle/gradle.properties`, with conservative values for a memory-constrained
    host.

  After that the settings UI is the truth; forcing values on every start would fight
  it.
- **The entrypoint re-applies on every start**:
  - the opencode plugin;
  - opencode's `permission=allow`;
  - cursor's update channel;
  - kiro's auto-update switch.
- **Where a keep volume outlives the home** (`AF_WS_KEEP`: ecs-ec2, kubernetes), the entrypoint
  first links the top-level credentials into it, then runs `workspace-agent keep-sign-ins`
  (`internal/keepsignins`) for the sign-ins that cannot be a link. Add a new one there and to
  `homeKeepSignIns` in the CP; a test compares the two.
- **The workspace guide is distributed by the agent, not the entrypoint**
  ([decisions/0042](../decisions/0042-user-instructions.md)).
  - claude reads the image's managed policy, `/etc/claude-code/CLAUDE.md`.
  - `reconcileAgentInstructions()` merges the guide **between markers** into the
    `AGENTS.md` of codex, opencode, agy and muse, and leaves everything outside the
    markers alone. A plain copy used to overwrite the whole file on every start and
    wipe what the user had added.
  - copilot and kiro get a dedicated file (`agent-fleet-guide.*`).
  - **cursor has no local user scope and cannot receive it.**
  - The topic files (`workspace/notes/`) ship under `/usr/local/share/agent-fleet/notes/`
    and are registered as skills for claude, codex, opencode and muse
    (`fleetskills.Apply`).
  - ⚠️ `workspace/.dockerignore` excludes `**/*.md`. The guide, the topic files and the
    assistants' knowledge (the one `//go:embed` input) each need a `!` exception.
- **Timezone**: the toolchains setting `timezone` (default `Asia/Tokyo`) is exported as
  `TZ` by the entrypoint; an unknown zone warns and falls back to UTC. It takes effect
  on the next stop and start.
- **The user guide is mounted, or fetched**
  ([decisions/0064](../decisions/0064-docs-three-audiences.md)).
  - Every member gets the same tree: the `guide/` shelves and the root READMEs
    (`roots` in `control-plane/internal/guidestage`). The developer documentation
    never ships.
  - On docker and native the CP stages that tree (`guidestage.Stage`) and mounts it
    read-only at `/usr/local/share/agent-fleet/docs`.
  - The ECS tasks have no host path the CP can write, so the agent fetches the same
    tree at start instead. It calls `GET /internal/docs` (`control-plane/docs_bridge.go`)
    with a per-membership `AF_DOCS_TOKEN` (`docs_sync.go`).
  - **A mount always wins**: a non-empty docs directory is not fetched over.
  - The archive is not trusted:
    - regular files only;
    - no absolute or `..` paths;
    - caps on the file count and the total size;
    - it is extracted to a staging directory and renamed into place only when the gzip
      stream was read to the end, so a cut download never appears as half the docs.
  - The mount point is owned by `dev` in the image for that reason.
- claude updates itself only under `~/.local`; a baked copy stays fixed. A launcher left
  dangling by an old home path is repaired by the entrypoint.
- **Applying a change**: touching the image or the entrypoint means rebuilding the image
  and a stop and start of the workspace ([10](10-development.md)).

## 4.10 The browser manager

`BrowserManager` (`internal/browserx`) runs one Chromium process per workspace, started
lazily and driven over a CDP pipe. It owns an independent browser context and page per
browser id.

- **The surface**: `POST /browser/pages`, `GET` and `DELETE /browser/pages/{id}`, and
  the WebSocket `GET /ws/browser?id=`.
- **What it refuses**: the agent's own port, and any top-level navigation off loopback
  (`allowedTopLevelBrowserURL`). Subresources may go to ordinary external hosts under
  the workspace's egress policy, but never to the management endpoints: the container
  host aliases, the cloud metadata hosts, the CP, link-local addresses
  (`forbiddenBrowserResource`).
- **The wire protocol** (version 1) sends a `ready` frame first. After that come state,
  navigation, console and error messages as text, and **raw JPEG as binary**.
- **From the Console it accepts only** viewport (with pinch zoom), pointer, wheel, key
  and text, navigation, visibility and copy. **Raw debugging protocol is never
  exposed.**
- The user-visible ceilings are in [ref/limits.md](../../guide/ref/limits.md). The
  defaults can be tuned per workspace (`AF_BROWSER_MAX_FPS`, `AF_BROWSER_PAGE_LIMIT`,
  `AF_BROWSER_DETACHED_GRACE_SEC`, `AF_BROWSER_JPEG_QUALITY`). An idle Chromium is
  stopped after `AF_BROWSER_IDLE_SEC`.
- **The frame rate is enforced at capture, not merely by throttling the send.** The
  acknowledgement is delayed by a one-frame worker, so Chromium is limited at capture
  and encode rather than producing frames that are thrown away.
- The pipe has fixed message and queue limits (8 MiB per message; 256 events or
  32 MiB queued). **When a required event saturates them, the browser is terminated
  and the page moves to `crashed`** rather than growing the queue.

The details are [decisions/0018](../decisions/0018-container-browser-pane.md).

**Attaching to a Chromium someone else started** is a separate manager
([decisions/0038](../decisions/0038-chromium-attach-view.md)).

- The surface is `/browser/attach-targets`, `/browser/attachments*` and
  `GET /ws/browser-attachments`, behind the `attach_chromium` family of MCP tools.
- Control modes are `view-only`, `user-control` and `locked`. The MCP tool starts
  view-only, where the user's clicks do nothing; the HTTP handoff starts
  `user-control`.
- A target is identified by the GUID on the second line of Chromium's
  `DevToolsActivePort`, not by the port, so a reused port cannot silently attach to
  another session's browser.
- Detaching never closes the target.

## 4.11 tmux server scope, and isolating a second instance

> **Why this section exists.** During an integration test
> ([decisions/0008](../decisions/0008-antigravity-cli-agent-kind.md)), a second agent
> started on a different port **ran `kill-server` against the shared default socket**
> on shutdown. It **destroyed every unrelated running session, four times**, including
> the developer's own.

**The permanent fixes:**

- In production there is one agent per workspace, and it is the sole creator of the
  default socket's tmux server. The old shutdown relied on that. **The assumption breaks
  the instant a second instance exists** in the same environment.
- **`kill-server` is banned outright in agent product code.**
  - Shutting down kills **only the sessions this instance owns** — its own metadata
    intersected with what is live (`ownedLiveSessions`) — by exact target.
  - **A live session with no metadata of ours is not touched.** It is impossible to
    tell "another instance's work" from "an orphan that lost its metadata".
  - In production, killing the owned sessions leaves the server to exit on its own,
    which reaches the same end state as before.
- **All tmux execution funnels through `tmuxx.Cmd`.** Setting `AF_TMUX_SOCKET=<name>`
  sends every call to `tmux -L <name>`, a dedicated server isolated from the default
  socket **and from an inherited `$TMUX`**.
- Both rules are held by tripwire tests in `workspace/agent/tmux_guard_test.go`, which
  detect the banned call and any bypass of the funnel.

**How to start a second instance safely** (in-container tests, local debugging).
**Separate the socket, the metadata directory and the port, or it collides with the
real one**. Give it its own `HOME`, keep it off the shared CLI daemons, and start it from
an empty environment:

```sh
d=$(mktemp -d) && mkdir "$d/home"
env -i PATH="$PATH" TERM="${TERM:-xterm-256color}" LANG=C.UTF-8 \
  HOME="$d/home" \
  AF_TMUX_SOCKET=af-e2e-$$ \
  AF_SESSIONS_DIR="$d/sessions" \
  AGENT_ADDR=:7710 AGENT_TOKEN=test-token \
  AF_CODEX_APP_SERVER_DISABLE=1 AF_OPENCODE_SERVE_DISABLE=1 \
  ./workspace-agent
```

- **The socket**: ⚠️ without `AF_TMUX_SOCKET`, starting from inside a tmux pane (your
  usual development session) **inherits `$TMUX` and reliably targets the shared
  server**. That was the direct cause of the incident.
- **The metadata directory**: sharing it makes the second instance believe the real
  sessions are its own and **stop them on shutdown** (ownership is read from the
  metadata).
- **The port**: the agent binds `AGENT_ADDR` before any boot work and exits if it is
  taken, so a clash fails fast rather than half-starting.
- **The home**: the boot work rewrites files across the home. It migrates state,
  reconciles every CLI's instruction file, re-registers the status hooks, and renames
  the `af` MCP server in every CLI's configuration. A second instance on the real home
  rewrites the real sessions' setup.
- **The shared daemons**: at boot the Agent adopts a codex app-server already listening
  on its default address (`ws://127.0.0.1:7798`). It opens a writer connection and
  attaches its observer to every thread that daemon has loaded, including the real
  instance's sessions (measured: a second instance started without the flag observed five
  of them). The opencode serve daemon (`http://127.0.0.1:7799`) is reachable the same way
  once a Managed opencode session exists. `AF_CODEX_APP_SERVER_DISABLE=1` and
  `AF_OPENCODE_SERVE_DISABLE=1` keep the second instance off both. Terminal (CLI) codex
  and opencode sessions still run without them.
- **The environment**: `env -i` passes only the variables listed. Started from a
  session's shell, the second instance would otherwise inherit that shell's Control Plane
  URL and tokens (`AF_CP_BASE_URL`, `AF_MCP_TOKEN`, …) and CLI state directories such as
  `CLAUDE_CONFIG_DIR` and `CODEX_HOME`, which point back at the real instance's state
  whatever `HOME` says.
- Clean up with `tmux -L af-e2e-$$ kill-server`, **against your own socket only**.
  Typing `kill-server` against the shared one is forbidden.
- Tests isolate the same way. A test that runs tmux directly uses its own `-L` socket;
  a test that goes through product code sets `AF_TMUX_SOCKET` with `t.Setenv`.
