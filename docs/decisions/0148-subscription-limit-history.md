# 0148. Subscription limit history: keep every observed window per account, chart remaining quota, and forecast it to the reset

English | [日本語](0148-subscription-limit-history.ja.md)

- Status: **proposed** (2026-12-01). Documentation only: nothing is built. The Context facts were
  read on 2026-12-01 against checkout `43a63756e`.
- Follow-ups: #5626 (phase 1) / #5627 (phase 2)
- Related: [0111](0111-member-collaboration.md) decision 6 (the limit board, its observation
  contract and the login epoch this history is keyed by) /
  [0113](0113-member-origin-mark.md) (the member-origin mark) /
  [0029](0029-usage-accounting.md) (token usage, a different ledger this does not touch)

## Context

### What af already observes

Every kind the limit board covers (agy is not one, see below) reaches the Control Plane under ADR
0111 decision 6, by two paths that each call `RecordLimitObservations`
(`control-plane/internal/store/store_limit_board.go`):

- **The reaper** reads the Agent's `limits` snapshot (`GET /sessions?limits=1`,
  `workspace/agent/internal/limitsnap`) in `recordLimitsFromEnvelope` (`control-plane/limit_board.go`).
  It reaches only running workspaces of tenants with at least one tier clock on
  (`control-plane/reaper.go`); a tenant with every clock off is never swept.
- **The browser post** `POST /api/notifications/usage-observations` reaches it through
  `recordBoardObservations` (`control-plane/notification.go`). It accepts claude and codex only,
  windows `5h` / `7d` with their length fixed at 300 / 10080 minutes, and one observation time for
  both (`console/src/app/usageResetNotify.ts`). A post with no window is not stored.

Covered by the snapshot: claude and codex `5h` / `7d`, muse `window` / `weekly` (muse's chip calls
them `fiveHour` / `sevenDay`, and its short window's length comes from the provider), copilot credit
pools. agy is left out: its chip handler holds `usageMu` across a print call of up to 45 s and the
TUI fallback (`workspace/agent/internal/agents/agy/usage.go`), and the reaper's sweep must not wait
on it. copilot already shows the shape that avoids this: a successful fetch is published as an
immutable copy bound to the token it was made with (`copilot/limits.go`). agy's usagestore entry is
tagged with the account read at store time, not the one the scrape ran under.

Each kind carries a **login epoch** (`workspace/agent/internal/limitepoch`): a 64-character HMAC of
the provider account under a key that never leaves the home, sent as a 16-character prefix. The
member's own Console already receives that wire epoch from the claude and codex chips
(`limitEpoch`); ADR 0111 keeps it from other members and off the board. The chip stamps the epoch
only when the capture's (older) observation time is after the account was first seen
(`limitepoch.Annotate`). Signing in to A, then B, then A again brings back A's epoch under a later
generation (`epoch_since`). The ledger holds the current account per kind only. claude names the
account by its UUID, codex by its account id, copilot by the gh token itself (so a token refresh
looks like a new account).

### What it does not keep

- `limit_observation` holds **one row per (membership, kind, unit)**, replaced by each newer
  observation. Nothing older survives. A unit that stops being sent is not deleted; past its reset
  it reads "reset not yet observed".
- When the generation changes, every row of the kind is **deleted**. That is right for "the current
  value" and leaves nothing to draw a history from.
- `accepted=true` from `RecordLimitObservations` means the generation was accepted, not that any
  unit was written: the per-unit upsert can be a no-op.
- The generation `UPDATE` locks the `limit_epoch` row only when the generation advances, so two
  same-generation writers are not serialised by it.
- The tenant switch is read outside the store transaction, so a write that read "on" can still land
  after "off" commits. `limit_board_tenant` has no row until the switch is first set (no row = on),
  and its `updated_at` moves on every `PUT`, on or off. The usage-reset notification keeps its own
  state either way.
- SQLite runs with one connection (`MaxOpenConns(1)`): a read on another connection inside a write
  transaction waits for that transaction.

### What the observations are like

- They arrive when the provider CLI runs and reports. Quota spent outside af (the same account on a
  laptop) is not seen until af's CLI reports again, so a series jumps.
- claude keeps an observation time **per window** (`fiveHourObservedAt` / `sevenDayObservedAt` in
  `agents/claude/statusline.go`); a re-render of the same numbers does not move it. After a switch
  from A to B, one window can already be B's while the other is still A's.
- claude's percent is a whole number.
- Within one window use only grows; a window ends at its `resetsAt`. Until the next real
  observation nothing is known about the new window (ADR 0111: "reset not yet observed").
- `resetsAt` is exact (seconds) from claude, codex, muse and agy's print JSON; agy's TUI fallback
  derives it from a minutes-resolution "Refreshes in" line, so the same reset can read seconds to
  a minute apart. A window that has not started can have no reset at all.
- The window length: claude 300 / 10080 min; codex the rollout's `window_minutes` (an older payload
  without it is still sorted into `5h` / `7d` by position, its length unknown); muse sent by the
  provider for the short window, 10080 for the weekly one; agy 300 / 10080; copilot none.
- agy reports **remaining** percent per model group; groups differ by tier and account type (a
  Workspace account has no five-hour Gemini limit, Argon has a weekly limit only).
- One workspace per membership (`workspace` is unique per membership). A home re-creation makes a
  new HMAC key, so the same account then has a new epoch.

## Decision

### 1. Keep history in the Control Plane, as runs appended in observation order

**Storage.** A new table `limit_history_run` (membership, kind, unit, epoch, epoch_since, window_id,
window_reset, reset_approx, window_mins, used_pct, first_observed_at, last_observed_at, period).
A row is a **run**: one value observed one or more times in a row within one window, one login
generation (`epoch_since`) and one collection period. A run never extends across a generation or a
period, so A→B→A starts new runs for A. Unique key
(membership, kind, unit, epoch, first_observed_at); index on (membership, kind, unit, epoch,
last_observed_at) for the read and the append, and on last_observed_at for pruning. A restated
value extends `last_observed_at`, so an agy scrape every five minutes costs no rows. A run keeps
every change and the latest restatement; the times of the restatements in between are not kept.
`last_observed_at` is the newest real observation of the run (what freshness reads, decision 3).

**What goes in.** Only real observations, each window with its own observation time and its own
attribution to the account:
- Each window is admitted to the epoch on its own (`limitepoch.Admit` on that window's time). After
  A→B, a claude capture whose five-hour window is B's and weekly window is still A's sends B's
  epoch with the five-hour unit only.
- The chip payloads gain a `limits` member that **is** a snapshot envelope with the chip's one
  kind: `{"v": 1, "kinds": {"muse": {"epoch": "…", "epochSince": "…", "units": [{"unit": "window",
  "usedPct": 12, "resetsAt": "…", "resetApprox": false, "windowMins": 300, "observedAt": "…"}]}}}`,
  present even with no units. `resetApprox` is a new optional unit field on both paths. The Console
  forwards the envelope verbatim in the browser post and the CP parses it with the same
  `parseLimitSnapshot` as the reaper's, so both paths carry the same units, lengths and times.
- The post's existing top-level `windows`, `limitEpoch` and `limitEpochSince` stay, unchanged, for the
  claude and codex reset notification, which keeps its own rules. The `limits` envelope feeds only the
  board and the history. Compatibility test: B accepted through `limits` first, then B's notification
  through the legacy stamp still arms.
- An epoch-only post (no units) is accepted: it clears the previous account's current values on
  the board, as the snapshot does, and never reaches the notification.
- A browser post without the `limits` block (an older Console) is still taken for the current value
  as today, and **never** for history. Derived values are never stored.

**Order.** Phase 1 appends only: an observation is taken for history when its time is after the
series' `last_observed_at`. It extends the last run (same window, same value), or starts a new run.
An observation at or before it is left out of history (the current value still follows its own
rule): a resend is then a no-op, and a late one from the slower path is lost. Nothing records the
loss, so the chart cannot tell it from time nobody observed; only period boundaries are drawn as
gaps. An observation at the same second as `last_observed_at` with the same value may only improve
the run's reset precision or fill in an unknown length. An observation more than 90 days old is
refused, so a capture re-sent after its run was pruned does not come back (tested). Phase 2 removes
the race between the two paths instead of merging late points (see Phases).

**Windows.** Each observation is matched to the series' current window before values are compared:
- `reset_approx` is carried from the source (agy's TUI fallback sets it) and stored. Two resets are
  the same window when they are within 2 minutes and either is approximate, or within 60 s when both
  are exact. An exact reset then replaces an approximate one as the window's `window_reset`; the
  window keeps its `window_id`, so its runs stay together.
- A reset later than the current window's beyond that tolerance starts a new window. A reset
  earlier than it beyond the tolerance (a newer observation of an older window, as codex can pick
  per window from its rollout, push and account cache) is left out of history and counted.
- An unknown length (0) becoming known for the same reset fills in the window's length; a known length
  that differs from the current window's is checked first against the series' earlier windows: one
  whose length matches and whose reset is within the tolerance is a re-report of that past window
  and is left out of history and counted. A different length that matches no earlier window starts a
  new window, whatever the reset's direction, and wins over the backward-reset rule.
- A unit sent with no reset (copilot's pools; agy's unstarted buckets are not sent) is kept as a
  window with an unknown reset, drawn but never forecast.
- Any change of value is a new run, a decrease included (a provider correction), and so is an equal
  value in a new window.
- Tests: approximate then exact, exact then approximate, a same-second precision improvement, a
  reset that moves forward and back by less and by more than each tolerance, an unknown length
  filled in, a known length changed, a known length changed together with an earlier reset (a
  real change, and a re-report of the window before the change), and a decrease.

**Serialisation and the tenant switch.** Every call to `RecordLimitObservations` locks, in this
order, the tenant's `tenant` row (shared: `FOR SHARE` on PostgreSQL) and the (membership, kind) row
of `limit_epoch` (`FOR UPDATE`, inserted when missing). It then re-reads the generation and the
switch, and writes the current value and the runs, all in one transaction, and holds both locks to
commit. `SetLimitBoardEnabled` takes the same `tenant` row `FOR UPDATE`, so a switch to "off" and an
observation never interleave, including the first "off" when `limit_board_tenant` has no row yet.
On SQLite every read runs on the transaction's own connection. Tests on both databases: the same
observation from both paths at once; a late write of generation A after A→B→A; an observation racing
the first "off" and a later "off".

**Acceptance.** Phase 1 keeps the board's rule: only the current generation's observations, and a
generation change deletes the current value as today and **never** the history. An actual off→on
transition records `resumed_at` in `limit_board_tenant` and starts a new `period`; a `PUT` that does
not change the state moves neither. `resumed_at` is read from the CP clock **after** the `tenant` row
lock is held and is committed in that transaction (the handler's earlier timestamp is not used), so
no observation can be written between it and the switch. History takes an observation only when its
time is at least `resumed_at + limitClockSkew` (5 minutes). The boundary is `resumed_at`, not the
commit: a reading taken in the moment between the two, while the board is still off, can be taken.
The guarantee holds for Agent clocks within that skew of the CP's when the reading was taken: the
CP's future-time check bounds a clock only at arrival, so a clock further ahead can still slip an
off-period reading in. Counted from `resumed_at`, the real time lost is five minutes minus how far the
Agent clock ran ahead when the reading was taken: about one minute for a clock four minutes fast,
five for one in step, about nine for one four minutes slow. Tests: a reading between `resumed_at` and the commit, and clocks fast and slow. A run never extends
across a period boundary, and the chart draws the boundary as a gap.

**The board switch, for the owner.** While the board is off, the history, its labels and the
nickname edits are unavailable to the owner too, as the board's own values are (`limit_board.go`).
The data is kept, ages out by retention, and reappears when the board is turned on. The Console
draws history and cached labels only while the newest history response for the current membership
says the board is on; it asks again when the view opens, when the tab regains focus and every 60
seconds while the view is shown, and hides both at once on "off", a 403 or a lost membership. Each
request takes a generation number; a response is applied only when it belongs to the newest request
and the membership is still the current one (as `LimitBoardView.tsx` does), so a slow "on" never
undoes a later "off". UI test: shown, then turned off, with an earlier "on" response released after
the "off" one.

**Retention.** A run is pruned when its `last_observed_at` is more than 90 days old, in batches by a
daily sweep; a run that started earlier but was observed since is kept whole. Nicknames stay until
the member deletes them or the membership goes. Membership deletion cascades on both databases.

**Read.** A run is returned when it overlaps the requested span (`first_observed_at ≤ to` and
`last_observed_at ≥ from`); the chart clips it at the span's edges, and a clipped edge is not an
observation for the forecast. Reads are capped by span and rows per series.

Rejected: keeping the history in the Agent's home (unavailable while stopped, lost on a home wipe,
a second copy of what the CP has).

### 2. One line per provider account

- A series is (kind, unit, epoch). The **series key** is
  `hex(sha256("af-limit-series:" + kind + ":" + wire epoch))[:12]`, computed from the 16-character
  wire epoch the CP stores and the Agent sends, never from the Agent's internal 64-character value.
  It joins labels; it is not authorisation.
- The history route is **owner-only**: the CP-authenticated member reading their own membership,
  with the board on. It is never part of the board, sharing, export or any other path to another
  member. Responses carry `Cache-Control: no-store`.
- The current account is the series of the epoch in `limit_epoch`, marked even when it has no runs
  yet (an epoch-only switch to B never shows A as current).
- **Labels**, in this order:
  1. **A nickname** the member sets: `limit_series_label` (membership, kind, series key, nickname,
     updated_at), owner-only `PUT` / `DELETE` while the board is on.
  2. **A masked identity** from the Agent (`k1***@example.com`), from a label map the Agent writes
     **when it recognises an account** (the moment limitepoch records it), from the same local
     credentials the epoch came from: claude's `oauthAccount.emailAddress`, the e-mail in codex's
     `id_token`, muse's credential e-mail, agy's account e-mail. No e-mail, no label. An account seen
     before the map existed stays unlabelled. The map is a file in the Agent's state dir, readable
     by the workspace user like the credentials it was derived from.
     The Agent serves it at `GET /usage/account-labels`. The CP's route for it checks the owner, the
     membership and the board switch before relaying it with the member-origin mark (ADR 0113), which
     keeps the Agent's HTTP API to the member's own press, and answers with `Cache-Control: no-store`. The CP relays the answer and **never stores
     or logs it**; that, not "never passes the CP", is the promise.
  3. "Account 1", "Account 2" in order of first observation.
- The Console caches the masked labels per user and membership, so a stopped workspace still shows
  them, under decision 1's on-check, and clears them on sign-out or when the membership is gone.
- Limits: a home re-creation splits one account into two lines (a new key); copilot's token-based
  identity splits one account at every token refresh, so copilot is not charted until phase 2
  settles a stable id.

### 3. Forecast to the reset, computed in the CP

A pure function (`limitForecast`, table-tested) answers for the **current account's** current window
of each unit, and only when all of these hold:

- the window length is a known positive number (see Context; copilot and a codex payload without
  `window_minutes` never);
- the window reset is known, and start < newest observation < reset, with start = reset − length;
- the newest run belongs to the current generation (`epoch_since` equal to `limit_epoch`'s) and the
  current period. After A→B→A, or after "off" then "on", A's earlier runs never produce a band or an
  exhausted state until a new observation arrives (tested both ways);
- the newest real observation (`last_observed_at`) is at most 60 minutes old (stale past 60
  minutes, as on the board), and now is before the reset. Past either, the band is removed, including
  on a screen left open.

What it answers:

- **Exhausted**: when the newest observation is 100% used, it answers "exhausted (seen at HH:MM)"
  and estimates nothing.
- **Average pace**: used ÷ (newest observation − start).
- **Recent pace**: least squares over the last 60 minutes, using run endpoints as points, when there
  are at least three distinct observation times spanning at least 15 minutes. Otherwise only the
  average pace is drawn.
- Both lines start at the newest real observation. A negative slope counts as zero; values clamp
  to 0–100. claude's whole-number steps widen the **drawn** band by one point; they do not move
  the run-out time.
- **Run-out**: the time remaining quota reaches 0 before the reset (reaching it exactly at the reset
  is not a run-out). With two lines: both reach it → the interval between them; only the faster →
  "from HH:MM"; neither → none. With one line: its time, or none.
- Table tests cover each of these, one line and two.

The CP computes it so a later MCP read and the memo queue can use the same answer.

### 4. The Console view

- A "Subscription limits" section in Settings → Usage, reachable from each usage chip's dropdown.
- One panel per (kind, unit): y is **remaining percent**, x is time; 5h panels default to the last
  48 hours, weekly panels to the last four weeks.
- One colour per account, labelled per decision 2; the current account marked.
- A run is drawn as a level from its first to its last observation; between two runs of one window
  the line steps with a dotted riser (nothing was observed in between). At a reset the line breaks
  and a vertical mark is drawn; the next window starts at its first real observation. Nothing is
  drawn back up to 100. A board-off period is a gap.
- The current window's forecast is drawn from the newest observation as a dashed line inside a
  shaded band, with the run-out time or interval, or the exhausted state.
- A new multi-series chart component (`TrendChart` draws one series).

### 5. agy joins the snapshot and the browser post, bound to its account

- A successful scrape is published as an immutable copy with the account e-mail it was made under,
  the time of the scrape and whether it came from the TUI, as copilot does. A scrape during which
  the account changed is discarded. `limitsnap` reads only that copy, never waits on `usageMu`, and
  falls back on disk only to an entry written in the new account-bound form.
- A switch or sign-out that the Agent can name sends the new epoch with no units (on both paths),
  clearing the old board rows; an account it cannot name is left out, as today.
- Units are `<group>:5h` and `<group>:7d`. Group ids come from a fixed table covering both the
  print JSON and the TUI labels (`gemini`, `claude_gpt`, `argon`); an unknown group is skipped and
  logged. used = 100 − remaining, `reset_approx` set for a TUI reading.
- A bucket with no reset (not started) is not sent. A real reading is sent with its reset even when
  it reaches the CP after that reset: it is a true point of the window it was observed in. A bucket
  that disappears is simply no longer sent; its current value stays until its reset passes and then
  reads "reset not yet observed", as for every kind.
- `limitKindUnits` accepts agy with those units. The board shows them under its visibility rules
  with display names for the group and window (it shows raw unit ids today, `limitBoard.ts`).
- **Coverage.** The reaper never sweeps a tenant with every tier clock off, so the browser post's
  `limits` block (decision 1) covers muse and agy in phase 1; otherwise those tenants would get
  neither history nor board values for them.

### Phases

- **Phase 1**: decisions 1 to 5. Kinds charted: claude, codex, muse, agy. copilot's pools are stored
  as runs but not charted.
- **Phase 2**:
  - an Agent-side ring of observations, each with the epoch and generation it was admitted under,
    pulled by the CP with a cursor (the shape of `control-plane/usage_history.go`) that advances in
    the run-writing transaction. The Agent keeps each series in observation order and drops a point
    older than that series' newest, as muse already does for pushes from another host; that loss is
    part of the ring's contract. The switch is per series of the current generation (series of
    earlier accounts never hold it back): inside the run-writing transaction, under the same
    (membership, kind) lock the other paths take, the CP checks that the pulled ring reaches back to
    the series' stored tail and that the cursor still holds the value the pull started from (as
    `usage_history.go` does), then marks the series ring-only. From then on, under that lock, history
    for it comes from the ring alone and the snapshot and the browser post feed only the current
    value. The pull must reach
    every running workspace, tenants with every tier clock off included, or those keep phase 1's
    path. What ends is the loss from the two CP paths racing each other. Whether points of an earlier
    generation enter history (never the current value) is decided in #5627;
  - the weekly forecast from an hour-of-week profile of the account's previous weeks (at least
    two), in the member's display timezone, telling unobserved hours from hours of zero use;
  - copilot charted, after a stable account id replaces the token.

## Options rejected

| Option | Why rejected |
|---|---|
| Keep the history in the Agent's home | Unavailable while stopped, lost on a home wipe, and a second copy of observations the CP already has |
| One row per observation | An agy scrape every five minutes is about 290 rows a day per unit; a run keeps each change and the latest restatement, losing only the times of the restatements in between |
| Merge late observations into runs | A run's two ends cannot tell where an earlier restatement fell, so a late point cannot split it correctly; phase 2's single path removes the race that makes them |
| Take the browser post's single observation time for history | It is the older window's time stamped on both, which moves a five-hour change into the past |
| Stamp one epoch on a capture whose windows straddle a switch | Either drops B's fresh window or files A's old one under B |
| Record history even when the tenant turned the board off | The switch is the tenant's "do not collect" |
| Compare observations with the "on" time alone | An Agent clock running fast lets an off-period reading in; the boundary needs the skew margin |
| Delete the history on an account switch | Defeats the per-account lines |
| Store the masked e-mail in the CP | The Agent already knows it; storing it widens what the CP holds for no gain |
| Rely on the Agent token alone for the label route | Any caller with it could read every account's masked e-mail; the member-origin mark limits it to the member's press |
| Draw the line back to 100 at a reset | Nobody observed the new window yet (ADR 0111) |
| Interpolate linearly between readings | Draws use nobody observed |
| Forecast in the Console | The MCP read and the memo queue would need a second implementation |

## Consequences

- The CP gains two tables, two locks on every limit write, a pure run-append with window matching
  and a pure forecast, an owner-only read route and a label route. The Agent gains a `limits` block
  on the chip payloads with per-window admission, a label map, a relay route, and agy's published
  copy. The Console gains a view, a multi-series chart, the forwarded `limits` block and board
  display names for agy.
- Every limit write now takes the tenant row shared and the (membership, kind) row exclusively; a
  board switch waits for the writes in flight. That is a handful of writes a minute per member.
- The history is as complete as the observations: gaps where no af CLI ran, jumps where the account
  was used elsewhere, the minutes after a board is turned back on, more or fewer with the Agent's clock (decision 1), and in phase 1 any
  observation that reaches the CP after a newer one of the same series, which the chart cannot
  point out.

## Note (2026-12-01) — phase 1 part 1 as built (#5626)

Decision 1's storage and write path are built as written (migrations 0184 / pg 0169); this records
the choices the text left open.

- **Pure core.** `decideLimitRun` / `matchLimitWindow` (`internal/store/limit_history.go`) take the
  series' newest run and the earlier windows and return skip / drop / extend / new. A window's id is
  the first observation time of its first run, and its reset, precision and length are kept equal on
  every run of the window.
- **Unknown reset.** A unit with no reset matches only another unknown-reset window. A known reset
  after an unknown one (or the reverse) is a new window.
- **Counting.** Drops (a re-report of an earlier window, an earlier reset beyond the tolerance) add
  to the `cp_counter` row `limit_history_dropped`.
- **Switch.** `limit_board_tenant` gains `resumed_at` (UTC, fixed-width nanoseconds, the CP clock read
  under the tenant lock) and `period`. `RecordLimitObservations` returns `accepted=false` and writes
  nothing when the switch read under the lock says off.
- **Not wired yet.** `LimitObservation.History` is what lets an observation into history and no
  caller sets it in this part: the per-window epoch admission and the `limits` block of part 2 come
  first, since admitting today's kind-wide epoch would file an old account's window under the new one.
- **Read caps.** `ListLimitHistory` refuses a span over 90 days and returns each series' newest 2000
  runs, flagging `Truncated`.

## Note (2026-12-02) — phase 1 part 2 as built (#5626)

Decisions 1 and 5 are built as written: per-window attribution, the `limits` envelope on both
paths, and agy. This records the choices the text left open.

- **One envelope builder.** `workspace/agent/internal/limitwire` builds the `{"v":1,"kinds":…}`
  envelope for the reaper's snapshot (`limitsnap`, every kind) and for a chip's response (a
  `limits` member holding that chip's one kind, built from the same `LimitReading`), so both
  paths carry the same units. The CP parses either with `parseLimitSnapshotFrom`; only the stored
  `source` differs (`agent` / `browser`). An envelope with no units is kept: it is an epoch alone.
- **History is set only here.** `validLimitUnits` sets `History` on every unit that came through
  an envelope. The legacy `windows` post still feeds the current value and the reset notification,
  and clears `History`: its windows share one observation time and carry no per-window attribution.
- **Browser post.** `muse` and `agy` are accepted as `source` for their envelope alone (their
  `windows` are ignored); any other source is still `400 bad_source`. The post speaks for the kind
  it names: another kind inside its envelope is ignored.
- **agy.** The scrape records the account e-mail before and after; a different one discards the
  scrape whole. The chip's cache is bound to the account and is not served to another. An immutable
  copy (account, scrape time, origin) is published for `LimitReading`, so a snapshot never waits on
  `usageMu`. The disk fallback is the account-bound form only: an entry written before this part
  has no account in it and is not used, which costs one scrape after the upgrade. Windows are the
  scrape's own values, never `adjustGroups`' rolled ones; a bucket with no reset is not sent.
- **Label map.** Masked labels are kept in the epoch ledger (`limit-epochs.json`, already a
  registered state store) as `kind → epoch → label`, written where a reading is attributed to an
  account, and kept after the account stops being the current one. `internal/limitlabels` serves
  them.
- **One recognition per response.** A kind's account is read and recorded as one step under a
  per-kind lock (`limitepoch.Serialize`, `limitwire.Capture`), and a chip's legacy stamp and its
  envelope come from that one step. Otherwise a reader that took account A before a sign-in could
  record it after B and be issued the newer login, and the CP would accept A over B. agy's scrape
  is checked at both ends by the account and by the token file's generation (modification time and
  size), so an A → B → A switch during a scrape is discarded too.
- **Attributing is not recognising.** Only the step that reads the credentials and records the
  login together (`limitwire.Capture`) can issue a login. Everything that merely files a value
  under an account the caller read earlier (`usagestore`, agy's fallback, `LiftedEarly`) goes
  through `limitepoch.Lookup`, which answers only while the ledger already holds that account. The
  login time that bounds admission is read inside that step, not before waiting for it, and a
  reading whose account differs before and after it was built is not reported at all. Codex
  keeps each window's own push time (a sparse push carries one window), and an account fetch made
  with one account's token is dropped if another is signed in when it finishes.
- **A write is confirmed under the ledger.** `usagestore.Record` re-checks the account's stamp
  under the ledger's lock (`limitepoch.While`) at the moment of writing, so a record that stalled
  while another account signed in is discarded. A push that arrives with nothing else watching
  (`RecordRecognising`) recognises the account inside the kind's login lock. Codex keys its fetch
  cache, published copy and stored fallback by one identity (account id, else the id_token
  e-mail) taken from the single read of `auth.json` the token came from; a login with neither is
  not fetched for. agy's
  publish re-checks the token generation under the login lock and the response is built only from
  what that commit accepted.
- **Legacy fields follow the stamp, window by window.** The chip response leaves out a window
  that predates the login it is stamped for and takes its observation time from the newest window
  it keeps, so another login's window is never sent under the stamp and an older window of the
  same login cannot age out a current one. A codex reading asks the published account view under
  the identity named at its start, and agy's failed-scrape answer drops the cache unless the
  account and token generation still match after the envelope was captured.
- **Epoch form.** The CP stores an epoch only in the Agent's form (16 lowercase hex characters) on
  every path, legacy fields included, so a raw account identifier never reaches the database. A
  notification input is used only when the envelope that came with it has units and the legacy
  stamp matches its epoch and its login generation (a missing stamp does not match); an envelope that does not parse leaves the legacy input usable.
- **Console.** The chip keeps showing its last good reading, while the limit history is posted the
  Agent's newest answer, so a signed-out or not-yet-observed answer reaches the CP.
- **Left for part 3.** `GET /usage/account-labels` is not registered: it comes with the CP's
  owner-only route, behind `memberorigin.Require`, with the signed-routes entry, the route-catalog
  snapshot and the CP's signer.

## Note (2026-12-02) — phase 1 part 3 as built (#5626)

Decisions 2 to 4 are built as written; this records the choices the text left open.

- **Routes.** `GET /api/limit-history?kind=` answers the caller's own membership, with the board on,
  `Cache-Control: no-store` (set outside the authentication wrapper, so a 401 or 403 is never cached either, on the Agent route too); off answers 403 `limit_board_off` and nothing else. The answer holds
  one entry per account (series key, current marker, order of first sign-in, nickname), never the
  epoch. `PUT` / `DELETE /api/limit-history/labels` write a nickname (1 to 40 characters, no control
  characters, at most 64 per kind) under the tenant lock, only while the board is on.
  `limit_series_label` is migration 0185 (pg 0170).
- **Label relay.** `GET /api/usage/account-labels` checks that the workspace is the caller's own,
  the board is on, the membership is active and the workspace is running (it is never started for this), signs a member-origin
  mark, and re-keys the Agent's epoch-keyed map to series keys, checking the membership and the board again after the Agent answers. The Agent's error body is not passed
  on (it could name an account), and nothing is stored or logged. The Agent registers
  `GET /usage/account-labels` behind `memberorigin.Require`; `signed_routes.txt` lists it as direct.
- **Forecast.** `internal/limitforecast.Of` is the pure function of decision 3, table-tested. The
  current generation and period come from `limit_epoch` and the tenant's switch, so an A, B, A or an
  off and on gives no band until a new observation. claude's whole-number percentages widen the
  drawn band by one point only.
- **Console.** "Subscription limits" sits below Settings → Usage (moved to its own tab on 2026-12-02, see the note at the end); the claude, codex, muse and agy
  chips link to it with the agent as the target. Panels are 48 hours for a 5-hour window and four
  weeks for a weekly one. Reads are generation-guarded and repeat on open, on focus and every 60
  seconds; a 403 hides everything and drops the cached names, a failed refresh shows nothing stale.
  The masked names are cached per membership (an opaque fingerprint the history answer carries) under the `af-` prefix, which sign-out removes; the labels answer carries the same fingerprint and is applied only to a history approved for it, and a 403 forgets the names of that scope's membership only (the last approved membership of each scope is remembered under the same prefix).

## Note (2026-12-02) — the view moved to its own Settings tab (#5662)

Decision 4 still holds; only where the view sits changed. "Subscription limits" is now Settings →
Subscription usage (section key `subscription`, right after Agent usage), and Agent usage keeps the
token tables only. The chips' link opens the new section with the same `limit-history:<kind>` target.

Why: choosing another agent resets the view to loading, the two charts collapse to one line, and the
settings scroll container clamps its scroll position, so the agent buttons just pressed ended up off
screen. The view now holds its own measured height as `min-height` from the choice until the new
answer lands (ready, failed or off); only the space is held, and the previous agent's data is still
never shown. Tenant and identity switches reset as before. The history API, the chart and the
forecast are unchanged.
