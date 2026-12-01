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

Every subscription kind's quota reaches the Control Plane already, under ADR 0111 decision 6, by
two paths that each call `RecordLimitObservations` (`control-plane/internal/store/store_limit_board.go`):

- **The reaper** reads the Agent's `limits` snapshot (`GET /sessions?limits=1`,
  `workspace/agent/internal/limitsnap`) in `recordLimitsFromEnvelope` (`control-plane/limit_board.go`).
  It reaches only running workspaces of tenants with at least one tier clock on
  (`control-plane/reaper.go`); a tenant with every clock off is never swept.
- **The browser post** `POST /api/notifications/usage-observations` reaches it through
  `recordBoardObservations` (`control-plane/notification.go`). The Console sends it for claude and
  codex only (`console/src/app/usageResetNotify.ts`).

Covered by the snapshot: claude and codex `5h` / `7d`, muse `window` / `weekly`, copilot credit
pools. agy is left out: its chip handler holds `usageMu` across a print call of up to 45 s and the
TUI fallback (`workspace/agent/internal/agents/agy/usage.go`), and the reaper's sweep must not wait
on it. copilot already shows the shape that avoids this: a successful fetch is published as an
immutable copy bound to the token it was made with (`copilot/limits.go`).

Each kind carries a **login epoch** (`workspace/agent/internal/limitepoch`): a 64-character HMAC of
the provider account under a key that never leaves the home, sent as a 16-character prefix. The
member's own Console already receives that wire epoch from the usage chips (`limitEpoch`); ADR 0111
keeps it from other members and off the board. Signing in to A, then B, then A again brings back A's
epoch under a later generation (`epoch_since`). The ledger holds the current account per kind only.
claude names the account by its UUID, codex by its account id, copilot by the gh token itself (so a
token refresh looks like a new account).

### What it does not keep

- `limit_observation` holds **one row per (membership, kind, unit)**, replaced by each newer
  observation. Nothing older survives.
- When the generation changes, every row of the kind is **deleted**. That is right for "the current
  value" and leaves nothing to draw a history from.
- `accepted=true` from `RecordLimitObservations` means the generation was accepted, not that any
  unit was written: the per-unit upsert can be a no-op.
- The generation `UPDATE` locks the `limit_epoch` row only when the generation advances, so two
  same-generation writers are not serialised by it.
- While the tenant has the board off, the limit-board tables receive nothing (the on check runs
  outside the store transaction). The usage-reset notification keeps its own state either way.

### What the observations are like

- They arrive when the provider CLI runs and reports. Quota spent outside af (the same account on a
  laptop) is not seen until af's CLI reports again, so a series jumps.
- claude keeps an observation time **per window** (`fiveHourObservedAt` / `sevenDayObservedAt` in
  `agents/claude/statusline.go`); a re-render of the same numbers does not move it. The chip
  payload and the browser post, however, carry one time for both windows (the older of the two).
- claude's percent is a whole number.
- Within one window use only grows; a window ends at its `resetsAt`. Until the next real
  observation nothing is known about the new window (ADR 0111: "reset not yet observed").
- `resetsAt` is exact (seconds) from claude, codex, muse and agy's print JSON; agy's TUI fallback
  derives it from a minutes-resolution "Refreshes in" line, so the same reset can read seconds to
  a minute apart. A window that has not started can have no reset at all.
- The window length is known per unit for claude (300 / 10080 min), codex (the rollout's
  `window_minutes`), muse (sent by the provider) and agy (300 / 10080 min); copilot's pools have none.
- agy reports **remaining** percent per model group; groups differ by tier and account type (a
  Workspace account has no five-hour Gemini limit, Argon has a weekly limit only).
- One workspace per membership (`workspace` is unique per membership). A home re-creation makes a
  new HMAC key, so the same account then has a new epoch.

## Decision

### 1. Keep history in the Control Plane, as runs, written under the generation lock

**Storage.** A new table `limit_history_run` (membership, kind, unit, epoch, window_reset,
window_mins, used_pct, first_observed_at, last_observed_at, source). A row is a **run**: one value
observed one or more times in a row within one window. Unique key (membership, kind, unit, epoch,
first_observed_at); index on (membership, kind, unit, epoch, first_observed_at) for the read and on
last_observed_at for pruning. A restated value extends `last_observed_at`, so an agy scrape every
five minutes costs no rows, and `last_observed_at` is the latest real observation of the window
(what freshness reads, decision 3).

**What goes in.** Only real observations with their own per-window observation time:
- The Agent's snapshot already carries `observedAt` per unit.
- The chip payload and the browser post gain a per-window `observedAt` (claude's per-window
  fields; the other kinds already observe both windows at once). A browser post without it is
  still taken for the current value as today, and **never** for history.
- Derived values are never stored.

**Ordering.** Observations are placed by `observedAt`, never by arrival. A late one lands between
the runs it falls between: inside a run of the same value it changes nothing; inside a run of
another value it splits that run; next to a run of the same value in the same window it extends
it. A resend is a no-op. Two observations with the same second and different values: the first
written stays, the second is dropped and counted in a log line. The merge is a pure function,
table-tested with these cases.

**Windows.** Each observation is assigned to a window before values are compared:
- The window is (window_mins, window_reset). An observation within the tolerance of a known window
  reset belongs to it: 60 s for exact sources, 2 min when agy's reading came from the TUI. An exact
  reset replaces a fallback-derived one for the same window.
- A reset beyond the tolerance later than the current one, a change of window length, or a reading
  with no reset after one with a reset, starts a new window (the last case as a window with an
  unknown reset, drawn but never forecast).
- A value equal to the previous run's but in a new window is a new run; a value that returns to an
  earlier one inside the same window, after a different one, is a new run too.

**Serialisation.** Every call to `RecordLimitObservations` first locks the (membership, kind) row of
`limit_epoch` (inserting it when missing), then re-reads the generation and the tenant switch, then
writes the current value and the runs, all in one transaction. PostgreSQL takes the row lock with
`SELECT … FOR UPDATE`; SQLite's single writer gives the same order. `SetLimitBoardEnabled` locks the
tenant row the same way. Tests cover, on both databases: the same observation from both paths at
once, and a late write of generation A after A→B→A.

**Acceptance.** Phase 1 keeps the board's rule: only the current generation's observations. The
tenant switch is decided inside the transaction: a write that commits after "off" is refused, and an
observation older than the latest "on" is never written to history (a cache from the off period that
arrives later stays out). A generation change deletes the current value as today and **never** the
history.

**The board switch, for the owner.** While the board is off, the history and its labels are hidden
from the owner too, as the board's own values are (`limit_board.go`), and kept; they reappear when
the board is turned on, and age out by retention meanwhile.

**Retention.** 90 days, on `last_observed_at`, pruned in batches by a daily sweep; an observation
older than 90 days is refused on insert, so a stale cache cannot re-create what was pruned.
Membership deletion cascades on both databases. Reads are capped (span and rows per series).

Rejected: keeping the history in the Agent's home (unavailable while stopped, lost on a home wipe,
a second copy of what the CP has).

### 2. One line per provider account

- A series is (kind, unit, epoch). The **series key** is
  `hex(sha256("af-limit-series:" + kind + ":" + wire epoch))[:12]`, computed from the 16-character
  wire epoch the CP stores and the Agent sends, never from the Agent's internal 64-character value.
  It joins labels; it is not authorisation.
- The history route is **owner-only**: the CP-authenticated member reading their own membership. It
  is never part of the board, sharing, export or any other path to another member.
- The current account is the series of the epoch in `limit_epoch`, marked even when it has no runs
  yet (an epoch-only switch to B never shows A as current).
- **Labels**, in this order:
  1. **A nickname** the member sets: `limit_series_label` (membership, kind, series key, nickname,
     updated_at), owner-only `PUT` / `DELETE`; deleted with the membership.
  2. **A masked identity** from the Agent (`k1***@example.com`), from a label map the Agent writes
     **when it recognises an account** (the moment limitepoch records it), from the same local
     credentials the epoch came from: claude's `oauthAccount.emailAddress`, the e-mail in codex's
     `id_token`, muse's credential e-mail, agy's account e-mail. No e-mail, no label. An account seen before the map
     existed stays unlabelled. Served by the Agent at `GET /usage/account-labels` through the CP's
     relay with the member-origin mark (ADR 0113), so only the member's own press reads it. The
     CP relays it and **never stores or logs it**; that, not "never passes the CP", is the promise.
  3. "Account 1", "Account 2" in order of first observation.
- The Console caches the masked labels per user and membership, so a stopped workspace still shows
  them, and clears them on sign-out or when the membership is gone.
- Limits: a home re-creation splits one account into two lines (a new key); copilot's token-based
  identity splits one account at every token refresh, so copilot is not charted until phase 2
  settles a stable id.

### 3. Forecast to the reset, computed in the CP

A pure function (`limitForecast`, table-tested) answers for the **current account's** current window
of each unit, and only when all of these hold:

- the window length is a known positive number (decision 1's list; copilot never);
- the window reset is known, and start < newest observation < reset, with start = reset − length;
- the newest real observation (`last_observed_at`) is under 60 minutes old, and now is before the
  reset. Past either, the band is removed, including on a screen left open.

What it answers:

- **Average pace**: used ÷ (newest observation − start).
- **Recent pace**: least squares over the last 60 minutes, using run endpoints as points, when there
  are at least three distinct observation times spanning at least 15 minutes. Otherwise only the
  average pace is drawn.
- Both lines start at the newest real observation. A negative slope counts as zero; values clamp
  to 0–100. claude's whole-number steps widen the **drawn** band by one point; they do not move
  the run-out time.
- **Run-out**: the time remaining quota reaches 0 before the reset. When both lines reach it, the
  interval between them; when only the faster does, "from HH:MM"; otherwise none.

The CP computes it so a later MCP read and the memo queue can use the same answer.

### 4. The Console view

- A "Subscription limits" section in Settings → Usage, reachable from each usage chip's dropdown.
- One panel per (kind, unit): y is **remaining percent**, x is time; 5h panels default to the last
  48 hours, weekly panels to the last four weeks.
- One colour per account, labelled per decision 2; the current account marked.
- A run is drawn as a level from its first to its last observation; between two runs of one window
  the line steps with a dotted riser (nothing was observed in between). At a reset the line breaks
  and a vertical mark is drawn; the next window starts at its first real observation. Nothing is
  drawn back up to 100.
- The current window's forecast is drawn from the newest observation as a dashed line inside a
  shaded band, with the run-out time or interval.
- A new multi-series chart component (`TrendChart` draws one series).

### 5. agy joins the snapshot and the browser post, bound to its account

- A successful scrape is published as an immutable copy with the account e-mail it was made under
  and the time of the scrape, as copilot does. A scrape during which the account changed is
  discarded. `limitsnap` reads only that copy (or the usagestore entry of the same account) and
  never waits on `usageMu`.
- A switch or sign-out that the Agent can name sends the new epoch with no units, clearing the old
  board rows; an account it cannot name is left out, as today.
- Units are `<group>:5h` and `<group>:7d`. Group ids come from a fixed table covering both the
  print JSON and the TUI labels (`gemini`, `claude_gpt`, `argon`); an unknown group is skipped and
  logged; a group that disappears simply gets no more points. used = 100 − remaining; a bucket
  past its reset or with no reset is not sent.
- `limitKindUnits` accepts agy with those units. The board shows them under its visibility rules
  with display names for the group and window (it shows raw unit ids today, `limitBoard.ts`).
- **Coverage.** The reaper never sweeps a tenant with every tier clock off, so the browser post is
  extended to muse and agy (with per-window `observedAt` and the epoch) in phase 1; otherwise those
  tenants would get neither history nor board values for them.

### Phases

- **Phase 1**: decisions 1, 2, 4 and 5, and decision 3. Kinds charted: claude, codex, muse, agy.
  copilot's pools are stored as runs but not charted.
- **Phase 2**:
  - the weekly forecast from an hour-of-week profile of the account's previous weeks (at least
    two), in the member's display timezone, telling unobserved hours from hours of zero use;
  - copilot charted, after a stable account id replaces the token;
  - an Agent-side ring of change points pulled with a cursor (the shape of
    `control-plane/usage_history.go`). Points late within the current generation fill runs by
    decision 1's ordering. Points of an earlier generation carry the epoch they were observed
    under; whether history (never the current value) takes them is decided in #5627, and if not,
    the ring states that loss. The cursor advances in the transaction that writes the runs.

## Options rejected

| Option | Why rejected |
|---|---|
| Keep the history in the Agent's home | Unavailable while stopped, lost on a home wipe, and a second copy of observations the CP already has |
| One row per observation | An agy scrape every five minutes is about 290 rows a day per unit for no new information; runs keep the same facts and the freshness |
| Compare with the last row by arrival | A late observation then writes a duplicate or is lost; placement by observation time is the only order both paths share |
| Take the browser post's single observation time for history | It is the older window's time stamped on both, which moves a five-hour change into the past |
| Record history even when the tenant turned the board off | The switch is the tenant's "do not collect" |
| Delete the history on an account switch | Defeats the per-account lines |
| Store the masked e-mail in the CP | The Agent already knows it; storing it widens what the CP holds for no gain |
| Rely on the Agent token alone for the label route | Any caller with it could read every account's masked e-mail; the member-origin mark limits it to the member's press |
| Draw the line back to 100 at a reset | Nobody observed the new window yet (ADR 0111) |
| Interpolate linearly between readings | Draws use nobody observed |
| Forecast in the Console | The MCP read and the memo queue would need a second implementation |

## Consequences

- The CP gains two tables, a lock taken on every limit write, a pure run-merge and a pure forecast,
  an owner-only read route and a label route. The Agent gains per-window observation times on the
  chip payload, a label map, a relay route, and agy's published copy. The Console gains a view, a
  multi-series chart, the extended browser post and board display names for agy.
- Every limit write now takes the (membership, kind) lock, which serialises a member's two paths
  for one kind; that is a handful of writes a minute.
- The history is as complete as the observations: gaps where no af CLI ran, jumps where the account
  was used elsewhere, and in phase 1 nothing from an earlier generation that arrives late.
