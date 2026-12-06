# 0146. Google Workspace MCP servers: a tenant-distributed OAuth MCP with one sign-in, and confirmations answered by a person in the Console

English | [日本語](0146-google-workspace-mcp.ja.md)

- Status: **accepted** (2026-11-25), built in #5173, #5174 and #5175, and run against real Google
  servers on 2026-11-28 (#5178, see Notes). The Context facts were measured on 2026-11-25 against
  Google's public metadata and an unauthenticated `tools/list`.
- Tracking: #5179
- Follow-ups: #5173, #5175, #5174, #5177, #5176, #5178, #5445, #5446, #5447, #5448, #5449
- Related: [0119](0119-mcp-client-oauth.md) (OAuth for registered MCP servers and the relay this
  builds on, and whose "the relay does not parse MCP" decision 6 narrows) /
  [0031](0031-mcp-registry.md) (the registry and tenant distribution) /
  [0032](0032-mcp-2026-07-28.md) (the protocol revision Google's servers speak) /
  [0015](0015-agent-managed-driver.md) (the managed drivers' interaction channel) /
  [0107](0107-google-cloud-profiles.md) (the wrapper shape decision 8 borrows) /
  [0122](0122-egress-gateway.md) (the egress allowlist)

## Context

Google made dedicated remote MCP servers for Workspace (Gmail, Drive, Docs, Sheets, Slides,
Calendar, Chat, People, Tasks, Classroom, universal search) and the Workspace CLI `gwscli` generally
available on 2026-11-25. From **2027-02-01** Google technically requires AI agents to use those
instead of the Workspace REST APIs. Ordinary apps keep the REST APIs. Usage-quota billing starts on
**2027-04-01** and is charged to the Cloud project that owns the OAuth client. The Workspace AI Tools
Addendum forbids permanent storage of raw data, extended retention of derived data, model training
and bulk scraping.

What Google asks of a client:

- **An agent-flagged OAuth client.** "Use this client for an AI-powered agent" is a checkbox on an
  ordinary client ID, and the Workspace servers reject calls authorized with any other client. The
  setup guide names a **Web application** client for hosted MCP clients.
- **Form elicitation.** Before sending mail, changing sharing, trashing or bulk edits (and whatever
  admin policy adds), a `tools/call` answers `resultType: "input_required"` with a form
  `elicitation/create`. The client retries the identical call with the opaque `requestState` and
  `inputResponses`. Options are `ALLOW_ONCE` / `DENY_ONCE`, and `ALLOW_TOOL_ALWAYS` where policy
  allows it. A client that does not declare `elicitation.form` gets JSON-RPC `-32021`. Each server
  also serves `/mcp/v1self`, which omits the tools that always need approval, for hosts without
  elicitation.
- **Protocol.** Stateless Streamable HTTP, POST only, MCP 2026-07-28.

What af already has (ADR 0119): `auth: oauth` definitions, tenant distribution, a tenant
pre-registered confidential client whose secret stays in the CP, the CP callback
`{PUBLIC_BASE_URL}/oauth2/mcp/callback`, and a relay in the workspace that injects the token and passes
bytes through.

Measured gaps (2026-11-25):

1. The PRM at `https://gmailmcp.googleapis.com/.well-known/oauth-protected-resource/mcp/v1` names
   `https://accounts.google.com/`; the OIDC metadata says `issuer: https://accounts.google.com`.
   `probe_oauth.go` refuses the byte mismatch.
2. An unauthenticated `tools/list` answers 200 with the full tool list. No 401 challenge names a
   scope, so `selectScope` asks for every `scopes_supported` of the PRM: `https://mail.google.com/`,
   `gmail.send`, `gmail.settings.*` and more.
3. Google's metadata lists no `offline_access`; a refresh token needs `access_type=offline` (and
   `prompt=consent` for a user who consented before). Without it the grant dies after an hour.
4. One grant per server: ten services, ten sign-ins.
5. Nothing in the tree handles elicitation. The relay is transport-only; the codex managed driver
   leaves unknown server requests unanswered; the ACP drivers answer `-32601`; `mcpc` declares empty
   capabilities. Which CLIs answer `input_required` themselves is unmeasured.
6. The hosts are `gmailmcp.googleapis.com`, `drivemcp.googleapis.com`, …, and People is
   `people.googleapis.com`. A dot-suffix rule cannot cover them; `.googleapis.com` is deliberately
   kept off the allowlist (`egress_policy.go`).

## Decision

### 1. Workspace MCP is a tenant-distributed OAuth MCP server, with the tenant's own client

af ships no Google OAuth client. The tenant admin creates an agent-flagged Web application client in
the tenant's own Cloud project, with the redirect `{PUBLIC_BASE_URL}/oauth2/mcp/callback`, and
enters it as ADR 0119's tenant pre-registered confidential client. The consent screen, Google's
app verification, the Addendum and the quota bill all belong to that project, which is where Google
puts them. A member may still register a server for themselves with their own client (0119 decision
3.1).

### 2. OAuth compatibility (#5173)

- **Issuer equivalence.** An issuer whose path is exactly `/` equals the same issuer with an empty
  path (RFC 3986 §6.2.3, scheme-based normalization). Nothing else is normalized; `iss` in the
  authorization response is compared with the issuer that the AS metadata states. A server that
  validates only through this allowance ranks after every exactly matching one when the first
  valid server of the PRM is selected (0119), so a PRM that already worked keeps its server.
- **Scopes on the definition.** A definition may carry an explicit scope list. When it does, the
  list replaces the challenge and `scopes_supported`. A Workspace definition always carries one.
- **Authorization parameters per issuer.** For `https://accounts.google.com`, the authorization
  request adds `access_type=offline` and `prompt=consent`. Consent is asked on every sign-in, not
  only when the stored grant has no refresh token: Google returns a refresh token only on a
  consented authorization, and a sign-in (a step-up, a reconnect) replaces the stored grant, so one
  made without consent would leave a grant that dies after an hour. This is a table keyed by
  issuer, not a free-form field an admin fills in.
- **Probe.** A 200 probe that finds a PRM reports the OAuth findings anyway, so the form can offer
  OAuth for a server whose tool list is public.

### 3. A Workspace preset in tenant MCP settings (#5175)

One form takes the client (id, secret), the services to offer and a scope bundle. It writes one
distributed definition per service:

- **read-only:** `*.readonly`, `drive.readonly`, `calendar.events.readonly`, …
- **standard:** adds `gmail.compose`, `drive.file`, `documents`, `spreadsheets`, `presentations`,
  `calendar.events`, `chat.messages.create`

`https://mail.google.com/`, `gmail.send` and `drive` (full) are never in a bundle. The preset is a
writer of ordinary definitions; nothing downstream knows it exists.

### 4. One grant per client and issuer

Definitions with the same pre-registered client at the same issuer share a grant. Signing in to any
of them requests the union of their scopes, and every one of them is then connected. The relay's
check that the token goes only to a URL the grant names (0119 P3 note) becomes "a URL in the grant's
set". Adding a definition to the set, or a scope to one, shows "needs more permission" (0119's
step-up state) rather than a silent second sign-in.

### 5. `/mcp/v1self` until decision 6 ships

The preset writes the `/mcp/v1self` URLs while the relay cannot answer elicitation. The tools that
always need approval are then absent instead of failing with `-32021`. When decision 6 ships, the
preset rewrites them to `/mcp/v1`; that changes the URL, so per 0119 the grant follows the set
change of decision 4 rather than ending.

Addendum (#5552): after decision 6 shipped, the preset still writes `/mcp/v1self` for the services that
offer it (People API and Google Classroom stay on `/mcp/v1`) and creates every definition with
`elicitation: relay`, because Google asks for confirmation on v1self too, before
reading an external user's content. Moving to `/mcp/v1` remains a separate decision.

### 6. The relay answers elicitation, and only a person can say yes (#5174)

For definitions flagged `elicitation: relay` (the preset sets it), the relay parses JSON-RPC:

- It adds `elicitation.form` to `_meta["io.modelcontextprotocol/clientCapabilities"]` of each request.
- When a `tools/call` result is `input_required`, the relay holds the CLI's request open. It files an
  approval with the Agent, carrying the server, the tool, its arguments (as the server will run
  them) and the form's options. The Console shows it as an approval card on that session's pane,
  in Managed and Terminal (CLI) alike, and as a notification.
- The member's choice is sent back as `inputResponses` with the unchanged `requestState`, and the
  final result goes to the CLI. A decline, a closed card or the time limit is sent as `decline`; the
  server then answers "Action canceled", which the agent sees.
- `ALLOW_TOOL_ALWAYS` is offered only when the server offers it.
- The relay never answers on its own. Whatever the CLI declared, the CLI does not answer either:
  the result the CLI sees is always `complete`. An agent in bypass mode therefore cannot confirm its
  own action, which is the point of Google's confirmation.
- Each answer is an audit row `mcp.elicitation` (server, tool, choice, who). It carries no arguments
  and no content.

This narrows 0119's rejection of "a full MCP proxy that parses messages" to flagged definitions.
Static-header and other OAuth definitions stay transport-only. The time limit must fit the CLIs'
tool-call timeouts, which is the first measurement of #5174.

### 7. Guide and policy (#5177)

- **Admin guide:** creating the client, enabling the `*mcp.googleapis.com` services, the exact egress
  hosts, and who pays from 2027-04-01.
- **Member guide:** signing in once, and what the approval card means.
- **Notice:** from 2027-02-01, anything that calls the Workspace REST APIs as an agent stops working.
  That includes community MCP servers built on REST and REST calls through `af-gcloud-exec`.
- **Addendum and stored data:** session transcripts and agent memory can hold mail and file content.
  Whether af needs a retention setting for them is the question #5177 carries.

### 8. The Workspace CLI later (#5176)

`gwscli` signs in through a loopback redirect, which a member's browser cannot reach in a workspace.
Its confirmations wait on stdin, and its token flag shows in the process list. It gets an on-demand
install and a wrapper in `af-gcloud-exec`'s shape when MCP is in use and someone needs the CLI.

## Rejected

- **Each CLI's own elicitation.** Support is unmeasured and differs by kind. In bypass mode the agent
  is the one asked, and a confirmation the agent can give itself is not the human confirmation
  Google requires.
- **An af-owned Google client shared by every deployment.** One verification, one quota and one
  Addendum party for all customers' data, and af has no Cloud project to hold them.
- **Only `/mcp/v1self`, permanently.** Sending a reviewed draft is a core use, and v1self omits it.
- **Requesting `scopes_supported` as 0119 does.** That asks every member for full mailbox control to
  read a thread.
- **Fronting the servers with Google Cloud Agent Gateway or Model Armor from af.** Those are the
  customer's Cloud controls. af's egress gateway already covers the hosts, and the relay is af's
  request path.

## Consequences

- **Agent (`mcpreg`):** issuer equivalence, definition scopes, the per-issuer parameter table, probe
  reporting, grant sets, and the parsing relay path with approvals.
- **CP:** the definition fields (scopes, `elicitation`), the preset API, and the `mcp.elicitation`
  audit.
- **Console:** the preset form, the approval card wired to the relay's approvals, and the row state
  for a grant set.
- **`mcpc`** (lcpp, muse) is reached through the relay, so it needs no elicitation code of its own.
- **Live run:** #5178.

## Notes

- **Sources read on 2026-11-25:**
  - Google Cloud Blog, "Deploying agents safely in your enterprise"
  - developers.google.com/workspace/guides/configure-mcp-servers, …/mcp-elicitation,
    …/workspace-cli
  - support.google.com/cloud/answer/15549257 (agentic client)
- **Measured on 2026-11-25:**
  - PRMs for Gmail and Drive at the path-inserted well-known URL. The root form answers 404.
  - `accounts.google.com`'s `oauth-authorization-server` document answers 404, and its OIDC document
    answers 200 with `S256`, `authorization_response_iss_parameter_supported: true`, no
    `registration_endpoint`, and no CIMD.
  - An unauthenticated `tools/list` with `Mcp-Method` answers 200. Without `Mcp-Method` it answers
    `-32020` "Header mismatch".
- **Measured on 2026-11-26 (#5174),** against a loopback Streamable HTTP server, each CLI run
  non-interactively:
  - claude 2.1.332 and opencode 2.4.1 speak 2026-07-28 and declare `elicitation: {form, url}`. Each
    answered `input_required` by itself, at once, with `action: "cancel"`; nobody was asked. codex
    0.172.0 speaks 2025-06-18 only and fails the call ("Unexpected response type").
  - Tool-call limits over HTTP: claude ends the call at 60 s unless `notifications/progress`
    arrives (progress resets it: 660 s passed with it); codex at 300 s, progress or not; opencode
    passed 330 s with and without progress. The relay therefore streams progress while a call is
    held, and declines after 10 minutes.
- **Answering a held call (#5174 part 2).** The Console reads `GET /api/mcp-elicitations` and answers
  with `POST /api/mcp-elicitations/answer`, the call's id in the body. The answer carries the
  member-origin mark (ADR 0113), so a session's own `AGENT_TOKEN` cannot confirm its call; signed
  relay paths are literal, which is why the id is not in the path. The audit row's target is the
  server id and the tool, its detail the choice and the session. A held call is attributed to the
  session named by `AF_SESSION_NAME` in the environment of the process holding the CLI's socket. That
  name only says where the card is shown: any session can set it, and it never decides an answer.
  The shared daemons have no process-level session name.
- **The card (#5174 part 3).** A held call files an outbox notification `mcp-elicitation` whose
  payload is the call's id alone (the outbox is writable by every agent); it targets the attributed
  session, or the workspace when there is none. The Console shows the call as a card above that
  session's composer while its pane is on screen. The full Console shows calls without a visible
  card as sticky toasts. A visible card in a detached pane also suppresses the toast (#5330), which
  returns if the detached tab is hidden or closed and no other pane shows the card. Closing the
  toast declines the call. The card names the server's
  origin beside its label, which any session can change. The list sends the arguments as their exact
  text, and the card lays them out without parsing them, so a member written twice or a long number
  shows as the server will read it. A call whose arguments are not UTF-8 is not held: the list could
  not carry them, so it ends with an error instead. Hidden characters, direction controls included,
  show as escapes in the arguments and as markers
  elsewhere. Two options whose labels read the same also show their values, and are numbered if
  they still read the same (#5282). The time left comes from the Agent in milliseconds, counted
  from when the browser sent its read, so a browser clock that is off does not hide a card.
- **Shared daemons (#5174 part 5, measured 2026-11-27).** With two sessions on one OpenCode 2.4.2
  `serve` process and a loopback MCP server, both sessions completed a tool call in each of
  direct-tool mode and default Code Mode. All four outbound `tools/call` requests used MCP
  2026-07-28 and carried their invoking session's ID in
  `params._meta["ai.opencode/sessionID"]`. The probe used a local model stub to issue the calls
  and checked that each result came back to the session that requested it.
  [OpenCode's MCP context documentation](https://opencode.ai/docs/mcp-servers/#context)
  describes that field.
  When such a call is held and the process has no session name, the Agent checks that the
  caller is the shared OpenCode daemon and resolves the ID to one mapped, unarchived Managed or
  Terminal slot on that daemon. If the lookup fails or the ID is unmapped or ambiguous, the
  notification targets the workspace. Attribution only selects where to show the card.
  On Codex 0.172.0, two `mcpServer/tool/call` requests from distinct threads on one `app-server`
  carried matching `params._meta.threadId` values using MCP 2025-06-18. The relay's hold path
  requires the newer protocol metadata (#5282).
- **Live run (2026-11-28, #5178).** A deployment running `main` after #5351, one Google account
  (a consumer account, not a Workspace tenant), and the preset's eight `/mcp/v1self` definitions
  (Calendar, Chat, Docs, Drive, Gmail, Sheets, Slides, Tasks) on one agent-flagged Web client.
  - One sign-in connected all eight. Google accepted the request that named eight `resource`
    values with the union of the scopes, and granted exactly the 18 distributed scopes. The grant
    kept renewing for 21 hours with no new sign-in. Disconnecting one row signed all eight out.
  - Every agent kind except Muse listed the eight servers' tools and ran read-only calls: Claude Code,
    Codex, OpenCode, Copilot, Kiro, agy and Cursor. Muse hit its usage limit and was not run.
  - The Cloud project needs each product's MCP service enabled (`chatmcp.googleapis.com`, …).
    Slides also needs `slides.googleapis.com`. Docs, Sheets, Chat and Tasks worked with the MCP
    service alone. A disabled service did not show as one: the grant read connected and the
    unauthenticated connection test passed, while the CLIs showed "Needs authentication" or no
    tools (#5445).
  - Google asks for approval on reads too, on `/mcp/v1self`. Its organisation policy asks before
    reading content from an external user (Calendar `list_calendars`, Gmail `get_message`). The Gmail
    server has no send tool, only drafts. With the Gmail definition's `elicitation` on, the
    Console card offered Google's four choices (`Allow once`, `Always allow for this email`,
    `Always allow this tool`, `Don't allow`). Decline and allow once both reached the agent, and each
    left one `mcp.elicitation` audit row naming its session. That includes a Managed and a
    Terminal session on one OpenCode daemon, one direct call and one Code Mode call. With the
    option off, the CLI's own form appears. Claude Code's form needs a choice before Accept does
    anything. The server's English text is shown untranslated (#5449).
  - A tool outside the distributed scopes (`trash_message` with `gmail.readonly` and `gmail.compose`)
    got `insufficient_scope` asking for 11 scopes including `https://mail.google.com/`. Stored on the
    shared grant, it marked all eight rows "More permission needed" (#5447). Rows sharing a sign-in
    did not refresh each other in Settings (#5448). One OpenCode Code Mode `execute` hung with
    nothing held (#5446).
- **Not verified:** whether Google honours RFC 8707 `resource` or ignores it (it did not refuse
  eight of them, and the token worked on all eight); the setup guide's line that the Developer
  Preview Program is required (the products above worked for this project; People, Classroom and
  Universal Search were not tried).

## Note 2026-11-28 (#5449): the confirmation card in the reader's language

Decision 6's card now shows the server's text in the member's language, display only. Google's
known choice values (`ALLOW_ONCE`, `DENY_ONCE`, `ALLOW_TOOL_ALWAYS`) get labels from the Console's
catalogue, only for a `googleapis.com` origin. The remaining free text (message, field titles,
other labels) goes through the member's own translation, the question card's. Nothing is shared
between members or kept by the Control Plane. The answer is still built from the option's value.
Whether Google localises its own text when asked (`Accept-Language`) and the exact value of
"Always allow for this email" are not measured yet; they are in #5449's live check.

## Note 2026-11-28 (#5451): the arguments as a table

The held call's list now carries the tool's parameters (name, title, description) that the relay
reads from the server's own `tools/list` when it first holds the call, on the call's own sign-in.
The Console shows the arguments as one row per argument, with each value as sent, and keeps the
exact JSON text behind a "Show exact JSON" disclosure. The table is built only when it loses
nothing (one plain object, no member written twice, every argument described by the schema);
otherwise the card opens with the JSON. Descriptions are translated like the card's other server
text; values never are. A failed read leaves the call held as before, without parameters.

## Note 2026-11-29 (#5315): reading the list, and what the audit names

Decision 6's list of held calls (`GET /mcp-elicitations`) now needs the member-origin mark, as the
answer does: it returns the calls' raw arguments, and every session holds the Agent bearer. The
Control Plane signs the read (a bodyless GET, no content-type rule, the origin checks as for a
write); a workspace's non-owner member, who cannot answer, no longer reads the list either. The
audit's `session=<name>` is recorded only when the Agent can place the caller's process in that
live session's own tree, or when its OpenCode slot mapping named it; a name that only the caller's
environment claimed still places the card but is left out of the `mcp.elicitation` row. The row's
format is unchanged. The relay also takes the held-list slot before looking the caller up, and at
most four lookups run at once; a call past that goes unattributed. The audit lost to a browser
disconnect stays open in #5315 (item 1).

## Note 2026-11-29 (#5447): a step-up is one server's

Decision 4's shared grant no longer carries a step-up for the group. A tool's `insufficient_scope` is
recorded for the server that asked, on the grant it was made with, and ends with a disconnect or
after 30 days. For a tenant definition with explicit `scopes`, a scope outside them is recorded
nowhere: the server's row says the tool needs a permission the tenant does not distribute, and no
sign-in is offered. For a member-registered server, or a tenant definition without `scopes`, the
step-up is offered on that server's row only. The status publishes only scope names the Agent can
vouch for; the rest stays in the grant and is added at the next start from that server.

## Note 2026-11-29 (#5178): Muse in the live run

The live run's agent-kind check now covers Muse too. A Muse session (`muse-ember-1.0`) on the
same deployment saw all eight servers and ran Tasks `list_task_lists`, Drive `search_files`,
Gmail `list_labels` and Calendar `list_calendars` without an error. With the kinds in the
2026-11-28 notes, every agent kind that takes MCP has been checked.

## Note 2026-11-29 (#5474): the shared sign-in has a display name

A tenant definition carries an optional `group_label` (distributed to the Agent as `groupLabel`), for
display only: grouping stays the Agent's `grantGroup`, so the text never decides what shares a
sign-in. The preset writes "Google Workspace", and the admin form edits it for OAuth definitions. The
Agent's OAuth status reports `groupLabel` only when every enabled member of the shown group carries
the same non-empty one, otherwise none, so a half-applied or edited set shows the plain member line.
The Console puts it above that line as the group card's heading. Applying the preset again over
definitions it wrote earlier, with the same services, fills in the label and changes nothing else; a
partly different selection is still a name conflict. The field adds nothing to a set change: it is
not part of a grant's group key, URL or scopes, so an existing sign-in is untouched.

## Note 2026-11-29 (#5315, item 1): the answer's audit outlives the browser

The audit row is written only after the Agent's 2xx answer, and the Agent hands the answer to the
held call as soon as it reads it. A browser that left in between cancelled the Control Plane's read
of that 2xx, so the call went ahead and no `mcp.elicitation` row was written. The answer relay now
runs its Agent round trip on a context the browser cannot cancel, bounded by 30 seconds, and only
this route does (the others hold no audit for the answer). Removing the member still cancels it. The row is unchanged; a round trip that
fails still writes nothing. The Agent holds no record of its own, so a Control Plane that stops
mid-round-trip, or an Agent that does not answer within the bound, still loses the row.

## Note 2026-11-29 (#5486): an older-era client's call that needs confirmation ends at once

Observed (#5486): an agy session's Gmail calls that need Google's confirmation waited out agy's
3-minute tool timeout; no card, no held call, no audit row. Codex (2025-06-18) got Google's
immediate refusal on the same calls (#5282). Not observed: what Google sent agy, and whether agy
answered it; agy cannot run headless on the development host.

Hypothesis, matching the relay's code: the relay holds only tool calls of the 2026-07-28 era and
passes any other as bytes, so a server that sees a client declaring elicitation can answer with an
`elicitation/create` request on the call's stream, which a client that never answers one (kiro and
muse hang this way on a loopback probe, #5282) leaves unanswered. Nothing was held, so nothing was
listed.

Change: for a flagged definition, the stream of a `tools/call` the relay did not hold is passed one
complete event at a time. A JSON-RPC request `elicitation/create` with an id is not written to the
CLI; the call ends at once with a standard error result (`content`, `isError`) under its own id and
the upstream connection is dropped. Nothing is answered upstream. The call asks the server for an uncompressed stream, and an unfinished event is held only up to 4 MiB of raw bytes; past either limit the call ends with an error rather than leaving the unguarded wait in place. This is deliberately fail closed:
on a flagged definition, a client of an older revision that could answer the request itself no
longer may; the member's confirmation is the Console's. Not caught: a request on a standalone GET
stream or a resumed one, which this change cannot tie to a call. Holding such a call for a card
(presenting the relay as a 2026-07-28 client upstream) stays the open decision in #5282.

## Note 2026-11-29 (#5498): a disabled service also answers in a 200

Live, with the Docs MCP service disabled in the Cloud project, Google answered `tools/call` with an HTTP 200
JSON-RPC result `isError: true` whose text is "<Product> MCP API has not been used in project … or it is
disabled. Enable it by visiting …/apis/api/<service>/overview…", not the 403 of #5445. The relay recorded
nothing, so the row's "enable <service>" hint never showed.

Change: for a server at a Google API host, the relay reads every answer to a keyed request (a 200, JSON or
event stream) and records `service_disabled` for a JSON-RPC error carrying Google's `ErrorInfo`
(`SERVICE_DISABLED` / `API_DISABLED`, domain `googleapis.com`) or the sentence above, or an `isError` result
whose text is that sentence. Only the service host is taken from the text, validated as `*.googleapis.com`;
a sentence without one still records the kind. The bytes the CLI gets are unchanged. It clears like the 403:
a later success of the same request (method, and tool for `tools/call`). The connection test's authenticated
`tools/list` reads the same shapes.

New sessions dropping the server at `tools/list`: the actual cause is not established (initialize and the
client's own list handling were not ruled out; Google's reply to that request is not reproducible offline).
`tools/list` is a keyed request like any other, so if Google answers it in one of the shapes above the same
reading records the refusal there. The sentence is matched whole from the start of the text, with the service
taken only from the console URL that follows "Enable it by visiting". Not covered: a non-200 answer other than
the 403.

## Note 2026-11-29 (#5508): the same answer under an error status

Live, a disabled Docs MCP service made Claude Code print "Error POSTing to endpoint" with the JSON-RPC
`isError` body, which it does only for a non-2xx status; the 200-only reading of the note above never saw
it. Change: for a Google server, a keyed request answered with a status of 400 or more is read the same way
(JSON or event stream, same strictness), and only the disabled reading applies there: an error status never
clears a refusal. A 403 whose body is not the REST refusal shape reaches the same reader, so 403 and 400
are covered alike. A 403 event stream that the watch reads (Google, uncompressed, keyed call) is not read ahead, so a stream the upstream keeps open reaches the CLI at once; a JSON body over 4 MiB is not judged from its head. The relay logs the status when it records such an answer (no body, no token). The bytes
the CLI gets are unchanged, except that a 403 carrying Google's `ErrorInfo` keeps its existing wording from
the refusal path. The status the upstream actually used is still to be confirmed live (see the issue's
Live check).
