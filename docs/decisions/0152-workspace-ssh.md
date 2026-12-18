# 0152. Workspace SSH through the Control Plane

English | [日本語](0152-workspace-ssh.ja.md)

- Status: **proposed** (2026-12-12). The decision under review is whether to build a gated preview. The design is based on documentation and code inspection at `c5c7abbcf`.
- Follow-ups: #6183
- Related: [0113](0113-member-origin-mark.md) (member authority at the Agent), [0122](0122-egress-gateway.md) (outbound network policy), [#4275](https://github.com/k-k1/agent-fleet/issues/4275) (operate Agent Fleet sessions from ACP clients).

## Context

Claude Code Desktop can install and run a helper and Claude Code over SSH. Codex discovers explicit OpenSSH host aliases and starts its app-server using the remote login shell. These clients can use the Workspace's checked-out files, dependencies, and compute, including changes that exist only in a working copy. The client owns the conversation it starts. Agent Fleet's Managed Codex supervisor owns a separate runtime and does not register those external conversations. MCP and [#4275](https://github.com/k-k1/agent-fleet/issues/4275) address operating Agent Fleet sessions. [Claude Code Desktop](https://code.claude.com/docs/en/desktop#ssh-sessions) · [Codex remote connections](https://learn.chatgpt.com/docs/remote-connections) · [Agent Fleet's session model](../build/04-agent.md#42-the-session-model)

The Control Plane already resolves membership and relays authenticated requests to a Workspace Agent. Preview is a reverse proxy for HTTP applications. SSH requires a new stream and a decision about the authority it carries. [Agent Fleet's architecture](../build/01-architecture.md#13-three-processes-docker-is-the-default)

## Proposed preview

Use an explicit OpenSSH host alias on the developer's device. Its `ProxyCommand` runs a local helper that signs in through Agent Fleet and opens an authenticated HTTPS WebSocket stream. The Control Plane resolves the member's own running Workspace. The Workspace Agent connects the stream to a fixed, private SSH endpoint there. The feature starts disabled and requires deployment enablement and tenant opt-in. The initial candidates are Docker and `ecs-ec2`. [Claude's proxy support](https://code.claude.com/docs/en/desktop#use-variables-from-your-shell-in-a-proxycommand) · [Coder's SSH configuration](https://coder.com/docs/reference/cli/config-ssh/)

- **Identity.** Give the helper a dedicated, short-lived grant scoped to deployment, membership and Workspace. Reauthorize each new stream and bind it to the running Workspace incarnation. Keep SSH host verification enabled and bind the verified identity to the logical Workspace. Define key rotation and Workspace replacement together. The local helper consumes the client grant. The SSH endpoint authenticates the client and starts the remote process with an unprivileged identity and an explicit environment for the client runtime.
- **Revocation.** Tenant disablement, membership removal, grant revocation and Workspace stop close affected streams and refuse new ones. Verify this across Control Plane replicas. Existing streams have a bounded lifetime if a replica cannot check authorization. Detached client helpers and their child processes need an independent lifecycle. Before admitting real work, the operator must be able to find and stop that process group without terminating unrelated Agent Fleet sessions. Workspace force-stop takes precedence over the preview and its leases.
- **Authority.** Interactive shell, non-interactive exec and the SFTP subsystem are required for initial acceptance. Claude Code Desktop requires SFTP to connect. Allow only SSH channels required by the clients that pass the preview. Start with SSH agent forwarding, X11 and generic TCP forwarding disabled. Evaluate any required Unix socket forwarding on its own. SFTP and command output already permit data transfer back to the device. The activation policy must account for this transfer independently of Workspace outbound network rules. [Claude Code Desktop requirements](https://code.claude.com/docs/en/desktop#ssh-sessions) · [OpenSSH server settings](https://man.openbsd.org/sshd_config) · [Agent Fleet outbound controls](../../guide/operate/secure/egress.md)
- **Runtime ownership.** Use a dedicated working copy per external writing session and a dedicated state directory for each client's runtime. A directory setting prevents state collisions. Effective access to AF credentials, sockets and other working copies depends on OS isolation. Allow the ordinary Workspace UID in the compatibility fixture, which uses synthetic content and only test accounts. Before a member pilot, isolate the external process from AF-managed credentials, control sockets and session state at the OS level. If sharing a linked worktree would require exposing its parent Git metadata or AF credentials beyond that boundary, use a dedicated clone for the pilot.
- **Lifetime and visibility.** Connect only to an already running Workspace. A bounded, visible lease can hold the Workspace during preview use. Idle desktop connections, keepalives and reconnect loops cannot renew it indefinitely. Record open, deny, revoke and close events with the member, Workspace and outcome in the audit log. Keep credentials and stream payloads outside the log. The Console should identify the hold as external access. [Current idle-stop rules](../../guide/admin/resources/idle-stop.md)

## Client support scope

- **Initial acceptance on Windows.** Use OpenSSH `ssh` and `sftp` as the protocol reference, VS Code Remote - SSH as the first editor, and Claude Code Desktop and Codex Desktop as the agent clients. Try VS Code's Unix socket mode first. Check login, a usable interactive terminal, command exit status and SFTP with OpenSSH. Check opening, editing and testing the intended project, then reconnecting, with each desktop app. [VS Code socket mode](https://code.visualstudio.com/docs/remote/troubleshooting#improving-security-on-multi-user-servers)
- **JetBrains Remote Development.** Test IntelliJ IDEA as the representative IDE after the first group. Verify access through the AF helper, forwarding limited to the intended IDE backend, and the backend's resource use and lifetime. Keep IntelliJ IDEA out of the initial acceptance gate and make explicit support conditional on those checks. [Connect from IntelliJ IDEA](https://www.jetbrains.com/help/idea/remote-development-starting-page.html) · [Gateway forwarding requirements](https://support.jetbrains.com/hc/en-us/articles/40159420798482-How-to-debug-port-forwarding-related-connection-issues-with-Gateway-remote-development)
- **Other clients.** Check published specifications for the helper transport, SSH host-key verification and authentication, and the channels required by the intended workflow. Record any missing prerequisite and reserve tested support claims for the named clients that complete acceptance. Apply this to the other JetBrains IDEs, Eclipse, Obsidian workflows and additional agent apps. File editing over SFTP, using a local copy of a folder, and starting a remote IDE backend have different requirements.

PuTTY's **Local** proxy and RLogin's **Proxy Command** can launch the same local helper through their own settings. RLogin merges stderr into the transport pipe, so the helper must keep diagnostics off that pipe. Tera Term can open a standard SSH connection to a local TCP port when an authorized, Workspace-specific bridge is available on the device. The standard-input/output helper alone does not provide that port. A loopback listener is optional and outside initial acceptance. Any such listener must use the same AF admission and revocation and preserve verification of the Workspace host key. These are compatibility paths identified from specifications and source, with no product-specific live acceptance for these three clients. [PuTTY proxy options](https://the.earth.li/~sgtatham/putty/0.85/htmldoc/Chapter4.html#config-proxy-type) · [RLogin proxy history](https://kmiya-culti.github.io/RLogin/history.html) · [RLogin pipe handling](https://github.com/kmiya-culti/RLogin/blob/85f9ec25f6f408157bc45a6b53ab7a6a2f4b4097/RLogin/PipeSock.cpp#L199-L206) · [Tera Term connection settings](https://teratermproject.github.io/manual/5/ja/menu/file-new.html)

## Validation environments and acceptance

| Stage | Environment | Evidence required |
|---|---|---|
| Client compatibility | Disposable Docker Compose deployment on a Docker-capable machine, with a synthetic repository and test-only provider accounts. Use the initial acceptance clients on Windows. | First establish the baseline against a private reference SSH host. Then repeat each workflow through the HTTPS relay using the configured alias. Record client and remote binary versions, remote prerequisites, SSH channels, forwarding settings and helper lifetimes. For VS Code socket mode, verify the required Unix socket forwarding with generic TCP forwarding disabled. Record the server's session limit per SSH connection and the observed counts of concurrent connections and sessions per connection. Check concurrent behavior alongside an Agent Fleet session. |
| Deployment behavior | Existing non-production `ecs-ec2` sandbox with disposable members in a test tenant, plus another tenant for cross-tenant checks. | Confirm the initial acceptance workflows through the deployed HTTPS ingress. Verify own-Workspace routing, refusal for another member and another tenant, connection closure on revocation, ordinary idle stop, and force-stop during an active connection. After Workspace replacement, verify routing to the new incarnation and host-key verification for the same logical Workspace alias. Exercise the documented host-key rotation and trust update, then confirm the client rejects a stale or unrelated key. Verify that reconnect cannot restart a stopped Workspace. Check audit events and cleanup of detached client processes. |
| Member pilot | Explicitly enabled test tenant in the validated deployment, after the runtime ownership and revocation checks pass. | See whether members return to the same workflow after initial setup, for example opening AF changes in their usual client or running a test that depends on the Workspace. Record support work and the additional runtime held by external access. |

If the client acceptance needs broad forwarding, privileges above the Workspace user, or access to AF-managed credentials, stop at the compatibility result and bring that requirement back for review. Disable the feature and close streams to roll back the preview. Remove the test grants, processes, working copies and temporary infrastructure when the run ends.

## Alternatives and consequences

- **Direct SSH ingress or a separately managed bastion.** Simple for a single operator and a familiar network model. It adds an externally reachable service and a second path that must enforce AF membership, revocation, and Workspace identity across runtimes.
- **ACP or MCP.** These are a better fit when the task is to continue an existing Agent Fleet conversation and use its lifecycle and approval model. Desktop use of a Workspace's filesystem and tools requires a different integration.
- **An SSH endpoint in the Workspace Agent versus a private daemon.** Choose after the compatibility run establishes SFTP, command, terminal and socket requirements. Evaluate maintained server implementations and privilege requirements. The design permits a narrowly scoped endpoint inside the Workspace, reached only through the Agent.
- **Product scope.** A successful preview supports Workspace access by the clients that pass acceptance. Broader IDE support, automatic wake, and attaching vendor-owned conversations to AF each require an explicit product decision. Promote the access feature only when the deployment checks pass and the pilot shows repeat use of AF's files or compute.

## Addendum (2026-12-12) — use the existing EC2 single sandbox first

Use the existing non-production `ec2-single` deployment for the Docker stage. It runs the `docker` Workspace runtime under Docker Compose and gives the desktop clients a deployed HTTPS ingress. Use a private reference SSH host for the baseline, then use disposable Workspaces and synthetic repositories on `ec2-single` for the actual AF relay. Test member and tenant routing, revocation, audit events, idle stop and force-stop there as soon as the prototype supports them. Keep the host's management access on Systems Manager and use the existing HTTPS ingress for the relay. Before deploying a development build, record the current images and Compose configuration and confirm how to restore them. [EC2 single deployment](../../guide/operate/aws-ec2-single.md) · [Runtime profiles](../../guide/ref/deploy-targets.md)

For `ecs-ec2` support, repeat the end-to-end checks on that runtime, including connection lifetime through its load balancer and Service Connect, Workspace replacement across slots, and revocation across Control Plane replicas where applicable. The Docker-stage results can support a Docker preview while those runtime-specific checks are evaluated separately. [ECS architecture](../../guide/operate/aws-ecs/overview.md)

## Evidence (2026-12-12) — amd64 reference transport

On the `ec2-single` `x86_64` sandbox, Docker 29.10.2 ran the released `linux/amd64` Workspace image as UID 1000. The image provided OpenSSH 10.0p2 as a client. A disposable container made from that image added the server and a test relay. After package installation it had only loopback networking, no mounted Workspace data, and no AF credentials. The SSH server and the relay ran as UID 1000 with no effective capabilities and `no_new_privs` enabled.

Direct OpenSSH exec returned UID 1000. The same command succeeded on two fresh connections through an OpenSSH `ProxyCommand` over TLS-verified WebSocket, using a pinned SSH host key. SFTP round-tripped a synthetic file through the relay. OpenSSH rejected an unregistered client key and a host-key mismatch. The initial authorized-keys path under `/tmp` failed OpenSSH's ownership check. Putting it under the test user's home worked with strict checks enabled. The test container was removed.

The relay in this run listened on loopback inside the test container. The AF HTTPS ingress, membership authorization, revocation and lifecycle behavior, and both desktop apps still require the acceptance run in this ADR.

## Addendum (2026-12-12) — apply the design review to the next run

**Measure the actual clients first.** Use a disposable reference host on `ec2-single` and one supported developer OS. Sign in before opening the SSH stream so `ProxyCommand` can run without interactive input. Record which channels each desktop app uses, the login shell's `PATH`, how binaries are installed, and which helpers survive an ordinary disconnect. Then repeat edit, test, disconnect and reconnect through the AF HTTPS ingress with the prototype.

**Limit the AF prototype to synthetic data.** Enable it only for a test tenant. Issue a short-lived grant for the member's own running Workspace, bind admission to its current incarnation, and forward the stream to one private SSH endpoint. Keep host-key verification on. Test successful admission, refusal for another member or tenant, refusal after revocation, and closure of the existing stream on revocation. Use the Docker result to decide whether the preview is feasible before repeating the runtime-specific checks on `ecs-ec2`.

**Gate member access on process containment and termination.** Choose an OS boundary that protects AF-managed credentials, control sockets, and session state while exposing the intended working copy. Preserve the Workspace image's privilege boundary. A regular network drop may leave the client's helpers running for reconnection. Revocation, tenant disablement, and Workspace stop must terminate the affected external processes automatically, including detached descendants, while preserving unrelated AF sessions. Define and test a maximum time to terminate access when authorization cannot be refreshed. Count a bounded lease as a hold for idle-stop. Transport keepalives leave that lease's deadline fixed. Test cross-replica revocation on a setup with at least two Control Plane replicas.

## Evidence (2026-12-13) — Windows desktop clients on the private reference host

Claude Desktop and Codex Desktop each opened a synthetic remote Git project over Windows OpenSSH and Systems Manager port forwarding to a disposable `linux/amd64` reference container. The two runs used separate fixtures. Each app changed `value.txt` from `before` to `after` and reported exit 0 from `sh check.sh`. Separate host-side checks confirmed the intended directory, the single-file unstaged change, and exit 0.

Codex CLI 0.177.1 was available to the remote login shell. On this Windows client, Codex Desktop's SSH connection succeeded after the passphrase-protected key was loaded into `ssh-agent` and `BatchMode` login returned UID 1000. Device-code sign-in authenticated the remote Codex. The desktop task needed an explicitly selected remote project.

The Windows tester reported a successful reconnect. A final server-side check on the same reference container found `after` in both projects and confirmed exit 0 from both test scripts. The AF HTTPS relay acceptance is tracked in #6183.

## Evidence (2026-12-14) — stock sshd cannot separate Unix socket and TCP forwarding

A non-root `sshd -i` (OpenSSH 10.0p2, the version in the Workspace image's distribution) on loopback was probed with the OpenSSH client. With `AllowTcpForwarding no`, a client's Unix socket forward (`direct-streamlocal@openssh.com`) was refused although `AllowStreamLocalForwarding local` was set. `AllowTcpForwarding local` with `PermitOpen none` refused it too. `AllowTcpForwarding local` without `PermitOpen` accepted it, and TCP forwarding with it. OpenSSH 10.6p2 (Debian's trixie backport) gave the same results. In its source, `AllowTcpForwarding` without `local` adds one administrative deny for all client-initiated forwards (`session.c`), which `channel_connect_to_path` (`channels.c`) applies to socket paths too; `PermitOpen` entries name a host and port, so none of them can match a path.

So configuration alone cannot give the combination this ADR names for VS Code socket mode: Unix socket forwarding allowed, generic TCP forwarding disabled. If a client needs the former, the endpoint has to filter channel types itself (an SSH server inside the Agent), or the preview has to accept TCP forwarding, which goes back to review. The reference run of 2026-12-12 had Unix socket forwarding enabled and TCP disabled, so its desktop results do not show that either client used a Unix socket forward.

The reference host for the next run is in [`scripts/workspace-ssh-reference/`](../../scripts/workspace-ssh-reference/README.md).

## Evidence (2026-12-15) — Windows OpenSSH and VS Code on the reference host

A Windows client reached the reference host (Workspace image 0.56.0, `linux/amd64`, OpenSSH 10.0p2) through Systems Manager port forwarding. The client OS was Windows 10.0.26300 x64 with `OpenSSH_for_Windows_9.5p2` and VS Code 1.150.0 (commit `c1c08d4bc39acf595a956a93846b9cd257d466af`, which the remote server matched) and Remote - SSH 0.128.0.

| Client | Server setting | Result | Channels | Concurrency |
|---|---|---|---|---|
| `ssh`, `sftp` | all forwarding refused | exec as UID 1000, exit status 7 returned, interactive shell, SFTP round trip | `session` only (`exec`, `pty-req`, `shell`, `sftp`) | one connection at a time, one session each |
| VS Code Remote - SSH, socket mode | all forwarding refused | connection failed with `read ECONNRESET` | `direct-streamlocal@openssh.com` refused | 2 connections, one session each |
| VS Code Remote - SSH, socket mode | `AllowTcpForwarding local` | opened the project, edited, ran the test (exit 0), reconnected | `session` (`exec`), `direct-streamlocal@openssh.com`; no `direct-tcpip` | 2 connections, one session each |

So VS Code socket mode requires client-side Unix socket forwarding, and in this run it asked for no TCP forwarding. With stock sshd, serving it means also accepting TCP forwarding; serving it without TCP forwarding means the endpoint filters channel types itself. The remote server took 561 MB under `~/.vscode-server`, and no SFTP or `scp` transfer appeared in the log, so the host fetched it over its own outbound connection.

## Evidence (2026-12-15) — Claude Code Desktop channels and leftover processes

The same reference host and Windows client, with all forwarding refused. Claude Code Desktop (19.9903.1, the newest entry in the app's release notes) connected, edited the synthetic file, ran the test (exit 0), and after a full restart of the app reconnected and read the edited file.

It used `session` channels only (`exec` and the `sftp` subsystem), asked for no forwarding, and sent `keepalive@openssh.com` requests. It held 2 concurrent connections with one session each. It installed 312 MB under `~/.claude` (CLI 2.1.345).

Its remote `server` process detaches from sshd (parent PID 1) and outlives the connection. After the app restart, the `server` and the earlier CLI process were still running, and a second CLI process started beside them. Closing the SSH stream therefore does not end external access to the Workspace's compute; revocation and Workspace stop have to find and end these processes, as the access design above requires.

## Evidence (2026-12-15) — a host restart under an open Claude Code Desktop session

The reference container was restarted while the session ran `sleep 180 && echo done` in the background. This stands in for a Workspace stop and start: processes end and the home directory stays. It was not run through a Workspace or the AF relay.

The app reconnected by itself and its remote `server` was running again within about 2 seconds; no CLI process ran until the next message. The conversation files under `~/.claude/projects` were unchanged, and the session resumed and recalled its first request. The background command was gone. The app reported that Claude Code had restarted and lost track of its background tasks, and the output file it checked was empty.

For the preview this means a reconnect arrives without any user action, so it must not be able to start a stopped Workspace; the SSH host key has to persist across restarts; and work in flight is lost while the conversation survives in the home directory.

## Evidence (2026-12-15) — Codex Desktop channels on the reference host

The same reference host and Windows client, with all forwarding refused, and Codex CLI 0.177.1 installed under `~/.local` and signed in by device code. Codex Desktop (ChatGPT for Windows 26.1209.41427, released 2026-12-13) edited the synthetic file and ran the test (exit 0).

It opened `session` channels only, with `exec`; no SFTP. Unlike the other clients it also asked for remote forwarding, where the host listens and the connection leads back to the device: `streamlocal-forward@openssh.com` on a socket under `/tmp/codex-daemon-1000/`, and `tcpip-forward` on a loopback port. The settings refuse both (checked separately with the OpenSSH client), and the edit and test still succeeded. What Codex uses them for was not determined, so which features are lost without them is open.

A `codex` process it started on the host was detached from sshd (parent PID 1), as with Claude Code Desktop. After a full restart of the app it reconnected and read the edited file, and that process was still running. Across both starts it held one connection at a time, with one session each.

## Addendum (2026-12-17) — release in two stages, with our own helper

The client device runs a dedicated helper as `ProxyCommand`, built in this project, as the proposed preview describes. A public SSH port on the Control Plane, which would need no helper, was set aside: it needs a second ingress beside HTTPS, and its port is often blocked on corporate networks.

The clients are released in two stages, split by what the measured runs needed.

| Stage | Clients | SSH settings | Helper distribution |
|---|---|---|---|
| 1 | OpenSSH `ssh` and `sftp`, Claude Code Desktop, Codex Desktop | all forwarding refused | handed out |
| 2 | VS Code Remote - SSH | client-side forwarding, or an endpoint that filters channel types | possibly a VS Code extension that carries the helper and writes the OpenSSH alias |

This replaces the initial acceptance group in "Client support scope": VS Code moves to stage 2, and whether to accept TCP forwarding for its Unix socket mode is decided then. Stage 1 therefore offers no `ssh -L`.

Not yet shown: the desktop runs above reached the reference host through a port forward, not through a `ProxyCommand`. Claude Code Desktop and Codex Desktop through the helper is the first thing stage 1 has to establish.

## Evidence (2026-12-17) — the desktop apps through the helper

`af-ssh-helper` (`windows/amd64`, TCP mode) was the `ProxyCommand` of a Windows OpenSSH alias whose `HostName` does not resolve, so a client that ignored the `ProxyCommand` could not connect. The helper dialled an SSM-forwarded port of the reference host (Workspace image 0.56.0), with all forwarding refused. The WebSocket mode and the AF relay were not involved.

`ssh`, Claude Code Desktop and Codex Desktop each connected. Both apps edited the synthetic file and ran the test (exit 0), and after a full restart read the edited file. Codex Desktop was ChatGPT for Windows 26.1212.41730, released 2026-12-16; Claude Code Desktop was 19.9903.1.

Claude Code Desktop used `session` channels with `exec` and the `sftp` subsystem, held up to 3 concurrent connections, and left its `server` and CLI processes running. Codex Desktop used `session` channels with `exec` only, one connection at a time across 11 connections (which include the `ssh` sign-in), and again asked for remote socket and TCP forwarding, was refused, and completed the task.

In the Claude Code Desktop run most connections ended after key exchange without authenticating. The logs that could explain it were deleted before they were read. A saved connection to the previous host, whose host key had changed, is a likely but unconfirmed cause; the Codex run had none.

A command passed to `ssh` runs in a non-login shell, so tools under `~/.local/bin` were not on `PATH` (`codex login` needed `bash -lc`). What environment an SSH session gets inside a real Workspace is still to be decided.

## Addendum (2026-12-18) — sign-in, devices and revocation

Proposed design for the Control Plane relay. Nothing in this section is built.

**A sign-in of its own.** SSH does not reuse the `/mcp` authorization server: that one registers clients without authentication, reads an unknown scope as `read`, is enabled per tenant by default, and rotates refresh tokens in a way that revokes the grant when two connections refresh at once. SSH gets its own routes, a deployment switch and a tenant opt-in that is off by default. Nothing registers dynamically, and neither a PAT, an MCP token nor a Console cookie is accepted on the stream.

**Sign-in.** `af-ssh-helper login <AF URL>` (HTTPS only, except to the same machine) listens on an unprivileged `127.0.0.1` port, generates an ed25519 key and a `state` value for this one attempt, and opens the browser on a Console page. The page shows the account, the tenant, the target Workspace, the self-reported device name and the key fingerprint, and says to press "Allow" only right after running `login` and never to give the address it leads to to anyone. Nothing has to be typed or pasted. Approval is a same-origin, CSRF-protected POST carrying a single-use ticket bound to the member, on a page that cannot be framed. The callback must be exactly `http://127.0.0.1:<port>/callback`: no other host name, query, fragment or user part. The code is single use and lives 30 seconds. The helper checks the `state` and the AF origin, then exchanges the code with a signature by the same key; consuming the code and registering the device are one transaction. The tenant's sign-in provider and network restrictions apply to the approval and the exchange.

A link someone else prepared sends its code to the member's own machine, where the matching private key is missing. It does not help if the member hands that address to the author of the link, whose key it is. Machines shared with other users, where another account can take the loopback port, and machines without a browser are out of scope for the preview.

**One signed request per connection.** The helper puts a random 128-bit nonce, an expiry at most 30 seconds ahead and its signature on the WebSocket upgrade request itself; there is no request before it and no token. The signature covers the purpose, AF origin, method and path, device, nonce and expiry. The Control Plane records device and nonce under a unique constraint as part of admission, so a request works once on any replica. Sign-in, connect, `trust` and logout use different purpose strings. A device whose clock is too far off is refused with the server's time. This stops a replay, not a relay of a request not yet used; TLS protects that. A device expires after 30 days without use and 90 days after sign-in, and a new key needs a new approval.

**Device.** One registered key, bound to one membership and therefore to one tenant's Workspace. A member can have several. The record holds a name (the host name at first, editable), OS, helper version, public key, creation time, last use and the last source address. Name, OS and version are what the helper reports and only label the device; the address is what the Control Plane observes. The private key stays on the device, restricted to its user (an explicit access list on Windows, where file mode bits do nothing), with no passphrase by default because the desktop apps would then need `ssh-agent`. Anyone who copies it can act as the device until it is revoked.

**Relay.** The Control Plane requires an existing, running Workspace, looked up without creating or starting one (`resolveByMembership` creates a missing Workspace, so it is not usable as it is). Each start gets a new incarnation, issued by the Control Plane on every runtime; none exists today. Admission is one decision: checking device, membership, tenant setting, network rule and incarnation and recording the nonce are serialised against stop and revocation, across replicas. When the stop or revocation commits first, the request is refused; when admission commits first, the stream is one of those it has to close, including while it is still being handed to the Agent. Every stop path closes admission before it stops the runtime: member stop, idle stop, the stop of a silent Agent, force-stop, recreate, clean home and destroy.

The network rule is read from the database, not from the sign-in cache: an unreadable or unparsable rule refuses, no role is exempt, and it applies to the address the trusted ingress observed, at admission and at every re-check.

**Idle stop.** The bounded lease described above applies. It starts with the first admitted stream of an incarnation and has a fixed maximum set by the deployment. Keepalives, new streams and reconnects do not move it; only an explicit action by the member in the Console renews it. After it expires, open streams no longer hold the Workspace, the ordinary idle-stop rules decide, and a stop closes them. Admission is refused while a stop is in progress. The Console shows the hold as external access.

**What the Agent trusts.** `AGENT_TOKEN` is held by every session in the Workspace, so a key passed as a plain header cannot be told from one a session sent. The Control Plane signs the purpose, route, key, member, device, logical Workspace, incarnation, Agent boot ID, stream, expiry and nonce; the Agent verifies all of them before upgrading. The boot ID is random at each Agent start and read by the Control Plane over its authenticated channel, so a signature from before a restart is refused without comparing clocks and without a blackout after the restart. Used nonces are kept in a bounded store of the SSH endpoint's own, which refuses when full. The signing scheme of member requests ([0113](0113-member-origin-mark.md)) is the base. That connection's `sshd` accepts that one key, in a file of its own, with no shared `authorized_keys`. A session runs as the Agent's UID and could rewrite that file or the configuration, and read the host private key; this is acceptable only for synthetic data, and member access waits until those files are out of the login UID's reach.

**Host key.** The Agent creates the host key when the Workspace starts, not on the first stream as it does today, and the Control Plane records the public half over its authenticated channel to the Agent, per logical Workspace. A different key reported without a rotation or a replacement of the Workspace is not adopted: new connections and new pinning are held and the Console says so. Rotation is an explicit Console action; clean home keeps `.config`, and with it the key, so it does not rotate by itself.

Pinning is a setup step, not part of a connection: `login` writes the key into a `known_hosts` file of the helper's own when nothing is pinned yet, and the OpenSSH alias names that file, a `HostKeyAlias` of the logical Workspace and `StrictHostKeyChecking yes`. When the Workspace has never run and there is no key yet, `af-ssh-helper trust` pins it later. An existing pin is never changed by `login`; only `trust` replaces it, after showing both fingerprints and getting the member's approval. The `ProxyCommand` never writes it and refuses to connect when nothing is pinned; the comparison itself is OpenSSH's.

**Revocation.** `af-ssh-helper logout` revokes its own device and reports when it could not confirm that with the server. The Console lists devices and revokes any of them, which is the path for a lost machine. Member removal and tenant opt-out revoke the devices and the unredeemed approvals permanently, in the same database transaction: the membership row is reused when a member is invited again, so an inactive flag alone would bring old devices back. Revocation, removal, opt-out and Workspace stop refuse new streams and close open ones. A replica closes at once the streams it holds itself when it handles the revocation. For the rest, the replica holding a stream re-reads device, membership, tenant setting, network rule and incarnation together at least every 20 seconds. A read that refuses closes the stream at once. Otherwise the stream ends 60 seconds after the start of the last read that permitted it, admission included, by the replica's own monotonic clock: a failed or hanging read extends nothing, a success that arrives after the deadline revives nothing, and the timer closes the sockets even while a write is blocked. When a replica stops answering altogether, the Agent ends the stream 60 seconds after its last response, with a timer of its own that does not depend on the relay loop. The current endpoint only has a read deadline, which does not fire while it is blocked writing to `sshd`. A replica that keeps relaying while this check is itself broken is not covered; the Agent gets no separate deadline, which would need synchronised clocks and a second protocol. This bounds streams, not the processes they started.

**Audit.** Open, deny, close and revoke, with member, device, Workspace and outcome. No credentials and no stream payload.

**Processes left behind.** Closing a stream does not end the processes the desktop apps detach, and neither killing the `sshd` process group nor marking their environment reaches them all. The requirement above stands: member access waits for an OS boundary that can end them. Until then the relay is for a test tenant and synthetic data only, and the Console says that revocation closes connections but does not end processes already started.
