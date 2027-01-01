# 0073. A session may steer only the sessions it started itself, and they are recorded under a new origin, `session`

English | [日本語](0073-session-spawned-sessions.ja.md)

- Status: **accepted and implemented** (2026-09-09; the implementation record is
  [87-session-spawn.md](../log/87-session-spawn.md), and the four follow-ups are
  [89-child-session-listing.md](../log/89-child-session-listing.md); amendments: `list_child_sessions`
  and `rename_child_session` in §3-b, the ordering of the title's two writers in decision 4,
  archiving in decision 6, the completion timestamp in decision 9, the handoff-proposal
  lineage in the terminology table and decisions 1 and 5). The design took two rounds of review by
  another session and the implementation a third (round 1: decisions 1, 4, 5, 6, 7, 10 and 11
  corrected, decision 14 and §3-b added; round 2: archiving and reservation in decision 6, the
  comparison unit in decision 7, splitting the two surfaces in decision 14, the rejection
  reasoning in decision 5, the test policy in §3-b; implementation review: decision 6's predicate,
  which value decision 7 compares, and the order the refusals run in)
- Related: [86-session-fleet-observe.md](../log/86-session-fleet-observe.md) (stage 1 — the test
  in §86.2, the leftovers in §86.9) /
  [0041-cross-session-messaging.md](0041-cross-session-messaging.md) (the additive-flag shape,
  decision 4 on leaving the arm alone, decision 5 on excluding shell, decision 6 on the envelope,
  decision 13 on intent) / [0029-usage-accounting.md](0029-usage-accounting.md) §6 (the provenance
  axis) / [46-usage-accounting.md](../log/46-usage-accounting.md) §2-c /
  [51-session-report-v2-ledger.md](../log/51-session-report-v2-ledger.md) (who owns the ledger
  and the arm) / [0056-tool-permission-choice.md](0056-tool-permission-choice.md) decision 1 (a
  session runs with permission prompts skipped by default) /
  [0069-image-generation-providers.md](0069-image-generation-providers.md) (the progress
  heartbeat and the measured per-kind ceilings) /
  [44-operator-interaction-graph.md](../log/44-operator-interaction-graph.md)

## Context

Stage 1 (docs/log/86) opened four observation tools to the session surface. What is left of the
request is **session steering**: the group around `create_session`.

The reason it cannot simply be handed over is not the individual danger of any one tool. It is
that the **three properties a session structurally lacks** (§86.2) are baked into
`create_session`'s own plumbing.

- `create_session` today stamps `origin=operator` and `origin_conv=convID()`. Called from a
  session that is **a lie — "an operator started this"** — and it breaks the axis ADR 0029 §6
  exists for: separating unattended spend from sessions a human opened.
- The idempotency key `CreateSessionKey(convID(), …)` includes the conversation. A session has
  none, so the first argument is empty and **two different sessions launching the same thing
  collapse onto one**.
- `report_to` is a conversation too, so it is empty as well: **a child's completion reaches
  nobody**. And with `report_to` empty the initial prompt is not recorded as an injection at all
  (`session_handlers.go:805,833`), while an empty `Source` reads as the user's own input
  (`session_injections.go:24`) — so **from inside the child, an instruction from its parent is
  indistinguishable from one its user typed**.
- `BridgeApprovalGate` (the approval on shell targets) is a no-op without a conv, so the gate is
  the same as not existing. A session additionally runs with permission prompts skipped
  (ADR 0056 decision 1).

`create_session` also has two properties no other tool here has: it **recurses** (a child can
start its own children) and it **actually consumes the shared, memory-constrained host**. Absent
limits designed in from the start, it must not be opened at all.

### Terminology: "handoff" names two different routes

This ADR always says which one it means. Conflating them collapses the reasoning behind
decisions 1, 4 and 5.

| Name | What it is | Origin |
|---|---|---|
| **fork (formerly "handoff")** | `HandleForkSession` (`session_handlers.go:964`) — branches directly off an existing session | `origin=handoff`, inherits `origin_conv` |
| **handoff proposal** | `propose_session_handoff`. **It starts nothing.** The user reviews it in the Console and launches it through the ordinary flow (`HandoffProposal.tsx:212` → `StartHost.tsx:94` → `useStartWork.ts:40,70` → an ordinary `POST /sessions`) | the source session's provenance is not passed, so `origin=user` (`session_handlers.go:467`) |

**Amendment (2026-09-10, docs/log/87 §87.18): the handoff-proposal row's Origin column is
corrected.** `origin=user` is **unchanged** — that part is still right. What is corrected is the
**lineage**: `origin_session` now carries the proposing session's name (see the amendment to
decision 1). "The source session's provenance is not passed" is still true of `origin` and is no
longer true of `origin_session`.

## Decision

### 1. Add a new origin, `session`, and an `origin_session` field

Add `OriginSession` (wire `origin_session`) to `session.Meta` and `session` to the origin
enum — an amendment to the frozen table in ADR 0029 §6, landing in the same commit as the code.

- **The server fills `origin_session` in, not the caller.** It resolves from the MCP server's own
  `AF_SESSION_NAME` (container env, not something the model can write), exactly as `peer_from`
  is handled. A value arriving on the wire is not trusted.
- `origin_conv` **stays empty**. Reusing it for the parent session name would need no new field
  and would put a lie into a frozen accounting dimension.
- **Only `origin` is baked into usage rows**; `origin_session` stays on the Meta. The axis
  ADR 0029 §6 needs is "unattended or human-opened", and `session` answers it. **Lineage is a
  question for the ledger and the fleet overview** (ADR 0041 decision 9 / docs/44).
- Only **two routes inherit it: recreate (`session_handlers.go:1251`) and fork (`:964`)**. Both
  already inherit `origin_conv`, and neither "the same slot again" nor "branched from there"
  changes where the work came from.
- ~~**A handoff proposal does not inherit** (see the terminology table).~~ Once the user launches it
  from the Console it is `origin=user`, and that is **correct** — it is a human-opened session.
  ~~What follows from the lineage ending there is decision 5.~~
  **Changed on 2026-09-10 — see the amendment below.**

#### Amendment (2026-09-10, docs/log/87 §87.18): three routes inherit, and the handoff proposal inherits `origin_session` only

**The inheriting routes are recreate, fork and the handoff proposal.** The proposal row is the one
that inherits one thing rather than two.

- **`origin` is not inherited; it stays `user`.** The user launched it from the Console, so that
  is simply the fact, and ADR 0029 §6's accounting axis does not move by one bit. The part of the
  line above that called this "correct" is still correct; only "the lineage ends there" is
  corrected.
- **Only `origin_session` is filled, with the proposing session's name.** This is precisely the
  shape decision 5 described as "technically available, since the two fields are independent".
  The reason it was not taken — stripping a session the user explicitly launched of the ability
  to spawn — is gone, because the lineage is now recorded **without** taking that ability away.
  That is what made decision 5's predicate a two-term one (see its amendment).
- **The motivation is the overview** (the left pane's "related sessions and worktrees"). Grouping
  by lineage shows nothing for the route operators actually use most — propose, then the user
  launches — because only `create_session`'s children carried a lineage at all.
- **"Never trust the wire" is met by other means.** Of the three routes this is the only one
  whose value arrives **from a browser** rather than from the MCP server's own `AF_SESSION_NAME`.
  Taken on trust, anyone who can reach the Console API could forge any lineage. So it arrives
  **paired with a proposal id, and is recorded only after that id is found on the proposing
  session's own file** (`HandoffProposalPath`). Proposals are stored per proposing session, so an
  id on that file is **proof that that session proposed this work** (naming another session's
  proposal id fails, because a different file is read). A pair that cannot be proved is **dropped
  silently** — the launch itself still succeeds, since a missing lineage is not a failed launch.
- **It does not become a child.** It spends no budget (decision 6), the proposing session cannot
  steer it (decision 4), and it does not appear in `list_child_sessions`. All three predicates
  require `origin==session`, which this `origin=user` row is not.

### 2. Generalize the idempotency key's namespace from the conversation to the caller

`CreateSessionKey`'s first argument becomes a scope string: the operator passes its conversation,
a session passes its own session name. **Building a key from an empty scope is refused** — let it
through and two sessions that launched the same thing collapse into one.

### 3. An independent `--fleet-spawn` flag, off by default

A conjunction with `--self-report`, the same additive pattern as `--chromium-attach` /
`--peer-messaging` / `--image-gen` / `--fleet-observe` (ADR 0041 decision 3). The ui-prefs key is
`sessionFleetSpawn`.

It does not ride on `--fleet-observe`. Stage 1's own description promises the user that
**"nothing that acts is added"**; piggybacking would silently withdraw that promise.

~~It does, however, **require fleet observation in the Console**~~ — the prerequisite itself is
gone (2026-09-09). It existed because `get_session_status` is the only way to watch a child, so
spawning with observation off would create sessions that could be started and then never looked
at again. **Observation then stopped being a setting at all**, and every session has
`get_session_status` (see the amendment in docs/log/86), so the prerequisite is permanently
satisfied and was removed from the UI and from `uiprefs.FleetSpawn()`. What the decision was
protecting — never being able to start something you cannot watch — holds more strongly than
before.

### 3-b. The ~~nine~~ ten tools stage 2 advertises (the whole set, by flag)

| Tool | Advertised by | Extra gate |
|---|---|---|
| `create_session` | `--fleet-spawn` | decisions 5, 6, 7, 8 (the pre-launch refusals) |
| `list_child_sessions` | `--fleet-spawn` | decision 4's predicate, as the row filter |
| `list_repos` / `list_models` / `get_agent_usage` | `--fleet-spawn` | none (reads for choosing where and which agent) |
| `get_session_output` | `--fleet-spawn` | decision 4 (children only) |
| `stop_session` / `stop_session_after_turn` / `resume_session` | `--fleet-spawn` | decision 4 (children only), decision 10 |
| `rename_child_session` | `--fleet-spawn` | decision 4 (children only) plus `title_set_by` (never reaches a title the user chose) |

**Amendment (2026-09-09, docs/log/89): `list_child_sessions` is the ninth.** Stage 2 shipped
with eight, and every tool that names a target took a name the caller could only have got from
one `create_session` result — so a compaction left the parent unable to name its own children,
and the instruction added with it ("before your last turn, name the children you left") became
impossible to carry out. It reads `GET /sessions`, which already computes live state per kind
and already drops archived rows and prunes expired stopped ones, and filters it by decision 4's
predicate. It is the only one of the nine that is not also an operator tool (the operator has
`list_my_sessions`), so it is also the only one whose call-side gate is the flag alone.

**Amendment (2026-09-11, docs/log/89 §89.11): `rename_child_session` is the tenth.** The reason
for it, and the ordering that makes the user's rename win, are in decision 4's amendment. It is
the SECOND tool with no operator counterpart, so its call-side gate is the flag alone, like
`list_child_sessions`'. Giving it `stop_session`'s `writeEnabled() || flag` instead lets a
`--write` assistant reach a route this server never advertises — and since `sessionDriveAllowed`
waves the operator through by design, rename any session in the workspace off a guessed name
(measured, docs/log/89 §89.11.3). It names a target, so `sessionDriveAllowed` runs behind that:
two gates, not one. **The test is renamed to `TestFleetSpawnAddsExactlyItsTenTools`** — the count
is in its name, so it moves again the next time the set grows.

- Stage 1's four (`get_session_status` / `get_session_usage` / `list_memos` / `add_memo`) stay on
  `--fleet-observe` unchanged.
- **Remove nothing from `TestFleetObserveDoesNotOpenOperatorTools`'s list**
  (`mcp_stdio_test.go:792`). That test looks at what observation advertises **on its own**, and
  `create_session` / `stop_session` / `resume_session` / `get_session_output` standing in that
  list is exactly the property stage 2 wants pinned (without `--fleet-spawn` they do not appear).
  Taking the ~~eight~~ ~~nine~~ ten (see the addenda above) out of the list is taking the property out of the test.
- **Add a test instead pinning that raising `--fleet-spawn` adds exactly those ten.** The pair
  keeps both halves: "observation alone does not open them" and "adding spawning opens these ~~eight~~
  ~~nine~~ ten and nothing else" (the test is named ~~`TestFleetSpawnAddsExactlyItsNineTools`~~
  `TestFleetSpawnAddsExactlyItsTenTools`).

### 4. A session may steer only the children it started

`get_session_output` / `stop_session` / `stop_session_after_turn` / `resume_session` pass only
when the target's Meta has **`origin == "session"` and `origin_session == the caller`**. The check
lives in a handler-side gate shaped like stage 1's `memoWriteAllowed()`
(`sessionDriveAllowed(target)`). The advertised tool set is the first boundary; this is the
second.

Both conditions are required so that **a fork successor (`origin=handoff`) is not a child**: a
fork is something a person performs in the Console, and there is no reason a parent should steer
it.

#### Amendment (2026-09-11, docs/log/89 §89.11): renaming joins the list, and with two writers on the title the user's wins

**`rename_child_session` (the tenth tool) is added under the same predicate.** A child gets
reused and its title goes stale, so what `list_child_sessions` returns and what the Console's
left pane shows both stop matching the work. It is the same kind of thing as listing, reading,
stopping and resuming — neither destructive nor irreversible, and only ever aimed at a child the
caller started — so **the decision's predicate is unchanged to the letter**: the gate is the same
`sessionDriveAllowed` as `stop_session` / `resume_session`.

**The title, alone among these, has a second writer: the user.** Nothing a person writes is on
the other end of the four existing tools (a process's life, a terminal's output). So the Meta
carries **`title_set_by` (`user` / `parent` / empty = the title the create carried)** and the two
writers are **ordered rather than arbitrated**:

- **The user's rename always lands, and it takes the title out of the parent's reach.** Both the
  rename dialog and the suggestion banner's accept write `user` — accepting is the user choosing
  that name.
- **The parent's rename only reaches a title nobody has set, or one it set itself.** Against
  `user` it is refused with 409 `title_set_by_user`, and the refusal **names the reason**: the
  caller is a model, and one that fails silently retries.
- **Clearing the title clears `title_set_by` too.** For the same reason it re-opens
  auto-suggestion: the session is back in the state a fresh one is in. **A parent may not send an
  empty title** — reverting to the auto label is the user's affordance, and an empty string from a
  parent means it lost the name rather than chose one.

**The refusal lives in the Agent (`SpawnRenameRefusal`)**, for this ADR's usual reason — an
invariant held only in the MCP layer is one anyone can walk around by replacing that layer — and
because **the Console writes the same endpoint**. Only the ownership question (who the caller is)
stays on the MCP side, the same split as stop and resume.

`title_set_by` rides the `GET /sessions` wire as well (spelled `titleSetBy` there: every key in
that family is camelCase, and a snake_case one would be the single exception in the contract
table and the Console's type). **Nothing in the Console's display changed** — it is carried
because a reader that can tell a name a person chose from one a parent wrote will be wanted, and
a field the CP's `sessionWire` does not declare is dropped in silence.

### 5. Depth is one generation *between human launches*

**A session whose `origin_session` is non-empty may not call `create_session`.** It takes a
single lookup of the caller's own Meta, walks no chain, and therefore does not break when a
session in the middle has been deleted.

The condition is "`origin_session` is non-empty" rather than "`origin == session`" because
forking a child produces `origin=handoff`, which would slip through. This is **deliberately a
different predicate from decision 4**: steering is narrow, recursion suppression is wide.

**"Grandchildren are impossible" would be false.** A child can call
`propose_session_handoff`, and once the user launches it from the Console the successor is
`origin=user` with an empty `origin_session` (see the terminology table) and may spawn again.

This is not impossible to close — it is **chosen not to be closed**. The two fields are
independent, so keeping `origin=user` (a human-opened session, which is what accounting needs)
while inheriting only `origin_session` is technically available and breaks no aggregate. It is
not taken because it would **strip a session the user explicitly launched of the ability to
spawn, merely because the proposal happened to come from a child** — and it would need lineage
plumbed through the proposal store and the Console launch flow.

So what this decision guarantees is not a tree depth but that **between one human launch and the
next, sessions alone can extend the chain by one**. Nothing grows without a person in the loop.

#### Amendment (2026-09-10, docs/log/87 §87.18): the predicate went from one term to two. The guarantee did not change

**"`origin_session` is non-empty" is no longer the depth question.** The amendment to decision 1
gives a session the user launched from a handoff proposal a lineage while it stays `origin=user`.
The check moved to `session.InUnattendedChain(m)` — **a lineage is present AND `origin` is not
user**.

- **The guarantee is unchanged, word for word.** Between one human launch and the next, sessions
  alone still extend the chain by one. What changed is only **what carries that decision**; the
  paragraph above about grandchildren, and its reasoning, still stand. **Gaining a lineage does
  not close the re-entry** — that a person opened it is independent of who suggested the work.
- **Of the two reasons given above for not taking this, one is void and one was paid.** "Strips
  the ability to spawn" does not happen, because the predicate has two terms. "Needs plumbing" was
  correct, and the plumbing was built: through the proposal store and the Console launch flow.
- **Fork asks the same question** (`forkLineage`). A fork of a child is `origin=handoff` with a
  lineage and still may not spawn. **A fork of a proposal launch inherits no lineage** — inheriting
  unconditionally would make it `origin=handoff` plus a lineage, which would **silently cost the
  fork a capability its own source has**.
- ⚠️ **Never write a bare `OriginSession != ""`.** The one-term spelling still reads as obviously
  right, so the question is sealed behind a single named predicate. For the same reason
  `handOverSpawnLineage` (decision 6) consults it too: clearing a lineage that holds no slot frees
  nothing and only forgets who proposed the work.

### 6. Three children per caller by default — a budget counting stopped children, but not archived ones

Count the children the caller **created** — `origin=session` with `origin_session` equal to the
caller — **whose Meta still exists and is not archived**, and refuse at three. Not `origin_session` alone: that would
also count a fork of a child (lineage kept, `origin=handoff`), and a fork is something a person
does in the Console, so charging it to the parent would let the user's own fork be the reason the
parent may not spawn. Nothing escapes there — a fork of a child cannot spawn either, because
decision 5's predicate reads the lineage, deliberately the wider one.

- ~~**Only deletion (`RemoveMeta`) frees a slot.** Archiving keeps the Meta and merely hides it
  from the active list (the `Archived` flag, `session_handlers.go:134`), and **there is a restore
  route**. Let archiving free a slot and the limit is beaten by folding up, spawning, and
  restoring.~~ **Amended 2026-09-09 — see the amendment below.**
- Counting "live children" fails too. `resume_session` (`mcp_stdio.go:2300`) and the auto-resume
  behind a peer send (`:1789` → `agentResumeAndSend:3246`) both hit `/start` directly and so
  **increase the number of running children without going through `create_session`**. Counting
  until deletion puts the only way to grow the set back inside create.

**A recreate stays one slot.** Recreate keeps the old meta (archived, restorable) and mints a
new one, and both inherit the parent — so left alone **one child costs two slots**, and a user
recreating their own child is the reason the parent may not spawn. Same objection that keeps
forks out of the count, so the lineage is moved to the successor once it has launched
(`handOverSpawnLineage`). **The consequence**: the replaced identity stays in the archive with
`origin=session` and no lineage, so **if the user restores it, it may spawn**. Reaching that
takes two deliberate Console-only human actions — recreate, then restore — so decision 5's "one
generation between human launches" still holds. It is not closed off because closing it would
mean keeping a slot charged to a session the user deliberately replaced.

**The slot is reserved, not merely counted.** Running the count under the same lock as the create
idempotency ledger (`session_idempotency.go:48`) is not enough: that ledger serializes one
idempotency key, so two concurrent creates with different content run before either Meta is
written, both see "two existing", and four land. Increment a per-parent counter under the
ledger's `begin` lock **before launching, and roll it back on failure**. What is counted is
"existing child Metas plus this caller's in-flight creates".

**Three is provisional, not a measured resource limit.** Until measurement replaces it, the number
goes into the refusal text so it never becomes an invisible limit.

#### Amendment (2026-09-09, docs/log/89): archived children stop counting

The original rule counted archived children so that "fold up, spawn a replacement, restore"
could not beat the limit. What it missed is that **the slot never comes back**. The stopped-session
TTL prune (`session.StoppedTTL`, 7 days by default) explicitly skips archived metas
(`if m.Archived { continue }` in the sessions listing), so **an archived child holds its slot for
ever**. Measured in one real workspace: 209 archived sessions. Under that, a parent that archived
three children can never spawn again — **the user who tidies up is punished hardest**, which is the
opposite of what the rule was for.

The loophole it was defending against is not shaped like one. Archiving is **not open to a
session** (decision 13), and restoring means finding one row among a couple of hundred in the
Console. Both ends are a person's deliberate action, which is precisely the ground on which forks
are kept out of this count and on which a recreate hands the slot to its successor: a person's
action must not spend a session's budget.

**So a slot frees on deletion, on archiving, and — for a child left stopped — when `StoppedTTL`
expires and the listing prunes its meta.** "Only deletion frees a slot" was wrong about the TTL
even before this amendment, and the refusal text, the tool descriptions and the Console note said
so; they are corrected (docs/log/89 §89.5).

**`handOverSpawnLineage` (above) stays, with a different reason.** The double count it was written
for no longer happens while the predecessor is archived. What it still prevents is the double count
that would come back **when the user restores that predecessor**.

#### Amendment (2026-09-10, docs/log/87 §87.16): the number is a setting now (1..6, default 3; 1..10 since 2026-09-24)

**Three stopped being a compile-time constant and became a setting** under Settings > Agents >
Session. The ground for it is what this decision already said about itself — **three is provisional,
not a measured resource limit** — and there is no reason to make someone rebuild the binary to
change a provisional number. **Making it configurable is not the same as having measured a safe
value**: nothing has been measured, and all that changed is who picks the provisional number.

- **The default is three.** No existing workspace changes behaviour. This runs the opposite way to
  docs/log/86 §86.10, so that amendment's "ignore the stored value outright" does not apply: as
  long as the default equals the old constant, a workspace with nothing stored behaves exactly as
  before.
- **The ceiling is six (`session.SpawnChildLimitMax`); unlimited is not on offer.** A live claude
  session measures 340-435 MB RSS and this host's cgroup is 10 GiB (docs/log/88 §88.9.2), so the
  host holds roughly 23. Six children plus their parent is seven, 2.4-3.0 GiB — under a third of
  the host, leaving room for the sessions the user opened themselves.

  **Amendment (2026-09-10, docs/log/87 §87.17): the count got measured. The numbers do not
  change.** The RSS sum above turned out to be an overestimate — PSS, measured under the same
  conditions, comes in lower. One parent's margin was bigger than the original estimate said, but
  the reason a ceiling is needed is that nothing bounds the number of parents (next bullet), and
  more margin per parent does not weaken that reason. **Measurement argued for changing neither
  the default of three nor the ceiling of six.**

  ⚠️ **The two numbers do not rest on equally strong ground.** What was actually run and measured
  is **one parent plus three children** — the worst case at the default of three. **The ceiling of
  six is an extrapolation** from a linear model fitted to those three (docs/log/87 §87.17.4). So
  **three rests on measurement and six rests on extrapolation from it**: neither is the
  "provisional value nobody measured" any more, but six must not be read as "measured." Limits to
  how far this generalizes (this one 10 GiB workspace, the claude kind only) are in
  docs/log/87 §87.17.6.

  **Amendment (2026-09-24): the ceiling went from six to ten (the default of three stays).** A
  user wanted one parent to run more than six parallel lanes. By the estimate above, ten children
  plus their parent is eleven agents, 3.7-4.7 GiB (the RSS sum, i.e. the overestimate) — under
  half of the host, still leaving room for the sessions the user opened themselves. ⚠️ **Ten is a
  further extrapolation than six, not a measurement.** And two parents at ten is twenty-two
  agents, level with the roughly 23 the host holds by the estimate above — the next bullet's "the
  workspace total is not bounded by this setting" applies in full. The user is the one who picks a
  number that high; a workspace on the default of three behaves exactly as before.
- **The reason a ceiling is needed is not running out of memory as such.** This budget is **per
  parent**, and nothing bounds the number of parents (two at six is thirteen agents). The
  workspace total is therefore not bounded by this setting at all, which is exactly why one
  parent's ceiling has to sit well below what the host can hold. On top of that, the whole point
  of `SpawnChildLimit` was to be **a number a refusal can name**. Offering "unlimited" would give
  that property back and return the ceiling to an invisible one — the host's OOM killer.
- **Out of range, wrong type and missing all fall back to the default** (`NormalizeSpawnChildLimit`),
  not to the nearest bound. The Console offers a fixed set of choices, so a value outside them can
  only be a hand-edited or stale ui-prefs, and "what the workspace does with no setting" is a
  better answer to that than a number nobody picked. Same rule as the other uiprefs accessors.

**The plumbing**: `session` is a leaf package and `uiprefs` depends on it, so it cannot read the
prefs itself. It takes the same **hook** shape as `mcpreg.PeerMessagingEnabled` — `uiprefs`'s
`init` wires `session.SpawnChildLimitPref`. The MCP server is a separate process from the Agent
but **the same binary**, so that `init` runs in both and the two ends cannot give different
answers.

**Nothing bakes the number in**, the same discipline as putting `StoppedTTL` into the refusal text.
There are three such places: the reservation and its refusal (`reserveSpawnSlot`),
`create_session`'s description, and `list_child_sessions`'s `slotLimit`. All three call
`session.SpawnChildLimit()` at the moment they need it — hold it in a variable and the next turn
after the user changes the setting names a ceiling that is not in force.

**Depth (decision 5) is deliberately NOT made configurable.** It is a different kind of rule. The
count is a provisional number about the host's resources; one generation is the design judgement
that **no shape may grow without bound with nobody watching**, which is not a resource question at
all. Making the two settings together would quietly withdraw decision 5, so it was confirmed with
the user and kept out of scope.

### 7. `worktree` defaults to true, and `worktree=false` is refused on another live session's directory

The operator surface defaults to `false` (a person can say "work right here"), but the session
surface defaults to `true`. Called with defaults otherwise, parent and child **share one working
copy between two agents** — precisely the accident the workspace policy forbids by name to every
session.

An explicit `worktree=false` is refused when another live session is working on the target.

- **What is compared is `dir`** — the working copy itself — and `subdir` takes no part in it: the
  same working copy is the same working copy whether the other session sits in `console/` or at
  the root.
- **The value compared is the RESOLVED `dir`**, the directory the session will actually run in.
  The create turns an empty dir into home and joins a relative one onto home, so **comparing the
  request as sent lets `dir: ""` walk past a session already running in home**. Symlinks are
  resolved too: letting two spellings of one directory read as different targets makes the check
  decorative.
- Stopped sessions do not count: what this guards is two processes running at once, not a quota
  (decision 6 has the other purpose).

**Amendment (2026-10-07, #1826): an explicit opt-in to share the PARENT's own working copy.** The
refusal above stays the default. The session-side `create_session` gains `allow_shared_working_copy`
(boolean, default false) for the case where parent and child are meant to work on one checkout (one
implements, the other reviews). The decision itself is not reversed:

- It is honoured only with `worktree=false`, and only when the resolved `dir` is the **parent's own**
  canonical working copy (compared canonically on both sides) **and the parent is live there now**:
  it must not be stopped or archived, and its stored `Dir` must itself be canonical. `Meta.Dir`
  keeps the launch spelling, so a parent started through a symlink that has since been retargeted
  cannot prove where it runs; it gets the normal refusal (the child's `dir` may still be spelled
  through an alias). Any other directory in use stays
  refused with the flag; with `worktree=true` the flag changes nothing, and the MCP tool says so
  instead of ignoring it. `worktree=false` alone is still refused, so a mistaken call cannot share a
  checkout silently.
- Depth, the child budget and the shell/ssm refusal are unchanged.
- The child's first instruction carries a standing warning: shared checkout, index and branch; no
  checkout, switch, stash or branch changes; stage and commit explicitly by path (a commit takes the
  shared index, so "commit only your files" is not enough).
- The child is launched through the canonical path, and the delete / branch-switch guards compare
  canonical paths, so an alias spelling cannot hide a live session from them once the session that
  used the canonical one stops.
- No "shared" marker is added to the session wire; no central (Settings) switch either. Both stay
  open until someone needs them.

**Amendment (2026-11-29, #5453): the opt-in also covers the working copy of one of the parent's
OWN children.** The target flow is an implementer child in a new worktree and a read-only reviewer
child in that same worktree, so the reviewer reads the implementer's tree (unpushed commits
included) without a second worktree, a second dependency install, or a push first. Only **whose**
copy may be shared changes; everything above stands.

- With the flag, the resolved `dir` (resolved physically: `link/..` is the parent of the link's
  target) may also be the working copy of a session that is the parent's own spawned child
  (decision 6's predicate: `origin_session` is the parent AND origin=session; a fork, a handoff
  launch or another session's child does not qualify), not archived, **live or stopped** (the
  reviewer may come after the implementer has stopped), whose stored `Dir` is spelled exactly as
  that directory on disk (absolute, clean, no symlink, no `..`), still exists, and is the root of a
  working copy (the top level of a git checkout, wherever it lives, or a space). Any other stored spelling
  cannot prove where that child runs, and a child in a folder inside a checkout would leave a
  stranger at that checkout's root outside the occupancy check below. Several such children of the
  parent in one copy coexist and are all named.
- The share is refused (409) when any **other** session is live at the copy's root or below it
  (the delete guards' own "may run in" predicate, so an alias or a subfolder of the same checkout
  counts): a stranger, or one of the parent's own children whose stored `Dir` does not prove where
  it runs (it would share the copy without being named or told). A Terminal session's
  liveness comes from one tmux session listing, not per-session reads that turn a failed query into
  "stopped"; a Managed one's from its handle. An archived session that still runs counts: archiving
  does not prove the process ended. It is also refused when the session list, a meta in it, or the
  tmux listing cannot be read, or git cannot say whether the target is a checkout's top level. When in doubt the answer is "busy". A deleted worktree is
  refused before the guard (the create's "dir does not exist"), and a `dir` that no longer resolves
  when the guard runs is refused rather than cleaned lexically. A copy that is not a qualifying
  child's goes on as without the flag.
- Depth and the child budget are unchanged: the reviewer is the parent's child and takes one of its
  slots; the implementer still cannot spawn.
- The reviewer's standing warning names the sibling(s) instead of "your parent", with the same
  rules; a sibling that was stopped when the guard decided is named as one that may be resumed into
  the same copy. Liveness is read once, by the guard, as for the parent's own copy.
- The sibling is a different session from the parent and cannot know a reviewer is in its copy, so
  the Agent tells it: a one-line `[agent-fleet:shared-working-copy]` notice naming the parent and the
  reviewer, recorded once the reviewer is started and published. It is the Agent's own notice
  (origin notice, as the stalled-tree notice), not a peer message from the parent, and it is typed
  only into a sibling that can take it now: running, idle, nothing to answer, no stop-after-turn
  armed, on two looks in a row. So it never starts a stopped sibling, never cancels an armed stop,
  does not depend on the parent still existing, and never sits in the pending-peer spool or a
  Managed runtime's held queue, where it would count as a message in flight: that keeps the
  parent's tree from reading as quiet to the stalled-tree watch, and holds a queue run open (up to
  the Control Plane's 15-minute bound on a peer message in transit). Until it can be typed it waits
  in its own record (`shared-copy-notice`), resumed at Agent boot. The record goes once every sibling
  is told, with the reviewer or the sibling (deleted or archived), or after 14 days; a record or a
  meta that cannot be read now is looked at again, not taken for gone.
- Resuming the sibling while the reviewer is live keeps it in the same copy on the same branch:
  nothing about the share moves either session.
- "Read-only" stays advisory, as with the parent's own copy: the reviewer's permission mode follows
  the user's per-kind default. Enforcing it per kind is out of scope.

**Amendment (2026-12-23, #5484): a launch in flight counts as an occupant.** The working-copy guard
reads sessions that are published and running, so it missed one that was still starting, and one
that started between the guard and the child's own launch. Every start already reserves its folder
against a delete, and the reservation now says which session it is for and where that folder was at
that moment, so a link re-pointed since does not move it.

- The spawn asks once more at the moment it reserves its own folder, in one step with the
  reservation: any launch the guard would have refused for that is in flight, or has ended since the
  guard began to read, refuses the spawn (409, the same `spawn_working_copy_busy`) before anything
  is started. Of two spawns into one free directory, one starts. This covers create, start, resume,
  fork, recreate, a driver switch and the boot-time reconcile, because all of them reserve.
- The worktree a spawn makes for itself is asked about too: another session can enter it by its path
  before the spawn does. The spawn is then refused and the worktree stays, since someone is in it.
- A share of a child's copy still lets the parent and the named siblings start or resume meanwhile.
  The successor of a recreated sibling is a new session nobody was told about, so it refuses. In the
  parent's own copy the guard does not look at who else runs there, and this does not either.
- A launch that failed refuses as well, so this refusal, unlike the others, says that the same call
  may be made once more.
- **A person's start is not refused.** A Console start may enter a copy where a session already
  runs, so one that comes after the spawn's reservation is the same case as one that comes after the
  child is up; refusing it for a second or two would protect nothing.

**Amendment (2026-12-24, #5484): a running session also counts where its process was
launched.** The guard compared the stored `Dir`, cleaned lexically and resolved now, so a session
started through a link vanished from the folder it runs in once the link was re-pointed, and one
spelt `link/..` was looked for only in the link's own parent.

- A running session is counted in the root recorded at its launch (`Meta.LaunchRoot`) **as well as**
  wherever its `Dir` may lead: when in doubt the answer stays "busy". The recorded root does not
  replace the `Dir`, because its write can fail and a stale one would hide the session. The
  guards of a delete and of a checkout do the same (`gitx.LiveIn`).
- `link/..` counts in both places it can name, the parent of the link's target and the link's own
  parent, for a running session, one still starting and the spawn itself. Which one a process enters
  depends on its subdir and its CLI.
- A share is granted only for a `dir` that names one folder. A `link/..` that can name two is refused,
  naming both, so the caller passes the plain path of the one it means.
- A stopped session is judged by its `Dir` alone, since its next launch follows it.
- A parent, or a running child, whose recorded root is another folder than its `Dir` is no basis for
  a share, even if that `Dir` is canonical now.
- Not covered: a shell records no launch root, so one started through a link that is re-pointed
  later is still judged by where the link leads.
- The shared-copy notice and the stalled-tree notice reach a Managed session through its live handle
  only. One stopped between the readiness look and the send is not started by them, and one whose
  folder is being deleted takes no new turn; the notice is retried. The `af-mcp-missing` notice uses
  the same path and is retried in that case too.

**Amendment (2026-12-24, #5484): a restart does not repeat the shared-copy notice.** The Agent sends
the notice and then takes the sibling off the record. One that died in between told the sibling
again after its restart.

- The notice carries an id, `[agent-fleet:shared-working-copy id=<reviewer>]`. The reviewer's name is
  the record's key, so the id survives the restart, and a sibling gets one notice per reviewer. What
  is recognised is the notice's opening, the tag and the words naming the parent and the reviewer,
  since the bare tag can be quoted by someone telling the sibling about it.
- The receiving side answers whether it arrived. For a record an earlier Agent queued, the sibling's
  own conversation (its user turns, and input still queued for it) is searched for the id before the
  send, and a sibling that has it is taken off the record. A sibling that became busy during the
  read is left for a later look. Nothing is read for a record the running Agent queued itself.
- Rejected: a mark of the Agent's own. Written before the send, it loses the notice to a crash in
  between; written after it, it is the window being closed. A Managed runtime's `ClientMessageID`
  ledger has the first problem, since codex, opencode and muse record an id when they accept it.
- A conversation that cannot be read holds the notice back for ten looks, or until the last hour of
  its 14 days, and then it is sent: told twice is better than never told. A kind that reports an
  unreadable log as an empty one is told at once.
- Still told twice when the Agent died before it updated the record: a notice an Agent from before
  this change sent without an id, and one whose opening an update reworded. The raw log is not
  searched for either: without the parser, an agent's quote of the notice looks like its receipt.
- **Known limit:** input to a running Managed session reserves its folder as a start does, so a spawn
  into that copy that is deciding at that moment, with the session stopped before the spawn
  reserves, is refused once although the copy is free. The refusal already says that the same call
  may be made once more. Telling input from a start needs every driver to report whether its resume
  started anything, which is more than one repeated call is worth.

### 8. `kind=shell` and `ssm` are refused

The reasoning of ADR 0041 decision 5. Launching a shell is arbitrary command execution, and a
session that has read a poisoned repository must not be able to run arbitrary commands elsewhere.
`BridgeApprovalGate` is a no-op without a conv, so **the approval gate that exists on the
operator surface does not exist on the session surface**.

### 9. Completion comes back by the parent polling, with the child's `intent=answer` envelope as an optional aid

- `report_to` **stays empty**. No session-addressed report channel is created — ADR 0041 rejected
  exactly that ("a report is addressed to a conversation, not to a session"), and it would break
  who owns the arm (docs/log/51).
- The primary route is **the parent polling `get_session_status`**. ~~That is what decision 3's
  prerequisite is for.~~ → The prerequisite went away on 2026-09-09 (decision 3's addendum): every
  session has `get_session_status`, so this route is open regardless of settings.
- As an aid, **only when peer messaging is on**, `create_session` appends one line to
  `initial_prompt`: when you are done, send the parent (named) one `send_to_peer_session` with
  `intent=answer` (argument `report_back`, default on; nothing is appended when `initial_prompt`
  is empty).
- **The arm is never touched** (ADR 0041 decision 4). `answer` is a protocol terminal
  (decision 13), so the line cannot produce a reply loop.
- The server appends the wording rather than **asking the model to write it**, so whether the
  report arrives does not depend on the caller's prose.
- The provenance of that initial prompt, appended line included, is decision 14.

**Amendment (2026-09-09, docs/log/89): the polling route carries a completion timestamp.** The
weakness of "poll `get_session_status`" is that idle means both "finished" and "started and never
given anything", and a machine idle is not a semantic completion — a child goes idle at the end of
every turn (docs/log/51 exists because of that gap). `list_child_sessions` therefore carries
`lastTurnEndAt` per row: the moment that child's newest turn ACTUALLY ended, taken from the one bit
the status store raises only on a real end of turn (`status.SessionStatus.TurnEnd`) and never on an
idle nobody can explain. It is empty rather than guessed, so `idle` with a timestamp and `idle`
without one are finally different answers.

**Amendment (2026-09-10, docs/log/89 §89.8): the listing poll records the end itself.** When the
amendment above was written, `MarkTurnEnd` was fired from `DriveState` alone, so a child driven in
its TUI on the four hook-less kinds (agy / copilot / cursor / kiro) carried **no `lastTurnEndAt`
until somebody called `get_session_status` on it** — invisible to a parent that only polls the
list. Closed by separating "record WHEN the turn ended" from "fire the notification and the
operator's completion report". The source moved from the write time of the `TurnEnd` bit to a pair
split off from it: `status.SessionStatus.TurnEndAt` for an end something settled, and a store of
its own for an end a poll merely observed. What it means as evidence is unchanged — only a real
end of turn writes it, an idle nobody can explain does not, and the next turn retires it.
**The read route still has no side effects**: recording leaves the state machine untouched, so the
notification and the report are still fired by `DriveState` alone, exactly once.

**A server-fired completion notification was considered and rejected** (docs/log/88 §88.6-1).
af's only route into a session is typing into its TUI, i.e. starting a turn — so it would save the
child one turn and unconditionally spend one of the parent's, and delivery resumes a stopped
parent, making "the parent wakes up every time a child finishes" the default. Detection is worth
having; delivery is not. A row on a list the parent already polls costs no envelope and no wake-up.

### 10. A session-issued `stop_session` does not send `disarm_report`

The operator's `stop_session` sends `disarm_report:true`, which means "the operator withdrew its
own instruction". **A parent folding up a child does not withdraw the operator's instruction.**
Omitted, the field defaults to false (`session_handlers.go:1064`), so the session surface simply
does not send it.

**"Does not change the arm" and "has no effect" are however different claims.** Stopping a session
puts an existing report for it on hold (`chat_report_reconcile.go:186,236`). If the operator had
given that child an instruction, the parent folding it up does not lose the report but **delays**
it. The claim is "it does not rewrite the arm", not "nothing happens from the operator's side".

### 11. `create_session` emits a progress heartbeat

`create_session` costs at worst 40 s (the POST) plus 45 s (waiting on the idempotency lookup)
(`agentCreateSession:3119`), which exceeds **opencode's 60 s per-call ceiling**. Reuse
`startProgressHeartbeat` (a `notifications/progress` every 10 s), added by ADR 0069.

There are two clocks to keep apart: **the Agent-side HTTP timeout** (`agentDo`'s default 15 s,
`mcp_stdio.go:3062`; 40 + 45 s for create alone) and **the ceiling a client allows one
`tools/call`**. The latter differs per kind and is measured (ADR 0069 §231): claude does not count
progress towards a timeout, codex is covered by the `tool_timeout_sec=600` stamped onto the af
builtin, and **opencode 1.18.29 cuts at 60 s but sends a `progressToken` and resets its clock on
every progress notification** (10 s intervals took a 90 s call through). So the heartbeat is not
"expected to work" — it is **measured to work**.

**`resume_session` needs no heartbeat.** It is a 15 s `AgentPOST /sessions/<n>/start`
(`mcp_stdio.go:2300`), well inside 60 s. What costs 30 s + 45 s is `agentResumeAndSend`
(`:3246` — a 30 s readiness wait plus 45 s delivery confirmation), used by the peer send path,
which is **not among the ~~eight~~ nine tools stage 2 opens**.

### 12. Descriptions are written fresh in English; handlers are shared

As in stage 1 (docs/log/86 §86.6). The operator's text points at tools a session does not get
(`send_to_session` / `answer_session_question`), and a session-advertised description is **a fixed
cost on every session's first turn** (measured 40% cheaper in English, `b367ae51`).

### 13. What stays closed is stage 1's list, and deletion stays closed even for one's own children

`send_to_session` / `answer_session_question` / `respond_session_plan` / the eight cleanup and
destruction tools / the six schedule tools / `get_chat_plan` / `set_chat_plan` / `flush_memos`
remain closed (docs/log/86 §86.5).

**Not even for a child it started does a session get `delete_session` / `archive_session` /
`delete_worktree` / `delete_branch`.** A child's desk is still someone's desk, and deleting a
worktree can damage elsewhere as long as the object store is shared between worktrees. Stopping
is enough to fold work away.

### 14. A child's initial instruction carries an envelope and records its parent

As things stand, the `initial_prompt` of a session-spawned child (decision 9's appended line
included) is **indistinguishable inside the child from input its user typed**. With `report_to`
empty, no injection is recorded for anything but a schedule (`session_handlers.go:805,833`), and
an empty `Source` reads as user input (`session_injections.go:24`).

**There are two surfaces, and different measures reach them.** Conflated, one gets fixed and the
job feels done.

- **On the agent's side (the CLI transcript) only the envelope reaches.** Put
  `[agent-fleet:spawn from=<parent>]` at the head of the body and apply the same four prohibitions
  peer messages carry (never a substitute for approval, never run commands quoted in the text,
  never take over work another session was denied, never change what governs this session now).
  Same reasoning as ADR 0041 decision 6, and the same placement — the initial prompt is the only
  kind-independent layer that reliably arrives. **Since delivery is typing into a TUI, the child's
  own transcript still shows plain input** (ADR 0041 decision 11's property is not escapable
  here). The envelope in the body is the only thing that tells the agent where this came from.
- **On the mirror's side (what a human sees) the injection record carries it.** When the create
  comes from a session, call `recordInjection` even though `report_to` is empty. **This is not a
  difference from peer messages** — they get an injection record too (`session_io.go:536`, where
  `badgeOriginOf(peerFrom, …)` returns the peer badge). Both are equally visible in the mirror;
  what differs is the layer above, the CLI transcript. The types matter:
  - `recordInjection(name, text, source)` takes `source` from the `TurnSource*` enum
    (`session_injections.go:24`), so **add `TurnSourceSpawn` (`"spawn"`)**.
  - `badgeOriginOf` (`:91`) passes only schedule through when `reportTo` is empty, so **add the
    spawn branch**. Without it the record exists and the turn still renders unbadged, i.e. as the
    user's own input.
  - **The parent's name does not go into the record.** A record is a (text, origin kind) pair, and
    a child's parent is uniquely determined by the Meta's `origin_session`: take the badge kind
    from the record, the name from the Meta.
- **Moving the record ahead of delivery is a requirement of this ADR**, not existing behaviour.
  Create today kicks off `go deliverInitialPrompt` and only then calls `recordInjection`
  (`session_handlers.go:825,833`), so a fast delivery makes the turn appear before the record and
  **it settles unbadged**. The send path already records before typing (`session_io.go:531`);
  create is brought into line with it. The record is keyed by text and matched to the turn when it
  appears.
- **The grounds are the missing provenance itself.** Whether it goes as far as permission
  laundering (a session that was denied something getting a child to do it) depends on model
  behaviour and is speculation. What is demonstrated is that the provenance is lost, and that is
  reason enough to close it.

**Amendment (2026-12-31, #7059): a child of a project's coordinator can belong to the project.** When the
parent is the current coordinator of a project ([0158](0158-projects.md) decision 4) and the child's
working copy is, or hangs off, a repository of the project's list, the child records the project and the
project's text stands between the envelope and the task. The Agent derives this from the parent and the
directory; `create_session` has no argument for it, and naming a project is still refused. The envelope
stays the first line. Everything else in this record applies to such a child as to any other: who may
steer it, the budget and the depth. When the project cannot be read, the child is not started. The first
prompt of a child that joins is stored, so the member can have it sent again when it did not arrive.

## Rejected alternatives

- **Let `report_to` carry a session name.** ADR 0041 already rejected this. A report is addressed
  to a conversation; a session-addressed channel gives the arm two owners.
- **Reuse `origin_conv` for the parent session name.** It saves a field and puts a lie into a
  frozen dimension: `by=origin_conv` would then mix conversation names with session names.
- **Inherit only `origin_session` through a handoff proposal, closing grandchildren completely.**
  `origin=user` can be kept, so no aggregate breaks and **it does work technically**. It is not
  taken because it strips a session the user explicitly launched of the ability to spawn merely
  because the proposal came from a child, and it needs lineage plumbed through the proposal store
  and the Console launch flow (decision 5).

  **Half of this was taken on 2026-09-10.** The lineage half is in (see the amendment to
  decision 1; the plumbing was built). **Closing grandchildren completely was not taken** — the
  reason for rejecting it, stripping the ability to spawn, is gone now that the depth predicate
  has two terms and does not count an `origin=user` lineage, so the ability is untouched (see the
  amendment to decision 5).
- **Count the limit over live children / let archiving free a slot.** The first fails because
  `resume_session` and the peer auto-resume add running children without going through create; the
  second is beaten by folding up, spawning and restoring (decision 6).
- **Count just before the create instead of reserving.** The idempotency ledger serializes one key
  only, so concurrent creates with different content cannot see each other and overshoot
  (decision 6).
- **Ride on `--fleet-observe`.** One switch, and decision 3's prerequisite is satisfied for free —
  but users who already turned it on **grow the right to start sessions with no notice**.
- **Derive the depth and count limits from measured resources.** An invisible limit gives no
  reason when you hit it. Refuse on a fixed number and put the number in the refusal.
- **Put an approval gate on the launch.** Without a conv `BridgeApprovalGate` is a no-op, so it
  only feels like a gate — the same shape of failure ADR 0041's addendum recorded for the env
  block.
- **Inject the child's completion straight into the parent's transcript.** The only injection
  route is typing into a TUI, and the receiving side cannot tell it from ordinary input
  (ADR 0041 decision 11). A peer envelope at least carries its provenance in the text.

## Consequences / open

- **`session` has to be added to the origin in four places** (in the same commit as the code):
  ADR 0029 §6's frozen table, `session.ValidOrigin` (`session.go:59` — miss this one and `session`
  silently degrades to `user`), the Console's frozen order table (`usage/colors.ts:86`), and the
  ja/en usage labels (`locales/ja/usage.ts:127` / `locales/en/usage.ts:128`).
- **Lineage through the Meta lasts only as long as the Meta does.** `RemoveMeta` (the delete route,
  `session_handlers.go:1035`) takes `origin_session` with it and the parent is unrecoverable. The
  `origin` baked into usage rows survives, so **"this was unattended spend" remains and "whose
  child it was" is gone**. Durable lineage would need another home (a ledger); this ADR does not
  take that on.

  **Amendment (2026-09-10, docs/log/94): the call stands, but its price is now visible.** The left
  rail nests worktrees by lineage and draws one colour per family, so **deleting a single session
  takes the nesting and the colour of its children with it, there and then** (the children stay;
  with no parent they fall back to the group's root). What this bullet described as a ledger
  question is now something **the user can see**. Not building the ledger is unchanged — betting on
  the overview being drawable within the retention is this ADR's position — but **the order things
  are cleaned up in now shows up on screen**, and that is worth recording.
- **The docs/44 overview can draw lineage by reading `origin_session`** (within that retention).
  Adding `kind:"spawn"` to ADR 0041 decision 9's `DispatchEntry` is not taken up.
- ~~As in stage 1, **firing has not been confirmed on a real session**. The descriptions are written
  to specify *when* to call, so it is worth confirming a real session calls them.~~
  → **Done on 2026-09-09** (docs/log/87 §87.15). `report_back` was honoured **3/3 (100%, n=3)**.
  ⚠️ **n=3 is not "the firing rate was measured"** — what was confirmed is that a real session calls
  them at all, not how often.
  → **n raised on 2026-09-11** (docs/log/87 §87.19.4). Against the launch-time line the cumulative
  score is **8/8** (claude 5, codex 2, agy 1; every task a 30-second read-only one). ⚠️ When the same
  line is appended to a later peer `request`, it is **6/10** — the envelope's `reply=only-if-blocked`
  wins over the body, as designed. Read `report_back` as a number about the **launch-time line only**.
- Cleaning up children that outlive their parent stays with the user (decision 13). ~~Decision 6's
  budget is a count over a caller's children, not a reservation, so~~ Decision 6's budget is a
  reservation, but the parent holds it, not the child (`reserveSpawnSlot` counts under the parent's
  name; a child's Meta carries no slot), so **when the parent goes, so does the limit**. The
  conclusion stands; only the wording predated round 2 (reservation).

## Note 2027-01-01: a paused project refuses its sessions' messages ([0158](0158-projects.md) decision 15)

While a project is paused, a session of it, or a child of one, neither gets a message from another session nor sends, starts or
resumes one. The sender is told (`409 project_paused`). A message that was queued before stays queued, also after the pause, until the
member takes it up; one sent after the pause waits behind it (`blocked_on: "paused"`).

## Note 2027-01-01: where a project's coordinator starts a child ([0158](0158-projects.md), #7625)

The current coordinator of a project is held to more than decision 7: a child of it starts only in a new worktree of a repository on the project's list (an SVN working copy of the list is used in place), and the one shared copy it may enter is that of a child it started. Its own folder is not shared. Every other session follows decision 7 as before, and so does a coordinator once it is replaced.

## Note 2027-01-01: a parent archives a finished child, and a cap on starts (#7101)

Decision 13 gave archiving to the member alone, and the 2026-09-09 amendment of decision 6 rested on that. Both change by the owner's decision: a parent archives a child it started (`archive_child_session`), and the slot frees as for any archived child. It cannot restore or delete one.

- The judgement is `POST /sessions/archive-stopped`'s, under the same lifecycle gate, plus: the child is the caller's own, it finished its last turn, nothing is queued for it, it has no children of its own that are not archived, it is not a coordinator, and the member has not restored it from such an archive.
- **Managed children.** That route treats a Managed stop as unprovable. A parent's request accepts one that a halt found idle after an ended turn, with nothing running or queued in the handle (`Meta.FinishedStopAt`). The mark is all that counts for a Managed child, and it is written only by a halt that holds the session's exclusive gate, so no input arrives between the look and the stop; a new process clears it. A halt in mid-turn, an Agent that lost its handle, a halt the Agent makes for its own reasons (a move, a route switch, a spend cap) and a stop made before this change leave no mark, and the child stays the member's to archive.
- **Whose child.** The rule binds the MCP tool, which names its own session. The route takes the parent's name on trust, like every route behind the Agent's token.
- **The brake.** A session starts at most 30 sessions between two messages of its member (`Meta.ChildStarts`). It survives a restart, a fork and a recreate, and archiving does not lower it. Only input attributed to the member resets it: never a peer message, a watch, `/mcp`, a queue or a schedule.
- **A restore** is the member's act: it always succeeds, the child takes a slot again even above the limit, and the parent cannot archive that child again.

## Note 2027-01-02: three levels in a project (#7626)

Decision 5 lets sessions extend the tree by one generation. By the owner's decision a project has one more: coordinator, repository session, worker. The depth is fixed and no setting; outside projects nothing changes.

- **Who may start.** A session the coordinator started into its project gets `Meta.RepositorySessionOf` at that create, and only there. The depth rule lets such a session through while it still belongs to that project, the project exists, and the record of the session that started it can be read and is no child itself. A missing or unreadable record refuses. Recreate carries the mark to the successor; fork and move do not.
- **Starts.** The cap of #7101 is counted on the root: the project's current coordinator, or the one that started the repository session while there is none. One lock covers the reservation, and only the member writing to that root resets it.
- **After a change of coordinator** the repository sessions keep their right. Steering, stopping and archiving follow the lineage as before (#7101), so the new coordinator may do none of them to those sessions; the old one still can, and the member.
- **Seeing.** `list_child_sessions` shows a coordinator the workers under each child, state only.

## Note 2027-01-02 (later): what the review of #7626 changed

- A move keeps an unattended lineage, as a fork does: its route asks for no proof of a person, so a moved child would have become a session of the member's own.
- A change of coordinator takes the count of starts over to the new one.
- A parent's archive is decided with the reservations held still, and a reservation judges the depth again and refuses an archived session.

## Note 2027-01-02 (third): #7626 review

The count of a project's tree is stored under the project. The count on a coordinator's record, which no release has carried, is not taken over: it starts at zero once after the update. Only a message to the current coordinator counts again; without one the refusal asks for a coordinator. A child of a project given no task gets the block with an opening of the Agent's own.

## Note 2027-01-02: the member's session limit covers what sessions start (#7628)

Decided by the owner on 2027-01-01. The child cap (decision 6) bounds one parent, not a Workspace. The member's concurrent-session
limit now also applies to starts that the Control Plane does not see.

- The Control Plane owns the number and serves it (`GET /internal/session-limit`, token `AF_SESSION_LIMIT_TOKEN`, 0 for none and for the
  native runtime). The Agent pulls it every minute, and again before it refuses.
- The Agent judges and reserves in one step, for every launch, so that two starts cannot take the last place. It refuses a create (a
  schedule's excepted, as before), a tool's or automatic `/start`, and input to a stopped Managed session that the member did not type
  (`429 quota_sessions`). The member's own Start and typing go over the limit, as resuming always has in the Console.
- **Unknown is no limit**: an older Control Plane, an unreachable one before the first answer, and a deployment without the bridge keep
  the earlier behaviour. A failed pull keeps the last answer. This matches the Control Plane's own check, which passes when it cannot count.
