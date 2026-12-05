---
audience: "deployment administrators standing up a new deployment with Docker Compose (one Linux host, or one EC2 instance from the ec2-single stack), and the people they ask to prepare parts of it (host, network, DNS and IdP administrators)"
search_keywords: "preparation, checklist, prerequisites, requirements, worksheet, .env"
source_of_truth: "`deploy/compose/.env.example`, `deploy/compose/Caddyfile` and `deploy/aws/ec2-single/cfn.yaml` (a contradiction is a bug in this page)"
---

# Prepare a Docker Compose deployment

English | [日本語](prepare.ja.md)

Before you stand up Agent Fleet with Docker Compose, check on one page what to ask other people for, what cannot change later, and what to decide.
When everything is filled in, go on to [Install Agent Fleet](../install.md) and the commands in [Deploy with Docker Compose](install.md), which start with the `install-compose.sh` helper.
The helper asks for the Console's name (D-01), the IdP client (D-04), who may sign in (D-05), the first administrator (D-06), the admission policy (D-07) and `DATA_DIR` (D-10), and it generates the secrets (D-09) and looks up `DOCKER_GID` itself. Have those answers in hand before you run it. On a single EC2 instance, read [On a single EC2 instance](#on-a-single-ec2-instance) below as well.

## How it works

| What you do | What happens |
|---|---|
| Decide the domain and ask other people to prepare their parts | The host, DNS, open ports and IdP client are ready by the day you build |
| Decide first what cannot change later | Nothing has to be rebuilt |
| Fill in the checklist | The values for `.env` are ready |
| On the day you build, do what can only be done that day | Backups run from the first day |

The numbers on the items (D-01 and so on) are those in [Deployment decisions](../../ref/deploy-decisions.md); how to choose is reached from there.

## Ask for these first

These need someone else's work and take time. Ask **after the domain (D-01) is decided**, because the DNS record, the certificate and the redirect URI follow from it.

| What to ask for | From whom | What to tell them | Where it is used |
|---|---|---|---|
| A Linux host running Docker Engine and `docker compose` | The server administrator | Memory for the workspaces running at once. Each is capped at `WS_MEMORY` (`.env.example` sets `5g`; unset, the cap is `1g`), and an administrator can raise it per workspace. Sizes for a team are in [Choose on AWS cost](../choose.md#choose-on-aws-cost) | The whole deployment |
| A DNS A / AAAA record | The DNS administrator | The Console's name (D-01), pointing at the host's address, or at your own proxy's when one is in front | `PUBLIC_DOMAIN` |
| Port 443 reachable by members, and 80 and 443 from the internet | The network administrator | Members reach the Console over HTTPS in every case. With the bundled Caddy and Let's Encrypt, the standard steps also open 80 and 443 to the internet for the certificate; with `tls internal` or a proxy of your own (D-02), the members' route is enough | The `Caddyfile` |
| A client at the sign-in IdP | The IdP administrator | The redirect URI `https://<Console name>/oauth2/callback`. What else to tell each IdP is in [Set up how people sign in](../signin/overview.md) | The IdP keys in `.env` |
| Outbound access from the host | The network administrator | The image registry (`ghcr.io` by default, or your mirror) and the services the agents use. With no way out at all, see [Install into a closed network](../run/air-gapped.md) | `REGISTRY` |
| Allowing the host's address (when the other side has an allowlist) | The administrator of the corporate firewall or the SaaS | The host's outbound address (D-13) | Before the build |
| Somewhere to keep the backups | The storage administrator | Another volume or remote storage. The archives hold members' Claude sign-in data in plaintext, so restrict who can read it ([What the archive holds](../run/backup-restore.md#backup-contents)) | `backup.sh`'s `OUT_DIR` |
| A vault for the keys | Whoever runs the password vault or secret manager | A place kept apart from the data and the backups | `AF_MASTER_KEY` |

## What cannot change later

| What | What changing it means |
|---|---|
| `AF_MASTER_KEY` (D-09) | Lose it and the credentials stored encrypted under it are unreadable. A restore needs the same key |
| The absolute path of `DATA_DIR` (D-10) | It must be the same path inside and outside the Control Plane's container, and not under `/tmp`. A restore depends on its last directory name, so moving it is a procedure, not a settings change ([Settings with migration cost](../choose.md#settings-with-migration-cost)) |
| The version, once upgraded (D-14) | There is no downgrade. Going back means restoring the backup taken before the upgrade |

## What to decide

### The host

- [ ] The host's size, and the default memory cap per workspace (`WS_MEMORY`). To put a ceiling on what an administrator may set per workspace, `AF_MAX_WORKSPACE_MEM`
- [ ] `DOCKER_GID`, the host's docker group (`getent group docker | cut -d: -f3`; the helper fills it in). A wrong value gives permission denied on the docker socket
- [ ] Who may operate the host. Through the Docker socket the Control Plane is equivalent to root on the host ([Protect the compose host](../secure/controls.md#protect-the-compose-host))

### Names and the way in

- [ ] D-01 The Console's name (`PUBLIC_DOMAIN`, and `PUBLIC_BASE_URL` = `https://<PUBLIC_DOMAIN>`)
- [ ] D-02 How the certificate is obtained: Let's Encrypt (default), `tls internal` for a closed network, or terminated by a proxy of your own ([Whether to use `tls internal`](../install-decisions.md#whether-to-use-tls-internal)). With your own proxy, the `caddy` service is dropped and `backup.sh` stops only the Control Plane ([When your own proxy fronts it](../run/backup-restore.md#deployments-with-an-external-reverse-proxy))
- [ ] D-12 Whether to use preview subdomains (`AF_PREVIEW_DOMAIN`). You provide the wildcard DNS record and certificate, and a TLS endpoint that takes `*.<AF_PREVIEW_DOMAIN>` and passes it to the Control Plane with the original `Host`. The bundled `Caddyfile` serves the Console's name only and issues no wildcard certificate ([Put the preview domain on a separate domain](../secure/controls.md#put-the-preview-domain-on-a-separate-domain))

### Sign-in

- [ ] D-03 `AUTH`: `oauth` (the Control Plane signs people in) or `proxy` (an authentication gateway in front). It has no default; `.env.example` has `oauth`. An IdP that speaks only SAML goes behind a gateway with `proxy`. With `proxy` the Control Plane believes the email header (`AUTH_EMAIL_HEADER`), so the gateway must be the only way to it and must set that header itself: point DNS at the gateway, and do not leave the bundled Caddy reachable
- [ ] D-04 The IdPs: Google (`GOOGLE_OAUTH_CLIENT_ID`, `_SECRET`), OIDC IdPs (`AF_OIDC_PROVIDERS` and `AF_OIDC_<ID>_*`, any number), GitHub (`AF_GITHUB_ALLOWED_ORGS`, `GITHUB_OAUTH_CLIENT_ID`, `_SECRET`, `AF_GITHUB_ALLOWED_DOMAINS`). The keys are in step 3 of [Install Agent Fleet](../install.md#3-configure-the-sign-in-idp)
- [ ] D-05 The addresses and domains allowed to sign in (`AF_OAUTH_ALLOWED_EMAILS`, `AF_OAUTH_ALLOWED_DOMAINS`, `AF_OAUTH_ALLOWED_EMAILS_FILE`)
- [ ] D-06 The first deployment administrator (`SUPER_ADMIN_EMAILS`)
- [ ] D-07 Whether people not on a roster get in (`AF_PROVISION`; `.env.example` has `invite`)
- [ ] D-08 Whether to split tenants (after the build, in the Console's **Admin**)

### Data and keys

- [ ] D-09 `AF_MASTER_KEY` and `AF_COOKIE_SECRET` (at least 32 random bytes each; the helper generates them and prints the master key once). Put `AF_MASTER_KEY` in the vault
- [ ] D-10 `DATA_DIR` (default `/srv/agent-fleet/data`), owned by uid 1000 (the helper creates it, using `sudo` for that directory only). It holds the database, every member's home and Caddy's certificates
- [ ] D-11 When `backup.sh` runs, where it writes (`OUT_DIR`) and how many generations it keeps (`KEEP`, default 7). The Control Plane stays stopped while it archives, longer with large homes; workspaces keep running ([Back up and restore](../run/backup-restore.md#take-a-backup))

### Outbound traffic

- [ ] D-13 Whether to record or restrict the workspaces' outbound traffic. Workspaces leave from the host's address. To leave the proxy as the only way out, turn on the fence (four lines in `.env`, off by default; [Fence workspaces on Docker Compose](../secure/egress.md#restrict-workspace-traffic-on-docker-compose))

### Images

- [ ] D-14 Published images (`REGISTRY`, `VERSION`, `WS_IMAGE` as the release bundle ships them; the helper pulls them) or, for contributors, built from source. With no route to a registry, carry them in as a tar ([Install into a closed network](../run/air-gapped.md))

## On the day you build

1. Run the helper ([Start from a published release](install.md#1-start-from-a-published-release)), or the [same steps by hand](install.md#the-same-steps-by-hand). It leaves you at the next step with a running Control Plane
2. Check that `curl -s http://127.0.0.1:8099/healthz` on the host prints `ok`, and that a `SUPER_ADMIN_EMAILS` account can sign in at `https://<PUBLIC_DOMAIN>`
3. Start one workspace. Pulling `WS_IMAGE` beforehand (`docker pull`) spares the first person a wait of several minutes
4. Put the backup in cron (with your own proxy, the command in [When your own proxy fronts it](../run/backup-restore.md#deployments-with-an-external-reverse-proxy)), run it once, and check it as in [Check a backup](../run/backup-restore.md#verify-a-backup)
5. Keep a copy of `.env` apart from the data and the backups, and off the instance on ec2-single (the backup does not hold `.env` as long as it sits outside `DATA_DIR`, as shipped). Its secrets go in the vault
6. Look up the host's outbound address and hand it to whoever keeps the allowlists

## On a single EC2 instance

The ec2-single stack creates the instance, a data volume, an Elastic IP, a Route 53 A record and an instance role, and the same Docker Compose runs on it ([Deploy on a single EC2 instance](../aws-ec2-single.md)). The CloudShell installer asks the compose questions itself and generates the secrets into SSM; by hand you write `.env`. Prepare this on top of the compose items above.

| What | What to prepare |
|---|---|
| Permissions | The AWS CLI and IAM rights to deploy EC2, Route 53, IAM (the instance role) and CloudFormation, and to read the SSM parameter that names the AMI. The installer also writes SSM parameters and sends Run Command. Deleting an imported key pair also needs SSM rights ([When the key pair does not delete](../aws-ec2-single.md#when-the-key-pair-does-not-delete-and-the-stack-goes-deletefailed)) |
| A default VPC | The template names no VPC, so the instance goes into the region's default VPC |
| An SSH key (`PublicKey`), optional | Generated on your machine; only the public key goes into the stack. Without one, reach the instance with Session Manager |
| The zone (`HostedZoneName`) | An existing Route 53 public hosted zone that contains `Fqdn`, with the trailing dot (`example.com.`). The stack always writes the A record there. If public DNS for the domain is delegated elsewhere, add the record people actually look up there as well ([The DNS caveat](../aws-ec2-single.md#the-dns-caveat)) |
| A build machine (by hand only) | x86_64 (amd64) with Docker. The instance is amd64, and images built on an Apple Silicon Mac do not run on it |
| Who may SSH in (`SSHLocation`) | Your `<IP>/32`. The default is `0.0.0.0/0` |
| The size (`InstanceType`, `VolumeSizeGb`, `DataVolumeSizeGb`) | `t3.large`, a 30 GB root volume and a 50 GB data volume by default. On `t3.medium` lower `WS_MEMORY` (for example `2g`; [A small instance](../aws-ec2-single.md#a-small-instance)). `DATA_DIR` lives on the data volume |
| `Persistence` | `retain` (the default) keeps the data volume when the instance or the stack goes; `delete` deletes it with them |

On ec2-single these cannot change later either:

- **Deleting the stack deletes the instance.** With `Persistence=delete` the data volume goes too; with `retain` it stays, detached. Keep the backups off the instance either way (D-11), and expect a new outbound address after a rebuild: the Elastic IP goes with the stack
- **An update of the stack can replace the instance.** The AMI is looked up again on every update, and a newer one would replace the instance: the stack policy refuses such an update. Upgrade by re-running the installer, which does not update the stack, and take a backup before any stack update ([Protect the instance metadata](../aws-ec2-single.md#protect-the-instance-metadata))

## A filled-in example

An example filled in with fictional values. Write down what you decided in this shape.

| No. / item | Where | Variable | Example value |
|---|---|---|---|
| D-01 Console name | `.env` | `PUBLIC_DOMAIN` / `PUBLIC_BASE_URL` | `af.example.com` / `https://af.example.com` |
| D-02 Certificate | `Caddyfile` | | Let's Encrypt (as shipped) |
| Host | `.env` | `DOCKER_GID` / `WS_MEMORY` | `<from getent group docker>` / `5g` (default) |
| D-03 Sign-in | `.env` | `AUTH` | `oauth` |
| D-04 IdP | `.env` | `AF_OIDC_PROVIDERS` / `AF_OIDC_ENTRA_ISSUER` / `AF_OIDC_ENTRA_CLIENT_ID` / `AF_OIDC_ENTRA_TRUST` | `entra` / `https://login.microsoftonline.com/<tenant GUID>/v2.0` / `<application ID>` / `issuer` |
| D-05 Allowed | `.env` | `AF_OAUTH_ALLOWED_DOMAINS` | `example.co.jp` |
| D-06 Administrator | `.env` | `SUPER_ADMIN_EMAILS` | `admin@example.co.jp` |
| D-07 Admission | `.env` | `AF_PROVISION` | `invite` |
| D-10 Data | `.env` | `DATA_DIR` | `/srv/agent-fleet/data` (default) |
| D-11 Backups | cron | `OUT_DIR` / `KEEP` | `/mnt/backups` / `14` |
| D-12 Preview | `.env` | `AF_PREVIEW_DOMAIN` | empty (not used) |
| D-13 Fence | `.env` | `AF_EGRESS_DOCKER_GATEWAY` | empty (off) |
| D-14 Version | `.env` | `REGISTRY` / `VERSION` / `WS_IMAGE` | `ghcr.io/k-k1/agent-fleet` / `<release version>` / `ghcr.io/k-k1/agent-fleet/workspace:<release version>` |
| D-09 Secrets | `.env` | `AF_MASTER_KEY` / `AF_COOKIE_SECRET` / `AF_OIDC_ENTRA_CLIENT_SECRET` | The generated values (never written on this page). Vault holding the copy: `<vault name>` |

## Related

- [Install Agent Fleet](../install.md)
- [Deploy with Docker Compose](install.md)
- [Deploy on a single EC2 instance](../aws-ec2-single.md)
- [Deployment decisions](../../ref/deploy-decisions.md)
- [Choose where to deploy](../choose.md)
