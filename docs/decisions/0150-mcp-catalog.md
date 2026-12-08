# 0150. An MCP catalog read from the official MCP Registry, with an "official" badge af computes from bindings it can check itself, on evidence published by a separate open project

English | [日本語](0150-mcp-catalog.ja.md)

- Status: **proposed** (2026-12-05; revised 2026-12-08 once mcporigin was live). Nothing is built in
  af. The registry facts were read on 2026-12-05 from the MCP Registry documentation and its
  repository; the server facts were measured the same day with unauthenticated requests from a
  workspace. The figures from mcporigin are from its publication of 2026-12-08 (see Notes).
- Related: [0031](0031-mcp-registry.md) (af's own server registry and tenant distribution, which this
  catalog writes into) / [0119](0119-mcp-client-oauth.md) (OAuth for registered servers; its probe
  reports the authorization server this ADR judges) / [0146](0146-google-workspace-mcp.md) (the
  Workspace preset, the one hard-coded catalog entry so far, and the per-issuer table that stays
  code) / [0122](0122-egress-gateway.md) (the egress allowlist, which stays the security boundary) /
  [0149](0149-mcp-call-metering.md) (metering of the same relay)

"af's registry" below is the per-member and per-tenant list of ADR 0031. "The Registry" is the
official MCP Registry at `registry.modelcontextprotocol.io`. "mcporigin" is the separate open
project of decision 3: https://github.com/k-k1/mcporigin, published at https://mcporigin.dev (code
Apache-2.0, data CC0-1.0). Its `SPEC.md` is the normative text for the facts; this ADR names the
parts af depends on.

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
nearly half of the first-party ones are small services nobody searches for (decision 4). A member
needs two things: the services they already mean, offered first, and a search for the rest.

- **Featured.** The entries offered before any search are those of a pinned snapshot of
  mcporigin's shortlist (`/v0/shortlist.json`, decision 3), shipped with the release. The
  snapshot decides only which entries are offered first and in what order. For each entry the
  Control Plane reads the exact pinned name and version from the Registry and checks that the
  remote at the pinned index still has a URL with the pinned digest (decision 3). An entry whose
  version is gone, `deleted` or no longer has that URL is left out, and so is one whose read
  fails, shown as unavailable. The Control Plane never falls forward to another version or index.
  Its badge is computed by af.
- **Search.** A Console search is passed to the Registry's `GET /v0/servers?search=…&version=latest`
  by the Control Plane, and the results are cached for five minutes. Only remotes of
  `type: streamable-http` are shown; old HTTP+SSE remotes are dropped. A cached result is for
  display only and never authorizes an add.
- **Source.** The official Registry by default. A deployment may replace it, and a tenant may add
  its own subregistry speaking the same API (decision 7). Only the official Registry is
  authoritative for a name: N, O, V and the join with mcporigin's observations are computed for its
  entries alone, because the namespace proof and mcporigin's readings are of that Registry. An entry
  from any other source is judged as decision 7 says, whatever name it carries, and is never
  Official, Verified official or Publisher's own domain. A deployment with no egress turns the
  catalog off. Featured entries are then not offered either: they still need the Registry.
- **Guard.** Every fetch takes the CIMD fetch's guard: `https` only, the address checked at dial
  time to be public, and no redirect followed. Paths and query parameters are built with URL
  encoding, never by pasting a name, cursor or search string into the URL. Each request has a
  deadline and a response-size cap, and paging and concurrency are bounded. The catalog client
  fetches only the Registry's and mcporigin's own endpoints: it never fetches a URL found in their
  data. A remote's URL is read only by the Agent's probe.
- **Observations.** For the entries on screen, mcporigin's lookup (`/v0/lookup?name=`, or the
  static `/v0/by-name/<shard>.json`) is fetched under the same guard and joined by name and
  version. Only its observations are used (decision 3). When it cannot be reached, or holds no
  observation for that version, the catalog still works and R stays unknown until the Agent
  probes.
- **Adding re-checks everything.** Before a definition is stored, the Control Plane reads the
  exact version from the Registry again and the Agent probes the remote. The tier is recomputed
  from those two, never from what the list showed, and the tenant policy (decision 6) is applied
  to the recomputed tier. If the result no longer satisfies the policy, the add is refused. When the
  Registry cannot be read for that exact version, the add is refused and the Console says the
  Registry is unavailable. If the host of the probe's issuer differs from the issuer host mcporigin
  observed, the tier is Warning (decision 4).
- **Definitions made from the catalog** are the only Registry data the Control Plane keeps. Once a
  day it reads `GET /v0/servers/{name}/versions/{version}` for each `catalog_ref` (decision 5), and
  `versions/latest` to notice a newer version. A failed read is retried with backoff a bounded
  number of times. The last successful status is kept with the time it was checked. After 48 hours
  without a successful check the Console shows the status as not checked since then, instead of
  as current. The definitions themselves are never touched by a failed or stale check.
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

Facts computed per remote (after variable substitution when a variable is in the host). The
registrable domain is eTLD+1 by the public suffix list, private section included, with the
overlay's shared platforms counted as private-section suffixes. A platform account is a host whose
registrable domain is directly under such a suffix. An IP literal is an IP address, or a name under
a shared platform of kind `ipWildcard` (`1-2-3-4.sslip.io`). These follow mcporigin's `SPEC.md`
(Definitions) exactly, and so do the facts below; where af diverges, this ADR says so.

| Fact | Holds when | Computed |
|---|---|---|
| **N** namespace | The name's namespace is reverse-DNS. Its domain D is the namespace reversed: `com.figma.mcp` gives `mcp.figma.com`. An `io.github.*` namespace proves a GitHub account and gives no D. | CP, when shown |
| **H** host binding | The URL is `https`, its host is not an IP literal, and the host is D or a subdomain of D. Containment does not cross the line between an organisation and its customers: when the host or D is a customer's name on an organisation's domain (a shared platform the overlay lists on that domain) and the two have different registrable domains, H fails. | CP, when shown |
| **R** registrable match | The host's registrable domain equals that of the authorization server's issuer; or both registrable domains belong to one overlay organisation; or the issuer is within a delegated identity provider listed in the overlay (decision 3), which is shown as such. R is n/a only when the remote answered 2xx without a token and publishes no PRM: an unreachable remote, one that answers an error, or one from which no valid issuer can be selected leaves R unknown, never "no OAuth". | Agent probe, when adding and at each sign-in; for the list, from mcporigin's observation (decision 3) |
| **O** organisation | The namespace, the host's registrable domain and the issuer's registrable domain all belong to one organisation in af's pinned overlay snapshot (decision 3); a remote with R n/a passes when its namespace and host belong to one. Unknown when the namespace and host belong to one and R is unknown. | CP (namespace, host); Agent probe (issuer) |
| **C** brand claim | The server part of the name (after `/`) or the title names an overlay organisation's brand term as a whole word, or the `websiteUrl` is on one of its domains and is not a user's page there (the overlay's `userContent` rules: `github.com/<account>/…`), while the host's registrable domain is not the organisation's. A term the overlay marks as a common word is matched in the server part of the name only. The namespace and the description are not searched: a namespace is judged by H and L, and a vendor's description names the services it works with. | CP, when shown |
| **L** lookalike | D or the host's registrable domain is not an organisation's but its skeleton (confusables folded, IDN decoded) is confusable with an organisation's brand term: the same skeleton; an edit distance of 1 from a term of six characters or more; or the term as a whole part, or as a prefix or suffix for a term of five or more, of another registrable domain's label (`notion-mcp.com`). A term the overlay marks as a common word counts only as a whole part or a disguise. Calibrated against the full Registry in mcporigin (`SPEC.md`, Calibration). | CP, when shown |
| **S** status | The Registry status of that version. | CP, when shown |
| **V** verified | af's `verified.json` (decision 3) has an entry for the name, the URL equals its pin, and the Agent's probe selected exactly the pinned issuer (for an entry pinned with no issuer, `issuer: null`, the probe found R n/a). Unknown until the Agent has probed: an observed issuer is redacted and never stands in for the pin. | Agent probe |

The registrable domain matters because of the public suffix list's private section. The entry
`app.vercel.stripecheckup` at `stripecheckup.vercel.app` is on its own registrable domain, never on
Vercel's. Its namespace does not bind it either (the Publisher's own domain tier excludes platform accounts,
decision 4): the namespace was proven by serving a file on the account's
name, which any Vercel account can do, so it proves which account serves the remote, as an
`io.github.*` namespace does, not who holds it. An organisation that runs servers on such an account
lists the account in the overlay and binds through O. mcporigin measured 719 remotes on platform
accounts on 2026-12-08. `golang.org/x/net/publicsuffix` is already a Control Plane dependency.

### 3. A separate open project, mcporigin, publishes the evidence; af re-derives every badge

The Registry's noise is everyone's problem, and nothing in decision 2 needs a secret: the Registry's
data and unauthenticated PRM and AS metadata reads are enough. So the generic part lives in a
separate open project, mcporigin, which any client can use. af keeps only what is af's own. The
Registry's documentation invites this: downstream aggregators add their own metadata, under a
`_meta` key that names the aggregator.

**What mcporigin publishes.** A daily job builds static files on Cloudflare Pages; a few Pages
Functions only map lookups onto those files:

- **The overlay.**
  - **Organisations.** For each, a display name, its registrable domains, its GitHub namespaces,
    its brand terms and its known issuers. GitHub, for example, is `github.com` and
    `githubcopilot.com` plus `io.github.github`. Google is `google.com` and `googleapis.com`. This
    is the only way GitHub's own server, and Google's Workspace servers signing in at
    `accounts.google.com`, can be called official.
  - **Delegated identity providers.** The hosts of identity providers that issue tokens on a
    vendor's behalf. An entry is added only with a measured vendor that uses it.
  - **Shared platforms.** Domains that hand out subdomains to unrelated people without being in
    the public suffix list (`chatgpt.site`, `sslip.io`). A name below one is a platform account
    (decision 2's definitions; decision 4).

  Changes come by pull request with evidence and are reviewed. Issue forms linked from every
  server page let a vendor report a wrong verdict or ask for an organisation.
- **Observations per remote.** A remote is read when its server is `active`, its type is
  `streamable-http` and its URL is `https` with no variable. A run reads at most 12,000 remotes and
  20 of one host, one at a time, under a User-Agent that names the project. Remotes are due again by
  class: an organisation's daily, other first-party candidates weekly, the rest monthly. Due is not
  a guarantee: when more is due than the limits allow, the last in mcporigin's order wait, so a
  reading can be late or absent. What the feed publishes per remote:
  - `auth.kind` (`oauth`, `none`, `other` or `unknown`);
  - for `oauth`, where known: the selected issuer (redacted), whether its metadata is valid, and
    whether it offers S256, DCR and CIMD;
  - only when the remote was read: `readAt`, and `reading` with the HTTP status or the stage and
    kind of the error.
- **The facts and a verdict.** N, H, R, O, C, L and S, a tier, and for an unconfirmed remote one
  reason (`unconfirmedBy`: `not-read`, `github-namespace`, `platform-account`, `issuer-unknown`,
  `host-not-in-namespace`, `status-not-active`), all under `_meta["dev.mcporigin/origin"]`. The
  feed takes the shape of the Registry's generic API (paged, and `versions/latest` per name),
  which decision 7 can read as a tenant registry; lookups by name and by remote URL
  (`/v0/lookup?name=|url=`, and 256 static shards each); and a flat catalog in parts.
- **The shortlist.** `/v0/shortlist.json` lists the remotes worth offering first: those that are
  first-party relative to an overlay organisation, and those that are first-party relative to a
  domain that the [Tranco](https://tranco-list.eu) list ranks within its top 10,000. Both must be
  active, read within 30 days with a usable answer, and offer S256 when they use OAuth. Shared
  platforms are never ranked. On 2026-12-08 it held 102 servers and 131 remotes in 68 KB. Prominence
  only selects and orders; it changes no fact and no tier, because popular is not trustworthy (a
  domain broker ranks in Tranco's top 1,000). Ranks are not republished; the file names the pinned
  list.
- **The wording.** Toward the world, the verdict is called **first-party**, never "official": a
  third party saying "official" reads as an endorsement by the vendor or by the MCP project.

**What af does with it:**

- **A pinned snapshot of the overlay** (`control-plane/internal/mcpcatalog/origin-overlay.json`)
  ships with the release and is never fetched at run time. A script regenerates it from a tagged
  mcporigin release, and nobody edits it by hand. The update arrives as a pull request that shows
  every organisation added, removed or changed. Whoever can change these domains chooses where
  members' tokens may go, so the change gets a code change's review.
- **A pinned snapshot of the shortlist** (`control-plane/internal/mcpcatalog/featured.json`), made
  by the same script from the same release: the names, versions and remote indexes only, in
  mcporigin's order, each with a SHA-256 digest of the remote's URL. The script reads that URL
  from the Registry's `versions/{version}` itself, under the same guard, because mcporigin
  publishes it redacted. The URL is not stored, since some publishers put a token in it. An
  entry the script cannot read, or whose remote at that index is not `streamable-http`, is
  left out of the snapshot. It is the featured list of decision 1. It decides what is offered first and
  nothing else: each featured remote still gets af's own badge, so a wrong shortlist entry shows
  as what it is.
- **Observations, never the verdict.** af computes every fact and the tier itself, with its own
  snapshot. From the feed it takes only the reading: `auth.kind`, `readAt`, whether the reading
  failed (`reading.error`), and the issuer's host. That is the input to R for the list, shown with
  its date. R is n/a only for `auth.kind` `none`; `other`, `unknown`, a failed reading or no
  reading leave R unknown. The published issuer is redacted (mcporigin's `SPEC.md`, Redaction:
  an opaque path segment or a query value is replaced), so it is shown, and its host compared, but
  it is never compared as the full issuer. mcporigin's own verdict is never read. So a compromised
  feed can at most lend a stale or false issuer host to a list entry. Adding and signing in always
  use the Agent's own probe, which reads the exact issuer (decisions 1 and 5). When both have an
  issuer, their hosts are compared, lower case and in ASCII form: a different host is Warning. A
  missing observation, or one without an issuer, is no mismatch. An observation of `none` followed
  by an OAuth probe is judged by R like any other issuer. The full issuer is compared only with
  the pins that af holds unredacted: `catalog_ref` at sign-in and `verified.json` (V).
- **af's own entries** stay in `control-plane/internal/mcpcatalog/verified.json`. They depend on af
  and mean nothing to other clients. Per Registry name, each holds:
  - the URL and issuer pinned (the issuer `null` for a server without OAuth);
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
| **Warning** | L; or S is `deleted`; or R fails; or the URL is not `https`, or its host is an IP literal; or the Agent's probe selected an issuer on a host other than the one mcporigin observed (decision 3) | the reason |
| **Third party** | C | the brand and the actual operator: "for Notion, run by insightfulmcp.com" |
| **Verified official** | V, S `active` | the organisation, and the date of the live run |
| **Official** | S `active`, and O | the organisation: "official: Notion" |
| **Publisher's own domain** | S `active`, N and H, R passes or is n/a, and the host is not a platform account | D: "runs on notion-helper.example, the publisher's own domain" |
| **Operator not confirmed** | anything else | the publisher's namespace, why (mcporigin's `unconfirmedBy` values, computed by af), and the fact that the Registry does not check URLs |

- **Official needs an organisation.** On 2026-12-08, 29,434 remotes were first-party relative to
  their own domain in mcporigin's feed and 64 relative to an overlay organisation. N and H and R
  prove that whoever published the name runs the host and issues the token, which is worth
  showing, but calling 29,000 small services "official" would hide the 64 a member means. So the
  word is kept for an organisation the overlay lists with evidence, or af's own verification.
- `deprecated` downgrades Official, Verified official and Publisher's own domain to Operator not
  confirmed. It shows the `statusMessage`.
- Before the Agent has probed, R comes from mcporigin's observation of that version (decision 3),
  and the badge says so with its date. V is then unknown, so an entry in `verified.json` shows the
  tier it has without V. Only when the Registry's URL equals the pin exactly is it noted "af has
  verified this URL; the issuer is checked on adding"; otherwise no note is shown. Without an observation, the list shows "token issuer checked on adding" for
  entries that pass N and H, or O as far as it can be told without an issuer. A server that needs no OAuth has no issuer, and R does not apply.
  Only the URL decides where its requests go.
- No badge appears without the domain or organisation it is relative to.
- Every badge opens the facts behind it, each marked passed, failed or not checked yet. For example:
  "the publisher proved notion.com (Registry)", "mcp.notion.com is inside notion.com", "tokens come
  from mcp.notion.com, inside notion.com".
- Applied to the measured rows:
  - Notion, Linear, Atlassian, Figma, Stripe and Vercel are **Official**: the overlay lists each of
    them. Without the overlay they would be **Publisher's own domain**.
  - GitHub is **Official** only through O: its namespace is a GitHub account and its host is
    `githubcopilot.com`.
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
  verified / also the publisher's own domain / any not marked Warning". The default is open
  question 1, and is chosen before the member catalog (phase 3) ships. Tenant approved
  (decision 7) is admitted wherever Official is: from "official and verified" on. A Warning entry
  cannot be added from the catalog by a member at all.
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
  "not checked", and so are O and V. Unless Warning or Third party comes first, they are
  Operator not confirmed, or Tenant approved when the registry is curated.
- Its names are not the official Registry's: a name there that equals one in the official Registry
  proves nothing, and gets no N, O, V or mcporigin observation by matching it (decision 1).
- The admin may mark the registry "tenant-curated". Its entries then show a **Tenant approved**
  badge naming the registry, in place of Operator not confirmed only. That badge is never called
  "official". Warning and Third party still come first: a curated registry cannot hide a
  look-alike, a brand claim or an issuer on another domain.
- A tenant registry is fetched by the Control Plane with the same guard as the Registry. It is
  admin-only, and only remote entries are read (ADR 0031 decision 2).

### 8. The pins are watched, not trusted to stay right

mcporigin re-reads organisations' remotes daily as far as its limits allow, but a reading can be
late or absent (decision 3), and its issuer is redacted. af's snapshot script therefore checks the
pins in `verified.json` two ways and opens an issue when either fails. From the feed it compares
only the issuer's host, and reports a missing reading, or one more than three days old, as such,
never as a match. It also reads the Registry's latest version of each pinned name and compares its
remote's URL with the URL pin, so a move to another URL is reported. Separately it reads the pinned
URL itself, unauthenticated and under the same guard: for a pin with `issuer: null` it confirms a
2xx answer without a PRM, otherwise it reads the PRM and the issuer's metadata and compares the
full issuer. A failed or inconclusive read is reported as unknown, never as a match. It is not a
release gate: a vendor moving its issuer must not block af's release, and the sign-in check of decision 5 already guards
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
- **Copy the whole Registry into the Control Plane** (an hourly sync with `updated_since` and a
  store, as this ADR first decided). It would keep about 61,000 servers in every deployment's
  database, to offer a hundred first and search the rest, which the Registry's own `search` does.
  Only definitions made from the catalog need watching, and those are few.
- **Call every first-party remote "official".** 29,434 remotes were first-party relative to their
  own domain on 2026-12-08; the word would no longer pick out the services a member means (decision 4).
- **Use a popularity rank as evidence.** A rank can be bought or gamed, and a domain broker ranks
  in the top 1,000. Prominence only selects the featured entries (decisions 1 and 3).
- **Bind `io.github.*` namespaces through `<user>.github.io`, or by the user name in the host.**
  Measured by mcporigin on 2026-12-06: of 21,786 such remotes, `github.io` hosts are too few to
  matter, and the 1,704 hosts that contain the user name are on shared platforms where anyone picks
  the subdomain. The overlay's GitHub accounts are the one way such a remote binds (O).

## Open questions

1. The members' default: official and verified, or verified only, for a tenant that has not
   chosen.
2. Whether the tenant policy should also restrict the plain URL form, which today accepts any URL.
3. Whether search results that are Operator not confirmed are listed by default or behind a
   "show all" toggle. The `search=github` sample suggests most results would be such entries.
4. Who besides af's maintainers may approve an overlay change in mcporigin.

Settled since 2026-12-05: the L thresholds were calibrated in mcporigin against the full Registry
(31 failures, 21 of them false, became 14, 3 of them false and accepted; the ground truth is in its
repository). Its licence is Apache-2.0 for the code and CC0-1.0 for the data, the same as the
Registry's data, and it is hosted on Cloudflare Pages. Whether entries outside the featured list
are shown before a search is answered by decision 1: they are not.

## Consequences

- **mcporigin** (a separate repository, outside this one):
  - the feed's schema and the specification of the facts;
  - the overlay and its review rules;
  - the scheduled readings;
  - the publication at `mcporigin.dev`, including the shortlist.

  Built and live since 2026-12-06 (phase 1). It specifies the facts in prose and tests. af implements them again in Go and does not import
  mcporigin's code, so that af's verdict never depends on what that repository ships.
- **Control Plane:**
  - a `mcpcatalog` package: the pure judgement function, the pinned overlay and featured
    snapshots and `verified.json` with their loader;
  - the Registry client (search, `versions/latest`, one version) and the observation fetch, both
    with short caches;
  - the daily status check of definitions with a `catalog_ref`;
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
- **CI:** the snapshot script (overlay and featured) and the pin comparison (decisions 3 and 8).
- **Guide:**
  - member: what the badge means and what it does not;
  - admin: policy, tenant registries, distribution confirmations;
  - operate: the catalog's egress and how to turn it off.
- **Later:** the Workspace preset (ADR 0146 decision 3) becomes `verified.json` entries plus
  organisation Google. Its form stays, because it also takes the tenant's client.
- **Phases:**
  1. mcporigin's schema, the overlay's first organisations, and the daily readings (done:
     https://mcporigin.dev);
  2. af's judgement and snapshots, with the measured rows above and mcporigin's calibration set as
     table tests, and the Registry client;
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
- **mcporigin's publication of 2026-12-08T10:37:36Z** (schema 3, spec 0.13-draft): 60,873 servers
  and 62,348 remotes. Its `notable.json` held 29,434 remotes first-party relative to a domain and 64
  relative to an organisation. Its shortlist held 102 servers and 131 remotes (62 of them listed by
  25 organisations, 69 by prominence), with Tranco list `648YX`. The other figures quoted from
  mcporigin are in its `SPEC.md`, with the run they were measured on.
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
- **The name.** `mcporigin.dev` was free on 2026-12-05 and was registered for the project the same
  week. The repository and the site have been public since 2026-12-07.
