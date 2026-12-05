---
audience: "a deployment administrator working out what is wrong with a deployment (works on the host)"
source_of_truth: "the commands are the runbooks and scripts under `deploy/` (where they disagree, this page is wrong)"
---

# Diagnose deployment problems

English | [日本語](checklist.ja.md)

Use logs, health checks, and reported symptoms to diagnose an Agent Fleet deployment. Run the Compose examples from `deploy/compose/`. For repairs, see the relevant deployment procedure, such as [Deploy with Docker Compose](../compose/install.md).

An issue affecting all members usually indicates a deployment problem. For an issue affecting one member, first check that member’s account and workspace.

## Health, readiness, and logs

| Check | Command | Expected information |
|---|---|---|
| Control Plane logs | `docker compose logs -f cp` | Startup and sign-in failure reasons |
| Process health | `curl -s http://127.0.0.1:8099/healthz` | `ok` when the process is running |
| Readiness | `curl -s http://127.0.0.1:8099/readyz` | `ok` when the service is ready, including database access |

> [!WARNING]
> `/healthz` checks only whether the process is running. API calls can return HTTP 500 while `/healthz` reports `ok` and the load balancer marks the target healthy.
> When users report failures, check `/readyz` even if `/healthz` reports `ok`.

## Symptoms

| Symptom | Check or resolution |
|---|---|
| The Control Plane does not start | Run `docker compose logs cp` and check whether `/healthz` returns `ok`. |
| Everything returns 500 but health says `ok` | If `/readyz` returns `503`, it is the database. With a managed database whose password rotates, a Control Plane started before the rotation may still hold the old password. Search the log for `DB_UNAVAILABLE` and `DB_SECRET_REFRESH_FAILED`, and recreate the Control Plane's task so it rereads the password. |
| "permission denied" on docker.sock | Check that `DOCKER_GID` matches the host’s Docker group ID ([constraint C](#docker-host-requirements)). |
| A workspace starts but its home is empty | Check that `DATA_DIR` uses the same absolute path inside and outside the Control Plane, and after a restore ([constraint B](#docker-host-requirements)). |
| A started workspace cannot be reached | Check that the Control Plane and Caddy both use `network_mode: host` ([constraint A](#docker-host-requirements)). |
| Workspaces cannot reach the Control Plane URL that the host can | See [Workspaces cannot reach the public URL](#workspaces-cannot-reach-the-public-url) below. |
| The TLS certificate is not issued | See [The TLS certificate is not issued](#the-tls-certificate-is-not-issued) below. |
| Cannot sign in, a button is missing, a removed person still gets in | [Troubleshoot sign-in](cannot-login.md) |
| Exits at startup with `AF_WORKSPACE_DEK=random needs AF_KEY_CUSTODIAN=kms` | A key per home needs the KMS custodian. Set `AF_KEY_CUSTODIAN=kms` (and `AF_KMS_KEY_ID`), or unset `AF_WORKSPACE_DEK` ([Give each home its own key](../keys/home-keys.md)). |
| A workspace start fails with `open the home's credential-store key` | KMS is unreachable, the key is disabled, or access to the key is denied. There is no fallback to the master key. Fix access to KMS, then start it again ([Give each home its own key](../keys/home-keys.md)). |
| After a restore, a workspace refuses to write credentials and the log says its credential store is `unreadable` | The home was restored from before the store moved to the home's key. Run `af-cp home-dek-status --remigrate <membership-id>` where the Control Plane runs, then restart the workspace ([Give each home its own key](../keys/home-keys.md#restoring-a-copy-from-before-the-move)). |
| The workspace log has `[entrypoint] WARN: npm boot-install failed (retrying next start)` | Installing a CLI failed (a full home, the network, a checksum). It retries at the next start, and the member's roster card says "A CLI failed to install at the last start" ([Check on your members](../../admin/members/roster.md#act-on-cards-that-need-attention)). |

## Docker host requirements

The Control Plane container uses Docker on the host. The supplied Compose definition meets the three requirements below. When these requirements are violated, Compose can start without reporting the problem. Check the workspace symptoms below.
The macOS overlay handles host networking differently ([Run on an Apple Silicon Mac](../compose/macos.md#overlay-behavior)).

| Constraint | What to keep | Symptom when broken |
|---|---|---|
| A. Host networking | The Control Plane and Caddy both `network_mode: host`, because workspaces are published on the host's `127.0.0.1:<port>`. | A started workspace cannot be reached from the browser. |
| B. The absolute path of `DATA_DIR` | Mount `DATA_DIR` so it is the same absolute path inside the Control Plane, because workspace `-v` mounts are built from host paths. | A workspace starts but its home is empty and the work is missing. |
| C. The user and the docker group | `user: "1000:1000"` and `group_add: <DOCKER_GID>`, because homes are owned by uid 1000 and the Control Plane needs the docker socket. | permission denied on the socket, or workspaces fail to start. |

If B's symptom shows after a restore, check that the restored `DATA_DIR` does not differ from the original in its path (at least in its last directory name) ([Back up and restore](../run/backup-restore.md#restore)).

## Workspaces cannot reach the public URL

The host gets through, but from a workspace a `curl` to `PUBLIC_BASE_URL` is refused or reset. Fetching docs, branch name rules, the MCP registry
and git through the Control Plane all fail at once.

The tunnel or reverse proxy serving the public URL may have stopped accepting connections from Docker bridges, for example after binding to a single interface.
Set up the workspace-only listener (`AF_CP_INTERNAL_LISTEN` on the docker0 address, `AF_CP_INTERNAL_URL=http://host.docker.internal:<port>`)
and stop and start each workspace. The steps are in [Restore workspace access to the Control Plane](../compose/workspace-listener.md).

## The TLS certificate is not issued

If Caddy fails to obtain a certificate from Let’s Encrypt, check these causes.

- The DNS A or AAAA record does not point at this host.
- Ports 80 and 443 cannot be reached from outside (a firewall).
- Let's Encrypt's rate limit was hit.

On a closed network with no public DNS, skip ACME and switch to `tls internal` (self-signed) ([Choose the tenant and provisioning model](../install-decisions.md#tls-certificate-options)).

## Check email identity mappings

`af-cp identity-email-check` is a read-only report that lists **every** person with an active membership in more than one tenant, with user key, email address, tenants and flags.
It opens the metadata store the same way `af-cp rewrap-keys` does.

| Flag | Meaning |
|---|---|
| `no_login` | No sign-in method was ever attached; the address did not come from the person's own sign-in. |
| `email_audited` | There is an `identity.email_set` or `identity.email_change` audit record. |
| `key_not_derived_from_email` | The user key differs from the key normally derived from the address. This can occur when another user’s invitation has that address attached. |

Exit status 0 means no flags, exit status 1 means someone is flagged, and exit status 2 means the store could not be read.
A flag indicates a mapping to investigate. Verify the mapping with the affected users before making changes.

## Triage a report

1. Determine whether the issue affects multiple members.
   - If it does, check the Control Plane logs and health, TLS, the sign-in allowlist, and host memory. For deployment-wide sign-in failures, check the allowlist and IdP settings. For connection failures, check Caddy, TLS, and [Docker host networking](#docker-host-requirements).
   - If it affects one member, check the member’s account and workspace.
2. Check the member’s reported symptom.
   - For sign-in failures, check the allowlist or, with `AF_PROVISION=invite`, the tenant roster.
   - For workspace failures, inspect `af-ws-<user>`. An empty home points to [the `DATA_DIR` requirement](#docker-host-requirements) if other members are also affected. If the agent fails to connect, have the member sign in to the agent again from the Console.
   - For Console usage questions, see [Find what you want to do](../../user/README.md).
3. If the cause remains unclear, look up the affected address in the Control Plane logs using its sanitized `user_key`.

## Frequently asked questions

### Loss of `AF_MASTER_KEY`

Every stored credential and **every past backup become permanently undecryptable**. There is no way back.
Keep it in a vault separate from the data, and back it up separately ([Understand the threat model and residual risks](../secure/threat-model.md#prepare-for-the-remaining-risks)).

### Backup contents

The database, every user's home, the plaintext Claude state and Caddy's certificates. Not `shared/jvm` (it can be fetched again) and not `AF_MASTER_KEY` ([Back up and restore](../run/backup-restore.md#what-the-archive-holds)).

### Offline deployments

Mirror the GHCR images into an internal registry and point `REGISTRY` at it, or carry them in with `release.sh --save` and `load-images.sh`.
TLS uses `tls internal`, and Claude uses the copy in the image with `CLAUDE_INSTALL=0` ([Install into a closed network](../run/air-gapped.md)).
The agents still need to reach their model endpoints to work.

### Downgrades

Not supported. Migrations are forward-compatible and applied automatically, and an older Control Plane cannot read the newer schema.
To go back, restore the backup taken before the upgrade rather than switching to an older image ([Upgrade](../run/upgrade.md)).

### Workspaces remain after `docker compose down`

Compose does not manage workspace containers (`af-ws-*`). The Control Plane starts them independently with `docker run`.
Stop them with the force stop in the admin panel, or when taking the whole host down, `docker stop` the remaining `af-ws-*` separately ([Use idle stop and force-stop](../run/idle-stop.md#force-stop-a-workspace)).

### High availability and multi-host deployments

The model is one deployment per company. With compose the Control Plane drives one host's Docker, so workspaces are not spread across hosts.
On ecs and ecs-ec2, workspaces run on AWS ([Choose where to deploy](../choose.md)). The Control Plane runs as one instance on every target; there is no HA setup.

### Sign-in alternatives to Google

Microsoft Entra ID, Okta, Keycloak, Auth0, Cognito and GitLab work with settings alone ([Set up how people sign in](../signin/overview.md)).
SAML-only IdPs and LDAP require an authentication gateway. Put a gateway in front (oauth2-proxy, Keycloak, ALB OIDC) and have `AUTH=proxy` trust the email header that gateway sets.

## Related

- [Troubleshoot sign-in](cannot-login.md)
- [Operating a deployment](../README.md)
- [Roles — who may do what](../../ref/roles.md)
