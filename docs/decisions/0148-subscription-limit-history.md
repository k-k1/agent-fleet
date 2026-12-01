# 0148. Subscription limit history: keep every observed window per account, chart remaining quota, and forecast it to the reset

English | [日本語](0148-subscription-limit-history.ja.md)

- Status: **proposed** (2026-12-01). Documentation only: nothing is built. The Context facts were
  read on 2026-12-01 against checkout `43a63756e`.
- Follow-ups: #5626 (phase 1) / #5627 (phase 2)
- Related: [0111](0111-member-collaboration.md) decision 6 (the limit board, its observation
  contract and the login epoch this history is keyed by) /
  [0029](0029-usage-accounting.md) (token usage, a different ledger this does not touch)

## Context

### What af already observes

Every subscription kind's quota reaches the Control Plane already, under ADR 0111 decision 6:

- The Agent adds a `limits` snapshot to `GET /sessions` (`workspace/agent/internal/limitsnap`),
  read by the reaper, and the Console posts the same fields to
  `POST /api/notifications/usage-observations`. Both land in `recordLimitKind`
  (`control-plane/limit_board.go`).
- Covered today: claude and codex `5h` / `7d`, muse `window` / `weekly` (with their length),
  copilot credit pools. agy is left out because its refresh scrapes the TUI.
- Each kind carries a **login epoch** (`workspace/agent/internal/limitepoch`): an HMAC of the
  provider account under a key that never leaves the home. Signing in to A, then B, then A again
  brings back A's epoch, under a later generation (`epoch_since`).

### What it does not keep

- `limit_observation` holds **one row per (membership, kind, unit)**, replaced by each newer
  observation. Nothing older survives.
- When the generation changes, every row of the kind is **deleted** (`RecordLimitObservations`),
  which is right for "the current value" and leaves nothing to draw a history from.
- Nothing is recorded at all while the tenant has turned the board off.

### What the observations are like

- They arrive when the provider CLI runs and reports: a claude statusLine render, a codex rollout
  line, a muse push, an agy scrape. Quota spent outside af (the same account on a laptop) is not
  seen until af's CLI reports again, so a series jumps.
- claude's percent is a whole number (the server reports utilisation to two decimals).
- Within one window use only grows; a window ends at its `resetsAt`, and the next one starts from
  zero. `resetsAt` can drift by seconds between readings of the same window.
- agy reports **remaining** percent per model group (`GEMINI MODELS`, `CLAUDE AND GPT MODELS`),
  weekly on every tier and five-hourly on paid tiers. Its cache is filled by the chip's poll
  (TTL five minutes) and by the card's refresh.

## Decision

### 1. Keep history in the Control Plane, beside the current value

- A new append-only table `limit_observation_history` (membership, kind, unit, epoch, used_pct,
  resets_at, window_mins, observed_at, received_at, source), written in the same transaction as
  `RecordLimitObservations`, under the same acceptance: only the current generation's
  observations, only from tenants whose board is on. A tenant that turned the board off has said
  "do not collect", and that covers history too.
- A row is written only when it says something new for (membership, kind, unit, epoch): a
  different `used_pct`, or a different window (`resets_at` more than a minute away from the last
  row's). A restated reading costs nothing. A busy five-hour window is about a hundred rows.
- A generation change deletes the current value as today and **never** the history.
- Retention: 90 days from `observed_at`, pruned by a daily sweep. Membership deletion cascades.
- Derived values (a window rolled past its reset) are never stored, as for the current value.

Rejected: keeping the history in the Agent's home. It is unavailable while the workspace is
stopped, lost with a home wipe, and the CP already holds the same observations. The Agent's ring
of change points (phase 2) feeds the CP; it does not replace it.

### 2. One line per provider account

- A series is (kind, unit, epoch). Accounts are separate lines however often the member switches
  between them, because the epoch is the account's.
- The epoch itself still never leaves the CP. The history route returns, **to the member alone**,
  a series key `sha256(epoch)[:12]`: one-way from a value that is already one-way, and useless to
  anyone without the home's key.
- Two labels, both optional, the member's own view only:
  - **A nickname** the member sets, stored in the CP under (membership, kind, series key).
  - **A masked identity** from the Agent: `GET /usage/account-labels` answers
    `{series key: "k1***@example.com"}` from a small local map the Agent keeps of every account it
    has seen (epoch → masked identity, in the Agent's state dir). The masked form never reaches the
    CP. The Console caches it in the browser, so a stopped workspace still shows the last labels.
  - With neither, the line is "Account 1", "Account 2" in order of first observation, and the
    current account is marked.
- Known limit: the HMAC key is per home, so the same account in two workspaces of one member
  makes two lines.

### 3. Forecast to the reset, computed in the CP

A pure function (`limitForecast`, table-tested like `memoPickBatch`) answers, for the current
window of each series:

- **Pace**: two rates, the window average (used ÷ time since the window started, start =
  `resetsAt − windowMins`) and the recent slope (least squares over the last 60 minutes, at least
  three distinct readings). The forecast is the band between them.
- **Answer**: remaining percent at the reset, and the time the quota runs out when the band
  crosses zero before the reset.
- **Honesty**: no forecast with fewer than three readings in the window, or when the newest is
  stale (ADR 0111: 60 minutes). claude's whole-number steps widen the band by ±1 point.
- Phase 2 replaces the weekly window's linear pace with an hour-of-week profile learnt from the
  account's previous weeks (at least two), scaled to this week's pace, because a straight line
  spends the nights and weekends the member does not work.

The CP, not the Console, computes it so that a later MCP read (`get_agent_usage`) and the memo
queue can use the same answer.

### 4. The Console view

- A "Subscription limits" section in Settings → Usage, reachable from each usage chip's dropdown.
- One panel per (kind, unit): y is **remaining percent**, x is time; 5h panels default to the last
  48 hours, weekly panels to the last four weeks.
- One colour per account; vertical marks at each reset, where the line returns to 100.
- Between two readings of the same window the line holds the earlier value and steps (a dotted
  riser), because nothing was observed in between. Across a reset it breaks.
- The current window's forecast is a dashed line inside a shaded band to the reset, with the
  run-out time when there is one.
- A new multi-series chart component: `TrendChart` draws one series.

### 5. agy joins the snapshot, read from its cache only

- `limitsnap` carries agy's **cached** reading; building the snapshot never scrapes.
- Units are `<group>:5h` and `<group>:7d`, with the group slugged from its label (`gemini`,
  `claude_gpt`); used = 100 − remaining. A stale limit (past its reset) is left out.
- `limitKindUnits` accepts agy with those units. The board shows them under the same visibility
  rules as every other kind.

### Phases

- **Phase 1**: decisions 1, 2, 4 and 5; decision 3's linear band. Kinds: claude, codex, muse, agy.
  copilot's pools are stored by the same write but not charted yet.
- **Phase 2**: the weekly hour-of-week forecast; copilot's monthly pools in the view; the Agent's
  ring of change points pulled with a cursor (as `control-plane/usage_history.go` pulls minutes),
  so readings between two reaper sweeps are kept.

## Options rejected

| Option | Why rejected |
|---|---|
| Keep the history in the Agent's home | Unavailable while stopped, lost on a home wipe, and a second copy of observations the CP already has |
| Record history even when the tenant turned the board off | The switch is the tenant's "do not collect"; history is more collection, not less |
| Delete the history on an account switch, like the current value | Defeats the per-account lines the member asked for |
| Return the epoch to the member as the series key | ADR 0111 keeps the epoch inside the CP; a hash of it is enough to join the Agent's labels |
| Store the masked e-mail in the CP | ADR 0111 keeps the provider e-mail off the board; holding even a masked one in the CP widens what it stores for no gain, since the Agent already knows it |
| Interpolate linearly between readings | Draws use nobody observed; a step with a dotted riser says what is known |
| Forecast in the Console | The MCP read and the memo queue would need a second implementation |

## Consequences

- One table, one write in an existing transaction, one read route and one pure function in the
  CP; one small endpoint and a label map in the Agent; one view and one chart component in the
  Console.
- The history is as complete as the observations: gaps where no af CLI ran, jumps where the
  account was used elsewhere. The view says so instead of hiding it.
- agy starts appearing on the limit board too, for members who publish it.
