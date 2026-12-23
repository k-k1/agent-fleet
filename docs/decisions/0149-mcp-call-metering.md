# 0149. Meter MCP tool calls at the workspace relay, show counts rather than money, and let a tenant cap each member's daily calls per server

English | [日本語](0149-mcp-call-metering.ja.md)

- Status: **proposed** (2026-12-01). Documentation only: nothing is built. The Context facts were
  read on 2026-12-01 against checkout `43a63756e` and Google's
  [Quota and usage tiers](https://developers.google.com/workspace/guides/quota-usage-tiers) page.
- Follow-ups: #5629, #5630, #5631
- Related: [0119](0119-mcp-client-oauth.md) (the OAuth relay this meters) /
  [0146](0146-google-workspace-mcp.md) (the Workspace MCP preset, the first servers that bill) /
  [0029](0029-usage-accounting.md) (the token ledger, which keeps per-call detail in the workspace) /
  [0048](0048-member-cloud-cost.md) (decision 2: actual spend only, never an apportioned estimate) /
  [0104](0104-long-lived-member-workspace.md) (one workspace per identity × tenant) /
  [0031](0031-mcp-registry.md) (the registry and tenant distribution)

## Context

### What Google bills

- **Standard tier** is the default and never bills. A GA Workspace MCP server allows 5,000 requests
  per day, per project, per product, on top of per-minute rate limits; past that Google throttles
  until the quota window resets. The page does not say when that window resets; it gives midnight
  Pacific time only for the REST APIs' billing thresholds.
- **Scaled tier** needs a linked billing account and covers the whole Cloud project. From
  2027-04-01 Gmail, Calendar and Drive MCP usage is billed from the first **successful** request.
  The price depends on the operation's bucket (Light, Medium, Plus, Premium). Docs, Sheets, Slides,
  Chat and Tasks are not listed as billed. Enrolling does not raise quotas by itself; that takes a
  separate quota increase request.
- The unit is the **request**, and some tools count as several requests because they make several
  API calls. A `tools/call` that af sees is therefore not one billed unit.
- Google's Cloud console shows projected usage, a 30-day cost estimator and a per-service CSV of
  successful requests and tool calls. All of it is per project; per user it shows averages. It
  cannot name an af member or session.

So a tenant that stays on Standard is never billed, but one member's agent can spend the whole
project's 5,000 a day and stop everyone else. A tenant on Scaled pays per request and wants to know
who drives it before the first invoice.

### What af can see

- A session's, the Console assistant's and watch's OAuth MCP definitions are rewritten to the
  workspace relay (`relayDef`, `mcpreg/store.go:247-265`, `:301-322`; `mcpreg/watch.go:45-60`).
  stdio servers, remote servers with static headers, project MCP (ADR 0119 decision 1 scope) and
  the session's own `af` server are not; the CLI talks to them directly. The authenticated
  connection test sends `tools/list` to the server directly (`mcpreg/probe_grant.go:32-60`), never a
  tool call.
- The relay reads every POST body (`mcpreg/relay.go:293-300`). Only a definition flagged
  `elicitation: relay` has it parsed before forwarding (`relay.go:302-317`), and only that kind
  refuses a compressed body. For the rest, `callKey` derives `tools/call:<name>` after the upstream
  answer, for the refusal memory (`relay.go:337`, `relay_refusal.go:328-347`). The underlying
  `watchedCallID` (`relay_watch.go:33-49`) returns nothing for a notification, a response, a batch,
  `subscriptions/listen` or a non-canonical body. Some of those are valid messages that carry no
  key (a notification, a response, a listen stream, and a batch in the older protocol eras that
  allow one); others are malformed, and the confirmation parser already refuses those
  (`relay_elicit.go:128-160`).
- The relay does not always see a call's outcome. On paths that do not require inspection a
  compressed answer passes unread, an SSE event over 4 MiB is let through unread, and a resumable
  stream may finish on a later GET (`relay_watch.go:13-21`). The held path refuses a compressed
  answer instead (`relay_elicit.go:751-760`).
- After a 401 the relay refreshes the token and sends the request again (`relay.go:373-399`), so
  one call can reach the server more than once.
- The caller's session is looked up by `callerSession` (`relay_attrib.go:44-95`) only for calls held
  for a confirmation (`relay_elicit.go:1354-1368`). The lookup can also fail to verify a process or
  run out of its four concurrent slots.
- One Agent serves one membership (ADR 0104: one workspace per identity × tenant).
- A session runs as the same uid as the Agent (`docs/build/07-security.md:126-133`): anything the
  Agent keeps in the home, the OAuth grants included, is reachable from the member's own sessions.
- The Control Plane pulls usage history from Agents only on runtimes that name a box (ecs-ec2), and
  what it pulls is host statistics from `/workspace/usage-windows` (`control-plane/usage_history.go:70-75`).
  The token ledger is append-only JSONL inside the workspace (`usagex/ledger.go`); ADR 0029 keeps
  per-call detail there.
- The Console's usage series is answered by the Agent and relayed verbatim by the CP
  (`GET /api/usage/series`, `control-plane/relays_sessions.go:37-39`). The token ledger's daily
  files are deleted after a number of days (`usagex/ledger.go:246-254`); nothing bounds a day's size.
- Tenant definitions live in `mcp_server` and reach the Agent by a five-minute pull into a cache
  that is kept when the CP cannot be reached (`mcpreg/tenant.go:11-16`, `:48`). The poll's
  `FetchedAt` is the Agent's clock and is set even when some definitions were dropped
  (`tenant.go:55-66`, `:96-114`).
- Nothing counts relay tool calls today. The CP's in-memory ring of its own `/mcp` calls
  (`control-plane/internal/mcpsrv/mcp_calls.go`) is neither a counter nor kept.

## Decision

### 1. Scope: tool calls through the relay, every server, nothing else

af meters `tools/call` requests that pass through the workspace relay, for every definition it
fronts, user-registered and tenant-distributed alike. It is not Google-specific: Google's servers
are the first that bill, and other vendors' remote MCP servers are expected to follow.

Servers that do not go through the relay are out of scope: stdio, static-header remote servers,
project MCP and the session's own `af` server. af cannot cap them, and a count it cannot act on is
not worth a per-CLI transcript parser (see Rejected).

The relay classifies every POST before forwarding it, for every definition: one request (with its
method and, for `tools/call`, the tool name), a notification, a response, or unclassifiable (a batch,
a compressed body, a body that is not one canonical JSON-RPC object). A notification or a response
is only classified as such when it is a valid message of the protocol era in use; anything else is
unclassifiable. Only requests whose method is `tools/call` are tool calls. Unclassifiable POSTs are
counted separately and never as tool calls. Whether an unclassifiable POST may be forwarded is
decided under the metering lock against the definition set adopted at that moment (decision 5), like
a reservation. Classification adds to the existing guards: the
confirmation parser and the compression refusal of `elicitation: relay` definitions still apply.

Attributing every call to a session, and telling the assistant and watch apart from sessions, is new
work: today the relay only attributes held calls. A call whose session cannot be found is recorded as
unattributed and still counts towards the member.

### 2. A call is counted when it is sent, not by how it ends

- **What counts.** One tool call is one `tools/call` the relay sends upstream. The relay-owned
  confirmation loop (`relay_elicit.go:395-458`: the held call and its retries with the person's
  answer) is one call. A retry that a CLI makes itself after an `input_required` is a new
  `tools/call` with its own id and is a separate call; the relay cannot tell it from an independent
  call.
- **When it counts.** Before forwarding, the relay takes a **reservation**. The reservation becomes
  **sent** as soon as any attempt of the call has been written to the upstream connection, and is
  **released** only when no attempt was written: no grant, a token refresh that failed before the
  first attempt, a connection refused before the request was written. Every later attempt of the
  same call (the relay's own retry after a 401, the confirmation loop's retries) uses the same
  slot, so a failure there never gives it back. A decline, a timeout, a lost answer and an error all
  keep the count.
- **Reservations end.** The relay obtains a usable token before it takes the reservation, because a
  token refresh can wait on another call's lock (`relay.go:373-380`, `oauth_token.go:272-290`).
  A reservation has a deadline from the moment it is taken until its first attempt is written,
  separate from the stream, which has none (`relay.go:584-614`). Before its first write the relay
  moves the reservation from *reserved* to *writing* under the metering lock and persists that
  state. On a limited definition it writes only if both succeeded; on an unlimited one a failed
  persist does not stop the write and is tracked as a failed counter write (decision 5, coverage). Both *reserved* and *writing* are **unsettled** and hold a
  slot. At the deadline, a reservation still *reserved* is released under the same lock, and a relay
  that finds its reservation released does not send. A reservation still *writing* at the deadline
  has its upstream write aborted; it is then closed as **assumed sent** unless the relay knows no
  byte was written. Any reservation whose fate cannot be established (*writing* when the Agent
  restarted, a write error left it unclear) is closed the same way: it keeps its slot, is counted in
  the sent total, and the day carries the number of assumed calls. The deadline covers only the
  first write; the response stream that follows has no deadline. Settling a closed reservation again changes nothing, so a late completion cannot
  count it twice. The count can be too high, never too low.
- **The date.** The Agent persists an **open date**: the earliest date a new reservation may use.
  It advances at local midnight in the deployment's metering time zone (decision 5), whether or not
  any call was made, and it never moves back. Admission and the closure check also advance it first
  whenever the clock's date is later (a time zone change, a clock corrected forwards), so the open
  date is never behind a date already admitted under. A call is admitted under the open date and
  keeps it: a call admitted at 23:59 and answered after midnight belongs to the earlier day. A clock
  moved backwards, a restart or a change of metering time zone cannot reopen a closed date. If the
  advanced open date cannot be persisted, limited definitions admit nothing.
- **One lock.** Taking, settling, releasing and closing reservations, advancing the open date and
  writing the day record all happen under one metering lock per Agent. The day record is read,
  changed and written back whole under that lock, so two definitions' updates cannot overwrite each
  other. Adopting a new definition set (its revisions, limits and coverage) also happens under it,
  and a reservation is judged against the set adopted at that moment, not the one the relay read
  when the request arrived (`relay.go:287-291`). The lock is held only for that bookkeeping, never
  while a token is prepared or a call is forwarded.
- **The outcome** is a label beside the count, never a reason to give it back: `ok`, `tool_error`
  (a result with `isError`), `rpc_error`, `upstream_error`, `declined` (a person answered no, or the
  confirmation timed out), `limited` (refused by decision 5; not sent, not counted) and `unknown`
  (the relay could not read the end: a compressed or oversized answer, a broken or resumed stream).

### 3. The ledger stays in the workspace

- The Agent keeps two things with different lifetimes:
  - **Counters**: one record per date holding every definition used that day, written atomically:
    reserved, sent and assumed tool calls, unclassifiable POSTs, calls refused by the limit, the
    day's coverage (decision 5), and the Agent runs that touched the date (decision 5, runs). A
    definition absent from an existing record had no calls that day unless a run makes it partial;
    a record missing for a date the Agent metered is lost. The open date's record and any record
    with an open reservation are always kept; a closed date's record is kept for a fixed window (for
    example 90 days) and then deleted, whether or not the CP collected it. User-registered
    definitions follow the same window.
  - **A detail log**, an append-only JSONL beside the token ledger
    (`~/.local/share/agent-fleet/usage/…`), one row per call: time, date, definition id, origin
    (user or tenant), tool name, caller and outcome.
- Arguments, results and bodies are never written. A tool name comes from the client, so the log
  stores it only up to a fixed length and a fixed number of distinct names per definition and day,
  folding the rest into one "other" entry.
- The detail log has a cap per day in rows and bytes, past which it records only how many rows it
  left out; calls refused by the limit are counted, not logged one by one. It is deleted after a
  number of days, like the token ledger. The cap bounds what the log itself takes; when storage runs
  out anyway, a failed counter write is handled by the coverage rules (decision 5).
- The member's own detailed view (by tool, caller and outcome, any definition) is answered by the
  Agent and relayed verbatim by the CP to the member who owns the workspace, the way
  `/api/usage/series` is. The CP does not store it, log its body, include it in any admin API, or
  fetch it on a schedule.

### 4. The Control Plane gets tenant-definition totals only

- The CP collects, per membership, **date × tenant definition → sent tool calls**, with how many of
  them were assumed, plus the count of calls refused by the limit. Open reservations are never
  reported. Nothing about user-registered
  definitions, tool names, sessions or outcomes is collected.
- Collection is its own job, independent of the runtime (not the ecs-ec2-only usage-history pull). It
  shares the sampler's schedule, runs once before a workspace stops and once after it starts, and
  carries a cursor.
- Sent counts (assumed ones included) only grow, so the Agent reports absolute totals per date and
  the CP stores the higher of what it has and what it receives: a repeated or out-of-order pull
  never adds twice and never moves a total backwards.
- Each date carries two independent flags, and both only move one way. **Closure**: open (the open
  date has not passed it, or a reservation dated that day is open) → closed. **Coverage**: complete
  → partial (decision 5). The CP merges what it receives the same way: closed wins over open,
  partial over complete. A date the Agent no longer has and the CP never received is shown as
  **not collected**; what the CP already holds is kept for its own retention period, regardless of
  the Agent's window. The Console never shows a missing day as zero.
- The answer also returns the CP's stored totals, so the Agent can notice its own counter is
  below what was already collected (decision 5).
- The admin API checks that the caller is an admin of the membership's tenant and returns tenant
  definitions only.

### 5. Counts, not money; and an optional daily limit

**Counts, not money.** af shows counts and never converts them into a currency. This follows ADR 0048
decision 2: an estimate built from a unit price the operator has to keep current drifts silently,
and here the mismatch is worse, because one tool call can be several billed requests at different
bucket prices, and only successful ones bill.

- **Member view:** the member's own calls by day, definition and tool, with outcomes (from the
  Agent, decision 3).
- **Tenant admin view:** tenant definitions by member, day and definition, with each day's closure and coverage and the assumed calls shown as part of the total
  (from the CP, decision 4), and whether each member's Agent has applied the current limit (below).
- **Google definitions:** the panel links Google's cost estimator and project billing usage in the
  Cloud console, and says that af counts tool calls it sent (assumed ones included) while Google
  bills successful requests.

**The limit.**

- A tenant definition that goes through the relay (`auth: oauth`) may carry an optional **daily call
  limit per member**. Unset is the default and means no limit. It cannot be set on a static-header
  definition, which the relay never sees. It is a new `mcp_server` column, distributed with the
  definition.
- It bounds **the logical tool calls on that definition's path**, not Google requests (one call can
  be several) and not the project's whole spend. A member who registers their own definition for
  the same server, possibly with the same OAuth client, is not counted against it; tying several
  definitions to one Google project is not part of this ADR.
- The Agent enforces it under the metering lock (decision 2): read sent (assumed included) plus
  unsettled reservations (*reserved* and *writing*), refuse at the
  limit, otherwise record a reservation durably, release the lock, then forward. Concurrent calls
  from several sessions therefore cannot both take the last slot.
- **Coverage.** A limited definition is write-ahead: its reservation is durably written before the
  call is forwarded, and a call whose reservation cannot be written is refused. Its count can only
  be too high (assumed calls), never too low. An unlimited definition is best-effort: a failed write
  does not stop the call. A date × definition becomes **partial**, and never goes back, when:
  - a counter write failed while calls went on;
  - a run in which the definition was unlimited did not end cleanly (see runs, below);
  - an unclassifiable POST was forwarded (marked under the same lock that allowed it; on a limited
    definition it is refused instead);
  - metering began after the date opened (a first start, an upgrade);
  - the day's record is lost or unreadable;
  - its sent count is below what the CP has already collected for that date (an older copy of the
    store was restored).
- On a partial day a limited definition refuses new tool calls until the next open date, with a
  message saying why, and the admin view shows it. This covers a limit set mid-day on a definition
  whose day is already partial. An unlimited definition keeps working.
- **Runs.** Each Agent run writes a run entry, with the set of definitions it meters best-effort
  (every unlimited one, used or not), into the open date's record: when it starts, as part of the
  same write that advances the open date (so a run is tied to every date it admits under before any
  call on that date is forwarded), and before any change of policy takes effect. Failed counter
  writes are tracked per date × definition, in memory from the moment they happen and persisted
  when possible. At a clean stop the run records, in each record it touched, that it ended and which
  definitions had a failed write on that date. On start, a run entry without that end marks its
  best-effort definitions partial on that date; a definition with a recorded failed write is
  partial on that date only. A date whose record cannot be written when the open date advances is
  lost (see above), so it can never read as complete. On start, if the last run has no end mark and
  the dates between its last record and today have no record, every best-effort definition is
  partial on each of those dates and on today when its record is created, because the earlier run
  may have forwarded calls on them. A run forwards a call, of any definition, only under an open
  date whose record holds its run entry: until that entry is written it answers every relayed
  `tools/call` with the `isError` result saying metering is unavailable, refuses every
  unclassifiable POST (which may hide a tool call) with HTTP 503, and retries the write on the next
  call. A crash after an unwritten entry therefore cannot leave forwarded calls behind a
  record that reads as a clean run.
- A definition moves from unlimited to limited only after the Agent has durably written its current
  coverage, marking it partial first if it has a failed write today; if that cannot be written, the
  new limit takes effect as refusing every call until the next open date.
- At the limit the relay does not forward the call. It answers HTTP 200 with a complete `tools/call`
  result carrying the request's id, `isError: true` and text naming the definition, the limit and when
  it resets, the shape the relay already uses for a failed confirmation (`errorResult`,
  `relay_elicit.go:480-486`). The MCP specification says a client SHOULD show `isError` results to
  the model, so the agent can tell the member why. It is not HTTP 429, which some CLIs retry or read as
  a broken transport, and not a top-level JSON-RPC error, which a client only MAY pass on.
- On a limited definition the relay refuses what it cannot classify: a batch with HTTP 400, a
  compressed request body with 415, an ambiguous body with 400. Valid notifications, responses and
  other methods pass even at the limit.
- A limit set or raised mid-day applies to the counter as it stands; calls already sent that day
  count (on a complete day; see above).
- A new or changed limit applies once the Agent has fetched and adopted the new set (normally within
  five minutes). While the CP is unreachable the Agent keeps its cached set, and with it the old
  limit, as the distribution cache already does. Each definition carries a revision; the Agent
  reports the revision it has actually adopted for each definition (not the time of its last poll,
  which advances even when a definition was dropped), and the admin view compares it with the CP's
  current one, so a limit that has not landed is visible. The CP keeps what the Agent's current
  run reported: a report of another run replaces the earlier run's revisions and drops the
  definitions it does not name, so a workspace rolled back to an Agent that reports none reads as
  not having adopted the limit (#5738).
- User-registered definitions get no limit: the tenant did not distribute them. Who Google bills for
  them depends on whose OAuth client they use, which can be the tenant's.

**What the limit is not.** A session runs as the same uid as the Agent, so a member can edit the
counter, the cached limit, or use the grant without the relay. The limit bounds how many tool calls
a runaway agent makes on one path; it does not guarantee the project's quota or spend, and it does
not stop a member who sets out to get round it. A restored older copy of the store is caught only
once the CP has collected a higher count. A hard boundary would need the counter and the grant
outside the workspace, which this ADR does not take on.

**The day.** The metering time zone is one IANA zone for the whole deployment. The default is
`America/Los_Angeles`, on the assumption that Google's MCP window resets at midnight Pacific time,
which is not confirmed (open question 1). A day resets at the next local midnight, so it is 23 or
25 hours long when daylight saving changes. A clock moved backwards cannot free slots: the open date
never goes back (decision 2), so a closed date is never admitted under again.

### 6. Order

1. Classification, the counter, the workspace ledger and the member view (decisions 1–3).
2. The CP collection and the tenant admin view (decisions 4 and 5, counts).
3. The per-member daily limit (decision 5, limit).

Steps 1 and 2 should land well before 2027-04-01, so tenant admins have counts before the first
Scaled invoice.

## Rejected

- **Counting from transcripts or the Mirror.** That would cover servers outside the relay, but each
  CLI needs its own parser, the accuracy differs by kind, and af could still not cap those calls.
- **Converting counts into money with a declared unit price.** See decision 5 and ADR 0048 decision 2.
- **Importing Google's billing CSV.** It is per project, so it cannot be split by member, and it is a
  manual step that adds nothing the Cloud console does not already show.
- **Counting from the outcome row.** A call whose row is lost or never written (an Agent stopped
  mid-call, a full disk) would give its slot back.
- **Collecting or storing per-call or per-tool detail in the CP** (on a schedule, for admins, or at
  rest; relaying the owner's own view is decision 3). On a quiet day a per-tool, per-session total is
  the call history itself, and a member's own servers and tool names can be private. ADR 0029 keeps
  per-call detail in the workspace for the same reason.
- **Admission by the CP for every call, as `/internal/route/check` does for routes.** It adds a round
  trip per tool call, and it still would not be a hard boundary while the grant sits in the
  workspace.
- **A tenant-wide daily cap in af.** Google already enforces the project's 5,000 a day on Standard,
  and on Scaled a higher quota takes a quota increase request to Google.
- **Metering at the egress gateway.** It sees TLS, not the JSON-RPC body, and cannot name the tool.

## Open questions

1. When does Google's 5,000-a-day window for Workspace MCP reset? The default time zone in decision 5
   depends on it.
2. Does Google count the `input_required` round as a request, or only the retried call? af counts the
   relay-owned loop as one call either way.

## Consequences

- The relay parses every POST before forwarding it and writes the counter durably on every tool
  call, which adds latency to each call. It has to stay small next to the upstream round trip.
- Refusing unclassifiable bodies on limited definitions breaks a client that sends batches there. MCP
  removed JSON-RPC batching in 2025-06-18, so this is expected to be rare.
- Unclassifiable POSTs on unlimited definitions may carry tool calls the counts miss; the member view
  shows how many there were.
- A new meter or log directory whose parent could not be synced is remembered only by the run that
  made it: after a restart it reads as an existing directory, and a sync that keeps failing there is
  ignored. Accepted as a limit (#6883). Remembering it would take a mark written before the directory
  is made, for a failure that has to outlast a restart.
