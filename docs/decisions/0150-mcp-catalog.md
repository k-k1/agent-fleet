# 0150. An MCP catalog read from the official MCP Registry, badged with the verdict of a separate open project, mcporigin, and a token destination af checks itself

English | [日本語](0150-mcp-catalog.ja.md)

- Status: **accepted** (proposed 2026-12-05; revised 2026-12-08 once mcporigin was live, and
  2026-12-09 to show mcporigin's verdict instead of re-deriving it and to let each tenant take in the
  shortlist). Phase 1 is mcporigin's; phases 2 and 3 are built in af (#6090, #6092, #6104, #6105,
  #6106, #6115; see Notes); phase 4 is built too (#6081, parts 1-6; see Notes); phase 5 remains
  in #6081. The registry facts were read on 2026-12-05 from the MCP Registry documentation and its
  repository; the server facts were measured the same day with unauthenticated requests from a
  workspace. The figures from mcporigin are from its publication of 2026-12-08 (see Notes).
- Follow-ups: #6081 (phase 5), #6117
- Related: [0031](0031-mcp-registry.md) (af's own server registry and tenant distribution, which this
  catalog writes into) / [0119](0119-mcp-client-oauth.md) (OAuth for registered servers; its probe
  reports the authorization server whose host af checks) / [0146](0146-google-workspace-mcp.md) (the
  Workspace preset, the one hard-coded catalog entry so far, and the per-issuer table that stays
  code) / [0122](0122-egress-gateway.md) (the egress allowlist, which stays the security boundary) /
  [0149](0149-mcp-call-metering.md) (metering of the same relay)

"af's registry" below is the per-member and per-tenant list of ADR 0031. "The Registry" is the
official MCP Registry at `registry.modelcontextprotocol.io`. "mcporigin" is the separate open
project of decision 3: https://github.com/k-k1/mcporigin, published at https://mcporigin.dev (code
Apache-2.0, data CC0-1.0). Its `SPEC.md` is the normative text for the facts and the verdict; this
ADR names the parts af depends on.

## Context

### Adding a server needs its URL

Since ADR 0119 a member can register a remote server that only speaks OAuth, sign in once from the
Console and use it in every agent kind. What they cannot do is find one: the form takes a URL, so a
member who does not already know `https://mcp.linear.app/mcp` cannot start. The one exception is the
Google Workspace preset (`control-plane/internal/mcpsrv/mcp_workspace_preset.go`), a list of URLs
and scopes written into the code.

### Where a catalog could come from

- **The Registry** is open source, has a REST API (`GET /v0/servers`, cursor paging, `search`,
  `version=latest`, `updated_since`), and gives every remote as `server.remotes[]` with `type`,
  `url` and optional `headers` and `variables`. In the first 100 entries read on 2026-12-05, 96 had a
  remote. The same API is meant to be served by private subregistries.
- **Human-curated lists** (mcpservers.org, `awesome-remote-mcp-servers`) carry no machine-readable
  data. mcpservers.org's submission form has no field for a URL, transport or authentication, and a
  paid review buys a badge and search priority.
- **Product catalogs** (Docker MCP Catalog, gateway vendors) are not open data.

The Registry is the only usable source. It says nothing about authentication, which af does not need
from it: af's probe already discovers the protected resource metadata, the authorization server, S256
and the registration paths at run time (`workspace/agent/internal/mcpreg/probe_oauth.go`).

### What the Registry proves, and what it says it does not

From the Registry's documentation (read 2026-12-05):

- Publishing a name requires proving its namespace. `io.github.<user>/*` is proven with a GitHub
  login (an organisation namespace needs an owner of that organisation). A reverse-DNS namespace
  such as `com.example/*` is proven with a key published in a DNS TXT record at the apex, or at
  `https://example.com/.well-known/mcp-registry-auth`. The documentation states the grant as
  `com.example.*/*`. Whether HTTP proof covers subdomains is not stated.
- It **does not verify the remote URL**: "It does not verify that you control the remote URL,
  regardless of authentication method", "the Registry does not check that the remote URL is on
  `example.com`", and "Do not merge configurations or infer publisher ownership or endorsement from
  a shared URL."
- The only registry-set metadata is `_meta["io.modelcontextprotocol.registry/official"]`:
  `status` (`active`, `deprecated`, `deleted`), `statusMessage`, `statusChangedAt`, `publishedAt`,
  `updatedAt`, `isLatest`. It does not say how a namespace was proven. Everything under
  `io.modelcontextprotocol.registry/publisher-provided` is the publisher's own text; a
  `verifiedPublisher: true` there means nothing.
- Moderation is "quite permissive": spam, malware, illegal content and non-functioning servers are
  removed (status `deleted`, metadata kept); impersonation is a terms-of-service matter with no
  described process.
- A published version is immutable, but a new version may name a different URL.

So the Registry answers **who published this name**. It does not answer **who runs this URL**, nor
**whether this is the service it says it is for**.

### What the servers look like

Measured 2026-12-05 (unauthenticated `tools/list`, then the PRM and the AS metadata):

| Registry name | Remote URL | Authorization server (PRM) | Registration |
|---|---|---|---|
| `com.notion/mcp` | `https://mcp.notion.com/mcp` | `https://mcp.notion.com` | DCR, CIMD |
| `app.linear/linear` | `https://mcp.linear.app/mcp` | `https://mcp.linear.app` | DCR, CIMD |
| `com.atlassian/atlassian-mcp-server` | `https://mcp.atlassian.com/v2/mcp` | `https://auth.atlassian.com/<id>` | DCR, CIMD |
| `com.figma.mcp/mcp` | `https://mcp.figma.com/mcp` | `https://api.figma.com` | DCR |
| `com.stripe/mcp` | `https://mcp.stripe.com` | `https://access.stripe.com/mcp` | DCR |
| `com.vercel/vercel-mcp` | `https://mcp.vercel.com` | `https://vercel.com` | DCR, CIMD |
| `io.github.github/github-mcp-server` | `https://api.githubcopilot.com/mcp/` | `https://github.com/login/oauth` | neither (pre-registered only) |
| `com.insightfulpipe/notion` | `https://notion.insightfulmcp.com/` | itself | not read |
| `io.github.pipeworx-io/notion_connect` | `https://gateway.pipeworx.io/notion_connect/mcp` | none: 200 without a token | — |

Further facts from the same reading:

- A `search=notion` returned 21 entries, 6 of them remote; `search=github` returned 100, 49 remote.
  Most are not the service's own.
- Google publishes `com.googleapis.<service>/mcp` at `https://<service>.googleapis.com/mcp`.
  Its Workspace servers sign in at `accounts.google.com` (ADR 0146), another registrable domain.
- Variables appear in hosts (`https://esrp-mcp-server-{env}.azurewebsites.net/mcp`) as well as in
  paths (`…/tenants/{tenant_id}/servers/…`).
- One entry may list many remotes: `com.cloudflare.mcp/mcp` lists 30, half of them the old
  HTTP+SSE transport that ADR 0031 does not support.

Each row tells a different story. The vendor rows bind cleanly: the namespace's domain contains
the host, and the host and the token issuer share a registrable domain. GitHub's row breaks every
binding even though it is GitHub's own server: the namespace is a GitHub account, not a domain,
and the host is `githubcopilot.com`. The third-party rows are perfectly consistent with themselves,
and nothing in their data says they are not Notion's.

## Decision

### 1. The catalog reads the Registry; af's registry stays the only thing sessions use

The Control Plane reads a Registry and serves it to the Console as a catalog. Choosing an entry
fills in an ordinary user or tenant definition (ADR 0031), as the Workspace preset already does.
Nothing downstream of af's registry knows the catalog exists.

The Control Plane does **not** copy the Registry. The Registry holds about 61,000 servers, and
most first-party entries are outside the hundred or so on the shortlist (decisions 2 and 3). A member
needs two things: the services they already mean, offered first, and a search for the rest.

- **Featured.** The entries offered before any search are the tenant's featured list, taken in
  from mcporigin's shortlist (decision 4). They show the verdict the tenant accepted with the list,
  marked as such with its dates; a newer verdict from the lookup may be shown beside it.
- **Search.** A Console search is passed to the Registry's `GET /v0/servers?search=…&version=latest`
  by the Control Plane, and the results are cached for five minutes. Only remotes of
  `type: streamable-http` are shown; old HTTP+SSE remotes are dropped. Results that are Operator
  not confirmed or Not judged are behind a "show all" toggle, with their count shown; most results
  of a search such as `search=github` are of that kind. A cached result is for display only and
  never authorizes an add.
- **Verdicts.** For search results, mcporigin's lookup (`/v0/lookup?name=`, or the static
  `/v0/by-name/<shard>.json`) is fetched. The lookup returns `{info, servers: [entry]}` and the
  shard `{info, servers: {<name>: entry}}`; in both an entry is `{server, _meta}` for the latest
  version only. Its remotes are joined by name, version and remote index. Its verdict is the badge (decision 2).
  When it cannot be reached, or holds nothing for that version (an older version included), the
  entry is **Not judged** and the catalog still works.
- **Source.** The official Registry by default. A deployment may replace it, and a tenant may add
  its own subregistry speaking the same API (decision 7). mcporigin judges the official
  Registry's entries, so its verdicts are joined to those alone: an entry from any other source
  gets none, whatever name it carries. A deployment with no egress turns the catalog off.
- **Guard.** Every fetch takes the CIMD fetch's guard: `https` only, the address checked at dial
  time to be public, and no redirect followed. Paths and query parameters are built with URL
  encoding, never by pasting a name, cursor or search string into the URL. Each request has a
  deadline and a response-size cap, and paging and concurrency are bounded. The catalog client
  fetches only the Registry's and mcporigin's own endpoints: it never fetches a URL found in their
  data. A remote's URL is read only by the Agent's probe.
- **Adding re-checks.** Before a definition is stored, the Control Plane reads the exact version
  from the Registry again, fetches mcporigin's verdict for it again, and the Agent probes the
  remote. The tenant policy (decision 6) is applied to that verdict and to the probe's result
  (decision 5), never to what the list showed, featured entries included: the admin's review of the
  featured list decides what is offered, not what may be added.
  - The Registry's fresh status is checked on its own. A version that is `deleted` or missing is
    refused for everyone, whatever the verdict says. One that is `deprecated`, or has a status the
    Registry did not use before or none, is never accepted as Official or Publisher's own domain.
  - A verdict that is unavailable, or that contradicts the fresh status (a `first-party` verdict for
    a version the Registry no longer lists as `active`), counts as Not judged. The verdict's
    publication time (`info.generatedAt`) is recorded with the definition.
  - When the Registry cannot be read for that exact version, the add is refused and the Console
    says the Registry is unavailable.
- **Definitions made from the catalog** are the only Registry data the Control Plane keeps. Once a
  day it reads `GET /v0/servers/{name}/versions/{version}` for each `catalog_ref` (decision 5), and
  `versions/latest` to notice a newer version. A failed read is retried with backoff a bounded
  number of times. The last successful status is kept with the time it was checked. After 48 hours
  without a successful check the Console shows the status as not checked since then, instead of
  as current. The definitions themselves are never touched by a failed or stale check.
- **The catalog adds; it never maintains.** A definition made from the catalog records where it came
  from (`catalog_ref`: registry, name, version, remote index, and the URL and full issuer the
  Agent's probe found when it was added). A newer Registry version never changes it. The Console
  shows that a newer version exists, and says when it moves to another host.

### 2. The badge is mcporigin's verdict; af does not judge the operator again

mcporigin (decision 3) decides, for each remote in the Registry, whether one party controls the
published name, the host and where the token comes from, and publishes the verdict with the facts
behind it. Its `SPEC.md` is the normative text. af shows that verdict. It does not reimplement the
facts, keep its own copy of mcporigin's overlay, or keep a list of its own verified servers.

That is safe enough for two reasons:

- **mcporigin is maintained by af's own maintainers**, in the open, with every overlay change
  reviewed with evidence. A second implementation in af would be a second copy of the same rules
  to keep in step, not a second opinion.
- **The badge is not the boundary** (decision 6). It informs and steers the Console. What stops a
  request is the egress allowlist (ADR 0122), and the one thing a stale or wrong verdict could
  mislead about, where the member's token goes now, af checks itself at adding and at each sign-in
  (decision 5). mcporigin reads a remote days apart; only the Agent sees it at that moment.

The badge maps mcporigin's tier:

| mcporigin | Badge | Badge names |
|---|---|---|
| `warning` | **Warning** | the reason, from the facts |
| `third-party` | **Third party** | the brand and the actual operator: "for Notion, run by insightfulmcp.com" |
| `first-party`, `relativeTo.organisation` | **Official** | the organisation: "official: Notion" |
| `first-party`, `relativeTo.domain` | **Publisher's own domain** | D: "runs on notion-helper.example, the publisher's own domain" |
| `unconfirmed` | **Operator not confirmed** | why (`unconfirmedBy`), and the fact that the Registry does not check URLs |
| none (no verdict, or another registry) | **Not judged** | that no verdict was found |

- **Official needs an organisation.** On 2026-12-08, 29,434 remotes were first-party relative to
  their own domain in mcporigin's feed and 64 relative to an overlay organisation. Calling 29,000
  small services "official" would hide the 64 a member means. So the word is kept for an
  organisation the overlay lists with evidence. mcporigin itself never says "official" towards the
  world (decision 3); af does, as its own claim to its members, on mcporigin's evidence.
- A version that is not `active` is never `first-party` in mcporigin. A `deleted` one is `warning`;
  a `deprecated` one is `warning`, `third-party` or `unconfirmed` by the usual order.
- A badge from mcporigin shows two times, never one for the other: when the verdict was published
  (`info.generatedAt`) and when the remote was read (`readAt`, or "not read" when absent). It links
  to the server's page on mcporigin (`https://mcporigin.dev/server/?name=<name>`), which shows each
  fact. Not judged and Tenant approved are af's own labels, with no verdict and no such page.
- Applied to the measured rows (mcporigin, 2026-12-08): Notion, Linear, Atlassian, Figma, Stripe,
  Vercel and GitHub are **Official**; GitHub only through its organisation, since its namespace is
  a GitHub account and its host is `githubcopilot.com`. `com.insightfulpipe/notion` and
  `io.github.pipeworx-io/notion_connect` are **Third party**.

### 3. mcporigin, a separate open project, publishes the evidence and the verdict

The Registry's noise is everyone's problem, and judging it needs no secret: the Registry's data and
unauthenticated PRM and AS metadata reads are enough. So it lives in a separate open project,
mcporigin, which any client can use. The Registry's documentation invites this: downstream
aggregators add their own metadata, under a `_meta` key that names the aggregator.

A daily job builds static files on Cloudflare Pages; a few Pages Functions only map lookups onto
those files. It publishes:

- **The overlay.** Organisations (display name, registrable domains, GitHub namespaces, brand
  terms, known issuers), delegated identity providers, and shared platforms that hand out
  subdomains without being in the public suffix list. It is the only way GitHub's own server, and
  Google's Workspace servers signing in at `accounts.google.com`, can be first-party relative to
  an organisation. Changes come by pull request with evidence; issue forms linked from every
  server page let a vendor report a wrong verdict or ask for an organisation. Anyone may propose a
  change, and for now only mcporigin's maintainers approve one: since af shows mcporigin's verdict,
  that approval also decides which of af's entries are Official.
- **Readings.** A remote is read when its server is `active`, its type is `streamable-http` and its
  URL is `https` with no variable. A run reads at most 12,000 remotes and 20 of one host, one at a
  time, unauthenticated, under a User-Agent that names the project. Remotes are due again by class:
  an organisation's daily, other first-party candidates weekly, the rest monthly. Due is not a
  guarantee, so a reading can be late or absent. Per remote the feed publishes `auth.kind`, for
  OAuth the selected issuer (redacted), and, when read, `readAt` and what the reading got.
- **Facts and a tier.** N, H, R, O, C, L and S, the tier (`warning`, `third-party`, `first-party`,
  `unconfirmed`), `relativeTo` for a first-party remote, and for an unconfirmed one `unconfirmedBy`,
  under `_meta["dev.mcporigin/origin"]`. The feed takes the shape of the Registry's generic API,
  with lookups by name and by remote URL (`/v0/lookup?name=|url=`, and 256 static shards each) and
  a flat catalog in parts.
- **The shortlist.** `/v0/shortlist.json` lists the remotes worth offering first, with their
  verdicts: those first-party relative to an overlay organisation, and those first-party relative
  to a domain that the [Tranco](https://tranco-list.eu) list ranks within its top 10,000. Both must
  be active, read within 30 days with a usable answer, and offer S256 when they use OAuth. On
  2026-12-08 it held 102 servers and 131 remotes in 68 KB. Prominence only selects and orders; it
  changes no fact and no tier, because popular is not trustworthy (a domain broker ranks in
  Tranco's top 1,000).
- **The wording.** Toward the world the verdict is called **first-party**, never "official": a
  third party saying "official" reads as an endorsement by the vendor or by the MCP project.

### 4. Each tenant takes in the shortlist

The featured list is not shipped with af's release. Each tenant takes in mcporigin's shortlist, so
it follows mcporigin without waiting for a release, and an admin sees what changes.

- **Fetched daily and validated.** The Control Plane fetches `/v0/shortlist.json` once a day under
  the guard of decision 1. Before anything is staged it checks `info.schemaVersion`, that
  `info.source` is the official Registry, that `info.generatedAt` is newer than the list the tenant
  holds, that each name, version and remote index is unique, and that every tier and `relativeTo`
  is one SPEC defines. A malformed or older publication is rejected. A failed fetch, or a
  shortlist that is absent (mcporigin publishes none when it has no usable prominence list), is
  "unavailable", never an empty list.
- **Authenticated before staging.** The Control Plane uses the embedded public Sigstore trust
  root to verify `/v0/manifest.json.sigstore.json` against `/v0/manifest.json`. It requires the
  certificate identity of mcporigin's `readings.yml` on `main`, the GitHub Actions OIDC issuer,
  and transparency-log inclusion. The signed manifest binds the shortlist's SHA-256, byte
  size, and publication time. If verification fails, the Control Plane tries the three files
  again once with `Cache-Control: no-cache`. A 404 or an unsuccessful retry records
  `unverified` and leaves no publication to apply. An older copy does not restore availability.
  On upgrade, a copy without recorded verification must be confirmed before it can be offered.
  `AF_MCP_CATALOG_VERIFY=off` allows unsigned shortlist fetches. Lookup responses are outside
  the signed manifest.
- **The change set is per remote.** Remotes are identified by name and remote index. The change set
  shows remotes added and removed, and for the others any change of version, URL, tier,
  `relativeTo` or position in the order. A URL change shows the old and the new redacted URL,
  path and query keys included. When redaction hides whether two URLs are equal (a replaced
  segment or query value on both sides), the change is shown as "URL may have changed", never as
  none.
- **Applied after review, by default.** Tenant admins see the change set and apply it. Approval is
  bound to that publication and to the list it was computed against; applying it replaces the list
  in one step. If the tenant's list changed in between, the change set is computed again. A tenant
  may set it to apply automatically instead, which applies the same validated publication. The
  first list is taken in when an admin asks for it; until then a tenant has no featured entries,
  and search still works. A failed fetch keeps the applied list. With verification enabled,
  the change set becomes available again after a successful fetch.
- **Kept per tenant.** Per remote: the name, version and remote index, and mcporigin's evidence for
  the badge and the change set (the redacted URL as mcporigin publishes it, `tier`, `relativeTo`
  with its name or domain, `unconfirmedBy`, the issuer's host and `readAt`, which may be absent).
  No unredacted URL is stored. Per list: `info.generatedAt`, `prominence.list`, and when the
  tenant applied it. The Console keeps the three times apart: when the remote was read, when the
  verdict was published, and when the tenant took it in. Facts beyond these are on mcporigin's
  page; when it cannot be reached, the Console says so. The URL is read from the Registry, not
  taken from the shortlist, which publishes it redacted.
- **Shown from the exact version.** For each entry the Control Plane reads the exact version from
  the Registry and the remote at that index. An entry whose version is gone, `deleted` or whose
  remote at that index is not `streamable-http` is left out, and one whose read fails is shown as
  unavailable. It never falls forward to another version or index; a newer version arrives with a
  later shortlist.
- **When mcporigin cannot be reached**, the last list taken in stays, with its dates, and the
  Console shows when the last fetch failed and why.

### 5. The token's destination is checked by af, at adding and at each sign-in

The tier is shown from mcporigin's verdict. Where the token goes is checked by the Agent itself,
because it is the one fact that can change between mcporigin's readings and the moment a member
signs in.

- **At adding**, the Agent's probe reads the remote's PRM and selects the issuer, as it does today.
  When mcporigin observed an issuer and the probe's issuer is on another host (compared in lower
  case and ASCII form; the published issuer is redacted, so only hosts are compared), the entry is
  **Warning** ("the token issuer differs from the one mcporigin observed on <date>"), whatever the
  verdict. The full issuer the probe found is recorded in `catalog_ref`.
- **When there is nothing to compare with** (no observation, an observation without an issuer, or
  an entry from another registry), the Console says "issuer not compared with mcporigin" next to
  the badge, and never implies that the host was checked.
- **A failed or inconclusive probe** records no issuer, and the add waits until a probe succeeds.
  `catalog_ref` records "no OAuth" only when the remote answered 2xx without a token and published
  no PRM. If such a remote later asks for a token, that sign-in is an issuer change like any
  other and stops for confirmation.
- **At each sign-in** to a definition with a `catalog_ref`, the probe reports the selected issuer.
  If it differs from the recorded one, the sign-in stops before the browser is sent anywhere. The
  Console shows the new issuer with mcporigin's current verdict and asks the member to confirm
  (the admin, for a tenant definition).
- **When the Registry marks a version `deleted`**, definitions made from it get a Warning badge with
  the `statusMessage`, and tenant admins are notified. Nothing is removed by itself: ADR 0031 rejected
  making MCP vanish on a remote signal.
- **A newer version with a new URL** is shown with its own verdict. Adopting it is an edit by a
  person. Under ADR 0119 that edit ends the sign-in, as any URL change does.

### 6. What the badge gates, and what it cannot

- **Tenant policy for members.** "Members may add from the catalog: official only / also the
  publisher's own domain / any not marked Warning". The default, for a tenant that has not chosen,
  is "official only": the narrowest level, which an admin can widen, while a member who needs
  another server can still type its URL. Tenant approved (decision 7) is admitted wherever
  Official is. A Warning entry cannot be added from the catalog by a member at all.
- **Tenant distribution.** An admin may distribute any entry that is not `deleted`. A Third party,
  Warning or Not judged entry needs a confirmation that repeats the reason. The audit row records
  the badge, mcporigin's `readAt` and the probe's issuer at the time of the confirmation.
- **Egress.** Adding an entry proposes its URL host and the authorization server's hosts as
  `proposed` allowlist rows (ADR 0031 Results, ADR 0122). It never approves them.
- **Not a boundary.** A member can still type a URL into the plain form, and can run a CLI's own
  `mcp add` in a terminal. The policy does not restrict the plain form: it would not stop
  `mcp add`, and would only make the Console look like a boundary it is not. The badge informs and steers the Console. The egress allowlist is what
  stops a request. Stated in the member guide so that nobody reads "official only" as enforcement.

### 7. Other registries

A tenant may add a registry URL that speaks the same API, such as an internal subregistry.

- Its names are not the official Registry's, and mcporigin does not judge them: a name there that
  equals one in the official Registry proves nothing and gets no verdict by matching it. Its
  entries are **Not judged**.
- The admin may mark the registry "tenant-curated". Its entries then show a **Tenant approved**
  badge naming the registry. That badge is never called "official".
- The token check of decision 5 applies at each sign-in as to any other entry. At adding there is
  no observation to compare with, and the Console says so (decision 5).
- A tenant registry is fetched by the Control Plane with the same guard as the Registry. It is
  admin-only, and only remote entries are read (ADR 0031 decision 2).

## Rejected

- **Trust the Registry's listing as "official".** The Registry says it does not verify URLs and
  asks consumers not to infer ownership from them.
- **Read `publisher-provided` metadata** (`verifiedPublisher`, `authentication`, categories). It is
  the publisher's own text.
- **Re-derive every fact and tier in af** (this ADR's revision of 2026-12-08: a Go implementation
  of the facts, a pinned overlay snapshot, af's own `verified.json` and a CI job watching its
  pins). It would be a second implementation of mcporigin's `SPEC.md`, kept by the same
  maintainers, to defend a boundary the badge is not. The one check that has to be af's, where the
  token goes now, stays in af (decision 5).
- **Ship the shortlist with af's release.** The featured list would be as old as the release, and
  each refresh would be a pull request to af. A tenant's take-in (decision 4) follows mcporigin and
  lets an admin see each change.
- **A separate project that owns the whole catalog** (a models.dev-like list of servers, replacing
  the Registry). It would be a second place to keep every server right, and the Registry already
  lists them. mcporigin adds evidence to the Registry and does not replace it.
- **mcpservers.org or other curated lists as the source.** There is no machine-readable data and no
  authentication fields, and paid placement is part of the ranking.
- **Follow a newer version's URL automatically.** That is the rug pull the Registry's immutability
  does not prevent.
- **Copy the whole Registry into the Control Plane** (an hourly sync with `updated_since` and a
  store, as this ADR first decided). It would keep about 61,000 servers in every deployment's
  database, to offer a hundred first and search the rest, which the Registry's own `search` does.
  Only definitions made from the catalog need watching, and those are few.
- **Call every first-party remote "official".** 29,434 remotes were first-party relative to their
  own domain on 2026-12-08; the word would no longer pick out the services a member means
  (decision 2).
- **Use a popularity rank as evidence.** A rank can be bought or gamed, and a domain broker ranks
  in the top 1,000. Prominence only selects the featured entries (decisions 3 and 4).

## Open questions

None. Settled on 2026-12-09 (#6082): the members' default is official only (decision 6); the
policy does not restrict the plain URL form (decision 6); unconfirmed and unjudged search results
are behind a "show all" toggle (decision 1); for now only mcporigin's maintainers approve an
overlay change (decision 3).

Settled before: the L thresholds were calibrated in mcporigin against the full Registry
(31 failures, 21 of them false, became 14, 3 of them false and accepted; the ground truth is in its
repository). Its licence is Apache-2.0 for the code and CC0-1.0 for the data, the same as the
Registry's data, and it is hosted on Cloudflare Pages. Whether entries outside the featured list
are shown before a search is answered by decision 1: they are not.

## Consequences

- **mcporigin** (a separate repository, outside this one): the feed's schema and the
  specification of the facts and tiers, the overlay and its review rules, the scheduled readings,
  and the publication at `mcporigin.dev`, including the shortlist. Built and live since 2026-12-06
  (phase 1).
- **Control Plane:**
  - the Registry client (search, `versions/latest`, one version) and the mcporigin client (lookup,
    shortlist), both under the guard and with short caches;
  - the tenant's featured list: the daily fetch, the change set, apply on review or automatically;
  - the daily status check of definitions with a `catalog_ref`;
  - the catalog API and the mapping from mcporigin's tier to the badge;
  - `catalog_ref` on tenant definitions;
  - the tenant policy and registries;
  - the egress proposals;
  - audit of distribution confirmations.
- **Agent:**
  - `catalog_ref` on user definitions;
  - the issuer-host comparison at adding and the issuer comparison at sign-in start (the probe
    already reports the selected issuer).
- **Console:**
  - the catalog view;
  - the badge, with the link to mcporigin's page;
  - the add flow that runs the probe;
  - the "issuer changed" confirmation;
  - the featured-list changes for admins;
  - the newer-version status and the deleted-version notice (the only notice; see Notes, M);
  - the policy and registry settings.
- **Guide:**
  - member: what the badge means, who judges it, and what it does not do;
  - admin: policy, the featured list, tenant registries, distribution confirmations;
  - operate: the catalog's egress (the Registry and `mcporigin.dev`) and how to turn it off.
- **Unchanged:** the Workspace preset (ADR 0146) keeps its own form, because it also takes the
  tenant's client.
- **Phases:**
  1. mcporigin's schema, overlay and daily readings (done: https://mcporigin.dev);
  2. the Registry and mcporigin clients and the badge mapping, with the measured rows above as
     table tests on recorded responses;
  3. the member catalog, the add flow, the tenant policy that gates it, and the sign-in check;
  4. the tenant's featured list and distribution;
  5. tenant registries.

## Notes

- **Sources read on 2026-12-05:**
  - modelcontextprotocol.io/registry: about, authentication, remote-servers, moderation-policy,
    registry-aggregators, versioning, faq, terms-of-service.
  - github.com/modelcontextprotocol/registry: README, `docs/reference/api/openapi.yaml`,
    `generic-registry-api.md`, `official-registry-api.md`, `official-registry-requirements.md`,
    `internal/auth/blocks.go`.
- **mcporigin's publication of 2026-12-08T10:37:36Z** (schema 3, spec 0.13-draft): 60,873 servers
  and 62,348 remotes. Its `notable.json` held 29,434 remotes first-party relative to a domain and 64
  relative to an organisation. Its shortlist held 102 servers and 131 remotes (62 of them listed by
  25 organisations, 69 by prominence), with Tranco list `648YX`. The other figures quoted from
  mcporigin are in its `SPEC.md`, with the run they were measured on.
- **Not confirmed in those sources:**
  - whether proving `example.com` over HTTP covers `com.example.sub/*`;
  - the API's `limit` maximum;
  - whether a name can be transferred.

  None of them changes mcporigin's verdict: its H requires the host to be inside the namespace's
  own domain, whichever proof method covered it.
- **Measured on 2026-12-05** from a workspace, unauthenticated: `GET /v0/servers?limit=100`, and the
  `search` results named above. For each server in the table: a `tools/list` POST, the PRM it
  named, and that issuer's RFC 8414 document. "Registration" is the presence of
  `registration_endpoint` (DCR) and `client_id_metadata_document_supported` (CIMD) in that document.
  No server was signed in to.
- **The name.** `mcporigin.dev` was free on 2026-12-05 and was registered for the project the same
  week. The repository and the site have been public since 2026-12-07.
- **Phase 3 settled on 2026-12-10** (#6081, parts 1-5). Where the decisions above left a choice
  open, phase 3 took these:
  - A. The daily check (decision 1) cannot list members' definitions, which live in their workspaces
    and are unreachable while a workspace is stopped. The Control Plane keeps a member-free status
    table keyed by registry, name and version instead. An add records its evidence there, and the
    Console's status request renews the member's claims on the versions of their definitions that
    have add evidence; the check reads only claimed versions.
  - B. Tenant definitions get no `catalog_ref` column yet: nothing in phase 3 adds a tenant definition
    from the catalog. The column, the admin's confirmation of a changed issuer and the deleted-version
    notice to admins come with distribution from the catalog (phase 4).
  - C. "No OAuth" (decision 5) is a definitive probe outcome: the server answered without asking for a
    sign-in. A protected-resource lookup that timed out is inconclusive, and the add stops.
  - D. The hosts an add requests on the egress allowlist (decision 6) are the ones the workspace dials:
    the remote, its protected-resource metadata, the issuer, and the token and registration
    endpoints. The authorization endpoint is not among them; only the member's browser opens it.
  - E. The add compares hosts with mcporigin's redacted observation (decision 5); a sign-in compares
    the full issuer recorded at the add, exactly (a trailing `/` on the root aside).
  - F. The Control Plane applies the policy (decision 6) once, to the badge it reads fresh at the
    add, before the Agent tests anything. The Agent refuses an issuer on another host than the one
    mcporigin observed on its own: there is no second policy read and no badge in its answer.
  - G. The add and the check read mcporigin's lookup for one server name, which answers the verdicts
    of all its remotes; the shards (about 300 KiB each) are not read.
  - H. Confirming a changed issuer is not an add, so the tenant's policy is not applied to it: the
    member could equally type the URL. The confirmation shows mcporigin's current verdict, Warning
    included.
  - The switch: `AF_MCP_CATALOG` unset or empty, `1`, `true`, `on` or `yes` is on; `0`, `false`,
    `off` or `no` is off; any other value is off with a warning (spaces around the value and letter
    case are ignored). A deployment upgraded without the variable has the catalog on. Remotes whose URL has variables are shown but not addable
    from the catalog; mcporigin does not read them either. Searches have no per-member limit beyond
    the shared concurrency bound and the five-minute cache.
- **Phase 4 settled on 2026-12-12** (#6081, parts 1-6: #6119, #6127, #6128, #6131, #6135, #6140,
  #6142, #6143, #6148, #6151, #6160, #6165, #6166). Where decisions 4 and 5 left a choice open, phase 4
  took these:
  - I. A tenant definition distributed from the catalog keeps a `catalog_ref`: the registry, name,
    version, remote index, URL and issuer it was distributed with. A generic save may not change its
    URL, its sign-in kind, its OAuth issuer (a client issuer equal to the pin's, or cleared, is
    allowed) or who enters the credential (`user_secret`); the store answers 409
    `mcp_catalog_pinned`. Metadata edits and removing the registered client stay allowed. The
    bearer and header fields are locked in the Console only: headers are encrypted with a fresh
    nonce, so the store cannot compare them, and the catalog distributes no remote with headers.
    The ways to change a pinned definition are an adoption of another version, the confirmation of
    a new issuer, or a regular definition by URL.
  - J. The workspace checks the live pin at the Control Plane before a token exchange, a renewal
    and a revocation, and at nothing else. Presenting a held access token is not checked: it goes
    to the server's URL, which an issuer move alone does not change. So a workspace that has not
    polled since a change can present a token it holds until its next successful poll (about
    5 minutes; failing polls stretch it). That poll ends it even when the token has no lifetime;
    while polls fail, only the token's own lifetime can end it sooner. Each live answer covers one
    request, and a request it lets through can straddle a confirmation committed meanwhile:
    accepted by the owner, with no proxy and no acknowledgement protocol. The first poll that
    brings a pin generation ends the grants an older Agent recorded without one.
  - K. Agents older than the live pin check (#6142) are accepted, not refused. One that never
    received the pin (every release up to v0.56.0) treats a pinned row as an ordinary tenant
    definition; one that reads the pin but has no live check (#6128 without #6142) uses the pin it fetched
    (it drops grants at another issuer and refuses to finish a sign-in for a changed definition) but
    does not ask the Control Plane at an exchange or renewal, so it can renew at the old issuer until
    it fetches the change. The first can keep renewing there. This is stated in the
    upgrade guide, not guaranteed. An Agent that already holds the pin keeps it for a definition at
    the same URL when a rolled-back Control Plane stops sending it, and it refuses every exchange and
    renewal of a pinned definition while the live-pin route answers 404 (also the case of an Agent
    newer than its Control Plane).
  - L. Only a refused sign-in to a pinned OAuth definition sets a pending issuer: the member's
    Agent reports the issuer it met, and the first report stands until an administrator confirms
    an issuer or adopts a version, which clears it so a new report can be taken. Any active member
    of the tenant can place it. It is advisory: the administrator's own connection test in the
    confirmation decides.
  - M. Only the disappearance of a pinned version is told: the Registry's `deleted`, or a 404 for
    that exact version. Each active tenant administrator of each active tenant that holds it is
    told once per disappearance (a delivery ledger keyed by recipient). A changed issuer, a newer
    version or a changed badge stays what the status shows. The daily check follows up to 10,000
    distinct versions for tenant definitions deployment-wide, one per registry, name and version
    however many tenants pin it, oldest definition first.
  - N. The featured list is fetched by the Control Plane: a due check at start-up and every
    10 minutes, a fetch about once a day under a deployment-wide lease, and the Registry read for
    the exact listed versions. A listing is shown to members only while it describes the remote the
    official Registry answers now. Its badge combines mcporigin's verdict as held in the applied
    publication with the version's current Registry status; the listing is dated by that
    publication. The owner decided to give it
    its own switch, `AF_MCP_CATALOG_FEATURED` (on by default, read like `AF_MCP_CATALOG`; on ECS the
    `McpCatalogFeatured` parameter): off, the shortlist is not fetched, the listed versions are not
    read ahead and nothing is applied automatically, while the rest of the catalog keeps working.
    `AF_MCP_CATALOG=off` wins over it. Distribution, confirmation and the daily check use the
    Registry and mcporigin reads phase 3 already had; the shortlist and the listed versions' reads
    are the only fetch paths phase 4 adds. The catalog stays on by default, and no default flips.
