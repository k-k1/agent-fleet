---
audience: "the deployment administrator (super_admin) turning on, running and rolling back Workspace SSH"
source_of_truth: "the Control Plane's SSH routes (`control-plane/internal/sshsrv/`), the deployment templates under `deploy/`, and the Workspace Agent's SSH endpoint (`workspace/agent/internal/sshx`)"
---

# Turn on Workspace SSH

English | [日本語](workspace-ssh.ja.md)

Workspace SSH lets a member reach their own workspace with `ssh`, `sftp`, Claude Code Desktop or Codex Desktop over HTTPS, through the Control Plane. It is a gated preview: it is off until you turn it on for the deployment, and each tenant then opts in by itself. This page covers the deployment side. Tenant administrators use [Allow Workspace SSH for a tenant](../../admin/access/workspace-ssh.md), and members use [Connect to your workspace over SSH](../../user/workspace/ssh.md).

## What the preview is and is not

- **An SSH session has the same trust as the Console terminal.** It is a login shell as the Agent's own user, with the same reach into working copies, the credentials sessions hold and the processes of the member's other sessions. There is no operating-system boundary between one member's sessions. Nothing reaches another member's workspace.
- **Stage 1 clients:** `ssh`, `sftp`, Claude Code Desktop and Codex Desktop. The two desktop apps were run on one operating system against a reference host. They have not been run through a production-like HTTPS relay, so treat them as the least proven of the four. The workspace's `sshd` refuses every kind of forwarding (TCP, Unix socket, agent, X11), so `ssh -L` does not work. VS Code Remote - SSH needs forwarding and is not supported.
- **No SSH port is opened.** Members' computers run `af-ssh-helper`, which signs a request with the device key and opens a WebSocket to the Control Plane's `/ssh/stream` over HTTPS. The Control Plane relays it to the Agent in the member's own running workspace, which runs one `sshd -i` for it.
- **Detached processes can outlive connections.** Closing a stream, signing out or revoking a device ends the connection but does not guarantee that a process which detached itself ends, as a desktop app's server does. A workspace stop does end them.

## Turn it on

Two conditions, both on the Control Plane:

1. `AF_SSH` is exactly `1`.
2. `PUBLIC_BASE_URL` is an `https` origin: a host with no user part, path or query.

When either is missing, the Control Plane serves no SSH route: every SSH address answers 404, the tenant setting is hidden, and the log says why. Nothing else needs to be set.

| Deployment | How |
|---|---|
| ECS | Deploy the `30-ingress` stack with `Ssh=on` ([Turn on Workspace SSH](../aws-ecs/options.md#turn-on-workspace-ssh)). The public URL is always `https` there. |
| Docker Compose | Remove the comment from `AF_SSH=1` in `.env` and recreate the Control Plane with `docker compose up -d`. The public URL must be an `https` address, so the Control Plane has to sit behind a TLS proxy. |
| AWS EC2 single | Set `AF_SSH=1` in the `.env` on the instance (`/srv/agent-fleet/current/.env`) as for Docker Compose; the template has no parameter for it. Recreate the Control Plane after `cd -P /srv/agent-fleet/current`, not through the link. The public URL is `https://<Fqdn>` there. |
| Kubernetes | Remove the comment from `AF_SSH=1` in the overlay's `cp.env` then apply the overlay again with `kubectl apply -k <overlay>` and wait for the rollout (a restart alone keeps the old `cp.env`). |
| Native package | Export `AF_SSH=1` in the environment of the `af` launcher. The public URL (`PUBLIC_BASE_URL`) must be an `https` address, so put the Control Plane behind a TLS proxy; the default localhost address does not serve SSH. |

Two optional Control Plane settings, `AF_SSH_HELPER_MIN` and `AF_SSH_HELPER_LATEST`, are empty unless you set them, and normally you set neither. Where each deployment takes them (on ECS, the `SshHelperMin` and `SshHelperLatest` parameters) and when to raise the minimum is in [Serve and update the SSH helper](../run/ssh-helper.md#tell-agent-fleet-which-helper-versions-to-accept).

The workspace side needs nothing from you. The Control Plane sets `AF_WS_SSH=1` and a fresh incarnation id on each workspace it starts, on every runtime, and the image ships OpenSSH but never starts it on its own. Do not set `AF_WS_SSH`, `AF_WS_SSHD` or `AF_WS_SSH_DIR`. A workspace gets SSH when it starts, so a workspace that was already running needs one stop and start before its owner can connect.

SSH also needs member-origin signing, which is on by default: the Control Plane signs each stream for the Agent with a key derived from the deployment key. `AF_MEMBER_ORIGIN_KEY_VERSION=0` switches that signing off, and with it SSH refuses every stream.

Then each tenant turns its own switch on. No member can connect before that, and the tenant switch is off by default.

## What the proxy in front must do

- **Pass WebSocket upgrades** for `GET /ssh/stream`, and keep a connection open for hours. The Control Plane pings every 20 seconds, so any idle timeout longer than that is enough.
- **Pass the real client address, and set `AF_TRUSTED_PROXY_HOPS` to the number of trusted proxies in front of the Control Plane.** The "last address" of each device in the Console and the tenant's allowed-networks rule both use the address the Control Plane works out ([Restrict tenant access by network](../../admin/access/networks.md)).
  - **How it is worked out:** with `0`, the default, it is the address of the connection itself and `X-Forwarded-For` is ignored. With a positive N it is the Nth entry of `X-Forwarded-For` counted from the right.
  - **When a positive N is safe:** every path to the Control Plane crosses N trusted proxies, the outermost one sets or rewrites `X-Forwarded-For` to the client's address, each other proxy appends the address it received the connection from, and nothing can reach the Control Plane directly.
  - **Example:** with an outer and an inner proxy the header reads `client, outer`. `2` selects the client; `1` selects the outer proxy, which the inner one appended.
  - **Too low:** with the value left at `0` and a proxy on the same host, the connection's peer is the proxy, so every device shows its address (`127.0.0.1` when the peer is `127.0.0.1`) and a network rule matches the proxy.
  - **Log:** when an SSH request carries `X-Forwarded-For` while the value is `0`, one line is logged per process. It says only that the header was ignored: a direct client may send it too.
  - **Too high is not a safe failure.** If the Nth entry from the right does not exist or is not a valid IP address, the address is unknown, and a network rule refuses. Otherwise that entry is used, even if it came from outside the trusted path; the others are not read.
  - A single proxy, such as the Tailscale route, needs `1` ([Reach a one-person deployment over Tailscale](../compose/remote-access.md#2-prepare-the-deployment)). For other routes, see [Install with Docker Compose](../compose/install.md).
- Serve HTTPS. The helper refuses any other address, except a loopback one.

## What is logged

- **The audit log** records every device registration and revocation, and every stream open and close, every stream denial for a switch that is off, a removed member, an address the rule refuses or a held host key (with the member and the device, and the workspace on open and close entries). The system, not the member, is the actor of a revocation caused by the tenant switch, a member's removal or a used code presented again by the approved key. A workspace that is not running, one that cannot be reached, and a helper that is too old leave no entry ([Read the audit log](../../admin/audit.md)). The actions are listed in [Workspace SSH reference](../../ref/workspace-ssh.md#audit-actions).
- **No secrets and no stream contents.** The log holds no keys and no bytes the connection carried.
- **The Control Plane's own log** names a failed hand-off or database read with the `ssh relay:` prefix and the workspace id.

## Stops and revocation

A stream ends when the member, the tenant or the workspace stops being allowed to hold it. In plain words, for the three ways a workspace stops:

1. **The Control Plane stops the workspace** (a member's stop, idle auto-stop, the stop of a silent Agent, removal, recreate, clean home, destroy). It closes SSH admission first, then stops the runtime. From then on new streams are refused and open ones close. If closing admission fails it keeps trying for a moment. If every attempt fails the stop goes on, and the Agent then ends the streams as in the second case.
2. **A scale-down from inside the runtime that the Control Plane is not told about** (the pool's force stop, a stuck workspace released by scaling the service down). The Agent refuses new streams and ends open ones the moment its runtime sends it the stop signal (`SIGTERM`: Docker stop, an ECS task stop, a scale to zero). The only exposure is the time the runtime takes to deliver the signal.
3. **A stop without a signal** (a hard remove, a lost instance). The Agent goes with it, answers nothing, and so nothing is admitted.

Other ends:

- **Revocation, tenant switch-off and member removal** close streams at once on the Control Plane instance that handled the change, and on every other instance within 60 seconds. Each instance that holds a stream checks the device, membership, tenant switch, network rule and incarnation every 20 seconds, and closes a stream 60 seconds after the last check that allowed it. A check that fails or hangs extends nothing.
- **A Control Plane that stops answering.** The Agent ends the stream itself 60 seconds after the last frame it received from the Control Plane.
- **Force stop and the idle hold.** The pool's force stop takes precedence over SSH. An open connection holds a workspace against idle auto-stop for at most 8 hours from the first connection of a start, and keepalives and reconnects cannot extend that. Only the member can, by renewing the hold in the Console.

Revocation closes connections and refuses new ones. It does not guarantee that a process the client detached ends; stopping the workspace does.

## Upgrade and roll back

- **Upgrade.** Wire changes are additive. A change that would not be keeps the old form accepted for at least one release, so that a helper which has not updated is told `helper_too_old` and not a signature error. Raising the minimum helper version is covered in [Serve and update the SSH helper](../run/ssh-helper.md).
- **Roll back the preview.** Remove `AF_SSH` (or set it to anything but `1`) and recreate the Control Plane. Every SSH route answers 404, streams close with the restart, and the tenant setting disappears. Devices and tenant switches stay in the database and work again when you turn the switch back on, until the devices expire (30 days without use, 90 days after sign-in). Workspaces started afterwards no longer get SSH. A tenant that turns its switch off instead revokes its devices for good.
- **Do not hand-edit** the workspace's SSH files. The Agent rewrites its `sshd` settings and the allowed key at each start, and a stream the Control Plane did not sign is refused.
