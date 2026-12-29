# 0029. Usage accounting — keep one token ledger, broken down by feature

English | [日本語](0029-usage-accounting.ja.md)

- Status: **adopted (P0.5–P4 implemented; P5, the MCP tools, and beyond not started)** (2026-07-26).
- See also: the design and the measurements proper are in [docs/46](../log/46-usage-accounting.md).
  [0016](0016-i18n.md) (Console wording is in both ja and en), [0021](0021-scheduled-execution.md)
  (`source=schedule` — the primary source for this ADR's `origin=schedule`). Numbers 0022 (agent
  memory versioning, on the unmerged `temp/s7in3bh`) and 0027 (the operator↔session interaction
  graph, on the unmerged `temp/sjoad3a`) were taken, so this is 0029.

## Context

The fleet fires LLM calls outside interactive sessions too (assistant chat, handoff summaries,
title suggestions, branch-name suggestions, reply suggestions, the automatic turn on a completion
report, bridge replies). These are **entirely unmeasured today**, and measuring them showed the
intuition "it's haiku, so it's noise" to be wrong (one title suggestion is 16k input tokens and
$0.023 — docs/46 §0). We keep one ledger that lines up what each feature costs on a single scale.

## Decision

### 1. One ledger row = one LLM call (or one folded-in logical turn of a session)

**No content is ever recorded** (token counts and metadata only). This is non-negotiable. Storage
is `~/.local/share/agent-fleet/usage/raw/YYYY-MM-DD.jsonl` (append only, rotated daily).
`~/.local` survives a workspace recreate.

The wire shape of a row (frozen) — the meaning of each field is in docs/46 §2:

```jsonc
{"ts","call","feature","trigger","origin","origin_conv","kind",
 "model","model_raw","model_req","model_src","ref","verb","sidechain","idx",
 "in","out","cread","ccreate","spend","cost_usd","ms","ok","measured",
 "images","pixels"}
```

- **`spend` = in + ccreate + out** (cache_read is not included). The same definition as the
  existing `get_session_usage` and the mirror's ContextBar — two screens not disagreeing comes
  first.
- **`kind` records what actually ran, not what was requested.** `chatProviderFor` and
  `oneShotHeadless` fall back to whichever backend is available, so writing the requested value
  would attribute all of a claude-less workspace's consumption to claude.
- **When one call splits across models, there is one row per model**, tied together by `call` (the
  call ID). The aggregate `calls` counts distinct `call`s and attributes each **once, to the row
  with the largest spend in that call** (ties broken deterministically by ascending raw id).
  Attributing by row order (the spelling of the raw id) makes the main model show 0 calls under
  `by=model`. We do not apportion, because `calls` is frozen as an integer count — non-representative
  rows have spend>0 with calls=0, so averages are shown as `—` (docs/46 §7-5).
- **`measured` distinguishes "zero" from "not measured"** (`exact` | `partial` | `none`). Even a
  CLI that reports no tokens still **always has its call counted**.
- **`images` / `pixels` are the non-token dimension of `feature=tool.imagegen` only**, and both
  are omitted everywhere else — never written as 0 to mean "no images" (added 2026-09-06; see
  the amendment below).

### 2. The enums (frozen; the Console does the i18n)

| Dimension | Values |
|---|---|
| `feature` | `assistant.chat` / `assistant.ask` / `assistant.autoturn` / `assistant.bridge` / `compact` / `plan.update` / `title.session` / `title.chat` / `branch.suggest` / `suggest.session` / `suggest.chat` / `suggest.edit` / `session` / `tool.imagegen` / `engine.llm` / `translate.mirror` / `memory.review` / `memo.tidy` / `assistant.summary` / `route.gateway` / `unknown` |
| `trigger` | `user` / `auto` / `manual` / `schedule` / `operator` / `bridge` / `recovery` |
| `origin` | `user` / `operator` / `schedule` / `handoff` / `session` / `unknown` |
| `model_src` | `reported` / `requested` / `default_unknown` |
| `measured` | `exact` / `partial` / `none` |

`feature=unknown` is in the enum so that **a new auxiliary feature that forgets to tag itself still
always leaves a row**. Not creating unrecorded (i.e. invisible) consumption takes priority over the
tag being right.

**Amendment (2026-09-09).** `session` was added to `origin`
([ADR 0073](0073-session-spawned-sessions.md)) — a session another SESSION raised through
`create_session`. On §6's axis (unattended spend versus spend a person opened) it sits with
`operator` and `schedule`, and none of the four existing values can stand in for it: `operator`
is a lie (no operator was involved) and `user` counts unattended spend as something a human
opened. The parent session's name lives on `Meta.OriginSession` and is **not** baked into the
rows — what the aggregate needs is "was this unattended", not "whose child was it", and lineage
is a question for the ledger and the fleet overview.

**Amendment (2026-09-06).** Two values were added to the `feature` row above. `plan.update` (the
explicit work-plan refresh, docs/log/33 stage 5) had been in `usagex/ledger.go` as
`FeaturePlanUpdate` for some time without this table being updated — the enum drifted once
without a note, which is exactly what "frozen" was meant to prevent. `tool.imagegen` is the image
generation tool of [ADR 0069](0069-image-generation-providers.md), recorded for the Codex route
the way the chat's one-shot already is; the plan quota an image consumes is not expressible in
tokens and is left unmeasured rather than zero-filled (ADR 0069 decision 9). The rule from here:
a new constant in `ledger.go` and a new value in this table land in the same commit.

**Amendment (2026-09-13), and the rule above was broken again.** `engine.llm` was added to the
`feature` row. It is one call to an inference engine the fleet itself runs, relayed through the
Control Plane's gateway ([ADR 0071](0071-self-hosted-inference-engines.md) decision 9, which
says in as many words that "ADR 0029's enumeration is appended" and then did not append it). It
has been in `usagex/ledger.go` as `FeatureEngineLLM` since that ADR shipped, so the enum drifted
a second time, in the same way, under a rule written to stop the first. Found while deciding
[ADR 0079](0079-remote-engine-from-another-deployment.md)'s open question 7.

**Amendment (2026-09-13, the second of that day).** `translate.mirror` was added to the `feature`
row. It is the translate button a reader presses on ONE mirror answer; the generation goes
through `OneShotHeadless` (prose tier) — the same one-shot route as titles and reply candidates —
rather than through the session itself (docs/log/97). **This time the constant in
`usagex/ledger.go` and this row land in the same commit, as the rule above says** — except the
first implementation commit forgot this table anyway, and it was caught while merging `develop`
in. If a third drift is to be prevented for real, the rule has to stop being prose and become a
test that pins the enum against the catalogue (the shape `errcodes_catalog_test.go` already uses
for error codes).

**Amendment (2026-10-18).** `memory.review` was added to the `feature` row, in the same commit as
`FeatureMemoryReview` in `usagex/ledger.go`, the Console catalogue entry and the Settings → AI
assist row. It is the one helper call per window of the background memory review
([ADR 0117](0117-background-memory-skill-review.md) decision 3), written by the Agent's deny-all
one-shot route. `trigger` is `auto` or `manual` and `ref` is the reviewed session's name, so the
usage view can show what each session's review cost. The review is opt-in and bounded by a daily
call cap, so the Console folds it into "other" instead of giving it a colour slot of its own.

🔴 **There is no `engine.image`, and its absence is a decision, not a gap.** An image answer
carries no token counts; what an image spends is pixels, and the party that can see those is the
Agent as it stores the file, which already writes a `tool.imagegen` row. A row from the gateway
as well would double a generation's line count while adding a value this enumeration does not
have — `TestOnlyChatEnginesAreCountedByTheGateway` in the Control Plane exists to refuse it
(ADR 0069 decision 9, ADR 0071 decision 9, ADR 0076 decision 8 all draw the same line).

The same change added the row's first two non-token columns, `images` and `pixels` in §1. They
exist because the honest alternative was worse: an image generation's ledger row carries the
DRIVER turn's tokens exactly and says nothing about the plan quota the image consumed, so
without a count of what was produced the row reads as a cheap text turn. They are written on
`feature=tool.imagegen` rows only, on the first row of a call (a call that split across models
must not be read as having produced the images once per model), and a successful generation is
recorded as `measured=partial` for the same reason — the tokens are exact, the consumption is
not all in them.

### 3. Collection is "a ctx tag plus one recording point in the provider layer"

Usage is already parsed inside the provider implementations, which have both the model and the
tokens. The only thing missing is "what the call was for", so a
`usageTag{feature, trigger, ref, verb}` rides on `context.Context` and **each consumption site
changes by one line in one place**. Recording is concentrated at the parsing point on the provider
side (claude send/sendStream, codex, opencode, cursor, agy, `oneShotHeadless`).

- Recording is pushed onto a `defer` at the top of each provider function, so it runs **exactly
  once on every path**: success, failure and early return. A failure leaves a row with `ok:false` /
  `measured:"none"` (the call is still counted).
- `oneShotHeadless` **records internally rather than widening its return value** (docs/46 §3-a
  proposed returning the kind and usage, but since the recording point is inside the function there
  is no reason to touch the four call sites).

### 4. The model dimension self-reports the granularity available (settled by measurement)

Probes of the real CLIs (2026-07-26, in this workspace):

| kind | Tokens | Model | Cost | `model_src` |
|---|---|---|---|---|
| claude | `usage.{input,output,cache_read_input,cache_creation_input}_tokens` ◎ | `modelUsage`'s **key is the raw id**, with `canonicalModel` in the value ◎ | `total_cost_usd` / `modelUsage[].costUSD` ◎ **measured** | `reported` |
| codex | `turn.completed.usage.{input,cached_input,cache_write_input,output,reasoning_output}_tokens` ◎ | **absent from every event** (including `thread.started`) | none | `requested` / `default_unknown` |
| cursor | `result.usage.{inputTokens,outputTokens,cacheReadTokens,cacheWriteTokens}` ◎ | **absent from `result`** | none | `requested` / `default_unknown` |
| opencode | `part.tokens` on `step_finish` ○ | `reported` if `modelID` can be picked up, otherwise degraded | needs measuring | undecided |
| agy | none (plain text output) | — | none | `requested` |

- **Display groups by the `canonicalModel` equivalent, keeping the raw id in `model_raw`** (so a
  series is not broken by a version bump). On claude, `modelUsage`'s key is the raw id including the
  version and the value's `canonicalModel` is the canonical name.
- **`model_req` is kept separately.** A discrepancy between requested and reported (a fallback under
  load, a change in what an alias resolves to, a misconfiguration) shows up as the difference
  between two columns.
- opencode could not be verified live, as this workspace is not logged in
  (`opencode auth list` = 0 credentials). **The implementation picks up `modelID` and degrades to
  `requested`/`default_unknown` if it cannot** (we do not fix a schema by guesswork).

### 5. Sessions themselves are folded in from the transcript delta (a watermark)

Session consumption is emitted by a separate process (the CLI), so we read the transcript and fold
it into the ledger.

- **The logical turn's ordinal is used as idx.** Transcripts are append-only, so it is stable
  regardless of kind, and `(session, idx)` is an idempotency key. Each kind's `Turn.Idx` (a line
  number) is not used, because the numbering differs per kind and would mix up the watermark.
- **The open trailing group is not folded in.** If events are added to the same logical turn after
  folding, the input snapshot would be counted twice. It is settled when the next user turn arrives
  and closes it, or **when the session is deleted or archived** (`includeTrailing`).
- The trigger is **fold-on-read** (piggybacking on `GET /sessions/usage`, throttled to 60 seconds)
  plus **fold-on-delete**. **No new resident timer** (a memory-constrained host; the lesson of
  docs/26).
- **The initial backfill is automatic**: it runs from watermark 0, so the first pass after
  introduction takes in every past turn. Auxiliary calls have no records and cannot be recovered,
  so those start from the day of introduction.
- No double counting: only **registered sessions (`session.Meta`)** are folded in; assistant
  conversations (which write transcripts into `~/.claude/projects`) are not.
- **Idempotency is doubled up** (following on from review P1, 2026-07-26). The watermark is the
  writer's guarantee, but appending the rows (`raw/*.jsonl`) and the watermark (`state.json`) are
  separate files and cannot be written atomically — a crash in between re-appends. **The aggregation
  side drops duplicate `(ref, idx)`** (docs/46 §7-4). It keeps just one entry per ref, "the highest
  idx counted plus the highest ts observed", not a set (idx is appended monotonically from 1, so a
  duplicate always appears as a re-append at the tail). Looking at ts as well is insurance against
  slug reuse, and **when in doubt the tie goes to keeping the duplicate** — a duplicate is visible in
  the raw data, but consumption that was dropped never comes back. A rollup that has already been
  folded is additive and cannot be subtracted, so **the version is bumped and it is rebuilt from
  raw** (and not rebuilt if the contributing raw has been pruned).

### 6. A session's origin (`origin`) lives in `session.Meta`

A different axis from `trigger` (where the turn was injected from). Consumption means something
different for "a session I opened myself" and "a session the operator stood up on its own" — the
latter, combined with autonomous running and scheduled execution, **grows unattended**.

- `Meta.Origin` / `Meta.OriginConv` are added. **Console = `user` (the default) / MCP
  `create_session` = `operator` plus the creating conversation's slug / a schedule = `schedule` /
  handoff = `handoff`.** A recreate inherits the original origin, and **existing sessions without
  the field are `unknown`** (holding the line that it is neither `0` nor `user`).
- **Schedules are derived without touching the CP**: the CP scheduler already puts
  `source=schedule` / `schedule-manual` on the create (docs/38), so it is resolved from that on the
  server side. No new wire item is added to the CP.
- **It is baked into auxiliary calls too**: a title suggestion or a reply suggestion for a session
  resolves that session's origin from `ref` and **bakes it into the row** (so the aggregate does not
  break after the session is deleted — the same thinking as the other dimensions). Conversation-scoped
  features (`assistant.*`) have an empty origin, because the origin axis belongs to sessions.

### 7. The open questions in §9 → decided (all as recommended)

1. **Cost**: `cost_usd` is recorded only where claude actually measures it. In the UI it stays a
   **secondary display, explicitly labelled "API-equivalent amount (measured for claude only)"**
   (making $ the headline under a flat subscription invites misreading). The primary metric is
   `spend`.
2. **Include sessions themselves**: yes (`feature=session`). Use the feature filter to see only the
   auxiliaries.
3. **Retention**: raw 90 days (`AF_USAGE_RETENTION_DAYS`); rollups indefinitely.
4. **Cross-CP aggregation**: v1 stays inside the workspace. P6 (optional) sends aggregate values
   only to the CP.
5. The UI is a new tab in the settings modal (settled in docs/46 §5; `features/usage/UsageView.tsx`
   is written independently of the modal, leaving room to promote it to a pane).

### 8. The stages, and the contract settled by the rollup

The rollup (`usage/rollup/YYYY-MM.json`) and `/usage/series` **went in together in P3** (we do not
build an aggregate before there is a reader). What P3 froze:

- **Buckets are cut by the row's `ts` (when the consumption happened), not the file date it was
  appended to.** Session folding takes in past transcripts after the fact, so cutting by file date
  would pile all past consumption onto "the day of introduction". The first hole we fell into on
  real hardware (docs/46 §7-3).
- There is exactly one invariant against double counting: **each raw file date is either folded or
  unfolded, never both.** Today's is always on the unfolded side. In addition, each folded
  consumption day keeps its contributing file dates (`src`), so a crash and a retry do not add
  twice.
- **`ref` appears in neither the rollup's keys nor the response.** It would grow without bound and
  break the "it is small" premise, and it also serves privacy (an aggregation API does not emit
  individual names). Per-ref data exists only within raw's retention period. The exception is the
  internal index for `(ref, idx)` deduplication (`rollup/state.json`), where **ref is the first half
  of a SHA-256 and is not kept in plaintext** — deduplication needs nothing but equality. It appears
  in neither the aggregate entries nor the response.
- **`bucket=hour` is only within raw's retention period.** For a period that cannot be
  reconstructed, say so with `truncated: true` (silently returning a short series looks like "there
  was no consumption"). For the same reason, **buckets with no consumption are returned filled with
  zero** — dropping them turns distant days into adjacent bars and erases the gap from the picture.
- **The state does not advance if even one month file fails to write.** We do not create "folded but
  no aggregate" (irrecoverable once raw is pruned). The folding side holds `usageMu` and confirms
  "nothing more will be appended for that day" before reading — with a separate lock, an append
  just before the UTC day boundary would silently vanish.
- `coverage` is **generated from the data** (a hand-written table drifts).

### 9. The Console's colours are a validated palette plus a fixed slot order (P4)

Chart colour is treated as something to validate, not a preference (the six checks in the dataviz
skill). The frozen rules:

- **Categorical colours are `--viz-1..8` from `tokens.css`** (validated separately for light and
  dark). `--viz-other` is the grey "other" and is never assigned to a real entity. **Do not tweak a
  single slot by hand** — if you change it, revalidate the whole set.
- **Colour attaches to the entity, not the rank.** Enumerable axes use a fixed table; axes that can
  grow without bound (model, origin_conv) are decided by **a hash of the key name**. Filtering out
  series does not move the colours of the survivors.
- **Drawing is always in slot order.** In a stacked chart only adjacent slots ever touch, so
  validating adjacent pairs is exactly a guarantee about real adjacency. **Beyond eight, fold into
  "other"** (never invent a ninth colour).
- **kind keeps `--kind-*` and is not repainted** (the single-source rule from agent-display-naming
  wins). Instead **the stacking order is fixed** to pass the adjacency gate (docs/46 §5-a). Bands of
  saturation and lightness do not pass, so **legend labels, tooltips and the table view** are
  permanent relief (never make colour the only channel).
- The UI lives in `features/usage/UsageView.tsx` **independently of the modal**, with the settings
  tab as a thin wrapper. Room to promote it to a pane is preserved structurally (the reverse is not
  possible).

## Results

- "Which feature, which agent, which model is eating what" lines up on one scale. The first hole it
  should expose is docs/46 §2-b's **default model problem** (with
  `AF_TITLE_MODEL_{CODEX,OPENCODE,CURSOR}` unset, auxiliary calls run on the CLI default, i.e.
  normally the flagship).
- The measurement itself costs nothing — it only parses existing CLI output and makes no additional
  LLM calls.
- **Limits**: a subscription allowance cannot be back-calculated from tokens (the allowance's
  canonical source is the usage chip, i.e. the statusline `rate_limits`). rtk's savings are a
  different axis (the ledger measures actual consumption *after* rtk is applied). copilot has only
  `outTok`, and kiro/cursor/agy have no tokens in the transcript — reported honestly via `measured`.
- **Privacy**: no content is recorded. The ledger stays inside the workspace.

## Addendum (2026-10-04) — opencode sessions fill `cost_usd` with the cost opencode reports

§7-1 limited `cost_usd` to claude's measurement. opencode reports a cost of its own on every
assistant message (`message.cost`, measured on 1.18.34: per message, i.e. per LLM call, final at
`time.completed`; `session.cost` is the running total; a free model reports 0). It is opencode's
catalog price times that call's tokens — the same kind of figure as claude's `total_cost_usd`,
not a provider bill. So for `kind=opencode`, `feature=session` rows:

- the fold sums the messages of a logical turn into that row's `cost_usd` — once per message,
  because each message is its own call (unlike the input tokens, which keep their
  replace-not-add rule). A fork's copies of earlier messages (new ids, original `time_created`,
  so older than the session holding them) carry no cost: the session that made the call already
  reported it. A billed message with nothing to display (an empty text, step parts only) still
  counts: the usage read returns it as a cost-only turn, whose cost joins the logical turn on its
  side, else the next one before the next user turn, else becomes a cost-only row at that boundary
  or at the settle on archive/delete. Such a row has `idx` 0, so it never renumbers the logical
  turns, and is identified by its message id instead: the fold's watermark keeps the folded ids
  (a session that moves to another conversation still folds its new ones), and the row's `key`
  makes the aggregation count it once even when a crash before the watermark write re-appends it;
- `cost_est_usd` is still computed from the tokens and **never** added to, replaced by or
  back-filled from `cost_usd`. The two legitimately differ: opencode prices every call of a
  multi-step turn, while the fold keeps one input snapshot per turn;
- rows folded before this change keep an empty `cost_usd` (the watermark does not re-fold), and
  a 0 is not written. Other kinds are unchanged.

## Addendum (2026-10-04) — the per-session spend budget prices the transcript, not the ledger

[#1054](https://github.com/k-k1/agent-fleet/issues/1054) adds a per-session spend budget: when a
session's estimated spend reaches its cap it is stopped after its turn (the stop-after-turn arm),
and at `SpendCapHardFactor` (2) × the cap it is halted mid-turn. The decisions that touch this
ADR:

- **The budget does not read the ledger.** It prices the session's own transcript through the same
  turn fold (`foldTurnRows`) and price table (`usageEstCostUSD`) the ledger and the usage view use
  (`usage_spend.go`). The ledger has no per-session query, folds lazily on read, and adding its rows
  to a transcript sum would count every turn twice.
- **Per logical turn, one price.** A turn the CLI reported a cost for is charged that cost
  (`cost_usd`); any other turn is charged the list-price estimate of its tokens. The two are never
  added. A turn with tokens but no price is left out and flagged `unpriced`; no 0 is invented.
- **Only the session's own turns.** Turns stamped before the session's start are not charged: a
  fork starts from a copy of its source's history with the source's timestamps. A fork's start is
  `SpendFrom`, the sub-second instant it was made — `CreatedAt` keeps whole seconds, and history
  copied from the same second would otherwise be charged to the fork.
- **The stop is armed at the end of the last turn that stayed under the cap**
  (`session.SpendCrossingBound`), not at the tick that noticed the crossing: the arm's instant
  is the lower bound the end-of-turn evidence is cut by, and the turn that crossed has often
  ended before the tick sees it. The budget releases only an arm it wrote itself
  (`SpendCapArmAt`); a user's or schedule's arm it displaced comes back when the cap is raised.
- **Children are shown, not charged.** The parent's spend view lists its `create_session`
  descendants' spend beside its own; each child has its own budget.

The figure is an estimate at list price, and the Console writes it with "≈" and says it is not the
bill. Where it lives: `internal/session/spend_cap.go`, `internal/sessionx/session_spend_cap.go`.

## Addendum (2026-10-31) — claude usage reads every turn, not the chat view's newest 1 MiB

The budget, `get_session_usage` and the ledger fold read a claude transcript through the chat
view's parse, which keeps only the newest 1 MiB of text, so a long session lost its oldest turns
from every cumulative figure (#3055). They now use `claude.CollectUsageTurns`: the whole file,
no tool results resolved, and text and parts dropped as each line is parsed (a cliWarning keeps
its part). The search index keeps the capped parse through `sessionx.TextTurns`; title
suggestion is not usage and is unchanged.

The fold's `Groups` of a mark written under the capped reader counted from the first visible
turn, which the uncapped numbering shifts. `rebaseCappedMark` renumbers such a mark by the
transcript line of its last folded turn (`LastIdx`), and marks written from now on carry
`uncapped`. The hidden head is not folded afterwards: its `Idx` values would collide with rows
already in the ledger.

## Addendum (2026-10-31) — the ledger folds subagent and Workflow-agent transcripts

Claude writes subagent and Workflow-agent transcripts beside the session's own, and the ledger
took in only the main one (#3054), so the usage view undercounted a session that delegated
while the budget (which prices them since #3051) did not. Merging their turns into the
session's sequence would have renumbered turns already folded, so each agent transcript is its
own row sequence instead (`foldSubagentUsage`): a watermark per agent in `state.json`
(`subagents`, keyed by session name and the agent's path below `subagents/`), its own `Idx`
numbering, and an `agent` field on the record (a hash of that path). The reader's dedup keys
such a row by `(ref, agent)`, one entry per agent. `Ref` stays the session name and rows stay
`sidechain`. An agent with no watermark is folded from its first turn, which is exact for a
session that predates this change; the session's own watermark is not touched.

The agent watermark is by turn identity, not position, and keeps the totals written for each
turn, so every fold writes exactly the difference. Nothing in an agent's file says it is
finished, so its newest turn is folded as it stands and its growth is added later as a delta
row. The copies of an agent are merged by timestamp, so a copy found later can put an older
turn first or fill events into a recorded turn; a turn is recognised by any of its event uuids,
so events added anywhere in it, at both ends at once included, do not make a second turn.
The batch about to be
appended is saved in the mark first (`pending`) and replayed identically if the pass did not
finish: the dedup drops it when it had landed, and a recomputed difference would not match it.
A delta row adds a row to the turn count of the usage view; its token and cost sums are exact.
The mark holds a 128-bit hash per event of each agent in `state.json` (a 32-bit one collides near
1% at 10,000 events, and a collision reads another turn as recorded).

## Addendum (2026-10-31) — a quiet agent's mark keeps its totals, not its event ids

The per-agent marks above held a hash per event for the life of the session, so `state.json`
grew with the total subagent event count (#3081; measured 184 KB → 1.9 MB, 23,728 hashes).
The ids exist so a later read can tell which turns it has already written. Once an agent's
newest transcript copy is older than `usageAgentQuiet` (24 h) the mark is retired
(`retireAgentMark`): `turns` is replaced by `total`, the sum of what was written. A later
change to a retired agent is folded as one row, the difference between the transcript's sum
and `total` (`foldRetiredAgent`), stamped with the newest turn.

- **Exact while the transcript only grows, whatever the 24 h.** Ledger rows are summed, so the
  difference of sums is what the per-turn form would have added in total; a late older turn,
  growth of the newest turn and a new turn all land once. Only the per-row timestamps are coarser.
- **Known limit: a read that lacks a recorded turn.** A sum cannot tell a missing turn from
  growth that nets against it (total 5000 in, a read with one 2000-turn gone and a 1500 one new
  reads 4500). Such a read (any field below `total`) writes nothing and keeps the stamp, so the
  next pass reads again and the growth lands when the copy returns. If the copy never returns,
  growth of that agent is not counted; the per-turn form would have counted it. This needs an
  agent that was quiet for 24 h, a copy that then disappears (a moved project directory, claude's
  `cleanupPeriodDays`) and growth after that.
- `pending` and `seq` are untouched, so an interrupted batch replays as before. A `state.json`
  without `total` loads as it did and retires when quiet.
- A retired mark is a few dozen bytes: the file still grows with the number of agents, no
  longer with their events.
- Marks of archived sessions are **not** dropped: archived transcripts are still read by the
  fold, so a dropped mark would re-fold the agent from its first turn and count it twice.
  Retirement covers them. Rolling back to a build without this change reads a retired mark as
  having no turns and would fold the agent again.

**Amendment (2026-11-05).** `route.gateway` was added to the `feature` row: one model call the AF route gateway forwarded for a session's route (ADR 0128 P2a). It is its own feature so the gateway's rows are never mixed with the folded `session` rows of the same harness.

**Amendment (2026-11-17).** `memo.tidy` was added to the `feature` row, in the same commit as `FeatureMemoTidy` in `usagex/ledger.go`. It is the one deny-all call of a queue's tidy run over its pending notes ([ADR 0137](0137-message-queues.md) §8). `trigger` is `auto` and `ref` is empty. The Console's label for it is not part of that commit.

**Amendment (2026-12-29).** `assistant.summary` was added to the `feature` row, in the same commit as `FeatureAssistantSummary` in `usagex/ledger.go` and the Console's label. It is the one deny-all call that writes a summary in the Assistant's main conversation ([ADR 0159](0159-assistant-renewal.md) decision 4). `trigger` is `auto` for the daily summary and `manual` for a press on "New summary", and `ref` is empty. The Console folds it into "other".
