---
audience: "operators, deployment administrators, and contributors preparing a new deployment"
search_keywords: "prepare, preparation, checklist, prerequisites, requirements"
source_of_truth: "for the knob names, `deploy/compose/.env.example`, `deploy/aws/ecs/cfn/*.yaml`, `deploy/gcp/gke/variables.tf` and `deploy/kubernetes/overlays/gke/cp.env`"
---

# Deployment decisions

English | [日本語](deploy-decisions.ja.md)

Use the D-01 through D-14 checklist to plan a new deployment. The same identifiers appear in the preparation guides for [Docker Compose](../operate/compose/prepare.md), [ECS](../operate/aws-ecs/prepare.md), and [Kubernetes](../operate/kubernetes/prepare.md). The **Details** column links to guidance on each choice.

## Change impact

| Indicator | Meaning |
|---|---|
| ○ | The setting can change. Some changes require work in another system, such as the IdP. |
| △ | The setting can change, with additional work such as notifying members or rebuilding components. |
| × | Changing the setting requires rebuilding the deployment. This indicator also covers values that cannot be recovered if lost. |

## Deployment checklist

| ID | Decision | Options and defaults | Change impact | Details |
|---|---|---|:--:|---|
| D-01 | Console domain and DNS provider | Use one name that resolves in public DNS. Internal DNS is sufficient for a private Compose deployment using `tls internal`. | △ | [Install Agent Fleet](../operate/install.md), [Register the redirect URI](../operate/signin/overview.md#register-the-redirect-uri) |
| D-02 | TLS certificate source | The default is automatic issuance from a public CA. Compose also supports a self-signed certificate (`tls internal`, no public DNS required) or TLS termination at an upstream proxy. | ○ | [TLS certificate options](../operate/install-decisions.md#tls-certificate-options) |
| D-03 | Authentication handler | The recommended option is the Control Plane (`oauth`). Compose also supports an upstream authentication gateway (`proxy`). | ○ | [Install Agent Fleet](../operate/install.md) |
| D-04 | Identity providers and client registration owners | Choose any number of Google, OIDC (Entra ID, Okta, Keycloak, Auth0, Cognito, GitLab), and GitHub providers. | ○ | [Set up how people sign in](../operate/signin/overview.md) |
| D-05 | Email and domain allowlists | Ensure the first deployment administrator can sign in using their selected method. With empty email allowlists and no invitations, Google and OIDC deny access even to this administrator. GitHub uses the allowed organizations. | ○ | [Install Agent Fleet](../operate/install.md) |
| D-06 | First deployment administrator | Specify an email address. | ○ | [Install Agent Fleet](../operate/install.md) |
| D-07 | Access for users absent from member lists and tenant auto-join domains | With `invite`, these users are denied access. With `auto`, users who pass the allowlist join the default tenant. | ○ | [Provisioning modes](../operate/install-decisions.md#provisioning-modes) |
| D-08 | Number of tenants | Use one tenant (default) or multiple tenants. | ○ | [Tenant isolation](../operate/install-decisions.md#tenant-isolation) |
| D-09 | `AF_MASTER_KEY` generation and backup | Generate the key and store a copy apart from deployment data in a password vault or secret manager. The storage location can change. The key value is fixed and cannot be recovered if lost. | × | [Handle the deployment keys](../operate/secure/deployment-keys.md) |
| D-10 | Data location and retention after deployment removal | The options depend on the target. | Target-dependent | [Settings by deployment target](#settings-by-deployment-target) |
| D-11 | Backup method | The options depend on the target. | ○ | [Settings by deployment target](#settings-by-deployment-target) |
| D-12 | Preview subdomains and their domain | Preview subdomains are disabled by default. Choose a separate registrable domain (recommended) or a sibling of the Console domain. | △ | [Put the preview domain on a separate domain](../operate/secure/controls.md#put-the-preview-domain-on-a-separate-domain) |
| D-13 | Egress IP address, logging, and restrictions | The options depend on the target. | △ | [Control outbound traffic](../operate/secure/egress.md) |
| D-14 | Image registry and version | Use the public registry or your own registry. Upgrade to move to a newer version. To return to an earlier version, restore the pre-upgrade backup. | △ | [Upgrade](../operate/run/upgrade.md) |

### Domain and key requirements

- Finalize D-01 before asking the IdP administrator to register `https://<domain>/oauth2/callback`. If the domain changes, update the redirect URI, certificate, DNS, and URLs distributed to members, including tenant-specific `/login/<slug>` URLs.
- Keep the D-09 key for backup restores. Losing it permanently prevents access to credentials encrypted with that key.

## Settings by deployment target

Docker Compose and `ec2-single` use the same `.env` variables. For `ec2-single`, also set the stack's `Fqdn` for D-01. Kubernetes settings apply to GKE and use Terraform variables and the overlay's `cp.env`.

| ID | Docker Compose | ECS | Kubernetes (GKE) |
|---|---|---|---|
| D-01 | Set `PUBLIC_DOMAIN` and `PUBLIC_BASE_URL`. Manage A and AAAA records with any DNS provider. Set `Fqdn` and `HostedZoneName` on the ec2-single stack. | Set `Fqdn` and `HostedZoneId` on `30-ingress` (Route 53 in the same account). | Set Terraform's `fqdn` and `dns_zone` (Cloud DNS in the same project), and `PUBLIC_DOMAIN` and `PUBLIC_BASE_URL` in `cp.env`. |
| D-02 | Use `COMPOSE_PROFILES` to enable bundled Caddy and configure the `Caddyfile`. The standard procedure exposes ports 80 and 443. | ACM issues the certificate using DNS validation. No certificate source selection is required. | Certificate Manager issues the certificate. No certificate source selection is required. |
| D-03 | Set `AUTH`. | Set `AuthMode` to `oauth`, the only supported value. | Set `AUTH` in `cp.env`. |
| D-04 | Set `GOOGLE_OAUTH_CLIENT_ID` and `GOOGLE_OAUTH_CLIENT_SECRET` for Google. Set `AF_OIDC_*`, `AF_GITHUB_*`, and `GITHUB_OAUTH_*` as applicable. | Set `GoogleClientId`, `Oidc*` (at most one OIDC IdP), and `Github*` as applicable. Store client secrets in SSM (`/af-cp/…`). | Set client IDs in `cp.env` and client secrets in the Secret `af-cp-secrets`. |
| D-05 | Set `AF_OAUTH_ALLOWED_EMAILS`, `AF_OAUTH_ALLOWED_DOMAINS`, or `AF_OAUTH_ALLOWED_EMAILS_FILE` as applicable. | Set `AllowedEmails` and `AllowedDomains` as applicable. | Set `AF_OAUTH_ALLOWED_*` in `cp.env`. |
| D-06 | Set `SUPER_ADMIN_EMAILS`. | Set `SuperAdminEmails`. | Set `SUPER_ADMIN_EMAILS` in `cp.env`. |
| D-07 | Set `AF_PROVISION`. | Set `AfProvision` (default: `invite`). | Add `AF_PROVISION` to `cp.env`. The supplied file omits it, which defaults to `auto`. |
| D-08 | Use **Admin** in the Console. | Use **Admin** in the Console. | Use **Admin** in the Console. |
| D-09 | Set `AF_MASTER_KEY` in `.env` and keep a copy in the vault. | Set SSM `/af-cp/master-key` and keep a copy in the vault. | Set the key in the Secret `af-cp-secrets` and keep a copy in the vault. |
| D-10 | Set `DATA_DIR`. Moving its absolute path requires [migration](../operate/choose.md#settings-with-migration-cost). | Set `Persistence` on `10-data`. See [Data retention](../operate/aws-ecs/cost.md#data-retention). | Choose `project_id`, `region`, `node_zones`, and `name_prefix` when you [prepare the deployment](../operate/kubernetes/prepare.md). Data resides in Cloud SQL and on the Control Plane disk (`af-cp-data`). The cluster creates per-member volumes from the Terraform-managed StorageClass (`reclaimPolicy: Delete`). |
| D-11 | Schedule `backup.sh`. See [Back up and restore](../operate/run/backup-restore.md). | Back up EFS and RDS with `Persistence=retain`. See [Back up and restore EFS](../operate/aws-ecs/backup.md). | Set Terraform's `sql_backup_retention_days` and configure a separate snapshot schedule for `af-cp-data`. Member homes are outside the [backup scope](../operate/kubernetes/backup.md#backup-scope). |
| D-12 | Set `AF_PREVIEW_DOMAIN` and provide a wildcard DNS record and certificate. | Set `PreviewDomain` and `PreviewHostedZoneId`. | Set Terraform's `preview_domain` within `dns_zone`, and `AF_PREVIEW_DOMAIN` in `cp.env`. |
| D-13 | Egress uses the host's IP address. See [Restrict workspace traffic on Docker Compose](../operate/secure/egress.md#restrict-workspace-traffic-on-docker-compose) for logging and restrictions. | Set `EgressRoute` and `NatEipAllocationId` on `00-network`. For the gateway, set `GatewayEipAllocationId` and `GatewayEipAddress`. | Egress uses the static IP address of the Cloud NAT created by Terraform. Logging is supported. Traffic restrictions cannot be enforced. See [Controls by deployment type](../operate/secure/egress.md#controls-by-deployment-type). |
| D-14 | Set `REGISTRY`, `VERSION`, and `WS_IMAGE` for workspaces. | Set `ImageTag` to the shared Control Plane and workspace version and push the images to ECR. | Set Control Plane images in `images:` in `kustomization.yaml`, and the Terraform `workspace_image` for workspaces. Use `artifact_registry_repository` for your own registry. |

Most settings in this table are unnecessary for the native package or personal use on WSL or Mac, which serve one user on `127.0.0.1`.

## Related

- [Settings reference](settings.md)
- [Deployment targets](deploy-targets.md)
- [Choose where to deploy](../operate/choose.md)
