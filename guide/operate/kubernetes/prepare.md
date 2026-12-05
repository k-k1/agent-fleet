---
audience: "Deployment administrators preparing Kubernetes deployments on GKE Standard or another cluster, and the Google Cloud, DNS, and IdP administrators supporting them"
search_keywords: "preparation, checklist, prerequisites, requirements, worksheet, terraform.tfvars, cp.env"
source_of_truth: "`deploy/gcp/gke/variables.tf`, `deploy/gcp/gke/terraform.tfvars.example`, and `deploy/kubernetes/overlays/gke/`"
---

# Prepare a Kubernetes deployment

English | [日本語](prepare.ja.md)

Before building a Kubernetes deployment, coordinate prerequisites with the relevant administrators, identify settings that require a rebuild to change, and collect configuration values.
When the checklist is complete, follow [Build on GKE](gke.md) or see [Preparation for other clusters](#preparation-for-other-clusters).

> [!WARNING]
> **The Kubernetes deployment is a preview.** It has been accepted on GKE Standard and is not yet supported for production ([Kubernetes deployment overview](overview.md)).

## Deployment checklist

1. Choose the domain and arrange the Google Cloud project, DNS zone, disk quota, and IdP client.
2. Finalize the settings that require rebuilding the deployment to change.
3. Record the values for `terraform.tfvars`, the overlay's `cp.env`, and the Secret.
4. On deployment day, configure Control Plane disk backups and share the outbound IP address with the allowlist owners.

The numbers on the items (D-01 and so on) are those in [Deployment decisions](../../ref/deploy-decisions.md); how to choose is reached from there.

## Prerequisite resources

The domain determines the DNS records, certificate, and redirect URI. After choosing the domain (D-01), allow time for the relevant administrators to prepare the resources.

| Resource | Owner | Request | Used by |
|---|---|---|---|
| Dedicated Google Cloud project and administrator access | Google Cloud administrator | Enable billing and grant project administrator access. See [Prepare the GKE project](gke.md#1-prepare-the-project-once) for the required APIs. | `project_id`, `region` |
| Public Cloud DNS managed zone in the project | DNS administrator | Delegate the zone containing the Console name (D-01) from the parent domain so the certificate authorization records resolve publicly. Place preview subdomains (D-12) in this zone. | `dns_zone` |
| Regional Persistent Disk SSD quota increase | Google Cloud administrator | A new project's 500 GB cannot accommodate a second workspace node with the default profile. Estimate the required quota using [Disk quota (GKE)](overview.md#disk-quota-gke). | Before the first `apply` |
| Terraform state bucket | Google Cloud administrator | Enable versioning. Grant `roles/storage.objectAdmin` on the bucket to the Terraform operator so Terraform can create and remove the state lock. | `terraform init` |
| Artifact Registry repository (if you do not use public images) | Google Cloud administrator | Push the release versions of the `control-plane` and `workspace` images. | `artifact_registry_repository` |
| Sign-in IdP client | IdP administrator | Set the redirect URI to `https://<Console name>/oauth2/callback`. See [Configure sign-in](../signin/overview.md) for additional settings for each IdP. | Client IDs in `cp.env`, client secrets in `af-cp-secrets` |
| Outbound IP approval (for destinations that use an allowlist) | Corporate firewall or SaaS administrator | Allow the Cloud NAT address created by Terraform (D-13). The address becomes available after `apply`. | After `apply` and before testing allowlisted services |
| Key storage | Secret store administrator | Provide a location separate from the database and its backups (P14). | `AF_MASTER_KEY` |

## Settings that require a rebuild

| Setting | Impact or requirement |
|---|---|
| Google Cloud project and region | Create a separate deployment and migrate the data. |
| `name_prefix` | The prefix applies to resource names and the two namespaces (`<prefix>-cp` and `<prefix>-ws`). Use 3–16 lowercase letters, digits, or hyphens. Start with a letter and end with a letter or digit. Use a unique prefix for each deployment in the project (P8). |
| `node_cidr`, `pod_cidr`, `service_cidr`, `control_plane_cidr`, `private_service_access_cidr` | These ranges cannot change after cluster creation. Keep all five within RFC 1918 or `100.64.0.0/10`. The first four are covered by P15. Before the first `apply`, check for overlaps with corporate networks and networks reached through VPN or peering. |
| `zonal_cluster` | Changing this setting replaces the cluster. Moving an existing deployment requires a rebuild. See [Small trial profile](gke.md#small-trial-profile). |
| `AF_MASTER_KEY` (D-09) | Losing this key makes encrypted credentials unreadable. A restore or a new cluster requires the same key. |

## Configuration settings

### Deployment profile and sizing

- [ ] The defaults (a regional cluster, nodes in two zones, Cloud SQL `REGIONAL`) or the small profile for a trial, which gives up high availability ([Small trial profile](gke.md#small-trial-profile))
- [ ] The zones in that region (`node_zones`, required). A zonal cluster takes exactly one. `workspace_max_nodes` is a limit per zone
- [ ] The workspace nodes (`workspace_machine_type`, `workspace_max_nodes`, `workspace_boot_disk_gb`). A workspace pod's limits must fit on one node
- [ ] The default disk sizes of a new workspace (`AF_K8S_HOME_GIB`, `AF_K8S_STATE_GIB` in `cp.env`; 50 and 5 GiB when unset). They count against the quota above
- [ ] When GKE may upgrade nodes (`maintenance_window`). An upgrade cuts the running workspaces ([Replace nodes and recover workspaces](nodes.md))
- [ ] Know that workspaces here have no browser features ([Browser feature limitations](overview.md#browser-feature-limitations))

### Domains and ingress

- [ ] D-01 The Console's name (`fqdn` in Terraform, and `PUBLIC_DOMAIN`, `PUBLIC_BASE_URL` in `cp.env`) and the zone that holds it (`dns_zone`). Write `fqdn` without a trailing dot
- [ ] D-02 Nothing to decide: Certificate Manager issues the certificate with DNS authorization in `dns_zone`
- [ ] D-12 Decide whether to enable preview subdomains
- [ ] Set `preview_domain` in `terraform.tfvars` and `AF_PREVIEW_DOMAIN` in `cp.env` to the same value without a trailing dot, or leave both empty
- [ ] Choose the network from which to run `terraform apply` and `kubectl`

Both bundled examples set a preview value. The standard Terraform configuration uses the same `dns_zone`. To use a separate registrable domain for stronger isolation, extend Terraform to handle a second DNS zone.

The first `terraform apply` creates the VPC and connects to the cluster endpoint in the same run. For this single-apply procedure, deploy with the public endpoint and list the source addresses in `authorized_networks`. The default is empty, allowing no access. Exclude the pod address range.

To use `enable_private_endpoint` on the initial deployment, provision the VPC and a route into it first. A single `apply` cannot prepare that access.

### Sign-in

- [ ] D-03 `AUTH` in `cp.env` (`oauth` as shipped)
- [ ] D-04 The IdPs. The client IDs go in `cp.env`; the client secrets go in the Secret `af-cp-secrets`
- [ ] D-05 The addresses and domains allowed to sign in (`AF_OAUTH_ALLOWED_*` in `cp.env`). On a new deployment, the first deployment administrator must pass with the method they will use; for GitHub, `AF_GITHUB_ALLOWED_ORGS` is what turns it on ([Set up how people sign in](../signin/overview.md))
- [ ] D-06 The first deployment administrator (`SUPER_ADMIN_EMAILS` in `cp.env`)
- [ ] D-07 Whether people on no roster and in no tenant's auto-join domain get in. The shipped `cp.env` has no `AF_PROVISION`, and without it the default is `auto`: to turn such people away, add `AF_PROVISION=invite` ([`AF_PROVISION`: `invite` or `auto`](../install-decisions.md#provisioning-modes))
- [ ] D-08 Whether to split tenants (after the build, in the Console's **Admin**)

### Data and keys

- [ ] D-09 Generate `AF_MASTER_KEY` and `AF_COOKIE_SECRET`, put them in the Secret `af-cp-secrets`, and put `AF_MASTER_KEY` in the vault
- [ ] D-10 The database (Cloud SQL; `sql_tier`, `sql_availability_type`) and the Control Plane's disk `af-cp-data` (20 GiB). Every disk is made by the StorageClass Terraform creates, with `reclaimPolicy: Delete`: deleting a claim deletes its disk ([Tear down a GKE deployment](teardown.md))
- [ ] D-11 How many days of database backups and point-in-time recovery (`sql_backup_retention_days`, 1–7, default 7), and a snapshot schedule for `af-cp-data` after the first start. The two run at different moments; a backup consistent across both is taken with the Control Plane stopped. Members' homes are not backed up ([Backup scope](backup.md#backup-scope))

### Outbound traffic

- [ ] D-13 Identify the Cloud NAT static IP address used by workspaces for outbound traffic
- [ ] If archiving is required, enable `egress_archive` and add Terraform's `egress_archive_env` to `cp.env`

See [Egress capabilities and limits](../secure/egress.md#controls-by-deployment-type) for what GKE can log. GKE does not enforce egress restrictions.

[Archiving to Cloud Storage](gke.md#archive-egress-events-optional) is a separate setting. The archive stores the per-connection events received by the Control Plane. The standard GKE configuration has no event sender, so enabling the archive alone does not record connections.

### Images

- [ ] D-14 Set the Control Plane image version under `images:` in the overlay's `kustomization.yaml`
- [ ] Set the workspace image version in `workspace_image`

The bundled examples use Artifact Registry for both images.

| Image source | Configuration |
|---|---|
| Public images | Remove `newName`. Set `workspace_image` to `ghcr.io/k-k1/agent-fleet/workspace:<release version>` and set `artifact_registry_repository` to `null`. |
| Administrator-provided repository | Set `newName`, `workspace_image`, and `artifact_registry_repository` for that repository. |

## Deployment-day tasks

1. Right after `apply`, read the outbound address (`$TF output -raw nat_address`, with `TF` from [Build on GKE](gke.md#shell-variables)) and hand it to whoever keeps the allowlists. Check the services behind those allowlists (an IdP among them) once it is in.
2. Check that the certificate is `ACTIVE`, that `https://<fqdn>` opens, and that a `SUPER_ADMIN_EMAILS` account can sign in. To start a workspace in step 8 of [Build on GKE](gke.md#8-verify-the-deployment), add the account to a tenant first.
3. Keep `terraform.tfvars` and the overlay copy in your own repository or vault, not in a clone of this one ([Store the overlay outside the repository](gke.md#store-the-overlay-outside-the-repository)).
4. Give `af-cp-data` its snapshot schedule ([Schedule snapshots](backup.md#schedule-snapshots)).

## Preparation for other clusters

On other clusters, provision the resources that Terraform supplies on GKE. See [Deploy on a Kubernetes cluster outside GKE](other-clusters.md).

- Verify the [cluster prerequisites](overview.md#prerequisites) that apply. P7 and the state bucket in P13 are specific to GKE.
- Provide Postgres and its backups, a DNS zone and certificate, Control Plane ingress, a StorageClass, and an outbound route. Set the database DSN as `AF_DATABASE_URL` in `af-cp-secrets`.
- The base manifests do not include a Control Plane ingress policy. Before applying the overlay, restrict ingress as described in [step 3 of the deployment procedure](other-clusters.md#deployment-procedure).

Missing prerequisites can prevent the Control Plane from starting or functioning, or leave it running without workspace isolation. Verify workspace isolation separately.

The configuration choices on this page still apply. There is no `terraform.tfvars`. Set sign-in, keys, and member admission in `cp.env` and the Secret. Set the Control Plane image in `kustomization.yaml` and the workspace image in `workspaceImage` in `deployment.yaml`.

## Example worksheet

An example filled in with fictional values. Write down what you decided in this shape.

| No. / item | Where | Setting | Example value |
|---|---|---|---|
| Project and region | `terraform.tfvars` | `project_id` / `region` | `<project ID>` / `asia-northeast1` |
| Prefix | `terraform.tfvars` | `name_prefix` | `af-trial` |
| Ranges | `terraform.tfvars` | `node_cidr` / `pod_cidr` / `service_cidr` | `10.10.0.0/20` / `10.20.0.0/14` / `10.24.0.0/20` (defaults) |
| Shape | `terraform.tfvars` | `node_zones` / `zonal_cluster` / `sql_availability_type` | `["asia-northeast1-a", "asia-northeast1-b"]` / `false` / `REGIONAL` (defaults) |
| D-01 Console name | `terraform.tfvars`, `cp.env` | `fqdn` / `dns_zone` / `PUBLIC_DOMAIN` / `PUBLIC_BASE_URL` | `af.example.com` / `<zone name>` / `af.example.com` / `https://af.example.com` |
| D-12 Preview | `terraform.tfvars`, `cp.env` | `preview_domain` / `AF_PREVIEW_DOMAIN` | empty / empty (not used) |
| D-04 IdP | `cp.env` | `AF_OIDC_PROVIDERS` / `AF_OIDC_ENTRA_ISSUER` / `AF_OIDC_ENTRA_CLIENT_ID` / `AF_OIDC_ENTRA_TRUST` | `entra` / `https://login.microsoftonline.com/<tenant GUID>/v2.0` / `<application ID>` / `issuer` |
| D-05 Allowed | `cp.env` | `AF_OAUTH_ALLOWED_DOMAINS` | `example.co.jp` |
| D-06 Administrator | `cp.env` | `SUPER_ADMIN_EMAILS` | `admin@example.co.jp` |
| D-07 Admission | `cp.env` | `AF_PROVISION` | `invite` (added) |
| D-11 Database backups | `terraform.tfvars` | `sql_backup_retention_days` | `7` (default) |
| D-14 Version | `kustomization.yaml`, `terraform.tfvars` | `newTag` (the `newName` line deleted) / `artifact_registry_repository` / `workspace_image` | `<release version>` / `null` / `ghcr.io/k-k1/agent-fleet/workspace:<release version>` |
| D-09 Secrets | Secret `af-cp-secrets` | `AF_MASTER_KEY` / `AF_COOKIE_SECRET` / `AF_OIDC_ENTRA_CLIENT_SECRET` | The generated values (never written on this page). Vault holding the copy: `<vault name>` |

## Related

- [Build on GKE](gke.md)
- [Kubernetes deployment overview](overview.md)
- [Deploy on a Kubernetes cluster outside GKE](other-clusters.md)
- [Deployment decisions](../../ref/deploy-decisions.md)
- [Choose where to deploy](../choose.md)
