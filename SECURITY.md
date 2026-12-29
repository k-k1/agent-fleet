# Security Policy

Agent Fleet stores its members' credentials — sign-ins to the coding-agent CLIs,
git hosting tokens and provider keys, for example — and runs agents that execute arbitrary code
on their behalf. We publish the source so that operators can audit the encryption and
isolation themselves.

## Reporting a vulnerability

Please report suspected vulnerabilities **privately** — do not open a public
issue for anything exploitable.

- Preferred: GitHub → *Security* → *Report a vulnerability* (private advisory).
- Or email [security@agent-fleet.org](mailto:security@agent-fleet.org).

Include: the affected version or commit, the deployment target (`docker`, `native`,
`ecs`, `ecs-ec2` or `kubernetes`) and the agent kind when it matters, a reproduction or
PoC, and the impact you observed. We aim to acknowledge within a few business days.

When the fix ships, we are glad to credit you in the release notes. Tell us the name or
GitHub account to use, or that you would rather not be named.

## Deployment model (why cross-company blast radius is bounded)

The intended deployment is **one company = one self-hosted deployment**: each company
runs its own instance on its own infrastructure
([decisions/0001](docs/decisions/0001-self-host-vs-saas.md)). Companies are isolated
by *separate deployments*, not by in-process boundaries. On AWS a separate deployment
also needs a separate AWS account (see below).

Tenants inside one deployment are an organisational split, not a wall against the
operator or a compromised Control Plane: they share one Control Plane, one database
and one master key.

The threat model, and the controls that keep one member's workspace from another's on
each deployment target, are owned by
[docs/build/07-security.md](docs/build/07-security.md) (§7.1 and §7.2); what a
workspace is on each target is [guide/ref/deploy-targets.md](guide/ref/deploy-targets.md).

## Known residual risks (operators must understand these)

These are properties of the current architecture, documented so operators make an
informed choice — not undisclosed bugs.

### On every deployment target

- **A compromise of the Control Plane or the host breaks isolation within that
  deployment**, because the CP can reach every workspace in it
  ([07 §7.1](docs/build/07-security.md#71-threat-model-and-trust-boundary) says how).
  It does **not** reach other companies as long as each runs its own deployment —
  on AWS, in its own AWS account (see below).

- **`AF_MASTER_KEY` is the root of the credential encryption.** With the default
  local custodian, every per-workspace DEK is derived from it and wrapped by a tenant
  KEK that is derived from it too, and the tenant secrets in the database are sealed
  with that KEK ([07 §7.6](docs/build/07-security.md#76-secrets-and-envelope-encryption)).
  **Losing it = crypto-shred: the CP can no longer unwrap any DEK or open the tenant
  secrets in the database**, backups included. A member's encrypted store then stays
  readable only through a copy of its DEK that still exists, such as the one a running
  workspace holds. The agent CLIs' own sign-in state is not sealed by it and stays
  readable.
  On `ecs` / `ecs-ec2` the operator can switch the CP to the KMS custodian
  (`AF_KEY_CUSTODIAN=kms`, off by default). What the CP seals after the switch then
  depends on the KMS key instead, but a member's DEK is still derived from the master
  key unless `AF_WORKSPACE_DEK=random` gives that home a KMS-sealed key of its own, so
  the master key stays required on every target
  ([deploy-targets ¹⁴](guide/ref/deploy-targets.md#capability-differences)).
  Store it in a **separate vault** from the database and the homes, and back it up
  independently: neither `deploy/compose/backup.sh` nor the AWS templates copy it. On
  AWS it is the SSM SecureString `<SsmPrefix>/master-key` (`/af-cp` by default), and
  `deploy/aws/ecs/teardown.sh --purge-secrets` deletes it. **Left unset with the local
  custodian, the CP still starts, and members' stores are written in plaintext**
  (`secrets.json` instead of `secrets.enc`); outside `AUTH=dev` it logs a warning and
  shows super_admins a banner. With `AF_KEY_CUSTODIAN=kms` the CP refuses to start
  without it. See `guide/operate/secure/deployment-keys.md`.

- **Backups are sensitive.** Members' homes (with their store: `secrets.enc`, or the
  plaintext `secrets.json` when no master key is set), the agent CLIs' sign-in
  state, which is plaintext, and the CLIs' MCP config files, which hold the member's MCP
  header and environment values in plaintext (0600; the CLI has to read them, so
  shredding the workspace DEK does not remove them), are in the archive `deploy/compose/backup.sh` writes and,
  on AWS, in the file system's daily AWS Backup recovery points (`Persistence=retain`)
  and the `ecs-ec2` home-volume snapshots the CP takes when it hibernates or backs up a
  home. The database — wrapped DEKs, tenant secrets sealed by the custodian — is in
  that archive when it is the default SQLite file under `DATA_DIR` (a database moved
  elsewhere with `AF_DB` or `AF_DATABASE_URL` needs its own backup), on AWS in its
  automated backups and final snapshot (`Persistence=retain`), and on `kubernetes` in
  the backups of the Postgres the deployment provides. On `kubernetes` the homes are not
  backed up in this version, and the CP's own disk (`af-cp-data`, with the git token
  key) is backed up only once the operator gives it a snapshot schedule, again after
  every restore
  ([guide/operate/kubernetes/backup.md](guide/operate/kubernetes/backup.md#schedule-snapshots)).
  Protect where they are stored.

- **AWS confirm-before-use stops accidental use, not a session that sets out to get
  past it.** The approval of a gated profile (`POST /aws-confirm/{id}/approve`) is not
  signed as the member's, and a session can also run the AWS CLI directly. See
  [ADR 0126](docs/decisions/0126-aws-runs-in-the-mirror-and-confirm-before-use.md)
  decision 6 and [07 §7.5.1](docs/build/07-security.md#751-the-member-origin-mark).

- **Anything running in a Workspace can read that user's own secrets.** Agents,
  their shells and every process they start (build scripts, package install hooks,
  MCP servers) run as the same uid as the Workspace Agent. They can read the
  per-workspace DEK (`AF_SECRET_KEY`) and the CP↔Agent `AGENT_TOKEN` — from their
  own environment, the Agent's `/proc/<pid>/environ` and the tmux global
  environment — and can obtain plaintext git tokens through the credential helper.
  The boundary is the workspace: on the multi-user targets none of this reaches other
  users or the CP. What a leaked DEK adds is the ability to decrypt a copy of that
  user's `secrets.enc` taken later (backups, volume snapshots); the DEK is not
  rotated. Treat a prompt injection or a malicious dependency inside a session as able
  to exfiltrate that user's connected credentials. See
  [07 §7.2](docs/build/07-security.md#72-isolation-controls).

- **Workspace egress is fenced only where an option turns the fence on.** On `docker`
  by default, on `native`, `kubernetes` and on AWS with the default
  `EgressRoute=nat-gateway`, nothing forces a workspace's traffic through the egress
  proxy, so enforce does not constrain it and a workload can send data anywhere its
  network reaches ([#1181](https://github.com/k-k1/agent-fleet/issues/1181)). On
  `docker` with `AF_EGRESS_DOCKER_GATEWAY`, workspace networks have no route out and
  the proxy is the only exit; this has not yet run on a real Docker host
  ([#4373](https://github.com/k-k1/agent-fleet/issues/4373)), blocked direct
  connections are not recorded, nothing but HTTP(S) passes, and name lookups may
  still leave through Docker's resolver. On AWS (`ecs` /
  `ecs-ec2`) with `00-network`'s `EgressRoute=gateway`, the workspace route table's
  default route leads to the egress gateway: internet-bound HTTP (80) and HTTPS (443)
  leave through it, enforce applies there, and other internet-bound traffic, git
  over SSH included, is dropped. That route is a preview, verified on a test
  deployment only, and has limits: the decision is by the name the client sends (the
  HTTP Host, the TLS SNI), so an allowed name can carry traffic to any public address
  on port 443; DNS through the VPC resolver is allowed and not recorded; traffic
  inside the VPC (the CP, EFS) follows the security groups, not the gateway; and
  workspaces get an egress address of their own, a second one to allow-list next to
  the NAT gateway's
  ([Control outbound traffic](guide/operate/secure/egress.md),
  [Choose the egress route on AWS](guide/operate/choose.md#choose-the-egress-route-on-aws),
  [07 §7.8](docs/build/07-security.md#78-egress-control-)).

- **Without a preview domain, the path-form preview runs a workspace app on the Console
  origin.** `/preview/{port}/…` is the only preview form where no `AF_PREVIEW_DOMAIN` is
  configured (the `docker` default). The CP confines what it relays with
  `Content-Security-Policy: sandbox allow-scripts allow-forms allow-popups allow-downloads`
  (no `allow-same-origin`, so the page gets an opaque origin and cannot call the CP API
  with the member's cookies), strips `Set-Cookie`, `Service-Worker-Allowed` and
  `Clear-Site-Data` from those responses, and refuses a cross-origin WebSocket handshake.
  That is a mitigation, not a boundary: it depends on the browser honouring the sandbox,
  and it breaks apps that need a same-origin page (module scripts, cookies, storage).
  Set `AF_PREVIEW_DOMAIN`: the path form is then not served at all and redirects to the
  per-workspace subdomain ([07 §7.5.1](docs/build/07-security.md#751-the-member-origin-mark),
  [ADR 0062](docs/decisions/0062-preview-subdomain.md) decision 7).

### `docker` and `native`

- **`docker.sock` access = host access.** On `docker` the CP drives the host Docker
  daemon through the mounted `/var/run/docker.sock` (docker-out-of-docker), so anyone
  able to run the CP container or reach the socket can control the host. Restrict who can
  deploy and operate it.
  - Hardening option: front the socket with a filtering proxy
    (e.g. `tecnativa/docker-socket-proxy`) to narrow the Docker API surface.

- **Data-root name collisions stored before 0.27.0 are not repaired.** A tenant slug and
  a default-tenant member's key are sibling directories under `WS_DATA`, next to the
  CP's own entries. New names that would collide are refused, but a collision stored
  earlier stays as it is: the CP logs `data root name collision` at start-up, and only
  an administrator can move it
  ([Names a tenant slug cannot take](guide/operate/install.md#names-a-tenant-slug-cannot-take)). Check
  the start-up log after an upgrade.

- **`native` is single-user only, and the user is the operator.** There is no
  container: the workspace is a bubblewrap sandbox that shares the host's network, and
  the CP refuses any `AUTH` other than `dev`, which answers as `super_admin` without a
  credential. Code running in a session can therefore reach the CP on the host's
  loopback with the operator's rights. Run it only on a machine whose one user
  already owns it.

### `ecs` / `ecs-ec2` (AWS)

What follows is what the templates in `deploy/aws/ecs/cfn/` and the CP's AWS runtimes
declare.

- **The operator's AWS account is inside the trust boundary.** Each workspace's
  `AGENT_TOKEN` and DEK are SSM SecureStrings under `/af-ws/`, the CP's application
  secrets are under `<SsmPrefix>`, the database password is an RDS-managed Secrets
  Manager secret, and the homes and agent state are on the deployment's own
  storage. Encryption at rest is on with the account's default keys (the templates
  name no KMS key for it), so it protects the media, not the data from the account's
  own principals. The optional custodian KMS key (`CustodianKmsKey` in
  `10-data.yaml`, or a key of the operator's own) seals the CP's secrets, not the
  storage. Whoever administers the account can read every member's data.

- **EFS access points are required, but a member is not yet bound to their own.** The
  file system holding the Claude state and the kept dotfiles carries a file-system
  policy (`10-data.yaml`) that refuses a mount without TLS, without an access point, or
  outside a mount target; only the home task's dedicated role may mount the root, with IAM
  authorization. The policy is an allow-list, so it binds anonymous (workspace) mounts; an
  IAM principal of the same account whose own policy grants the EFS client actions is not
  stopped by it, which stays inside the account trust boundary above (no template role has
  such a grant). The policy cannot bind a member to their own access points: the task role
  is shared across memberships and EFS enforces no tag condition for NFS clients, so only a
  task role per membership could, and that was not adopted (the Control Plane would need
  `iam:CreateRole`, and the account's role quota would cap the number of members).
  - On `ecs-ec2` the binding is done by the network instead. The slot mounts the member's
    access points (`nosuid,nodev`) and the task bind-mounts them, so the task is not an NFS
    client. Set `EfsWorkspaceIngress=deny` on `10-data` once every workspace has restarted
    on such a release: the mount targets then admit only the slots and the home task, and
    no process in a workspace can open an NFS connection, whatever access point ID it
    knows. Until it is set, the workspace security group still reaches NFS. A connection
    a task already held stopped answering as soon as the rule was removed on the one
    deployment where this was measured; that is an observation, not something the
    security group promises, so restart the workspaces first rather than count on it
    either way. The access points carry no `PosixUser` on this target.
  - On `ecs` (Fargate) this limit stays: volumes mount through the task's own network
    interface, without IAM authorization, so a workspace task that learns another member's
    access point ID can mount it, and ECS exposes no mount options (`nosuid`) for EFS
    volumes. Use `ecs-ec2` where members must be kept apart at this level.

- **Give each deployment its own AWS account.** The CP task role (`CpTaskRole` in
  `20-platform.yaml`) is scoped to the account, not to one deployment: its ECS
  statements name `Resource: "*"` with no condition, and the workspace parameters are
  one prefix for the whole account. A compromised CP can therefore reach other
  deployments in the same account: their services and parameters. Its direct shell
  (`ssm:SendCommand`), its tag writes and its other EC2 writes (start, stop, terminate,
  attach, detach, snapshot, delete) are fenced to resources in its own pool, and it may
  pass only its own slot role
  ([#1182](https://github.com/k-k1/agent-fleet/issues/1182),
  [#1419](https://github.com/k-k1/agent-fleet/issues/1419),
  [#1423](https://github.com/k-k1/agent-fleet/issues/1423)). A launch may boot only from
  an Amazon-owned or public image or the slot AMIs its pool stack names, and is meant
  not to map a snapshot the account owns, so that another deployment's home snapshots
  cannot be booted and read ([#1522](https://github.com/k-k1/agent-fleet/issues/1522)).
  Three things stay open: snapshots shared in from other accounts can still be mapped;
  the snapshot fence is the negated form on `ec2:Owner`, so if AWS presented no owner
  for this account's snapshots it would be silently void; and an engine purchase's
  mapping override is fenced only if EC2 Fleet checks the caller's `RunInstances`.
  None of this has had its live check under the real role yet (the run is listed in
  [#1527](https://github.com/k-k1/agent-fleet/pull/1527)). Which statements there are,
  and what they reach, is in
  [07 §7.1](docs/build/07-security.md#71-threat-model-and-trust-boundary).

- **Members share the deployment's infrastructure.** All members' workspaces run in
  one VPC and one ECS cluster (on `ecs-ec2`, on a pool of slot instances that pass
  from one member to the next), and their data is in one database and one file system
  (on `ecs-ec2` each home is its own EBS volume; the file system keeps the agent
  state). What separates them is listed per target in
  [07 §7.2](docs/build/07-security.md#72-isolation-controls).

- **Workloads reach the internet from the CP's address.** Workspace tasks get no
  public IP; the private subnets send internet-bound traffic through one NAT gateway,
  which the CP uses too (a workspace's S3 too: the S3 gateway endpoint is on the CP's
  route table only, see ADR 0122; with `EgressRoute=gateway` workspaces leave through the
  egress gateway's own address instead). An outside
  service that trusts that address (a git host's IP allowlist, for example) trusts
  every member's workload, not just the CP.

- **Clean home does not remove all of a member's data.** It keeps the member's logins,
  connections and Claude state, which on `ecs` / `ecs-ec2` live on the file system,
  and the Kiro and opencode databases, which hold a login and the member's
  conversations in one file (an administrator's Clean home on `ecs-ec2` removes the
  conversations and keeps the logins, from the copies each start makes on the file
  system); **Destroy workspace** removes those, and its outcome is written to the audit
  log once the removal task has finished. On `ecs-ec2` Clean home also keeps the
  backup copies of the home; deleting those is a separate action in the member's
  detail. With `Persistence=retain`, the file system's AWS Backup recovery points stay
  until their retention ends ([deploy-targets
  ⁷–⁹](guide/ref/deploy-targets.md#capability-differences)). To remove a departing
  member's data, account for all three.

### `kubernetes` (preview)

- **The isolation holds only on a cluster that meets the preconditions.** A
  NetworkPolicy-enforcing CNI, application-layer encryption of Secrets, a private or
  authorised-network control-plane endpoint, the kubelet's read-only port off, and the
  rest of the list in
  [guide/operate/kubernetes/overview.md](guide/operate/kubernetes/overview.md#prerequisites). The CP cannot
  check any of them: a cluster that misses one runs, and is not isolated.

- **Pod creation in the workspace namespace is access to every member.** Each
  workspace's `AGENT_TOKEN`, DEK and minted tokens are in a Secret in that namespace, and
  a pod created there can mount any member's claim. Members must have no Kubernetes API
  access to it. A compromised CP reaches that namespace — every Secret, and pods it can
  create but not make privileged — and, through its read-only cluster role, nothing else
  ([07 §7.2](docs/build/07-security.md#72-isolation-controls)).

- **Node disk is shared.** A workspace's ephemeral-storage limit and its `/tmp` size
  limit are enforced by eviction after the fact, not as a quota at write time, so a
  workload that writes fast can fill a node's disk first and get its neighbours on that
  node evicted too. Keep disk headroom on the nodes and alert on disk pressure
  ([guide/operate/kubernetes/nodes.md](guide/operate/kubernetes/nodes.md#node-disk)).

## Supported versions

Only the latest release is supported. There are no maintenance branches: a fix ships
in the next release, which is cut from `main`
([CONTRIBUTING.md](CONTRIBUTING.md#commits--prs)), and earlier versions do not receive
backports. Please upgrade to the newest release before reporting.
