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
- **Authority.** Shell, non-interactive exec and SFTP are candidate capabilities. Allow only SSH channels required by the clients that pass the preview. Start with SSH agent forwarding, X11 and generic TCP forwarding disabled. Evaluate any required Unix socket forwarding on its own. SFTP and command output already permit data transfer back to the device. The activation policy must account for this transfer independently of Workspace outbound network rules. [OpenSSH server settings](https://man.openbsd.org/sshd_config) · [Agent Fleet outbound controls](../../guide/operate/secure/egress.md)
- **Runtime ownership.** Use a dedicated working copy per external writing session and a dedicated state directory for each client's runtime. A directory setting prevents state collisions. Effective access to AF credentials, sockets and other working copies depends on OS isolation. Allow the ordinary Workspace UID in the compatibility fixture, which uses synthetic content and only test accounts. Before a member pilot, isolate the external process from AF-managed credentials, control sockets and session state at the OS level. If sharing a linked worktree would require exposing its parent Git metadata or AF credentials beyond that boundary, use a dedicated clone for the pilot.
- **Lifetime and visibility.** Connect only to an already running Workspace. A bounded, visible lease can hold the Workspace during preview use. Idle desktop connections, keepalives and reconnect loops cannot renew it indefinitely. Record open, deny, revoke and close events with the member, Workspace and outcome in the audit log. Keep credentials and stream payloads outside the log. The Console should identify the hold as external access. [Current idle-stop rules](../../guide/admin/resources/idle-stop.md)

## Validation environments and acceptance

| Stage | Environment | Evidence required |
|---|---|---|
| Client compatibility | Disposable Docker Compose deployment on a Docker-capable machine, with a synthetic repository and test-only provider accounts. Use the actual Claude Code Desktop and Codex desktop clients on a supported developer device. | First establish the baseline against a private reference SSH host. Then repeat through the HTTPS relay using the configured alias. For each desktop client, authenticate, open the intended directory, edit a file, run a test, disconnect, and reconnect. Record client and remote binary versions, remote prerequisites, SSH channels needed, helper lifetimes, and concurrent behavior alongside an Agent Fleet session. |
| Deployment behavior | Existing non-production `ecs-ec2` sandbox with disposable members in a test tenant, plus another tenant for cross-tenant checks. | Confirm that both clients work through the deployed HTTPS ingress. Verify own-Workspace routing, refusal for another member and another tenant, connection closure on revocation, correct routing after Workspace replacement, ordinary idle stop, and force-stop during an active connection. Verify that reconnect cannot restart a stopped Workspace. Check audit events and cleanup of detached client processes. |
| Member pilot | Explicitly enabled test tenant in the validated deployment, after the runtime ownership and revocation checks pass. | See whether members return to the same workflow after initial setup, for example opening AF changes in their usual client or running a test that depends on the Workspace. Record support work and the additional runtime held by external access. |

If the client acceptance needs broad forwarding, privileges above the Workspace user, or access to AF-managed credentials, stop at the compatibility result and bring that requirement back for review. Disable the feature and close streams to roll back the preview. Remove the test grants, processes, working copies and temporary infrastructure when the run ends.

## Alternatives and consequences

- **Direct SSH ingress or a separately managed bastion.** Simple for a single operator and a familiar network model. It adds an externally reachable service and a second path that must enforce AF membership, revocation, and Workspace identity across runtimes.
- **ACP or MCP.** These are a better fit when the task is to continue an existing Agent Fleet conversation and use its lifecycle and approval model. Desktop use of a Workspace's filesystem and tools requires a different integration.
- **An SSH endpoint in the Workspace Agent versus a private daemon.** Choose after the compatibility run establishes SFTP, command, terminal and socket requirements. Evaluate maintained server implementations and privilege requirements. The design permits a narrowly scoped endpoint inside the Workspace, reached only through the Agent.
- **Product scope.** A successful preview supports a Workspace access feature. General Remote-SSH IDE support, automatic wake, and attaching vendor-owned conversations to AF each require an explicit product decision. Promote the access feature only when the deployment checks pass and the pilot shows repeat use of AF's files or compute.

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
