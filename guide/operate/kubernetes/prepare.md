---
audience: "deployment administrators standing up a new deployment on Kubernetes (GKE Standard, or another cluster), and the people they ask to prepare parts of it (Google Cloud, DNS and IdP administrators)"
search_keywords: "preparation, checklist, prerequisites, requirements, worksheet, terraform.tfvars, cp.env"
source_of_truth: "`deploy/gcp/gke/variables.tf`, `deploy/gcp/gke/terraform.tfvars.example` and `deploy/kubernetes/overlays/gke/` (a contradiction is a bug in this page)"
---

# Prepare a Kubernetes deployment

English | [日本語](prepare.ja.md)

Before you build on GKE, check on one page what to ask other people for, what cannot change later, and what to decide.
When everything is filled in, go on to the steps in [Build on GKE](gke.md). On another cluster, read [On another cluster](#on-another-cluster) below.

> [!WARNING]
> **The Kubernetes deployment is a preview.** It has been accepted on GKE Standard and is not yet supported for production ([The Kubernetes deployment at a glance](overview.md)).

## How it works

| What you do | What happens |
|---|---|
| Decide the domain and ask other people to prepare their parts | The project, the DNS zone, the disk quota and the IdP client are ready by the day you build |
| Decide first what cannot change later | Nothing has to be rebuilt |
| Fill in the checklist | The values for `terraform.tfvars`, the overlay's `cp.env` and the Secret are ready |
| On the day you build, do what can only be done that day | Backups of the Control Plane's disk run, and the outbound address reaches whoever keeps the allowlists |

The numbers on the items (D-01 and so on) are those in [Deployment decisions](../../ref/deploy-decisions.md); how to choose is reached from there.

## Ask for these first

These need someone else's work and take time. Ask **after the domain (D-01) is decided**, because the DNS records, the certificate and the redirect URI follow from it.

| What to ask for | From whom | What to tell them | Where it is used |
|---|---|---|---|
| A Google Cloud project for this deployment, with billing enabled, and admin rights on it | The Google Cloud administrator | The APIs to enable are in step 1 of [Build on GKE](gke.md#1-prepare-the-project-once) | `project_id`, `region` |
| A public Cloud DNS managed zone in that project | The DNS administrator | A zone that contains the Console's name (D-01), delegated from the parent domain, so that the certificate's DNS authorisation resolves publicly. Preview subdomains (D-12) must lie inside it too | `dns_zone` |
| More Persistent Disk SSD quota in the region | The Google Cloud administrator | A fresh project's 500 GB does not hold a second workspace node with the defaults. The estimate is in [Disk quota (GKE)](overview.md#disk-quota-gke) | Before the first `apply` |
| A bucket for Terraform's state | The Google Cloud administrator | Versioning on, and `roles/storage.objectAdmin` on that bucket for whoever runs Terraform (it creates and deletes the state lock) | `terraform init` |
| An Artifact Registry repository, with both images pushed (only when you do not pull the public images) | The Google Cloud administrator | `control-plane` and `workspace` at the release version | `artifact_registry_repository` |
| A client at the sign-in IdP | The IdP administrator | The redirect URI `https://<Console name>/oauth2/callback`. What else to tell each IdP is in [Set up how people sign in](../signin/overview.md) | The IDs in `cp.env`, the secrets in the Secret `af-cp-secrets` |
| Allowing the outbound address (when the other side has an allowlist) | The administrator of the corporate firewall or the SaaS | The Cloud NAT address Terraform creates (D-13). It is known only after `apply` | Right after `apply`, before you check services that keep the allowlist |
| A vault for the keys | Whoever runs the password vault or secret manager | A place kept apart from the database and its backups (P14) | `AF_MASTER_KEY` |

## What cannot change later

| What | What changing it means |
|---|---|
| The project and region | A different deployment. The data has to be moved |
| `name_prefix` | It names every resource and the two namespaces (`<prefix>-cp`, `<prefix>-ws`). 3–16 characters: lower-case letters, digits and `-`, starting with a letter and ending with a letter or digit. Two deployments in one project need two prefixes (P8) |
| `node_cidr`, `pod_cidr`, `service_cidr`, `control_plane_cidr`, `private_service_access_cidr` | They cannot change once the cluster exists. The first four must lie inside RFC 1918 or `100.64.0.0/10` (P15); keep the fifth there too. Check them against your corporate ranges and anything you will reach over VPN or peering before the first `apply` |
| `zonal_cluster` | Changing it replaces the cluster. Moving an existing deployment is a rebuild ([A small profile for a trial](gke.md#a-small-profile-for-a-trial)) |
| `AF_MASTER_KEY` (D-09) | Lose it and the credentials stored encrypted under it are unreadable. A restore, or a new cluster, needs the same key |

## What to decide

### Shape and size

- [ ] The defaults (a regional cluster, nodes in two zones, Cloud SQL `REGIONAL`) or the small profile for a trial, which gives up high availability ([A small profile for a trial](gke.md#a-small-profile-for-a-trial))
- [ ] The zones in that region (`node_zones`, required). A zonal cluster takes exactly one. `workspace_max_nodes` is a limit per zone
- [ ] The workspace nodes (`workspace_machine_type`, `workspace_max_nodes`, `workspace_boot_disk_gb`). A workspace pod's limits must fit on one node
- [ ] The default disk sizes of a new workspace (`AF_K8S_HOME_GIB`, `AF_K8S_STATE_GIB` in `cp.env`; 50 and 5 GiB when unset). They count against the quota above
- [ ] When GKE may upgrade nodes (`maintenance_window`). An upgrade cuts the running workspaces ([Replace nodes and recover from a stopped node](nodes.md))
- [ ] Know that workspaces here have no browser features ([No browser features](overview.md#no-browser-features))

### Names and the way in

- [ ] D-01 The Console's name (`fqdn` in Terraform, and `PUBLIC_DOMAIN`, `PUBLIC_BASE_URL` in `cp.env`) and the zone that holds it (`dns_zone`). Write `fqdn` without a trailing dot
- [ ] D-02 Nothing to decide: Certificate Manager issues the certificate with DNS authorisation in `dns_zone`
- [ ] D-12 Whether to use preview subdomains: `preview_domain` in `terraform.tfvars` and `AF_PREVIEW_DOMAIN` in `cp.env`, both the same value without a trailing dot, or both empty. Both shipped examples carry a value. The standard Terraform puts it in the same `dns_zone`, so a separate registrable domain (the stronger choice in D-12) needs a change for a second zone
- [ ] Where `terraform apply` and `kubectl` run from. The first `apply` creates the VPC and then reaches the cluster's endpoint in the same run, so build with the public endpoint and list your addresses in `authorized_networks` (empty by default, so nothing reaches it; never the pod range). `enable_private_endpoint` from the first build needs the VPC and a route into it before the rest, which the one-pass `apply` does not give

### Sign-in

- [ ] D-03 `AUTH` in `cp.env` (`oauth` as shipped)
- [ ] D-04 The IdPs. The client IDs go in `cp.env`; the client secrets go in the Secret `af-cp-secrets`
- [ ] D-05 The addresses and domains allowed to sign in (`AF_OAUTH_ALLOWED_*` in `cp.env`). On a new deployment, the first deployment administrator must pass with the method they will use; for GitHub, `AF_GITHUB_ALLOWED_ORGS` is what turns it on ([Set up how people sign in](../signin/overview.md))
- [ ] D-06 The first deployment administrator (`SUPER_ADMIN_EMAILS` in `cp.env`)
- [ ] D-07 Whether people on no roster and in no tenant's auto-join domain get in. The shipped `cp.env` has no `AF_PROVISION`, and without it the default is `auto`: to turn such people away, add `AF_PROVISION=invite` ([`AF_PROVISION`: `invite` or `auto`](../install-decisions.md#afprovision-invite-or-auto))
- [ ] D-08 Whether to split tenants (after the build, in the Console's **Admin**)

### Data and keys

- [ ] D-09 Generate `AF_MASTER_KEY` and `AF_COOKIE_SECRET`, put them in the Secret `af-cp-secrets`, and put `AF_MASTER_KEY` in the vault
- [ ] D-10 The database (Cloud SQL; `sql_tier`, `sql_availability_type`) and the Control Plane's disk `af-cp-data` (20 GiB). Every disk is made by the StorageClass Terraform creates, with `reclaimPolicy: Delete`: deleting a claim deletes its disk ([Tear down](teardown.md))
- [ ] D-11 How many days of database backups and point-in-time recovery (`sql_backup_retention_days`, 1–7, default 7), and a snapshot schedule for `af-cp-data` after the first start. The two run at different moments; a backup consistent across both is taken with the Control Plane stopped. Members' homes are not backed up ([What has to survive](backup.md#what-has-to-survive))

### Outbound traffic

- [ ] D-13 Workspaces leave from the Cloud NAT's static address. What can be recorded and restricted on GKE is in [What it can hold](../secure/egress.md#controls-by-deployment-type): a restriction cannot be enforced. Keeping the Control Plane's egress events in Cloud Storage is a separate option (`egress_archive`, and Terraform's `egress_archive_env` in `cp.env`; [Archive egress events](gke.md#archive-egress-events-optional)). It keeps the per-connection events the Control Plane receives, and the standard GKE setup has nothing that sends them, so turning it on alone records no connections

### Images

- [ ] D-14 The version: the Control Plane in `images:` of the overlay's `kustomization.yaml`, workspaces in `workspace_image`. The shipped examples point both at an Artifact Registry: with the public images, delete the `newName` line, set `workspace_image` to `ghcr.io/k-k1/agent-fleet/workspace:<release version>` and `artifact_registry_repository = null`; with your own repository, point `newName`, `workspace_image` and `artifact_registry_repository` at it

## On the day you build

1. Right after `apply`, read the outbound address (`$TF output -raw nat_address`, with `TF` from [Build on GKE](gke.md#shell-variables)) and hand it to whoever keeps the allowlists. Check the services behind those allowlists (an IdP among them) once it is in
2. Check that the certificate is `ACTIVE`, that `https://<fqdn>` opens, and that a `SUPER_ADMIN_EMAILS` account can sign in. To start a workspace in step 8 of [Build on GKE](gke.md#8-check-it), add the account to a tenant first
3. Keep `terraform.tfvars` and the overlay copy in your own repository or vault, not in a clone of this one ([Keep it outside the clone](gke.md#keep-it-outside-the-clone))
4. Give `af-cp-data` its snapshot schedule ([Schedule snapshots](backup.md#schedule-snapshots))

## On another cluster

Without Terraform, you meet what it does on GKE yourself ([Build on another cluster](other-clusters.md)).

- Check the preconditions in [Preconditions](overview.md#preconditions) that apply to your cluster yourself (P7 and the state bucket of P13 are GKE's). Some failures keep the Control Plane from starting or working; others leave it running with workspaces that are not isolated, so a running Control Plane proves nothing about isolation
- Provide the Postgres and its DSN (`AF_DATABASE_URL`, in the Secret `af-cp-secrets`), its backups, the DNS zone and the certificate, the ingress in front of the Control Plane, the StorageClass and the outbound route. Restrict the Control Plane's ingress before the first apply, as in step 3 of [Build on another cluster](other-clusters.md#steps) (the base has no policy for it)
- The decisions above still apply. There is no `terraform.tfvars`: sign-in, the keys and admission go in the overlay's `cp.env` and the Secret, the Control Plane's image in `kustomization.yaml`, and the workspaces' image in `workspaceImage` of `deployment.yaml`

## A filled-in example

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
- [The Kubernetes deployment at a glance](overview.md)
- [Build on another cluster](other-clusters.md)
- [Deployment decisions](../../ref/deploy-decisions.md)
- [Choose where to deploy](../choose.md)
