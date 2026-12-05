# 0150. An MCP catalog read from the official MCP Registry, with an "official" badge af computes from bindings it can check itself, on evidence published by a separate open project

English | [日本語](0150-mcp-catalog.ja.md)

- Status: **proposed** (2026-12-05). Documentation only: nothing is built. The registry facts were
  read on 2026-12-05 from the MCP Registry documentation and its repository; the server facts were
  measured the same day with unauthenticated requests from a workspace (see Notes).
- Related: [0031](0031-mcp-registry.md) (af's own server registry and tenant distribution, which this
  catalog writes into) / [0119](0119-mcp-client-oauth.md) (OAuth for registered servers; its probe
  reports the authorization server this ADR judges) / [0146](0146-google-workspace-mcp.md) (the
  Workspace preset, the one hard-coded catalog entry so far, and the per-issuer table that stays
  code) / [0122](0122-egress-gateway.md) (the egress allowlist, which stays the security boundary) /
  [0149](0149-mcp-call-metering.md) (metering of the same relay)

"af's registry" below is the per-member and per-tenant list of ADR 0031. "The Registry" is the
official MCP Registry at `registry.modelcontextprotocol.io`. "mcporigin" is the separate open
project of decision 3, to be published at `mcporigin.dev`.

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

The Control Plane syncs a Registry and serves it to the Console as a catalog. Choosing an entry
fills in an ordinary user or tenant definition (ADR 0031), as the Workspace preset already does.
Nothing downstream of af's registry knows the catalog exists.

- **Source.** The official Registry by default. A deployment may replace it, and a tenant may add
  its own subregistry speaking the same API (decision 7). A deployment with no egress turns the
  catalog off.
- **Sync.** Hourly with `updated_since`, as the Registry's aggregator guide asks, after one full
  listing. Only entries with a remote of `type: streamable-http` are kept, and old HTTP+SSE remotes
  are dropped. Versions are not discarded, because decision 5 compares them. The fetch takes the
  CIMD fetch's guard: it dials public addresses only and follows no redirect.
- **Observations.** mcporigin's feed is fetched beside the Registry, under the same guard, and
  joined by name and version. Only its observations are used (decision 3). When it cannot be
  reached, the catalog still works, and R stays unknown until the Agent probes.
- **The catalog adds; it never maintains.** A definition made from the catalog records where it came
  from (`catalog_ref`: registry, name, version, and the URL and issuer judged when it was added). A
  newer Registry version never changes it. The Console shows that a newer version exists, and says
  when it moves to another host.

### 2. "Official" is a binding af checks, never a claim it reads

af calls an entry official only when it can check, by itself, that one party controls:

1. the published name,
2. the host the member's requests will go to, and
3. where the member's token comes from.

A word in a description, a publisher-provided `_meta` flag or the entry's mere presence in the
Registry never counts.

Facts computed per remote (after variable substitution when a variable is in the host):

| Fact | Holds when | Computed |
|---|---|---|
| **N** namespace | The name's namespace is reverse-DNS. Its domain D is the namespace reversed: `com.figma.mcp` gives `mcp.figma.com`. An `io.github.*` namespace proves a GitHub account and gives no D. | CP, at sync |
| **H** host binding | The URL is `https`, its host is not an IP literal, and the host is D or a subdomain of D. | CP, at sync |
| **R** registrable match | The host's registrable domain (eTLD+1 from the public suffix list, private section included) equals that of the authorization server's issuer. Being on a delegated identity provider listed in the overlay (decision 3) counts too, and is shown as such. | Agent probe, when adding and at each sign-in; for the list, from mcporigin's observed issuer |
| **O** organisation | The namespace, the host and the issuer all belong to one organisation in af's pinned overlay snapshot (decision 3). | CP (namespace, host); Agent probe (issuer) |
| **C** brand claim | The title, name, description or `websiteUrl` names an overlay organisation's brand term or domain, while the host is outside that organisation. | CP, at sync |
| **L** lookalike | D or the host's registrable domain is not an organisation's but is confusable with one. That means: an IDN (`xn--`) label the organisation does not list; an edit distance of 1 from an organisation's label of five characters or more; or an organisation's brand term inside another registrable domain's label (`notion-mcp.com`). | CP, at sync |
| **S** status | The Registry status of that version. | CP, at sync |
| **V** verified | af's `verified.json` (decision 3) has an entry for the name, and the URL and issuer equal its pins. | CP, at sync (URL); Agent probe (issuer) |

The registrable domain matters because of the public suffix list's private section. The entry
`app.vercel.stripecheckup` at `stripecheckup.vercel.app` binds to `stripecheckup.vercel.app`, which
is its own registrable domain, never to Vercel's. `golang.org/x/net/publicsuffix` is already a
Control Plane dependency.

### 3. A separate open project, mcporigin, publishes the evidence; af re-derives every badge

The Registry's noise is everyone's problem, and nothing in decision 2 needs a secret: the Registry's
data and unauthenticated PRM and AS metadata reads are enough. So the generic part lives in a
separate open project, mcporigin, which any client can use. af keeps only what is af's own. The
Registry's documentation invites this: downstream aggregators add their own metadata, under a
`_meta` key that names the aggregator.

**What mcporigin publishes.** A scheduled job builds static files, with no server to run:

- **The overlay.**
  - **Organisations.** For each, a display name, its registrable domains, its GitHub namespaces,
    its brand terms and its known issuers. GitHub, for example, is `github.com` and
    `githubcopilot.com` plus `io.github.github`. Google is `google.com` and `googleapis.com`. This
    is the only way GitHub's own server, and Google's Workspace servers signing in at
    `accounts.google.com`, can be called official.
  - **Delegated identity providers.** The hosts of identity providers that issue tokens on a
    vendor's behalf. The list starts empty. An entry is added only with a measured vendor that
    uses it.

  Changes come by pull request with evidence and are reviewed. There is also a path for a vendor
  to report a wrong verdict.
- **Observations per remote.** For every remote in the Registry, at most a few requests per host
  per day, under a User-Agent that names the project:
  - the PRM's `resource` and authorization servers;
  - the selected issuer;
  - whether that issuer offers S256, DCR and CIMD;
  - the time of each reading.
- **The facts and a verdict.** N, H, R, O, C, L and S, and a tier, all under
  `_meta["dev.mcporigin/origin"]`. The feed takes two shapes: the Registry's generic API, which
  decision 7 can read as a tenant registry, and one whole-file dump.
- **The wording.** Toward the world, the verdict is called **first-party**, never "official": a
  third party saying "official" reads as an endorsement by the vendor or by the MCP project.

**What af does with it:**

- **A pinned snapshot of the overlay** (`control-plane/internal/mcpcatalog/origin-overlay.json`)
  ships with the release and is never fetched at run time. A script regenerates it from a tagged
  mcporigin release, and nobody edits it by hand. The update arrives as a pull request that shows
  every organisation added, removed or changed. Whoever can change these domains chooses where
  members' tokens may go, so the change gets a code change's review.
- **Observations, never the verdict.** af computes every fact and the tier itself, with its own
  snapshot. It takes only mcporigin's observed issuer from the feed, as the input to R for the
  list, shown with its date. mcporigin's own verdict is never read. So a compromised feed can at
  most lend a stale or false issuer to a list entry. Adding and signing in always use the Agent's
  own probe (decision 5), and when that disagrees with the observation the entry shows Warning.
- **af's own entries** stay in `control-plane/internal/mcpcatalog/verified.json`. They depend on af
  and mean nothing to other clients. Per Registry name, each holds:
  - the URL and issuer pinned;
  - scope bundles;
  - the shared-sign-in group label (ADR 0146);
  - the date and agent kinds of af's live run.

Neither file holds authorization parameters. ADR 0146 decision 2 keeps per-issuer behaviour in a
table in the code. Data that could add `prompt` or `access_type` would turn catalog data into
behaviour.

### 4. One badge per remote, chosen in a fixed order, always naming whose

The first tier whose condition holds is the badge:

| Tier | Condition | Badge names |
|---|---|---|
| **Warning** | L; or S is `deleted`; or R fails against an issuer that is not a delegated provider; or the URL is not `https`, or its host is an IP literal | the reason |
| **Third party** | C | the brand and the actual operator: "for Notion, run by insightfulmcp.com" |
| **Verified official** | V, S `active` | the organisation or D, and the date of the live run |
| **Official** | S `active`; and (N and H and R) or O | D or the organisation: "official: notion.com" |
| **Operator not confirmed** | anything else | the publisher's namespace, and the fact that the Registry does not check URLs |

- `deprecated` downgrades Official and Verified official to Operator not confirmed. It shows the
  `statusMessage`.
- Before the Agent has probed, R comes from mcporigin's latest observation, and the badge says so
  with its date. Without an observation, the list shows "official, token issuer checked on adding"
  for entries that pass N and H. A server that needs no OAuth has no issuer, and R does not apply.
  Only the URL decides where its requests go.
- The word "official" never appears without the domain or organisation it is relative to. "Official:
  compare.ac" is true and modest, and nothing claims compare.ac is a brand.
- Every badge opens the facts behind it, each marked passed, failed or not checked yet. For example:
  "the publisher proved notion.com (Registry)", "mcp.notion.com is inside notion.com", "tokens come
  from mcp.notion.com, inside notion.com".
- Applied to the measured rows:
  - Notion, Linear, Atlassian, Figma, Stripe and Vercel are **Official**.
  - GitHub is **Official** only through O, once the overlay lists GitHub.
  - `com.insightfulpipe/notion` is **Third party** once the overlay lists Notion's brand.
  - `io.github.pipeworx-io/notion_connect` is **Third party** too.
  - Without the overlay, both of those would be Operator not confirmed. They would never be Official.

### 5. Re-checked at sign-in, never trusted from when the entry was added

The tier is computed from its inputs every time it is shown. Only the inputs are stored.

- **At each sign-in** to a definition with a `catalog_ref`, the Agent's probe reports the selected
  issuer, as it does today. If the issuer differs from the one recorded when the entry was added,
  the sign-in stops before the browser is sent anywhere. The Console shows the new tier and asks
  the member to confirm (the admin, for a tenant definition).
- **When the Registry marks a version `deleted`**, definitions made from it get a Warning badge with
  the `statusMessage`, and tenant admins are notified. Nothing is removed by itself: ADR 0031 rejected
  making MCP vanish on a remote signal.
- **A newer version with a new URL** is shown with its own tier. Adopting it is an edit by a person.
  Under ADR 0119 that edit ends the sign-in, as any URL change does.

### 6. What the badge gates, and what it cannot

- **Tenant policy for members.** "Members may add from the catalog: verified only / official and
  verified / any not marked Warning". The default is official and verified (open question 1). A
  Warning entry cannot be added from the catalog by a member at all.
- **Tenant distribution.** An admin may distribute any entry that is not `deleted`. A Third party or
  Warning entry needs a confirmation that repeats the reason. The audit row records the tier at the
  time of the confirmation.
- **Egress.** Adding an entry proposes its URL host and the authorization server's hosts as
  `proposed` allowlist rows (ADR 0031 Results, ADR 0122). It never approves them.
- **Not a boundary.** A member can still type a URL into the plain form, and can run a CLI's own
  `mcp add` in a terminal. The badge informs and steers the Console. The egress allowlist is what
  stops a request. Stated in the member guide so that nobody reads "official only" as enforcement.

### 7. Other registries

A tenant may add a registry URL that speaks the same API, such as an internal subregistry.

- Its entries are judged by the same rules, except that the namespace proof is not assumed: N is
  "not checked". So without the overlay or a tenant pin they stay Operator not confirmed.
- The admin may mark the registry "tenant-curated". Its entries then show a **Tenant approved**
  badge naming the registry. That badge ranks with Official and is never called "official".
- A tenant registry is fetched by the Control Plane with the same guard as the Registry. It is
  admin-only, and only remote entries are read (ADR 0031 decision 2).

### 8. The pins are watched, not trusted to stay right

mcporigin's daily readings cover every remote. af's snapshot script compares them with the pins in
`verified.json` and opens an issue when one no longer matches. It is not a release gate: a vendor
moving its issuer must not block af's release, and the sign-in check of decision 5 already guards
members in between.

## Rejected

- **Trust the Registry's listing as "official".** The Registry says it does not verify URLs and
  asks consumers not to infer ownership from them.
- **Read `publisher-provided` metadata** (`verifiedPublisher`, `authentication`, categories). It is
  the publisher's own text.
- **Compare the namespace and the host by registrable domain alone.** `app.vercel.x` and
  `x.vercel.app` would then bind to Vercel. Containment in D, with the public suffix list deciding
  what "the same party" means for the issuer, is the narrowest check that still passes every
  measured vendor.
- **Judge by brand names in the text.** Text is exactly what a third party controls. Brand terms
  are used only to warn (C, L), never to grant.
- **A separate project that owns the whole catalog** (a models.dev-like list of servers, replacing
  the Registry). It would be a second place to keep every server right, and the Registry already
  lists them. mcporigin adds evidence to the Registry and does not replace it.
- **Trust mcporigin's verdict.** That would make one more party, outside af's review, able to decide
  where tokens go. af reads observations and computes the verdict itself (decision 3).
- **mcpservers.org or other curated lists as the source.** There is no machine-readable data and no
  authentication fields, and paid placement is part of the ranking.
- **Fetch mcporigin's overlay at run time.** Whoever can change it chooses where tokens go. It is
  pinned and reviewed instead (decision 3).
- **Follow a newer version's URL automatically.** That is the rug pull the Registry's immutability
  does not prevent.

## Open questions

1. The members' default: official and verified, or verified only, for a tenant that has not
   chosen.
2. Whether the tenant policy should also restrict the plain URL form, which today accepts any URL.
3. Whether Operator not confirmed entries are listed by default or behind a "show all" toggle. The
   `search=github` sample suggests most results would be such entries.
4. The L thresholds: they must be calibrated against the full Registry before they ship. The false
   positives counted on the full listing go in the first phase's PR.
5. mcporigin's licence (code and data), where it is hosted, and who besides af's maintainers may
   approve an overlay change.

## Consequences

- **mcporigin** (a separate repository, outside this one):
  - the feed's schema and the specification of the facts;
  - the overlay and its review rules;
  - the scheduled readings;
  - the publication at `mcporigin.dev`.

  It specifies the facts in prose and tests. af implements them again in Go and does not import
  mcporigin's code, so that af's verdict never depends on what that repository ships.
- **Control Plane:**
  - a `mcpcatalog` package: sync, store, the pure judgement function, the pinned overlay snapshot
    and `verified.json` with their loader;
  - the observation fetch;
  - the catalog API;
  - `catalog_ref` on tenant definitions;
  - the tenant policy and registries;
  - the egress proposals;
  - audit of distribution confirmations.
- **Agent:**
  - `catalog_ref` on user definitions;
  - the issuer comparison at sign-in start (the probe already reports the selected issuer);
  - the tier inputs in the OAuth status.
- **Console:**
  - the catalog view;
  - the badge and its facts panel;
  - the add flow that runs the probe;
  - the "issuer changed" confirmation;
  - the newer-version and deleted notices;
  - the policy and registry settings.
- **CI:** the snapshot script and the pin comparison (decisions 3 and 8).
- **Guide:**
  - member: what the badge means and what it does not;
  - admin: policy, tenant registries, distribution confirmations;
  - operate: the catalog's egress and how to turn it off.
- **Later:** the Workspace preset (ADR 0146 decision 3) becomes `verified.json` entries plus
  organisation Google. Its form stays, because it also takes the tenant's client.
- **Phases:**
  1. mcporigin's schema, the overlay's first organisations, and the daily readings;
  2. af's sync, store and judgement, with the measured rows above as table tests;
  3. the member catalog and add flow;
  4. tenant distribution and policy;
  5. tenant registries;
  6. the pin comparison.

## Notes

- **Sources read on 2026-12-05:**
  - modelcontextprotocol.io/registry: about, authentication, remote-servers, moderation-policy,
    registry-aggregators, versioning, faq, terms-of-service.
  - github.com/modelcontextprotocol/registry: README, `docs/reference/api/openapi.yaml`,
    `generic-registry-api.md`, `official-registry-api.md`, `official-registry-requirements.md`,
    `internal/auth/blocks.go`.
- **Not confirmed in those sources:**
  - whether proving `example.com` over HTTP covers `com.example.sub/*`;
  - the API's `limit` maximum;
  - whether a name can be transferred.

  Decision 2 does not depend on any of them: H requires the host to be inside the namespace's own
  domain, whichever proof method covered it.
- **Measured on 2026-12-05** from a workspace, unauthenticated: `GET /v0/servers?limit=100`, and the
  `search` results named above. For each server in the table: a `tools/list` POST, the PRM it
  named, and that issuer's RFC 8414 document. "Registration" is the presence of
  `registration_endpoint` (DCR) and `client_id_metadata_document_supported` (CIMD) in that document.
  No server was signed in to.
- **The name.** `mcporigin.dev` answered 404 at the `.dev` registry's RDAP service on 2026-12-05,
  meaning it was not registered then. It has not been registered since, as far as this record
  knows. Neither the domain nor the repository exists yet.
