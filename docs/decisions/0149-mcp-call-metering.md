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
  `subscriptions/listen` or a non-canonical body, all of which are legitimate traffic.
- The relay does not always see a call's outcome: a compressed answer passes unread, an SSE event
  over 4 MiB is let through unread, and a resumable stream may finish on a later GET
  (`relay_watch.go:13-21`).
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
- Tenant definitions live in `mcp_server` and reach the Agent by a five-minute pull into a cache
  that is kept when the CP cannot be reached (`mcpreg/tenant.go:11-16`, `:48`).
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
a compressed body, a body that is not one canonical JSON-RPC object). Only requests whose method is
`tools/call` are tool calls. Unclassifiable POSTs are counted separately and never as tool calls.

Attributing every call to a session, and telling the assistant and watch apart from sessions, is new
work: today the relay only attributes held calls. A call whose session cannot be found is recorded as
unattributed and still counts towards the member.

### 2. A call is counted when it is sent, not by how it ends

- **What counts.** One tool call is one `tools/call` the relay sends upstream. The relay-owned
  confirmation loop (`relay_elicit.go:395-458`: the held call and its retries with the person's
  answer) is one call. A retry that a CLI makes itself after an `input_required` is a new
  `tools/call` with its own id and is a separate call; the relay cannot tell it from an independent
  call.
- **When it counts.** The count is taken when the relay commits to sending the call, before it is
  forwarded. A call is released only when the relay knows it never left (no grant, a token refresh
  that failed, a connection refused before the request was written). A decline, a timeout, a lost
  answer and an error all keep the count, because the request was sent.
- **The date** is fixed at that moment, as the calendar date in the deployment's metering time zone
  (decision 5), and stored with the call. A call admitted at 23:59 and answered after midnight
  belongs to the earlier day.
- **The outcome** is a label beside the count, never a reason to give it back: `ok`, `tool_error`
  (a result with `isError`), `rpc_error`, `upstream_error`, `declined` (a person answered no, or the
  confirmation timed out), `limited` (refused by decision 5; not sent, not counted) and `unknown`
  (the relay could not read the end: a compressed or oversized answer, a broken or resumed stream).

### 3. The ledger stays in the workspace

- The Agent keeps, per date and definition, a durable counter of sent tool calls and unclassifiable
  POSTs, and an append-only JSONL log beside the token ledger
  (`~/.local/share/agent-fleet/usage/…`) with one row per call: time, date, definition id, origin
  (user or tenant), tool name, caller and outcome.
- Arguments, results and bodies are never written. A tool name comes from the client, so the log
  stores it only up to a fixed length and a fixed number of distinct names per definition and day,
  folding the rest into one "other" entry.
- The log is bounded the way the token ledger is.
- The member's own detailed view (by tool, caller and outcome, any definition) is served by the
  Agent to its owner, as the token ledger is. It does not go to the Control Plane.

### 4. The Control Plane gets tenant-definition totals only

- The CP collects, per membership, **date × tenant definition → tool call count**, plus the count of
  calls refused by the limit. Nothing about user-registered definitions, tool names, sessions or
  outcomes leaves the workspace.
- Collection is its own job, independent of the runtime (not the ecs-ec2-only usage-history pull). It
  shares the sampler's schedule, runs once before a workspace stops and once after it starts, and
  carries a cursor.
- The Agent reports absolute totals per date. The CP stores the higher of what it has and what it
  receives, so a repeated or out-of-order pull never adds twice and never moves a total backwards.
  A day stays provisional until a pull made after that day ended has covered it.
- The CP keeps the totals for a fixed retention period and knows the last successful pull per
  membership, so the Console can tell "no calls" from "not collected yet".
- The admin API checks that the caller is an admin of the membership's tenant and returns tenant
  definitions only.

### 5. Counts, not money; and an optional daily limit

**Counts, not money.** af shows counts and never converts them into a currency. This follows ADR 0048
decision 2: an estimate built from a unit price the operator has to keep current drifts silently,
and here the mismatch is worse, because one tool call can be several billed requests at different
bucket prices, and only successful ones bill.

- **Member view:** the member's own calls by day, definition and tool, with outcomes (from the
  Agent, decision 3).
- **Tenant admin view:** tenant definitions by member, day and definition (from the CP, decision 4),
  with whether each member's Agent has picked up the current limit (below).
- **Google definitions:** the panel links Google's cost estimator and project billing usage in the
  Cloud console, and says that af counts tool calls it sent while Google bills successful requests.

**The limit.**

- A tenant definition that goes through the relay (`auth: oauth`) may carry an optional **daily call
  limit per member**. Unset is the default and means no limit. It cannot be set on a static-header
  definition, which the relay never sees. It is a new `mcp_server` column, distributed with the
  definition.
- It limits **that definition's path**. A member who registers their own definition for the same
  server is not counted against it; tying several definitions to one Google project is not part of
  this ADR.
- The Agent enforces it with a lock per definition and date: read the counter, refuse at the limit,
  otherwise increment it durably, release the lock, then forward. Concurrent calls from several
  sessions therefore cannot both take the last slot.
- If the counter cannot be read or written, a limited definition refuses new tool calls with a
  message saying why. An unlimited definition keeps working and records the gap.
- At the limit the relay does not forward the call. It answers HTTP 200 with a complete `tools/call`
  result carrying the request's id, `isError: true` and text naming the definition, the limit and when
  it resets, the shape the relay already uses for a failed confirmation (`errorResult`,
  `relay_elicit.go:480-486`). The MCP specification says a client SHOULD show `isError` results to
  the model, so the agent can tell the member why. It is not HTTP 429, which some CLIs retry or read as
  a broken transport, and not a top-level JSON-RPC error, which a client only MAY pass on.
- On a limited definition the relay refuses what it cannot classify: a batch with HTTP 400, a
  compressed request body with 415, an ambiguous body with 400. Notifications, responses and other
  methods pass even at the limit.
- A limit set or raised mid-day applies to the counter as it stands; calls already sent that day
  count.
- A new or changed limit applies once the Agent has fetched the new set (normally within five
  minutes). While the CP is unreachable the Agent keeps its cached set, and with it the old limit,
  as the distribution cache already does. The admin view shows each member's last fetch so a limit
  that has not landed is visible.
- User-registered definitions get no limit; the member is the one paying for them.

**What the limit is not.** A session runs as the same uid as the Agent, so a member can edit the
counter, the cached limit, or use the grant without the relay. The limit stops a runaway agent from
spending the tenant's quota; it does not stop a member who sets out to get round it. A hard boundary
would need the counter and the grant outside the workspace, which this ADR does not take on.

**The day.** The metering time zone is one IANA zone for the whole deployment. The default is
`America/Los_Angeles`, on the assumption that Google's MCP window resets at midnight Pacific time,
which is not confirmed (open question 1). A day resets at the next local midnight, so it is 23 or
25 hours long when daylight saving changes. A clock moved backwards cannot free slots, because calls
already counted stay on the date they were admitted under.

### 6. Order

1. Classification, the counter, the workspace ledger and the member view (decisions 1–3).
2. The CP collection and the tenant admin view (decisions 4 and 5, counts).
3. The per-member daily limit (decision 5, limit).

Step 1 should land well before 2027-04-01, so tenants have counts before the first Scaled invoice.

## Rejected

- **Counting from transcripts or the Mirror.** That would cover servers outside the relay, but each
  CLI needs its own parser, the accuracy differs by kind, and af could still not cap those calls.
- **Converting counts into money with a declared unit price.** See decision 5 and ADR 0048 decision 2.
- **Importing Google's billing CSV.** It is per project, so it cannot be split by member, and it is a
  manual step that adds nothing the Cloud console does not already show.
- **Counting from the outcome row.** A call whose row is lost or never written (an Agent stopped
  mid-call, a full disk) would give its slot back.
- **Sending per-call or per-tool detail to the CP.** On a quiet day a per-tool, per-session total is
  the call history itself, and a member's own servers and tool names can be private. ADR 0029 keeps
  per-call detail in the workspace for the same reason.
- **Admission by the CP for every call, as `/internal/route/check` does for routes.** It adds a round
  trip per tool call, and it still would not be a hard boundary while the grant sits in the
  workspace.
- **A tenant-wide daily cap in af.** Google already enforces the project's 5,000 a day on Standard,
  and on Scaled the tenant sets quotas in the Cloud console.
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
