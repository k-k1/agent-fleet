# 0097. Retaining stopped sessions — the window stops deleting and starts shelving

English | [日本語](0097-session-retention.ja.md)

- Status: **accepted** (2026-09-20). Built in the same change. Every "exists" / "does not exist"
  claim was checked by grep against `b70737b6` merged with `origin/develop`, and the behaviour is
  pinned by `TestSessionLockSurvivesTTLSweep` — including the positive control that the test goes
  red when the archive write is mutated back into a delete.
- Number: 0096 is taken by another lane that has not merged yet, so this is 0097.
- Related: [0028](0028-deletion-lock.md) (the deletion lock reaches automatic deletion too —
  decision 4 removes one of its premises) / [0073](0073-session-spawned-sessions.md) decisions 6
  and 13 (the child-session budget, and archiving being a person's action — decision 1 leaves the
  budget's self-healing to this sweep) / the investigation is
  [docs/log/102](../log/102-session-retention.md)

## Context

A stopped (exited) session stayed in the list, and once `AF_SESSION_STOPPED_TTL` (7d by default)
had passed the listing handler deleted it, meta and all. Held against archive and delete, that
automatic prune did not fit.

**It was the only deletion in the product that skipped the safety net.** We declare that a
deletion always goes through the gz archive first (the header of `cleanup_ops.go`, the cleanup
modal, and the user guide's "you can get it back if you delete too much"), and the manual
`delete_session` does exactly that. The prune called `RemoveMeta` directly, and took
`MaybePruneWorktree` down with it on the same line. **The automatic path was more destructive
than the manual one, with no way back.**

**And it reclaimed nothing.** The prune removed the meta only: the transcript jsonl, the terminal
history, the handoff proposals, the marks and the cached translations all stayed
(`removeSessionSideFiles` is reachable from `?reclaim=1` alone). **The way back to the
conversation was destroyed while the data stayed on disk.**

**It also read backwards to the user.** The guide's table makes "stop" sound like the safest
thing and "archive" like tidying away, whereas in fact **archiving is what keeps a session
forever and leaving it stopped is what destroys it, irrecoverably, in seven days.** The figure 7
appeared nowhere a user could see.

The full comparison, and the four things that looked broken but were already handled (restore
resets the clock, the lock covers automatic deletion, the budget ignores archived children, the
CP quota counts only live ones), are in docs/log/102 §102.2.

## Decision

### Decision 1 — the window stops deleting; it moves the row to the shelf

`StoppedTTL` expiring now writes `Archived = true`. The meta and the transcript stay, and the
user restores it from the archive list. **No irreversible deletion happens in this product
without a person asking for one.**

The ground for it is counting what the automatic deletion actually bought. Two of the three
things are bought by moving alone; the third was never bought at all.

| What the automatic deletion bought | Does moving alone buy it? |
|---|---|
| The active list does not fill up with stopped rows | Yes (they go to the shelf) |
| A child session's slot frees itself | Yes (`countChildren` ignores archived rows, so the slot frees on day 7 — **the same moment as before**) |
| Disk reclaimed | **Never bought it** (the jsonl and the side files stayed) |

ADR 0073's "three things that free a slot" changes in **wording only** (TTL prune expiring →
auto-archive). **The refusal sentence "a child left stopped frees its slot in 7 days" stays
true**, at the same moment.

The clock starts where it started. While the workspace is down nothing stamps `StoppedAt`, so the
window opens when it next wakes and a `GET /sessions` arrives — the table in docs/log/75 survives
unchanged.

### Decision 2 — deleting is a person's action, and reclaiming always goes through the gz archive

The only thing that removes a session's substance (meta + jsonl + side files) is
`delete_session` (`DELETE ?reclaim=1`), which keeps bundling through `archiveSessionForDelete`
first. The cleanup modal's shelf is its one entrance. **"A deletion always goes through the gz
archive" becomes true without exception** — the automatic path used to sit outside that promise.

### Decision 3 — no clock on the shelf, and no `ArchivedAt` / `ArchivedBy`

The first proposal was two stages (auto-archive at 7 days, auto-reclaim 7 days later). It is not
taken, and not only because it contradicts decision 2: **it silently breaks what a manual archive
means.** A user archives a session because they want to keep it, and putting a clock on the shelf
**destroys the thing they deliberately shelved**. Saving that requires telling "arrived
automatically" apart from "a person put it here", which drags in an `ArchivedAt` stamp, a
migration for existing rows, and a guard against doing both transitions in one sweep. Dropping
the second stage **drops all of it**.

`Archived` stays the single bool it has always been.

### Decision 4 — a locked stopped row is exempt from the sweep itself

The deletion lock (ADR 0028) lets reversible operations through (halt / archive), so now that
this sweep archives, the lock does not have to refuse it. It still does, because **pinning a row
says "I want to keep seeing this"**, and the shelf is out of sight — moving it there defeats the
point of the pin. ADR 0028 decision 2 (make the lock reach automatic deletion) now **covers a
smaller set**: the worktree auto-prune and the manual deletions.

### Decision 5 — worktrees leave the sweep and belong to the cleanup modal's stage ②

The prune used to call `MaybePruneWorktree` on its way out. Deleting the working copy of a
session that is still restorable is the worse failure (restoring it leaves nowhere to work), so
the sweep does not touch working copies. Worktree removal is left to the cleanup survey that
already exists, where a person decides against a safety grade. **The price is that worktrees
accumulate more than before if nobody sweeps**, and we accept it.

### Decision 6 — put the seven days where a user can read it

Something automatic that a user cannot see is the same hole ADR 0073 refused as an "invisible
limit". The guide's "stopping and tidying up sessions" table says that a stopped row moves to the
archive when the window is up, and that **nothing removes it from there on its own**.

## Rejected

### Auto-archive at 7 days, auto-reclaim 7 days later (two stages)

The reason is decision 3. The essential defect is that a manual archive becomes time-limited, and
even with the extra field, the migration and the guard, **an irreversible deletion nobody asked
for merely moves seven days later**. The disk it reclaims is a new gain rather than the status
quo, because the prune never reclaimed any — and decision 2's manual path already offers it.

### Zero automation (do not even move)

A stopped child keeps holding its slot, and **a child cannot archive itself** (ADR 0073 decision
13 — archiving is a Console-only action by a person). If nobody opens the Console, the parent can
never `create_session` again. Taking this would mean dropping stopped children from
`countChildren`, i.e. re-deciding ADR 0073 decision 6, and undermining its ground that a stopped
child holds a conversation that can be resumed. That is outside this ADR.

### Route the prune through the gz archive and keep deleting

Inconsistency 1 is fixed, 3 is not. From the user's side a session still vanishes after seven
days, and **nothing tells them it went to the bin** (the bin lives inside the cleanup modal and
raises no notification). The shelf sits next to the list and has a restore path — a visible
reprieve is the cheaper answer.

### Reclaim the jsonl too, so the automatic deletion becomes a real cleanup

Disk goes down, but it is still an unrecoverable deletion performed automatically, and a more
thorough one. Inconsistency 2 was not "the automation is half-done" — it was a symptom of there
being no reason to delete automatically at all.

## Consequences

- **Worktrees stop disappearing on their own** (decision 5). What used to be dragged down with a
  stopped session moves to the cleanup modal's stage ②. It goes in the release notes as a
  behaviour change.
- **The shelf only grows.** Archived rows were already TTL-exempt and only grew, so this is not a
  regression, but it becomes the only thing that grows. The cleanup modal reclaims it.
- **A child's slot frees at the same moment as before.** The refusal text, the tool descriptions
  and `list_child_sessions` need no change.
- **Five comments stop being true** (the `StoppedTTL` doc, `countChildren`,
  `mcpListChildSessions`, the header and the archived branch of `session_cleanup.go`). Left
  standing, the next design builds on them — `cleanup_ops.go`'s "slot names get REUSED" is how
  ADR 0086 decision 3 had to be rewritten. They are fixed in the same change.
- **Two `clean.reason.*` strings** (ja / en), plus the user guide and `docs/build/04-agent` in
  both languages.

## Open

- **A shared session that gets shelved answers 409 `owner_session_archived` to its viewers.**
  While this was a deletion the meta disappeared outright, so what a viewer sees changes from
  "gone" to "the owner folded it away" — not a regression. Whether sharing should hold the sweep
  off (i.e. whether a share is a statement of intent to keep) waits on how sharing is actually
  used.
- **The shelf's inventory is invisible.** A count and a size in the cleanup modal would let
  someone decide to reclaim. Not in this ADR: decision 2's entrance already exists, so this is a
  display question, not a feature.

## Addendum (2026-09-23) — the cache of deleted sessions is the one delete without the gz archive

Decision 2 says a deletion always goes through the gz archive. PR #919 adds a delete that does
not: the cleanup modal's **"Cache of deleted sessions"** removes `~/.cache/agent-fleet/pasted/<sid>`
(files pasted or attached into a session), `pasted/chat-<id>` (the same for an assistant chat) and
`codex-view-image/<sid>` (images codex's view_image read) once nothing can refer to them.

**Why this is an exception and not a breach.** Decision 2 protects *a session's substance* — what
a restore brings back. These directories belong only to sessions that are already beyond restore.
There are two rules, one per kind of owner (`internal/sessionx/cache_orphans.go`):
- **A session's directory** (`pasted/<sid>`, `codex-view-image/<sid>`) is offered only when its UUID
  is in **no session meta** (live, stopped or shelved), **in no archive in the trash**, and **in the
  fork ancestry of no session in either**. A session name is a random slug that is never reused and the
  UUID is a pure function of (dir, name), so such a UUID can never be named again — except through a
  fork, whose copied history still holds its ancestors' pasted paths: a fork records every ancestor
  (`Meta.ForkSids`), and a claude fork made before that is covered by its `ForkFrom`, which is
  usually the parent's UUID (not once the parent's sid had drifted). A fork in the trash protects
  its ancestors too, since restoring it brings their paths back into use. Anything a trashed
  session could still need stays until that archive is purged. Without the session store (an
  unmounted volume, or a workspace that never had a session) no session folder is judged —
  every session would look gone — while chat folders still are. Paths a model copied into free
  text (a handoff prompt, say) are outside every rule here.
- **An assistant chat's directory** (`pasted/chat-<id>`) is offered only when the conversation store
  is there and the conversation file **provably does not exist** (ENOENT from a stat — any other
  failure keeps it). Chats are not sessions and have no trash — deleting a chat
  removes its file outright — so there is no archive to consult; a file that exists but cannot be
  parsed keeps its directory.
- A directory of any other name is never offered. Archiving the images instead would not work anyway: they do not compress, and a restore
reads a whole archive into memory.

**What still holds.**
- It is **a person's action**, like every other delete here: nothing removes these on a timer.
- It is graded **safe** because "provably done" is that grade's other half, and unreachable is
  provable. It is the only safe row that cannot be undone, so its action label, its reason and
  the confirm dialog all say so.
- The scan **deletes nothing it cannot prove unreachable**. An unreadable meta or archive stops it
  outright. A directory the walk could not read to the end — an I/O error, or the entry budget
  running out — is neither counted nor deleted. The states are reported apart, because they are
  fixed apart: a budget cut that still finished some folders marks the row partial (deleting them
  lets the next press get further); a cut that finished none — a folder too big to walk, or too
  many ahead of it — marks it stuck (the next press would stop at the same place; a person has to
  look); a read error marks it as having unreadable folders (those stay out however often it is
  surveyed); a missing session store marks it as having no store (session folders are not judged,
  chat folders still are); and session records plus trash too large for the budget mark it as
  unable to judge at all (tidying the trash is what helps). When several apply, the row names the
  one to fix first — unable to judge, then no store, then unreadable, then stuck, then partial —
  and still marks that part went unchecked. Both meta names protect a directory: the file name
  the paste endpoint keys by, and the name inside it that codex keys by.
- **It cannot act outside the cache.** The feature directory must not itself be a symlink, and it
  is pinned by file descriptor (`os.Root`) for the whole scan and delete, so a swap in between
  cannot aim the delete elsewhere. Symlinks further up (a `~/.cache` kept on persistent storage via
  `AF_WS_KEEP_DIRS`) are trusted: they are the workspace's own setup.
- **It is bounded.** One entry budget (500,000 by default) pays for everything — listing the cache,
  every meta and archive read for reachability, every entry walked (a chat check is one stat, paid
  with the listing entry it belongs to). Directories
  are listed at most 1,024 entries at a time and charged as they are read, so the budget bounds the
  work done, not a count taken after a directory of a million entries has already been read into
  memory. The cache is judged chunk by chunk, and a listing chunk never takes more than half of
  what is left, so a cut-off scan still yields the directories it finished; deleting them moves
  the next press further along. When it finished none, that is the stuck state above, not a
  promise of progress. A scan that
  runs out says so: the cleanup row is marked partial (or becomes a keep row if nothing could be
  decided), and a delete reports what it took so the next survey shows the rest.
- **It does not race a restore.** A restore reads the archive and stages the transcripts beside
  their destinations outside the cleanup lock, then — under it — checks that the archive still
  exists, places the staged transcripts and writes the metas back. A restore that lost to a purge
  has changed nothing and fails.
- **A restore never destroys and never overstates.** It removes or replaces nothing it did not
  create in that call. A transcript or a meta already at the destination is kept, never rolled back
  to the archived snapshot (restoring the same archive twice used to overwrite the turns taken
  since the first restore, and a lock set since); the meta is created only if absent, atomically. Placing is a hard link, which fails on an existing file, so one that appears
  mid-restore is kept too; there is no rename fallback, because a rename replaces. When a step
  fails — a transcript that cannot be placed, a meta that cannot be written — the restore stops
  there and reports it rather than claiming the session is back. It does not try to undo what it
  already placed (that would mean deleting a file another process may be appending to);
  restoring again is safe and finishes the job, and the Console says so (409 restore_incomplete).
  While a session of the archive is **half back** — a transcript at its path, no meta — **the archive
  cannot be purged** (409), because it is what keeps that session's cache reachable. A marker written
  before anything is placed records that a restore is under way; it is removed on success, and a
  failure that changed nothing leaves none. A marker alone never blocks: the purge checks for an
  actually half-back session, so an archive is only ever held for as long as that lasts — except
  one whose manifest cannot be read at all, which is kept, since nothing (restore included) could
  tell what it holds. The purge and the cache delete take the same lock. So a delete can never scan a session
  that is in neither place, and a restore that lost a race to a purge fails instead of bringing a
  conversation back without its files.

`generated/` is outside this: pictures are products, and they already age out after 30 days.
The Open item about the shelf's inventory is partly answered: Settings → Machine now shows the
trash's size and opens the cleanup modal.

## Addendum (2026-09-24) — the background's "only" was wrong; decision 2 holds from ADR 0101

The background says the auto prune "was the only delete that skipped the trash". At the same time,
`POST /sessions/{name}/stop` (the shell / ssm row delete, the bulk tidies, the image studio's switch) and
`DELETE /repos/{name}?prune_sessions=1` (cleanup ② and MCP `delete_worktree`) also forgot the meta and
skipped the trash, so decision 2's "true without exception" did not hold. The inventory is in
docs/log/115 §115.1.

[ADR 0101](0101-session-delete-via-trash.md) fixes it. There is now one route that forgets a session's meta,
`trashSession`, and it archives to gz before removing anything — decision 2 holds without exception from
there. Decision 5 (worktrees leave the sweep) now extends to a person's delete as well: deleting a session no
longer deletes its worktree (`MaybePruneWorktree` is gone), and deleting a worktree moves its stopped AI
sessions to the shelf.

## Addendum (2026-09-26) — the period is a user setting (#982)

The seven days were a deployment env var (`AF_SESSION_STOPPED_TTL`), so neither a member nor an admin
could move them without a redeploy. They are now a per-user choice in **Settings → Agents → Session**:
Default / 1 / 3 / 7 / 14 / 30 days / Off, stored in ui-prefs as `sessionStoppedArchiveDays`.

- **Precedence**: the setting, then `AF_SESSION_STOPPED_TTL`, then 7 days. "Default" stores 0, not 7,
  so the env var still applies to every user who never picked a period; a value no button produces
  reads as Default.
- **Per user, no admin bound.** The period decides when a stopped child frees its slot (ADR 0073), but
  that budget is per parent and belongs to the same user, so a long period only holds the user's own
  slots. An admin ceiling would need a new CP → Agent channel and has no case yet.
- **Off is allowed.** Decision 1 made the sweep non-destructive, so turning it off only lets the active
  list grow. The child-budget refusal and `create_session`'s description then stop promising that a
  stopped child frees its slot on its own.
- **Live.** `session.StoppedTTL()` is read on every list, so a change applies on the next list with no
  Agent restart. Shortening it moves the rows already past the new period to the shelf at once; the
  Settings note says so. Decision 4 (a locked row is exempt) is unchanged.
- Decision 6 now reads the figure off the setting: the refusal, the guide rows (ref/limits,
  admin/02-limits) and the member guide name where it is changed.

## Addendum (2026-12-17) — a booked usage-limit resume holds the archive back (#5483)

The sweep runs inside the list handler, and the Control Plane lists the sessions before it delivers
a usage-limit resume. When that list was the one that found the TTL up, it shelved the session it was
about to resume: the fire was recorded against a missing or archived target and the member was notified.

- **The archive waits, the booking is not cancelled.** An explicit archive cancels the resume, because
  a person put the session away. The TTL is nobody's decision about this session, so it gives way.
- **The wait ends with the booking.** The usage-limit sweep takes a booking that has run, was cancelled
  or is over off the episode, and the next list archives the session if it is still stopped. The stop
  time does not move, so the TTL does not start over.
- **The wait is bounded at 24 hours past the booked instant.** Some bookings are never settled by the
  sweep (an unfinished move, a spend limit, a kind or driver no longer watched, a Control Plane that
  cannot be asked). A day leaves room for the Control Plane to fire late after its own downtime. It
  bounds this wait only, not the booking: the sweep applies its own, shorter limit to a booking still
  pending past its instant (docs/log/47 §4-16).
- Decision 4 (a locked row is exempt) is unchanged.

## Addendum (2026-12-31) — a project's coordinator is not archived for its age (#7059)

A stopped session that is the current coordinator of a project ([0158](0158-projects.md) decision 9)
is left out of the sweep of decision 1, however long it has been stopped. Archiving it would end its
role, and a restore does not give the role back, so only a person archives it. Once another
coordinator has replaced it, or its project is deleted, it ages like any other session.
