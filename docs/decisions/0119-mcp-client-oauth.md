# 0119. OAuth for registered MCP servers: af is the OAuth client, the member signs in from the Console, and sessions reach the server through a local relay that holds the token

English | [日本語](0119-mcp-client-oauth.ja.md)

- Status: **accepted** (2026-10-23; proposed 2026-10-22). P1-P3 are built and ship in 0.34.0:
  the probe (#2485), sign-in (#2549, #2568) and the relay with materialization for every kind
  (#2580). Tenant distribution with `auth: oauth` and tenant pre-registered clients, public and
  confidential (decision 9), are built after 0.34.0. No live run against a real authorization
  server yet; that stays on #2479. The dated notes at the end record what was measured.
- Tracking: #2479
- Related: [0031](0031-mcp-registry.md) (the registry; its "Left over" says OAuth MCPs are not
  driven from af, and its rejected options include "af acts as an MCP proxy", which decision 6
  revisits) / [0118](0118-mcp-oauth.md) (the other side: af as an authorization server for its own
  `/mcp`) / [0040](0040-project-mcp.md) (project MCP, out of scope here) / `docs/log/80` and
  `control-plane/internal/connectsrv/jira.go` (the CP-callback, tokens-in-the-workspace split this reuses)

## Context

A registered remote MCP server can carry static headers and nothing else
(`secrets.MCPServer.Headers`, `workspace/agent/internal/secrets/secrets.go`). The connection test
(`workspace/agent/internal/mcpreg/probe.go`, `probeHTTP`) reports a 401 as a plain failure. Hosted
MCP servers increasingly accept only OAuth, so a member cannot register them at all.

Three facts about the tree shape the answer:

- **Every agent kind reads its MCP configuration at start-up.** af writes the registry into seven
  native config files (`materialize*.go`, ADR 0031 decision 3) and a running CLI does not re-read
  them, with the one measured exception of codex's app-server per `thread/start`.
- **af already runs OAuth for connections** with a fixed split: the CP owns the public callback and
  the CSRF state; the tokens live in the member's workspace store; the refresh bridge in the CP
  exists only because those apps have a tenant client secret.
- **Outbound calls from a workspace already go through the workspace's own egress**, which is what
  reaches the MCP servers the member registered. The CP may not reach them at all.

What the protocol asks of a client (MCP 2026-07-28, *Authorization*, *Authorization Server
Discovery*, *Client Registration*):

- discover the Protected Resource Metadata from `WWW-Authenticate: resource_metadata`, else from
  `/.well-known/oauth-protected-resource/<path>` then the root (RFC 9728), and treat the
  challenge's `scope` as authoritative for the request;
- discover the AS metadata in a fixed order (RFC 8414 path insertion, OIDC path insertion, OIDC
  appending) and **not use** a document whose `issuer` differs from the issuer the URL was built
  from;
- register in the order pre-registered → CIMD (when `client_id_metadata_document_supported`) →
  DCR (deprecated, `application_type` required) → ask the user; keep credentials per AS `issuer`
  and re-register when the PRM names another AS;
- PKCE S256, `resource` (RFC 8707) on authorization and token requests, `iss` validation (RFC 9207)
  per the table in the specification, refresh tokens kept confidential, step-up on 403
  `insufficient_scope`.

## Decision

### 1. af is the OAuth client; each member signs in from the Console

A remote definition gains `auth: oauth` beside the existing headers. The member signs in once, in
their own browser, from **Settings > MCP servers**; every agent kind in every session then uses the
grant. Each CLI's own OAuth flow is not used (see Rejected).

Scope: user-scope and tenant-distributed remote definitions. Built-ins, stdio and project MCP
(0040) are out of scope.

### 2. Discovery and validation run in the Agent, to the letter of the specification

The Agent runs discovery through the workspace's egress, as the probe already does, and refuses
rather than guesses:

- an AS whose metadata `issuer` differs from the issuer the well-known URL was built from;
- an AS without `S256` in `code_challenge_methods_supported`;
- a PRM whose `resource` is not the registered server URL in canonical form.

When `authorization_servers` lists several, the first one whose metadata validates is used, and the
Console shows which.

### 3. Client registration in the specification's order, with af's own CIMD document

1. **Pre-registered** client id (and secret, if the AS requires one) entered by the member for that
   server, kept per AS issuer.
2. **CIMD** when the AS advertises it. af hosts one document per deployment at
   `{PUBLIC_BASE_URL}/oauth/mcp-client.json`: `client_id` equal to that URL, `client_name` from the
   deployment's brand, `redirect_uris` = `[{PUBLIC_BASE_URL}/oauth2/mcp/callback]`,
   `token_endpoint_auth_method: none`, `grant_types: [authorization_code, refresh_token]`. It needs an
   `https` `PUBLIC_BASE_URL` that the AS can fetch; whether it can is only known when the AS tries.
3. **DCR** when the AS has a `registration_endpoint`: `application_type: "web"`, the same redirect,
   `none`. The returned credentials are stored per workspace per AS issuer and reused.
4. Otherwise the Console asks the member for a client id.

When a CIMD authorization fails at the AS and the AS also offers DCR, the Console offers to retry
with DCR. The Console always says which path was used.

### 4. The flow: the Agent prepares, the CP owns the callback, the Agent exchanges

1. The Console asks to sign in. The request reaches a **CP handler** (not the plain Agent proxy),
   which mints `state`, records it with the member, membership and workspace and a 10-minute
   expiry, and calls the Agent.
2. The Agent creates the PKCE verifier, chooses scopes (the challenge's `scope`, else the PRM's
   `scopes_supported`, plus `offline_access` when the AS lists it), and returns the authorization
   URL with `response_type=code`, `client_id`, `redirect_uri`, `code_challenge` (S256), `state`,
   `resource` and `scope`. The Console opens it.
3. The AS redirects to `{PUBLIC_BASE_URL}/oauth2/mcp/callback` (already under the auth-exempt
   `/oauth2/` prefix). The CP consumes the `state` once, requires the browser's Console session to
   be the member who started it, and forwards `code`, `iss` and `state` to that workspace's Agent.
4. The Agent validates `iss` per the specification's table, exchanges the code with the verifier and
   `resource`, and stores the tokens. The CP redirects the browser back to the Console with the
   outcome only.

The verifier, the code exchange and the tokens never touch the CP: the token endpoint is reached
through the workspace's egress like the server itself, and a CP that cannot reach it does not
matter. This is the connections split without the refresh bridge, which those apps need only for a
tenant client secret (see decision 9 for the case where one exists).

### 5. Tokens live in the workspace store; refresh is single-flight and rotation-safe

- Access and refresh tokens, and DCR credentials, are stored in `secrets.enc`, keyed by server id
  and AS issuer. Recreate and clean-home keep them, as they keep connections.
- Refresh runs in the Agent, at most one at a time per grant across all sessions; the new refresh
  token is persisted before the new access token is used, so a rotation is never lost to a crash.
- `invalid_grant` on refresh marks the grant "sign in again"; nothing retries it in a loop.
- Disconnect revokes at the AS (RFC 7009) when it offers revocation, then deletes locally either
  way.

### 6. Sessions reach the server through a local relay

The Agent listens on `127.0.0.1` only and exposes one path per OAuth server. For those servers the
materialized config of every kind names the relay URL and a **relay key** header instead of the
real URL and a token. The relay:

- accepts a request only with the relay key (random per workspace, written to the `0600` config
  files only) and a loopback `Host` (the DNS-rebinding guard);
- drops any `Authorization` the CLI sent and sets a fresh access token;
- forwards to exactly the registered URL, for POST, GET (SSE) and DELETE, flushing streamed
  responses as they arrive and passing the MCP headers through (`MCP-Protocol-Version`,
  `Mcp-Method`, `Mcp-Name`, the legacy `Mcp-Session-Id`); it does not follow upstream redirects;
- on an upstream 401, refreshes once and retries (the server processed nothing);
- **never passes the upstream's `WWW-Authenticate` to the CLI**, so no CLI starts its own OAuth
  flow against the server; a grant that cannot be refreshed becomes an error that names the Console
  as the place to sign in again;
- passes a 403 `insufficient_scope` through and records it, so the Console can offer to sign in
  again with the scopes the challenge named (step-up needs the member's browser).

Static-header servers do not use the relay; nothing about them changes. Assistant chat uses the
relay URL in its per-launch config.

ADR 0031 rejected "af acts as an MCP proxy and relays all traffic" because af would take on
authentication, streaming and OAuth. The relay is narrower: OAuth servers only, transport-level
pass-through with no MCP parsing, inside the workspace, and its outbound calls take the same egress
path as the probe. The alternative (decision 1's rejected options) is a token that dies an hour into
a session that lives for days. The side effect is wanted: a session can use the grant but cannot
read the token, where today's static headers sit in plaintext in seven config files.

### 7. Materialization

An OAuth definition is written into a kind's config only while the member holds a live grant for it,
the same rule as a `user_secret` header with no value (ADR 0031 decision 4). The drift tests gain
one case per kind: an `http://127.0.0.1:<port>/…` URL with a custom header, because the relay
depends on every kind accepting a plain-http loopback URL.

### 8. Console

- The server form offers authentication **None / Headers / OAuth**.
- Test connection, on a 401 with OAuth metadata, reports what was found (AS issuer, registration
  path available, S256, `iss` support, scopes) and offers **Sign in**.
- Each OAuth row shows: not signed in / connected (expiry, scopes) / sign in again / needs more
  permission, and a **Disconnect** button.
- The egress note checks the AS hosts the Agent will call (PRM, metadata, token, registration),
  not just the server's host.

### 9. Tenant distribution

A distributed definition may say `auth: oauth`. It carries no credential; each member signs in for
themselves, and it is not materialized for a member until they have. A tenant pre-registered
**confidential** client is a later phase: its secret would stay in the CP, which would then have to
run the code exchange and the refresh (the existing `/internal/git-oauth/*/refresh` bridge shape),
reversing decision 4's "the CP never sees the token" for that case only. It is built when a tenant
needs it.

### 10. Audit

The CP writes `mcp.client_oauth` rows for sign-in started, completed, failed and disconnected,
naming the server and the AS issuer. No token, code or verifier is logged or audited.

## Rejected

- **Each CLI's own OAuth.** Their callbacks are loopback listeners inside the container, which the
  member's browser cannot reach; seven kinds keep tokens in seven places the Console cannot see;
  tenant distribution would ask each member to sign in seven times.
- **The access token as a static header, re-materialized on refresh.** Configs are read at
  start-up; the token dies inside a long session, and managed sessions are not restarted. It also
  puts a bearer token in plaintext in every kind's config.
- **Tokens and refresh in the CP.** The CP may have no route to the server's AS, and it would gather
  every member's grants in one place, where the workspace store keeps each with its owner.
- **The relay in the CP.** Every MCP byte would cross the CP, and the egress that the member's
  registration is checked against is the workspace's, not the CP's.
- **A full MCP proxy that parses messages.** Nothing here needs to understand MCP; parsing would
  tie the relay to protocol revisions (0032).

## Consequences

- Agent: discovery and registration (`mcpreg`), the flow and token store (`secrets`), the relay
  listener, materialization for OAuth rows, probe reporting.
- CP: the sign-in handler and `state` table, `/oauth2/mcp/callback`, the CIMD document, audit, the
  tenant field `auth: oauth` (CP table and the agent's `acceptTenant` re-validation, which ADR 0031
  requires in both places).
- Console: the form, the probe report, the row states, sign-in and disconnect.
- Guide: member (registering an OAuth MCP server), admin (distributing one), operate (CIMD needs a
  reachable `https` `PUBLIC_BASE_URL`).
- Phases are tracked in #2479: report "OAuth required" in the probe → sign-in and storage → relay
  and materialization → tenant distribution → tenant confidential clients if needed → a live run,
  first against another deployment's `/mcp` (ADR 0118).

## Notes

- Source read on 2026-10-22: MCP specification 2026-07-28, *Authorization*, *Authorization Server
  Discovery*, *Client Registration* (modelcontextprotocol.io).
- Not measured: which hosted MCP servers' authorization servers support CIMD, and whether every
  agent kind accepts a plain-http loopback URL with a header (decision 7 adds the test that will
  say).

- 2026-10-22, P2 server side built (#2549; the Console half follows). Facts the decisions above did not
  pin down. The sign-in `state` lives in a CP table (`mcp_client_oauth_state`, keyed by the SHA-256 of the
  state, deleted by the one statement that reads it), while the PKCE verifier and the pending authorization
  live in the Agent's memory only and expire with the state. The callback identifies the browser by the
  Console session under `AUTH=oauth`, by the gateway header under `AUTH=proxy`. A grant is one per server:
  completing a sign-in replaces another issuer's grant. DCR clients are stored per issuer and redirect URI,
  pre-registered ones per server and issuer. A refresh response that cannot be written to the store is held
  in memory and written before anything else on the next call; a process crash inside that window still
  loses the response, which only the AS can make good. Not measured against a real authorization server.

- 2026-10-22, until the relay (P3) exists, a definition with `auth: oauth` is handed to no CLI config, no
  assistant and no muse wire list (`ForSession` / `ForAssistant` skip it). Decision 7 already says an OAuth
  definition is written only while a session can use it; this states what that means in the meantime, because a
  plain URL with no credential would send each CLI into its own OAuth flow, which decision 1 rules out.

- 2026-10-23, P3 Agent side built (#2580; the Console half follows). `ForSession` / `ForAssistant` no longer skip
  `auth: oauth`: while a live grant exists (not "sign in again", a token held) and the relay is listening, the
  definition is written as `http://127.0.0.1:<port>/mcp/<server id>` plus an `X-Af-Relay-Key` header, into every
  kind's config, assistant chat and muse's wire list (lcpp reads the same list in-process). Facts the decisions
  above did not pin down:
  - **Port and key.** The key is generated once per workspace and the port is remembered, both in
    `mcp-relay.json` (`0600`, beside the registry's other files). A CLI keeps the config it read at start-up, so the
    Agent tries the remembered port first; only when that port is taken does it choose another **and a new key** (to invalidate, on the
    new port, an old key that may have leaked to whoever now holds the old port), rewrite the configs and log it, and
    sessions started before then need a restart. A key-bearing config is held at `0600` even when a pass changes
    nothing, and every temp file is created fresh at `0600`. The relay is started before the boot materialization;
    while it is down, OAuth definitions are left out.
  - **Token and destination.** The token comes back with the resource its grant was made for, and the relay sends it
    only to a URL that resource names, checked again after a 401 refresh; a URL changed or a sign-in redone while a
    request is in flight ends in a 502, never in a token sent to a host it was not issued for.
  - **Request body.** A POST body is buffered (32 MiB cap, 413 beyond it) rather than tee'd: the retry after a 401
    needs the whole body again, and MCP requests are single JSON-RPC messages.
  - **Statuses the CLI sees.** Host or key failure: a bare 403. A grant that is missing, needs a new sign-in or cannot
    be renewed, or a server that still answers 401 after one refresh: **502** with a text naming the Console
    (Settings > MCP servers), never 401 (a CLI answers that by starting OAuth against the relay's own origin) and never
    403 (it reads as a scope problem). An upstream redirect: 502, with no `Location` (a CLI would follow it carrying
    the relay key header). An upstream stream that breaks after the headers: the connection is aborted rather than
    ended cleanly, so the CLI reconnects.
  - **403 `insufficient_scope`.** Passed through with the server's own body and status, **without** its
    `WWW-Authenticate` (that header is what would start a CLI's own step-up); the challenged scope is recorded with
    `NoteInsufficientScope`, so the row shows "needs more permission". A 403 without that challenge is not recorded.
  - **Re-materialization.** Sign-in completion and disconnect re-materialize in their handlers; a refresh that ends a
    grant (`invalid_grant`) does it through `OnGrantChange`, because nothing else would notice.
  - Measured on 2026-10-23 with the installed CLIs, a fake MCP server on `127.0.0.1` and a config written by af's own
    writer: claude (`mcp list`), copilot (`mcp list`) and cursor (`mcp list`) connect over plain http to the loopback URL
    and send the custom header (cursor then reports "needs approval"). Config level only, no request observed:
    codex (`mcp get` reads the URL and header back), kiro (`mcp status`), agy (`mcp list`), and opencode (`mcp list`
    says "connected" yet the listener saw no request, so its header is not established). All seven kinds have a
    loopback-URL-plus-header drift case in `materialize_drift_test.go`; the cases that compare with `mcp add`
    (claude, opencode, copilot, kiro) pass, cursor and agy only check that the CLI lists what af wrote.

- 2026-10-24, P4 built: tenant distribution with `auth: oauth` (decision 9). The CP table gains an `auth` column
  (sqlite 0109, pg 0094), and the admin API and the Agent's `acceptTenant` both refuse an OAuth definition that
  carries a header (`mcp_oauth_authorization_header`) or `user_secret` (`mcp_oauth_user_secret`): there is no
  value left for a member to supply. Switching a distribution to OAuth drops its stored header values, as
  `user_secret` does. Facts the decisions above did not pin down:
  - **The relay serves tenant rows.** It resolved its target from the member's own store only, so a signed-in
    tenant server would have been written into every config and then answered 404 on every request. It now
    resolves through the effective registry (a member's opt-out reads as switched off).
  - **A tenant change ends the sign-in.** A grant belongs to the URL it was made for (decision 5). A member's
    own edit already disconnected it; for a tenant row the edit happens in the CP, so the Agent compares each
    fetch with its cache and disconnects (revoking where the AS offers it) the OAuth rows the tenant removed,
    moved to another URL or took OAuth off. A member's opt-out ends nothing.
  - **Materialization checks the grant's resource too.** A grant whose resource is not the definition's URL is
    not written (the relay would refuse it on every request anyway), so a disconnect that failed to write
    cannot leave a dead server in a CLI's config.

- 2026-10-24, P5 built: a tenant's pre-registered client (decision 9), public or confidential. The admin enters a
  client id and the issuer it is registered at, and optionally a secret, on a distributed OAuth definition (`mcp_server`
  `oauth_issuer`, `oauth_client_id`, `oauth_secret_enc` / `oauth_key_ref` in sqlite 0111, pg 0096, sealed like the headers). Facts the decision
  did not pin down:
  - **Order.** The tenant's client is the first pre-registered client, ahead of one the member entered, and is used
    only when its issuer is the AS the sign-in selected; at another AS the order goes on (CIMD, DCR). The Console
    names the path "a client your tenant registered" (`registration: tenant`).
  - **The secret never leaves the CP.** The distribution carries `oauthClient: {issuer, clientId, confidential}`.
    For a confidential client the Agent sends its token and revocation requests to
    `POST /internal/mcp-servers/{id}/oauth/{token,revoke}` with the membership's `AF_MCP_TOKEN`, without client
    authentication; the CP adds it. The PKCE verifier is still made and kept by the Agent, and the grant is still
    stored only in the workspace: the code, the verifier and the tokens cross the CP in the request and the answer
    and are neither stored nor logged there. This is the reversal decision 9 anticipated, limited to this case.
  - **Not a general token proxy.** The tenant comes from the token's membership; the id must be that tenant's enabled
    OAuth row with a confidential client; only `authorization_code` and `refresh_token` are relayed; `resource` must
    be the row's URL. The token and revocation endpoints come from the CP's own discovery of the issuer the admin
    entered (RFC 8414 / OIDC in the specification's order, the document must name the same issuer, endpoints
    `https`), never from the Agent, and the CP dials public addresses only and follows no redirect, the CIMD fetch's
    guard. The AS's error reaches the Agent as one of the token endpoint's own codes (RFC 6749 §5.2, RFC 8707's
    `invalid_target`), anything else as `server_error`.
  - **Client authentication.** The metadata lists what the AS supports, not what the client was registered with.
    With only `client_secret_post` listed the CP uses it; otherwise `client_secret_basic` (the default when the list
    is absent), and when both are listed an `invalid_client` answer is retried once with post. Revocation reads
    `revocation_endpoint_auth_methods_supported` on its own (RFC 8414 §2).
  - **Write-only secret.** The admin list and the upsert answer show `***`; `***` sent back keeps the secret only while
    the issuer and client id are unchanged, so an admin cannot point a secret someone else entered at an AS of their
    choosing.
  - **Changing the client ends sign-ins**, as a URL change does: the Agent's fetch comparison includes the client,
    because a grant made with a confidential client is renewed through the CP with that client. Adding a client
    counts too, and a sign-in still open in a browser is refused on completion whatever path it took. The Agent names
    its grant's issuer and client id in every bridge request and the CP refuses one that is no longer the row's, so an
    old grant's tokens never reach the new client's AS; the price is that they cannot be revoked through the CP
    either (the old secret is gone) and expire at the old AS on their own.
  - The CP has to reach the AS for this case only, which the operate guide says.
