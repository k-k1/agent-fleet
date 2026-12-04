---
audience: "whoever stands up a new deployment (operator, deployment administrator), and the people they ask to prepare parts of it"
search_keywords: "prepare, preparation, checklist, prerequisites, requirements"
source_of_truth: "for the knob names, `deploy/compose/.env.example`, `deploy/aws/ecs/cfn/*.yaml`, `deploy/gcp/gke/variables.tf` and `deploy/kubernetes/overlays/gke/cp.env` (a contradiction is a bug in this page)"
---

# Deployment decisions — the list every target shares

English | [日本語](deploy-decisions.ja.md)

What to decide before standing up a deployment, numbered the same way for every target (D-01 and so on).
The per-target preparation pages, [Prepare a Docker Compose deployment](../operate/compose/prepare.md), [Prepare an ECS deployment](../operate/aws-ecs/prepare.md) and [Prepare a Kubernetes deployment](../operate/kubernetes/prepare.md), refer to items by these numbers.
How to choose is on the page in each row's "Details" column; this table does not repeat it.

## Can it change later

| Mark | Meaning |
|---|---|
| ○ | It can change later (sometimes with work on the other side, such as at the IdP) |
| △ | It can change, but it brings notices to other people or rebuilding along with it |
| × | It cannot change without rebuilding the deployment. Things that cannot be recovered once lost are here too |

## The decisions

| No. | Decide | Options and default | Later | Details |
|---|---|---|:--:|---|
| D-01 | The Console's domain, and where its DNS is managed | One name, resolvable in public DNS (internal DNS is enough for a closed compose with `tls internal`) | △ | [Install Agent Fleet](../operate/install.md), [Set up how people sign in](../operate/signin/overview.md#register-the-redirect-uri) |
| D-02 | How the certificate is obtained | Automatically from a public CA (default). On compose, also self-signed (`tls internal`, no public DNS needed) or terminated by a proxy in front | ○ | [Whether to use `tls internal`](../operate/install-decisions.md#whether-to-use-tls-internal) |
| D-03 | Who does the sign-in | The Control Plane itself (`oauth`, recommended). On compose, also an authentication gateway in front (`proxy`) | ○ | [Install Agent Fleet](../operate/install.md) |
| D-04 | Which IdPs, and who creates their clients | Google, OIDC (Entra ID, Okta, Keycloak, Auth0, Cognito, GitLab), GitHub. Any number of them | ○ | [Set up how people sign in](../operate/signin/overview.md) |
| D-05 | The addresses and domains allowed to sign in | On a new deployment, the first deployment administrator passes with the method they will use. With every email allowlist empty and nobody invited, not even they get in through Google or OIDC (GitHub is decided by the allowed organizations) | ○ | [Install Agent Fleet](../operate/install.md) |
| D-06 | The first deployment administrator | An email address | ○ | [Install Agent Fleet](../operate/install.md) |
| D-07 | Whether people on no roster and in no tenant's auto-join domain get in | `invite` (they do not), `auto` (whoever passes the allowlist joins the default tenant) | ○ | [`AF_PROVISION`: `invite` or `auto`](../operate/install-decisions.md#afprovision-invite-or-auto) |
| D-08 | Whether to split tenants | One (default), several | ○ | [One tenant, or several](../operate/install-decisions.md#one-tenant-or-several) |
| D-09 | Generating `AF_MASTER_KEY`, and where its copy is kept | A vault separate from the data (a password vault or secret manager). The vault can move; the key's value cannot change, and once lost it is gone | × | [Handle the deployment keys](../operate/secure/deployment-keys.md) |
| D-10 | Where the data lives, and whether it survives removing the deployment | Differs by target (table below) | Depends on the target | Each cell of the table below |
| D-11 | How backups are taken | Differs by target (table below) | ○ | Each cell of the table below |
| D-12 | Whether to use preview subdomains, and on which domain | Not used (default), a registrable domain other than the Console's (recommended), a sibling of the Console | △ | [Put the preview domain on a separate domain](../operate/secure/controls.md#put-the-preview-domain-on-a-separate-domain) |
| D-13 | Which address outbound traffic leaves from, and whether it is recorded and restricted | Differs by target (table below) | △ | [Control outbound traffic](../operate/secure/egress.md) |
| D-14 | Where images come from, and which version | The public registry, your own registry. Moving to a newer version is an upgrade; going back means restoring the backup taken before it | △ | [Upgrade](../operate/run/upgrade.md) |

- D-01 fixes the redirect URI you register at the IdP (`https://<domain>/oauth2/callback`). Ask the IdP's administrator only after it is decided
- D-01 is more than a setting. Changing it means redoing the IdP's redirect URI, the certificate and DNS, and the URLs members were given (including each tenant's `/login/<slug>`)
- Lose the D-09 key and the credentials stored encrypted under it are permanently unreadable. A restore from backup needs the same key

## Where each target sets it

The compose column holds `.env` variables. A single EC2 instance (ec2-single) uses the same `.env`, and D-01 also goes into the stack's `Fqdn`.
The Kubernetes column is for GKE: Terraform variables, and the overlay's `cp.env`.

| No. | compose | ECS | Kubernetes (GKE) |
|---|---|---|---|
| D-01 | `PUBLIC_DOMAIN`, `PUBLIC_BASE_URL`. The A / AAAA records can be managed anywhere. The ec2-single stack takes `Fqdn` and `HostedZoneName` | `30-ingress`'s `Fqdn`, `HostedZoneId` (Route 53 in the same account) | Terraform's `fqdn`, `dns_zone` (Cloud DNS in the same project). `PUBLIC_DOMAIN`, `PUBLIC_BASE_URL` in `cp.env` |
| D-02 | The `Caddyfile`. The standard steps make ports 80 and 443 reachable from outside | ACM issues it with DNS validation (nothing to decide) | Certificate Manager issues it (nothing to decide) |
| D-03 | `AUTH` | `AuthMode` (`oauth` only) | `AUTH` in `cp.env` |
| D-04 | `GOOGLE_OAUTH_*`, `AF_OIDC_*`, `AF_GITHUB_*`, `GITHUB_OAUTH_*` | `GoogleClientId`, `Oidc*` (one OIDC IdP at most), `Github*`. Client secrets in SSM (`/af-cp/…`) | The IDs in `cp.env`, client secrets in the Secret `af-cp-secrets` |
| D-05 | `AF_OAUTH_ALLOWED_EMAILS`, `AF_OAUTH_ALLOWED_DOMAINS`, `AF_OAUTH_ALLOWED_EMAILS_FILE` | `AllowedEmails`, `AllowedDomains` | `AF_OAUTH_ALLOWED_*` in `cp.env` |
| D-06 | `SUPER_ADMIN_EMAILS` | `SuperAdminEmails` | `SUPER_ADMIN_EMAILS` in `cp.env` |
| D-07 | `AF_PROVISION` | `AfProvision` (default `invite`) | Add `AF_PROVISION` to `cp.env` (the shipped `cp.env` has none, and without it the default is `auto`) |
| D-08 | **Admin** in the Console | **Admin** in the Console | **Admin** in the Console |
| D-09 | `AF_MASTER_KEY` in `.env`, with a copy in the vault | SSM `/af-cp/master-key`, with a copy in the vault | The Secret `af-cp-secrets`, with a copy in the vault |
| D-10 | `DATA_DIR` (moving its absolute path is a procedure; [What is painful to change later](../operate/choose.md#what-is-painful-to-change-later)) | `10-data`'s `Persistence` ([Decide whether data survives](../operate/aws-ecs/cost.md#decide-whether-data-survives)) | The Cloud SQL instance Terraform creates, and the Control Plane's disk (`af-cp-data`). Per-member volumes are created by the cluster from the StorageClass Terraform creates (`reclaimPolicy: Delete`) |
| D-11 | Run `backup.sh` on a schedule ([Back up and restore](../operate/run/backup-restore.md)) | EFS and RDS backups under `Persistence=retain` ([Back up and restore EFS](../operate/aws-ecs/backup.md)) | Terraform's `sql_backup_retention_days`; give the Control Plane's disk (`af-cp-data`) a snapshot schedule separately. Homes are not backed up ([Back up and restore](../operate/kubernetes/backup.md#what-has-to-survive)) |
| D-12 | `AF_PREVIEW_DOMAIN`. You provide the wildcard DNS name and certificate | `PreviewDomain`, `PreviewHostedZoneId` | Terraform's `preview_domain` (inside `dns_zone`), `AF_PREVIEW_DOMAIN` in `cp.env` |
| D-13 | The host's address. Recording and restricting: [Fence workspaces on Docker Compose](../operate/secure/egress.md#fence-workspaces-on-docker-compose) | `00-network`'s `EgressRoute`, `NatEipAllocationId`, and `GatewayEipAllocationId` with `GatewayEipAddress` for the gateway | The static address of the Cloud NAT Terraform creates. Recording works; restricting cannot be enforced ([What it can hold](../operate/secure/egress.md#what-it-can-hold)) |
| D-14 | `REGISTRY`, `VERSION`, and `WS_IMAGE` for workspaces | `ImageTag` (the same version for the Control Plane and workspaces), pushed to ECR | The Control Plane in `images:` of `kustomization.yaml`, workspaces in Terraform's `workspace_image`; `artifact_registry_repository` for your own registry |

The native package and personal use on WSL or a Mac serve one person on `127.0.0.1`, so most of this table does not apply to them.

## Related

- [Settings — where things are configured](settings.md): what each variable means
- [Deployment targets](deploy-targets.md): what each target can do
- [Choose where to deploy](../operate/choose.md)
