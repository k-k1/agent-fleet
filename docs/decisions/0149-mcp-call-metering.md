# 0149. Meter MCP tool calls at the workspace relay, show counts rather than money, and let a tenant cap each member's daily calls per server

English | [日本語](0149-mcp-call-metering.ja.md)

- Status: **proposed** (2026-12-01). Documentation only: nothing is built. The Context facts were
  read on 2026-12-01 against checkout `43a63756e` and Google's
  [Quota and usage tiers](https://developers.google.com/workspace/guides/quota-usage-tiers) page.
- Follow-ups: #5629, #5630, #5631
- Related: [0119](0119-mcp-client-oauth.md) (the OAuth relay this meters) /
  [0146](0146-google-workspace-mcp.md) (the Workspace MCP preset, the first servers that bill) /
  [0029](0029-usage-accounting.md) (the token ledger, whose shape the call ledger copies) /
  [0048](0048-member-cloud-cost.md) (decision 2: actual spend only, never an apportioned estimate) /
  [0104](0104-long-lived-member-workspace.md) (one workspace per identity × tenant) /
  [0031](0031-mcp-registry.md) (the registry and tenant distribution)

## Context

### What Google bills

- **Standard tier** is the default and never bills. A GA Workspace MCP server allows 5,000 requests
  per day, per project, per product; past that Google throttles until the window resets.
- **Scaled tier** needs a linked billing account and covers the whole Cloud project. From
  2027-04-01 Gmail, Calendar and Drive MCP usage is billed from the first request. The price
  depends on the operation's bucket (Light, Medium, Plus, Premium). Docs, Sheets, Slides, Chat and
  Tasks are not listed as billed.
- The unit is the **request**, and some tools count as several requests because they make several
  API calls. A `tools/call` that af sees is therefore not one billed unit.
- Google's Cloud console shows projected usage, a 30-day cost estimator and a per-service CSV of
  successful requests and tool calls. All of it is per project; per user it shows averages. It
  cannot name an af member or session.

So a tenant that stays on Standard is never billed, but one member can spend the whole project's
5,000 a day and stop everyone else. A tenant on Scaled pays per request and wants to know who drives
it before the first invoice.

### What af can see

- Every OAuth MCP server, user-registered or tenant-distributed, goes through the workspace relay
  (ADR 0119). stdio servers, remote servers with static headers and the session's own `af` server do
  not; the CLI talks to them directly.
- The relay reads every POST body (`mcpreg/relay.go:293-300`) and already derives
  `tools/call:<name>` from it for every definition (`callKey`, `relay_refusal.go:328-347`), through a
  top-level token pass (`relay_watch.go:33-49`). A batch, a notification or a non-canonical body
  yields no key, and only definitions flagged `elicitation: relay` refuse a compressed body.
- The Console assistant (`chatx/chat_mcp.go:31-35`) and watch (`watch.go:57`) use the same relay.
- One Agent serves one membership (ADR 0104: one workspace per identity × tenant), so the member is
  implicit at the relay. The session is found by `callerSession` (`relay_attrib.go`), at most four
  lookups at once; past that a call goes unattributed.
- Usage reaches the Control Plane by pull: the sampler calls each running Agent
  (`control-plane/usage.go:120`, `:147`). The token ledger is append-only JSONL inside the workspace
  (`usagex/ledger.go`). There is no general Agent-to-CP event channel.
- Tenant definitions live in `mcp_server` and reach the Agent by a five-minute pull
  (`mcpreg/tenant.go:48`).
- Nothing counts relay tool calls today. The closest thing is the CP's in-memory ring of its own
  `/mcp` calls (`control-plane/internal/mcpsrv/mcp_calls.go`), which is neither a counter nor kept.

## Decision

### 1. Scope: tool calls through the relay, every server, nothing else

af meters `tools/call` requests that pass through the workspace relay, for every definition it
fronts, user-registered and tenant-distributed alike. It is not Google-specific: Google's servers
are the first that bill, and other vendors' remote MCP servers are expected to follow.

Servers that do not go through the relay are out of scope: stdio, static-header remote servers and
the session's own `af` server. af cannot cap them, and a count it cannot act on is not worth a
per-CLI transcript parser (see Rejected).

Only `tools/call` is counted. `initialize`, `server/discover`, `tools/list`, resources, skills and
notifications are not.

### 2. The ledger lives in the workspace; the Control Plane pulls daily aggregates

- The relay appends one row per logical tool call to a JSONL ledger beside the token ledger
  (`~/.local/share/agent-fleet/usage/…`): time, server id, definition origin (user or tenant), tool
  name, caller (session name, `assistant`, `watch` or unattributed), and outcome.
- Outcomes: `ok`, `tool_error` (a result with `isError`), `rpc_error`, `upstream_error` (transport or
  HTTP failure), `declined` (a person answered no on the confirmation card), `limited` (refused by
  decision 4), `unclassified` (a body the relay could not read as one request; see decision 4).
- An `input_required` round and its retry are one logical call. The row records that a confirmation
  happened; whether Google bills the first round is an open question.
- Arguments, results and request bodies are never written. The tool name is the finest detail.
- The CP pulls per-day aggregates (date, server, origin, tool, caller, outcome, count) with the
  existing usage pull and stores them per membership. It never pulls rows.

### 3. Counts, not money

af shows counts and never converts them into a currency. This follows ADR 0048 decision 2: an
estimate built from a unit price the operator has to keep current drifts silently, and here the
mismatch is worse, because one tool call can be several billed requests at different bucket prices.

- **Member view:** the member's own calls by day, server and tool, with outcomes.
- **Tenant admin view:** tenant-distributed servers only, by member, day and server. A member's own
  registered servers are not shown to the admin; their names can be private.
- **Google servers:** the panel links Google's cost estimator and project billing usage in the Cloud
  console, and says that af counts tool calls while Google bills requests.

### 4. A tenant admin may cap calls per member, per day, per server

- A tenant definition gets an optional **daily call limit per member**. Unset means no limit, which is
  the default. It is a new `mcp_server` column, distributed with the definition.
- The Agent enforces it alone: with one workspace per member per tenant, its own ledger is the
  member's whole count. No per-call round trip to the CP.
- Before forwarding a `tools/call`, the relay counts today's calls for that server with outcomes
  other than `limited` and `declined`. At the limit it does not forward, and answers the CLI with a
  JSON-RPC error whose message names the server, the limit and when it resets, so the model can tell
  the member why. It is not an HTTP 429, which some CLIs retry or treat as a broken transport.
- On a definition with a limit, the relay refuses a body it cannot classify (a batch, a compressed
  body) instead of passing it uncounted. Without a limit such a body passes and is recorded as
  `unclassified`.
- The day window is one fixed time zone for the whole deployment. The default is
  `America/Los_Angeles`, on the assumption that Google's daily quota resets at midnight Pacific
  time; that is not confirmed for Workspace MCP (open question 1).
- User-registered servers get no limit; the member is the one paying for them.

### 5. Order

1. The ledger, the outcomes and the CP pull (decisions 1 and 2).
2. The member and admin views (decision 3).
3. The per-member daily limit (decision 4).

Step 1 should land well before 2027-04-01, so tenants have counts before the first Scaled invoice.

## Rejected

- **Counting from transcripts or the Mirror.** That would cover servers outside the relay, but each
  CLI needs its own parser, the accuracy differs by kind, and af could still not cap those calls.
- **Converting counts into money with a declared unit price.** See decision 3 and ADR 0048 decision 2.
- **Importing Google's billing CSV.** It is per project, so it cannot be split by member, and it is a
  manual step that adds nothing the Cloud console does not already show.
- **Admission by the CP for every call, as `/internal/route/check` does for routes.** It adds a round
  trip per tool call. ADR 0104's one-workspace rule makes the Agent's own count sufficient.
- **A tenant-wide daily cap in af.** Google already enforces the project's 5,000 a day on Standard,
  and on Scaled the tenant sets quotas in the Cloud console.
- **Metering at the egress gateway.** It sees TLS, not the JSON-RPC body, and cannot name the tool.

## Open questions

1. When does Google's 5,000-a-day window for Workspace MCP reset? The default time zone in decision 4
   depends on it.
2. Does Google count the `input_required` round as a request, or only the retried call?

## Consequences

- The relay starts writing to disk on every tool call. The ledger has to be bounded the way the token
  ledger is.
- Refusing unclassifiable bodies on limited definitions can break a server that sends batches. MCP
  removed JSON-RPC batching in 2025-06-18, so this is expected to be rare.
- A call that falls past the four attribution lookups still counts towards the member's limit; only
  its session is unknown.
