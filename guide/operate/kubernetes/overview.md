---
audience: "SREs deploying and operating Agent Fleet on Kubernetes with cluster and cloud administrator access"
source_of_truth: "Manifests in `deploy/kubernetes/` and Terraform in `deploy/gcp/gke/`"
---

# Kubernetes deployment overview

English | [日本語](overview.ja.md)

Review the Kubernetes deployment architecture, workspace isolation requirements, and GKE disk quota. The Control Plane (CP) runs as a Deployment. Each workspace uses a StatefulSet with 0 or 1 replicas and two PersistentVolumeClaims (claims).

> [!WARNING]
> The Kubernetes runtime is in preview. It has been validated on GKE Standard. Production use is not yet supported. See [Browser feature limitations](#browser-feature-limitations) and [Disk quota (GKE)](#disk-quota-gke) for known limitations.

## Deployment architecture

| Provisioned by | Resources |
|---|---|
| Terraform in `deploy/gcp/gke` (GKE) | VPC, subnet, Cloud NAT with a static IP address, cluster, two node pools, KMS key for Secret encryption, Cloud SQL, load balancer address, certificate and DNS records, StorageClass, IAM grants |
| Overlay applied with `kubectl apply -k` | Two namespaces, CP and its Services, CP disk (`af-cp-data`), RBAC, NetworkPolicies, quota, Gateway and its policies |
| Workspace startup in the Console | Per-workspace StatefulSet, Service, Secret, two claims and, when needed, a one-shot erase pod (all labeled `agent-fleet.io/workspace=<name>`) |

## Manifest and Terraform directories

| Path | Purpose |
|---|---|
| `deploy/kubernetes/base/` | Provides the shared manifests: two namespaces, the CP Deployment, Services, service account and RBAC, workspace NetworkPolicies, and an example ResourceQuota and LimitRange. |
| `deploy/kubernetes/components/params/` | Applies namespace, address range, StorageClass, and image settings from the overlay's `deployment.yaml`. |
| `deploy/kubernetes/components/gke/` | Adds the Cloud SQL Auth Proxy sidecar, Workload Identity, workspace node pool, global external Application Load Balancer (Gateway API), and CP namespace ingress policy. |
| `deploy/kubernetes/overlays/gke/` | Provides an overlay for GKE deployments. |
| `deploy/kubernetes/overlays/generic/` | Provides an overlay for other Kubernetes clusters. |
| `deploy/gcp/gke/` | Provides Terraform configuration for the GKE cluster and its supporting resources. |

## Browser feature limitations

Workspace pods use the `restricted` Pod Security level, which prevents the Chromium sandbox from starting. Agent Fleet does not run Chromium without its sandbox.

- The CP sets `AF_BROWSER_UNAVAILABLE` for every workspace.
- The Console disables the browser pane and displays the reason. Agent browser routes and af browser tools return `browser_unavailable`.
- `workspace-agent browser-smoke` reports the reason browser features are unavailable instead of a Chromium EOF.
- The lightweight preview remains available.

No additional cluster configuration is required. Do not add a seccomp profile or capability as a workaround.

## Prerequisites

The CP cannot verify these requirements. Agent Fleet can start on a cluster that does not meet them, but workspace isolation is not ensured. On GKE, Terraform satisfies all the requirements below.

| ID | Prerequisite | Rationale |
|---|---|---|
| P1 | Use Kubernetes **1.33 or later**. Terraform uses the release channel's default version at creation and checks the minimum (`min_master_version`) on every plan. | The PersistentVolume deletion-protection finalizer used by workspace destruction is stable in 1.33 and later. |
| P2 | Use a CNI that **enforces NetworkPolicy**, such as Dataplane V2 on GKE. | Without enforcement, policies are accepted but do not restrict traffic. |
| P3 | Use a StorageClass with `volumeBindingMode: WaitForFirstConsumer`, `allowVolumeExpansion: true`, `reclaimPolicy: Delete`, and **block storage**. Do not use NFS or Filestore. | With `Retain`, the disk and its charges remain after workspace destruction. |
| P4 | Enable **application-layer Secret encryption**, using Cloud KMS on GKE. | Secrets contain workspace DEKs and tokens. |
| P5 | Use a **private control-plane endpoint or authorized networks that exclude the pod range**. Public endpoints open to all networks are unsupported. | Without restrictions, workspaces can reach the API server. |
| P6 | Close the **kubelet read-only port** and disable **`hostNetwork` services** on workspace nodes. GKE defaults and Terraform both disable the port. | Pods can always reach their own node. |
| P7 | On GKE, use **`GKE_METADATA`** in every node pool that can run workspaces and restrict workspace placement to those pools with `AF_K8S_NODE_SELECTOR`. | Without this restriction, workspaces can reach node credentials. |
| P8 | Do not grant IAM access to the workspace namespace or its service account, directly or through a `principalSet`. Use a deployment-specific namespace prefix. | Workload Identity treats the same name in any cluster in the project as the same identity. |
| P9 | Do not grant members Kubernetes API access to the workspace namespace. | Anyone who can create pods there can read all members' homes and Secrets. |
| P10 | Use an **IPv4 single-stack** cluster. | The egress policy does not allow `::/0`, so it denies IPv6 egress. |
| P11 | **Disable NodeLocal DNSCache** or add a policy for its address. GKE enables it for new clusters, and Terraform disables it here. | The DNS policy allows only `kube-dns` pods and denies `169.254.0.0/16`. Enabling the cache without the additional policy causes all workspace lookups to fail. |
| P12 | Provision **Postgres** for the deployment, using Cloud SQL on GKE. | The CP uses it as its database. |
| P13 | Provide an operator-managed **DNS zone** for the Console name and a **Terraform state bucket**. | Terraform uses these resources to manage the certificate and its state. |
| P14 | Generate `AF_MASTER_KEY` and store it **outside the database and its backups**. | Losing the key makes encrypted data unreadable, as on other deployment targets. |
| P15 | Keep **node, pod, Service, and control-plane address ranges within RFC 1918 or `100.64.0.0/10`**. Terraform checks the ranges on each plan. | These ranges restrict workspace access to nodes. See the details below. |

### Node and cluster address ranges (P15)

- The egress policy allows addresses outside those private ranges and `169.254.0.0/16` as fixed blocks without `except`. The `deploy/kubernetes/egress-blocks.py` script generates the blocks.
- On Dataplane V2, any allowed block that contains a node address lets workspaces reach both their own node and other nodes. Adding `except` does not prevent this.
- If the cluster uses other ranges, such as privately used public addresses or GKE's default `34.118.224.0/20` Service range, remove those ranges from the allowed blocks.

### Existing cluster DNSCache settings (P11)

Changing this setting on an existing cluster takes about 10 minutes. GKE may recreate nodes depending on its version. In testing on GKE 1.35, only the `node-local-dns` pods were removed. No nodes were recreated and no workspaces restarted.

## Disk quota (GKE)

Every node's boot disk and every claim is a `pd-balanced` disk, and `pd-balanced` counts against the regional **Persistent Disk SSD quota** (`SSD_TOTAL_GB`), which is 500 GB per region on a fresh project.

When the quota is used up the autoscaler cannot add a node: the scale-up fails with `QUOTA_EXCEEDED` and the workspace pod stays `Pending`.

A steady-state estimate of what the deployment can reach, from the Terraform variables (`deploy/gcp/gke/variables.tf`), the CP's claim sizes and the default `pd-balanced`:

```
zones x (system_node_count x 100 + workspace_max_nodes x workspace_boot_disk_gb)
  + 20                                    the CP's disk (af-cp-data)
  + workspaces x (AF_K8S_HOME_GIB + AF_K8S_STATE_GIB)    50 + 5 by default, more after a resize
  + 20 during a disk rehearsal            the restored copy of the CP's disk
```

- The system pool's 100 GB is GKE's default boot disk, which Terraform does not change.
- With the defaults and two zones (`system_node_count = 1`, `workspace_max_nodes = 4` per zone, `workspace_boot_disk_gb = 200`) the nodes alone can reach 2 x (100 + 4 x 200) = 1800 GB.
- On a fresh project 500 GB is already gone with two system nodes, one workspace node and one workspace (2 x 100 + 200 + 20 + 55 = 475 GB): the second workspace node never comes.

Raise the quota before deployment or reduce `workspace_max_nodes` and `workspace_boot_disk_gb`. Include the following resources to keep headroom above the estimated total.

| Item | Quota impact |
|---|---|
| Node upgrades | Both pools upgrade automatically. GKE's default surge upgrade adds one node and its boot disk per zone. Insufficient headroom causes the upgrade to fail with `QUOTA_EXCEEDED`. |
| Disks in the same region | Disks from other deployments and VMs use the same quota. |
| Stopped workspaces | Claims remain after workspaces stop. Include both running and stopped workspaces. |

With another `storage_class_disk_type` the claims count against that type's quota instead (for example `pd-standard` against `DISKS_TOTAL_GB`).

Check it:

```bash
gcloud compute regions list --project <project> --flatten=quotas \
  --filter='name=<region> AND quotas.metric=SSD_TOTAL_GB' \
  --format='table(name,quotas.metric,quotas.usage,quotas.limit)'
```

Raise it on the Cloud Console's Quotas page (IAM & Admin > Quotas & system limits, "Persistent Disk SSD (GB)" for the region), or through the Cloud Quotas API:

```bash
gcloud services enable cloudquotas.googleapis.com --project <project>
gcloud beta quotas preferences create --project <project> --service compute.googleapis.com \
  --quota-id SSD-TOTAL-GB-per-project-region --dimensions region=<region> \
  --preferred-value <GB> --preference-id <prefix>-ssd-total-gb \
  --justification "Agent Fleet on GKE: node boot disks and workspace volumes"
gcloud beta quotas preferences describe <prefix>-ssd-total-gb --project <project>   # granted value
```

An increase to 2000 GB has been approved within a minute; that is not a promise, and a larger request may go to review.

## Required tools

| Tool | Purpose |
|---|---|
| `gcloud` with the `gke-gcloud-auth-plugin` component | GKE authentication for `kubectl` (`gcloud components install gke-gcloud-auth-plugin`) |
| `terraform` 1.6 or later | Applying `deploy/gcp/gke` |
| `kubectl` | Applying manifests with the built-in Kustomize |
| `psql` | One-time database permission grant |

## Manifest change restrictions

- **Do not add a broader NetworkPolicy to the workspace namespace.** NetworkPolicy permissions are additive. A policy allowing more traffic for all pods removes the isolation. If you need a private destination such as a LAN inference engine or an internal Git host, use one policy per destination that selects workspace pods and specifies the destination address and port.
- **Do not expand the CP's Role or ClusterRole.** Do not grant access to Namespaces or NetworkPolicies. A compromised CP can access anything its roles allow.
- **Do not add the main port (8099) to `af-cp-internal`.** This internal Service connects workspaces to the CP's workspace-only listener.
- **Do not lower the Pod Security level for the workspace namespace.** Features requiring permissions above `restricted`, such as `SYS_ADMIN` for the Chromium sandbox, are unavailable on this target.
- **Do not force-delete a workspace pod** (`--force --grace-period=0`). Releasing the pod name before confirming that the old process stopped lets multiple agents access the same home directory. See [Recover from an unresponsive node](nodes.md#recover-from-an-unresponsive-node).

## Kubernetes operations guides

The commands on the operating pages assume the shell variables of the GKE page (`PROJECT`, `REGION`, `LOCATION`, `PREFIX`, `TF`, `OVERLAY`) and that `kubectl config current-context` is this cluster ([Build on GKE](gke.md#3-configure-the-kubectl-context)).

| Page | Scope |
|---|---|
| [Prepare a Kubernetes deployment](prepare.md) | Prerequisites, immutable settings, and configuration checklist |
| [Build on GKE](gke.md) | Terraform provisioning and load balancer verification |
| [Deploy on a Kubernetes cluster outside GKE](other-clusters.md) | Deployment with the generic overlay |
| [Upgrade the CP](upgrade.md) | Backups, upgrade, and rollback |
| [Back up and restore](backup.md) | Backup scope, snapshot schedules, and restore rehearsals |
| [Set up alerts](alerts.md) | Cloud Monitoring alert configuration |
| [Replace nodes and recover workspaces](nodes.md) | Planned node replacement, recovery from an unresponsive node, and cleanup of remaining resources |
| [Pause a GKE deployment](pause.md) | Pausing with data retention and reviewing cost components |
| [Tear down a GKE deployment](teardown.md) | Teardown and cleanup of remaining resources |

## Related

- [Choose where to deploy](../choose.md)
- [Deployment targets — what exists where](../../ref/deploy-targets.md)
- [Handle the deployment keys](../secure/deployment-keys.md)
