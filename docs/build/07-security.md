---
audience: "anyone touching authentication, crypto, isolation, audit or egress"
source_of_truth: "the code (this is the boundaries and the intent)"
---

# 07. Security — threat model, authentication, crypto, audit

English | [日本語](07-security.ja.md)

## 7.1 Threat model and trust boundary

Inside every workspace, a CLI agent **executes arbitrary code** — including with
permission prompts skipped. The boundaries are designed on the assumption that **a
user's session runs untrusted code**. What is protected is **other users' data, the CP
and host infrastructure, the secrets, and exfiltration**.

Skipping permission prompts has been **the default, but not a fixture, since 2026-08** —
a user can turn it off per kind and per session
([decisions/0056](../decisions/0056-tool-permission-choice.md); which kinds offer the
choice is [ref/agents](../../guide/ref/agents.md)). **The boundary design does not change
because of it**: only some kinds can turn it off, the mode can be changed back from
inside the TUI, and the CLI's own configuration path is not blocked. In other words,
**the permission prompt is a way to reduce accidents, not an isolation boundary. The
workspace boundary is still the only wall.**

```
low trust  ┌──────────────────────────────┐
           │ inside the workspace         │ ← arbitrary code execution is allowed here
           └──────────────┬───────────────┘
                          │ the isolation boundary
high trust ┌──────────────▼───────────────┐
           │ Control Plane / host / cloud │ ← must not be reachable from a workspace
           └──────────────────────────────┘
```

**The honest limit.** Within one deployment the CP holds the keys to every workspace,
so **if the CP or the host is compromised, the separation inside that deployment falls
at once**:

- On `docker` the CP holds the Docker socket, which is host-root equivalent.
- On `ecs` / `ecs-ec2` it holds a task role (`CpTaskRole` in
  `deploy/aws/ecs/cfn/20-platform.yaml`) that creates and deletes the workspace
  services, writes the SSM parameters under `/af-ws/` that carry every workspace's
  `AGENT_TOKEN` and DEK, attaches home volumes, runs shell commands on the slots over
  `ssm:SendCommand`, and (with the engines stack) buys GPU instances. `SendCommand` is
  limited to the `AWS-RunShellScript` document on instances tagged with this pool's
  `af-pool` and `af-role=slot` ([#1182](https://github.com/k-k1/agent-fleet/issues/1182)),
  and the role cannot move an existing instance into that set: its tag writes are
  fenced too (the `Ec2Tag*` statements). It may tag a resource at creation only through
  its own `RunInstances` / `CreateFleet` / `CreateVolume` / `CreateSnapshot` and only
  with this pool's `af-pool`; after creation only resources that already carry this
  pool's `af-pool`, never the `af-pool` key itself, and `af-role` only to `quarantined`
  (instances) or `golden` / `golden-rejected` (snapshots), never to `slot`; a case
  variant such as `AF-ROLE` counts as the key itself. So neither a CP bug nor a
  compromised CP can aim `ssm:SendCommand` at an instance it did not launch into its own
  pool: other SSM-managed boxes in the account, another deployment's slots and this
  deployment's engine boxes are never its target
  ([#1419](https://github.com/k-k1/agent-fleet/issues/1419)). Its other EC2 writes are
  fenced the same way ([#1423](https://github.com/k-k1/agent-fleet/issues/1423)): start,
  stop, terminate, attach, detach, resize and delete apply only to instances, volumes and
  snapshots that carry this pool's `af-pool`, and on both sides of a two-resource call,
  so it can neither detach a volume from someone else's instance nor attach a foreign
  volume to its own slot. What it creates must carry this pool's `af-pool`
  (`aws:RequestTag`), and the source of a copy must already be in the pool: it cannot
  snapshot a foreign volume or restore a foreign snapshot. `iam:PassRole` names only the
  slot role of its own `40-ec2-pool` stack. What a launch boots from is fenced as well
  ([#1522](https://github.com/k-k1/agent-fleet/issues/1522)): the image must be owned by
  Amazon (`ec2:Owner` = `amazon`), be public, or be one of the slot AMIs `40-ec2-pool` names,
  so no private image of this or another account can be booted unless it is that exact slot
  AMI. A block device mapping may not name a snapshot this account owns, so it cannot boot a
  slot from another deployment's hibernated home or backup, or from a private image made of
  one. `CreateFleet`, the engine boxes' purchase, carries the same image fence for an
  `ImageId` override. Three things stay open. A snapshot owned by another account and shared
  into this one may be mapped as an extra disk. The snapshot fence is the negated form
  (`StringNotEquals` on the account), chosen because whether IAM evaluates an AMI's own
  snapshot is undocumented and a positive form would then deny every launch; if AWS
  presented no owner for this account's snapshots, the fence would be silently void. And a
  `CreateFleet` mapping override is fenced only if the instant fleet authorizes its launch
  against the caller's `RunInstances` (ADR 0077's assumption): `CreateFleet` names no
  snapshot, and the created volume's `ec2:ParentSnapshot` is an ARN without an owner. The
  live run that settles these is listed in the pull request for #1522.
- On every target it unwraps the DEKs and injects them in plaintext (§7.6).

It does not spread between companies, because those are separate deployments — which is
the strength of the delivery model
([decisions/0001](../decisions/0001-self-host-vs-saas.md)). **On `ecs` / `ecs-ec2` that
holds only when each deployment has its own AWS account.** `CpTaskRole` is scoped to the
account, not to the deployment: `EcsDrive` and `EcsContainerInstances` name
`Resource: "*"` with no condition, and `SsmWorkspaceParams` covers `parameter/af-ws/*`,
one prefix for the whole account with no deployment in the path. A compromised CP can
therefore update or delete another deployment's services, and read or overwrite its
workspaces' `AGENT_TOKEN` and DEK. What it cannot do is retag that deployment's
instances, plant a resource in its pool, stop, terminate, attach, detach, snapshot or
delete its instances, volumes and snapshots (EC2 writes are bound to the writer's own
`af-pool`), or boot a slot from a snapshot of its homes (the `RunInstances` image and
snapshot fence above, pending its live check). The ECS and EFS tag writes are bounded to this cluster's services
and to the keys the CP writes, but EFS access points carry no `af-pool`, so that bound is
by key, not by deployment. Candidate mitigations: rootless Docker, a socket proxy, a
narrower CP role.

## 7.2 Isolation controls

What a workspace *is* on each target is [ref/deploy-targets](../../guide/ref/deploy-targets.md).
This table is what separates one member's workspace from another's, and from the CP.

| Concern | docker (the default) | ecs (Fargate) | ecs-ec2 (production) | kubernetes |
|---|---|---|---|---|
| Files between users | the member's home, bind-mounted from `<WS_DATA>/[<slug>/]<key>/home`. **No other user's home is mounted at all** | EFS access points per membership (`/home/<membership>`, `/claude-config/<membership>`) fixing the root directory; one uid/gid for everyone (`AF_ECS_POSIX_UID` / `_GID`). The file system's policy (`10-data.yaml`) refuses a mount without TLS, without an access point or outside a mount target, so the root is unreachable from a workspace; only the home task's role (IAM-authorized) mounts it. **The access point is still chosen by the client**: workspace volumes mount without IAM authorization and the task role is shared, so on `ecs` a task that knows another member's access point ID can mount it (a task role per membership was not adopted: [SECURITY.md](../../SECURITY.md)). On `ecs-ec2` the slot mounts the access points and the task binds them, so with `EfsWorkspaceIngress=deny` (`10-data`) no workspace task can open an NFS connection at all | the member's own EBS volume, attached to a slot that serves **one member at a time** ([decisions/0045](../decisions/0045-ec2-persistent-workspace.md) decision 8) and mounted by the CP over SSM. The Claude state and the kept dotfiles stay on EFS access points, under the same file-system policy and with the same limit | one pair of claims per workspace, referenced by that workspace's StatefulSet alone, `ReadWriteOncePod` where the storage driver supports it. Members have no Kubernetes API access to the workspace namespace: whoever can create pods there can mount any claim |
| Process and memory | one membership, one container: `--memory` (`WS_MEMORY`, default `1g`, overridable per workspace), `--cpus` when set | one task; Fargate shares no kernel between tasks | one task per slot, memory capped below the slot's size (`AF_ECS_EC2_HOST_RESERVE_MB`). `/tmp` is a tmpfs, because the slot's root volume outlives its previous member | one pod per workspace, with CPU, memory and ephemeral-storage requests and limits from the workspace sizing. `/tmp` is an `emptyDir` with a size limit. The ephemeral-storage limit is enforced by eviction after the fact, so node disk headroom and a disk-pressure alert do the rest |
| Network | a network per workspace (`af-net-…`), so containers cannot reach each other; the agent is published on the host's loopback only | `awsvpc`: each task has its own ENI in the workspace security group, which admits the agent port from the CP's security group only — never from another workspace — and assigns no public IP. Outbound is open, unless `EgressRoute=gateway` sends it through the egress gateway (§7.8) | the same as ecs. The slot's own security group has no ingress | NetworkPolicies, enforced only by a CNI that implements them: the agent port admits the CP's pods only; egress to cluster DNS, to the CP's workspace-only listener, and to the internet minus private, link-local and the cluster's own ranges. Outbound is open otherwise (§7.8) |
| Privileges | not privileged; runs as `dev`. **`SYS_ADMIN` is added to the bounding set** so Chromium's setuid sandbox can create namespaces; the image build fails if any other setuid/setgid binary remains, so `dev` itself holds no effective capability | no privileged mode, no added capabilities (Fargate cannot add `SYS_ADMIN`, so there is no browser: `BrowserUnavailable`) | not privileged; **`SYS_ADMIN` is added to the agent container's bounding set** (task definition `linuxParameters.capabilities`) for the same reason as docker, because the slot's Docker default seccomp profile otherwise refuses the namespaces and Chromium dies at startup; the image keeps `chrome-sandbox` the only setuid path. Two slot measures go with it (`cfn/40-ec2-pool.yaml` user data): `user.max_user_namespaces=0`, so `SYS_ADMIN` is reachable only through the setuid helper and no other process can create user namespaces (measured: `unshare -U` fails with ENOSPC, browser-smoke still passes), and the home volume mounted `nosuid,nodev`. `kernel.unprivileged_bpf_disabled` (1) and `kernel.perf_event_paranoid` (2) were measured already strict on AL2023 and are left alone. Slots are not patched in place: kernel fixes arrive by AMI refresh plus slot replacement, and both measures reach only slots launched after the template carries them | the `restricted` Pod Security Standard, enforced on the namespace by a label the CP cannot change: not privileged, non-root, no added capabilities, no host namespaces, no `hostPath` — Fargate's level, so no `SYS_ADMIN` for Chromium |
| Cloud identity | none | the task role `WsTaskRole` has **no policy at all**; `AGENT_TOKEN` and the DEK arrive through the task definition's `secrets` (SSM, read by the workspace execution role `WsExecRole`, which can read `/af-ws/*` and nothing under `/af-cp/*`; the Control Plane's own secrets are read by a separate `ExecRole`; during the migration release it can still read `/af-ws/*`, which is dropped afterwards). Both roles are shared by all workspaces, so one workspace's task definition could in principle name another's parameter: scoping per workspace is a follow-up | the same task role. The slot's instance role carries ECS registration, SSM management, image pull and logs only, plus an explicit Deny of `ssm:GetParameter*` on `/af-cp` and `/af-ws` (`AmazonSSMManagedInstanceCore` would otherwise allow reading every parameter) | none: no service account token is mounted, and no IAM grant names the namespace or its service account. On GKE every workspace pool serves the GKE metadata server and egress to `169.254.0.0/16` is denied. `AGENT_TOKEN`, the DEK and the minted tokens arrive in a per-workspace Secret through `envFrom`; Secrets are encrypted in etcd (Cloud KMS on GKE) |
| Sensitive state | the agent's plaintext state is moved to a second mount (`CLAUDE_CONFIG_DIR=/var/lib/af/claude`) **outside the file browser's reach**; the encrypted store stays in the home behind the agent's denylist (`fsDeny`) | the same — the image and the agent are common | the same | the same, on the second claim |

**On `kubernetes` the column holds only on a cluster that meets the preconditions**
(a NetworkPolicy-enforcing CNI, Secrets encryption, a private or authorised-network control
plane, the kubelet's read-only port off), which the CP cannot see
([guide/operate/kubernetes/overview.md](../../guide/operate/kubernetes/overview.md#prerequisites), [decisions/0106](../decisions/0106-kubernetes-runtime.md) decision 7).
A compromised CP there reaches the workspace namespace — every workspace's Secret, and pods it
can create but not make privileged — and, through its read-only cluster role, nothing else.

**`native` has none of this.** It runs the agent as sandboxed host processes with no
container boundary and no memory limit, so it is **single-user only**: the CP refuses to
start it under any `AUTH` other than `dev` (`AF_RUNTIME=native is single-user only`).

**The limit**: a shell inside the workspace runs as the same uid as the agent, so a
user's own bring-your-own tokens, `AF_SECRET_KEY` and `AGENT_TOKEN` cannot be made
invisible to that user's own sessions. That is not solvable in principle. Keeping them
out of the browser, encrypting them at rest and injecting them as environment variables
is judged good enough; what it means for code running in a session is stated in
[SECURITY.md](../../SECURITY.md).
For the same reason a route that must tell the member's Console from a session cannot rely on
anything the agent holds; it relies on a mark only the CP can make (§7.5.1).

### 7.2.1 Engines: reachability is the access control

The deployment's own model servers — llama.cpp, ComfyUI
([decisions/0071](../decisions/0071-self-hosted-inference-engines.md)) — are outside
every workspace. **A workspace reaches one only through the CP's gateway** —
`/engine/{key}/v1/*`, plus `GET /engine/{key}/props`, which the agent reads to learn
the context window the running engine started with (`internal/enginegw/gateway.go`):

- llama-server has mutating endpoints, and ComfyUI has no authentication at all, so
  **who can reach the port is the access control**. On AWS the engine security group
  (`EngineSg` in `60-engines.yaml`) admits the engine port from the CP's security group
  only; a workspace is not on the list. llama-server additionally gets an API key from
  SSM (`LlmApiKeySsmParam`), which the CP adds upstream — a second lock, and deliberately
  not fatal when it cannot be read (`readEngineAPIKey`).
- The gateway is exempt from the login gate and authenticates on its own. The workspace
  holds a per-membership issuing token (`AF_ENGINE_ISSUE_TOKEN`, `afei_…`) and exchanges
  it at `POST /internal/engine/token` for a token (`afe_…`, valid for 30 days) bound to
  the membership, one engine key and, when the caller names one, one session — an lcpp
  session or a terminal opencode session. Where the caller names none (opencode's shared
  Managed daemon, image generation, the boot-time probes) it covers the whole workspace.
  Every call re-checks that the membership is still live and that the tenant may use that
  engine.
- An engine on `docker` / `native` is one the operator already runs on the network
  ([decisions/0076](../decisions/0076-external-image-engine-on-lan.md)); a bearer for it
  comes from `AF_ENGINE_API_KEY_<KEY>`, and whether a workspace could reach it directly is
  the operator's network. A member's own llama.cpp connection is dialled by the workspace
  itself and never passes the gateway.
- **The CP buys the GPU instances itself** on `ecs-ec2`
  ([decisions/0077](../decisions/0077-engine-boxes-bought-by-cp.md)). That adds to the
  CP's role, and only through `CpIngestManagedPolicy` in `60-engines.yaml`:
  `ec2:CreateFleet` / `DescribeFleets` / `DeleteFleets`, `iam:PassRole` for the engine
  instance role, the service-linked roles for Spot and EC2 Fleet, and, for model ingest,
  `ecs:RunTask` on the ingest task definition plus writes to the Hugging Face and Civitai
  token secrets. The engine instance role carries ECS registration and SSM management;
  the engine task role reads the models bucket.

VOICEVOX is not behind this gateway: the Console asks the CP (`/api/tts/*`, behind the
normal login), and the CP calls the engine, whose security group admits the CP only.

### 7.2.2 Exporting a folder (`GET /api/fs/download-zip`)

The one file-browser route that reads an unbounded number of files for one request
([decisions/0111](../decisions/0111-folder-zip-download.md)). Its boundary, in the order an
attacker would try it:

- **Same reach as a file read, not wider.** The CP route is an explicit allowlist line behind the
  ordinary identity and tenant resolution (`withResolved`); the Agent route sits behind the same
  token as every other. A browse-relative path, or an absolute one under the scratch or staged-docs
  root, and nothing else; **a root itself is refused**.
- **No symlink is ever followed.** The start folder, every child folder and every file is opened
  with `openat2(RESOLVE_BENEATH|RESOLVE_NO_SYMLINKS)` relative to a root fd, *when it is used*, so
  a swap after the walk fails the open. A symlink in the start path is a 400; one inside the folder
  is left out and counted — and so is **any regular file with more than one name**
  (`st_nlink > 1`, at the walk and again on the open descriptor): a hard link to a denylisted
  file is not a symlink, so `NO_SYMLINKS` cannot see it. The `.codex/generated_images` single-image read exception is **not**
  carried over (`resolveZipRoot` is its own resolver).
- **The denylist (`fsDeny`) prunes before descending**, by browse-relative path, so exporting an
  ancestor never includes a denied tree. The temp archive lives under the agent state dir, which
  is itself denylisted.
- **Hostile names fail the export** (422) rather than being rewritten or dropped: invalid UTF-8,
  backslash, control characters, `.`/`..`/empty components, a drive prefix, duplicates.
- **Resource bound.** Files, folders, depth, entries looked at, name volume, bytes read (counted
  on the bytes actually read), bytes written, walk-and-build time and transfer time are all capped
  (the time limit is cooperative: a system call already stuck on a hung volume is not interrupted
  and holds the slot until it returns),
  one build runs at a time per workspace, and the temp file is unlinked at creation so a crash
  cannot leak it. The limits are in [guide/ref/limits](../../guide/ref/limits.md).
- **Not audited** (ordinary reads are not, `proxy.go`); whether a bulk export should be is open
  (decisions/0111, Status line).
- **The hard-link check is zip-only.** The ordinary file reads (`/fs/file`, `/fs/download`,
  `/fs/imagesize`, the thumbnail warm-up) refuse symlinks and non-regular files but do **not**
  refuse `st_nlink > 1`: hard links are routine in a working tree (package-manager stores, git
  objects), so refusing them would break normal viewing, and a link to a denied file takes same-uid
  code that could read that file directly anyway. The bulk export keeps the stricter rule because
  it is the one route that reads everything beneath a folder without a person naming each file.
- **Mutations refuse ancestors of denied entries.** Rename (both ends), delete, mkdir, new file and
  upload answer 403 for a denied entry, its descendants **and the folders that contain one**
  (`.config`, `.local`, `.local/share`, the browse root), judged on the spelled path and again on
  the path after symlink resolution (`fsWriteRefused`). Uploads and the image generator's
  `out_dir` additionally refuse a symlinked destination folder. Uploads are written through a
  directory fd opened with `RESOLVE_BENEATH|RESOLVE_NO_SYMLINKS`, and so are generated pictures and
  their sidecars: the folder is opened when the picture is stored, not trusted from the path
  judged when the job was queued.

## 7.3 L1 Console authentication — three modes

Selected by `AUTH`. All three sanitise the resolved email into the identity key
(lower-cased, each run of other characters becomes `-`, at most 40 characters).

| Mode | How | For |
|---|---|---|
| `oauth` | **The CP is itself an OIDC client** (§7.3.1). It owns `/login`, `/login/{slug}` and `/oauth2/{login,callback,logout,link}`, and on success issues a signed cookie (HMAC-SHA256 with `AF_COOKIE_SECRET`, HttpOnly, SameSite=Lax, Secure when the public URL is HTTPS, `AF_SESSION_TTL`, default 168 h). What the compose and AWS templates set | self-hosting. Assumes HTTPS at the edge |
| `proxy` | Trust an upstream gateway's email header (`AUTH_EMAIL_HEADER`, default `X-Forwarded-Email`). **A missing header is a 401 — there is no fallback.** The header is not stripped, so the CP must be reachable only through that gateway | an existing gate such as oauth2-proxy. **This is also the answer for a SAML IdP**: bridge it ([decisions/0043](../decisions/0043-login-idp.md)). The AWS template does not offer it |
| `dev` | A fixed user (`DEV_USER`, default `dev`), who is a deployment administrator | local development only. **There is no default**: an unset `AUTH` is refused outside `native`/`wsl` (which require `dev` and take it when unset), and `AUTH=dev` there needs `AF_ALLOW_INSECURE_DEV_AUTH=1`, logs a `WARNING` and lists `auth_dev` in `deployment_warnings` (`internal/auth/authmode.go`, `master_key_guard.go`). It is refused whenever `PUBLIC_BASE_URL` is https (#3485) |

**Provider connection callbacks.** The Jira and Bitbucket OAuth callbacks (`/api/oauth/{jira,bitbucket}/callback`)
sit behind the gate. Each flow records the starting identity and membership, and the callback
exchanges the code only when the session is that identity, the membership is still active and
its tenant's sign-in method and network rules admit the current session; the tokens go to that
membership's workspace. Anything else shows an error and stores nothing, so the member signs in
as themselves and connects again.

**The auth gate**, in `oauth` mode:

- It inspects every request and **always deletes any inbound identity header** before
  injecting the verified one — so an edge that passes headers through cannot be used to
  impersonate.
- The exempt paths are declared in one place (`exemptExact` / `exemptPrefix` in
  `routes.go` and beside each route group): the login routes, the health and readiness
  checks, the brand assets and the web manifest (a monitor or an unauthenticated page
  cannot sign in); the surfaces with their own authentication — `/mcp` (a bearer PAT),
  `/git/` (basic auth with a git token), `/engine/` (§7.2.1) and `/internal/` (a
  per-purpose bearer token each: egress, memos, schedules, MCP servers, docs, AWS
  profiles, git OAuth refresh, engine tokens); and the legacy redirect.
- Three allowlist mechanisms compose: emails (`AF_OAUTH_ALLOWED_EMAILS`), domains
  (`AF_OAUTH_ALLOWED_DOMAINS`), and **a file (`AF_OAUTH_ALLOWED_EMAILS_FILE`) re-read on
  every check — so adding someone needs no restart**. A per-provider list
  (`AF_OIDC_<ID>_ALLOWED_{EMAILS,DOMAINS}`) *replaces* the deployment-wide one for that
  provider.
- **The entry decision is a union along the email axis**
  ([decisions/0043](../decisions/0043-login-idp.md)):

  ```
  ( provider list | deployment list )  ∪  ( tenant auto-join domains | holds a membership )
  ```

  The second half comes from the database (cached for 30 seconds, dropped on every
  membership or tenant write), so **an invited person gets in without being in the
  environment allowlist** — which lets an invitation-driven deployment keep the roster in
  one place. **Everything empty still means deny-all (fail-closed).** The union is taken
  **only within the email axis**: a different kind of check, such as GitHub organisation
  membership, stays an AND — otherwise merely holding a membership would bypass it.
- **The check runs on every request, not only at login.** Removing someone from the
  list, or deactivating their membership, locks them out on their next request rather
  than at cookie expiry. The cookie is stateless, so **there is no individual
  revocation**; the only way to cut every session at once is to rotate the cookie
  secret.
- **The tenant gate is not in the auth gate.** The gate does not know the tenant —
  that is resolved later — so a tenant rule there would have no tenant to be about. The
  tenant check happens during resolution (`resolveFull` / `resolveMembership` compare the
  tenant's allowed providers with the session's), and a mismatch returns
  **`provider_required`**, which leads the Console back to sign-in rather than ending at a
  403.
- **The deployment-administrator list (`SUPER_ADMIN_EMAILS`) is read once at boot and is
  the only truth.** Role hints only ever upgrade, so **demotion happens in a sweep at
  start** (`DemoteSuperAdmins`; an identity with no email cannot be named and is left
  alone). It is deliberately not synchronised at login, because **someone who has left
  never logs in again**.

### 7.3.1 Login providers

Not Google-specific: **one generic OIDC client** carries Entra ID, Okta, Keycloak,
Auth0, Cognito and GitLab by configuration alone (`AF_OIDC_PROVIDERS` plus
`AF_OIDC_<ID>_*`). Google is one instance of the same implementation, and **its
environment variable names (`GOOGLE_OAUTH_*`) are unchanged**, so existing deployments
need no edit.

- The login screen shows one button per enabled provider.
- **There is still exactly one redirect URI** (`/oauth2/callback`). Which provider a
  callback belongs to travels in a signed state cookie and is **checked against the
  configured set before dispatching**. The session cookie carries the provider and
  subject, and the per-request check asks that provider.
- **Trust has no default** (`AF_OIDC_<ID>_TRUST`). Either the provider asserts that the
  email is verified (`email_verified`), or the issuer is pinned to a single tenant
  (`issuer`). **Entra ID does not emit a verified flag**, so it must use the issuer form.
  A provider that declares neither is disabled at boot.
- **A multi-tenant issuer (`common`, `organizations`, `consumers`) with no tenant
  restriction (`AF_OIDC_<ID>_ALLOWED_TIDS`) stops the boot.** Allowing it would put
  *everyone with a Microsoft account* at the door, and a personal account can change its
  email — which makes an email allowlist meaningless.
- **One misconfigured provider must not lock everybody out**: a provider missing
  configuration is disabled with a warning, and only **zero** working providers is
  fatal.
- **The id token's signature is not verified**, deliberately: this is the authorisation
  code flow with a client secret, and the token comes straight from the token endpoint
  over TLS. The tenant id is read from its payload. **If a front-channel path is ever
  added, JWKS verification becomes mandatory.** There is no JWT library dependency at
  all.
- **A tenant-defined provider's issuer is a tenant-side party**, so the CP does not trust
  where its discovery document points. The issuer must be `https` (the loopback `http`
  carve-out is for env-configured providers only). Every request to a tenant provider's
  issuer, discovery and token and userinfo alike, goes through a client that refuses
  non-public destinations at dial time (`egressallow.AddrRefused`: the gateway relay's wide set, private ranges included, which is
  wider than the forward proxy's loopback / link-local / unspecified in §7.8)
  and never follows a redirect. The authorization, token and userinfo endpoints must be
  `https` and on the issuer's registrable domain (public-suffix aware), with built-in
  exceptions for IdP families that split the two (Google's `googleapis.com`, Cognito's
  default `amazoncognito.com`, Microsoft's `graph.microsoft.com` for userinfo and its
  sovereign-cloud equivalents). An IdP whose endpoints live elsewhere, such as a Cognito pool
  behind its own domain, is admitted by the operator listing that domain in
  `AF_TENANT_IDP_ENDPOINT_DOMAINS` (CSV); the decision stays in deployment configuration
  rather than a tenant form, which needs no schema change. Anything else fails the sign-in
  and is logged. The save-time pairwise probe reads one discovery field and calls no endpoint,
  so it is not subject to the endpoint pin. A tenant row that
  predates the rules and fails them is not deleted or rewritten: it stays stored and
  approved, a non-https issuer hides its button with a logged warning, and an endpoint
  outside the issuer's site fails the sign-in with a logged reason; editing the row (or the
  IdP's discovery document) fixes it.
  Env-configured providers are unchanged.
- **A tenant row's claimed domains are shown against the deployment's own.** Besides the
  one-domain-one-tenant check among tenants, the approval views (the register, and the
  tenant's list when the caller is a super_admin) list each claimed domain that is also in
  `AF_OAUTH_ALLOWED_DOMAINS`, an `@domain` line of the allowlist file, an env provider's own
  domain list, or the domain of a `SUPER_ADMIN_EMAILS` address, and say which. It is a
  warning, not a refusal, and is recomputed on every read rather than stored (the
  deployment's lists change without the row changing): approval by a super_admin is the
  gate, and a deployment may legitimately let a subsidiary on a shared domain use its own
  IdP. The same overlap is written as a separate deployment-wide audit row (no tenant) at save and at approval, so only a super_admin reads it. A
  tenant administrator is not shown it, since it would reveal the deployment's login domains.
- **The authorization-code flow is bound to the browser that started it.** Each sign-in
  carries a PKCE verifier (RFC 7636, S256) and, for OIDC with the `openid` scope, a nonce,
  both kept in the signed state cookie; the authorize request sends `code_challenge` and
  `nonce`, the token request sends `code_verifier`, and the ID token's `nonce` is compared
  when it carries one (an IdP that does not echo it is not refused). A code that leaks to
  another browser therefore cannot be redeemed there. It applies to Google, env OIDC,
  GitHub and tenant-defined providers alike. An IdP that rejects `code_challenge` is opted
  out per provider with `AF_OIDC_<ID>_PKCE=off` (GitHub: `AF_GITHUB_PKCE=off`); tenant rows
  have no opt-out. A sign-in that was in flight when the CP was updated has a state cookie
  without a verifier and is sent back to the login page with the "session" error, like an
  expired one. The account-link flow is not covered.

**GitHub is a separate adapter** — it is not OIDC. Permission is **the AND of two
independent gates**:

1. **Organisation membership** (required, `AF_GITHUB_ALLOWED_ORGS`). If no organisations
   are configured the provider is disabled entirely — **this environment variable is
   what enables GitHub login**, because the thing granting access *is* the organisation
   membership. A client id alone enables nothing.
2. **An email allowlist** (`AF_GITHUB_ALLOWED_{EMAILS,DOMAINS}`), falling back to the
   deployment-wide one; with neither, the organisation is the allowlist. The
   database-derived terms above are added **to this gate only**. The email is taken as
   the account's **primary and verified** address, and the subject is the **numeric id**
   — a login name can be changed.

Re-checking every request would be an API call, so it is cached per subject
(`AF_GITHUB_MEMBERSHIP_TTL`, default 10 minutes), and if GitHub is unreachable **the last
positive result is honoured for a grace period** (`AF_GITHUB_MEMBERSHIP_GRACE`, default
one hour) and then refused.

**The access token is held only in process memory** — putting it in a cookie would
expose it to XSS. Therefore **a CP restart loses the evidence.** That person is still
an organisation member, so the answer is **"sign in again" (`reauth`, a 401 to the API),
not "forbidden"** — still fail-closed, but without telling them something untrue.

**Tenant-defined sign-in methods** (`tenant_idp`) let a subsidiary bring its own IdP —
OIDC, or a GitHub organisation. The decisive difference from an environment-configured
provider is **who activates it**, and that is what carries the whole safety argument:

- **A tenant administrator writes the row; only a deployment administrator can make it
  active.** Registering an IdP is the power to *declare who someone is*, and an identity
  is one per deployment keyed by email — so anyone who could activate their own IdP
  could mint a token claiming the IT department's address. **Pinning the issuer is not a
  defence, because the issuer would be the attacker.** Even without malice, registering
  a self-signup-enabled tenant in good faith opens the whole deployment.
- Before approval **there is no button, and the callback and session paths refuse it**.
  Changing the issuer, the client id, the trust mode, the kind or the linking claim — or
  *widening* the allowed domains, tenant ids or organisations — sends the row back for
  approval. A tenant administrator can suspend it or send it back to pending; every
  status change is audited (`tenant_idp.*`).
- **Provider ids are namespaced** (`t:<tenant-slug>:<name>`), so a tenant cannot create a
  row that shadows an environment-configured provider.
- **A deployment role cannot be obtained** through such a login, because the identity
  upsert never downgrades — if that were reachable, the role would survive deleting the
  rogue provider.
- **It does not attach to an existing identity by email match.** It may only claim an
  identity that has **never signed in** — an invitation placeholder — and an address
  with a login history is refused.
- **The only entry gate is the row's own allowed domains, which are mandatory**, with no
  fallback to the deployment list or another tenant's roster. One domain belongs to one
  tenant, and that is what bounds the addresses this issuer may speak for. A
  multi-tenant issuer also requires allowed tenant ids.
- **A session from it can only enter its own tenant.**
- The client secret is **sealed with the tenant key in the database** (the custodian of
  §7.6), never returned to the UI, and **a failure to decrypt is an explicit error rather
  than an empty value**. Because a secret now lives in the data directory, **the rule that
  the master key lives outside it matters more, not less** (§7.6).

Authorisation after sign-in is [05 §5.4](05-api.md): your own resources only, plus a
membership check; admin APIs are role-gated (a deployment administrator for the whole
deployment, a tenant administrator for their own tenant). Roles live at two levels, the
identity and the membership ([06 §6.2](06-data.md)).

### 7.3.2 Restricting where a tenant may connect from

The gate after "who": "from where", configured per tenant as `allowed_cidrs`
([decisions/0047](../decisions/0047-tenant-network-restriction.md)).

⚠️ **This is not a network defence.** The request reaches the CP and is refused **after**
the session is verified. It does nothing against pre-authentication vulnerabilities,
denial of service or scanning — those belong to the ingress rules (`AlbIngressCidr` on
AWS) and a WAF. What it protects against is **someone with valid credentials touching
data from a place they should not**.

- **The source address is decided by how many proxy hops you declare**
  (`AF_TRUSTED_PROXY_HOPS`, default 0; the AWS template sets 1). Zero means the socket's
  peer; N means **the Nth entry from the right** of the forwarded-for header. Anyone can
  prepend to that header, but a trusted hop **appends on the right** — so counting from
  the right cannot be spoofed. **Only an implementation that reads the leftmost value is
  dangerous.** It is read in exactly one place, the outermost middleware, for the same
  reason the auth gate deletes the identity header in exactly one place.
- **The surfaces a workspace calls are exempt** — `/mcp`, `/git/`, `/engine/` and
  `/internal/`. Their source is the user's own workspace, which says nothing about where
  the person is. Including them would block every call from your own workspace.
- **The rule also binds the places a session acts on a tenant without resolving a
  workspace** (#3450): PAT issuance (`POST /api/pat`), `tenantAdminFor`,
  `anyTenantAdminFor` and `IngestAdminFor` run the same provider and network checks as
  request resolution (`checkTenantAdminAccess`). super_admin is exempt, as it is from the
  network rule everywhere; `IngestAdminFor` is bound to the selected tenant (`X-AF-Tenant`)
  instead of scanning every membership for a grant. *Using* a PAT on `/mcp` stays exempt, as
  above; what bounds it is revocation (membership deactivation, an allowlist removal noticed
  on the token's next use) and the lifetime cap: the lower of `AF_PAT_MAX_DAYS` and the token's
  tenant's `pat_max_days` (#3465), re-applied from the token's creation on every use.
- **The workspace listener reads no forwarding header at all** (`AF_CP_INTERNAL_LISTEN`,
  [09 §9.3](09-deploy.md)). Its client is the connection's own address whatever the hop
  count says, and it removes the identity header and every forwarded-for/-host/-proto
  header before a handler runs — a workspace that connects to it can name neither a user
  nor a source address. It serves only the token-authenticated routes listed above. On
  `docker` it binds the docker0 gateway address, which every workspace on the host reaches and
  no LAN interface carries; a workspace gains nothing there that the public URL does not give
  it, since every route still asks for that membership's own token (a wildcard bind on
  `docker` is logged as a warning at start).
- **Escape hatches against locking yourself out**: a deployment administrator is exempt;
  a save that would shut out the editor's current address is refused
  (`would_lock_out`); and so is a save when the forwarded-for header arrives while no
  proxy hops are declared (`proxy_not_configured`) or the chain is shorter than declared
  (`client_ip_unknown`).

## 7.4 Keeping L2 separate

L2 — as whom the agent runs — is the user's own sign-in, and the CP takes no part in it
beyond showing the state and offering the flow ([08](08-integrations.md)). **Sharing
credentials across workspaces is forbidden by design**; the home separation is the
boundary. The one place a member's token passes through the CP is the git OAuth refresh
([decisions/0052](../decisions/0052-tenant-git-oauth.md)): the workspace posts its refresh
token to `/internal/git-oauth/{bitbucket,jira}/refresh`, and the CP adds the tenant's
OAuth app secret — which then never has to be copied into every member's store — and
returns the result without storing the token.

## 7.5 CP ↔ agent authentication

- A per-workspace token (`AGENT_TOKEN`) is minted when the workspace record is created
  and persisted ([06](06-data.md)). It reaches the agent as a 0600 env file for
  `docker run` (never on the command line), as an SSM SecureString through the task
  definition's `secrets` on `ecs` / `ecs-ec2`, and in the process environment on
  `native`. A container that exists without a record has its token adopted by inspection
  rather than being recreated.
- Every relay — REST, SSE, WebSocket, preview, and the CP's own calls to the agent — adds
  it as a bearer, and the agent's `RequireToken` verifies it on everything except
  `/healthz`, **in constant time**. With no token set the gate is open, for development
  only.
- This is defence in depth on top of the network separation (§7.2), and it protects the
  agent **from the network, not from its own workspace**: agent sessions hold the same
  token (the af MCP server needs it), so any route of the agent is callable by code
  running in a session. A feature that must start only on a person's press therefore
  binds the result to that press instead of relying on route authentication
  ([decisions/0102](../decisions/0102-aws-login-through-the-console.md)).

- The per-membership **bridge tokens** (memo, schedule, MCP, docs, engine issuing, git OAuth,
  AWS and GCP profiles, branch rules, and with `AF_PROVIDED_ROUTES=1` the route issuing token), the internal git token and the dev IdP client secret
  are credentials too. They reach the workspace the way `AGENT_TOKEN` does — never as a
  task-definition `environment` entry (old revisions are never deleted, and
  `DescribeTaskDefinition` and CloudTrail return `environment` verbatim): an SSM
  SecureString under `/af-ws/<workspace>/` through `secrets` on `ecs` / `ecs-ec2`, the 0600
  env file on docker, a Secret on kubernetes (`runtime/secret_env.go` lists the names).
  Each bridge token is an HMAC of a signing key, the membership id and the membership's
  **bridge epoch** (`membership.bridge_epoch`; epoch 0 is the key unchanged, so the upgrade
  invalidates nothing). Removal, re-activation and an administrator's rotation
  (`POST /api/admin/rotate-bridge-tokens`) advance the epoch, which is read live on every
  request, so a token minted earlier fails at once; the running container then holds dead
  tokens and the Console shows "restart required" until it is restarted. The signing keys
  derive from a root selected by `AF_TOKEN_SIGN_VERSION` (0, the default, is the master
  itself, as before; 1 and up are a domain-separated root, so token keys no longer share a
  derivation root with the credential keys and can be rotated without touching a stored
  credential). `af-cp advance-bridge-epochs --yes` advances every membership once. Operating
  it: [Rotate the bridge tokens](../../guide/operate/keys/bridge-tokens.md).

### 7.5.1 The member-origin mark

Where a route must accept only the member's own Console request, the CP marks it
([decisions/0113](../decisions/0113-member-origin-mark.md)). This chapter does not list the routes, because a
hand-kept list drifts. The source of truth is the code, in three places:

- the relay rows with `sign` in `control-plane/relays*.go`;
- the CP handlers that sign directly (`memberOriginSign` outside the relay path: work-item comment and merge,
  session handoff push);
- on the Agent, the routes registered behind `memberorigin.Require` in `workspace/agent/routes.go`, plus the
  conditional check on `POST /env/ui-prefs/edit` (`ui_prefs.go`), which asks for the mark only when a write turns
  a member-decision switch on. The Agent refuses `PUT /env/ui-prefs`.

`workspace/agent/internal/memberorigin/signed_routes.txt` is the one checked-in list both modules are tested
against (`TestSignedRoutesMatchRelayRows` in `control-plane`, `TestSignedRoutesMatchRequireRegistrations` in
`workspace/agent`; the modules cannot import each other, so each checks the same file). A route signed on one
side only fails one of the two tests. The exception is marked `refused` in the list: the CP signs the route for
older Agents, which still take it and ask for the mark, and this Agent answers 410 to every call.

**When a new route needs the mark**: when the action is the member's own decision and a session must not be
able to take it, because every session holds the same `AGENT_TOKEN` the relay uses. Typical cases are writes
to the member's memory, anything that publishes the member's work under their name, and switches that send
their conversations elsewhere. Add the relay row with `sign` (or sign in the handler), wrap the Agent route in
`memberorigin.Require`, and add the line to the list.

- **Asymmetric, because the Agent cannot keep a secret from its sessions** (same uid, §7.2). The CP signs
  with an Ed25519 key derived from the token-signing master; the Agent is started with the public keys only
  (`AF_MEMBER_ORIGIN_KEYS`, plus `AF_WORKSPACE_ID` / `AF_MEMBERSHIP_ID`). A session reading them can verify,
  not sign.
- **Signed fields**: method, Agent-side path, raw query, body SHA-256, workspace, membership, CP identity,
  `iat`, `exp` (60 s) and a nonce. The Agent refuses any mismatch, an expired or over-long mark, and a nonce
  it has seen (kept until `exp`, at most 4,096; full means refuse, never accept unrecorded). The cache is
  per process, so the Agent also refuses every mark issued before its start + 31 s (the accepted 30 s skew
  plus rounding): no replay across a restart whatever the CP's clock, at the price of member writes
  answering 503 for the first ~31 s after the Agent starts.
- **The CP drops any `X-AF-Member-Origin` the browser sent** on every relay (REST, SSE and the preview
  relay), signs only the listed routes, and only for the caller's own workspace. REST and SSE also drop every
  cookie and the gateway identity headers, so the member's login cookie never reaches the workspace.
- **Relayed request headers are an allow-list** (`control-plane/internal/relayhdr`), not a denylist: content
  negotiation, conditional and range headers, the WebSocket handshake, Fetch Metadata and Client Hints (`Sec-WebSocket-*`, `Sec-Fetch-*`, `Sec-CH-*`), `X-Forwarded-Host` /
  `-Proto` / `-Prefix`, and a few framework headers (`Next-*` and Next.js's `X-Nextjs-Request-Id` / `-Html-Request-Id`, `Hx-*`, `Turbo-*`, CSRF tokens) reach the Agent
  and a previewed app; anything else a front gateway adds (access-token, group and OIDC headers, for
  example) is dropped. The name (never the value) of each dropped header is logged once per process
  (`relay: dropped request header`), and `AF_RELAY_EXTRA_HEADERS` (comma-separated names, a trailing `*`
  for a prefix) adds names an app needs.
- **Cookies a previewed app receives.** The path form forwards none: the app's `Set-Cookie` is dropped there, so
  whatever arrives is the Console's or a front gateway's. A preview host forwards the app's own cookies, so there the
  login cookies are dropped by name (`sensitiveBrowserCookie`): the CP's, the default names of common gateways, and
  `AF_PREVIEW_GATEWAY_COOKIES`. A gateway with another name whose cookie covers the preview domain needs that setting.
- **No signing for another page.** Before signing, the CP requires `application/json`, `Sec-Fetch-Site:
  same-origin` when sent, and an `Origin` of the Console's own host when sent, so a same-site preview app
  cannot have the browser make a signed member write. Every signing handler that takes JSON runs this check itself
  (`memberOriginRequestCheck`), including `POST /api/session-handoff-offers` (its push-first step), so the
  guarantee does not depend on the global write gate or its exemptions. (The multipart upload route has its own variant: `multipart/form-data` plus the
  `X-AF-Console` custom header, which forces a preflight, and the same `Sec-Fetch-Site` / `Origin` checks.) An app in the path-form preview runs on the
  Console's origin and is not covered by this check; what limits it is below.
- **The path-form preview (`/preview/{port}/…`).** With `AF_PREVIEW_DOMAIN` set the CP does not serve it:
  a GET or HEAD is redirected (302) to `/preview-open-own`, the owner-only entry of the subdomain form (other methods get 405), so
  workspace content never answers on the Console origin (decisions/0062 decision 7, note of 2026-11-07). Without
  a domain it remains, and `relayPreview` confines the response (`sandboxPathFormResponse`): a second
  `Content-Security-Policy: sandbox allow-scripts allow-forms allow-popups allow-downloads` — no
  `allow-same-origin`, so the page has an opaque origin and cannot read the CP API with the member's cookies —
  and `Set-Cookie`, `Service-Worker-Allowed` and `Clear-Site-Data` are dropped. A WebSocket upgrade whose
  `Origin` is not the Console's host is refused with 403 before identity resolution or any workspace
  side effect (`gatePathForm`); the terminal and browser sockets run the same check first thing instead of
  after dialling the Agent. A sandboxed page sends `Origin: null`, so its own sockets are refused too.
  **Cost**: the page has no cookies or storage of its own, module scripts and `fetch` to its own origin go
  cross-origin without credentials — apps that need those (Vite, Next.js) should use a preview domain.
  Residual: `SECURITY.md` "Known residual risks".
- **Fails closed**: a workspace started without the keys (an older start, or `AF_MEMBER_ORIGIN_KEY_VERSION=0`)
  answers 503 on these routes; no mark, or only `AGENT_TOKEN` / `X-AF-Relay`, is 403.
- **Rotation**: a workspace starts with the current and the next key, so raising
  `AF_MEMBER_ORIGIN_KEY_VERSION` by one keeps workspaces started under the previous version working; a
  second raise before they restart does not.
- **Limits**:
  - **Knowingly unsigned member actions.** The claude and muse memory imports still record the member as author
    without the mark (#2014). The AWS confirm-before-use approval (`POST /aws-confirm/{id}/approve`) is not
    signed either: it stops accidental and unnoticed use, not a session that sets out to get past it
    ([decisions/0126](../decisions/0126-aws-runs-in-the-mirror-and-confirm-before-use.md) decision 6,
    `SECURITY.md` "Known residual risks").
  - **The mark protects routes, not files.** A session can write any file the Agent's uid can, so the
    store's files and other state files are not covered. `~/.config/agent-fleet/ui-prefs.json` is one: the
    mark on the routes that write it guards the routes, and a session that edits the file directly is not stopped
    by it. The switches they guard are Muse Code's contributor mode, the memory consolidator, the scheduled
    memory lint and the skill curator (`prefsNeedMark`); for them, the mark keeps a session from using the
    route, not from writing the file.
  - It is as strong as the CP's member authentication (nothing under `AUTH=dev`); a compromised CP is out of
    scope.

## 7.6 Secrets and envelope encryption

**The principle: secrets stay in the user's own area; the CP neither holds nor
interprets the plaintext of a member's credentials; nothing secret is logged.**

| Secret | Stored | Exposure |
|---|---|---|
| Git credentials and provider keys (GitHub, Bitbucket, Jira, opencode providers, …) | **the encrypted store** `~/.config/agent-fleet/secrets.enc` (AES-256-GCM, 0600) in the workspace home | that user only. Git reads it through the credential helper (`workspace-agent cred`), which decrypts on demand and writes to stdout; other keys are injected into the process that needs them. **No plaintext file is created** |
| A member's MCP server secrets (header and environment values) | the encrypted store, **and in plaintext (0600) in each agent CLI's own config file in the home** (`workspace/agent/internal/mcpreg/materialize*.go`), because the CLI has to read them | that user only. Those config files are in home backups and snapshots, and shredding the workspace DEK does not remove them. Secret storage for MCP is #1056 |
| The agent's own credentials file | the agent's config directory, outside the home and outside the browser's reach (§7.2) | that user only |
| System secrets — login client secrets, the master key (`AF_MASTER_KEY`), the cookie secret | environment files kept out of git; on AWS, SSM SecureStrings under `/af-cp/` (the database password is RDS's managed secret) | the CP only. **The master key is stored outside the data area and never included in a backup** — losing it is a crypto-shred |
| Tenant secrets — a tenant IdP's or git OAuth app's client secret, MCP server credentials | the database, sealed with the tenant key | the CP only; never returned to the UI |
| A signed-in GitHub user's access token | **process memory only** | the CP only; lost on restart, and that person is asked to sign in again |
| Personal access tokens | only a SHA-256 hash, in the database | shown in plaintext exactly once, at issue |

A tenant MCP server's header values stay with the destination they were entered for: when the
URL of a stored server moves to a different host or port, or from https down to plain http, a masked (`***`) value is refused with
`mcp_header_secret_reenter` instead of being filled in from the stored row (the Console blanks
those rows in the form), and the audit line of the edit records the old and the new URL. A
client secret is bound the same way to its issuer and client id.

⚠️ **Without `AF_MASTER_KEY` the store is plaintext.** No master key means no DEK, and the
agent then writes the same store as `secrets.json`, unencrypted. That is the intent under
`AUTH=dev` (which is itself opt-in outside native, above). Under any other `AUTH` the CP starts anyway but logs a `WARNING` at start-up and
lists `plaintext_secrets` in `deployment_warnings` on a super_admin's `GET /api/admin/tenants`,
which the Console shows as a banner in the Deployment settings (`master_key_guard.go`). It warns rather
than refuses so that a deployment already running without a key is not stopped by an upgrade:
setting the key later is not transparent. A running workspace keeps the environment it was
started with, so it has no `AF_SECRET_KEY` until it is stopped and started again (`Start` on a
running container only inspects it). After that restart the agent reads `secrets.enc` and never
migrates `secrets.json`, so members reconnect what they had stored — and the old
`secrets.json` stays in each home, and in every backup, until someone deletes it; treat those
credentials as exposed and rotate them.

**Envelope encryption with a custodian abstraction**
([decisions/0005](../decisions/0005-envelope-custodian.md)):

- A per-workspace DEK is wrapped by a per-tenant KEK and stored (`wrapped_dek`). The CP
  unwraps it when starting the workspace and injects it as `AF_SECRET_KEY`. **The agent
  is indifferent to the scheme.**
- The custodian is an interface (`KeyCustodian`). The default (`localCustodian`) derives
  the KEK from the master key; `kmsCustodian` (`AF_KEY_CUSTODIAN=kms`, AWS) seals each value
  with a fresh KMS data key, bound to the key ref by the encryption context, and fails closed
  when KMS does. The same custodian seals the tenant secrets above and the session handoff
  and share payloads. Values sealed before a switch to KMS are opened by the local custodian,
  chosen by their format, never by a KMS failure; `af-cp rewrap-keys` re-seals them under KMS
  in one pass (2026-10-10 addendum, [operate/keys/kms](../../guide/operate/keys/kms.md#re-seal-values-stored-before-the-switch)).
- ⚠️ **The honest limit**: with the local custodian the KEK derives from the master key, so
  the effective strength equals a single master key. With KMS, disabling the key shreds what
  was sealed after the switch — but the workspace DEK itself is still derived from the master
  key and the user key (so that stores written before envelope storage still open), so
  members' credential stores are not shredded by it. With `AF_WORKSPACE_DEK=random` a home gets
  a KMS-sealed key of its own, and a store that has moved to it no longer opens with the
  master-derived key; disabling the KMS key then stops the CP from unwrapping it, but copies
  already handed to the workspace and its runtime still open it, so a shred also needs those
  removed (🚧: nothing does that automatically, and homes not yet started stay derived). A
  home is confirmed from the Agent's report and then no longer receives the derived key. Vault is 📋
  ([decisions/0005](../decisions/0005-envelope-custodian.md), 2026-10-04 and 2026-10-10 addenda).

### 7.6.1 Keys derived from the master key

Policy: a **new** key derived from the master key is derived with HKDF-SHA256 (RFC 5869) from the master, with a label of its own (`af-<purpose>/v<N>`) as the `info` input, and is added to this list in the same change. Never reuse a key across purposes and never use the master digest itself as a key. The HMAC derivations below predate the policy and stay as they are, because changing one invalidates what it protects. `AF_COOKIE_SECRET` is a separate secret; its per-purpose cookie keys are described in `oauth.go` (`cookiePurpose`).

| Label | Key for |
|---|---|
| `af-kek:<keyRef>` | per-tenant KEK of the local custodian (`custodian.go`) |
| `<userKey>` (no label) | legacy per-member DEK (`dek.go`, `legacyDEK`) |
| `af-token-signing-root/v<N>` | token signing root at `AF_TOKEN_SIGN_VERSION` >= 1 (`bridge_epoch.go`); the master itself at version 0 |
| `af-git-token-sign/v1` | git HTTP token (`git_http.go`) |
| `af-git-oauth-token-sign/v1` | Git OAuth bridge token (`git_oauth_bridge.go`) |
| `af-memo-token-sign/v1` | memo token (`internal/memosrv/bridge.go`) |
| `af-schedule-token-sign/v1` | schedule token (`internal/schedsrv/bridge.go`) |
| `af-mcp-token-sign/v1` | MCP token (`internal/mcpsrv/mcp_server_bridge.go`) |
| `af-docs-token-sign/v1` | docs token (`docs_bridge.go`) |
| `af-engine-token-sign/v1` | engine token (`engine_token.go`) |
| `af-aws-profiles-token-sign/v1` | AWS profiles token (`aws_profiles_bridge.go`) |
| `af-gcp-profiles-token-sign/v1` | GCP profiles token (`gcp_profiles_bridge.go`) |
| `af-branch-rules-token-sign/v1` | branch rules token (`tenant_branch_rules.go`) |
| `af-member-origin-sign/v<N>` | member-origin Ed25519 seed (`member_origin.go`) |

## 7.7 Audit

- The store is the audit log (`audit_log`, [06](06-data.md)), with an actor kind of
  user, admin, MCP or system — and `claude` for the opt-in import of Claude's own tool
  calls from its transcripts (`AF_CLAUDE_AUDIT_INTERVAL`, off by default).
  For a `Bash` call the target is only the program name (plus a plain subcommand such as
  `go test`), never its arguments, because command lines carry credentials.
  `AF_CLAUDE_AUDIT_BASH_FULL=1` records the first line of the command instead, with
  secret-looking values (`NAME=value`, `Authorization` / `Bearer`, `--token` / `--password`
  style flags, URL passwords, known token prefixes) replaced by `***`. The masking is best
  effort; leave the setting off unless the full line is needed.
- **Only mutating and destructive operations are recorded**, with one read as the
  exception: `GET /api/agents/memory/export`, the one path that carries a member's
  memory out of the environment (the target is the format). **The raw terminal stream is
  never stored** — it would capture secrets. The proxy layer takes the target from the
  URL, except `PUT /api/fs/file`, whose target is the path from the validated JSON body;
  **file contents are never recorded**.
- Written from the CP's proxy layer, the admin and tenant APIs, and the MCP write tools
  (which record the token's id, with **the role resolved live at call time**).
- **Irreversible admin actions record the request first** (`store.BeginIrreversible`):
  clean home, home-backup deletion, workspace destroy, membership remove and delete, tenant
  delete, membership role change (`membership.role`, with `from=<old> to=<new>`),
  pool-slot terminate, engine-model purge, tenant sign-in method (IdP) delete and
  internal-git repository delete and rename write `<action>.requested` before acting
  and **refuse with `503 audit_unavailable` when that write fails**, then `<action>` with the
  outcome and the answered status. A failed outcome write is logged, not returned: the action
  has happened and the request row still names who asked. Every other audit write stays
  best-effort after the fact.
- Admin writes recorded after the fact include `tenant.create`, `member.limits`,
  `tenant.slot_class` and `workspace.stop`. A PAT revocation is `pat.revoke` under the
  tenant of the token's membership (the tenant `pat.create` used), so that tenant's
  administrators see it. When an identity may no longer sign in, the automatic revocation
  writes one row per revoked PAT (`pat.revoke`) or MCP OAuth grant (`mcp.oauth.grant`) with
  actor kind `system` and the reason as detail, in the same transaction as the revocation.
  `TestAdminWriteRoutesAreClassified` reads the route registrations from the syntax tree and fails
  for an admin write route whose handler reaches no audit call carrying its action, unless it
  has a commented exemption.
- Read through `GET /api/admin/audit` and the Console, scoped by tenant and role.

## 7.8 Egress control 🚧

Implemented:

- **A forward proxy**, run as a subcommand of the same binary (`egress-proxy`,
  `AF_EGRESS_LISTEN`, default `:3128`). It decides by the host name of the CONNECT or
  HTTP request and **does not decrypt TLS**. It refuses internal destinations in every
  mode, including log-only. The check is a `net.Dialer.Control` hook on the dial itself (the
  CONNECT path and a dedicated plain-HTTP transport share it), so it judges the address
  that is actually connected, not a separate lookup of the name. The refused ranges are
  loopback (the proxy host itself), link-local (the cloud metadata address included) and
  unspecified, with an IPv4-mapped IPv6 address judged as the IPv4 address it names
  (`egressallow.ProxyAddrRefused`). Private ranges (RFC 1918, unique-local) are deliberately
  not refused: workspaces reach internal Git, MCP and cluster services through the proxy.
  The AWS gateway relay refuses the wider set (`egressallow.AddrRefused`: private, shared
  address space and the other non-public ranges), and so do tenant-defined OIDC issuers (§7.3.1).
- Events go to the CP (`POST /internal/egress`, `AF_EGRESS_TOKEN`) and are aggregated
  daily (`egress_daily`); the policy is served back from `GET /internal/egress/policy`.
  Reporting is at-least-once: the proxy flushes every 10 s (10 s request timeout, fixed
  interval, no backoff) and keeps a batch until the CP answers 2xx, sending it in chunks
  under the CP's 1 MiB body limit. A retry after a timeout or a half-recorded batch counts
  rows twice, so counts are approximate. While the CP is unreachable the proxy holds at most
  5000 distinct host/verdict buckets; the overflow is reported as `dropped` and audited as
  `egress.dropped`. Pending counts live in memory and are lost when the proxy restarts.
- **The allowlist is versioned** (`egress_allowlist`: active / proposed / retired) with a
  deployment-wide mode (`egress_mode`). **An AI may only propose; a human approves** —
  nothing is applied automatically. The served policy (`GET /internal/egress/policy`) also
  always carries the CP's own hosts, those of `PUBLIC_BASE_URL` and `AF_CP_INTERNAL_URL`
  (`egresssrv.CPHosts`), as exact hosts outside that table: a workspace reaches the public base
  through the egress path (on the AWS gateway its 443 is intercepted whatever `NO_PROXY` says),
  so no allowlist edit may cut it off from its CP (#2742). The Admin list shows them as built-in.
  The entry is a whole host (any port or path), it lifts none of the gateway's port and
  internal-address refusals, and a URL whose host is not one exact name, or is an IPv6 literal
  (#2754), is not admitted and is logged at start.
- **Enforce blocks at the proxy**: outside the allowlist the answer is a 403.
- `AF_EGRESS_PROXY_ADDR` injects the proxy variables (`http_proxy`, `https_proxy`,
  `no_proxy`, and their upper-case forms) into every workspace, on every target. `docker`,
  `native` and Kubernetes pass the whole deployment env on; `ecs` and `ecs-ec2` take only
  these variables (the ones generated from `AF_EGRESS_PROXY_ADDR`, never a same-named `WS_ENV` entry), because they deliberately do not pass `WS_ENV` (it may hold a
  credential and a task definition's plain environment is readable). Where
  `AF_CP_INTERNAL_URL` is set, its host joins `NO_PROXY` on docker, Kubernetes, ecs and ecs-ec2, and
  ecs / ecs-ec2 add the task and instance metadata addresses (`169.254.170.2`,
  `169.254.169.254`) too, since the proxy refuses link-local destinations. A per-start
  variable of the same name wins over the deployment-wide one.

**A fence exists on AWS and on docker, each behind an option.** With `00-network`'s
`EgressRoute=gateway` ([ADR 0122](../decisions/0122-egress-gateway.md)), the workspace
route table's default route leads to an egress gateway (Squid, with nftables for what
Squid does not see): internet-bound TCP 80 and 443 go through Squid, so a workspace
has no other way to the internet and **enforce constrains it**. It is a preview,
verified on a test deployment only, and its limits are part of the design: enforce
decides on the HTTP Host or the TLS SNI, so an allowed name reaches any public
address on 443; DNS to the VPC resolver passes unrecorded; other internet-bound
traffic, git over SSH and direct DNS elsewhere included, is dropped; traffic inside
the VPC (the CP, EFS on 2049) follows the security groups and never passes the
gateway; and workspaces leave from the gateway's own address, not the NAT gateway's (the guide page
[Control outbound traffic with a gateway](../../guide/operate/aws-ecs/egress-gateway.md)).

On `docker`, `AF_EGRESS_DOCKER_GATEWAY` names the egress proxy's container (the compose
`egress` profile). Each per-user network is then created `--internal`, the CP attaches that
container to it, and the proxy is the workspace's only way out: a process that ignores the
proxy variables connects to nothing, non-HTTP traffic included, and such an attempt is not
recorded. What the proxy lets through is still the mode, and DNS is not claimed closed:
docker's embedded resolver may forward a lookup outward, depending on the engine version. The CP reaches the Agent by the container's address instead of a published port,
the Agent reaches the CP through the proxy (the `NO_PROXY` entry for `AF_CP_INTERNAL_URL`
is not added), and the proxy runs with `AF_EGRESS_REFUSE_ATTACHED=1`, refusing destinations
on the networks it is attached to so that it never joins two workspaces. It is off by
default and **has not run on a real Docker host** ([#4373](https://github.com/k-k1/agent-fleet/issues/4373);
[ADR 0122](../decisions/0122-egress-gateway.md), addendum of 2026-11-17).

Everywhere else the fence is missing: there is no internal-only network on `docker`,
`native` shares the host's network, Kubernetes' NetworkPolicy admits the internet, and
AWS's default `EgressRoute=nat-gateway` sends workspaces straight to the NAT gateway. A process that ignores the proxy
variables goes straight out, so **enforce does not constrain a workspace there**.
The staged rollout stays the design — observe in log-only mode, harden the allowlist
from what you measured, and only then switch to enforce.

## 7.9 Risks and open work

1. **Skipping permission prompts by default** — the workspace boundary is the only wall,
   so §7.2 must hold. A user can turn it off
   ([decisions/0056](../decisions/0056-tool-permission-choice.md)), but that is not a
   substitute for isolation (§7.1).
2. **Compromise of the CP or host collapses one deployment at once** (§7.1). The
   mitigation is that it does not spread between companies — on AWS, only across
   separate AWS accounts. The CP's AWS role can still be narrowed ([#1182](https://github.com/k-k1/agent-fleet/issues/1182)).
3. **Revoking and rotating long-lived agent credentials** — the framework is there, but
   real revocation of the workspace DEK waits for random DEKs (§7.6).
4. **Supply chain** — provenance and regular updates for what is baked into the
   workspace image ([04](04-agent.md)).
5. **Egress enforcement constrains workspaces only on AWS with `EgressRoute=gateway`**
   (a preview) and on docker with `AF_EGRESS_DOCKER_GATEWAY` (not yet run on a real host,
   [#4373](https://github.com/k-k1/agent-fleet/issues/4373)) — elsewhere the proxy blocks, but
   no network fence routes a workspace through it (§7.8, [#1181](https://github.com/k-k1/agent-fleet/issues/1181)).
6. The outward-facing threat model and the vulnerability reporting channel are
   [SECURITY.md](../../SECURITY.md).

## 7.10 Security assessment

The map a security assessment starts from. It names where to look, not what was found.

**Trust boundaries to walk**

- Browser → CP: §7.3, §7.3.1, §7.3.2.
- CP routes exempt from the session gate (§7.3): intentionally public ones (login, health
  checks, public assets) are exceptions; every other exempt route must have an
  authentication that fits its purpose.
- CP → Agent, and the reverse: §7.5, §7.5.1.
- Code running in a workspace → Agent and CP: §7.1, §7.4, §7.5 (the Agent token does not
  defend against code in the same workspace).
- Workspace ↔ workspace and tenant ↔ tenant: §7.2. The engine boundary is §7.2.1.
- Previews ↔ Console: §7.5.1 (same-origin path-form preview), §7.2.
- CP → cloud: §7.1, §7.6.

**Attacker positions**

1. Unauthenticated.
2. Member of another tenant.
3. Ordinary member of the same tenant.
4. Code running inside a workspace (prompt injection, a malicious dependency). Reading
   the member's own secrets is a known property (§7.1), so what matters is reaching
   beyond it: other members, the CP, the deployment.
5. External services: IdP, git host, MCP server, webhook sender.

**Lanes**

One lane each for:

- CP authorization;
- login and federation;
- Agent and CP ↔ Agent;
- sinks (SQL, commands, paths, URLs);
- secrets, crypto and logs;
- Console;
- dependencies (`govulncheck`, `npm audit`).

Add one lane per deployment target, reading that target's runtime code and its IaC
together. Finish with a cross-lane "chains" pass that combines low-severity findings and
checks the boundary assumptions each lane relied on.

**Known residual risks** are not reported again as new findings, but each is checked
against the code: if the code is weaker than the text says, that is a finding. The
sources are [SECURITY.md](../../SECURITY.md) ("Known residual risks"), §7.1, §7.2, §7.5
and §7.9.

**Record.** 2026-11: static review, scope all components, deployment target `ecs-ec2`
examined in depth. Follow-ups: #3445–#3453.
