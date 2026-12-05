---
audience: "whoever is evaluating running Agent Fleet on their own infrastructure, and whoever builds and protects the deployment (IT / SRE)"
source_of_truth: "the runbooks under `deploy/` for commands; this shelf for what each step decides"
---

# Self-hosting at a glance

English | [日本語](overview.ja.md)

Review the requirements, architecture, security boundaries, and operator responsibilities for self-hosting Agent Fleet.

## Operating responsibilities

Deployment administrators prepare the host, configuration, and secrets, then start the deployment. They configure sign-in and admission rules, secure the keys, run backups, apply upgrades, and add members.

The Control Plane authenticates users, applies allowlist and roster rules according to the provisioning mode, and manages tenant membership and workspace lifecycle. It stores persistent data under `DATA_DIR` and provides an isolated workspace to each member. Members sign in to their own agent seats.

## Capabilities

- Teams can use CLI coding agents from a browser.
- Each member has an isolated environment (a dedicated container), clones repositories, and runs agent and shell sessions.
- Chat is available for workflows that do not require a terminal.
- Administrators add members, set limits, see usage and audit logs, and monitor outbound destinations from the browser.
- Splitting departments into **tenants** isolates their workspaces completely. The default is one tenant.

## Prerequisites

| Requirement | Details |
|---|---|
| A Linux host running Docker (Docker Engine and `docker compose`) | One host is sufficient. |
| A public domain, with DNS pointing at it | The TLS certificate is obtained automatically. An internal-only deployment that cannot have public DNS has a self-signed alternative ([Choose the tenant and provisioning model](install-decisions.md#tls-certificate-options)). |
| A sign-in provider | A Google OAuth client, or an OIDC app at Entra ID, Okta, Keycloak, Auth0, Cognito or GitLab. However many you enable, register one redirect URI. |
| Agent seats | Each member brings their own. After the first start, each person logs in with their own seat. Company Team / Enterprise seats are recommended over personal plans. |

The other targets (AWS, Kubernetes, a machine without Docker) are chosen in [Choose where to deploy](choose.md).

## Deployment isolation

- Each company runs an independent deployment on its own infrastructure.
- Isolation between companies comes from **separate deployments**, not from boundaries inside a process. A compromise stays inside that one deployment.
- On AWS, that holds only when each deployment has its own AWS account ([Understand the threat model and residual risks](secure/threat-model.md)).
- The boundaries inside a workspace assume the agent **executes arbitrary code**. They protect other users' data, the Control Plane and the host, and the secrets, and guard against exfiltration.

### Security risks

Review these four risks before adopting Agent Fleet. See [Understand the threat model and residual risks](secure/threat-model.md) and `SECURITY.md`.

| Risk | What it means |
|---|---|
| `docker.sock` | Access to the socket is equivalent to root access on the host. |
| Losing `AF_MASTER_KEY` | Every stored credential becomes permanently undecryptable. |
| Backups | Backup archives contain sensitive data. |
| Host access | Host access grants full permissions. |

## Docker Compose architecture

On one host, `docker compose` manages just two services.

| Service | Role |
|---|---|
| Control Plane | Authenticates sign-ins, manages tenants and members, starts and stops workspaces, and relays all API calls. |
| Caddy | Obtains and renews the TLS certificate and forwards requests to the Control Plane. |

**Members' workspace containers are not managed by compose.** The Control Plane starts them at runtime, which means:

- `docker compose down`, or restarting the Control Plane, does not stop workspaces. Members are not disconnected.
- Pausing the Control Plane for a backup does not affect running workspaces.
- Use the separate force-stop operation to stop all workspaces ([Use idle stop and force-stop](run/idle-stop.md#force-stop-a-workspace)).

### Data storage

- All persistent data is under `DATA_DIR`: the database, each member's home, the encrypted credentials, Caddy's certificates.
- That directory is what you back up.
- The one exception is `AF_MASTER_KEY`, which goes in neither `DATA_DIR` nor the backup.

### Docker host requirements

The Control Plane container uses Docker on the host. Preserve these three requirements when editing the Compose configuration. Violating them can leave Compose running while workspace operations fail.

- Host networking
- The same absolute `DATA_DIR` path on the host and in the container
- The docker group GID

See [Docker host requirements](diagnose/checklist.md#docker-host-requirements) for the symptoms of each configuration error.

## Operator checklist

- [ ] `AF_MASTER_KEY` is in a vault **separate from the data**, and backed up on its own. Losing it makes every stored credential undecryptable
- [ ] `backup.sh` runs on a schedule, and its archive location is protected by permissions and encryption
- [ ] The restore procedure has been **actually rehearsed once**, including the `DATA_DIR` basename constraint
- [ ] A backup is taken before every upgrade. **There is no downgrade**
- [ ] The sign-in allowlist is set. Left empty, nobody can sign in
- [ ] If you use Entra ID, the issuer is pinned to your own tenant GUID. Left on the common endpoint, every Microsoft account reaches your sign-in page
- [ ] The people who can use SSH, sudo or docker on the host are kept to a minimum. That is the same as host root
- [ ] If you introduce egress control, you understand the stages: observe in log-only first, then enforce
- [ ] You know how to report a vulnerability (`SECURITY.md`)

## Deployment procedures

The commands are on each target's procedure pages. The README in each `deploy/` directory is an index of those pages.
Inside a workspace that index is staged under `operate/runbooks/`, so it can be read from the container too.

| Target | Procedure |
|---|---|
| compose (the default) | [Deploy with Docker Compose](compose/install.md) |
| native | [Install the native package](native/install.md) |
| a personal WSL2 machine | [Run Agent Fleet on WSL2](wsl.md) |
| ecs / ecs-ec2 | [deploy/aws/ecs/README.md](../../deploy/aws/ecs/README.md) |
| ec2-single | [Deploy on a single EC2 instance](aws-ec2-single.md) |
| kubernetes (preview) | [deploy/kubernetes/README.md](../../deploy/kubernetes/README.md) |

The deployment scripts define command behavior and take precedence if the guide differs.

## Unattended execution and liability

- Agents run commands, edit files, and commit and push on members' behalf.
- Agents can also run unattended through scheduled jobs that start stopped workspaces, modes that skip permission prompts, and shell or SSM sessions that execute the commands they receive verbatim.
- Those actions can be destructive or irreversible, and can incur charges on the connected AI provider and cloud accounts.
- The operator and each member are responsible for the workspaces, credentials, repositories and infrastructure they connect, and for checking what the agents did. Use least-privilege credentials, keep backups, and put an approval in front of destructive actions.
- Agent Fleet is distributed under the Apache License 2.0, without warranty. The authors accept no liability for damage, data loss, downtime or cost arising from its use. See `LICENSE`, and `NOTICE` for the bundled open-source notices.
- Official releases come only from <https://github.com/k-k1/agent-fleet-dist>. If you pass a bundle or package on, Apache-2.0 §4(d) requires you to keep the notices in `NOTICE` with it, that URL included, so the next recipient can find the original.

## Related

- [Choose where to deploy](choose.md)
- [Install Agent Fleet](install.md)
- [Deployment targets](../ref/deploy-targets.md)
- [Roles](../ref/roles.md)
