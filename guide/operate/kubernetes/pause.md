---
audience: "SREs who manage GKE deployment costs and have Google Cloud project and cluster administrator access"
source_of_truth: "`deploy/gcp/gke/pause.sh` and Terraform in `deploy/gcp/gke/`"
---

# Pause a GKE deployment

English | [日本語](pause.ja.md)

Pause and resume an idle GKE deployment while preserving its data. Review the costs of running the deployment and the resources billed while it is paused.

## Prerequisites

Set the [GKE shell variables](gke.md#shell-variables) and verify that the `kubectl` context points to the target cluster.
## Pause and resume

Run `deploy/gcp/gke/pause.sh` against the target cluster ([Configure kubectl](gke.md#3-configure-the-kubectl-context)).

```bash
deploy/gcp/gke/pause.sh --project "$PROJECT" --location "$LOCATION" --prefix "$PREFIX" --status
deploy/gcp/gke/pause.sh --project "$PROJECT" --location "$LOCATION" --prefix "$PREFIX" --yes
deploy/gcp/gke/pause.sh --project "$PROJECT" --location "$LOCATION" --prefix "$PREFIX" --up
```

| Option | Behavior |
|---|---|
| `--project` | Specify the Google Cloud project matching Terraform's `project_id`. |
| `--location` | Specify the cluster region. For `zonal_cluster = true`, specify the zone. |
| `--prefix` | Specify Terraform's `name_prefix`. |
| `--status` | List running resources and ongoing charges. This makes no changes. |
| `--yes` | Execute the pause. Without this option, the script prints the plan only. |
| `--up` | Resume immediately without requiring `--yes`. |
| `--dry-run` | Print write operations and perform reads only. |
| `--stop-workspaces` | Scale running workspaces to 0 and end their sessions. The script refuses to pause with running workspaces unless you set this option. |
| `--keep-db` | Keep Cloud SQL running. The default is to stop it. |
| `--system-nodes N` | Set the number of system nodes per zone for `--up` if no record exists. This corresponds to Terraform's `system_node_count`. |
| `--workspace-min N` / `--workspace-max N` | Set the autoscaling minimum and maximum per zone for `--up` if no record exists. The defaults are 0 and 4. |
| `--wait SEC` | Set the time to wait for workspace pod deletion, in seconds. The default is 900 seconds. |

With `--yes`, the script scales the CP to 0 replicas, removes workspace pods, scales the workspace pool and then the system pool to zero nodes, and stops Cloud SQL. With `--up`, it restores Cloud SQL, the system pool, workspace pool autoscaling, and the CP in that order.

> [!NOTE]
> The script exits before writing if a read fails or if the server and CA in the kubectl context do not match the target cluster. Run `get-credentials` first. DNS endpoint contexts are unsupported.
> Unlike RDS, Cloud SQL does not restart automatically after 7 days.

### Behavior while paused

The workspace pool has no taint. If the system pool reaches zero, the autoscaler could start a workspace node for `Pending` pods in `kube-system`. The script prevents this by disabling workspace pool autoscaling before scaling that pool to zero.

While paused, `terraform plan` shows drift in workspace pool autoscaling and the system pool size. Running `--up` resolves this drift.

On the first pause, the script records the per-zone node counts from the pools' instance groups in annotations on the CP namespace (`agent-fleet.io/pause-*`). It preserves that record on retry, so an interrupted pause keeps the original sizes.

`--up` restores the recorded configuration, completes any interrupted resize, and removes the record after the CP resumes. If the namespace was deleted, pass `--system-nodes N` and, if needed, `--workspace-min` and `--workspace-max`.

### Resources billed while paused

These resources continue to incur charges while paused until you delete them.

- the GKE management fee
- the load balancer's forwarding rule
- the Private Service Connect endpoint
- Cloud NAT and its reserved address
- persistent disks (every workspace's two claims, the CP's `af-cp-data`)
- Cloud SQL storage

To delete them, [Tear down a GKE deployment](teardown.md).

## Cost components

| Cost component | Basis |
|---|---|
| Fixed costs | Cluster management, system pool, Cloud SQL, Cloud NAT and its address, and load balancer |
| Workspace compute | Node pool capacity that scales with running workspaces |
| Two persistent disks per workspace | Storage charges that continue while stopped, as with EBS home directories |

When using an existing cluster, exclude the cluster cost from the deployment's additional fixed costs.

## Default profile costs

The measurements use the default `deploy/gcp/gke` configuration in asia-northeast1. Costs are list prices in JPY before credits. Use the applicable rates for other regions and currencies.

Daily costs are the hourly costs from an otherwise idle measurement window multiplied by 24. The running window was 4 hours with the CP running and no workspace nodes. The paused window was 16 hours with all paused resources scaled to zero or stopped.

The measured configuration was as follows.

- a regional cluster with nodes in two zones
- the system pool at one e2-standard-2 per zone
- the workspace pool n2-standard-8, autoscaled 0–4 per zone, with a 200 GB pd-balanced boot disk
- Cloud SQL `db-custom-1-3840` `REGIONAL` (HA) with 10 GB SSD
- the global external Application Load Balancer, Cloud NAT

| Item | Running, no workspace (¥/day) | Paused (¥/day) |
|---|---:|---:|
| System pool, e2-standard-2 ×2 (core + RAM) | 649 | 0 |
| Cloud SQL HA, vCPU + RAM | 663 | 0 |
| Cloud SQL storage (regional) | 22 | 22 |
| GKE regional cluster management fee | 377 | 377 |
| pd-balanced capacity (node boot disks while running; the claims) | 181 | 49 |
| Load balancer forwarding rule minimum (global) | 94 | 94 |
| Private Service Connect partner endpoint | 38 | 38 |
| Cloud NAT address and gateway | 30 | 19 |
| Managed Service for Prometheus samples | 58 | 0 |
| Network Intelligence Center | 23 | 0 |
| DNS, KMS, Secret Manager, BigQuery, Cloud Storage | ~1 | ~1 |
| **Total** | **~2,140** | **~600** |

Over 30 days, the deployment costs **about ¥64,000 without running workspaces** or **about ¥18,000 while paused**. The cluster management fee accounts for about ¥11,300 in either case.

A running workspace requires a workspace node.

- One `n2-standard-8` node costs **about ¥78/hour** (8 core-hours at ¥6.385 and 32 GiB-hours at ¥0.852), plus the 200 GB boot disk while the node exists.
- The full node rate applies regardless of how many workspaces fit on it. The workspace pool scales back to zero when no workspaces are running.
- Each member's two `pd-balanced` claims (50 GB for home and 5 GB for state) incur charges even when the workspace is stopped.
- One day of acceptance testing cost ¥2,325 with a workspace node running for about 18.5 hours.

### Workspace pool costs after creation

The pool started with one node per zone because the configuration did not specify its initial size. The one-node initial size is a test observation, independent of GKE's documented settings.

- In one test of the single-zone small profile, the autoscaler removed the idle node about 12 minutes after pool creation. Until removal, the hourly rate for one node applies (about ¥39/hour for `n2-standard-4`). A two-zone deployment incurs twice that cost.
- In other tests, the node remained after 20 minutes and after 70 minutes. While the system pool was starting, about 15 `kube-system` pods, including `kube-dns`, `metrics-server`, and `konnectivity-agent`, landed on the workspace node. The autoscaler did not move them, and the first workspace pod was scheduled on the same node.

Include this compute cost for the duration of a trial. To scale the pool to zero explicitly, use `pause.sh`. Verify node removal with `kubectl get nodes -L agent-fleet.io/pool`.

The measurements exclude egress (negligible in testing), Cloud Logging volume under production use, and CP disk snapshot growth.

### Comparison with ECS

- The ECS deployment's standing cost is ~$107/month in the Tokyo region. Converted at ¥150 to the dollar (an assumption, not part of the measurement) that is ~¥16,000/month, so the GKE defaults cost roughly four times as much idle.
- The gap is the high-availability choices, not Kubernetes itself: Cloud SQL `REGIONAL`, a system node in each of two zones, the regional cluster's management fee (one zonal cluster per billing account falls under GKE's free tier).
- The workspace pool's whole-node billing adds to it, where ECS bills each workspace's own Fargate task (1 vCPU + 2 GB).
- Most of it is a variable (`zonal_cluster`, `sql_availability_type`, `sql_tier`, `system_machine_type`, `node_zones`, `workspace_machine_type`, `managed_prometheus`); a workspace pod must still fit on one node.

## Small profile costs

An estimate for [A small profile for a trial](gke.md#small-trial-profile), from the unit prices measured above (asia-northeast1, JPY), running with no workspace, per day.

- The measured prices are before credits; the Small column assumes GKE's free tier (a monthly credit per billing account) is still unspent, so the management fee is 0.
- If it is used up by another zonal or Autopilot cluster, add ~¥377/day.

| Item | Defaults | Small | Basis |
|---|---:|---:|---|
| System pool | 649 | ~325 | One `e2-standard-2` node instead of two |
| Cloud SQL vCPU + RAM | 663 | ~331 | `ZONAL` at half the `REGIONAL` rate |
| GKE management fee | 377 | 0 | Free tier for one zonal cluster per billing account, standard rate for a second cluster |
| Managed Prometheus samples | 58 | 0 | Disabled |
| Everything else | 393 | 393 | Unchanged estimate excluding small reductions in disk and SQL storage |
| **Total** | **~2,140** | **~1,050** | |

- That is about ¥31,500 per 30 days against ¥64,000, and still roughly twice the ECS standing cost (~¥16,000 at the conversion above).
- Paused, the management fee goes too: about ¥220 per day.
- A workspace node on `n2-standard-4` is about ¥39/hour (half of n2-standard-8, as the machine's core-hours and GiB-hours scale).
- The Cloud SQL and system pool figures are scaled from the measured ones, not billed. The Network Intelligence Center charge (~¥23/day) has no variable.

## Related

- [Use idle stop and force-stop](../run/idle-stop.md): pausing the deployment and stopping workspaces automatically
- [Tear down a GKE deployment](teardown.md)
- [Choose where to deploy](../choose.md)
